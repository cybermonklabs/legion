package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestArchitectCleanupRetriesPastCachedStopRefusals(t *testing.T) {
	t.Parallel()
	r := &Runtime{launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second}
	connect := func() (*launcherconn.Session, *shimwire.Reader, *shimwire.Writer) {
		session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
		server, peer := net.Pipe()
		t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
		if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
			t.Fatal(err)
		}
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		reader, writer := shimwire.NewReader(peer), shimwire.NewWriter(peer)
		if err := writer.WriteFrame(launcherFirstState(7)); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the launcher to report generation 7", func() bool {
			state, ready := r.launchers.State(rootToken, "pod")
			return ready && state.Child != nil && state.Child.Generation == 7
		})
		return session, reader, writer
	}
	session, reader, writer := connect()
	ctx := t.Context()
	retry := r.retryIssuedStop(rootToken, "root", "pod", 7)
	cached := map[string]shimwire.LauncherStopResult{}
	for attempt := 1; attempt <= 3; attempt++ {
		stopped := make(chan error, 1)
		go func() {
			if attempt == 1 {
				stopped <- r.stopIssuedChild(ctx, rootToken, "pod", 7, errors.New("lost Start reply"))
				return
			}
			stopped <- retry(ctx)
		}()
		line, err := reader.ReadLine()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		stop, ok := frame.(shimwire.LauncherStop)
		if err != nil || !ok || stop.Generation != 7 || stop.GraceMs != 1000 || stop.ID == "" {
			t.Fatalf("attempt %d sent %+v, %v, want a stop of generation 7", attempt, frame, err)
		}
		reply, seen := cached[stop.ID]
		if !seen {
			reply = shimwire.LauncherStopResult{ID: stop.ID, OK: attempt == 3}
			if !reply.OK {
				reply.Error = "the generation did not exit"
			}
			cached[stop.ID] = reply
		}
		if err := writer.WriteFrame(reply); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the generation stop", stopped); (err == nil) != (attempt == 3) || seen {
			t.Fatalf("attempt %d returned %v, reused a cached refusal %t", attempt, err, seen)
		}
		if attempt == 1 {
			session.Close()
			_, reader, writer = connect()
		}
	}
	state, connected := r.launchers.State(rootToken, "pod")
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 7 {
		t.Fatalf("launcher state after the confirmed stop = %+v, connected %t", state, connected)
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 7, false) {
		t.Fatal("the successful stop reply was mistaken for a native scope observation")
	}
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 7}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 7 drained", func() bool {
		return r.launchers.NativeScopeEnded(rootToken, "pod", 7, false)
	})
	if r.launchers.NativeScopeEnded(rootToken, "replacement", 7, false) || r.launchers.NativeScopeEnded(rootToken, "pod", 8, false) {
		t.Fatal("the launcher reported a drain for another pod or generation")
	}
}

type launcherGrantConn struct {
	net.Conn
	releaseReadError <-chan struct{}
	deadlineErrors   chan<- error
	failAt           int
	writeGrant       func([]byte) (int, error)
	writes           int
}

func (c *launcherGrantConn) Read(data []byte) (int, error) {
	n, err := c.Conn.Read(data)
	if err != nil && c.releaseReadError != nil {
		<-c.releaseReadError
	}
	return n, err
}

func (c *launcherGrantConn) SetWriteDeadline(deadline time.Time) error {
	err := c.Conn.SetWriteDeadline(deadline)
	if err != nil && c.deadlineErrors != nil {
		c.deadlineErrors <- err
	}
	return err
}

func (c *launcherGrantConn) Write(data []byte) (int, error) {
	c.writes++
	if c.writes == c.failAt {
		return c.writeGrant(data)
	}
	return c.Conn.Write(data)
}

type launcherGrantContextWriter struct{ io.Writer }

func (w launcherGrantContextWriter) WriteContext(_ context.Context, data []byte) (int, error) {
	return w.Write(data)
}

func TestPreparedStartReadbackRequiresACompleteCredentialGrant(t *testing.T) {
	cmd, held, files := capturedReplacement(t)
	for _, tc := range []struct {
		name, fault string
		recoverHeld bool
	}{
		{"failed_write_deadline", "setup", false},
		{"oversize_grant", "oversize", false},
		{"zero_byte_timeout", "zero", false},
		{"truncated_grant_timeout", "partial", false},
		{"truncated_grant_without_error", "short", false},
		{"complete_grant_with_write_error", "full", false},
		{"held_recovery_after_truncated_grant", "partial", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				hello := shimwire.LauncherHello{
					PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
				}
				owner := d.Accept(workerToken, testTree, time.Time{}, hello)
				server, peer := net.Pipe()
				defer peer.Close()
				wire := &launcherGrantConn{Conn: server}
				deadlineErrors := make(chan error, 1)
				if tc.fault == "setup" {
					release := make(chan struct{})
					defer close(release)
					wire.releaseReadError, wire.deadlineErrors = release, deadlineErrors
				}
				type writeResult struct {
					n   int
					err error
				}
				frameSize, written := make(chan int, 1), make(chan writeResult, 1)
				wire.failAt = 2
				wire.writeGrant = func(data []byte) (int, error) {
					frameSize <- len(data)
					if tc.fault == "short" {
						data = data[:len(data)-1]
					}
					n, err := server.Write(data)
					if tc.fault == "full" && err == nil {
						err = io.ErrClosedPipe
					}
					written <- writeResult{n, err}
					return n, err
				}
				var dst io.Writer = wire
				if tc.fault == "short" {
					dst = launcherGrantContextWriter{wire}
				}
				go owner.ServeLauncher(wire, bufio.NewReader(wire), shimwire.NewWriter(dst))
				writer, reader := shimwire.NewWriter(peer), shimwire.NewReader(peer)
				send := func(frame shimwire.Frame) {
					t.Helper()
					if err := writer.WriteFrame(frame); err != nil {
						t.Fatal(err)
					}
				}
				send(launcherFirstState(1))
				<-owner.FirstState()
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				_ = peer.SetReadDeadline(time.Now().Add(time.Minute))
				publications := 0
				ctx = runtime.WithHarnessCredential(ctx, func(context.Context) error {
					publications++
					if tc.fault == "setup" {
						_ = server.Close()
					}
					return nil
				})
				done := make(chan error, 1)
				go func() { done <- d.StartChecked(ctx, workerToken, owner, cmd, files, nil) }()
				if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, cmd) {
					t.Fatalf("the launcher did not receive the captured ordinary Start: %T, %v", frame, err)
				}
				exit := &shimwire.LauncherExit{Generation: 1, Code: 143}
				send(shimwire.LauncherState{LastExit: exit})
				challenge := shimwire.LauncherStartResult{ID: cmd.ID, Challenge: strings.Repeat("c", 32), StoppedGeneration: 1}
				if tc.fault == "oversize" {
					size, err := shimwire.FrameLen(challenge)
					if err != nil {
						t.Fatal(err)
					}
					challenge.Challenge += strings.Repeat("c", shimwire.MaxFrameBytes-size)
				}
				grant := shimwire.LauncherCredentialReady{ID: cmd.ID, Challenge: challenge.Challenge, Ready: true, GitHub: files}
				send(challenge)

				var prefix []byte
				switch tc.fault {
				case "setup":
					if err := <-deadlineErrors; !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("grant deadline setup on the closed socket returned %v", err)
					}
					t.Log("deadline setup failed before any grant write")
				case "oversize":
					size, err := shimwire.FrameLen(grant)
					if err != nil || size <= shimwire.MaxFrameBytes {
						t.Fatalf("the outgoing grant must exceed the frame limit: %d, %v", size, err)
					}
					t.Logf("the admitted challenge requires a %d-byte grant, over the frame limit", size)
				default:
					size := <-frameSize
					wantBytes := 0
					var wantErr error = os.ErrDeadlineExceeded
					switch tc.fault {
					case "full":
						wantBytes, wantErr = size, io.ErrClosedPipe
						if frame, err := readFrameForGrant(reader); err != nil || !reflect.DeepEqual(frame, grant) {
							t.Fatalf("the launcher did not receive the full credential grant: %T, %v", frame, err)
						}
					case "partial", "short":
						wantBytes = size - 1
						prefix = make([]byte, wantBytes)
						if _, err := io.ReadFull(peer, prefix); err != nil {
							t.Fatal(err)
						}
						if frame, err := shimwire.Decode(prefix); err != nil || !reflect.DeepEqual(frame, grant) {
							t.Fatalf("the prefix must contain the complete grant body without the newline: %T, %v", frame, err)
						}
					}
					switch tc.fault {
					case "zero", "partial":
						if err := server.SetWriteDeadline(time.Now()); err != nil {
							t.Fatal(err)
						}
					case "short":
						wantErr = nil
					}
					got := <-written
					if got.n != wantBytes || !errors.Is(got.err, wantErr) {
						t.Fatalf("wrote %d of %d bytes with %v, want %d with %v", got.n, size, got.err, wantBytes, wantErr)
					}
					t.Logf("transport wrote %d of %d credential bytes and returned %v", got.n, size, got.err)
					if tc.fault == "short" {
						_ = peer.Close()
					}
				}
				if frame, err := readFrameForGrant(shimwire.NewReader(io.MultiReader(bytes.NewReader(prefix), peer))); frame != nil ||
					!errors.Is(err, io.EOF) && !(tc.fault == "short" && errors.Is(err, io.ErrClosedPipe)) {
					t.Fatalf("the old connection did not end without another grant: %T, %v", frame, err)
				}
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatalf("decided the ordinary start before reading the reconnected launcher: %v", got)
				default:
				}
				next := d.Accept(workerToken, testTree, time.Time{}, hello)
				reconnected, remote := net.Pipe()
				defer remote.Close()
				go next.ServeLauncher(reconnected, bufio.NewReader(reconnected), shimwire.NewWriter(reconnected))
				saved := launcherFirstState(2)
				saved.LastExit = exit
				saved.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, OK: true, RunningGeneration: 2}
				if tc.recoverHeld {
					saved.Child = nil
					saved.LastStart = &shimwire.LauncherStartResult{ID: cmd.ID, RetiredGeneration: 1, Error: "the credential grant was interrupted", Recovery: &held}
				}
				if err := shimwire.NewWriter(remote).WriteFrame(saved); err != nil {
					t.Fatal(err)
				}
				got := <-done
				if publications != 1 {
					t.Fatalf("publication ran %d times, want only once after the genuine stop", publications)
				}
				if tc.fault == "setup" || tc.fault == "oversize" {
					if wire.writes != 1 {
						t.Fatalf("the socket saw %d writes, want only the ordinary Start", wire.writes)
					}
				}
				switch {
				case tc.recoverHeld:
					var recovery *runtime.HarnessStartRecovery
					if !errors.As(got, &recovery) || recovery.Receipt != held || recovery.LauncherID != hello.LauncherID ||
						recovery.Claim != workerToken || recovery.PodUID != hello.PodUID || recovery.FailedGeneration != 2 {
						t.Fatalf("did not retain the authenticated held executable: %v", got)
					}
				case tc.fault == "full":
					if got != nil {
						t.Fatalf("did not recover success after the full credential grant: %v", got)
					}
				default:
					if !errors.Is(got, runtime.ErrHarnessUnconfirmed) {
						t.Fatalf("same-launcher readback accepted planted success after the incomplete grant: %v", got)
					}
				}
				_ = remote.SetReadDeadline(time.Now().Add(time.Millisecond))
				if frame, err := readFrameForGrant(shimwire.NewReader(remote)); err == nil {
					t.Fatalf("readback sent an unexpected %T", frame)
				}
			})
		})
	}
}

func TestPreparedRefusalRequiresEvidence(t *testing.T) {
	t.Parallel()
	recovery := shimwire.LauncherHarnessRecovery{ID: "executable", StoppedGeneration: 1,
		Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
	for _, tc := range []struct {
		name    string
		running uint64
		result  shimwire.LauncherStartResult
		want    string
		drop    bool
		report  string
	}{
		{"stop signal failed with live prior", 1, shimwire.LauncherStartResult{Error: "signal failed"}, "unknown", false, ""},
		{"missing session without a stop receipt", 0, shimwire.LauncherStartResult{Session: shimwire.SessionGone, Error: "missing"}, "unknown", false, ""},
		{"absent preserved client", 0, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "unknown", false, ""},
		{"wrong prior", 3, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "unknown", false, ""},
		{"recovery contradicts a live client", 1, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "unknown", false, ""},
		{"two owners", 1, shimwire.LauncherStartResult{Recovery: &recovery, PreservedGeneration: 1, Error: "refused"}, "unknown", true, ""},
		{"running and failed", 0, shimwire.LauncherStartResult{Recovery: &recovery, RunningGeneration: 2, Error: "refused"}, "unknown", true, ""},
		{"unmatched stopped generation", 0, shimwire.LauncherStartResult{StoppedGeneration: 3, Recovery: &recovery, Error: "refused"}, "unknown", true, ""},
		{"confirmed prior", 1, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "preserved", false, ""},
		{"confirmed retirement", 0, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "recovery", false, "matching"},
		{"missing recovery report", 0, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "unknown", false, ""},
		{"wrong recovery command", 0, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "unknown", false, "other command"},
		{"wrong recovery receipt", 0, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "unknown", false, "other receipt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := testLaunchers()
				s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true})
				server, peer := net.Pipe()
				defer server.Close()
				defer peer.Close()
				go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				w := shimwire.NewWriter(peer)
				if err := w.WriteFrame(launcherFirstState(1)); err != nil {
					t.Fatal(err)
				}
				<-s.FirstState()
				c := shimwire.LauncherStart{ID: "attempt", Generation: 2, PreparedHarness: "candidate", Argv: []string{"agent"}, Replace: &shimwire.LauncherStop{ID: "stop", Generation: 1}}
				published := false
				bounded, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				ctx := runtime.WithHarnessCredential(bounded, func(context.Context) error { published = true; return nil })
				done := make(chan error, 1)
				go func() { done <- d.StartChecked(ctx, workerToken, s, c, nil, nil) }()
				if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
					t.Fatal(err)
				}
				answer := tc.result
				answer.ID = c.ID
				state := launcherFirstState(tc.running)
				if tc.report != "" {
					saved := answer
					switch tc.report {
					case "other command":
						saved.ID += "-other"
					case "other receipt":
						other := *saved.Recovery
						other.ID += "-other"
						saved.Recovery = &other
					}
					state.LastStart = &saved
				}
				if err := w.WriteFrame(state); err != nil {
					t.Fatal(err)
				}
				if err := w.WriteFrame(answer); err != nil {
					t.Fatal(err)
				}
				if tc.drop {
					synctest.Wait()
					select {
					case err := <-done:
						t.Fatalf("an invalid refusal ended the exchange before its deadline: %v", err)
					default:
					}
				}
				err := <-done
				if published || (tc.want == "preserved") != errors.As(err, new(*runtime.HarnessStartPreserved)) ||
					(tc.want == "recovery") != errors.As(err, new(*runtime.HarnessStartRecovery)) ||
					(tc.want == "unknown") != errors.Is(err, runtime.ErrHarnessUnconfirmed) {
					t.Fatalf("wanted %s without publication, got %v (published=%t)", tc.want, err, published)
				}
			})
		})
	}
}

func TestPreparedGitHubHandoffWithNoPublicationCallbackSendsNoStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{
			PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true, CredentialWait: true, GitHubFileHandoff: true,
		})
		server, peer := net.Pipe()
		defer peer.Close()
		go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		if err := shimwire.NewWriter(peer).WriteFrame(launcherFirstState(1)); err != nil {
			t.Fatal(err)
		}
		<-s.FirstState()
		command := shimwire.LauncherStart{
			ID: "attempt", Generation: 2, PreparedHarness: "prepared", Argv: []string{"agent"},
			Replace: &shimwire.LauncherStop{ID: "retire", Generation: 1, GraceMs: 1000}, AwaitCredential: true,
			GitHubCredential: &shimwire.LauncherGitHubCredential{
				HostsFile: "owner/hosts.yml", TokenDigest: shimwire.GitHubTokenDigest("fixture"), WaitMs: 1000, AfterStop: true,
			},
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_ = peer.SetReadDeadline(time.Now().Add(time.Second))
		done := make(chan error, 1)
		go func() { done <- d.StartChecked(ctx, workerToken, s, command, nil, nil) }()
		if _, err := shimwire.NewReader(peer).ReadLine(); err == nil {
			t.Fatal("the launch was sent without a retirement publication callback")
		}
		if err := <-done; err != runtime.ErrHarnessUnconfirmed {
			t.Fatalf("the missing callback was not rejected before launch: %v", err)
		}
	})
}

func TestNoReconnectCannotConfirmAPreparedStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true})
		server, peer := net.Pipe()
		defer peer.Close()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		if err := shimwire.NewWriter(peer).WriteFrame(launcherFirstState(1)); err != nil {
			t.Fatal(err)
		}
		<-session.FirstState()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- d.StartChecked(ctx, workerToken, session, shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "verified", Replace: &shimwire.LauncherStop{ID: "old", Generation: 1}}, nil, nil)
		}()
		if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := <-done; !errors.Is(err, runtime.ErrHarnessUnconfirmed) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("without a reconnect neither client can be presumed alive: %v", err)
		}
	})
}

func TestPreparedOutcomeAfterRequestDeadlineUsesOnlyTheSameLauncher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  string
		child uint64
	}{
		{"old writer still running", "preserved", 1},
		{"stopped writer held", "recovery", 0},
		{"successful replacement", "started", 2},
		{"different launcher", "unknown", 1},
		{"stale receipt", "unknown", 0},
		{"no active child or receipt", "unknown", 0},
		{"contradictory stop receipt", "unknown", 1},
		{"contradictory success", "unknown", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := testLaunchers()
			connect := func(id string, state shimwire.LauncherState) (*launcherconn.Session, net.Conn) {
				s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true})
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
				go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				if err := shimwire.NewWriter(peer).WriteFrame(state); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "launcher state", s.FirstState())
				return s, peer
			}
			s, peer := connect("owner", launcherFirstState(1))
			command := shimwire.LauncherStart{ID: "replacement", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "held",
				Replace: &shimwire.LauncherStop{ID: "stop", Generation: 1}}
			ctx, cancel := context.WithCancelCause(t.Context())
			done := make(chan error, 1)
			go func() { done <- d.StartChecked(ctx, workerToken, s, command, nil, nil) }()
			if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
				t.Fatal(err)
			}
			cancel(context.DeadlineExceeded)
			if _, err := shimwire.NewReader(peer).ReadLine(); err == nil {
				t.Fatal("the old transport sent another command")
			}
			id := "owner"
			if tc.name == "different launcher" {
				id = "other"
			}
			state := launcherFirstState(tc.child)
			if tc.kind == "recovery" || tc.name == "stale receipt" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, Error: "startup failed", Recovery: &shimwire.LauncherHarnessRecovery{
					ID: "held-old", StoppedGeneration: 1, Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}}
				if tc.name == "stale receipt" {
					state.LastStart.ID = "unrelated"
				}
			}
			if tc.kind == "started" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: 2}
			}
			if tc.name == "contradictory stop receipt" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, Recovery: &shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: 1}}
			}
			if tc.name == "contradictory success" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: 2, PreservedGeneration: 1}
			}
			connect(id, state)
			err := testwait.Receive(t, "reconcile old generation", done)
			var old *runtime.HarnessStartPreserved
			var recover *runtime.HarnessStartRecovery
			if (tc.kind == "preserved") != errors.As(err, &old) || (tc.kind == "recovery") != errors.As(err, &recover) ||
				(tc.kind == "started") != (err == nil) || (tc.kind == "unknown") != errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatalf("expected %s, got %v", tc.kind, err)
			}
		})
	}
}

func TestTheStopOfAnUnansweredStartWaitsForItsLauncherUntilLaunchersCanNoLongerConnect(t *testing.T) {
	t.Parallel()
	t.Run("a launcher that connects after the launch and the daemon's supervision ended gets the stop", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			supervising, halt := context.WithCancel(context.Background())
			halt()
			launchersClosed := make(chan struct{})
			r := &Runtime{launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second,
				lifetime: supervising, launchersClosed: launchersClosed}
			stopped := stopUnansweredStart(r)
			synctest.Wait()
			stillStopping(t, stopped, "before any launcher connected, while launchers can still connect")

			answer := make(chan struct{})
			stops := heldStops(t, r, answer)
			select {
			case <-stops:
			case err := <-stopped:
				t.Fatalf("the stop returned %v without reaching the launcher that connected", err)
			}
			close(launchersClosed)
			synctest.Wait()
			stillStopping(t, stopped, "before its launcher answered the stop it was sent")
			close(answer)
			if err := <-stopped; err != nil {
				t.Fatalf("stopIssuedChild = %v, want nil once its launcher answered the stop of generation 7", err)
			}
		})
	})
	t.Run("the wait for a launcher ends once launchers can no longer connect", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			launchersClosed := make(chan struct{})
			r := &Runtime{launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second, launchersClosed: launchersClosed}
			stopped := stopUnansweredStart(r)
			synctest.Wait()
			stillStopping(t, stopped, "while launchers can still connect")

			close(launchersClosed)
			synctest.Wait()
			select {
			case err := <-stopped:
				if err == nil || !strings.Contains(err.Error(), "stop generation 7, which its unanswered Start may have begun") ||
					!strings.Contains(err.Error(), "did not connect") || !errors.Is(err, context.Canceled) {
					t.Fatalf("stopIssuedChild = %v, want the stop of generation 7 failed as no launcher connected", err)
				}
			default:
				t.Errorf("the stop still waits for a launcher after launchers can no longer connect, up to its bound of %v", r.bootTimeout+r.terminationGrace)
				<-stopped
			}
		})
	})
}

func stopUnansweredStart(r *Runtime) <-chan error {
	launch, endLaunch := context.WithCancel(context.Background())
	endLaunch()
	stopped := make(chan error, 1)
	go func() { stopped <- r.stopIssuedChild(launch, rootToken, "pod", 7, errors.New("lost Start reply")) }()
	return stopped
}

func stillStopping(t *testing.T, stopped <-chan error, when string) {
	t.Helper()
	select {
	case err := <-stopped:
		t.Fatalf("the stop of the unanswered Start returned %v %s", err, when)
	default:
	}
}

func heldStops(t *testing.T, r *Runtime, answer <-chan struct{}) <-chan shimwire.LauncherStop {
	t.Helper()
	session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	reader, writer := shimwire.NewReader(peer), shimwire.NewWriter(peer)
	stops, ended := make(chan shimwire.LauncherStop, 1), t.Context().Done()
	go func() {
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			stop, ok := frame.(shimwire.LauncherStop)
			if err != nil || !ok || stop.Generation != 7 {
				continue
			}
			stops <- stop
			select {
			case <-answer:
			case <-ended:
				return
			}
			if writer.WriteFrame(shimwire.LauncherStopResult{ID: stop.ID, OK: true}) != nil {
				return
			}
		}
	}()
	if err := writer.WriteFrame(launcherFirstState(7)); err != nil {
		t.Fatal(err)
	}
	return stops
}

func TestServeLeakCheckWithoutALauncherIsNoLeakCheckRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setting leakguard.Setting
		source  LeakCheckReader
	}{
		"a deployment that names no check": {setting: leakguard.Setting{}},
		"a deployment that names one":      {setting: testLeakCheck, source: servedLeakCheck()},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now())
			defer cancel()
			launchers := testLaunchers()
			launchers.leakCheckSetting, launchers.leakCheck = tc.setting, tc.source
			prepared := false
			session, err := launchers.serveLeakCheck(ctx, workerToken, "pod", func(_ *launcherconn.Session, served leakguard.Served) (string, error) {
				prepared = true
				return served.ManifestSHA256, nil
			})
			if session != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("serveLeakCheck with no launcher = (%p, %v), want no session and the deadline it ran out on", session, err)
			}
			if cause := runtime.LeakCheckCause(err); cause != "" {
				t.Fatalf("serveLeakCheck with no launcher failed with %v carrying the leak-check cause %q, want none", err, cause)
			}
			if prepared {
				t.Fatal("serveLeakCheck prepared a record before a launcher session existed")
			}
		})
	}
}

func TestAnEarlierLaunchersRestoreReportIsDroppedAndLeavesTheConnection(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	launchers := newLaunchers(testLeakCheck, nil, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(logs, nil)))
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	for _, report := range []shimwire.LauncherRestored{
		{ID: "restore-sequence-1", Release: 9, OK: true},
		{ID: "restore-sequence-2", Release: 10, Error: "the saved work's base commit is gone"},
	} {
		if err := writer.WriteFrame(report); err != nil {
			t.Fatalf("write the earlier launcher's restore report: %v", err)
		}
	}
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 4}}); err != nil {
		t.Fatalf("write the state frame after the reports: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.State(workerToken, "pod")
		return connected && state.Child != nil && state.Child.Generation == 4
	}) {
		state, connected := launchers.State(workerToken, "pod")
		t.Fatalf("after an earlier launcher's restore reports the launcher is connected=%t state=%+v, want the connection still serving", connected, state)
	}
	const line = "an earlier launcher reported a restore of a released workspace's saved work"
	if said := strings.Count(logs.String(), line); said != 2 {
		t.Errorf("the daemon logged %d lines saying %q, want one for each of the two reports: %s", said, line, logs.String())
	}
	if warned := strings.Count(logs.String(), "level=WARN"); warned != 1 {
		t.Errorf("the daemon logged %d warnings, want one, for the restore that failed: %s", warned, logs.String())
	}
}

func TestALaterGenerationProvesTheEarlierOneDrained(t *testing.T) {
	t.Parallel()
	r := &Runtime{launchers: testLaunchers(), bootTimeout: 5 * time.Second, terminationGrace: time.Second}
	session := r.launchers.Accept(rootToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 3, PID: 7}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 3 running", func() bool {
		state, ok := r.launchers.State(rootToken, "pod")
		return ok && state.Child != nil
	})
	if !r.launchers.NativeScopeEnded(rootToken, "pod", 2, false) {
		t.Error("generation 3 runs, so generation 2 of the same agent drained before it began, and still counts as running")
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 3, false) {
		t.Error("generation 3 runs, and counts as drained")
	}
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 3}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher reports generation 3 drained", func() bool {
		return r.launchers.NativeScopeEnded(rootToken, "pod", 3, false)
	})
	if !r.launchers.NativeScopeEnded(rootToken, "pod", 2, false) {
		t.Error("task B's generation 3 has started and drained, and task A still waits for generation 2 of the same agent")
	}
	if r.launchers.NativeScopeEnded(rootToken, "pod", 4, false) {
		t.Error("generation 4 has not run, and counts as drained")
	}
}
