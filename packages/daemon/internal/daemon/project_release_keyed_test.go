package daemon

import (
	"context"
	"encoding/json"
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

func TestTheReleaseWaitsForEachAgentOfOneRole(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const podName = "legion-legion-legion-208"
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, bound time.Duration, busy claim.Token) (*releaseRecord, time.Time, *supervise.Machine, *supervise.Machine) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		reported := time.Now()
		var m1, m2 *supervise.Machine
		for i, spec := range []struct {
			token   claim.Token
			session string
		}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
			c := supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateWorking,
				Locator: workingPane(spec.token), ActivityAt: reported}
			if spec.token == busy {
				c.ActivityBackground, c.ActivityKinds = true, []string{"subagent"}
			}
			m, _, err := createPinnedForTest(t, sup, ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				m1 = m
			} else {
				m2 = m
			}
		}
		pods := &releasePods{
			sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
				PodUID: "uid-208", ConfiguredImage: true}},
		}
		records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
		r := testReleaser(ctx, &projectRelease{}, records, sup, pods)
		r.reread = 10 * time.Millisecond
		view, started, err := r.Start(ctx, bound, false)
		if err != nil || !started {
			t.Fatalf("Start = started %v, %v; want the release recorded", started, err)
		}
		return records, view.BoundAt, m1, m2
	}
	endTurn := func(t *testing.T, m *supervise.Machine, token claim.Token) {
		t.Helper()
		if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end %s's turn: %v", token, err)
		}
		m.Wait()
	}
	finishResult := func(t *testing.T, records *releaseRecord, timeout time.Duration) api.ProjectReleaseResult {
		t.Helper()
		select {
		case raw := <-records.finished:
			var res api.ProjectReleaseResult
			if err := json.Unmarshal(raw, &res); err != nil {
				t.Fatalf("decode finished result: %v", err)
			}
			return res
		case <-time.After(timeout):
			t.Fatalf("the release did not finish within %s", timeout)
			return api.ProjectReleaseResult{}
		}
	}

	t.Run("the end of one agent's turn waits for the other's", func(t *testing.T) {
		t.Parallel()
		records, boundAt, m1, m2 := setup(t, 5*time.Second, "")
		endTurn(t, m1, impl1)
		select {
		case raw := <-records.finished:
			t.Fatalf("the release finished after only %s ended its turn, while %s was in its turn: %s", impl1, impl2, raw)
		case <-time.After(60 * time.Millisecond):
		}

		endTurn(t, m2, impl2)
		result := finishResult(t, records, 2*time.Second)
		if !time.Now().Before(boundAt) {
			t.Errorf("the release finished at or after its bound %s, want it finished once both agents were quiet", boundAt)
		}
		if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the pod's line is %s, want it deleted", lineJSON(line))
		}
	})

	t.Run("the other agent's background work holds the pod until the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		records, boundAt, m1, m2 := setup(t, bound, impl2)
		endTurn(t, m1, impl1)
		endTurn(t, m2, impl2)
		result := finishResult(t, records, 2*time.Second)
		if time.Now().Before(boundAt) {
			t.Fatalf("the release finished before its bound %s while %s reported a running subagent", boundAt, impl2)
		}
		if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the pod's line is %s, want it deleted at the bound", lineJSON(line))
		}
	})
}
func TestUpdateAskPublishesToAndReachesTheNamedKeyedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	keyed, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}

	const round = "update:3"
	for _, token := range []claim.Token{own, keyed} {
		if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, Generation: 1, Session: "ses_" + string(token), State: supervise.StateReady,
			Locator: workingPane(token), UpdateRound: round}); err != nil {
			t.Fatal(err)
		}
	}

	publisher := &outboxPublisher{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: quietLogger(), now: time.Now}

	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Claim: keyed, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))

	if ran := runDue(t, runner, time.Now().UTC()); ran != 2 {
		t.Fatalf("rows run = %d, want 2 asks", ran)
	}
	wantTopics := []string{notify.RoleTopicPrefix + string(keyed), notify.RoleTopicPrefix + string(own)}
	if got := publisher.topics(); !slices.Equal(got, wantTopics) {
		t.Fatalf("updateAsk published to topics %v, want %v", got, wantTopics)
	}

}
