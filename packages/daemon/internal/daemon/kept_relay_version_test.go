package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A person's changes request on a tree nobody in it hears is kept for the root's next start or
// catch-up and relayed to the controller (record.RelayParkedDecision), and the two must get one
// answer to whether the request is still the person's word (dispatch://INFRA-3136/spec R2: one
// rule, asked by every sender). The request is on version 1 of the spec, at Dispatch's mark 12.
// The approval seed's read of Dispatch then shows that the person approved version 2 at
// Dispatch's mark 10: an approval of a later version than the one the request reviewed, which the
// one rule reads as the person's word in the request's place, though Dispatch marked it before the
// request. Each sender then asks the record's approvals: the relay's next run finishes it without
// publishing, and the kept row is forgotten where a start asks it (workflow.ForgetSuperseded). A
// kept row asked at the approved version and by its mark alone would stand, by the request's later
// mark, while its relay, which carries the request's version, is dropped: one request, two
// answers.
func TestAKeptAndARelayedChangesRequestAgreeOnAnApprovalOfALaterVersionMarkedBeforeIt(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactChangesRequested, Version: 1, Reason: "name the rollback path",
		Actor: alice, Mark: record.EventMark{Seq: 12, At: reviewed}}
	laterApproval := intake.ApprovalRead{Root: "LEGION-1", Generation: 1, Documents: []intake.ApprovalDocument{{
		Step: record.DesignStepSpec, ArtifactID: "artifact-1", ApprovedVersion: 2,
		Mark: record.EventMark{Seq: 10, At: reviewed.Add(-time.Minute)}, Actor: alice}}}
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	putOutboxApproval(t, pool, records, record.DesignApproval{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1"})
	clock := reviewed.Add(time.Hour)
	now := func() time.Time { return clock }
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION",
		Repositories: testRepositories, Steps: steps, Clock: now}, quietLogger())
	applyFacts(t, pool, engine, []intake.Fact{changes})

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"), controllerRoleTopic)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
		records: records, notices: publisher, supervisor: sup, project: "legion",
		gatedSteps: steps, now: now}
	// The first run relays the request, whose notice finds its architect's claim failed; the second
	// is the relay's first attempt, which waits for the controller's role.
	for run := range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run %d before the approval: %v", run, err)
		}
	}
	relays := func() int {
		var queued int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1
			and payload->>'kind' = $2 and payload->>'decision' = $3`,
			string(record.OutboxKindControllerNotice), string(record.ParkedDecisionNotice),
			string(record.DecisionDesignChangesRequested)).Scan(&queued); err != nil {
			t.Fatalf("count the relays of the changes request: %v", err)
		}
		return queued
	}
	kept := func() record.KeptDecisions {
		var owed record.KeptDecisions
		for _, d := range keptDecisions(t, pool, records, "LEGION-1") {
			if d.Decision == record.DecisionDesignChangesRequested {
				owed.Decisions = append(owed.Decisions, d.Mark())
			}
		}
		return owed
	}
	if owed := kept(); len(owed.Decisions) != 1 || relays() != 1 {
		t.Fatalf("before the approval the kept requests are %+v, and the outbox holds %d relays of the request; "+
			"want it kept and relayed once", owed.Decisions, relays())
	}

	clock = clock.Add(time.Minute)
	applyFact(t, pool, "outbox", "approval-read:LEGION-1:1", laterApproval, engine)
	// The relay waits on its backoff; its next run asks the approvals before the controller's role.
	clock = clock.Add(10 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the relay after the approval: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := workflow.ForgetSuperseded(ctx, tx, records, "LEGION-1", kept())
		return err
	}); err != nil {
		t.Fatalf("ask the kept request at the root's start: %v", err)
	}
	if owed, relayed := kept(), relays(); len(owed.Decisions) != 0 || relayed != 0 {
		t.Fatalf("after the approval the request is still kept: %+v, and the outbox holds %d relays of it; "+
			"want neither: the person approved version 2 after reviewing version 1, which "+
			"supersedes the request for the kept row as for its relay (one rule, one answer)",
			owed.Decisions, relayed)
	}
}
