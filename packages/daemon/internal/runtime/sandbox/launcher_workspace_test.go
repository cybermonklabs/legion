package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOnlyALauncherThatSaysItReadsAWorkspaceIsAskedToReadIt(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	serve := func(token claim.Token, hello shimwire.LauncherHello) (*launcherSession, net.Conn) {
		t.Helper()
		session := launchers.accept(token, testTree, time.Time{}, hello)
		server, peer := net.Pipe()
		t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
			t.Fatalf("write the launcher's state: %v", err)
		}
		return session, peer
	}
	reader := claim.Token("legion-legion-legion-208-planner")
	serve(workerToken, shimwire.LauncherHello{PodUID: "pod-a", LauncherID: "older"})
	serve(claim.Token("legion-legion-legion-208-architect"), shimwire.LauncherHello{PodUID: "pod-b", LauncherID: "other-pod", ReadsWorkspace: true})
	session, peer := serve(reader, shimwire.LauncherHello{PodUID: "pod-a", LauncherID: "reader", ReadsWorkspace: true})

	chosen := testwait.Until(t, "a launcher of pod-a that says it reads a workspace", func() (*launcherSession, bool) {
		s, _ := launchers.podLaunchers(testTree, "pod-a")
		return s, s != nil
	})
	if chosen != session {
		t.Fatalf("the launcher asked to read pod-a's workspace = %v, want the one of pod-a that said it reads one (%s)", chosen, reader)
	}
	if none, _ := launchers.podLaunchers(testTree, "pod-c"); none != nil {
		t.Fatalf("a pod with no launcher was given launcher %s to read through", none.token)
	}

	answered := make(chan error, 1)
	go func() {
		frames := shimwire.NewReader(bufio.NewReader(peer))
		line, err := frames.ReadLine()
		if err != nil {
			answered <- err
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			answered <- err
			return
		}
		request, ok := frame.(shimwire.WorkspaceWork)
		if !ok {
			answered <- &unexpectedFrame{frame}
			return
		}
		answered <- shimwire.NewWriter(peer).WriteFrame(shimwire.WorkspaceWorkResult{ID: request.ID, OK: true,
			Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Count: 0, SideHeads: true})
	}()
	ctx := testwait.Context(t)
	answer, _, err := launchers.requestSession(ctx, chosen, shimwire.WorkspaceWork{ID: "read-1", Issue: testTree, TimeoutMs: 1000}, "read-1")
	if err != nil {
		t.Fatalf("the read through the launcher: %v", err)
	}
	if err := <-answered; err != nil {
		t.Fatalf("the launcher's side of the read: %v", err)
	}
	if result, ok := answer.(shimwire.WorkspaceWorkResult); !ok || !result.OK || result.ID != "read-1" {
		t.Fatalf("the answer = %#v, want the launcher's result of read-1", answer)
	}
}

func TestPodWorkspaceSaveStatusRequiresLauncherCapability(t *testing.T) {
	t.Parallel()
	for _, capable := range []bool{false, true} {
		t.Run(fmt.Sprintf("capable=%t", capable), func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			pod := loc.Sandbox.PodUID
			name := g.r.sandboxOf(workerToken)
			g.update(g.pod(name), func(p *corev1.Pod) { p.Labels[labelWorkspace] = workspaceVirtual })
			g.eventually("the issue pod's virtual workspace label", func() bool {
				p := g.r.storedPod(name)
				return p != nil && p.Labels[labelWorkspace] == workspaceVirtual
			})
			wire, err := (shimwire.LauncherHello{
				Token: string(workerToken), Sandbox: name, Role: string(claim.RoleImplementer),
				PodUID: pod, LauncherID: "test-launcher", ReadsWorkspace: true, ReadsWorkspaceSave: capable,
			}).MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			hello, err := shimwire.Decode(wire)
			if err != nil {
				t.Fatal(err)
			}
			session := g.r.launchers.accept(workerToken, testTree, time.Time{}, hello.(shimwire.LauncherHello))
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			select {
			case <-session.ready:
			case <-ctx.Done():
				t.Fatal("launcher did not finish its handshake")
			}
			seen := make(chan bool, 1)
			go func() {
				line, err := shimwire.NewReader(bufio.NewReader(peer)).ReadLine()
				seen <- err == nil
				if err != nil {
					return
				}
				frame, err := shimwire.Decode(line)
				if request, ok := frame.(shimwire.WorkspaceSaveStatus); err == nil && ok {
					_ = shimwire.NewWriter(peer).WriteFrame(shimwire.WorkspaceSaveStatusResult{
						ID: request.ID, State: shimwire.WorkspaceSaveStored,
					})
				}
			}()
			gotPod, state, err := g.r.PodWorkspaceSaveStatus(ctx, testTree, pod)
			_ = peer.Close()
			if sent := <-seen; sent != capable {
				t.Fatalf("launcher advertised save status %t, frame received %t", capable, sent)
			}
			if capable {
				if err != nil || gotPod != pod || state != shimwire.WorkspaceSaveStored {
					t.Fatalf("capable launcher returned pod %q, state %q, %v", gotPod, state, err)
				}
			} else if err == nil || gotPod != pod || state != "" {
				t.Fatalf("older launcher returned pod %q, state %q, %v, want unavailable without a request", gotPod, state, err)
			}
		})
	}
}

func readThroughALauncher(t *testing.T, answer shimwire.WorkspaceWorkResult, allHeads bool, budget ...time.Duration) (runtime.WorkspaceWork, time.Duration, error) {
	t.Helper()
	launchers := testLaunchers()
	session := launchers.accept(claim.Token("legion-legion-legion-208-planner"), testTree, time.Time{},
		shimwire.LauncherHello{PodUID: "pod-a", LauncherID: "reader", ReadsWorkspace: true})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatalf("write the launcher's state: %v", err)
	}
	testwait.Eventually(t, "pod-a's launcher that reads a workspace", func() bool {
		reader, _ := launchers.podLaunchers(testTree, "pod-a")
		return reader != nil
	})
	answered := make(chan error, 1)
	asked := make(chan int, 1)
	go func() {
		line, err := shimwire.NewReader(bufio.NewReader(peer)).ReadLine()
		if err != nil {
			answered <- err
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			answered <- err
			return
		}
		request, ok := frame.(shimwire.WorkspaceWork)
		if !ok {
			answered <- &unexpectedFrame{frame}
			return
		}
		if request.AllHeads != allHeads {
			t.Errorf("launcher was asked for allHeads=%t, want %t", request.AllHeads, allHeads)
		}
		asked <- request.TimeoutMs
		result := answer
		result.ID = request.ID
		answered <- shimwire.NewWriter(peer).WriteFrame(result)
	}()
	ctx := testwait.Context(t)
	if len(budget) != 0 {
		ctx = runtime.WithWorkspaceReadBudget(ctx, budget[0])
	}
	work, err := (&Runtime{launchers: launchers, slowCommandTimeout: testSlowCommandTimeout}).launcherWorkspaceWork(ctx, testTree, "pod-a", allHeads, nil)
	if err != nil {
		_ = peer.Close()
	}
	if sent := <-answered; sent != nil {
		t.Fatalf("the launcher's side of the read: %v", sent)
	}
	return work, time.Duration(<-asked) * time.Millisecond, err
}

func TestALauncherThatRefusesTheReadIsAReadThatCouldNotBeMade(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, tc := range []struct {
		name     string
		answer   shimwire.WorkspaceWorkResult
		allHeads bool
		says     []string
	}{
		{"a_refusal", shimwire.WorkspaceWorkResult{OK: false, Error: "jj answered: the working copy is stale"}, false, []string{"the launcher refused", "the working copy is stale"}},
		{"control:_a_read_that_found_work", shimwire.WorkspaceWorkResult{OK: true, Head: commit, Count: 1, Commits: []string{commit}}, false, nil},
		{"a_launcher_affirmed_only_ordinary_scope", shimwire.WorkspaceWorkResult{OK: true, Head: commit, SideHeads: true}, true, []string{"did not affirm"}},
		{"control:_an_all_head_read_that_found_work", shimwire.WorkspaceWorkResult{OK: true, Head: commit, Count: 1, Commits: []string{commit}, AllHeads: true}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, _, err := readThroughALauncher(t, tc.answer, tc.allHeads)
			if work.PodUID != "pod-a" {
				t.Fatalf("the read names pod %q, want pod-a, the pod it read", work.PodUID)
			}
			if tc.says != nil {
				for _, part := range tc.says {
					if err == nil || !strings.Contains(err.Error(), part) {
						t.Fatalf("the read of a launcher that refused or did not affirm its scope = %+v, %v; want an error that says %q", work, err, part)
					}
				}
				if work.HoldsWork() || work.Count != 0 {
					t.Fatalf("the refused read answered work %+v, want none", work)
				}
				return
			}
			if err != nil || !work.HoldsWork() || work.Count != 1 || work.Head != commit {
				t.Fatalf("the read of a launcher that found one commit = %+v, %v; want that commit", work, err)
			}
		})
	}
}

func TestALauncherIsAskedToReadWithinTheSlowCommandBudget(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, allHeads := range []bool{false, true} {
		if _, budget, err := readThroughALauncher(t, shimwire.WorkspaceWorkResult{OK: true, Head: commit, AllHeads: allHeads, SideHeads: true}, allHeads); err != nil || budget != testSlowCommandTimeout {
			t.Fatalf("allHeads=%t: launcher read budget %v, error %v, want %v", allHeads, budget, err, testSlowCommandTimeout)
		}
	}
}

func TestWorkspaceReadRequiresSideHeadCoverageBeforeACleanAnswer(t *testing.T) {
	t.Parallel()
	const head = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, tc := range []struct {
		name     string
		extra    string
		wantErr  bool
		wantWork bool
	}{
		{name: "old clean read", wantErr: true},
		{name: "old read finding a change", extra: `,"changed":true`, wantWork: true},
		{name: "old read finding a commit", extra: `,"count":1`, wantWork: true},
		{name: "new clean read", extra: `,"sideHeads":true`},
		{name: "old all-head read", extra: `,"allHeads":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := fmt.Sprintf(`{"type":"workspace-work-result","id":"read","ok":true,"head":%q%s}`, head, tc.extra)
			frame, err := shimwire.Decode([]byte(line))
			if err != nil {
				t.Fatalf("decode %s: %v", line, err)
			}
			work, refused, err := runtime.WorkspaceWorkOf(frame.(shimwire.WorkspaceWorkResult))
			if (err != nil) != tc.wantErr || refused != "" || work.HoldsWork() != tc.wantWork {
				t.Fatalf("read %s = %+v, refusal %q, error %v; want error %t and work %t", tc.name, work, refused, err, tc.wantErr, tc.wantWork)
			}
		})
	}
	request := shimwire.WorkspaceWork{ID: "read", Issue: "LEGION-208", TimeoutMs: 1000}
	answer, refused := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		return head, false, nil, nil
	})
	if refused != nil {
		t.Fatalf("a successful read was refused: %v", refused)
	}
	if _, why, err := runtime.WorkspaceWorkOf(answer); err != nil || why != "" {
		t.Fatalf("a current reader's clean answer was not accepted: %q, %v", why, err)
	}
}

func TestAnOldLauncherFallsBackToTheAllHeadRead(t *testing.T) {
	t.Parallel()
	const head = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, affirm := range []bool{false, true} {
		t.Run(fmt.Sprintf("all-head scope affirmed=%t", affirm), func(t *testing.T) {
			launchers := testLaunchers()
			session := launchers.accept(claim.Token("legion-legion-legion-208-planner"), testTree, time.Time{},
				shimwire.LauncherHello{PodUID: "pod-a", LauncherID: "reader", ReadsWorkspace: true})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the pod's workspace reader", func() bool {
				reader, _ := launchers.podLaunchers(testTree, "pod-a")
				return reader != nil
			})
			answered := make(chan error, 1)
			go func() {
				reader := shimwire.NewReader(bufio.NewReader(peer))
				writer := shimwire.NewWriter(peer)
				for _, allHeads := range []bool{false, true} {
					line, err := reader.ReadLine()
					if err != nil {
						answered <- err
						return
					}
					frame, err := shimwire.Decode(line)
					if err != nil {
						answered <- err
						return
					}
					request, ok := frame.(shimwire.WorkspaceWork)
					if !ok || request.AllHeads != allHeads {
						answered <- fmt.Errorf("read request = %#v, want allHeads=%t", frame, allHeads)
						return
					}
					reply := shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head}
					if allHeads {
						if affirm {
							reply.AllHeads, reply.Count, reply.Commits = true, 1, []string{head}
						} else {
							reply.SideHeads = true
						}
					}
					if err := writer.WriteFrame(reply); err != nil {
						answered <- err
						return
					}
				}
				answered <- nil
			}()
			work, err := (&Runtime{launchers: launchers, slowCommandTimeout: testSlowCommandTimeout}).
				launcherWorkspaceWork(testwait.Context(t), testTree, "pod-a", false, nil)
			_ = peer.Close()
			if sent := <-answered; sent != nil {
				t.Fatalf("the launcher answered: %v", sent)
			}
			if affirm {
				if err != nil || work.PodUID != "pod-a" || work.Head != head || work.Count != 1 || !slices.Equal(work.Commits, []string{head}) {
					t.Fatalf("the all-head read = %+v, %v; want commit %s in pod-a", work, err, head)
				}
			} else if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) {
				t.Fatalf("the launcher did not affirm its all-head read, but answered %+v, %v; want an ordinary failed read", work, err)
			}
		})
	}
}

func TestRoundReadBudgetReachesTheLauncher(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, allHeads := range []bool{false, true} {
		work, budget, err := readThroughALauncher(t, shimwire.WorkspaceWorkResult{OK: true, Head: commit, AllHeads: allHeads, Changed: true}, allHeads, 2*testSlowCommandTimeout)
		if err != nil || !work.HoldsWork() || budget != 2*testSlowCommandTimeout {
			t.Fatalf("allHeads=%t: work=%+v, budget=%v, error=%v", allHeads, work, budget, err)
		}
	}
}

func TestAReadOfAPodTheRuntimeCannotNameOrHoldsNoneOfIsAReadThatCouldNotBeMade(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	for _, tc := range []struct{ name, issue, says string }{
		{"a_pod_the_runtime_cannot_name", "no key", "the runtime cannot say which pod holds it"},
		{"no_pod", "LEGION-999", "the runtime holds no pod of the issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, err := g.r.PodWorkspaceWork(ctx, tc.issue, false, nil)
			if err == nil || !strings.Contains(err.Error(), tc.says) || work.PodUID != "" || work.HoldsWork() || work.Head != "" {
				t.Fatalf("the read of %q = %+v, %v; want an error that says %q and names no pod", tc.issue, work, err, tc.says)
			}
			if errors.Is(err, runtime.ErrNoWorkspaceReader) {
				t.Fatalf("the read of %q = %v, want an ordinary error: the runtime knows no pod to have no reader", tc.issue, err)
			}
		})
	}
	t.Run("control:_a_pod_whose_launcher_reads_no_workspace", func(t *testing.T) {
		loc := g.spawn(workerSpec(t))
		pod := loc.Sandbox.PodUID
		work, err := g.r.PodWorkspaceWork(ctx, testTree, false, nil)
		var noReader *runtime.NoWorkspaceReaderError
		if !errors.As(err, &noReader) || noReader.PodUID != pod || work.PodUID != pod || work.HoldsWork() {
			t.Fatalf("the read of %s = %+v, %v; want a NoWorkspaceReaderError that names its pod %s", testTree, work, err, pod)
		}
	})
}

func readingLauncher(t *testing.T, g *rig, token claim.Token, podUID string) *atomic.Int32 {
	t.Helper()
	session := g.r.launchers.accept(token, testTree, time.Time{},
		shimwire.LauncherHello{LauncherID: "reader-" + string(token), PodUID: podUID, ReadsWorkspace: true})
	server, client := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = client.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	reads := &atomic.Int32{}
	go func() {
		writer := shimwire.NewWriter(client)
		if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
			return
		}
		frames := shimwire.NewReader(bufio.NewReader(client))
		for {
			line, err := frames.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			if read, ok := frame.(shimwire.WorkspaceWork); ok {
				reads.Add(1)
				_ = writer.WriteFrame(shimwire.WorkspaceWorkResult{ID: read.ID, OK: true, Head: strings.Repeat("f", 40), Changed: true})
			}
		}
	}()
	testwait.Eventually(t, "the launcher of pod "+podUID+" that reads a workspace", func() bool {
		reader, _ := g.r.launchers.podLaunchers(testTree, podUID)
		return reader == session
	})
	return reads
}

func TestAPodNoRoleRunsInWithNoReadingLauncherIsANoWorkspaceReaderError(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	pod := tester.Sandbox.PodUID
	if reviewer.Sandbox.PodUID != pod {
		t.Fatalf("the reviewer runs in pod %s and the tester in %s, want the issue's one pod", reviewer.Sandbox.PodUID, pod)
	}
	for _, allHeads := range []bool{false, true} {
		work, err := g.r.PodWorkspaceWork(g.ctx, testTree, allHeads, nil)
		if work.HoldsWork() || work.PodUID != pod {
			t.Fatalf("allHeads=%t: the read = %+v, want no work, in pod %s", allHeads, work, pod)
		}
		for name, got := range map[string]error{"the runtime's error": err, "a caller's wrap": fmt.Errorf("outbox: check the release: %w", err)} {
			var noReader *runtime.NoWorkspaceReaderError
			if !errors.As(got, &noReader) || !errors.Is(got, runtime.ErrNoWorkspaceReader) {
				t.Fatalf("allHeads=%t: %s = %v, want a NoWorkspaceReaderError", allHeads, name, got)
			}
			if noReader.Issue != testTree || noReader.PodUID != pod || len(noReader.Evidence) != 2 || noReader.ShimRefused {
				t.Fatalf("allHeads=%t: %s = %+v, want issue %s, pod %s, the two launchers as evidence and no shim asked", allHeads, name, noReader, testTree, pod)
			}
			evidence := strings.Join(noReader.Evidence, "\n")
			for _, says := range []string{"launcher " + string(workerToken), "launcher " + string(otherToken)} {
				if !strings.Contains(evidence, says) {
					t.Fatalf("allHeads=%t: %s's evidence %q does not say %q", allHeads, name, noReader.Evidence, says)
				}
			}
		}
	}

	for _, token := range []claim.Token{workerToken, otherToken} {
		launcherSessionOf(g, token).close()
	}
	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, false, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") || work.PodUID != pod {
		t.Fatalf("the read with no launcher of the pod connected = %+v, %v; want an ordinary error that names pod %s", work, err, pod)
	}
}

func TestAReadThroughAPodsLauncherSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("f", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: commit, Count: 1, Commits: []string{commit}, AllHeads: true}))
	loc := g.spawn(workerSpec(t))
	pod := loc.Sandbox.PodUID
	heads := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}
	for i, allHeads := range []bool{false, true} {
		work, err := g.r.PodWorkspaceWork(g.ctx, testTree, allHeads, heads)
		if err != nil || work.PodUID != pod || work.Count != 1 {
			t.Fatalf("allHeads=%t: the read = %+v, %v; want the launcher's one commit in pod %s", allHeads, work, err, pod)
		}
		sent := g.workspaceReadsSent()
		if len(sent) != i+1 || sent[i].AllHeads != allHeads || !slices.Equal(sent[i].MergedHeads, heads) {
			t.Fatalf("allHeads=%t: the launcher was sent %+v, want read %d to carry the merged heads %q", allHeads, sent, i+1, heads)
		}
	}

	over := headsOverTheBound()
	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, false, over)
	if !errors.Is(err, shimwire.ErrMalformedFrame) || work.PodUID != pod || work.HoldsWork() {
		t.Fatalf("a read with %d merged heads = %+v, %v; want the frame's own refusal naming pod %s and no work", len(over), work, err, pod)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 2 {
		t.Fatalf("the launcher was sent %d reads, want the two before: a frame over the bound reached it", len(sent))
	}
}

func headsOverTheBound() []string {
	over := make([]string, shimwire.MaxWorkspaceWorkMergedHeads+1)
	for i := range over {
		over[i] = fmt.Sprintf("%040x", i+1)
	}
	return over
}

type unexpectedFrame struct{ frame shimwire.Frame }

func (e *unexpectedFrame) Error() string { return "unexpected " + e.frame.FrameType() + " frame" }
