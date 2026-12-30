package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
