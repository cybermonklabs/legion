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

func readThroughALauncher(t *testing.T, answer shimwire.WorkspaceWorkResult, budget ...time.Duration) (runtime.WorkspaceWork, time.Duration, error) {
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
		asked <- request.TimeoutMs
		result := answer
		result.ID = request.ID
		answered <- shimwire.NewWriter(peer).WriteFrame(result)
	}()
	ctx := testwait.Context(t)
	if len(budget) != 0 {
		ctx = runtime.WithWorkspaceReadBudget(ctx, budget[0])
	}
	work, err := (&Runtime{launchers: launchers, slowCommandTimeout: testSlowCommandTimeout}).launcherWorkspaceWork(ctx, testTree, "pod-a", nil)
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
		name   string
		answer shimwire.WorkspaceWorkResult
		says   []string
	}{
		{"a_refusal", shimwire.WorkspaceWorkResult{OK: false, Error: "jj answered: the working copy is stale"}, []string{"the launcher refused", "the working copy is stale"}},
		{"control:_a_read_that_found_work", shimwire.WorkspaceWorkResult{OK: true, Head: commit, Count: 1, Commits: []string{commit}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, _, err := readThroughALauncher(t, tc.answer)
			if work.PodUID != "pod-a" {
				t.Fatalf("the read names pod %q, want pod-a, the pod it read", work.PodUID)
			}
			if tc.says != nil {
				for _, part := range tc.says {
					if err == nil || !strings.Contains(err.Error(), part) {
						t.Fatalf("the read of a launcher that refused = %+v, %v; want an error that says %q", work, err, part)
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
	if _, budget, err := readThroughALauncher(t, shimwire.WorkspaceWorkResult{OK: true, Head: commit, SideHeads: true}); err != nil || budget != testSlowCommandTimeout {
		t.Fatalf("launcher read budget %v, error %v, want %v", budget, err, testSlowCommandTimeout)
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
	for _, tc := range []struct {
		name    string
		replies []shimwire.WorkspaceWorkResult
	}{
		{"control:_side_heads_affirmed", []shimwire.WorkspaceWorkResult{{OK: true, Head: head, SideHeads: true}}},
		{"all-head_scope_affirmed", []shimwire.WorkspaceWorkResult{
			{OK: true, Head: head},
			{OK: true, Head: head, AllHeads: true, Count: 1, Commits: []string{head}},
		}},
		{"all-head_scope_not_affirmed", []shimwire.WorkspaceWorkResult{
			{OK: true, Head: head},
			{OK: true, Head: head, SideHeads: true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				for i := 0; ; i++ {
					line, err := reader.ReadLine()
					if err != nil {
						if i == len(tc.replies) {
							err = nil
						}
						answered <- err
						return
					}
					if i == len(tc.replies) {
						_ = peer.Close()
						answered <- fmt.Errorf("read %d was sent, want %d: %s", i+1, len(tc.replies), line)
						return
					}
					frame, err := shimwire.Decode(line)
					if err != nil {
						answered <- err
						return
					}
					allHeads := i > 0
					request, ok := frame.(shimwire.WorkspaceWork)
					if !ok || request.AllHeads != allHeads {
						_ = peer.Close()
						answered <- fmt.Errorf("read request %d = %#v, want allHeads=%t", i+1, frame, allHeads)
						return
					}
					reply := tc.replies[i]
					reply.ID = request.ID
					if err := writer.WriteFrame(reply); err != nil {
						answered <- err
						return
					}
				}
			}()
			work, err := (&Runtime{launchers: launchers, slowCommandTimeout: testSlowCommandTimeout}).
				launcherWorkspaceWork(testwait.Context(t), testTree, "pod-a", nil)
			_ = peer.Close()
			if sent := <-answered; sent != nil {
				t.Fatalf("the launcher answered: %v", sent)
			}
			if work.PodUID != "pod-a" {
				t.Fatalf("the read names pod %q, want pod-a, the pod it read", work.PodUID)
			}
			switch tc.name {
			case "control:_side_heads_affirmed":
				if err != nil || work.HoldsWork() || work.Head != head {
					t.Fatalf("the read of a launcher that counted side heads = %+v, %v; want a clean read at %s", work, err, head)
				}
			case "all-head_scope_affirmed":
				if err != nil || work.Head != head || work.Count != 1 || !slices.Equal(work.Commits, []string{head}) {
					t.Fatalf("the all-head read = %+v, %v; want commit %s in pod-a", work, err, head)
				}
			default:
				if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || work.HoldsWork() {
					t.Fatalf("the launcher did not affirm its all-head read, but answered %+v, %v; want an ordinary failed read", work, err)
				}
			}
		})
	}
}

func TestRoundReadBudgetReachesTheLauncher(t *testing.T) {
	t.Parallel()
	const commit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"
	work, budget, err := readThroughALauncher(t, shimwire.WorkspaceWorkResult{OK: true, Head: commit, Changed: true}, 2*testSlowCommandTimeout)
	if err != nil || !work.HoldsWork() || budget != 2*testSlowCommandTimeout {
		t.Fatalf("work=%+v, budget=%v, error=%v", work, budget, err)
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
			work, err := g.r.PodWorkspaceWork(ctx, tc.issue, nil)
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
		work, err := g.r.PodWorkspaceWork(ctx, testTree, nil)
		var noReader *runtime.NoWorkspaceReaderError
		if !errors.As(err, &noReader) || noReader.PodUID != pod || work.PodUID != pod || work.HoldsWork() {
			t.Fatalf("the read of %s = %+v, %v; want a NoWorkspaceReaderError that names its pod %s", testTree, work, err, pod)
		}
	})
}

func readingLauncher(t *testing.T, g *rig, token claim.Token, podUID string) *atomic.Int32 {
	t.Helper()
	return readingLauncherOf(t, g, token,
		shimwire.LauncherHello{LauncherID: "reader-" + string(token), PodUID: podUID, ReadsWorkspace: true}, shimwire.LauncherState{})
}

func readingLauncherOf(t *testing.T, g *rig, token claim.Token, hello shimwire.LauncherHello, state shimwire.LauncherState) *atomic.Int32 {
	t.Helper()
	session := g.r.launchers.accept(token, testTree, time.Time{}, hello)
	server, client := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = client.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	reads := &atomic.Int32{}
	go func() {
		writer := shimwire.NewWriter(client)
		if err := writer.WriteFrame(state); err != nil {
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
	testwait.Eventually(t, "the launcher of pod "+hello.PodUID+" that reads a workspace", func() bool {
		reader, _ := g.r.launchers.podLaunchers(testTree, hello.PodUID)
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
	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, nil)
	if work.HoldsWork() || work.PodUID != pod {
		t.Fatalf("the read = %+v, want no work, in pod %s", work, pod)
	}
	for name, got := range map[string]error{"the runtime's error": err, "a caller's wrap": fmt.Errorf("outbox: check the release: %w", err)} {
		var noReader *runtime.NoWorkspaceReaderError
		if !errors.As(got, &noReader) || !errors.Is(got, runtime.ErrNoWorkspaceReader) {
			t.Fatalf("%s = %v, want a NoWorkspaceReaderError", name, got)
		}
		if noReader.Issue != testTree || noReader.PodUID != pod || len(noReader.Evidence) != 2 || noReader.ShimRefused {
			t.Fatalf("%s = %+v, want issue %s, pod %s, the two launchers as evidence and no shim asked", name, noReader, testTree, pod)
		}
		evidence := strings.Join(noReader.Evidence, "\n")
		for _, says := range []string{"launcher " + string(workerToken), "launcher " + string(otherToken)} {
			if !strings.Contains(evidence, says) {
				t.Fatalf("%s's evidence %q does not say %q", name, noReader.Evidence, says)
			}
		}
	}

	for _, token := range []claim.Token{workerToken, otherToken} {
		launcherSessionOf(g, token).close()
	}
	work, err = g.r.PodWorkspaceWork(g.ctx, testTree, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") || work.PodUID != pod {
		t.Fatalf("the read with no launcher of the pod connected = %+v, %v; want an ordinary error that names pod %s", work, err, pod)
	}
}

func TestAReadThroughAPodsLauncherSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("f", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: commit, Count: 1, Commits: []string{commit}}))
	loc := g.spawn(workerSpec(t))
	pod := loc.Sandbox.PodUID
	heads := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}
	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, heads)
	if err != nil || work.PodUID != pod || work.Count != 1 {
		t.Fatalf("the read = %+v, %v; want the launcher's one commit in pod %s", work, err, pod)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, heads) {
		t.Fatalf("the launcher was sent %+v, want the read to carry the merged heads %q", sent, heads)
	}

	over := headsOverTheBound()
	work, err = g.r.PodWorkspaceWork(g.ctx, testTree, over)
	if !errors.Is(err, shimwire.ErrMalformedFrame) || work.PodUID != pod || work.HoldsWork() {
		t.Fatalf("a read with %d merged heads = %+v, %v; want the frame's own refusal naming pod %s and no work", len(over), work, err, pod)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 1 {
		t.Fatalf("the launcher was sent %d reads, want the one before: a frame over the bound reached it", len(sent))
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

func TestFirstLauncherReadRetriesOnlyItsMergedHeadWidthRefusal(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, refusal string
		heads         []string
		answer        func(int32, shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult
		wantReads     int
		wantOK        bool
		wantMerged    []string
	}{
		{
			name:       "current reader",
			heads:      []string{short, long},
			wantReads:  1,
			wantOK:     true,
			wantMerged: nil,
			answer: func(_ int32, request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: short, Changed: true,
					Commits: []string{short}, Count: 1, SideHeads: true}
			},
		},
		{
			name:       "older reader",
			refusal:    fmt.Sprintf("shimwire: malformed frame: workspace-work mergedHeads 1, %q, is not a commit id", long),
			heads:      []string{short, long},
			wantReads:  2,
			wantOK:     true,
			wantMerged: []string{short},
		},
		{
			name:       "older reader, only 64-digit heads",
			refusal:    widthRefusal("workspace-work", 0, long),
			heads:      []string{long},
			wantReads:  2,
			wantOK:     true,
			wantMerged: []string{},
		},
		{
			name:      "retry refused",
			heads:     []string{short, long},
			wantReads: 2,
			answer: func(_ int32, request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, Error: fmt.Sprintf("shimwire: malformed frame: workspace-work mergedHeads 1, %q, is not a commit id", long)}
			},
		},
		{
			name:      "malformed answer",
			heads:     []string{short, long},
			wantReads: 1,
			answer: func(_ int32, request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true}
			},
		},
		{
			name:      "refusal that reports work",
			heads:     []string{short, long},
			wantReads: 1,
			answer: func(_ int32, request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, Error: widthRefusal("workspace-work", 1, long),
					Changed: true, Commits: []string{short}, Count: 1}
			},
		},
		{
			name:      "SHA-1 refusal",
			refusal:   fmt.Sprintf("shimwire: malformed frame: workspace-work mergedHeads 0, %q, is not a commit id", short),
			heads:     []string{short},
			wantReads: 1,
		},
		{
			name:      "unrelated refusal",
			refusal:   "the workspace is locked",
			heads:     []string{short, long},
			wantReads: 1,
		},
		{
			name:      "wrong index",
			refusal:   fmt.Sprintf("shimwire: malformed frame: workspace-work mergedHeads 0, %q, is not a commit id", long),
			heads:     []string{short, long},
			wantReads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Int32
			g := newRig(t, nil, withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				n := seen.Add(1)
				if tc.answer != nil {
					return tc.answer(n, request)
				}
				if n == 1 {
					return shimwire.WorkspaceWorkResult{ID: request.ID, Error: tc.refusal}
				}
				return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: short, Changed: true,
					Commits: []string{short}, Count: 1, SideHeads: true}
			}))
			loc := g.spawn(workerSpec(t))
			work, err := g.r.PodWorkspaceWork(g.ctx, testTree, tc.heads)
			if (err == nil) != tc.wantOK {
				t.Fatalf("read = %+v, %v; want ok=%t", work, err, tc.wantOK)
			}
			requests := g.workspaceReadsSent()
			if len(requests) != tc.wantReads {
				t.Fatalf("requests = %+v; want %d", requests, tc.wantReads)
			}
			if !slices.Equal(requests[0].MergedHeads, tc.heads) {
				t.Fatalf("first request merged heads = %q; want %q", requests[0].MergedHeads, tc.heads)
			}
			if tc.wantReads == 2 {
				kept := slices.DeleteFunc(slices.Clone(tc.heads), func(head string) bool { return head == long })
				if !slices.Equal(requests[1].MergedHeads, kept) || requests[0].Issue != requests[1].Issue ||
					requests[0].TimeoutMs != requests[1].TimeoutMs || requests[0].AllHeads != requests[1].AllHeads {
					t.Fatalf("requests = %+v; want the same read retried once with only SHA-1 merged heads", requests)
				}
			}
			if tc.wantOK && (!work.Changed || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.MergedHeads, tc.wantMerged) ||
				(work.MergedHeads == nil) != (tc.wantMerged == nil)) {
				t.Fatalf("answer = %+v; want changed work in pod %s with merged heads %#v", work, loc.Sandbox.PodUID, tc.wantMerged)
			}
		})
	}
}

func TestFirstLauncherReadRetryPreservesSideHeadAndAllHeadGuards(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	side := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name   string
		second func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult
	}{
		{
			name: "missing side-head affirmation",
			second: func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: short}
			},
		},
		{
			name: "side-head width refusal",
			second: func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				return shimwire.WorkspaceWorkResult{ID: request.ID, Error: fmt.Sprintf("jj answered %q for a side head, not a commit id", side)}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Int32
			g := newRig(t, nil, withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				switch seen.Add(1) {
				case 1:
					return shimwire.WorkspaceWorkResult{ID: request.ID, Error: fmt.Sprintf("shimwire: malformed frame: workspace-work mergedHeads 1, %q, is not a commit id", long)}
				case 2:
					return tc.second(request)
				default:
					return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: short, Changed: true,
						Commits: []string{short}, Count: 1, AllHeads: true}
				}
			}))
			loc := g.spawn(workerSpec(t))
			ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)
			work, err := g.r.PodWorkspaceWork(ctx, testTree, []string{short, long})
			if err != nil || !work.Changed || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.MergedHeads, []string{short}) {
				t.Fatalf("read = %+v, %v; want all-head work in pod %s with SHA-1 merged heads", work, err, loc.Sandbox.PodUID)
			}
			requests := g.workspaceReadsSent()
			wantTimeout := int((2 * testSlowCommandTimeout).Milliseconds())
			if len(requests) != 3 ||
				requests[0].AllHeads || !slices.Equal(requests[0].MergedHeads, []string{short, long}) || requests[0].TimeoutMs != wantTimeout ||
				requests[1].AllHeads || !slices.Equal(requests[1].MergedHeads, []string{short}) || requests[1].TimeoutMs != wantTimeout ||
				!requests[2].AllHeads || !slices.Equal(requests[2].MergedHeads, []string{short}) || requests[2].TimeoutMs != wantTimeout {
				t.Fatalf("requests = %+v; want full ordinary read, SHA-1 ordinary retry, then SHA-1 all-head read at %dms", requests, wantTimeout)
			}
		})
	}
}
