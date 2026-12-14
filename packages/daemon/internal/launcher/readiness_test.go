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

func TestAPrivateLoginStartIsHeldUntilItCarriesItsFenceReadiness(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		file      string
		public    bool
		private   *shimwire.PrivateReadiness
		stopFirst bool
		want      string
	}{
		"missingReadiness":         {file: ompsessions.PrivateDSNFile, want: "privateReadiness"},
		"anotherSpellingOfTheFile": {file: " " + ompsessions.PrivateDSNDir + "/./" + ompsessions.DSNFileName, want: "privateReadiness"},
		"publicReadinessAlone":     {file: ompsessions.PrivateDSNFile, public: true, want: "privateReadiness"},
		"unknownState":             {file: ompsessions.PrivateDSNFile, private: &shimwire.PrivateReadiness{State: "public"}, want: "privateReadiness"},
		"closingWithoutItsState":   {file: ompsessions.PrivateDSNFile, private: &shimwire.PrivateReadiness{State: "closing"}, want: "privateReadiness"},
		"stopBeforeStart":          {file: ompsessions.PrivateDSNFile, private: &shimwire.PrivateReadiness{State: "private"}, stopFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			var built atomic.Int64
			g := newSessionRig(t, Config{SessionDatabase: testDatabase,
				SessionDialer: func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
					built.Add(1)
					return nil, errors.New("a held private start reached the session store")
				}})
			marker := filepath.Join(t.TempDir(), "child")
			start := g.childStart(1, marker, nil)
			start.Env = append(start.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+tc.file)
			start.ResumeFile = "/sessions/private.jsonl"
			if tc.public {
				start.PublicReadiness = &since
			}
			start.PrivateReadiness = tc.private
			if tc.stopFirst {
				g.stop(1)
			}
			got := g.start(start)
			if got.OK || got.Error == "" || (tc.want != "" && !strings.Contains(got.Error, tc.want)) || got.Session != "" {
				t.Fatalf("held private start = %#v, want a non-session refusal with field %q", got, tc.want)
			}
			if built.Load() != 0 {
				t.Fatalf("a held private start built %d session dialers", built.Load())
			}
			for _, path := range []string{marker, g.generationDir(1)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a held private start left %s: %v", path, err)
				}
			}
			if again := g.start(start); again != got {
				t.Fatalf("retried held private start = %#v, want %#v again", again, got)
			}
		})
	}
	for name, tc := range map[string]struct {
		file    string
		private *shimwire.PrivateReadiness
	}{
		"closingReady":            {file: ompsessions.PrivateDSNFile, private: &shimwire.PrivateReadiness{State: "closing", ClosingSince: &since}},
		"privateReady":            {file: ompsessions.PrivateDSNFile, private: &shimwire.PrivateReadiness{State: "private"}},
		"publicLoginNeedsNoProof": {file: filepath.Join(t.TempDir(), ompsessions.DSNFileName)},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			marker := filepath.Join(t.TempDir(), "child")
			start := g.childStart(1, marker, nil)
			start.Env = append(start.Env, ompsessions.DSNFileVariable+"="+tc.file)
			start.PrivateReadiness = tc.private
			if got := g.start(start); !got.OK {
				t.Fatalf("start = %#v, want generation 1 to run", got)
			}
			published(t, marker)
			g.stop(1)
		})
	}
}
