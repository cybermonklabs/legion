package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheReleaseAsksAndWaitsForEachAgentOfOneRole(t *testing.T) {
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
	setup := func(t *testing.T, bound time.Duration, reach func(mark *projectRelease, token claim.Token)) (
		*projectReleaser, *releaseRecord, time.Time, *supervise.Machine, *supervise.Machine, chan []record.UpdateAsk,
	) {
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
			m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateWorking,
				Locator: workingPane(spec.token), ActivityAt: reported}, "")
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
		mark := &projectRelease{}
		r := testReleaser(ctx, mark, records, sup, pods)
		r.reread = 10 * time.Millisecond
		askedCh := make(chan []record.UpdateAsk, 1)
		r.enqueue = func(_ context.Context, gotIssue string, payloads ...record.OutboxPayload) (bool, error) {
			var asks []record.UpdateAsk
			for _, payload := range payloads {
				ask, ok := payload.(record.UpdateAsk)
				if !ok {
					return false, fmt.Errorf("the release wrote %T, want only its asks", payload)
				}
				if gotIssue != issue {
					return false, fmt.Errorf("the ask was queued on %s, want %s", gotIssue, issue)
				}
				asks = append(asks, ask)
				if reach != nil {
					if token, err := ask.ClaimOf("legion", gotIssue); err == nil {
						reach(mark, token)
					}
				}
			}
			askedCh <- asks
			return true, nil
		}
		view, started, err := r.Start(ctx, bound, false)
		if err != nil || !started {
			t.Fatalf("Start = started %v, %v; want the release recorded", started, err)
		}
		return r, records, view.BoundAt, m1, m2, askedCh
	}
	checkAsks := func(t *testing.T, asks []record.UpdateAsk) {
		t.Helper()
		var targets []claim.Token
		for _, ask := range asks {
			if ask.Role != claim.RoleImplementer {
				t.Fatalf("the ask named role %q, want implementer", ask.Role)
			}
			token, err := ask.ClaimOf("legion", issue)
			if err != nil {
				t.Fatalf("ClaimOf(%+v): %v", ask, err)
			}
			targets = append(targets, token)
		}
		slices.Sort(targets)
		if want := []claim.Token{impl1, impl2}; !slices.Equal(targets, want) {
			t.Fatalf("the release's asks targeted %v, want both keyed agents %v", targets, want)
		}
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
	askByToken := func(t *testing.T, line api.ReleasedSandbox, token claim.Token) api.ReleasedAsk {
		t.Helper()
		i := slices.IndexFunc(line.Asked, func(a api.ReleasedAsk) bool { return a.Token == token })
		if i < 0 {
			t.Fatalf("the pod's line %s has no ask for %s", lineJSON(line), token)
		}
		return line.Asked[i]
	}

	t.Run("an answer from one waits for the other until it answers", func(t *testing.T) {
		t.Parallel()
		r, records, _, m1, m2, askedCh := setup(t, 5*time.Second, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		// Neither agent is in a turn now, yet impl2 has not answered, so the release keeps waiting.
		select {
		case raw := <-records.finished:
			t.Fatalf("the release finished after only %s answered, while %s had not: %s", impl1, impl2, raw)
		case <-time.After(60 * time.Millisecond):
		}

		if err := r.Answer(context.Background(), impl2, "ses_impl_2", 1, passedOverHead); err != nil {
			t.Fatalf("second agent's answer: %v", err)
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		for _, token := range []claim.Token{impl1, impl2} {
			a := askByToken(t, line, token)
			if a.Role != claim.RoleImplementer || a.AnsweredAt == nil || a.Bound {
				t.Errorf("the ask of %s is %+v, want implementer answered before the bound", token, a)
			}
		}
	})

	t.Run("an answer from one waits for the other until the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		r, records, boundAt, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		if time.Now().Before(boundAt) {
			t.Fatalf("the release finished before its bound %s while %s had not answered", boundAt, impl2)
		}
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		a1 := askByToken(t, line, impl1)
		if a1.Role != claim.RoleImplementer || a1.AnsweredAt == nil || a1.Bound {
			t.Errorf("the ask of %s is %+v, want implementer answered before the bound", impl1, a1)
		}
		a2 := askByToken(t, line, impl2)
		if a2.Role != claim.RoleImplementer || a2.AnsweredAt != nil || !a2.Bound {
			t.Errorf("the ask of %s is %+v, want implementer unanswered with the bound passed", impl2, a2)
		}
	})

	t.Run("at the bound an unreached agent is dropped while a reached agent of the same role keeps the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		_, records, _, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if token == impl1 {
				if hook := mark.runningHook(); hook != nil {
					hook.reached(token)
				}
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 1 || line.Asked[0].Token != impl1 || line.Asked[0].Role != claim.RoleImplementer || !line.Asked[0].Bound {
			t.Fatalf("the pod's asked list at the bound is %s, want %s alone with the bound passed and unreached %s dropped",
				lineJSON(line), impl1, impl2)
		}
	})
}

// heldBy names a keyed claim beside its role ("role (agent)") when its agent name differs from its
// role, so two suspended agents of one role are distinct rather than reading "implementer, implementer".
func TestProjectReleaseHeldByNamesKeyedAgents(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	workerA, err := claim.AgentToken("legion", issue, claim.Agent("worker-a"))
	if err != nil {
		t.Fatal(err)
	}
	held := func(token claim.Token, role claim.Role, by supervise.SuspendSource) supervise.ClaimView {
		return supervise.ClaimView{Claim: supervise.Claim{
			Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
			State: supervise.StateSuspended, SuspendedBy: by,
		}}
	}
	for _, tc := range []struct {
		name   string
		claims []supervise.ClaimView
		want   string
	}{
		{
			name:   "a role's own claim names the role alone",
			claims: []supervise.ClaimView{held(own, claim.RoleImplementer, supervise.SuspendedByOperator)},
			want:   "an operator suspended its implementer",
		},
		{
			name: "two keyed agents of one role name each agent beside its role",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(impl2, claim.RoleImplementer, supervise.SuspendedByOperator),
			},
			want: "an operator suspended its implementer (implementer-1), implementer (implementer-2)",
		},
		{
			name: "operator and controller holds over keyed agents name each holder and agent",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(workerA, claim.RoleTester, supervise.SuspendedByController),
			},
			want: "an operator suspended its implementer (implementer-1), and the controller suspended its tester (worker-a)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := heldBy(tc.claims); got != tc.want {
				t.Fatalf("heldBy = %q, want %q", got, tc.want)
			}
		})
	}
}

// The update_ask executor publishes a running project release's ask to the Envoy topic of the
// claim named on the row (payload.ClaimOf) and reports that same token to the release's reached
// hook; an ask without Claim still goes to the role's own token.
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

	var reached []claim.Token
	mark := &projectRelease{}
	mark.mark()
	mark.recorded(releaseAskHook{
		id:      1,
		bound:   time.Now().Add(time.Minute),
		reached: func(token claim.Token) { reached = append(reached, token) },
	})

	publisher := &outboxPublisher{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: quietLogger(), now: time.Now, release: mark}

	round := projectReleaseRound(1)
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
	wantReached := []claim.Token{keyed, own}
	if !slices.Equal(reached, wantReached) {
		t.Fatalf("updateAsk reported reached tokens %v, want %v", reached, wantReached)
	}
}

// A dry run names each keyed agent separately when the pod has recorded activity.
func TestProjectReleaseDryRunNamesEachKeyedAgentAsked(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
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
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reported := time.Now()
	for _, spec := range []struct {
		token   claim.Token
		session string
	}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateWorking,
			Locator: workingPane(spec.token), ActivityAt: reported}, ""); err != nil {
			t.Fatal(err)
		}
	}
	pods := &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
			PodUID: "uid-208", ConfiguredImage: true}},
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("dry run Start = %+v, started %v, %v; want a dry run", view, started, err)
	}
	line := releaseLine(t, view, podName)
	wantAsked := []api.ReleasedAsk{
		{Token: impl1, Role: claim.RoleImplementer},
		{Token: impl2, Role: claim.RoleImplementer},
	}
	if !slices.Equal(line.Asked, wantAsked) {
		t.Fatalf("dry run asked = %+v, want %+v", line.Asked, wantAsked)
	}
}
