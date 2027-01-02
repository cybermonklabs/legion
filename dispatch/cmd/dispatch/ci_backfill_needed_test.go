package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

func (r *backfillRig) serve(on bool) {
	r.t.Helper()
	r.exec(`update ci_lane_controls set backfill_completed_at = case when $1 then now() end, serving = $1`, on)
}

func (r *backfillRig) mergedFor(issue int, sha string) {
	r.t.Helper()
	r.mergedForAt(issue, sha, backfillStart.Add(-40*24*time.Hour))
}

func (r *backfillRig) mergedForAt(issue int, sha string, at time.Time) {
	r.t.Helper()
	r.mergedPR(issue, sha, at)
	r.exec(`update pull_request_heads set issue_key = 'ACME-' || number where number = $1`, issue)
}

func passedHead(sha string, id int64) *fakeHead {
	return &fakeHead{runs: []map[string]any{fakeCheckRun(id, id, sha, "build", "completed", "success")},
		suites: []map[string]any{fakeCheckSuite(id, sha, 1)}, workflowRuns: []map[string]any{fakeWorkflowRun(id, id, sha)}}
}

func (r *backfillRig) asked(shas ...string) []string {
	var asked []string
	for _, sha := range shas {
		if len(headRequests(r.github.seen(), sha)) > 0 {
			asked = append(asked, sha)
		}
	}
	return asked
}

func (r *backfillRig) forgetRequests() {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	r.github.requests = nil
}

func TestTheNeededRunReadsOnlyCommitsThatNoEventCompletes(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	empty, unfinished, noCI, refused, open, complete := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5), backfillSHA(6)
	lateEmpty, lateGap, twice := backfillSHA(7), backfillSHA(8), backfillSHA(9)
	every := []string{empty, unfinished, noCI, refused, open, complete, lateEmpty, lateGap, twice}
	rig.openIssues(10)
	now := time.Now()
	for issue, sha := range map[int]string{1: empty, 3: noCI, 4: refused, 9: twice} {
		rig.mergedFor(issue, sha)
	}
	for issue, sha := range map[int]string{2: unfinished, 6: complete, 7: lateEmpty, 8: lateGap, 10: twice} {
		rig.mergedForAt(issue, sha, now)
	}
	rig.openPR(5, open)
	rig.storeSuiteAt(unfinished, 21, 2, now)
	rig.storeCheckRunAt(unfinished, 201, 21, "build", now, now)
	rig.storeRun(complete, 601, 61, "build", false)
	rig.github.head(complete, passedHead(complete, 601))
	rig.github.head(lateEmpty, passedHead(lateEmpty, 701))
	rig.storeStatusAt(lateGap, "lint", "success", 801, now.Add(-time.Hour))
	rig.github.head(lateGap, passedHead(lateGap, 802))
	rig.storeRun(twice, 901, 91, "label", false)
	rig.github.head(twice, passedHead(twice, 901))
	if short, whole := rig.record(unfinished), rig.record(complete); !short.Known || short.Whole() || !whole.Whole() {
		t.Fatalf("the fixture's records read %+v and %+v, want one with a gap and a whole one", short, whole)
	}
	rig.github.head(empty, passedHead(empty, 301))
	failing := startedAgainHead(refused)
	failing.attemptStatus = http.StatusInternalServerError
	rig.github.head(refused, failing)

	if code, out := rig.run("--needed"); code != 0 || len(rig.github.seen()) != 0 {
		t.Errorf("before the record serves the run exited %d and sent %d requests, want 0 and none:\n%s", code, len(rig.github.seen()), out)
	}
	rig.serve(true)

	code, out := rig.run("--needed")

	if want := []string{empty, noCI, refused, lateEmpty, lateGap, twice}; code != 1 || !slices.Equal(rig.asked(every...), want) || !rig.whole(empty) {
		t.Errorf("the run exited %d, asked for %v and left the empty record whole %t, want 1, %v and true:\n%s",
			code, rig.asked(every...), rig.whole(empty), want, out)
	}
	if want := "ci-backfill: GitHub holds no CI for: acme/widgets " + noCI + " (needed by ACME-3)"; !strings.Contains(out, want) || strings.Contains(out, "complete:") {
		t.Errorf("the run wrote no line %q, or it says whether a full backfill is complete:\n%s", want, out)
	}

	rig.forgetRequests()
	rig.github.head(refused, startedAgainHead(refused))
	code, out = rig.run("--needed")
	if want := []string{noCI, refused}; code != 0 || !slices.Equal(rig.asked(every...), want) || !rig.whole(refused) {
		t.Errorf("once GitHub answers, the next run exited %d, asked for %v and left the commit whole %t, want 0, %v and true:\n%s",
			code, rig.asked(every...), rig.whole(refused), want, out)
	}

	rig.forgetRequests()
	code, out = rig.run("--needed=all")
	if want := []string{unfinished, noCI, complete}; code != 0 || !slices.Equal(rig.asked(every...), want) {
		t.Errorf("--needed=all exited %d and asked for %v, want 0 and %v, which no backfill has covered:\n%s", code, rig.asked(every...), want, out)
	}
}

func TestABackfillReadsAnOldCommitWhoseRecordHoldsOnlyANewSuite(t *testing.T) {
	old := backfillSHA(1)
	for name, form := range map[string]struct {
		args []string
		pr   func(*backfillRig)
	}{
		"the full run": {nil, func(r *backfillRig) { r.openPR(1, old) }},
		"--head":       {[]string{"--head", backfillRepo + "@" + old}, func(r *backfillRig) { r.openPR(1, old) }},
		"--needed":     {[]string{"--needed"}, func(r *backfillRig) { r.mergedFor(1, old) }},
		"--needed=all": {[]string{"--needed=all"}, func(r *backfillRig) { r.mergedFor(1, old) }},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.activatedElevenMinutesAgo()
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			rig.openIssues(1)
			form.pr(rig)
			rig.github.head(old, &fakeHead{
				runs:         []map[string]any{fakeCheckRun(101, 11, old, "build", "completed", "failure"), fakeCheckRun(201, 21, old, "label", "completed", "success")},
				suites:       []map[string]any{fakeCheckSuite(11, old, 1), fakeCheckSuite(21, old, 1)},
				workflowRuns: []map[string]any{fakeWorkflowRun(901, 11, old), fakeWorkflowRun(902, 21, old)},
			})
			rig.storeRun(old, 201, 21, "label", false)
			rig.serve(true)
			if head := rig.record(old); !head.Whole() || len(head.Runs) != 1 {
				t.Fatalf("the fixture's record reads %+v, want the new suite's run alone, whole", head)
			}

			code, out := rig.run(form.args...)

			if head := rig.record(old); code != 0 || !head.Whole() || len(head.Runs) != 2 || head.Runs[0].Name != "build" {
				t.Errorf("the run exited %d and the record reads %+v, want 0 and the older failed build too:\n%s", code, head, out)
			}
			rig.forgetRequests()
			if code, out := rig.run(form.args...); code != 0 || len(rig.asked(old)) != 0 {
				t.Errorf("a second run exited %d and asked for the covered commit %t, want 0 and false:\n%s", code, len(rig.asked(old)) != 0, out)
			}
		})
	}
}

func TestTheNeededRunOfAllIssuesReadsTheClosedOnes(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	proven, byHand := backfillSHA(1), backfillSHA(2)
	rig.openIssues(2)
	rig.exec(`update issues set closed_at = now(), status = 'done'`)
	for issue, sha := range map[int]string{1: proven, 2: byHand} {
		rig.mergedFor(issue, sha)
		rig.github.head(sha, passedHead(sha, int64(issue*100+1)))
	}
	for issue, attribute := range map[string]string{"ACME-1": ` ci_check="build"`, "ACME-2": ""} {
		rig.exec(`with document as (
				insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
				values ($1, 'ACME', 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"user","id":"alice"}') returning id
			)
			insert into artifact_versions (artifact_id, number, markdown) select id, 1, $2 from document`,
			issue, ":::check{#build when=\"before_merge\" negative_control=\"A failing build.\""+attribute+"}\nThe build passes.\n:::\n")
	}
	rig.serve(true)

	if code, out := rig.run("--needed"); code != 0 || len(rig.asked(proven, byHand)) != 0 {
		t.Errorf("--needed exited %d and asked for %v, want 0 and no commit of a closed issue:\n%s", code, rig.asked(proven, byHand), out)
	}
	rig.serve(false)
	if code, out := rig.run("--needed=all"); code != 0 || !slices.Equal(rig.asked(proven, byHand), []string{proven}) || !rig.whole(proven) {
		t.Errorf("--needed=all exited %d, asked for %v and left the record whole %t, want 0, %s alone and true:\n%s",
			code, rig.asked(proven, byHand), rig.whole(proven), proven, out)
	}
	var permitted bool
	if err := rig.db.Pool.QueryRow(t.Context(), `select exists (select 1 from ci_lane_controls where backfill_completed_at is not null)`).Scan(&permitted); err != nil || permitted {
		t.Errorf("after --needed=all a full backfill is recorded: %t (%v), want none, for it would permit ci-lane serve", permitted, err)
	}
}

func TestASecondBackfillIsRefused(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	sha := backfillSHA(1)
	rig.openPR(1, sha)
	rig.github.head(sha, passedHead(sha, 101))
	rig.serve(true)
	other, err := rig.db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if held, err := advisorystore.LockDutyLease("ci-backfill").Try(t.Context(), other); err != nil || !held {
		other.Release()
		t.Fatalf("the other run took the lock: %t (%v)", held, err)
	}

	for _, run := range []struct {
		args []string
		want int
	}{{nil, 2}, {[]string{"--statuses-only"}, 2}, {[]string{"--head", backfillRepo + "@" + sha}, 2}, {[]string{"--needed=all"}, 2}, {[]string{"--needed"}, 0}} {
		if code, out := rig.run(run.args...); code != run.want || !strings.Contains(out, "another backfill runs") {
			t.Errorf("beside another run `ci-backfill %s` exited %d, want %d and that another runs:\n%s", strings.Join(run.args, " "), code, run.want, out)
		}
	}
	if requests := rig.github.seen(); len(requests) != 0 {
		t.Errorf("the refused runs sent %d requests to GitHub, want none", len(requests))
	}

	if err := other.Conn().Close(t.Context()); err != nil {
		t.Errorf("end the other run's session: %v", err)
	}
	other.Release()
	if code, out := rig.run(); code != 0 || !rig.whole(sha) {
		t.Errorf("once the other run has ended the full run exited %d, want 0 and the head whole:\n%s", code, out)
	}
}
