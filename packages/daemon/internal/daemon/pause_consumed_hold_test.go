package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (r *pauseDaemonRig) seedHeldWithNoIssueRecord(c supervise.Claim) {
	r.t.Helper()
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.project, c.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", c.Tree, err)
	}
	if _, err := r.st.AdmitClaim(r.ctx, c); err != nil {
		r.t.Fatalf("put %s: %v", c.Token, err)
	}
	writePrompt(r.t, r.cfg, c.Token)
	r.board.show(c.Issue, "in_progress")
	r.rt.holdPod(c.Issue)
	held, err := r.pool.Exec(r.ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, held_at)
		select conversion_id, $1, 'operator', $2, $3, $4, $5, 1, $6, null, $7, $8 from upgrade_cutover where state <> 'reversed'`,
		string(c.Token), r.cfg.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session, r.clock.Now().UTC())
	if err != nil || held.RowsAffected() != 1 {
		r.t.Fatalf("hold %s, whose issue has no record, = %d rows, %v; want one hold", c.Token, held.RowsAffected(), err)
	}
}

func (r *pauseDaemonRig) consumeHold(token claim.Token) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's resume of %s = %d %s, want 200", token, status, body)
	}
}

func (r *pauseDaemonRig) launchedInItsKeptSession(token claim.Token, when string, want int) {
	r.t.Helper()
	launched := r.rt.launchesOf(token)
	if len(launched) != want {
		r.t.Fatalf("%s %s was launched %d times, want %d", when, token, len(launched), want)
	}
	for _, launch := range launched {
		if !launch.resumed {
			r.t.Fatalf("%s %s was launched in a new session, want each launch to resume its kept session", when, token)
		}
	}
}

func (r *pauseDaemonRig) resumeAgainLaunchesNothing(token claim.Token, want int) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusConflict || !strings.Contains(string(body), pause.CodeNotPaused) {
		r.t.Fatalf("a repeated resume = %d %s, want 409 %s", status, body, pause.CodeNotPaused)
	}
	r.twoSweeps()
	r.launchedInItsKeptSession(token, "after a repeated resume", want)
}

func TestAHoldConsumedUnderAnOperatorsPauseLaunchesItsClaimOnceInItsKeptSessionAtTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		record bool
		paused bool
		parked bool
	}{
		{name: "its issue has a record", record: true, paused: true},
		{name: "its issue has no record", paused: true},
		{name: "its issue left the workflow during the pause", record: true, paused: true, parked: true},
		{name: "control: no pause"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseScopeRig(t)
			issue := r.issue(1)
			held := r.stopped(issue, claim.RoleTester)
			if tc.record {
				r.seed(r.root(issue, phase.Testing), held)
				r.holdClaim(held)
			} else {
				r.seedHeldWithNoIssueRecord(held)
			}
			r.boot()

			if !tc.paused {
				r.consumeHold(held.Token)
				r.awaitLaunch(held.Token, 1)
				r.twoSweeps()
				r.launchedInItsKeptSession(held.Token, "after the consumption", 1)
				return
			}
			r.pauseProject()
			r.twoSweeps()
			r.consumeHold(held.Token)
			r.twoSweeps()
			r.launchedInItsKeptSession(held.Token, "after the consumption under the pause", 0)
			if standing := r.standingHolds(held.Token); standing != 0 {
				t.Fatalf("%s has %d standing holds after the consumption, want none", held.Token, standing)
			}

			if tc.parked {
				r.board.show(issue, "backlog")
				r.applyFact("dispatch", "park", intake.DispatchIssue{Key: issue, Seq: 2, Type: "task", Status: "backlog", Title: issue,
					Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
				r.eventually("the issue to stand in backlog", func() bool {
					return r.count(`select count(*) from issues where key = $1 and status = 'backlog'`, issue) == 1
				})
			}
			r.resumeProject()
			want := 1
			if tc.parked {
				want = 0
				r.eventually("the owed start of the claim whose issue left the workflow to finish without acting", func() bool {
					for _, line := range r.lines("outbox start of an issue that has left the workflow; finished without acting") {
						if line["issue"] == issue && line["role"] == string(held.Role) {
							return true
						}
					}
					return false
				})
			} else {
				r.awaitLaunch(held.Token, 1)
			}
			r.twoSweeps()
			r.launchedInItsKeptSession(held.Token, "after the authorized resume", want)
			if c := r.claim(held.Token); c.Session != held.Session {
				t.Fatalf("after the resume %s holds session %q, want its kept session %q", held.Token, c.Session, held.Session)
			}
			r.resumeAgainLaunchesNothing(held.Token, want)
		})
	}
}
