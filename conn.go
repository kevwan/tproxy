package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/fatih/color"
	"github.com/juju/ratelimit"
	"github.com/kevwan/tproxy/display"
	"github.com/kevwan/tproxy/protocol"
)

const statInterval = time.Second * 5

var (
	errClientCanceled = errors.New("client canceled")
	stat              Stater
)

type PairedConnection struct {
	id      int
	cliConn net.Conn
	svrConn net.Conn
	once    sync.Once
	ctx     context.Context
	cancel  context.CancelFunc
}

func NewPairedConnection(id int, cliConn net.Conn) *PairedConnection {
	ctx, cancel := context.WithCancel(context.Background())
	return &PairedConnection{
		id:      id,
		cliConn: cliConn,
		ctx:     ctx,
		cancel:  cancel,
	}
}

// Each direction starts with one second of credit. Limit reads so even a
// low rate can forward the first burst without waiting for a full copy buffer.
type pacedReader struct {
	src    io.Reader
	bucket *ratelimit.Bucket
	ctx    context.Context
}

func (r *pacedReader) Read(p []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, errClientCanceled
	}
	if int64(len(p)) > r.bucket.Capacity() {
		p = p[:r.bucket.Capacity()]
	}
	n, err := r.src.Read(p)
	if wait := r.bucket.Take(int64(n)); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.ctx.Done():
			return 0, errClientCanceled
		}
	}
	return n, err
}

// The network write determines forwarding success. A parser may stop
// observing at any point without interrupting the connection.
type mirrorWriter struct {
	dst  io.Writer
	pipe *io.PipeWriter
	ctx  context.Context
}

func (w *mirrorWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if err == nil && n > 0 && w.pipe != nil {
		if _, mirrorErr := w.pipe.Write(p[:n]); mirrorErr != nil {
			if w.ctx.Err() != nil {
				return n, errClientCanceled
			}
			w.pipe = nil
		}
	}
	return n, err
}

func (c *PairedConnection) copyData(dst io.Writer, src io.Reader, tag string, limit int64, create func(string) protocol.Interop) error {
	if limit > 0 {
		src = &pacedReader{src: src, bucket: ratelimit.NewBucketWithRate(float64(limit), limit), ctx: c.ctx}
	}

	if !settings.Quiet {
		parser := create(settings.Protocol)
		r, w := io.Pipe()
		// Closing sockets alone cannot unblock a write to a stalled parser.
		detach := context.AfterFunc(c.ctx, func() { r.Close() })
		defer detach()
		go func() {
			defer r.Close()
			parser.Dump(r, tag, c.id, false)
		}()
		defer w.Close()
		dst = &mirrorWriter{dst: dst, pipe: w, ctx: c.ctx}
	}

	_, err := io.Copy(dst, src)
	if err == nil && c.ctx.Err() != nil {
		return errClientCanceled
	}
	return err
}

func (c *PairedConnection) forward(dst, src net.Conn, tag string, limit int64) {
	var writer io.Writer = dst
	if tag == protocol.ServerSide && settings.Delay > 0 {
		writer = newDelayedWriter(dst, settings.Delay, c.ctx.Done())
	}
	err := c.copyData(writer, src, tag, limit, protocol.CreateInterop)
	if err == nil {
		// A clean EOF finishes only this direction. The peer may still reply.
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			err = half.CloseWrite()
		} else {
			c.stop()
		}
	}
	if err != nil {
		if !errors.Is(err, net.ErrClosed) && !errors.Is(err, errClientCanceled) {
			display.PrintlnWithTime(color.HiRedString("[%d] %s error, %v", c.id, tag, err))
		}
		c.stop()
	}
}

func (c *PairedConnection) process() {
	defer c.stop()

	conn, err := net.Dial("tcp", settings.Remote)
	if err != nil {
		display.PrintlnWithTime(color.HiRedString("[x][%d] Couldn't connect to server: %v", c.id, err))
		return
	}

	display.PrintlnWithTime(color.HiGreenString("[%d] Connected to server: %s", c.id, conn.RemoteAddr()))

	stat.AddConn(strconv.Itoa(c.id), conn.(*net.TCPConn))
	c.svrConn = conn
	defer stat.DelConn(strconv.Itoa(c.id))
	var wg sync.WaitGroup
	wg.Go(func() { c.forward(c.cliConn, c.svrConn, protocol.ServerSide, settings.DownLimit) })
	c.forward(c.svrConn, c.cliConn, protocol.ClientSide, settings.UpLimit)
	wg.Wait()
}

func (c *PairedConnection) stop() {
	c.once.Do(func() {
		c.cancel()

		if c.cliConn != nil {
			display.PrintlnWithTime(color.HiBlueString("[%d] Client connection closed", c.id))
			c.cliConn.Close()
		}
		if c.svrConn != nil {
			display.PrintlnWithTime(color.HiBlueString("[%d] Server connection closed", c.id))
			c.svrConn.Close()
		}
	})
}

func listenAddress(host string, port int) string {
	if len(host) > 2 && host[0] == '[' && host[len(host)-1] == ']' {
		if addr, err := netip.ParseAddr(host[1 : len(host)-1]); err == nil && addr.Is6() {
			host = host[1 : len(host)-1]
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func startListener() error {
	stat = NewStater(NewConnCounter(), NewStatPrinter(statInterval))
	go stat.Start()

	conn, err := net.Listen("tcp", listenAddress(settings.LocalHost, settings.LocalPort))
	if err != nil {
		return fmt.Errorf("failed to start listener: %w", err)
	}
	defer conn.Close()

	display.PrintfWithTime("Listening on %s...\n", conn.Addr().String())

	var connIndex int
	for {
		cliConn, err := conn.Accept()
		if err != nil {
			return fmt.Errorf("server: accept: %w", err)
		}

		connIndex++
		display.PrintlnWithTime(color.HiGreenString("[%d] Accepted from: %s",
			connIndex, cliConn.RemoteAddr()))

		pconn := NewPairedConnection(connIndex, cliConn)
		go pconn.process()
	}
}
