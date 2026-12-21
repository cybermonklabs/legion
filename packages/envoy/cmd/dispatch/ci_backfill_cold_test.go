package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// The lane's first start (INFRA-7179 spec v23, Verification v20 c-one-writer (5)'s backfill step):
// heads open when the CI intake first stores its position are its start set, and each reads not
// whole until a full backfill read made after that start covers it to its status list's end within
// 10 pages.

// laneStartGap is the gap a head of the start set reads before a read covers it, or "" where none.
func (r *backfillRig) laneStartGap(sha string) cievents.Gap {
	r.t.Helper()
	head, err := cievents.Read(context.Background(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	for _, gap := range head.Missing {
		if gap.Reason == cievents.GapLaneStart {
			return gap
		}
	}
	return cievents.Gap{}
}

// touched is the gap that touches name at sha (cievents.Head.Touched), "" where none.
func (r *backfillRig) touched(sha, name string) string {
	r.t.Helper()
	head, err := cievents.Read(context.Background(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	gap, _ := head.Touched(name)
	return gap.Reason
}

// pagedStatuses are n statuses of context ci/fill, newest first, ids from base, created before
// every other status a test lists (fakeStatus's minutes ago from 1000).
func pagedStatuses(n int, base int64) []map[string]any {
	statuses := make([]map[string]any, n)
	for i := range statuses {
		statuses[i] = fakeStatus(base+int64(i), "ci/fill", "success", 1000+i, "legion-bot[bot]", 77)
	}
	return statuses
}

// The eighth head: #80 is open when the lane starts. After the start the lane applies an older
// ci/x success, the only row the record holds of it; GitHub's list holds a newer ci/x failure on
// page 1 and a second context, ci/later, on page 2 alone. Before the full run the head reads not
// whole, ci/x touched by the start's gap, never the success; the full run reads the list to its end,
// stores the failure and ci/later, and covers the head, which then reads whole. A complete head
// first pushed after the start (#81) and a head merged 31 days before (#82) are not read; the last
// line lists #80 and #81 and reads #80 alone.
// Mutants: the start set left unrecorded (#80 never read; fails); the list read until every held
// context is seen (ci/later never stored; fails); the cover published before the list's end (the
// ninth head's test fails); a head first pushed after the start in the set (#81 read; fails).
func TestTheFullBackfillCoversAHeadOpenAtTheLaneStartToItsStatusListsEnd(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	eighth, after, old := backfillSHA(80), backfillSHA(81), backfillSHA(82)
	rig.openPR(80, eighth)
	rig.mergedPR(82, old, backfillStart.Add(-31*24*time.Hour))
	rig.startIntake()
	// After the start: the older success the lane applied late, and #81 pushed and whole.
	rig.storeStatus(eighth, "ci/x", "success", "legion-bot[bot]", 77)
	rig.openPR(81, after)
	rig.storeRun(after, 811, 81, "build", false)
	statuses := append([]map[string]any{
		fakeStatus(802, "ci/x", "failure", 10, "legion-bot[bot]", 77),
		fakeStatus(801, "ci/x", "success", 30, "legion-bot[bot]", 77),
	}, pagedStatuses(98, 9000)...)
	statuses = append(statuses, fakeStatus(803, "ci/later", "success", 2000, "legion-bot[bot]", 77))
	rig.github.head(eighth, &fakeHead{statuses: statuses})

	if gap := rig.laneStartGap(eighth); gap.Reason != cievents.GapLaneStart {
		t.Fatalf("before the full run #80 reads %+v, want the lane start's gap", gap)
	}
	if reason := rig.touched(eighth, "ci/x"); reason != cievents.GapLaneStart {
		t.Errorf("before the full run ci/x at #80 is touched by %q, want %q: the older success must not read as passed", reason, cievents.GapLaneStart)
	}

	code, out := rig.run("--steady-hour", "acme=5400")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()
	if len(headRequests(requests, eighth)) == 0 {
		t.Errorf("the full backfill never read #80, a head open at the lane's start")
	}
	for _, sha := range []string{after, old} {
		if named := headRequests(requests, sha); len(named) != 0 {
			t.Errorf("head %s was read (%v): it was first pushed after the start and whole, or merged 31 days before", sha, named)
		}
	}
	if got := rig.heldStatus(eighth, "ci/x"); got.state != "failure" {
		t.Errorf("ci/x at #80 is held as %+v, want GitHub's newest, the failure", got)
	}
	if got := rig.heldStatus(eighth, "ci/later"); got.state != "success" {
		t.Errorf("ci/later at #80, on the list's page 2 alone, is held as %+v, want its success: the list is read to its end", got)
	}
	if gap := rig.laneStartGap(eighth); gap.Reason != "" || !rig.whole(eighth) {
		t.Errorf("after the full run #80 reads the gap %+v (whole %t), want it covered and whole", gap, rig.whole(eighth))
	}
	line := lastLine(t, out)
	if line.listed != 2 || line.read != 1 || line.covered != 1 || line.notWhole != 0 {
		t.Errorf("the last line lists %d heads, reads %d, covers %d and leaves %d not whole; want 2, 1, 1 and 0:\n%s",
			line.listed, line.read, line.covered, line.notWhole, out)
	}
}

// The ninth head: #90 is open when the lane starts, and GitHub advertises 11 pages of its status
// list. The full run reads ten, publishes no cover, and the head still reads not whole by the start's
// gap; the last line counts it among the heads whose list stopped at 10 pages, and not covered.
// Mutant: the cover published whatever the list's end (the head reads whole; fails).
func TestAStartHeadWhoseStatusListRunsPastTenPagesStaysNotWhole(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	ninth := backfillSHA(90)
	rig.openPR(90, ninth)
	rig.startIntake()
	rig.github.head(ninth, &fakeHead{statuses: pagedStatuses(1001, 1)})

	code, out := rig.run("--steady-hour", "acme=5400")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	pages := 0
	for _, request := range headRequests(rig.github.seen(), ninth) {
		if strings.HasSuffix(request.path, "/statuses") {
			pages++
		}
	}
	if pages != 10 {
		t.Errorf("the run read %d pages of #90's status list, want 10", pages)
	}
	if gap := rig.laneStartGap(ninth); gap.Reason != cievents.GapLaneStart {
		t.Errorf("after ten of 11 pages #90 reads %+v, want the lane start's gap still", gap)
	}
	line := lastLine(t, out)
	if line.capped != 1 || line.covered != 0 || line.notWhole != 1 {
		t.Errorf("the last line counts %d lists stopped at 10 pages, %d heads covered and %d not whole; want 1, 0 and 1:\n%s",
			line.capped, line.covered, line.notWhole, out)
	}
}

// A failed page of a start head's status list publishes no cover, and --statuses-only, which reads
// the list of a head the record holds a row of and reads not whole, never covers one: each leaves the
// head not whole by the start's gap.
// Mutants: the cover published after a failed page; the cover published by --statuses-only (each
// head reads whole; fails).
func TestNoFailedPageOrStatusesOnlyRunCoversAStartHead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failPage int
		args     []string
	}{
		{name: "a failed page", failPage: 1, args: []string{"--steady-hour", "acme=5400"}},
		{name: "--statuses-only", args: []string{"--steady-hour", "acme=5400", "--statuses-only"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.github.installation("acme", 7, 15000)
			sha := backfillSHA(95)
			rig.openPR(95, sha)
			rig.startIntake()
			rig.storeStatus(sha, "ci/x", "success", "legion-bot[bot]", 77)
			rig.github.head(sha, &fakeHead{failPage: tc.failPage, statuses: []map[string]any{
				fakeStatus(951, "ci/x", "success", 10, "legion-bot[bot]", 77),
			}})
			_, out := rig.run(tc.args...)
			if gap := rig.laneStartGap(sha); gap.Reason != cievents.GapLaneStart {
				t.Errorf("after the run (%s) #95 reads %+v, want the lane start's gap still:\n%s", tc.name, gap, out)
			}
			if line := lastLine(t, out); line.covered != 0 {
				t.Errorf("the last line counts %d heads covered, want 0:\n%s", line.covered, out)
			}
		})
	}
}
