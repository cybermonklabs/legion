package api

import (
	"context"
	"maps"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheComparisonChangesNoAnswer: The answer of a read whose copy differs from GitHub, and of
// one whose copy holds nothing of the head, is byte for byte the answer of the same read with the
// comparison left out: the read serves GitHub's answer and never the copy's.
func TestTheComparisonChangesNoAnswer(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "The comparison changes no answer")
	const sha = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	rig.open(t, issue, 8, sha)
	rig.lists(sha, completedRun(51, ciParityRunName, "success"))
	target := "/api/v1/issues/" + issue + "/results"
	// answer is the body of a read of target, which must answer 200 and count outcome once, or
	// nothing where outcome is "".
	answer := func(what, outcome string) string {
		t.Helper()
		response, counted := rig.readAt(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		want := map[string]int64{}
		if outcome != "" {
			want[outcome] = 1
		}
		if !maps.Equal(counted, want) {
			t.Fatalf("%s counted %v, want %v", what, counted, want)
		}
		return response.Body.String()
	}

	rig.served.ciParity.off = true
	today := answer("the read with the comparison left out", "")
	rig.served.ciParity.off = false
	rig.revise(t, ciParityRevision(sha, 1, delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
		AppID: ciParityAppID, ID: 51, AppSlug: "another-app", Name: ciParityRunName, Status: ciRunCompleted,
		Conclusion: "failure", CompletedAt: ciParityCompletedAt.Add(time.Hour), Output: cievidence.Output{Title: "Broken", Summary: "It broke."},
	}}))
	if differing := answer("the read of a copy that differs in every field", "mismatch"); differing != today {
		t.Fatalf("the read of a copy that differs answered\n%s\nwant the answer with the comparison left out\n%s", differing, today)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from ci_heads where repo = $1 and head_sha = $2`, ciParityRepo, sha); err != nil {
		t.Fatalf("take the head out of the copy: %v", err)
	}
	if absent := answer("the read of a copy that holds nothing of the head", "head_absent"); absent != today {
		t.Fatalf("the read of a copy that holds nothing of the head answered\n%s\nwant the answer with the comparison left out\n%s", absent, today)
	}
}

// TestAFailedCopyReadServesTodaysAnswer: Once the copy's read fails - its table of checks gone
// from under it - the read answers 200 with the answer it gave while the copy could be read, and
// counts copy_unreadable: a failed read of the copy is an outcome of the comparison, never an error
// of the read.
func TestAFailedCopyReadServesTodaysAnswer(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "A copy that cannot be read")
	const sha = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	rig.open(t, issue, 6, sha)
	rig.lists(sha, completedRun(61, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(61, "success")))
	target := "/api/v1/issues/" + issue + "/results"
	read, counted := rig.readAt(t, target)
	if read.Code != http.StatusOK || len(counted) != 1 || counted["match"] != 1 {
		t.Fatalf("the read of a copy that can be read: status=%d counted %v, want 200 and one match: %s", read.Code, counted, read.Body.String())
	}

	if _, err := rig.database.Pool.Exec(context.Background(), `alter table ci_head_checks rename to ci_head_checks_gone`); err != nil {
		t.Fatalf("take the copy's table of checks away: %v", err)
	}
	failed, counted := rig.readAt(t, target)
	if failed.Code != http.StatusOK {
		t.Fatalf("the read of a copy that cannot be read answered %d %s, want 200 with the answer from GitHub", failed.Code, failed.Body.String())
	}
	if failed.Body.String() != read.Body.String() {
		t.Fatalf("the read of a copy that cannot be read answered\n%s\nwant the answer it gave before\n%s", failed.Body.String(), read.Body.String())
	}
	if len(counted) != 1 || counted["copy_unreadable"] != 1 {
		t.Fatalf("the read of a copy that cannot be read counted %v, want one copy_unreadable", counted)
	}
}

// TestTheComparisonAddsOneStatementAndNoGitHubCall: With every cache of the read warm, the read of
// an issue whose check CI proves the copy holds, matching, makes exactly one statement more than the
// same read with the comparison left out - the copy's read - and asks GitHub nothing more. The
// statements counted are the request's own (countedRead), each batch one, and the read with the
// comparison left out makes the same count when read again.
func TestTheComparisonAddsOneStatementAndNoGitHubCall(t *testing.T) {
	t.Parallel()
	trips := &roundTrips{}
	raw := storetest.Open(t)
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.store = &store.Store{Pool: storetest.Traced(t, raw.Pool, trips, nil)}
		// The caller's identity is read on the untraced pool, so the count is the read's own.
		options.identity = headerIdentity(raw)
	})
	issue := rig.issue(t, "One statement more")
	const sha = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	rig.open(t, issue, 5, sha)
	rig.lists(sha, completedRun(71, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(71, "success")))
	awaitSettledDocuments(t, raw)
	target := "/api/v1/issues/" + issue + "/results"
	read := func(what string, off bool) ([]string, int64) {
		t.Helper()
		rig.served.ciParity.off = off
		trips.take()
		asked := rig.github.asked.Load()
		if response := countedGet(t, rig.handler, target); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		rig.settle(t)
		return trips.take(), rig.github.asked.Load() - asked
	}

	read("the read that warms every cache", false)
	without, askedWithout := read("the read with the comparison left out", true)
	with, askedWith := read("the read with the comparison", false)
	again, askedAgain := read("the read with the comparison left out, again", true)
	if len(again) != len(without) || askedAgain != askedWithout {
		t.Fatalf("the read with the comparison left out made %d statements and %d GitHub calls, then %d and %d: the count is not the read's alone",
			len(without), askedWithout, len(again), askedAgain)
	}
	if askedWith != askedWithout {
		t.Errorf("the read asked GitHub %d times with the comparison and %d without, want no call more", askedWith, askedWithout)
	}
	if len(with) != len(without)+1 {
		t.Fatalf("the read made %d statements with the comparison and %d without, want exactly one more:\nwith: %q\nwithout: %q",
			len(with), len(without), with, without)
	}
	left := map[string]int{}
	for _, statement := range without {
		left[statement]++
	}
	var added []string
	for _, statement := range with {
		if left[statement] > 0 {
			left[statement]--
			continue
		}
		added = append(added, statement)
	}
	if len(added) != 1 || !regexp.MustCompile(`(?is)\bleft\s+join\s+ci_heads\b`).MatchString(added[0]) {
		t.Fatalf("the comparison added the statements %q, want the copy's one read", added)
	}
	if rows := rig.mismatches(t, issue); len(rows) != 0 {
		t.Fatalf("a read whose copy matches recorded %+v, want nothing", rows)
	}
}
