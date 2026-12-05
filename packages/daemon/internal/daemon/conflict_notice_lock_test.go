package daemon

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tester's session holds its role when the conflict of its pull request is confirmed, and the
// conflict notice's row reaches it. While the row's end holds the fact lock, the start of the
// implementer comes: supervisor.Create takes the supervisor's lock and waits in Store.AdmitClaim
// for the fact lock. The end reads the tester's claim under the fact lock without the
// supervisor's lock (supervisedClaim), so it commits within rowEndBound with no SQLSTATE 25P03,
// the Create then admits the implementer's claim (createDuringEnd), and the tester is told the
// conflict once. An end that read the claim through the supervisor's lock would leave the row
// queued to tell the tester a second time.
func TestAConflictNoticesEndDoesNotWaitOnACreateWaitingForItsFactLock(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	tester := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(tester)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	notices := roleMessageRows(t, pool, key)
	if len(notices) != 1 {
		t.Fatalf("the role messages of %s once its conflict was confirmed = %+v, want the conflict notice alone", key, notices)
	}

	implementer := supervise.Claim{Token: mustClaimToken(t, key, claim.RoleImplementer), Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}
	createDuringEnd(t, runner, pool, notices[0].ID, implementer, 4*time.Minute, "the conflict notice")
	want := record.ConflictNotice(key, &record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base})
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(tester) ||
		delivered[0].message != noticeSummary(texts.ConflictNotice, key) || !reflect.DeepEqual(delivered[0].payload, &want) {
		t.Errorf("delivered %+v, want the conflict notice once, to the tester", delivered)
	}
}
