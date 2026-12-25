package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAConflictNoticesEndDoesNotWaitOnACreateWaitingForItsFactLock(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	tester := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(tester)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	notices := roleMessageRows(t, pool, key)
	if len(notices) != 1 {
		t.Fatalf("the role messages of %s once its conflict was confirmed = %+v, want the conflict notice alone", key, notices)
	}

	at := drainAt(t, runner, 4*time.Minute, "publish the conflict notice")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(tester) ||
		!strings.Contains(delivered[0].message, "https://github.com/acme/widgets/pull/86") ||
		!strings.Contains(delivered[0].message, read.HeadSHA) {
		t.Fatalf("delivered %+v, want the conflict for pull request 86 at %s once, to the tester", delivered, read.HeadSHA)
	}
	takePublishedNotice(t, runner, delivered[0], at)

	implementer := supervise.Claim{Token: mustClaimToken(t, key, claim.RoleImplementer), Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}
	createDuringEnd(t, runner, pool, notices[0].ID, implementer, 4*time.Minute, "the conflict notice")
	if _, delivered := publisher.snapshot(); len(delivered) != 1 {
		t.Errorf("settling the receipt delivered %+v, want only the original conflict notice", delivered)
	}
}
