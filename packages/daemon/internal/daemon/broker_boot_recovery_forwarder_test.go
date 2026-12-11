package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"time"
)

// bootForwarder owns the accept loop and both copies of every accepted connection. The
// listener cleanup runs after the sidecars and clients stop; it closes the origin and joins
// this work without changing any network call's deadline or the connection close sequence.
type bootForwarder struct {
	front       net.Listener
	diagnostics *bootDiagnostics
	work        sync.WaitGroup
	closeOnce   sync.Once
	drained     chan struct{}
}

// bootRoundRobin forwards TLS bytes unchanged to each sidecar's unix socket in turn.
func bootRoundRobin(front net.Listener, sidecars []string, diagnostics *bootDiagnostics) *bootForwarder {
	f := &bootForwarder{front: front, diagnostics: diagnostics, drained: make(chan struct{})}
	f.work.Add(1)
	go func() {
		defer f.work.Done()
		f.accept(sidecars)
	}()
	return f
}

func (f *bootForwarder) accept(sidecars []string) {
	diagnostics := f.diagnostics
	for next := 0; ; next++ {
		connection, err := f.front.Accept()
		if err != nil {
			diagnostics.record(bootDiagnostic{Component: "forwarder", Operation: "accept", Side: "forwarder",
				Direction: "client-to-forwarder", Intentional: errors.Is(err, net.ErrClosed)}, err)
			return
		}
		index, connectionID := next%len(sidecars), int64(next)+1
		accepted := diagnostics.event(bootDiagnostic{Component: "forwarder", Operation: "accept-connected", Side: "unknown",
			Direction: "client-to-forwarder", Sidecar: &index, ConnectionID: connectionID, RemoteTCPPort: bootTCPPort(connection.RemoteAddr())}, nil)
		f.work.Add(1)
		go func() {
			defer f.work.Done()
			event := func(operation, side, direction string, cause error) bootDiagnostic {
				return diagnostics.event(bootDiagnostic{Component: "forwarder", Operation: operation, Side: side,
					Direction: direction, Sidecar: &index, ConnectionID: connectionID}, cause)
			}
			var dial, sentError, halfClose, received bootDiagnostic
			// Capture follows the original close/half-close sequence. A connection whose only
			// error is our own close records its mapping but no error; otherwise keep that
			// intentional close beside the independent failure, charged to the forwarder.
			defer func() {
				diagnostics.capture(accepted)
				events := []*bootDiagnostic{&dial, &sentError, &halfClose, &received}
				if !slices.ContainsFunc(events, func(event *bootDiagnostic) bool { return !event.Time.IsZero() && !event.Intentional }) {
					return
				}
				for _, event := range events {
					if !event.Time.IsZero() {
						diagnostics.capture(*event)
					}
				}
			}()
			defer connection.Close()
			upstream, err := net.DialTimeout("unix", sidecars[index], 5*time.Second)
			if err != nil {
				dial = event("dial", bootUnixDialSide(err), "forwarder-to-sidecar", err)
				return
			}
			defer upstream.Close()
			sent := make(chan struct{})
			f.work.Add(1)
			go func() {
				defer f.work.Done()
				if _, err := io.Copy(upstream, connection); err != nil {
					sentError = event("copy", "unknown", "client-to-sidecar", err)
					sentError.Side = bootForwardSide(sentError.Error.NetOps)
					if errors.Is(err, net.ErrClosed) {
						// Only the close below can close connection while this copy runs.
						sentError.Side, sentError.Intentional = "forwarder", true
					}
				}
				if unix, ok := upstream.(*net.UnixConn); ok {
					if err := unix.CloseWrite(); err != nil {
						halfClose = event("close-write", "forwarder", "forwarder-to-sidecar", err)
					}
				}
				close(sent)
			}()
			if copied, err := io.Copy(connection, upstream); err != nil {
				received = event("copy", "unknown", "sidecar-to-client", err)
				received.Side = bootForwardSide(received.Error.NetOps)
			} else if copied == 0 {
				received = event("copy-eof", "sidecar", "sidecar-to-client", io.EOF)
			}
			_ = connection.Close()
			<-sent
		}()
	}
}

func (f *bootForwarder) closeAndWait(ctx context.Context) bool {
	f.closeOnce.Do(func() {
		if err := f.front.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			f.diagnostics.mu.Lock()
			f.diagnostics.integrity.DrainErrors++
			f.diagnostics.mu.Unlock()
		}
		go func() {
			f.work.Wait()
			close(f.drained)
		}()
	})
	select {
	case <-f.drained:
		return true
	case <-ctx.Done():
		f.diagnostics.mu.Lock()
		f.diagnostics.integrity.DrainErrors++
		f.diagnostics.mu.Unlock()
		return false
	}
}
