package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAssignedDeliveredReviewStartsAtItsRecordedHead(t *testing.T) {
	t.Parallel()
	r := newOneStartRig(t)
	const repo = "acme/widgets"
	const number = 42
	const merged = "da7e000000000000000000000000000000000042"
	w := readRuntime(r.pool, assignedPullsGitHub(t, assignedHead), quietLogger())
	w.records = record.NewStore()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		reviewCommits: w.reviewCommits, repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(repo), DefaultBranch: "main"}, nil
		}}
	r.sup.deps.StepStands = w.stepStands
	r.sup.deps.ReviewHead = w.reviewHead
	writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		now := time.Now().Add(-time.Hour).UTC()
		issue, err := records.Issue(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, *issue, phase.Merging); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, now, true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issue.Key, 1, stepplan.DefaultTask, ownHead); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, issue.Key, 1, stepplan.DefaultTask, ownHead, nil); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Task: stepplan.DefaultTask, Repo: repo, Number: number,
			State: record.PullRequestOpen, Base: "main", Branch: claim.IssueBranch(issue.Key), HeadSHA: ownHead, Failing: []string{}})
	})
	if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "assigned-launch-merge", intake.PullRequestMerged{Repo: repo, Number: number,
		HeadSHA: assignedHead, MergeSHA: merged, Base: "main", MergedAt: time.Now().UTC()}, r.engine); err != nil || result.Refusal != nil {
		t.Fatalf("observe the merge: %+v, %v", result, err)
	}
	var row record.OutboxRow
	var token claim.Token
	queue := func() {
		writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue, err := records.Issue(ctx, tx, r.issue.Key)
			if err != nil {
				return err
			}
			if issue.Phase != phase.Verifying || issue.Merge.SHA != merged {
				t.Fatalf("after the observed merge %s has phase %s and merge %+v", issue.Key, issue.Phase, issue.Merge)
			}
			a := record.ReviewAssignment{Issue: issue.Key, Generation: 1, TreeGeneration: issue.TreeRun(), Repo: repo,
				Number: number, OwnPullRequest: number, Head: assignedHead, AssignedBy: string(mustClaimToken(t, issue.Key, claim.RoleArchitect)), AssignedAt: time.Now().UTC()}
			delivered := *issue
			delivered.CloseWait = nil
			a.Delivered, err = record.ReviewOfDelivery(ctx, records, tx, delivered, a, ghrepo.Renames{})
			if err != nil {
				return err
			}
			if a.Delivered == nil {
				t.Fatalf("the verifying merge yielded no review scope; wait %s", issue.CloseWait)
			}
			token = a.Delivered.Worker
			row, err = record.NewOutboxRow(issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer,
				Claim: token, Agent: a.Delivered.SessionAgent(), Task: "Review the delivered implementation.", Generation: 1, DeliveredReview: true}, a.AssignedAt)
			if err != nil {
				return err
			}
			row.ID, err = records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			a.Delivered.Entry = row.ID
			return records.PutReviewAssignment(ctx, tx, a)
		})
	}
	queue()
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute the assigned review start: %v", err)
	}
	m, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("assigned row %d created no reviewer claim", row.ID)
	}
	testwait.Returns(t, "the reviewer's launch to settle", m.Wait)
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.ReviewHead != assignedHead || calls[0].Spec.ReviewBase != assignedBase {
		t.Fatalf("reviewer spawns = %+v, want one for %s..%s", calls, assignedBase, assignedHead)
	}
	c := m.Claim()
	if d := c.Pending; d == nil || d.Entry != row.ID || d.ID != fmt.Sprintf("outbox:%d", row.ID) || d.Phase != phase.Reviewing || !strings.Contains(d.Task, "delivered implementation") {
		t.Fatalf("assigned start %d left pending %+v", row.ID, d)
	}
	if got := readIssue(t, r.pool, r.issue.Key); got.Phase != phase.Verifying {
		t.Fatalf("the reviewer launch moved %s to %s, want verifying", got.Key, got.Phase)
	}
	if stands, err := w.stepStands(t.Context(), c, *c.Pending); err != nil || !stands {
		t.Fatalf("the actual role delivery is fenced out: stands %t, error %v", stands, err)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("replay the same assigned start: %v", err)
	}
	testwait.Returns(t, "the replayed launch decision to settle", m.Wait)
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || m.Claim().Generation != c.Generation {
		t.Fatalf("replaying the same row reset its session: %d launches, generation %d", len(spawns), m.Claim().Generation)
	}
	const oldSession = "ses-original-review"
	if err := m.Handle(t.Context(), supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: oldSession,
		SessionFile: "/sessions/original-review.jsonl", PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("original-review-secret")}); err != nil {
		t.Fatalf("register the original reviewer: %v", err)
	}
	if err := m.Handle(t.Context(), supervise.RequestReady{Claim: token, Generation: c.Generation, Session: oldSession}); err != nil {
		t.Fatalf("ready the original reviewer: %v", err)
	}
	c = m.Claim()
	if c.Session != oldSession {
		t.Fatalf("the original claim has no registered session: %+v", c)
	}
	if c.Pending == nil {
		t.Fatal("the original reviewer lost its assigned delivery before replacement")
	}
	writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.SetJoinedHeads(ctx, tx, r.issue.Key, 1, stepplan.DefaultTask, assignedHead, map[string]string{"dependency": ownHead})
	})
	queue()
	if stands, err := w.stepStands(t.Context(), c, *c.Pending); err != nil || stands {
		t.Fatalf("the replaced role delivery still stands: %t, error %v", stands, err)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute the replacement at the same head: %v", err)
	}
	testwait.Returns(t, "the replacement launch to settle", m.Wait)
	got := m.Claim()
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 2 || len(r.rt.CallsOf("Resume")) != 0 ||
		got.Session == oldSession || got.Pending == nil || got.Pending.Entry != row.ID || got.State != supervise.StateLaunching {
		t.Fatalf("the replacement reused the first reviewer session: %d launches, %d resumes, claim %+v",
			len(spawns), len(r.rt.CallsOf("Resume")), got)
	}
	const replacementSession = "ses-replacement-review"
	const replacementFile = "/sessions/replacement-review.jsonl"
	if err := m.Handle(t.Context(), supervise.RequestRegister{Claim: token, Generation: got.Generation, Session: replacementSession,
		SessionFile: replacementFile, PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("replacement-review-secret")}); err != nil {
		t.Fatalf("register the replacement reviewer: %v", err)
	}
	if err := m.Handle(t.Context(), supervise.RequestEnd{Claim: token, Reason: "exercise retry before the assignment was served"}); err != nil {
		t.Fatalf("stop the registered replacement before it acknowledges the task: %v", err)
	}
	testwait.Returns(t, "the reviewer to stop before replay", m.Wait)
	stopped := m.Claim()
	if stopped.State != supervise.StateQueued || stopped.LastStartRow != row.ID ||
		stopped.Session != replacementSession || stopped.ServedEntry == row.ID {
		t.Fatalf("the stopped reviewer does not retain its registered session and unserved entry %d: %+v", row.ID, stopped)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("redeliver the same assignment before it was served: %v", err)
	}
	testwait.Returns(t, "the same review entry to recover", m.Wait)
	resumes := r.rt.CallsOf("Resume")
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 2 || len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != replacementFile {
		t.Fatalf("redelivery discarded the registered session for entry %d: %d spawns, resumes %+v",
			row.ID, len(spawns), resumes)
	}
}
