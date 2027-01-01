package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func (r *backfillRig) serve(on bool) {
	r.t.Helper()
	r.exec(`update ci_lane_controls set backfill_completed_at = now(), serving = $1`, on)
}

func (r *backfillRig) mergedFor(issue int, sha string) {
	r.t.Helper()
	r.mergedPR(issue, sha, backfillStart.Add(-40*24*time.Hour))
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

func TestTheNeededRunReadsOnlyCommitsWithAnEmptyRecord(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.activatedElevenMinutesAgo()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	empty, unfinished, noCI, refused, open := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5)
	every := []string{empty, unfinished, noCI, refused, open}
	rig.openIssues(4)
	for issue, sha := range map[int]string{1: empty, 2: unfinished, 3: noCI, 4: refused} {
		rig.mergedFor(issue, sha)
	}
	rig.openPR(5, open)
	now := time.Now()
	rig.storeSuiteAt(unfinished, 21, 2, now)
	rig.storeCheckRunAt(unfinished, 201, 21, "build", now, now)
	if head := rig.record(unfinished); !head.Known || head.Whole() {
		t.Fatalf("the fixture's unfinished record reads %+v, want one with a gap", head)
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

	if want := []string{empty, noCI, refused}; code != 1 || !slices.Equal(rig.asked(every...), want) || !rig.whole(empty) {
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
