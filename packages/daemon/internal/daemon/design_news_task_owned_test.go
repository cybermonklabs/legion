package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const newsMergingMember = "LEGION-603"

// A worker owed news of the approved design gets one of three answers, by its claim's task-launch rows
// (settleNews). A claim with an active binding is the task workflow's: a legacy news-only start would
// duplicate the step the task path owns, so the news goes to QueueTaskClaimApprovalNews, which queues
// nothing, takes no delivery credit and leaves the told row owed. A claim whose launch rows have all ended
// keeps the legacy start. A claim with no launch row is a session an earlier release left: no start, and
// the told row stays owed. In every case the root architect, which holds an active task launch too, gets its
// news start, and a merger keeps its legacy start with an active binding too, since its gate-opening notice
// rides that start.
func TestNewsOfAWorkerFollowsItsClaimsTaskBinding(t *testing.T) {
	t.Parallel()
	worked := fmt.Sprintf("%s/%s@%s", reconcileRoot, claim.RoleImplementer, phase.Implementing)
	architect := fmt.Sprintf("%s/%s@", reconcileRoot, claim.RoleArchitect)
	merger := fmt.Sprintf("%s/%s@%s", newsMergingMember, claim.RoleMerger, phase.Merging)
	for _, tc := range []struct {
		name   string
		launch string // the worker's launch row: "active", "ended" or none
		starts []string
		seam   int
		owned  int
	}{
		{name: "an active binding", launch: "active", starts: []string{architect, merger}, seam: 1},
		{name: "ended bindings only", launch: "ended", starts: []string{worked, architect, merger}},
		{name: "no launch row", starts: []string{architect, merger}, owned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			r.member(reconcileChild, reconcileRoot, phase.Accepting)
			r.member(newsMergingMember, reconcileRoot, phase.Merging)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			r.owesOpening(reconcileRoot, record.AudienceHolder)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.told(newsMergingMember, record.AudienceHolder, 4)
			r.owesOpening(newsMergingMember, record.AudienceHolder)
			worker := r.holder(reconcileRoot, claim.RoleImplementer, supervise.StateIdle, 1)
			mergerClaim := r.holder(newsMergingMember, claim.RoleMerger, supervise.StateIdle, 1)
			architectClaim := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
			r.launch(reconcileRoot, architectClaim, false)
			r.launch(newsMergingMember, mergerClaim, false)
			switch tc.launch {
			case "active":
				r.launch(reconcileRoot, worker, false)
			case "ended":
				r.launch(reconcileRoot, worker, true)
			default:
				r.leftByEarlierRelease = map[claim.Token]bool{worker: true}
			}
			before := r.toldOf(reconcileRoot, record.AudienceHolder)
			logs, log := watchedLog()
			r.runner.log = log

			if err := r.reconcile(0); err != nil {
				t.Fatalf("settle the tree's news: %v", err)
			}

			got := startsTo(r.newsStarts())
			slices.Sort(got)
			want := slices.Sorted(slices.Values(tc.starts))
			if !slices.Equal(got, want) {
				t.Fatalf("the news queued the news-only starts %q, want %q", got, want)
			}
			for _, other := range []struct {
				what, where string
			}{
				{"supervise rows that are no news-only start", `kind = 'supervise' and not coalesce((payload->>'news')::boolean, false)`},
				{"agent messages", `kind = 'agent_message'`},
				{"role messages", `kind = 'role_message'`},
			} {
				if rows := r.outboxRowsWhere(other.where); rows != 0 {
					t.Fatalf("the news queued %d %s, want none: it queues news-only starts alone", rows, other.what)
				}
			}
			for _, lines := range []struct {
				message string
				want    int
				says    string
			}{
				{newsTaskClaimApprovalLine, tc.seam, ""},
				{newsTaskOwnedLine, tc.owned, newsTaskOwnedReason},
			} {
				logged := releaseLogLines(logs, lines.message)
				if len(logged) != lines.want {
					t.Fatalf("the news logged %q, want %d such lines", logged, lines.want)
				}
				for _, line := range logged {
					if !strings.Contains(line, "claim="+string(worker)) || !strings.Contains(line, lines.says) {
						t.Fatalf("the news logged %q, want it to name the claim %s and say %q", line, worker, lines.says)
					}
				}
			}
			if tc.seam+tc.owned > 0 {
				after := r.toldOf(reconcileRoot, record.AudienceHolder)
				if !after.OpeningOwed || after.Versions[record.DesignStepSpec] != 4 ||
					after.Versions[record.DesignStepSpec] != before.Versions[record.DesignStepSpec] {
					t.Fatalf("the told row of the worker is %+v after the news queued no start (before %+v), want version 4 and its opening still owed",
						after, before)
				}
			}
		})
	}
}

// launch gives the claim a task launch on issue, as the task workflow's start of it does; ended marks the
// launch ended, as the end of its process does.
func (r *newsReconcileRig) launch(issue string, token claim.Token, ended bool) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		_, err := tx.Exec(r.ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
			select $1, 'news-binding', gen_random_uuid(), 1, $2, team_run, case when $3 then now() end
			from task_issue_custody where issue = $1`, issue, string(token), ended)
		return err
	})
}

func (r *newsReconcileRig) outboxRowsWhere(where string) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where `+where).Scan(&rows); err != nil {
		r.t.Fatalf("count the outbox rows where %s: %v", where, err)
	}
	return rows
}
