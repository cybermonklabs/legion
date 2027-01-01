package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type mergedWidthRefusal string

func (e mergedWidthRefusal) Error() string         { return string(e) }
func (e mergedWidthRefusal) RefusalReason() string { return string(e) }

type framedRefusal struct{ frame, reason string }

func (e framedRefusal) Error() string         { return e.reason }
func (e framedRefusal) RefusalReason() string { return e.reason }
func (e framedRefusal) RefusalFrame() string  { return e.frame }

func widthRefusal(kind string, index int, head string) string {
	return fmt.Sprintf("shimwire: malformed frame: %s mergedHeads %d, %q, is not a commit id", kind, index, head)
}

type olderMergedReader struct {
	*fake.Conn
	reads   []runtime.UnpushedRead
	heads   [][]string
	budgets []time.Duration
	issues  []string
	fail    error
	again   error
	clean   bool
}

func (c *olderMergedReader) ReadUnpushed(_ context.Context, read runtime.UnpushedRead, budget time.Duration) (runtime.UnpushedWork, error) {
	c.reads = append(c.reads, read)
	c.budgets = append(c.budgets, budget)
	if len(c.reads) == 1 && c.fail != nil {
		return runtime.UnpushedWork{}, c.fail
	}
	if len(c.reads) > 1 && c.again != nil {
		return runtime.UnpushedWork{}, c.again
	}
	return runtime.UnpushedWork{Commits: 2, WorkingCopyChanged: true}, nil
}

func (c *olderMergedReader) WorkspaceWork(_ context.Context, issue string, budget time.Duration, heads []string) (runtime.WorkspaceWork, error) {
	c.heads = append(c.heads, slices.Clone(heads))
	c.budgets = append(c.budgets, budget)
	c.issues = append(c.issues, issue)
	if len(c.heads) == 1 && c.fail != nil {
		return runtime.WorkspaceWork{}, c.fail
	}
	if len(c.heads) > 1 && c.again != nil {
		return runtime.WorkspaceWork{}, c.again
	}
	if c.clean {
		return runtime.WorkspaceWork{Head: strings.Repeat("c", 40), SideHeadsRead: true}, nil
	}
	return runtime.WorkspaceWork{Head: strings.Repeat("c", 40), Commits: []string{strings.Repeat("d", 40)}, Count: 1, Changed: true}, nil
}

func TestFirstShimReadsRetryOnlyTheirExactMergedHeadWidthRefusal(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, kind := range []string{"read-unpushed", "workspace-work"} {
		for _, tc := range []struct {
			name  string
			fail  error
			retry bool
		}{
			{"old reader", framedRefusal{kind + "-result", widthRefusal(kind, 1, long)}, true},
			{"generic response with the same words", framedRefusal{shimwire.TypeResponse, widthRefusal(kind, 1, long)}, false},
			{"refusal that names no frame", mergedWidthRefusal(widthRefusal(kind, 1, long)), false},
			{"result frame of another request", framedRefusal{shimwire.TypeModelTotalsResult, widthRefusal(kind, 1, long)}, false},
			{"generic error with the same words", errors.New(widthRefusal(kind, 1, long)), false},
			{"timeout", context.DeadlineExceeded, false},
			{"unrelated refusal", framedRefusal{kind + "-result", "the workspace is locked"}, false},
			{"wrong index", framedRefusal{kind + "-result", widthRefusal(kind, 0, long)}, false},
			{"wrong head", framedRefusal{kind + "-result", widthRefusal(kind, 1, strings.Repeat("e", 64))}, false},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn(), fail: tc.fail}
				g.conns.Register(workerToken, conn)
				heads := []string{short, long}
				var err error
				if kind == "read-unpushed" {
					request := runtime.UnpushedRead{Issue: testTree, Merged: true, Sessions: []string{"session-a"}, MergedHeads: heads}
					var work runtime.UnpushedWork
					work, err = g.r.ReadUnpushed(g.ctx, request, workerToken)
					if tc.retry && (work.Commits != 2 || !work.WorkingCopyChanged) {
						t.Errorf("retry answered %+v; want the actual changed-work answer", work)
					}
					if tc.retry && (len(conn.reads) != 2 || conn.reads[1].Issue != request.Issue || !conn.reads[1].Merged ||
						!slices.Equal(conn.reads[1].Sessions, request.Sessions) || !slices.Equal(conn.reads[1].MergedHeads, []string{short})) {
						t.Fatalf("unpushed requests = %+v; want full list then the same request with SHA-1 heads only", conn.reads)
					}
					if !tc.retry && len(conn.reads) != 1 {
						t.Fatalf("unpushed requests = %+v; want one", conn.reads)
					}
				} else {
					var work runtime.WorkspaceWork
					work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
					if tc.retry && (work.Count != 1 || !work.Changed || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.MergedHeads, []string{short})) {
						t.Errorf("retry answered %+v; want changed work in the same pod with SHA-1 merged heads", work)
					}
					want := [][]string{heads}
					if tc.retry {
						want = append(want, []string{short})
					}
					if !slices.EqualFunc(conn.heads, want, slices.Equal) {
						t.Fatalf("workspace requests = %q; want %q", conn.heads, want)
					}
				}
				if (err == nil) != tc.retry {
					t.Fatalf("read error = %v; want retry success=%t", err, tc.retry)
				}
			})
		}
	}
}

func TestFirstShimReadsKeepTheirBudgetAndDoNotRetryASecondRefusal(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, kind := range []string{"read-unpushed", "workspace-work"} {
		for _, mode := range []string{"current reader", "retry refused", "malformed answer"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn()}
				switch mode {
				case "retry refused":
					conn.fail = framedRefusal{kind + "-result", widthRefusal(kind, 1, long)}
					conn.again = conn.fail
				case "malformed answer":
					conn.fail = fmt.Errorf("%w: missing result head", shimwire.ErrMalformedFrame)
				}
				g.conns.Register(workerToken, conn)
				heads := []string{short, long}
				ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)
				var err error
				if kind == "read-unpushed" {
					_, err = g.r.ReadUnpushed(ctx, runtime.UnpushedRead{Issue: testTree, Merged: true, MergedHeads: heads}, workerToken)
				} else {
					_, err = g.r.WorkspaceWork(ctx, testTree, workerToken, heads)
				}
				wantReads := 1
				if mode == "retry refused" {
					wantReads = 2
				}
				if len(conn.budgets) != wantReads || (err == nil) != (mode == "current reader") {
					t.Fatalf("read = %v after budgets %v; want %d requests, success=%t", err, conn.budgets, wantReads, mode == "current reader")
				}
				for _, budget := range conn.budgets {
					want := 2 * testSlowCommandTimeout
					if kind == "read-unpushed" {
						want = runtime.UnpushedReadTimeout
					}
					if budget != want {
						t.Errorf("read budget = %s; want %s", budget, want)
					}
				}
				if kind == "read-unpushed" {
					if !slices.Equal(conn.reads[0].MergedHeads, heads) {
						t.Fatalf("first request = %+v; want full heads", conn.reads[0])
					}
				} else if !slices.Equal(conn.heads[0], heads) || !slices.Contains(conn.issues, testTree) {
					t.Fatalf("workspace requests = %q of %q; want the full first list for %s", conn.heads, conn.issues, testTree)
				}
			})
		}
	}
}

func TestAFallbackAfterAShimsRetrySendsAndReportsTheHeadsTheRetryKept(t *testing.T) {
	t.Parallel()
	short, long, head := strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name  string
		again error
	}{
		{"the retry reaches a shim that cannot read", cannotRead{unknownCommand}},
		{"the retry affirms no side heads", runtime.ErrWorkspaceSideHeadsNotRead},
		{"the retry refuses a 64-digit side head", framedRefusal{shimwire.TypeWorkspaceWorkResult, fmt.Sprintf("jj answered %q for a side head, not a commit id", long)}},
	} {
		for _, heads := range [][]string{{short, long}, {long}} {
			t.Run(fmt.Sprintf("%s/%d merged heads", tc.name, len(heads)), func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head}))
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn := &olderMergedReader{Conn: fake.NewConn(), again: tc.again,
					fail: framedRefusal{shimwire.TypeWorkspaceWorkResult, widthRefusal("workspace-work", len(heads)-1, long)}}
				g.conns.Register(workerToken, conn)
				kept := heads[:len(heads)-1]
				ctx := runtime.WithWorkspaceReadBudget(g.ctx, 2*testSlowCommandTimeout)

				work, err := g.r.WorkspaceWork(ctx, testTree, workerToken, heads)
				if err != nil || work.HoldsWork() || work.Head != head || work.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("the read = %+v, %v; want the launcher's clean answer at %s in pod %s", work, err, head, loc.Sandbox.PodUID)
				}
				if work.MergedHeads == nil || !slices.Equal(work.MergedHeads, kept) {
					t.Fatalf("the read reports the merged heads %#v; want %#v, the heads its answer left out", work.MergedHeads, kept)
				}
				if want := [][]string{heads, kept}; !slices.EqualFunc(conn.heads, want, slices.Equal) {
					t.Fatalf("the shim was sent the merged heads %q; want %q", conn.heads, want)
				}
				sent := launcherReads(g, workerToken)
				if len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, kept) || sent[0].TimeoutMs != int((2*testSlowCommandTimeout).Milliseconds()) {
					t.Fatalf("the launcher was sent %+v; want one read with the merged heads %q and the same budget", sent, kept)
				}
			})
		}
	}
}

func TestAReviewersFallbackShimRetriesAtMostOnceAcrossBothReads(t *testing.T) {
	t.Parallel()
	short, long := strings.Repeat("a", 40), strings.Repeat("b", 64)
	full, kept := []string{short, long}, []string{short}
	older := framedRefusal{shimwire.TypeWorkspaceWorkResult, widthRefusal("workspace-work", 1, long)}
	for _, tc := range []struct {
		name                     string
		reviewer, tester         error
		wantReviewer, wantTester [][]string
		wantOK                   bool
		wantMerged               []string
	}{
		{name: "neither refuses", wantReviewer: [][]string{full}, wantTester: [][]string{full}, wantOK: true},
		{name: "the reviewer's shim refuses", reviewer: older, wantReviewer: [][]string{full, kept}, wantTester: [][]string{kept}, wantOK: true, wantMerged: kept},
		{name: "the tester's shim refuses", tester: older, wantReviewer: [][]string{full}, wantTester: [][]string{full, kept}, wantOK: true, wantMerged: kept},
		{name: "both refuse", reviewer: older, tester: older, wantReviewer: [][]string{full, kept}, wantTester: [][]string{kept}},
		{name: "a generic response refuses in the tester's place", tester: framedRefusal{shimwire.TypeResponse, older.reason},
			wantReviewer: [][]string{full}, wantTester: [][]string{full}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			tester := g.spawn(workerSpec(t))
			reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
			recordClaims(t, g, tester, reviewer)
			reviewerShim := &olderMergedReader{Conn: fake.NewConn(), fail: tc.reviewer, clean: true}
			testerShim := &olderMergedReader{Conn: fake.NewConn(), fail: tc.tester}
			g.conns.Register(otherToken, reviewerShim)
			g.conns.Register(workerToken, testerShim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, full)
			if (err == nil) != tc.wantOK || work.HoldsWork() != tc.wantOK || work.PodUID != reviewer.Sandbox.PodUID || !slices.Equal(work.MergedHeads, tc.wantMerged) {
				t.Fatalf("the read = %+v, %v; want success=%t with the tester's work in pod %s and the merged heads %q", work, err, tc.wantOK, reviewer.Sandbox.PodUID, tc.wantMerged)
			}
			if !slices.EqualFunc(reviewerShim.heads, tc.wantReviewer, slices.Equal) || !slices.EqualFunc(testerShim.heads, tc.wantTester, slices.Equal) {
				t.Fatalf("the reviewer's shim was sent %q and the tester's %q; want %q and %q", reviewerShim.heads, testerShim.heads, tc.wantReviewer, tc.wantTester)
			}
		})
	}
}

func TestAFirstReadOverTheWorkerStreamRetriesOnlyItsOwnResultFramesRefusal(t *testing.T) {
	t.Parallel()
	short, long, head := strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 40)
	full, kept := []string{short, long}, []string{short}
	for _, kind := range []string{shimwire.TypeReadUnpushed, shimwire.TypeWorkspaceWork} {
		result := func(id, refusal string, changed bool) shimwire.Frame {
			if kind == shimwire.TypeReadUnpushed {
				return shimwire.ReadUnpushedResult{ID: id, OK: refusal == "", Error: refusal, WorkingCopyChanged: changed}
			}
			answer := shimwire.WorkspaceWorkResult{ID: id, OK: refusal == "", Error: refusal, Changed: changed}
			if answer.OK {
				answer.Head, answer.SideHeads = head, true
			}
			return answer
		}
		for _, tc := range []struct {
			name         string
			first        func(id string) shimwire.Frame
			wantSent     [][]string
			wantLauncher int
			wantOK       bool
			wantMerged   []string
			malformed    bool
		}{
			{name: "its result frame", first: func(id string) shimwire.Frame { return result(id, widthRefusal(kind, 1, long), false) },
				wantSent: [][]string{full, kept}, wantOK: true, wantMerged: kept},
			{name: "its result frame, which also reports work", first: func(id string) shimwire.Frame { return result(id, widthRefusal(kind, 1, long), true) },
				wantSent: [][]string{full}, malformed: true},
			{name: "a generic response", first: func(id string) shimwire.Frame {
				return shimwire.Response{ID: id, Command: kind, Error: widthRefusal(kind, 1, long)}
			}, wantSent: [][]string{full}, wantOK: kind == shimwire.TypeWorkspaceWork, wantLauncher: 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: head}))
				loc := g.spawn(workerSpec(t))
				recordClaims(t, g, loc)
				conn, sent := streamedShim(t, func(request int, id string) shimwire.Frame {
					if request == 1 {
						return tc.first(id)
					}
					return result(id, "", false)
				})
				g.conns.Register(workerToken, conn)

				var work runtime.WorkspaceWork
				var err error
				if kind == shimwire.TypeReadUnpushed {
					_, err = g.r.ReadUnpushed(g.ctx, runtime.UnpushedRead{Issue: testTree, MergedHeads: full}, workerToken)
				} else {
					work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, full)
				}
				if (err == nil) != tc.wantOK || errors.Is(err, shimwire.ErrMalformedFrame) != tc.malformed || work.HoldsWork() {
					t.Fatalf("the read = %+v, %v; want success=%t with no work, malformed=%t", work, err, tc.wantOK, tc.malformed)
				}
				if got := sent(); !slices.EqualFunc(got, tc.wantSent, slices.Equal) {
					t.Fatalf("the shim was sent the merged heads %q; want %q", got, tc.wantSent)
				}
				if kind == shimwire.TypeReadUnpushed {
					return
				}
				if !slices.Equal(work.MergedHeads, tc.wantMerged) {
					t.Fatalf("the read reports the merged heads %q; want %q", work.MergedHeads, tc.wantMerged)
				}
				reads := launcherReads(g, workerToken)
				if len(reads) != tc.wantLauncher || slices.ContainsFunc(reads, func(read shimwire.WorkspaceWork) bool { return !slices.Equal(read.MergedHeads, full) }) {
					t.Fatalf("the launcher was sent %+v; want %d reads with the merged heads %q", reads, tc.wantLauncher, full)
				}
			})
		}
	}
}

func streamedShim(t *testing.T, answer func(request int, id string) shimwire.Frame) (conn runtime.Conn, sent func() [][]string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) {
		return workerToken, 1, false, true, nil
	}, stream.Options{RPCTimeout: testwait.Remaining(t)})
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		for range listener.Events() {
		}
	})
	shim, err := net.DialTimeout("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"), testwait.Remaining(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shim.Close() })
	writer := shimwire.NewWriter(shim)
	if err := writer.WriteFrame(shimwire.Hello2{BootToken: "boot"}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var heads [][]string
	go func() {
		reader := shimwire.NewReader(shim)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			var id string
			var merged []string
			switch request := frame.(type) {
			case shimwire.ReadUnpushed:
				id, merged = request.ID, request.MergedHeads
			case shimwire.WorkspaceWork:
				id, merged = request.ID, request.MergedHeads
			default:
				continue
			}
			mu.Lock()
			heads = append(heads, merged)
			request := len(heads)
			mu.Unlock()
			if err := writer.WriteFrame(answer(request, id)); err != nil {
				return
			}
		}
	}()
	conn, err = listener.Await(testwait.Context(t), workerToken)
	if err != nil {
		t.Fatal(err)
	}
	return conn, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(heads)
	}
}
