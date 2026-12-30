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

func (r *backfillRig) headHolds(generation int64, repo, sha string) []string {
	r.t.Helper()
	rows, err := r.db.Pool.Query(r.t.Context(), `select cause_kind || ' ' || cause_delivery from ci_lane_head_holds
		where generation = $1 and repo = lower($2) and head_sha = $3`, generation, repo, sha)
	if err != nil {
		r.t.Fatalf("read the holds of %s %s: %v", repo, sha, err)
	}
	causes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the holds of %s %s: %v", repo, sha, err)
	}
	return causes
}

// A repository the full backfill cannot read holds its own heads, each alone, not the CI lane.
// After activation 3, acme/widgets holds R1 and R2, open heads with no row whose check run and suite
// GitHub made after the activation, and a second repository holds U1 and U2, open heads with no row
// whose one status GitHub made after it. The run reads R1 and R2, and cannot read the second
// repository: beta/gadgets, whose installation's token mint answers 500, so the run stops beta and
// reads none of its heads; acme/yards, whose check-run lists answer 500; or acme/gadgets, the first
// repository of acme the run lists, whose installation lookup answers 404 as for a repository the
// App lost, so the run mints acme's token through acme/widgets and reads acme/widgets. The run exits
// 1 and still records the activation's full backfill (backfill_completed_at), its last line ending
// `full backfill of activation 3 recorded; 2 heads of 1 repositories it could not read held`: R1
// and R2 read whole, while U1 and U2 each read one gap, a hold of the head by its checks
// (head_before_activation, not FromStatus), whose cause names the read that failed. A second full
// run, with the repository readable, reads U1 and U2 whole and covers them, and its last line ends
// `full backfill of activation 3 recorded`.
//
// A failure of no one repository records nothing: with acme/yards' check-run lists answering
// GitHub's rate limit, or beta's GET /rate_limit answering one, the run exits 1, records no
// completion, so R1 still reads lane_not_backfilled, holds neither U1 nor U2, and its last line
// ends `not recorded: a read or write failed for a cause beyond one repository`.
//
// Mutants (each fails): the completion withheld while a repository could not be read (the last
// line says it is not recorded); no hold of a head the run could not read (U1 reads no gap); the
// hold caused by statuses (U1's gap is FromStatus); a hold a later complete read does not end (U1
// still reads not whole after the second run); a rate limit taken as one repository's failure, at a
// list or at GET /rate_limit (the completion recorded); acme's token minted through its first
// repository alone (acme stopped, so R1 and R2 are held and not whole).
func TestAnUnreadableRepositoryHoldsItsHeadsAloneAndTheRunRecordsItsActivation(t *testing.T) {
	for _, row := range []struct {
		name, repo, step              string
		mint, failStatus, limitStatus int
		lost, recorded                bool
	}{
		{name: "its installation's token mint answers 500", repo: "beta/gadgets", step: "installation_stopped",
			mint: http.StatusInternalServerError, recorded: true},
		{name: "its check-run lists answer 500", repo: "acme/yards", step: "check_runs",
			failStatus: http.StatusInternalServerError, recorded: true},
		{name: "its installation lookup answers 404, the first repository of its owner", repo: "acme/gadgets", step: "token",
			lost: true, recorded: true},
		{name: "its check-run lists answer a rate limit", repo: "acme/yards", failStatus: http.StatusForbidden},
		{name: "its installation's GET /rate_limit answers a rate limit", repo: "beta/gadgets", limitStatus: http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			acme := rig.github.installation("acme", 7, 15000)
			beta := rig.github.installation("beta", 8, 15000)
			beta.mint, beta.limitStatus = row.mint, row.limitStatus
			if row.lost {
				_, name, _ := strings.Cut(row.repo, "/")
				acme.lost = map[string]bool{name: true}
			}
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
				return rig.headHolds(3, row.repo, sha)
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
			beta.mint, acme.lost = 0, nil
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

// A head the full backfill cannot read is held only where its record reads neither whole nor
// running. After activation 3, K is an open head of acme/widgets whose record holds one check run
// of a suite GitHub made after the activation and the record does not hold, so its one gap is that
// suite running (suite_running); U, an open head of acme/widgets with no row; B, an open head of
// beta/gadgets with no row whose one status GitHub made after the activation. The run cannot read
// acme/widgets: acme's installation is refused (40 % of the limit 100 less the reading 40 leaves no
// allowance), or K's and U's check-run lists answer 500. It exits 1, records the activation's full
// backfill, and its last line ends `recorded; 1 heads of 1 repositories it could not read held`: K
// holds no hold and reads its running suite alone, so it reads whole once the suite completes; U
// reads a hold of the head by its checks; B reads whole.
//
// Mutant: a head held whatever its record reads (K is held and reads head_before_activation, and
// the last line counts 2 heads).
func TestAHeadTheBackfillCannotReadIsNotHeldWhileItsOnlyGapsAreSuitesRunning(t *testing.T) {
	for _, row := range []struct {
		name, reading string
		limit         int
		failStatus    int
	}{
		{name: "its installation is refused", reading: "acme=40", limit: 100},
		{name: "its check-run lists answer 500", reading: "acme=5400", limit: 15000, failStatus: http.StatusInternalServerError},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, row.limit)
			rig.github.installation("beta", 8, 15000)
			rig.suspend(2, "running-suspend")
			rig.activate(3, "running-activate")
			activation := rig.moveLaneControl(3, time.Hour)
			after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
			k, u, b := backfillSHA(1), backfillSHA(2), backfillSHA(3)
			rig.openPR(1, k)
			rig.openPR(2, u)
			rig.openPRIn("beta/gadgets", 1, b)
			rig.storeCheckRunAt(k, 601, 61, "build", after(10*time.Minute), after(11*time.Minute))
			for _, sha := range []string{k, u} {
				head := &fakeHead{}
				if row.failStatus != 0 {
					head.failList, head.failStatus = "check-runs", row.failStatus
				}
				rig.github.head(sha, head)
			}
			rig.github.head(b, &fakeHead{statuses: []map[string]any{fakeStatusAt(701, "ci/b", "success", after(10*time.Minute), "b-ci[bot]", 6)}})
			running := func() bool {
				t.Helper()
				gaps := backfillGaps(rig.record(k))
				return len(gaps) > 0 && !slices.ContainsFunc(gaps, func(gap cievents.Gap) bool { return gap.Reason != cievents.GapSuiteRunning })
			}
			if !rig.known(k) || !running() {
				t.Fatalf("before the run K is known %t with gaps %+v, want known with its suite running alone", rig.known(k), rig.record(k).Missing)
			}

			code, out := rig.run("--steady-hour", row.reading, "--steady-hour", "beta=5400")
			t.Logf("the run:\n%s", out)
			if code != 1 {
				t.Errorf("the run exited %d, want 1: it could not read %s", code, backfillRepo)
			}
			if got, want := lastLine(t, out).completion, "full backfill of activation 3 recorded; 1 heads of 1 repositories it could not read held"; got != want {
				t.Errorf("the run's last line ends %q, want %q", got, want)
			}
			if got := rig.headHolds(3, backfillRepo, k); len(got) != 0 || !running() {
				t.Errorf("after the run K is held by %v with gaps %+v, want no hold and its suite running alone", got, rig.record(k).Missing)
			}
			if got, want := rig.record(u).Missing, []cievents.Gap{{Reason: cievents.GapHeadBeforeActivation}}; !slices.Equal(got, want) {
				t.Errorf("after the run U reads the gaps %+v, want %+v alone: the run could not read it", got, want)
			}
			if got := rig.recordIn("beta/gadgets", b); !got.Known || !got.Whole() {
				t.Errorf("after the run B is known %t with gaps %+v, want whole", got.Known, got.Missing)
			}
		})
	}
}

// A head whose status list the full backfill cannot read is held by its statuses, though the run
// read and published its checks. After activation 3, S is an open head of acme/widgets with no row;
// GitHub holds one completed check run of S and its suite, made after the activation, and S's
// status list answers 500. The run publishes S's run and suite, which the CI intake applies, after
// which S would read whole by its checks alone; the run decides from S as it read before the run
// published anything of it (no row), exits 1, records the activation's full backfill, and its last
// line ends `recorded; 1 heads of 1 repositories it could not read held`: S reads one gap, a hold
// of the head by its statuses alone (head_before_activation, FromStatus), caused by its status
// list. A second full run, with the status list answering one status, reads S whole and covers it.
//
// Mutant: a failed read judged once the run's own answers are applied (S reads whole after the
// first run with no hold, so no later run reads its statuses).
func TestAHeadWhoseStatusListFailsIsHeldByItsStatusesThoughTheRunReadItsChecks(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "status-list-suspend")
	rig.activate(3, "status-list-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	s := backfillSHA(1)
	rig.openPR(1, s)
	checks := func() *fakeHead {
		return &fakeHead{
			runs:   []map[string]any{fakeRunAt(301, 31, s, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
			suites: []map[string]any{fakeSuiteAt(31, s, 1, otherCIApp, after(10*time.Minute))},
		}
	}
	failing := checks()
	failing.failList, failing.failStatus = "statuses", http.StatusInternalServerError
	rig.github.head(s, failing)

	code, out := rig.run("--steady-hour", "acme=5400")
	t.Logf("the first run:\n%s", out)
	if code != 1 {
		t.Errorf("the first run exited %d, want 1: it could not read S's status list", code)
	}
	if got, want := lastLine(t, out).completion, "full backfill of activation 3 recorded; 1 heads of 1 repositories it could not read held"; got != want {
		t.Errorf("the first run's last line ends %q, want %q", got, want)
	}
	held := []cievents.Gap{{Reason: cievents.GapHeadBeforeActivation, FromStatus: true}}
	if got := rig.record(s); !got.Known || !slices.Equal(got.Missing, held) {
		t.Errorf("after the first run S is known %t with gaps %+v, want known with %+v alone: the run read its checks and not its statuses",
			got.Known, got.Missing, held)
	}
	cause := contracts.GithubStatusKind + " backfill:unread:status_list:" + backfillRepo + ":" + s + ":"
	if got := rig.headHolds(3, backfillRepo, s); len(got) != 1 || !strings.HasPrefix(got[0], cause) {
		t.Errorf("after the first run S is held by %v, want one hold caused by %s…", got, cause)
	}

	readable := checks()
	readable.statuses = []map[string]any{fakeStatusAt(3001, "ci/s", "success", after(10*time.Minute), "s-ci[bot]", 7)}
	rig.github.head(s, readable)
	rig.clock.Advance(time.Hour)
	code, out = rig.run("--steady-hour", "acme=5400")
	t.Logf("the second run:\n%s", out)
	if code != 0 {
		t.Fatalf("the second run exited %d, want 0", code)
	}
	if got, want := lastLine(t, out).completion, "full backfill of activation 3 recorded"; got != want {
		t.Errorf("the second run's last line ends %q, want %q", got, want)
	}
	if got := rig.record(s); !got.Known || !got.Whole() {
		t.Errorf("after the second run S is known %t with gaps %+v, want whole", got.Known, got.Missing)
	}
}
