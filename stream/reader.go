package stream

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrIdleTimeout indicates the stream emitted no non-empty line within the idle window.
var ErrIdleTimeout = errors.New("stream idle timeout")

// ReadLines scans r line-by-line (up to 10 MiB per line) and calls onLine for each non-empty line.
// If idleTimeout > 0 and pauseIdle returns false, returning ErrIdleTimeout aborts reading.
func ReadLines(r io.Reader, idleTimeout time.Duration, pauseIdle func() bool, onLine func(line string, now time.Time)) error {
	lines := make(chan string, 32)
	scanErrCh := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-done:
				return
			}
		}
		scanErrCh <- scanner.Err()
	}()

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	if idleTimeout > 0 {
		idleTimer = time.NewTimer(idleTimeout)
		defer idleTimer.Stop()
		idleCh = idleTimer.C
	}
	resetIdle := func() {
		if idleTimer == nil {
			return
		}
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		idleTimer.Reset(idleTimeout)
	}

	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return <-scanErrCh
			}
			resetIdle()
			if strings.TrimSpace(line) == "" {
				continue
			}
			if onLine != nil {
				onLine(line, time.Now())
			}
		case <-idleCh:
			if pauseIdle != nil && pauseIdle() {
				resetIdle()
				continue
			}
			return fmt.Errorf("%w (%s without output)", ErrIdleTimeout, idleTimeout.Round(time.Millisecond))
		}
	}
}
