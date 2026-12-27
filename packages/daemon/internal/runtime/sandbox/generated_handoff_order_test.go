package sandbox

import (
	"bufio"
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Generate a complete replacement via the same path as runPreparedRecovery.
// Keep the issued command, including argv, environment, files and identities.
func capturedReplacement(t *testing.T) (shimwire.LauncherStart, shimwire.LauncherHarnessRecovery) {
	t.Helper()
	g := newRig(t, nil)
	spec := workerSpec(t)
	old := g.spawn(spec)
	held := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: spec.Generation, Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
	g.refuseReplacement = &held
	g.prepareHarness = func(_ string, c shimwire.LauncherPrepareHarness) shimwire.LauncherPrepareHarnessResult {
		return shimwire.LauncherPrepareHarnessResult{ID: c.ID, OK: true, Harness: c.Harness}
	}
	r := restartedOver(t, g, old, func(o *Options) {
		o.Pod.Env = map[string]string{"LEGION_HARNESS_OMP_VERSION": "1.2.4", "LEGION_HARNESS_OMP_SHA256": strings.Repeat("b", 64)}
	})
	apply, release, err := r.PrepareHarnessStart(g.ctx, old, 2, func(context.Context) (runtime.Backend, error) { return runtime.BackendOmp, nil })
	if err != nil || release == nil {
		t.Fatalf("prepare: %v", err)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "fixture-next-generation", resumeSession
	before := len(g.sent(spec.Claim))
	published := 0
	_, err = r.Resume(runtime.WithHarnessCredential(apply(g.ctx), func(context.Context) error { published++; return nil }), &old, spec)
	release()
	var rec *runtime.HarnessStartRecovery
	if published != 1 || !errors.As(err, &rec) || rec.Receipt != held || rec.FailedGeneration != 2 || rec.PodUID != old.Sandbox.PodUID {
		t.Fatalf("rig state-first control: %v", err)
	}
	var issued []shimwire.LauncherStart
	for _, frame := range g.sent(spec.Claim)[before:] {
		switch c := frame.(type) {
		case shimwire.LauncherStart:
			issued = append(issued, c)
		case shimwire.LauncherStop:
			t.Fatal("replacement sent a standalone stop")
		}
	}
	if len(issued) != 1 {
		t.Fatalf("got %d generated starts", len(issued))
	}
	cmd := issued[0]
	if cmd.Validate() != nil || cmd.Generation != 2 || cmd.Replace == nil || cmd.Replace.Generation != 1 || !cmd.AwaitCredential || cmd.PreparedHarness == "" || cmd.ID != "start-2-"+cmd.PreparedHarness || cmd.Files[bootTokenKey] != spec.BootToken || cmd.ResumeFile != resumeSession || shimwire.EnvValue(cmd.Env, "LEGION_HARNESS_OMP_VERSION") != "1.2.4" {
		t.Fatal("not the original unmodified replacement")
	}
	t.Logf("runPreparedRecovery control: 1 actual wire command, %d argv, %d env, %d files; confirmed stopped g1, rejected g2", len(cmd.Argv), len(cmd.Env), len(cmd.Files))
	return cmd, held
}

func TestGeneratedPreparedReceiptOrder(t *testing.T) {
	cmd, held := capturedReplacement(t)
	for _, tc := range []struct {
		name        string
		child       uint64
		delayed, ok bool
		want        string
	}{
		{"state-first-retired", 0, false, false, "held"},
		{"result-first-delayed-retired", 0, true, false, "held"},
		{"live-writer", 1, false, false, "unknown"},
		{"result-first-still-live", 1, true, false, "unknown"},
		{"result-first-superseded", 3, true, false, "unknown"},
		{"result-first-wrong-launcher", 0, true, false, "unknown"},
		{"result-first-superseded-receipt", 0, true, false, "unknown"},
		{"state-first-superseded", 3, false, false, "unknown"},
		{"matching-running", 2, false, true, "success"},
		{"result-first-success-confirmed", 2, true, true, "success"},
		{"result-first-success-unconfirmed", 0, true, true, "unknown"},
		{"result-first-prior-running", 1, true, true, "unknown"},
		{"no-child-on-success", 0, false, true, "unknown"},
		{"superseded-success", 3, false, true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				connect := func(id string, state shimwire.LauncherState) (*launcherSession, *shimwire.Writer, net.Conn) {
					session := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true, CredentialWait: true})
					server, peer := net.Pipe()
					go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
					writer := shimwire.NewWriter(peer)
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
					<-session.ready
					return session, writer, peer
				}
				session, writer, peer := connect("owner", launcherFirstState(1))
				defer peer.Close()
				done := make(chan error, 1)
				publications := 0
				ctx := runtime.WithHarnessCredential(t.Context(), func(context.Context) error { publications++; return nil })
				go func() { done <- d.start(ctx, workerToken, session, cmd) }()
				reader := shimwire.NewReader(peer)
				line, e := reader.ReadLine()
				if e != nil {
					t.Fatal(e)
				}
				frame, e := shimwire.Decode(line)
				if e != nil || !reflect.DeepEqual(frame, cmd) {
					t.Fatalf("outgoing start differs from generated command: %v", e)
				}
				if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: cmd.ID, Challenge: "one-use", StoppedGeneration: 1}); err != nil {
					t.Fatal(err)
				}
				if grant, err := readFrameForGrant(reader); err != nil || grant != (shimwire.LauncherCredentialReady{ID: cmd.ID, Challenge: "one-use", Ready: true}) || publications != 1 {
					t.Fatalf("missing retirement grant: %+v %v", grant, err)
				}
				state := launcherFirstState(tc.child)
				if tc.child == 0 {
					state.LastExit = &shimwire.LauncherExit{Generation: 1, Code: 143}
				}
				reply := shimwire.LauncherStartResult{ID: cmd.ID, Error: "candidate refused after retirement", Recovery: &held}
				if tc.ok {
					reply = shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: 2}
				}
				if !tc.delayed {
					state.LastStart = &reply
					if err := writer.WriteFrame(state); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := writer.WriteFrame(launcherFirstState(2)); err != nil {
						t.Fatal(err)
					}
					if tc.ok {
						// A delayed exit for the old writer can follow the new Child.
						if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 143}}); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := writer.WriteFrame(reply); err != nil {
					t.Fatal(err)
				}
				if tc.delayed {
					// The child waiter may close active.done first, returning a recovery
					// result while the independent m.state() frame has yet to be sent.
					synctest.Wait()
					select {
					case got := <-done:
						t.Fatalf("premature decision before fresh state (cached g1, next g%d): %v", tc.child, got)
					default:
					}
					if d.current(session) {
						t.Fatal("still using the cached child instead of requesting fresh state")
					}
					id := "owner"
					if tc.name == "result-first-wrong-launcher" {
						id = "successor"
					}
					next := reply
					if tc.name == "result-first-superseded-receipt" {
						next.ID = "later-command"
					}
					state.LastStart = &next
					_, _, newPeer := connect(id, state)
					defer newPeer.Close()
					t.Logf("reconnected owner=%s matched start=%t child generation=%d", id, next.ID == cmd.ID, tc.child)
				}
				select {
				case got := <-done:
					var rec *runtime.HarnessStartRecovery
					has := errors.As(got, &rec)
					unknown := errors.Is(got, runtime.ErrHarnessUnconfirmed)
					t.Logf("fresh g%d delayed=%t held=%t unknown=%t accepted=%t", tc.child, tc.delayed, has, unknown, got == nil)
					if has != (tc.want == "held") || unknown != (tc.want == "unknown") || (got == nil) != (tc.want == "success") || has && (rec.Receipt != held || rec.FailedGeneration != 2 || rec.LauncherID != "owner") {
						t.Fatalf("want %s, received %v", tc.want, got)
					}
				case <-time.After(time.Minute):
					t.Fatal("unresolved start")
				}
			})
		})
	}
}

func readFrameForGrant(reader *shimwire.Reader) (shimwire.Frame, error) {
	line, err := reader.ReadLine()
	if err != nil {
		return nil, err
	}
	return shimwire.Decode(line)
}
