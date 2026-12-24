package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestStallProducerSameReviewerLaunchReplaysDeliveredHold(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	ctx := t.Context()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Reviewing, "needs_review", record.PullRequestOpen, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	reviewer := launchedClaim(t, sup, key, key, claim.RoleReviewer)
	machine, ok := sup.Machine(reviewer)
	if !ok {
		t.Fatal("reviewer has no live claim")
	}
	before := machine.Claim()
	if before.Generation == 0 || before.Session == "" {
		t.Fatalf("reviewer claim = %+v, want a registered launch", before)
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	seedEntryRun(t, pool, key, claim.RoleReviewer, record.RunEntry{Entry: 1}, time.Time{})
	applyCompletion(t, pool, "technical-review", intake.HandoffComplete{Issue: key, Generation: 1, Role: claim.RoleReviewer,
		Claim: reviewer, Commit: "sha-1", Summary: "technical review completed", HandoffRecord: "review-1", HandoffVersion: 1}, engine)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)

	wantAsk := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1",
		Base: "main", Phase: phase.Reviewing, Repo: "acme/widgets", PullRequest: 86, Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}}
	wantHold := wantAsk
	wantHold.Role, wantHold.Step = claim.RoleReviewer, record.MergeForwardHold
	rows := func(want ...record.MergeForwardMessage) []record.OutboxRow {
		t.Helper()
		query, err := pool.Query(ctx, `select id, kind, issue, payload, created_at from outbox where issue = $1 and kind = $2 order by id`, key, record.OutboxKindMergeForward)
		if err != nil {
			t.Fatal(err)
		}
		defer query.Close()
		var found []record.OutboxRow
		var messages []record.MergeForwardMessage
		for query.Next() {
			var row record.OutboxRow
			if err := query.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
				t.Fatal(err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			found = append(found, row)
			messages = append(messages, payload.(record.MergeForwardMessage))
		}
		if err := query.Err(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(messages, want) {
			t.Fatalf("merge-forward rows = %+v, want %+v", messages, want)
		}
		return found
	}
	initial := rows(wantAsk, wantHold)
	hold := initial[1]
	keyOfHold := record.OutboxPublishKey(hold.ID, hold.CreatedAt)
	hold.LeaseToken = leaseOutboxRow(t, pool, hold.ID)
	if err := runner.execute(ctx, hold); !errors.Is(err, wait.ErrWaiting) || !wait.OnlyRoutine(err) {
		t.Fatalf("execute reviewer hold %d: %v; want it to wait for the reviewer session's take", hold.ID, err)
	}
	if _, published := publisher.snapshot(); len(published) == 1 {
		taken := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: strings.TrimPrefix(published[0].topic, notify.RoleTopicPrefix),
			Key: published[0].key, At: time.Now(), Report: "taken-" + published[0].key}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := noticeReports{r: runner}.Apply(ctx, tx, taken)
			return err
		}); err != nil {
			t.Fatalf("apply Envoy's receipt of reviewer hold %d: %v", hold.ID, err)
		}
	}
	if err := runner.execute(ctx, hold); err != nil {
		t.Fatalf("execute taken reviewer hold %d: %v", hold.ID, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.FinishOutbox(ctx, tx, hold.ID, hold.LeaseToken)
	}); err != nil {
		t.Fatalf("finish delivered reviewer hold %d: %v", hold.ID, err)
	}
	machine.Wait()
	attempts, delivered := publisher.snapshot()
	contract := machine.Claim().ReviewContract(false)
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(reviewer) ||
		delivered[0].holder != before.Session || !strings.Contains(delivered[0].message, "sha-1") ||
		!strings.HasSuffix(delivered[0].message, contract) || delivered[0].key != heldKey(keyOfHold, delivered[0].message) {
		t.Fatalf("first hold: %d attempts with deliveries %+v; want one head-bound delivery to reviewer launch %d session %s, ending with its review contract, under its row's key for its text", attempts, delivered, before.Generation, before.Session)
	}
	rows(wantAsk)

	applyFact(t, pool, "supervise", "reviewer-ready-after-hold", intake.ClaimReady{Issue: key, Role: claim.RoleReviewer,
		Claim: reviewer, Launch: before.Generation}, engine)
	afterRows := rows(wantAsk, wantHold)
	if afterRows[0].ID != initial[0].ID || afterRows[1].ID == hold.ID {
		t.Fatalf("after same-launch ready: ask id %d, hold id %d; want retained ask %d and a new hold after %d",
			afterRows[0].ID, afterRows[1].ID, initial[0].ID, hold.ID)
	}
	var notices int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'role_message' and payload->'conflict' is not null`, key).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("after reviewer ready: %d ordinary conflict notices, error %v; want none", notices, err)
	}
	if after := machine.Claim(); after.Generation != before.Generation || after.Session != before.Session {
		t.Fatalf("ready changed the reviewer from launch %d (%s) to %d (%s)", before.Generation, before.Session, after.Generation, after.Session)
	}
}
