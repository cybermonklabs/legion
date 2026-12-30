package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const replacedDraft = 301

func (r *stepRecordsRig) seedReplaced(draft int, created createdIssue, spec string) {
	r.t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, entry) values ($1, 'implementer', $2, $3, '', 1)`,
			r.key, string(r.token(claim.RoleImplementer)), stepRecordsHead); err != nil {
			return err
		}
		pr := stepRecordsPullRequest(r.key, draft)
		pr.Base = claim.IssueBranch(r.key) + "-ci-base"
		return r.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		r.t.Fatalf("record %s as an earlier daemon left it: %v", r.key, err)
	}
}

func (r *stepRecordsRig) closeUnmerged(number int, base string) {
	r.t.Helper()
	r.github.closedUnmerged(number)
	payload, err := json.Marshal(map[string]string{"action": "closed", "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number), "merged": "false",
		"head_sha": stepRecordsHead, "base_ref": base, "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		r.t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), number), "github", fmt.Sprintf("pr-%d-closed", number), string(payload))
}

func (r *stepRecordsRig) goalTimerForBranchRead() (int64, record.GoalCheck) {
	r.t.Helper()
	goal := record.GoalCheck{Issue: r.key}
	var id int64
	var payload []byte
	var nextAt time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select outbox.id, outbox.payload, outbox.next_at,
		goal_checks.opening, goal_checks.generation, goal_checks.opened_at, goal_checks.due_at
		from outbox join goal_checks on goal_checks.issue = outbox.issue
		where outbox.issue = $1 and outbox.kind = $2 and outbox.attempts = 0
			and outbox.last_error = '' and outbox.lease_until is null`, r.key, string(record.OutboxKindGoalCheckDue)).
		Scan(&id, &payload, &nextAt, &goal.Opening, &goal.Generation, &goal.OpenedAt, &goal.DueAt); err != nil {
		r.t.Fatalf("read the scheduled goal check of %s: %v", r.key, err)
	}
	var due record.GoalCheckDue
	if err := json.Unmarshal(payload, &due); err != nil {
		r.t.Fatalf("decode the scheduled goal check of %s: %v", r.key, err)
	}
	if goal.Generation != 1 || goal.Opening != fmt.Sprintf("%s:1:%d", r.key, goal.OpenedAt.UnixMicro()) ||
		!goal.DueAt.Equal(goal.OpenedAt.Add(time.Hour)) || !goal.DueAt.After(time.Now()) ||
		due.Opening != goal.Opening || !due.DueAt.Equal(goal.DueAt) || !nextAt.Equal(goal.DueAt) {
		r.t.Fatalf("goal check row %d of %s = %s at %s for %+v, want its untouched future timer", id, r.key, payload, nextAt, goal)
	}
	return id, goal
}

func TestTheCloseOfTheLastRecordedPullRequestReadsTheBranchAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownOpen bool
	}{
		{name: "case 1: GitHub holds the replaced pull request open on the branch", ownOpen: true},
		{name: "case 2: GitHub holds no other open pull request on the branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var draft int
			r := newStepRecordsRigSeeded(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
				func(r *stepRecordsRig, created createdIssue, spec string) bool {
					draft = r.number + replacedDraft
					r.github.openOnto(claim.IssueBranch(r.key), draft, claim.IssueBranch(r.key)+"-ci-base")
					if !tc.ownOpen {
						r.github.closedUnmerged(r.number)
					}
					r.seedReplaced(draft, created, spec)
					r.seedArchitect()
					return true
				})
			own, drafted := fmt.Sprintf("%s#%d", liveRepo, r.number), fmt.Sprintf("%s#%d", liveRepo, draft)
			r.stands("the boot", phase.Reviewing)
			if got := r.pullRequestSet(); !slices.Equal(got, []string{drafted + " open"}) {
				t.Fatalf("the record of %s after the boot holds %v, want the draft %s alone, open, as the earlier daemon left it", r.key, got, drafted)
			}
			timer, goal := r.goalTimerForBranchRead()

			r.closeUnmerged(draft, claim.IssueBranch(r.key)+"-ci-base")
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the close of "+drafted+" to be told to the architect", func() bool {
				return len(r.architectNotices(r.key, "pr-closed-others-open")) > 0 || len(r.architectNotices(r.key, "pr-closed-unmerged")) > 0
			})
			testwait.Until(t, "the outbox of "+r.key+" to hold only its scheduled goal check", func() ([]string, bool) {
				rows, err := r.st.Pool().Query(context.Background(), "select kind from outbox where issue = $1 and id <> $2 order by id", r.key, timer)
				if err != nil {
					t.Fatalf("read the outbox rows of %s: %v", r.key, err)
				}
				kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the outbox rows of %s: %v", r.key, err)
				}
				return kinds, len(kinds) == 0
			})
			if remaining, after := r.goalTimerForBranchRead(); remaining != timer || after.Issue != goal.Issue ||
				after.Opening != goal.Opening || after.Generation != goal.Generation ||
				!after.OpenedAt.Equal(goal.OpenedAt) || !after.DueAt.Equal(goal.DueAt) {
				t.Fatalf("the close of %s replaced goal check row %d for %+v with row %d for %+v", drafted, timer, goal, remaining, after)
			}
			others, unmerged := r.architectNotices(r.key, "pr-closed-others-open"), r.architectNotices(r.key, "pr-closed-unmerged")
			if tc.ownOpen {
				if len(unmerged) != 0 || r.pullState(liveRepo, r.number) != string(record.PullRequestOpen) {
					t.Fatalf("the close of %s sent pr-closed-unmerged %v and the record holds %s as %q, want no such notice and %s recorded open: GitHub holds it open on the branch",
						drafted, unmerged, own, r.pullState(liveRepo, r.number), own)
				}
				if len(others) != 1 || !strings.Contains(others[0].Payload, own) || !strings.Contains(others[0].Payload, drafted) {
					t.Fatalf("the close of %s sent pr-closed-others-open %v, want one that names %s closed and %s still open", drafted, others, drafted, own)
				}
				if got, want := r.pullRequestSet(), []string{own + " open", drafted + " closed"}; !slices.Equal(got, want) {
					t.Fatalf("the record of %s after the read holds %v, want %v", r.key, got, want)
				}
			} else {
				if len(unmerged) != 1 || !strings.Contains(unmerged[0].Payload, drafted) || len(others) != 0 {
					t.Fatalf("the close of %s sent pr-closed-unmerged %v and pr-closed-others-open %v, want one pr-closed-unmerged that names %s, and no other: GitHub holds nothing open on the branch",
						drafted, unmerged, others, drafted)
				}
				if got := r.pullState(liveRepo, r.number); got != "" {
					t.Fatalf("the record holds %s as %q after the read, want no row of it: GitHub shows it closed", own, got)
				}
			}
			r.stands("the close of "+drafted, phase.Reviewing)
		})
	}
}
