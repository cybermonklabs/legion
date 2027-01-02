package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The architect of a task whose former agent, an outside task in the actor of its team's issue, has
// not ended hears of the wait after formerAgentNoticeAfter, and the notice's way out deletes that
// actor: it names the team's issue, whose actor the claim runs in, and not the task's own issue.
func TestTheFormerAgentNoticeOfAnOutsideTaskNamesTheActorOfItsTeamsIssue(t *testing.T) {
	t.Parallel()
	const own, team = "LEGION-391", "LEGION-7"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot(own, phase.Implementing))
	outside, err := claim.AgentToken("legion", team, taskWorkerName("implementer", own, "plan/step-1", true, ""))
	if err != nil {
		t.Fatal(err)
	}
	former := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: own, Task: "plan/step-1", Attempt: "a1", Launch: 1}, Claim: outside,
		ProcessGeneration: 3, ProcessLocator: &runtime.Locator{Runtime: runtime.RuntimeActors, Claim: outside, Incarnation: "actor-uid/implementer/3",
			Actor: &runtime.ActorLocator{Atespace: "legion", Name: "legion-legion-7", UID: "actor-uid", Role: claim.RoleImplementer, RoleGeneration: 3}}}
	now := time.Now()
	w := &workflowRuntime{bootStore: st, now: func() time.Time { return now }}
	cause := errors.New("the actor's implementer launcher is not connected")
	if err := w.formerAgentStays(ctx, former, former.TaskLaunch, cause); err == nil {
		t.Fatal("formerAgentStays = nil, want the wait")
	}
	if heard := noticesOfKind(t, pool, own, "message-refused"); len(heard) != 0 {
		t.Fatalf("control: the architect heard %+v before formerAgentNoticeAfter", heard)
	}
	now = now.Add(formerAgentNoticeAfter)
	if err := w.formerAgentStays(ctx, former, former.TaskLaunch, cause); err == nil {
		t.Fatal("formerAgentStays = nil, want the wait")
	}
	heard := noticesOfKind(t, pool, own, "message-refused")
	wayOut := "`legion actor delete --issue " + team + " --rescued` deletes its actor legion/legion-legion-7 (UID actor-uid)"
	if len(heard) != 1 || !strings.Contains(heard[0].Reason, wayOut) || strings.Contains(heard[0].Reason, "--issue "+own) {
		t.Errorf("the notices are %+v, want one whose way out says %q", heard, wayOut)
	}
}

// The way out that the notices of a held task give a person (the former agent's, formerAgentStays,
// and the unproved end's, noticeUnprovedTaskEnd): the delete of the pod, as before, or of the actor,
// named by the issue whose actor the claim runs in. An outside task takes a claim of its team's issue
// and runs in that issue's actor, so its way out names the team's issue and not the task's own. A pane,
// or no locator, has none.
func TestTheWayOutOfAHeldTaskNamesThePodOrTheActorItRanIn(t *testing.T) {
	t.Parallel()
	const project, own, team = "legion", "LEGION-391", "LEGION-7"
	token := func(issue string, agent claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken(project, issue, agent)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	implementer := token(own, "implementer")
	outside := token(team, taskWorkerName("implementer", own, "plan/step-1", true, ""))
	actor := func(c claim.Token) *runtime.Locator {
		return &runtime.Locator{Runtime: runtime.RuntimeActors, Claim: c, Incarnation: "actor-uid/implementer/3",
			Actor: &runtime.ActorLocator{Atespace: "legion", Name: "legion-legion-7", UID: "actor-uid", Role: claim.RoleImplementer, RoleGeneration: 3}}
	}
	for _, tc := range []struct {
		name       string
		held       string
		loc        *runtime.Locator
		want       []string
		wantNoneOf []string
	}{
		{name: "no locator", held: "the task", loc: nil},
		{name: "a pane", held: "the task", loc: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: implementer, Incarnation: "%3",
			Tmux: &runtime.TmuxLocator{Pane: "%3"}}},
		{name: "a pod", held: "the task", loc: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: implementer, Incarnation: "pod-uid/3",
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-391", PodUID: "pod-uid", Container: "implementer", Generation: 3}},
			want: []string{" If the task still waits, and the pod legion/legion-legion-391 still has the UID pod-uid, delete that pod to go on. " +
				"A pod with another UID is a later one: leave it. The delete ends every agent in the pod. " +
				"Do not force it while the node of the pod runs, because then the work can go on unseen."}},
		{name: "the actor of the task's own issue", held: "that place", loc: actor(implementer),
			want: []string{" If that place still waits, and the work of " + own + " is saved elsewhere, `legion actor delete --issue " + own + " --rescued` deletes its actor legion/legion-legion-7 (UID actor-uid)",
				"409 ACTOR_HELD"}},
		{name: "an outside task in the actor of its team's issue", held: "the task", loc: actor(outside),
			want:       []string{"`legion actor delete --issue " + team + " --rescued` deletes its actor legion/legion-legion-7 (UID actor-uid)"},
			wantNoneOf: []string{own}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := heldEndWayOut(tc.held, tc.loc)
			if len(tc.want) == 0 && got != "" {
				t.Errorf("heldEndWayOut = %q, want none", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("heldEndWayOut = %q, want it to say %q", got, want)
				}
			}
			for _, not := range tc.wantNoneOf {
				if strings.Contains(got, not) {
					t.Errorf("heldEndWayOut = %q, which names %s, the task's own issue, whose actor the claim does not run in", got, not)
				}
			}
		})
	}
}
