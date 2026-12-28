package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
			ciCheckBlock("k2", ciCheckOrdinary+` when="default_branch"`))
		writeKnownMergeOnBase(t, p.database, closeCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		writeKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		linkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", ownMerge, "-")
		p.record(t, "k2", "fail", parentFail, parityParentRepo)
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
