package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func closeUnknownOlderAncestryRig(t *testing.T, _ closePath) closeRig {
	const (
		head  = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		merge = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		older = "1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
	)
	var asked atomic.Int64
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, other string) (int, string) {
		switch {
		case base == "main" && (other == merge || other == older):
			return http.StatusOK, "behind"
		case (base == older && other == merge) || (base == merge && other == older):
			asked.Add(1)
			return http.StatusNotFound, ""
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "An older pass whose ancestry GitHub cannot answer", ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", merge, true)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", older)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	before := asked.Load()
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if asked.Load() == before {
			t.Errorf("the %s never asked GitHub whether %s holds %s", path, older, merge)
		}
	}
	return rig
}

func closeUnseenLinkedRepositoryRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		landingHead = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		otherHead   = "2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		passed      = "2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		otherMerge  = "2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		linkedMerge = "2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
		linkedURL   = "https://github.com/acme/tools/pull/71"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind([2]string{"main", passed}, [2]string{landingHead, side}))
	rig.open(t, "A proposed link adds a linked basis in a repository the App cannot see", ciCheckBlock("k9", `when="default_branch"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
	writeKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
	writeKnownBranchLanding(t, rig.database, 6, integration, "main", otherHead, otherMerge)
	writeKnownMergeOnBase(t, rig.database, closeTools, 71, linkedMerge, "", "main", linkedMerge)
	seedExec(t, rig.database, "the linked merge is read through the issue's repository, so it adds no head", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 71
	`, closeCheckRepo, closeTools)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.fields = map[string]any{"external_links": []map[string]string{{"url": linkedURL}}}
	return rig
}

func closeStoredOnlyRepositoryRig(parentAnswers bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead     = "7b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
			ownMerge    = "7b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
			linkedHead  = "7b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
			linkedMerge = "7b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
			parentFail  = "7b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b"
		)
		var installing, installed atomic.Bool
		routes := []gitHubRoute{{pattern: "GET /repos/" + parityParentRepo + "/installation", handler: func(w http.ResponseWriter, _ *http.Request) {
			if !installed.Load() {
				installed.Store(installing.Load())
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		}}}
		if !parentAnswers {
			routes = append(routes, gitHubRoute{pattern: "GET /repos/" + parityParentRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			}})
		}
		p := closeParity(t, func(issue string) string { return parityParentPull(91, closeParentHead, issue) },
			map[string]bool{closeCheckRepo: true, closeTools: true, parityParentRepo: true}, closeBehind([2]string{"main", ownMerge}), routes...)
		closeCheckDocument(t, p.handler, p.issue, ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
			ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`)+closeParentTrigger())
		writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", ownMerge, "-")
		p.record(t, "k2", "fail", parentFail, parityParentRepo)
		p.recordParentTrigger(t, ownHead)
		rig := p.arm(t, false, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
		installing.Store(true)
		before := rig.repositoryReads(parityParentRepo)
		var filled atomic.Int64
		filled.Store(-1)
		rig.atFirstConfirmation(func() { filled.Store(int64(rig.repositoryReads(parityParentRepo) - before)) })
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if got := filled.Load(); got != 1 && path != closeByDryRun {
				t.Errorf("before its first confirmation the %s read %s from GitHub %d times, want once: only its stored view names the repository", path, parityParentRepo, got)
			}
		}
		return rig
	}
}

func closeUnwalkedStoredBranchRig(landings int) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			older       = "3a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
			headY       = "3a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
			mergeY      = "3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
			headX       = "3a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
			mergeX      = "3a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
			placed      = "3a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a"
			landHead    = "3a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
			landMerge   = "3a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
		)
		landingHead := func(n int) string { return fmt.Sprintf("e%039x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("f%039x", n) }
		var issue string
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
			switch {
			case base == "main" && (head == landMerge || head == mergeX || strings.HasPrefix(head, "f")):
				return http.StatusOK, "behind"
			case base == landHead && head == mergeY:
				return http.StatusOK, "behind"
			case base == placed && (head == landMerge || head == mergeY):
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, closeRouteAnswer(&armed, older, func() string {
			return closeMergedPull(closeCheckRepo, 11, issue+" the work", "legion/work-2", headX, mergeX, "2026-11-21T12:00:00Z")
		}), closeCommitList)
		rig.open(t, "The stored run follows a branch the live read never walked",
			ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
		issue = rig.issue
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, headY, rig.issue, integration, mergeY)
		writeKnownBranchLanding(t, rig.database, 5, integration, "main", landHead, landMerge)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", older)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headY)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
		closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", placed, true)
		closeHolds(t, rig.database, closeCheckRepo, placed, mergeX, true)
		closeHolds(t, rig.database, closeCheckRepo, placed, landMerge, true)
		for n := 1; n <= landings; n++ {
			writeKnownBranchLanding(t, rig.database, 100+n, integration, "main", landingHead(n), landingMerge(n))
			seedExec(t, rig.database, "move the landing's time of merge later", `
				update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2
			`, closeCheckRepo, 100+n, n)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, older, 11)
		return rig
	}
}

func closeGroupCase(name string, heldClaim bool, want map[closePath]closeWant) closeCase {
	c := closeRequiredHeadsCase(name, false, heldClaim, true, want)
	build := c.build
	c.build = func(t *testing.T, path closePath) closeRig {
		rig := build(t, path)
		child := createChildIssue(t, rig.handler, "CLOSE", rig.issue, "").Key
		before := closeMatrixStatus(t, rig.database, child)
		if rig.fields == nil {
			rig.fields = map[string]any{}
		}
		rig.fields["include_children"] = true
		inner := rig.check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			if inner != nil {
				inner(t, path, answer)
			}
			want := before
			if answer.Code == http.StatusOK && path != closeByDryRun {
				want = "done"
			}
			if got := closeMatrixStatus(t, rig.database, child); got != want {
				t.Errorf("the group close answered %d and left the child %s, want %s", answer.Code, got, want)
			}
		}
		return rig
	}
	return c
}

func closeStoredChainRig(unrelated, hops int) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			older  = "4a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
			headY  = "4a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
			mergeY = "4a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
			headX  = "4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
			mergeX = "4a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
			placed = "4a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a"
		)
		branch := func(hop int) string {
			if hop == hops {
				return "main"
			}
			return fmt.Sprintf("integration/hop-%d", hop)
		}
		hopHead := func(hop int) string { return fmt.Sprintf("c%039x", hop) }
		hopMerge := func(hop int) string {
			if hop == 0 {
				return mergeY
			}
			return fmt.Sprintf("d%039x", hop)
		}
		landingHead := func(n int) string { return fmt.Sprintf("e%039x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("f%039x", n) }
		var issue string
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
			if base == "main" && (head == mergeX || head == hopMerge(hops) || strings.HasPrefix(head, "f")) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, closeRouteAnswer(&armed, older, func() string {
			return closeMergedPull(closeCheckRepo, 11, issue+" the work", "legion/work-2", headX, mergeX, "2026-11-21T12:00:00Z")
		}), closeCommitList)
		rig.open(t, "The stored run follows a chain of landings whose ancestry storage holds",
			ciCheckBlock("k1", ciCheckOrdinary)+"\n"+ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
		issue = rig.issue
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 10, headY, rig.issue, branch(0), mergeY)
		for hop := 1; hop <= hops; hop++ {
			writeKnownBranchLanding(t, rig.database, 200+hop, branch(hop-1), branch(hop), hopHead(hop), hopMerge(hop))
			closeHolds(t, rig.database, closeCheckRepo, hopHead(hop), hopMerge(hop-1), true)
		}
		closeCheckResult(t, rig.handler, rig.issue, "k1", "fail", older)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headY)
		closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
		closeCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", placed, true)
		closeHolds(t, rig.database, closeCheckRepo, placed, mergeX, true)
		closeHolds(t, rig.database, closeCheckRepo, placed, hopMerge(hops), true)
		for n := 1; n <= unrelated; n++ {
			writeKnownBranchLanding(t, rig.database, 100+n, branch(0), "main", landingHead(n), landingMerge(n))
			seedExec(t, rig.database, "move the unrelated landing's time of merge later", `
				update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2
			`, closeCheckRepo, 100+n, n)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, older, 11)
		return rig
	}
}

func closeStoredCIHeadRig(t *testing.T, suiteFactsAtY bool) (closeRig, *checkRunsFake, []string) {
	t.Helper()
	const (
		headY = "5c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		headX = "5c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		headZ = "5c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
	)
	merged := fmt.Sprintf("%040d", 12)
	runs := newCheckRunsFake()
	runs.record = newListenerCIRig(t)
	runs.set(merged, completedRun(20, ciCheckRun, "success"))
	runs.set(headX, completedRun(21, ciCheckRun, "success"))
	runs.set(headY, completedRun(22, ciCheckRun, "success"))
	runs.set(headZ, completedRun(23, ciCheckRun, "success"))
	var armed atomic.Bool
	var issue string
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve},
		closeRouteAnswer(&armed, headX, func() string { return openPullAt(13, issue)(closeCheckRepo, headX) }), closeCommitList)
	options.stagedCI, options.ciRecords = true, runs.record.reader
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "The stored run reads CI at an open head the read saw elsewhere", ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
	issue = rig.issue
	closeCheckStoredMerge(t, rig.database, rig.issue)
	writeHead(t, rig.database, closeCheckRepo, 13, headY, "open", rig.issue)
	writeHead(t, rig.database, closeCheckRepo, 14, headZ, "open", rig.issue)
	seedExec(t, rig.database, "the read may lay its answer on the open pull request", `
		update pull_request_heads set event_at = null where repo = $1 and number = 13
	`, closeCheckRepo)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", headY)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", headX)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", headZ)
	runs.deliver(t, 13, headX)
	runs.deliver(t, 14, headZ)
	if suiteFactsAtY {
		runs.deliver(t, 13, headY)
	}
	armed.Store(true)
	rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, headX, 13)
	rig.expectEvery(t, model.PassStandsYes)
	return rig, runs, []string{merged, headX, headY, headZ}
}

func closeUnreadSuiteRig(t *testing.T, _ closePath) closeRig {
	rig, _, _ := closeStoredCIHeadRig(t, false)
	return rig
}

func closeSameCIHeadOtherPullsRig(t *testing.T, _ closePath) closeRig {
	const (
		earlier = "5d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		head    = "5d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		merge   = "5d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	)
	runs := newCheckRunsFake()
	runs.record = newListenerCIRig(t)
	runs.set(head, completedRun(21, ciCheckRun, "success"))
	var armed atomic.Bool
	var issue string
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: runs.serve},
		closeRouteAnswer(&armed, earlier, func() string {
			return closeMergedPull(closeCheckRepo, 13, issue+" the work", "legion/work-2", head, merge, "2026-11-21T12:00:00Z")
		}), closeCommitList)
	options.stagedCI, options.ciRecords = true, runs.record.reader
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "The stored run reads CI at the read's head with the pull request still open", ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
	issue = rig.issue
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	writeHead(t, rig.database, closeCheckRepo, 13, head, "open", rig.issue)
	seedExec(t, rig.database, "the read may lay its answer on the open pull request", `
		update pull_request_heads set event_at = null where repo = $1 and number = 13
	`, closeCheckRepo)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", merged)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", head)
	closeCheckResult(t, rig.handler, rig.issue, "k0", "pass", earlier)
	armed.Store(true)
	rig.finish = closeCheckArmOverlay(t, rig.handler, rig.database, rig.served, false, rig.issue, closeCheckRepo, earlier, 13)
	rig.expectEvery(t, model.PassStandsYes)
	return rig
}

func closeCIFetchedOnceRig(t *testing.T, _ closePath) closeRig {
	rig, runs, heads := closeStoredCIHeadRig(t, true)
	before := map[string]int{}
	for _, sha := range heads {
		before[sha] = runs.reads(sha)
	}
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		for sha, was := range before {
			if got := runs.reads(sha) - was; got > 1 {
				t.Errorf("the %s fetched the check runs of %s at %s %d times in one request, want at most once", path, closeCheckRepo, sha, got)
			}
		}
	}
	return rig
}

type closeStatementHook struct {
	armed atomic.Bool
	seen  atomic.Int32
	fire  func()
}

func (h *closeStatementHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if h.armed.Load() && strings.Contains(data.SQL, "close_predicates") && h.seen.Add(1) == 2 && h.armed.CompareAndSwap(true, false) {
		h.fire()
	}
	return ctx
}

func (h *closeStatementHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func closeFailBeforeSnapshotRig(t *testing.T, _ closePath) closeRig {
	database := storetest.Open(t)
	hook := &closeStatementHook{}
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
	options.store, options.tracer = database, hook
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "A fail lands between the read and the close's first snapshot", ciCheckBlock("k1", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, rig.database, rig.issue)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	hook.fire = func() {
		if got := recordResult(t, rig.handler, rig.issue, resultBody("k1", "fail", merged, nil)); got.Code != http.StatusCreated {
			t.Errorf("record the fail before the close's first snapshot: %d %s", got.Code, got.Body.String())
		}
	}
	hook.armed.Store(true)
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if hook.armed.Load() && path != closeByDryRun {
			t.Errorf("the %s ran no snapshot statement after its read", path)
		}
	}
	return rig
}

func closeRecreditedMergeRig(t *testing.T, _ closePath) closeRig {
	const (
		head   = "6a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		merge  = "6a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		passed = "6a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
	)
	github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind(),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	rig.open(t, "The close's refresh credits the only merged pull request to another issue", ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
	other := createOutcomeIssue(t, rig.handler, "CLOSE", "Another issue the refresh credits")
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", merge, true)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, true)
	closeHolds(t, rig.database, closeCheckRepo, passed, merge, true)
	closeCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	seedExec(t, rig.database, "leave the merge of the issue's pull request unread", `
		update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0, event_at = null
		where repo = $1 and number = 12
	`, closeCheckRepo)
	github.setPull(12, afterMergePull(other, 12, head, "legion/"+strings.ToLower(other), "main", merge, "2026-11-21T12:00:00Z"), 0)
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if github.pullReadsOf(12) == 0 {
			t.Errorf("the %s never refreshed the issue's merged pull request", path)
		}
	}
	return rig
}

func closeProposedHoldMissRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "8b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		oldHead     = "8b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		older       = "8b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
		newest      = "8b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
	)
	landingHead := func(n int) string { return fmt.Sprintf("8c%038x", n) }
	landingMerge := func(n int) string { return fmt.Sprintf("8d%038x", n) }
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, func(base, head string) (int, string) {
		if base == "main" && (head == older || head == newest) || base == oldHead && head == side || base == newest && head == older {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "A proposed basis whose decision misses a hold no answer uses", ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 70, side, rig.issue, integration, side)
	writeKnownBranchLanding(t, rig.database, 5, integration, "main", oldHead, older)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", older)
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", newest)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.fields = map[string]any{"repo": closeCheckRepo}
	var landings atomic.Int32
	rig.eachConfirmation(func(int) {
		if int(landings.Load()) >= closeCheckAttempts {
			return
		}
		n := int(landings.Add(1))
		writeKnownBranchLanding(t, rig.database, 100+n, integration, "main", landingHead(n), landingMerge(n))
		seedExec(t, rig.database, "the new landing merges later", `
			update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2
		`, closeCheckRepo, 100+n, n)
		closeHolds(t, rig.database, closeCheckRepo, landingHead(n), side, true)
		closeHolds(t, rig.database, closeCheckRepo, newest, landingMerge(n), true)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByPatch && landings.Load() == 0 {
			t.Error("the close confirmed no read: no landing was stored")
		}
	}
	return rig
}

func closeProposedLinkedMissRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		ownHead     = "8e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		ownMerge    = "8e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		linkedHead  = "8e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
		linkedMerge = "8e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
	)
	rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true, closeTools: true}, closeBehind())
	rig.open(t, "A proposed basis whose decision misses a linked merge no answer uses", ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", ownMerge, true)
	writeKnownMergeOnBase(t, rig.database, closeTools, 70, linkedHead, "", integration, linkedMerge)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", ownMerge)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.fields = map[string]any{"repo": closeCheckRepo}
	var landings atomic.Int32
	rig.eachConfirmation(func(int) {
		if int(landings.Load()) >= closeCheckAttempts {
			return
		}
		n := int(landings.Add(1))
		writeKnownMergeOnBase(t, rig.database, closeTools, 70+n, linkedMerge, "", "main", "")
		seedExec(t, rig.database, "an unlinked landing of the linked merge comes from the integration branch, later", `
			update pull_request_heads set head_ref = $3, merged_at = merged_at + make_interval(hours => $4)
			where repo = $1 and number = $2
		`, closeTools, 70+n, integration, n)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByPatch && landings.Load() == 0 {
			t.Error("the close confirmed no read: no landing was stored")
		}
	}
	return rig
}

func closeRefusedBranchRig(turns bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			head   = "8f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
			merge  = "8f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
			passed = "8f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
		)
		rig := closeCompareRig(t, map[string]bool{closeCheckRepo: true}, closeBehind())
		rig.open(t, "A refused close whose branch answer may turn before the write", ciCheckBlock("k9", `when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, head, rig.issue, "main", merge)
		closeHolds(t, rig.database, closeCheckRepo, passed, merge, true)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, false)
		closeCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
		rig.expect(t, map[string]string{"k9": model.PassStandsNo})
		if !turns {
			return rig
		}
		var turned atomic.Bool
		rig.atFirstConfirmation(func() {
			writeBranchAnswer(t, rig.database, closeCheckRepo, "main", passed, true)
			turned.Store(true)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if path != closeByDryRun && !turned.Load() {
				t.Errorf("the %s confirmed no read: the branch answer never turned", path)
			}
		}
		return rig
	}
}

func closeGroupMember(t *testing.T, handler http.Handler, parent, title string) string {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": title, "parent": parent}, "alice")
	requireTaken(t, "create "+title, created, http.StatusCreated)
	return decodeBody[model.Issue](t, created).Key
}

// A status change that closes several issues confirms every one of them again, before it writes
// any, after one of them is read again and stores a branch answer the others read: the child's
// check fails once another issue's read again learns that the child's failing commit is on main,
// so the close is refused with nothing written. It holds for a read again while the group
// confirms and for one in the attempts of the group's first write.
func TestAGroupCloseConfirmsEveryIssueAgainAfterAReadStoresABranchAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		reader   int
		changeAt int
	}{
		{"the_named_issue_read_again_while_confirming", 2, 1},
		{"the_first_write_read_again", 0, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const (
				childHead   = "9b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
				childMerge  = "9a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
				childPass   = "9a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
				readerHead  = "9b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
				readerMerge = "9a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
				readerPass  = "9a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
				landed      = "9a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
			)
			var onMain atomic.Bool
			var landedAsks atomic.Int32
			merges := map[string]bool{childMerge: true, readerMerge: true}
			passes := map[string]bool{childPass: true, readerPass: true, landed: true}
			handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
				switch {
				case base == "main" && head == landed:
					landedAsks.Add(1)
					if onMain.Load() {
						return http.StatusOK, "behind"
					}
				case base == "main" && (merges[head] || passes[head]), passes[base] && merges[head]:
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			})
			parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose issues read one branch answer").Key
			child := closeGroupMember(t, handler, parent, "The child that fails once its failing commit is on main")
			grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
			members := []string{grandchild, child, parent}
			reader := members[row.reader]
			closeCheckDocument(t, handler, child, ciCheckBlock("c9", `when="after_merge"`))
			closeCheckDocument(t, handler, reader, ciCheckBlock("r9", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 31, childHead, child, "main", childMerge)
			writeKnownMergeOnBase(t, database, closeCheckRepo, 32, readerHead, reader, "main", readerMerge)
			writeBranchAnswer(t, database, closeCheckRepo, "main", landed, false)
			closeHolds(t, database, closeCheckRepo, landed, childMerge, true)
			closeHolds(t, database, closeCheckRepo, landed, readerMerge, true)
			closeCheckResult(t, handler, child, "c9", "pass", childPass)
			closeCheckResult(t, handler, child, "c9", "fail", landed)
			retracted := recordAfterMerge(t, handler, reader, "r9", "tester", "pass", readerPass)
			closeCheckResult(t, handler, reader, "r9", "pass", readerPass)
			closeCheckResult(t, handler, reader, "r9", "pass", landed)
			for key, check := range map[string]string{child: "c9", reader: "r9"} {
				if stands := checkOf(t, readResults(t, handler, key), check).PassStands; stands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s of %s stands %+v, want yes", check, key, stands)
				}
			}
			var mu sync.Mutex
			confirmed := map[string]int{}
			served.closeConfirming = func(_ context.Context, key string) func() {
				mu.Lock()
				confirmed[key]++
				change := key == reader && confirmed[key] == row.changeAt
				mu.Unlock()
				if change {
					seedExec(t, database, "another request retracts one of the reading issue's passes", `
						insert into check_result_retractions (result_id, reason, actor)
						select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where id::text = $1
					`, retracted)
					seedExec(t, database, "the answer that the landed commit is off main expires", `
						update branch_commits set checked_at = now() - interval '1 hour' where repo = $1 and branch = 'main' and sha = $2
					`, closeCheckRepo, landed)
					onMain.Store(true)
				}
				return nil
			}
			answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
				map[string]any{"status": "done", "include_children": true}, "alice")
			closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, child, "c9 (no, fail)")
			closeCheckNoChanges(t, answer)
			if landedAsks.Load() == 0 {
				t.Error("no read again asked GitHub whether the landed commit is on main")
			}
			for _, key := range members {
				closeCheckStatus(t, database, key, "triage", false)
			}
		})
	}
}

// A status change counts the stale windows of each issue it closes apart: the named issue is stale
// in three windows, and its read in the fourth stores a branch answer and confirms, so the child it
// confirmed in the first window is confirmed again in a fifth, and the close is taken.
func TestAGroupCloseCountsTheStaleWindowsOfEachIssue(t *testing.T) {
	t.Parallel()
	const (
		parentHead = "9c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		merge      = "9c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		passed     = "9c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
		landed     = "9c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c"
	)
	var onMain atomic.Bool
	var landedAsks atomic.Int32
	handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
		switch {
		case base == "main" && head == landed:
			landedAsks.Add(1)
			if onMain.Load() {
				return http.StatusOK, "behind"
			}
		case base == "main" && (head == merge || head == passed), (base == passed || base == landed) && head == merge:
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose named issue is stale in three windows").Key
	child := closeGroupMember(t, handler, parent, "The child the group close confirms first")
	closeCheckDocument(t, handler, parent, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 33, parentHead, parent, "main", merge)
	writeBranchAnswer(t, database, closeCheckRepo, "main", landed, false)
	closeHolds(t, database, closeCheckRepo, landed, merge, true)
	closeCheckResult(t, handler, parent, "k9", "pass", passed)
	closeCheckResult(t, handler, parent, "k9", "pass", landed)
	if stands := checkOf(t, readResults(t, handler, parent), "k9").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("before the close k9 stands %+v, want yes", stands)
	}
	var mu sync.Mutex
	confirmed := map[string]int{}
	served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		if key != parent || n > 3 {
			return nil
		}
		closeCheckResult(t, handler, parent, "k9", "pass", passed)
		if n == 3 {
			seedExec(t, database, "the answer that the landed commit is off main expires", `
				update branch_commits set checked_at = now() - interval '1 hour' where repo = $1 and branch = 'main' and sha = $2
			`, closeCheckRepo, landed)
			onMain.Store(true)
		}
		return nil
	}
	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	requireTaken(t, "the group close", answer, http.StatusOK)
	mu.Lock()
	parentConfirmed, childConfirmed := confirmed[parent], confirmed[child]
	mu.Unlock()
	if parentConfirmed != 5 || childConfirmed != 3 {
		t.Errorf("the close confirmed the named issue %d times and the child %d times, want 5 and 3: "+
			"the named issue in four windows and its write, the child before and after the named issue's fourth read and in its write",
			parentConfirmed, childConfirmed)
	}
	if landedAsks.Load() == 0 {
		t.Error("the named issue's fourth read did not ask GitHub whether the landed commit is on main")
	}
	closeCheckStatus(t, database, child, "done", true)
	closeCheckStatus(t, database, parent, "done", true)
}

// A close whose pre-run fails after a fill asked for the whole read of a head still stores that
// request, outside its write's transaction, and answers the failure.
func TestACloseStoresItsPreRunsWholeReadRequestsWhenALaterStatementFails(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				headY = "4f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
				headX = "4f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
			)
			merged := fmt.Sprintf("%040d", 12)
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			runs.set(merged, completedRun(20, ciCheckRun, "success"))
			runs.set(headX, completedRun(21, ciCheckRun, "success"))
			runs.set(headY, completedRun(22, ciCheckRun, "success"))
			var armed, closing, refuse atomic.Bool
			var issue string
			refused := &refusedStatement{match: func(sql string) bool {
				return strings.Contains(sql, "select array(select key from projects)") && refuse.CompareAndSwap(true, false)
			}}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged,
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: func(w http.ResponseWriter, r *http.Request) {
					if closing.Load() && r.PathValue("sha") == headY {
						refuse.Store(true)
					}
					runs.serve(w, r)
				}},
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
					if armed.Load() && r.PathValue("sha") == headX {
						fmt.Fprint(w, openPullAt(13, issue)(closeCheckRepo, headX))
						return
					}
					fmt.Fprint(w, `[]`)
				}},
				closeCommitList)
			options.stagedCI, options.ciRecords = true, runs.record.reader
			options.store, options.tracer = storetest.Open(t), refused
			handler, _, _, served := newRegisteredTestServer(t, options)
			database := options.store
			issue = issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A pre-run that fails after it asked for a whole read").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k0", ciCheckOrdinary)+"\n"+ciCheckBlock("k1", ciCheckKept))
			closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 13, headY, "open", issue)
			seedExec(t, database, "the read may lay its answer on the open pull request", `
				update pull_request_heads set event_at = null where repo = $1 and number = 13
			`, closeCheckRepo)
			for _, commit := range []string{merged, headY, headX} {
				closeCheckResult(t, handler, issue, "k0", "pass", commit)
			}
			runs.deliver(t, 13, headX)
			foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 13, headY, ciWorkflowRun{
				suite: 22, path: ciWorkflowPath, event: "pull_request", runID: 22, attempt: 1, startedAt: ciSuiteStartedAt,
			})
			armed.Store(true)
			finish := closeCheckArmOverlay(t, handler, database, served, false, issue, closeCheckRepo, headX, 13)
			defer finish()
			for _, check := range readResults(t, handler, issue).Checks {
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
				}
			}
			if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != "" {
				t.Fatalf("before the close %s#13 asks a whole read at %q, want none", closeCheckRepo, asked)
			}

			closing.Store(true)
			answer := closeRequestClose(t, handler, issue, path.statusChange)
			if answer.Code == http.StatusOK {
				t.Fatalf("the close whose pre-run statement failed answered 200: %s", answer.Body.String())
			}
			if got := refused.refused.Load(); got != 1 {
				t.Errorf("the close's pre-run met %d refused statements, want one after its fill read %s", got, headY)
			}
			closeCheckStatus(t, database, issue, "triage", false)
			if asked := ciReadWholeSHA(t, database, closeCheckRepo, 13); asked != headY {
				t.Errorf("after the close %s#13 asks a whole read at %q, want %s, which the pre-run's fill asked for", closeCheckRepo, asked, headY)
			}
		})
	}
}

type refusedStatement struct {
	match   func(sql string) bool
	refused atomic.Int64
}

func (r *refusedStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !r.match(data.SQL) {
		return ctx
	}
	r.refused.Add(1)
	refused, cancel := context.WithCancel(ctx)
	cancel()
	return refused
}

func (*refusedStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
