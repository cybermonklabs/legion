package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOnlyThisIssuesOpenAskDefersTheArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-9"
	const link = "dispatch://LEGION-9/ask/589d187d-0ca1-4110-a04e-4312c0d204aa"
	ask := dispatch.WorkflowAsk{ID: "589d187d-0ca1-4110-a04e-4312c0d204aa", Link: link, State: "open", WaitingOn: "human", Revision: 5}
	declared := dispatch.WorkflowPeopleSource{EventID: 18, Sequence: 6, Actor: dispatch.Actor{Kind: "session", ID: "architect"}}
	now := time.Now().UTC()
	wait := dispatch.WorkflowWait{ID: uuid.NewString(), Current: true, AskID: ask.ID, AskRevision: ask.Revision,
		Declared: &declared, Link: link, Deadline: new(now.Add(time.Hour))}
	for _, tc := range []struct {
		name string
		edit func(*dispatch.WorkflowPeople)
		want bool
	}{
		{"matching", func(*dispatch.WorkflowPeople) {}, true},
		{"missing", func(p *dispatch.WorkflowPeople) { p.Asks = nil }, false},
		{"without declaration", func(p *dispatch.WorkflowPeople) { p.Waits = nil }, false},
		{"unproven", func(p *dispatch.WorkflowPeople) { p.Waits[0].Declared = nil }, false},
		{"other issue", func(p *dispatch.WorkflowPeople) { p.Asks[0].Link = strings.Replace(link, issue, "LEGION-8", 1) }, false},
		{"other revision", func(p *dispatch.WorkflowPeople) { p.Asks[0].Revision++ }, false},
		{"other id", func(p *dispatch.WorkflowPeople) { p.Asks[0].ID = uuid.NewString() }, false},
		{"closed", func(p *dispatch.WorkflowPeople) { p.Asks[0].State = "resolved" }, false},
		{"answered", func(p *dispatch.WorkflowPeople) { p.Asks[0].State = "answered" }, false},
		{"agent turn", func(p *dispatch.WorkflowPeople) { p.Asks[0].WaitingOn = "agent" }, false},
		{"deadline", func(p *dispatch.WorkflowPeople) { p.Waits[0].Deadline = &now }, false},
		{"retired", func(p *dispatch.WorkflowPeople) { p.Waits[0].Current = false }, false},
		{"task", func(p *dispatch.WorkflowPeople) { p.Waits[0].Attempt = new("attempt") }, false},
	} {
		p := &dispatch.WorkflowPeople{Asks: []dispatch.WorkflowAsk{ask}, Waits: []dispatch.WorkflowWait{wait}}
		tc.edit(p)
		if got := awaitingIssueAnswer(dispatch.WorkflowSnapshot{Issue: issue, People: p}, now); got != tc.want {
			t.Errorf("%s deferred the architect = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestAPersonsAnswerReachesAnArchitectThatWorksAnotherRolesTask(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t, func(rig *heldTaskRig) {
		rig.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
			return (&workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatch: rig.runner.dispatch}).waitTaskCurrent(ctx, c, id)
		}
	})
	m, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("the architect has no claim")
	}
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleImplementer, "the next task has another role"); err != nil {
		t.Fatalf("end the architect's session for its implementer task: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", "", false, supervise.EndsWithIssue, nil); err != nil {
		t.Fatalf("start the process of the implementer's task: %v", err)
	}
	answerLaunch(t, r.ctx, m, r.token, "ses-implementer")
	if c := m.Claim(); c.Role != claim.RoleImplementer || !supervise.SaidReady(c.State) {
		t.Fatalf("the architect's claim is %s as %s; want it ready as the implementer", c.State, c.Role)
	}
	r.runner.dispatch = answeredWaitBoard{snapshot: answeredWait(r.root.Key)}
	waits := personWaits(answeredWait(r.root.Key), time.Now())
	if len(waits) != 1 {
		t.Fatalf("the board shows %d ended waits, want one", len(waits))
	}
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleArchitect,
		Generation: r.root.Generation, WaitID: waits[0].deliveryID(), Task: "Your wait ended by answer."}, time.Now()))
	runLeased(t, r.runner, id)
	testwait.Eventually(t, "the person's answer to reach the architect", func() bool {
		return slices.ContainsFunc(r.conn.Prompts(), func(p fake.Prompt) bool { return p.DeliveryID == fmt.Sprintf("outbox:%d", id) })
	})
}

func TestAPersonsAnswerIsOnlyForTheArchitectThatWaited(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t)
	issue := r.root.Key
	board := answeredWait(issue)
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: answeredWaitBoard{snapshot: board}}
	id := personWaits(board, time.Now())[0].deliveryID()
	for _, tc := range []struct {
		issue  string
		waiter claim.Role
		works  claim.Role
		want   bool
	}{
		{issue, claim.RoleArchitect, claim.RoleArchitect, true},
		{issue, claim.RoleArchitect, claim.RoleImplementer, true},
		{issue, claim.RoleImplementer, claim.RoleImplementer, false},
		{issue, claim.RoleReviewer, claim.RoleImplementer, false},
		{r.child.Key, claim.RoleArchitect, claim.RoleImplementer, false},
	} {
		token, err := claim.NewToken("legion", tc.issue, tc.waiter)
		if err != nil {
			t.Fatal(err)
		}
		got, err := w.waitTaskCurrent(t.Context(), supervise.Claim{Project: "legion", Issue: tc.issue, Role: tc.works, Token: token}, id)
		if err != nil || got != tc.want {
			t.Errorf("the answer for the architect of %s is current for the %s of %s that works as %s: %t (%v), want %t",
				issue, tc.waiter, tc.issue, tc.works, got, err, tc.want)
		}
	}
}
