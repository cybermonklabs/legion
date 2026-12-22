package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	overdueIssue = "LEGION-1"
	overdueRepo  = "acme/widgets"
	overdueMerge = "4444444444444444444444444444444444444444"
	overdueCheck = "c-post-merge"
)

type overdueWaitRig struct {
	*closeWaitRig
	bound time.Time
	since time.Time
}

func newOverdueWaitRig(t *testing.T, gate config.DesignGate) overdueWaitRig {
	t.Helper()
	ctx := t.Context()
	r := newCloseWaitRig(t, "")
	r.publisher.setAbsent()
	seedControllerClaim(t, r.pool, "legion", "ses-controller")
	r.publisher.holds(string(claim.ControllerToken("legion")), "ses-controller")
	r.runner.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: gate.Steps(),
		Linger: time.Hour, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	issue := *readIssue(t, r.pool, overdueIssue)
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Merging, "retro", "retro"
	putOutboxIssue(t, r.pool, r.records, issue)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleMerger,
			Claim: mustClaimToken(t, issue.Key, claim.RoleMerger), HandoffCommit: "head"}); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: overdueRepo, Number: 42,
			Branch: "legion/" + issue.Key, Base: "main", HeadSHA: "head", Failing: []string{}, State: record.PullRequestOpen})
	}); err != nil {
		t.Fatal(err)
	}
	mergedAt := r.clock.Now().Add(-time.Hour)
	applyFact(t, r.pool, "github", "overdue-merge", intake.PullRequestMerged{Repo: overdueRepo, Number: 42,
		MergeSHA: overdueMerge, HeadSHA: "head", Base: "main", MergedAt: mergedAt}, r.runner.engine)
	if got := readIssue(t, r.pool, overdueIssue); got.Phase != phase.Verifying || got.Merge.SHA != overdueMerge {
		t.Fatalf("after the merge: phase %s and merge %s, want verifying at %s", got.Phase, got.Merge.SHA, overdueMerge)
	}
	if gate == config.DesignGateRootIssues {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutGate(ctx, tx, record.DesignGate{Issue: overdueIssue, Step: record.DesignStepSpec,
				ArtifactID: "primary-spec", LatestVersion: 2})
		}); err != nil {
			t.Fatalf("record the root's design awaiting approval: %v", err)
		}
	}
	rig := overdueWaitRig{closeWaitRig: r, bound: mergedAt.Add(24 * time.Hour)}
	r.clock.advance(time.Minute)
	rig.since = r.clock.Now()
	rig.readCheck("overdue-first-read", dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
	return rig
}

func (r overdueWaitRig) readCheck(id, answer, reason string) {
	r.t.Helper()
	block := dispatch.CheckBlock{BlockID: overdueCheck, ArtifactID: "verification", When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: overdueMerge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
	applyFact(r.t, r.pool, "outbox", id, intake.CloseChecksRead{Issue: overdueIssue, Generation: 1, ReadAt: r.clock.Now(),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: overdueIssue, VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{block}},
			Children: []dispatch.IssueChild{{Key: "LEGION-99", Status: "in_progress"}}}}, r.runner.engine)
	issue := readIssue(r.t, r.pool, overdueIssue)
	var wait record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
		r.t.Fatal(err)
	}
	if issue.Phase != phase.Verifying || (answer == dispatch.PassStandsYes && len(wait.Checks) != 0) ||
		(answer != dispatch.PassStandsYes && (len(wait.Checks) != 1 || wait.Checks[0].ID != overdueCheck || !wait.Checks[0].Since.Equal(r.since))) {
		r.t.Fatalf("after %s: phase %s and check waits %+v", id, issue.Phase, wait.Checks)
	}
}

func (r overdueWaitRig) deliver(at time.Time) {
	r.t.Helper()
	r.clock.advance(at.Sub(r.clock.Now()))
	ctx := r.t.Context()
	for _, kinds := range [][]record.OutboxKind{{"close_wait_overdue"}, {record.OutboxKindNotice, record.OutboxKindControllerNotice}} {
		var due []record.OutboxRow
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			due, err = r.records.DueRows(ctx, tx, "LEGION", "", kinds, at)
			return err
		}); err != nil {
			r.t.Fatal(err)
		}
		for _, next := range due {
			if err := r.runner.runRow(ctx, next); err != nil {
				r.t.Fatalf("run row %d (%s): %v", next.ID, next.Kind, err)
			}
		}
	}
}

func (r overdueWaitRig) notices() []outboxPublish {
	_, delivered := r.publisher.snapshot()
	var overdue []outboxPublish
	for _, msg := range delivered {
		if notice, ok := msg.payload.(record.Notice); ok && notice.Kind == "close-wait-overdue" {
			overdue = append(overdue, msg)
		}
	}
	return overdue
}

func TestAnOverdueCloseWaitSendsOneArchitectNotice(t *testing.T) {
	t.Parallel()
	for _, gate := range []config.DesignGate{config.DesignGateRootIssues, config.DesignGateOff} {
		t.Run(string(gate), func(t *testing.T) {
			t.Parallel()
			r := newOverdueWaitRig(t, gate)
			r.deliver(r.bound.Add(-time.Microsecond))
			if got := r.notices(); len(got) != 0 {
				t.Fatalf("before the bound, got %d overdue notices, want none", len(got))
			}
			r.deliver(r.bound)
			got := r.notices()
			if len(got) != 1 || got[0].topic != architectTopic(t, overdueIssue) {
				t.Fatalf("at the bound, got %v, want one overdue notice to %s's architect", got, overdueIssue)
			}
			reason := got[0].payload.(record.Notice).Reason
			for _, detail := range []string{overdueCheck, overdueMerge, "no", "no_result", r.since.Format(time.RFC3339)} {
				if !strings.Contains(reason, detail) {
					t.Errorf("notice %q does not name %q", reason, detail)
				}
			}
		})
	}
}

func TestAPassBeforeTheBoundSendsNone(t *testing.T) {
	t.Parallel()
	r := newOverdueWaitRig(t, config.DesignGateRootIssues)
	r.clock.advance(time.Hour)
	r.readCheck("overdue-pass", dispatch.PassStandsYes, "")
	r.deliver(r.bound)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("after the check passes, got %d overdue notices, want none", len(got))
	}
}

func TestACloseBeforeTheBoundSendsNone(t *testing.T) {
	t.Parallel()
	r := newOverdueWaitRig(t, config.DesignGateRootIssues)
	issue := readIssue(t, r.pool, overdueIssue)
	applyFact(t, r.pool, "dispatch", "overdue-closed", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: overdueRepo,
		Seq: issue.LastDispatchSeq + 1, Type: "issue.closed", Status: "done", Title: issue.Title, Rank: "U", StatusChanged: true}, r.runner.engine)
	if got := readIssue(t, r.pool, overdueIssue); got.Phase != phase.Done {
		t.Fatalf("after the person's close, phase is %s, want done", got.Phase)
	}
	r.deliver(r.bound)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("after the person closes the issue, got %d overdue notices, want none", len(got))
	}
}

func TestASecondReadAfterTheBoundSendsNoSecondNotice(t *testing.T) {
	t.Parallel()
	r := newOverdueWaitRig(t, config.DesignGateOff)
	missedFinish := false
	r.runner.failFinish = func(row record.OutboxRow) error {
		if row.Kind == record.OutboxKindCloseWaitOverdue && !missedFinish {
			missedFinish = true
			return errors.New("timer finish did not commit")
		}
		return nil
	}
	r.deliver(r.bound)
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("at the bound, got %d overdue notices, want one", len(got))
	}
	if !missedFinish {
		t.Fatal("the timer did not reach the injected finish failure")
	}
	r.clock.advance(time.Minute)
	r.readCheck("overdue-second-read", dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
	r.deliver(r.bound.Add(24 * time.Hour))
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("after the second read, got %d overdue notices in total, want one", len(got))
	}
	if got := outboxRowsOfKind(t, r.pool, overdueIssue, record.OutboxKindCloseWaitOverdue); got != 0 {
		t.Fatalf("after the retry, %d timers are still pending, want none", got)
	}
}

func TestAnOverdueCloseWaitWakesNoController(t *testing.T) {
	t.Parallel()
	r := newOverdueWaitRig(t, config.DesignGateRootIssues)
	r.deliver(r.bound)
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("at the bound, got %d overdue notices, want one before checking the controller received none", len(got))
	}
	_, delivered := r.publisher.snapshot()
	for _, msg := range append(delivered, r.publisher.keptCopies()...) {
		if msg.topic != architectTopic(t, overdueIssue) {
			t.Errorf("a notice reached %s, want only %s's architect: %+v", msg.topic, overdueIssue, msg)
		}
	}
	var pending int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'controller_notice'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("controller has %d pending notices, want none", pending)
	}
}
