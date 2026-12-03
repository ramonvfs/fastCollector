// Package csvlog writes CSV lines from a background goroutine.
//
// Producers (the sampling loop, the pod watcher) hand over preformatted lines
// through a buffered channel; a writer goroutine appends them to a buffered
// file and flushes it once per second, so disk I/O never delays a sample.
// Close drains the channel and flushes, and is called on SIGTERM.
package csvlog

import (
	"bufio"
	"os"
	"sync"
	"time"
)

type Writer struct {
	f      *os.File
	w      *bufio.Writer
	ch     chan string
	done   chan struct{}
	closer sync.Once
}

// Create creates path (failing if it exists, so runs never mix) and writes
// header, which must end with a newline.
func Create(path, header string) (*Writer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	w := &Writer{
		f:    f,
		w:    bufio.NewWriterSize(f, 256*1024),
		ch:   make(chan string, 4096),
		done: make(chan struct{}),
	}
	w.w.WriteString(header)
	w.w.Flush()
	go w.run()
	return w, nil
}

// Write queues one or more lines (each ending with a newline).
func (w *Writer) Write(lines string) { w.ch <- lines }

func (w *Writer) run() {
	defer close(w.done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case s, ok := <-w.ch:
			if !ok {
				w.w.Flush()
				return
			}
			w.w.WriteString(s)
		case <-tick.C:
			w.w.Flush()
		}
	}
}

// Close writes everything still queued and closes the file. Write must not
// be called after Close.
func (w *Writer) Close() error {
	var err error
	w.closer.Do(func() {
		close(w.ch)
		<-w.done
		err = w.f.Close()
	})
	return err
}
