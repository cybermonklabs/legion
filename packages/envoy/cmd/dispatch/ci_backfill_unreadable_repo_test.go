package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (r *backfillRig) recordIn(repo, sha string) cievents.Head {
	r.t.Helper()
	head, err := cievents.Read(r.t.Context(), r.db.Pool, repo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s %s: %v", repo, sha, err)
	}
	return head
}

// A repository the full backfill cannot read holds its own heads, each alone, not the CI lane.
// After activation 3, acme/widgets holds R1 and R2, open heads with no row whose check run and suite
// GitHub made after the activation, and a second repository holds U1 and U2, open heads with no row
// whose one status GitHub made after it. The run reads R1 and R2, and cannot read the second
// repository: beta/gadgets, whose installation's token mint answers 500, so the run stops beta and
// reads none of its heads; or acme/yards, whose check-run lists answer 500. The run exits 1 and
// still records the activation's full backfill (backfill_completed_at), its last line ending
// `full backfill of activation 3 recorded; 2 heads of 1 repositories it could not read held`: R1
// and R2 read whole, while U1 and U2 each read one gap, a hold of the head by its checks
// (head_before_activation, not FromStatus), whose cause names the read that failed. A second full
// run, with the repository readable, reads U1 and U2 whole and covers them, and its last line ends
// `full backfill of activation 3 recorded`.
//
// A failure of no one repository records nothing: with acme/yards' check-run lists answering
// GitHub's rate limit, the run exits 1, records no completion, so R1 still reads
// lane_not_backfilled, holds neither U1 nor U2, and its last line ends `not recorded: a read or
// write failed for a cause beyond one repository`.
//
// Mutants (each fails): the completion withheld while a repository could not be read (the last
// line says it is not recorded); no hold of a head the run could not read (U1 reads no gap); the
// hold caused by statuses (U1's gap is FromStatus); a hold a later complete read does not end (U1
// still reads not whole after the second run); a rate limit taken as one repository's failure (the
// completion recorded).
func TestAnUnreadableRepositoryHoldsItsHeadsAloneAndTheRunRecordsItsActivation(t *testing.T) {
	for _, row := range []struct {
		name, repo, step string
		mint, failStatus int
		recorded         bool
	}{
		{name: "its installation's token mint answers 500", repo: "beta/gadgets", step: "installation_stopped",
			mint: http.StatusInternalServerError, recorded: true},
		{name: "its check-run lists answer 500", repo: "acme/yards", step: "check_runs",
			failStatus: http.StatusInternalServerError, recorded: true},
		{name: "its check-run lists answer a rate limit", repo: "acme/yards", failStatus: http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			beta := rig.github.installation("beta", 8, 15000)
			beta.mint = row.mint
			rig.suspend(2, "unreadable-suspend")
			rig.activate(3, "unreadable-activate")
			activation := rig.moveLaneControl(3, time.Hour)
			after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
			r1, r2, u1, u2 := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4)
			rig.openPR(1, r1)
			rig.openPR(2, r2)
			rig.openPRIn(row.repo, 1, u1)
			rig.openPRIn(row.repo, 2, u2)
			for i, sha := range []string{r1, r2} {
				run, suite := int64(401+i), int64(41+i)
				rig.github.head(sha, &fakeHead{
					runs:   []map[string]any{fakeRunAt(run, suite, sha, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
					suites: []map[string]any{fakeSuiteAt(suite, sha, 1, otherCIApp, after(10*time.Minute))},
				})
			}
			unreadable := func(failStatus int) {
				for i, sha := range []string{u1, u2} {
					head := &fakeHead{statuses: []map[string]any{fakeStatusAt(int64(501+i), "ci/u", "success", after(10*time.Minute), "u-ci[bot]", 5)}}
					if failStatus != 0 {
						head.failList, head.failStatus = "check-runs", failStatus
					}
					rig.github.head(sha, head)
				}
			}
			unreadable(row.failStatus)
			completed := func() bool {
				t.Helper()
				var recorded bool
				if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null from ci_lane_controls where generation = 3`).
					Scan(&recorded); err != nil {
					t.Fatalf("read the backfill completion of activation 3: %v", err)
				}
				return recorded
			}
			holds := func(sha string) []string {
				t.Helper()
				rows, err := rig.db.Pool.Query(t.Context(), `select cause_kind || ' ' || cause_delivery from ci_lane_head_holds
					where generation = 3 and repo = lower($1) and head_sha = $2`, row.repo, sha)
				if err != nil {
					t.Fatalf("read the holds of %s %s: %v", row.repo, sha, err)
				}
				causes, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the holds of %s %s: %v", row.repo, sha, err)
				}
				return causes
			}
			if completed() {
				t.Fatal("activation 3 records a completed full backfill before any run")
			}
			args := []string{"--steady-hour", "acme=5400", "--steady-hour", "beta=5400"}

			code, out := rig.run(args...)
			t.Logf("the first run:\n%s", out)
			if code != 1 {
				t.Errorf("the first run exited %d, want 1: it could not read %s", code, row.repo)
			}
			line := lastLine(t, out)
			if !row.recorded {
				if want := "full backfill of activation 3 not recorded: a read or write failed for a cause beyond one repository"; line.completion != want {
					t.Errorf("the first run's last line ends %q, want %q", line.completion, want)
				}
				if completed() || !rig.laneNotBackfilled(r1) {
					t.Errorf("after a rate limit activation 3 records a completed full backfill %t, and R1 reads gaps %+v; want none recorded and %s",
						completed(), rig.record(r1).Missing, cievents.GapLaneNotBackfilled)
				}
				for _, sha := range []string{u1, u2} {
					if got := holds(sha); len(got) != 0 {
						t.Errorf("after a rate limit %s %s is held by %v, want no hold", row.repo, sha, got)
					}
				}
				return
			}
			if want := "full backfill of activation 3 recorded; 2 heads of 1 repositories it could not read held"; line.completion != want {
				t.Errorf("the first run's last line ends %q, want %q", line.completion, want)
			}
			if !completed() {
				t.Errorf("after the first run activation 3 records no completed full backfill, though it could not read %s alone", row.repo)
			}
			for _, sha := range []string{r1, r2} {
				if got := rig.record(sha); !got.Known || !got.Whole() {
					t.Errorf("after the first run %s %s is known %t with gaps %+v, want whole", backfillRepo, sha, got.Known, got.Missing)
				}
			}
			held := []cievents.Gap{{Reason: cievents.GapHeadBeforeActivation}}
			for _, sha := range []string{u1, u2} {
				if got := rig.recordIn(row.repo, sha).Missing; !slices.Equal(got, held) {
					t.Errorf("after the first run %s %s reads the gaps %+v, want %+v alone: the run could not read it", row.repo, sha, got, held)
				}
				cause := contracts.GithubCheckRun + " backfill:unread:" + row.step + ":" + row.repo + ":" + sha + ":"
				if got := holds(sha); len(got) != 1 || !strings.HasPrefix(got[0], cause) {
					t.Errorf("after the first run %s %s is held by %v, want one hold caused by %s…", row.repo, sha, got, cause)
				}
			}

			rig.github.mu.Lock()
			beta.mint = 0
			rig.github.mu.Unlock()
			unreadable(0)
			rig.clock.Advance(time.Hour)
			code, out = rig.run(args...)
			t.Logf("the second run:\n%s", out)
			if code != 0 {
				t.Fatalf("the second run exited %d, want 0", code)
			}
			if got, want := lastLine(t, out).completion, "full backfill of activation 3 recorded"; got != want {
				t.Errorf("the second run's last line ends %q, want %q", got, want)
			}
			for _, sha := range []string{u1, u2} {
				if got := rig.recordIn(row.repo, sha); !got.Known || !got.Whole() {
					t.Errorf("after the second run %s %s is known %t with gaps %+v, want whole", row.repo, sha, got.Known, got.Missing)
				}
			}
		})
	}
}
