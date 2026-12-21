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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// R6 of #5285: the daemon asks an issue pod's launcher to read the workspace where
// no role process runs, and asks only a launcher whose hello said it reads one, since a launcher
// before it closes its connection on the frame (launchers.podLaunchers). Of a pod's two
// connected launchers, the one that said nothing is passed over, a launcher of another pod is never
// asked, and the one that said readsWorkspace is sent the read and its answer comes back to the
// request (ServeLauncher's workspace-work-result case).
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

	// The launchers' state frames are read on ServeLauncher's goroutines; the wait ends at the end
	// of testwait.DefaultSpan, or at the test binary's deadline less testwait's margin when that is
	// sooner, not at a short span of its own the load of the tests beside it could use up.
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

// readThroughALauncher has the runtime read testTree's workspace through pod-a's one launcher that
// says it reads a workspace (Runtime.launcherWorkspaceWork), the launcher answering answer under
// the request's id. It returns the runtime's answer, the budget the request asked the launcher to
// read within, and the runtime's error.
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

// A launcher that refuses the read is a read that could not be made (the Legion reviewer's point
// 4 on R6). The daemon keeps the pod for any error of the read, and takes a read with no error as
// the disk's word, so a refusal answered as an empty read would have the disk deleted. The read
// through the pod's launcher (Runtime.launcherWorkspaceWork, PodWorkspaceWork's read of the pod it
// chose) answers the launcher's refusal as an error that says the launcher refused and gives its
// reason, and names the pod on its empty answer too. An all-head read whose reply affirms only
// ordinary side-head coverage is an error too. The controls are a launcher that read one commit,
// for each scope, whose answer is that work in that pod.
func TestALauncherThatRefusesTheReadIsAReadThatCouldNotBeMade(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, tc := range []struct {
		name     string
		answer   shimwire.WorkspaceWorkResult
		allHeads bool
		// says is what the runtime's error must say, each part of it; nil for a read with no error.
		says []string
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

// The read through a pod's launcher asks the launcher to read within the runtime's
// slow-command budget (Options.SlowCommandTimeout), the budget of the adoption, which snapshots
// the same working copy.
func TestALauncherIsAskedToReadWithinTheSlowCommandBudget(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	for _, allHeads := range []bool{false, true} {
		if _, budget, err := readThroughALauncher(t, shimwire.WorkspaceWorkResult{OK: true, Head: commit, AllHeads: allHeads, SideHeads: true}, allHeads); err != nil || budget != testSlowCommandTimeout {
			t.Fatalf("allHeads=%t: launcher read budget %v, error %v, want %v", allHeads, budget, err, testSlowCommandTimeout)
		}
	}
}

// An old shim or launcher may answer the workspace-work frame without counting side heads. The
// daemon must not accept its clean answer as proof that deleting the pod preserves its work.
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

// An old launcher that answered an ordinary read without side-head coverage can still make the
// all-head read. Its reply must affirm that scope; otherwise the daemon keeps the pod.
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
							// This reply proves ordinary side-head coverage, but not the
							// all-head scope the fallback asked for.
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

// PodWorkspaceWork's answers before it sends a read (the Legion reviewer's point 13 on R6's
// review fixes, the half of its point 4 left untested): an issue whose pod the runtime cannot
// name, here a key that names no Sandbox, and an issue whose Sandbox the runtime does not hold, are
// each an error that names no pod, never an answer of no work, so the daemon keeps the pod. The
// control is the pod a launch made, whose launcher is connected and says it reads no workspace:
// that pod has no reader, an error that is a *runtime.NoWorkspaceReaderError and names that pod.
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

// readingLauncher connects a launcher of testTree under token beside the rig's own, whose hello
// says it runs in pod podUID and reads a workspace, and which answers each workspace read with a
// reading of a change. It returns once the runtime has read the launcher's first state, with the
// count of the workspace reads it is sent.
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

// PodWorkspaceWork, which the daemon asks of a pod in which no role process runs, reads through
// the pod's launchers alone. Where the pod's connected, ready launchers all said nothing of
// reading a workspace, the pod has no reader: a *runtime.NoWorkspaceReaderError, also through the
// wrap of a caller, that names the issue, the pod and each launcher and says that no shim was asked
// (ShimRefused false), for the ordinary read and the read of every head alike. Where no launcher of
// the pod is connected and ready, the runtime cannot tell yet, and the read is an ordinary error.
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

// The read through a pod's launcher sends the merged heads it is given in its frame
// (shimwire.WorkspaceWork.MergedHeads), in their order and in either scope, the ordinary read and
// the all-head read of a disk a pause holds, so the launcher leaves each and its ancestors out of
// the work it counts; its answer names the pod it read. More heads than
// shimwire.MaxWorkspaceWorkMergedHeads is the read's error, the frame's own refusal, that names the
// pod and holds no work, and no frame reaches the launcher.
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

// unexpectedFrame is a frame the launcher's side of a test did not expect.
type unexpectedFrame struct{ frame shimwire.Frame }

func (e *unexpectedFrame) Error() string { return "unexpected " + e.frame.FrameType() + " frame" }
