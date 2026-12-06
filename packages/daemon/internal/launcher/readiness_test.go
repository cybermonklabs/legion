package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type readinessDialer struct {
	inner     *sessionDialer
	completed atomic.Int64
	closed    atomic.Int64
}

func (d *readinessDialer) Dial(ctx context.Context, instance string) (net.Conn, error) {
	conn, err := d.inner.Dial(ctx, instance)
	if err == nil {
		d.completed.Add(1)
	}
	return conn, err
}
func (d *readinessDialer) Close() error { d.closed.Add(1); return nil }

// The peer observes EOF from the real TLS proof dial, not a fake cancellation result.
func readinessProofPeer(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	closed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	return listener.Addr().String(), closed
}

func TestAStartWhoseReturnWasCancelledOpensNoSessionStore(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"stopBeforeStart", "stopDuringDialerBuild", "stopDuringSessionDial"} {
		t.Run(name, func(t *testing.T) {
			inner := &sessionDialer{addr: idleUpstream(t)}
			dialer := &readinessDialer{inner: inner}
			entered := make(chan struct{})
			var peerClosed <-chan struct{}
			if name == "stopDuringSessionDial" {
				address, closed := readinessProofPeer(t)
				inner.stallAt(address)
				peerClosed = closed
			}
			var built atomic.Int64
			g := newSessionRig(t, Config{SessionDatabase: testDatabase, StopGrace: time.Hour,
				SessionDialer: func(ctx context.Context, _ sessionproxy.Signer) (sessionproxy.Dialer, error) {
					built.Add(1)
					if name == "stopDuringDialerBuild" {
						close(entered)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return dialer, nil
				}})
			marker := filepath.Join(t.TempDir(), "child")
			start := g.childStart(1, marker, nil)
			start.PublicReadiness = new(time.Now().UTC())
			stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
			if name == "stopBeforeStart" {
				g.send(stop)
				if got, ok := g.reply().(shimwire.LauncherStopResult); !ok || !got.OK {
					t.Fatalf("stop = %#v", got)
				}
			}
			g.send(start)
			switch name {
			case "stopDuringDialerBuild":
				testwait.Receive(t, "the real launcher's session dialer build", entered)
				g.send(stop)
			case "stopDuringSessionDial":
				testwait.Eventually(t, "the real session proxy's proof dial", func() bool {
					inner.mu.Lock()
					defer inner.mu.Unlock()
					return len(inner.bounds) == 1
				})
				g.send(stop)
			}
			got, ok := g.reply().(shimwire.LauncherStartResult)
			if !ok || got.OK || !strings.Contains(got.Error, "generation 1") {
				t.Fatalf("cancelled start = %#v", got)
			}
			if name != "stopBeforeStart" {
				if got, ok := g.reply().(shimwire.LauncherStopResult); !ok || !got.OK {
					t.Fatalf("stop = %#v", got)
				}
			} else if built.Load() != 0 {
				t.Fatal("a cancelled queued start built a session dialer")
			}
			if peerClosed != nil {
				testwait.Receive(t, "the cancelled proof connection to close", peerClosed)
				if dialer.closed.Load() != 1 {
					t.Fatalf("closed %d partial dialers, want one", dialer.closed.Load())
				}
			}
			if dialer.completed.Load() != 0 {
				t.Fatal("cancelled readiness completed a session-store connection")
			}
			for _, path := range []string{marker, g.generationDir(1)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cancelled start left %s: %v", path, err)
				}
			}
			if conn, err := net.Dial("unix", filepath.Join(g.generationDir(1), ompsessions.SocketName)); err == nil {
				conn.Close()
				t.Fatal("the cancelled start left its session socket open")
			}
			g.send(start)
			again, ok := g.reply().(shimwire.LauncherStartResult)
			if !ok || again != got {
				t.Fatalf("retried cancellation = %#v, want remembered %#v", again, got)
			}
		})
	}
}

func TestAPrivateLauncherRefusesAStartWithoutPrivateReadiness(t *testing.T) {
	t.Parallel()
	var dials atomic.Int64
	g := newSessionRig(t, Config{Placement: "private", SessionDatabase: testDatabase,
		SessionDialer: func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			dials.Add(1)
			return nil, errors.New("a missing readiness must not reach this dial")
		}})
	marker := filepath.Join(t.TempDir(), "child")
	got := g.start(g.childStart(1, marker, nil))
	if got.OK || !strings.Contains(got.Error, "privateReadiness") || dials.Load() != 0 {
		t.Fatalf("missing private readiness = %#v; dialer builds %d", got, dials.Load())
	}
	if _, err := os.Stat(g.generationDir(1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing readiness wrote generation files: %v", err)
	}
}
