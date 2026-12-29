package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestProjectReleaseWaitsForEachRunningKeyedAgent(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	var tokens []claim.Token
	for i, agent := range []claim.Agent{"implementer-1", "implementer-2"} {
		token, err := claim.AgentToken("legion", issue, agent)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
		outsideTurn := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, Generation: 1, Session: "ses_" + string(agent), State: supervise.StateReady,
			Locator: workingPane(token)}
		if i == 0 {
			outsideTurn.ActivityAt = time.Now()
			outsideTurn.ActivityBackground = true
			outsideTurn.ActivityKinds = []string{"subagent"}
		}
		if _, _, err := createPinnedForTest(t, sup, ctx, outsideTurn); err != nil {
			t.Fatal(err)
		}
	}
	rel := releaseOverReports(t, sup, issue, time.Minute)
	rel.heldWhileReported(t, "one keyed agent reports a subagent and the other has no activity report")
	reportOf(t, sup, tokens[0], time.Now())
	rel.heldWhileReported(t, "only the keyed agent with no activity report remains")
	reportOf(t, sup, tokens[1], time.Now())
	result, at := rel.finished(t)
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, releasePodWithoutRole)
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || !at.Before(rel.boundAt) || !slices.Equal(rel.deleted(), []string{issue}) {
		t.Fatalf("release finished at %s with %s and deleted %v; want the pod deleted once before %s without a worker request", at, lineJSON(line), rel.deleted(), rel.boundAt)
	}
}

func TestUpdateAskPublishesToAndReachesTheNamedKeyedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue, round = "LEGION-208", "pod:0f1e2d3c"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	keyed, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		token   claim.Token
		session string
	}{{own, "ses_impl"}, {keyed, "ses_impl_2"}} {
		if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: c.token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1, Session: c.session, UpdateRound: round,
			Locator: workingPane(c.token)}); err != nil {
			t.Fatal(err)
		}
	}
	publisher := &outboxPublisher{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: quietLogger(), now: time.Now, release: &projectRelease{}}
	for _, token := range []claim.Token{keyed, ""} {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
			Role: claim.RoleImplementer, Claim: token, Round: round, Pod: "uid-208", Text: "Ordinary pod update.",
		}, time.Now()))
	}
	if ran := runDue(t, runner, time.Now().UTC()); ran != 2 {
		t.Fatalf("rows run = %d, want 2 ordinary update asks", ran)
	}
	wantTopics := []string{notify.RoleTopicPrefix + string(keyed), notify.RoleTopicPrefix + string(own)}
	if got := publisher.topics(); !slices.Equal(got, wantTopics) {
		t.Fatalf("ordinary update asks reached %v, want %v", got, wantTopics)
	}
	machine, ok := sup.Machine(keyed)
	if !ok {
		t.Fatalf("the supervisor lost the keyed claim %s", keyed)
	}
	if other, found := sup.Machine(own); !found || other.Claim().UpdateTaskedAt == nil || machine.Claim().UpdateTaskedAt == nil {
		t.Fatalf("ordinary pod update asks did not mark both exact claims reached")
	}
	signal := supervise.PodUpdateSignalled{Claim: keyed, Generation: 1, Session: "ses_impl_2", Round: round, Head: passedOverHead}
	wrong := signal
	wrong.Session = "ses_impl"
	if err := machine.Handle(t.Context(), wrong); !errors.Is(err, claim.SameAgentRefusal) {
		t.Errorf("ordinary answer to %s from the other session = %v, want the session refusal", keyed, err)
	}
	if c := machine.Claim(); c.UpdateHead != "" {
		t.Fatalf("another session set the keyed claim's update head to %s", c.UpdateHead)
	}
	if loc := machine.Claim().Locator; loc == nil {
		t.Fatal("the keyed claim has no process to replace")
	} else if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone}}); err != nil {
		t.Fatalf("replace the keyed claim's process: %v", err)
	}
	if c := machine.Claim(); c.Generation != 2 {
		t.Fatalf("the keyed claim's replacement is generation %d, want 2", c.Generation)
	}
	if err := machine.Handle(t.Context(), signal); !errors.Is(err, claim.StaleGeneration) {
		t.Errorf("ordinary answer to %s from the replaced generation = %v, want the stale generation refusal", keyed, err)
	}
	if c := machine.Claim(); c.UpdateHead != "" {
		t.Errorf("the stale generation set the keyed claim's update head to %s", c.UpdateHead)
	}
}
