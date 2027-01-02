package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// leftRig holds messages that the earlier release stored for the agents of one tree.
type leftRig struct {
	t     *testing.T
	store *Store
	at    time.Time
	looks []string
}

func newLeftRig(t *testing.T) *leftRig {
	t.Helper()
	r := &leftRig{t: t, store: migratedStore(t), at: time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)}
	r.store.QueueNewsLooks(func(_ context.Context, _ pgx.Tx, tree string) error { r.looks = append(r.looks, tree); return nil })
	return r
}

func (r *leftRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.store.Pool().Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// message stores c and the message id for it. The columns of set are those that the earlier release wrote beside the text.
func (r *leftRig) message(c supervise.Claim, id, set string) supervise.Claim {
	r.t.Helper()
	if c.Tree != "" {
		if _, err := r.store.OpenTreeLifecycle(r.t.Context(), c.Project, c.Tree, treelifecycle.AuthorityWorkflow); err != nil {
			r.t.Fatal(err)
		}
	}
	if _, err := r.store.PutClaim(r.t.Context(), c); err != nil {
		r.t.Fatalf("put claim %s: %v", c.Token, err)
	}
	r.exec(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation) values ($1, $2, 'Build it.', $3, 0)`,
		string(c.Token), id, r.at)
	if set != "" {
		r.exec(`update pending_task_deliveries set `+set+` where claim_token = $1`, string(c.Token))
	}
	return c
}

func (r *leftRig) take(project string) (carried []LeftMessage) {
	r.t.Helper()
	r.looks = nil
	if err := r.store.TakeLeftMessages(r.t.Context(), project, func(_ context.Context, _ pgx.Tx, left LeftMessage) error {
		carried = append(carried, left)
		return nil
	}); err != nil {
		r.t.Fatalf("take the messages the earlier release left: %v", err)
	}
	return carried
}

func (r *leftRig) stored() []string {
	r.t.Helper()
	return rowsAsText(r.t, r.store, `select delivery_id from pending_task_deliveries order by 1`)
}

func leftClaim(role claim.Role) supervise.Claim {
	return supervise.Claim{Token: claim.Token("legion-legion-legion-208-" + string(role)), Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: role, Generation: 2, ServingGeneration: 2, State: supervise.StateIdle}
}

// The earlier release stored a text for the next session of an agent. No claim reads it now, so the boot carries each one that no
// session took, with everything that says whether the agent still needs it.
func TestTheBootTakesTheMessagesThatTheEarlierReleaseLeft(t *testing.T) {
	t.Parallel()
	opened := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	queued := func(c *supervise.Claim) { c.State, c.EndedWork = supervise.StateQueued, supervise.EndedWork{} }
	for _, tc := range []struct {
		name  string
		role  claim.Role
		id    string
		claim func(*supervise.Claim)
		set   string
		want  *LeftMessage
	}{
		{name: "the task an operator typed", role: claim.RoleImplementer, id: "typed-1", set: `prompt_reason = 'operator task'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}, Reason: "operator task"}},
		{name: "one that a session got and did not confirm", role: claim.RoleImplementer, id: "typed-1",
			set:  `prompt_reason = 'operator task', delivered_at = now(), interrupted = true`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}, Reason: "operator task"}},
		{name: "the words of a wait that ended", role: claim.RoleArchitect, id: "outbox:7",
			set:  `wait_id = 'wait-1', prompt_reason = 'wake wait_time: the time came'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", WaitID: "wait-1"}, Reason: "wake wait_time: the time came"}},
		{name: "the answer to a wait", role: claim.RoleArchitect, id: "outbox:7", set: `resume = '{"Ask":"ask-1"}'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}, Awaiting: []byte(`{"Ask": "ask-1"}`)}},
		{name: "one that names a person's decision", role: claim.RoleArchitect, id: "outbox:7", set: `kept_decisions = '{"decisions":[]}', entry = 3`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", Entry: 3}, Kept: []byte(`{"decisions": []}`)}},
		{name: "a look of a production check", role: claim.RoleTester, id: "outbox:7",
			set: `phase = 'acceptance', generation = 2, check_look = 3, check_opened_at = '2027-01-02T08:00:00Z', look_id = 'look-3'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", Phase: phase.Phase("acceptance"), Generation: 2, LookID: "look-3",
				CheckLook: supervise.CheckLook{Look: 3, OpenedAt: opened}}}},
		{name: "the retro of a closed issue", role: claim.RoleImplementer, id: "outbox:7", set: `retro_run = 2`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", RetroRun: 2}}},
		{name: "the wake of a retro", role: claim.RoleImplementer, id: "retro-wake:7",
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", RetroWake: true}}},
		{name: "a step of the owner", role: claim.RoleArchitect, id: "outbox:7",
			set:  `owner_step = '{"delivery":"outbox:7","step":{"task":"docs","kind":"plan","place":1,"starts":2}}'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", OwnerStep: &supervise.OwnerStepRun{Task: "docs", Kind: "plan", Place: 1, Starts: 2}}}},
		{name: "the step of an earlier owner", role: claim.RoleArchitect, id: "outbox:8",
			set:  `owner_step = '{"delivery":"outbox:7","step":{"task":"docs","kind":"plan","place":1,"starts":2}}'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}}},
		{name: "the work of a phase", role: claim.RoleReviewer, id: "outbox:7",
			set: `phase = 'reviewing', generation = 2, entry = 4, plan_task = 'docs', phase_assignment_id = 'outbox:7', phase_assignment_entry = 4, round_named = true`,
			want: &LeftMessage{RoundNamed: true, Task: supervise.StartTask{Task: "Build it.", Phase: phase.Reviewing, Generation: 2, Entry: 4, PlanTask: "docs",
				PhaseAssignment: true, PhaseAssignmentEntry: 4}}},
		{name: "the work of a phase that an earlier message named", role: claim.RoleReviewer, id: "outbox:8",
			set:  `phase = 'reviewing', generation = 2, phase_assignment_id = 'outbox:7', phase_assignment_entry = 4`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", Phase: phase.Reviewing, Generation: 2}}},
		{name: "work of another role of the same agent", role: claim.RoleArchitect, id: "outbox:7", set: `role = 'implementer'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", Role: claim.RoleImplementer}}},
		{name: "a text beside the news of the design", role: claim.RoleArchitect, id: "outbox:7",
			set:  `task = 'The design changed. Build it.', news_only = true, design_news = '{"task":"Build it.","items":[]}'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", NewsOnly: true}}},
		{name: "work that an end kept", role: claim.RoleImplementer, id: "outbox:7",
			claim: func(c *supervise.Claim) { queued(c); c.EndKeptTask = true }, set: `phase = 'implementing'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it.", Phase: phase.Implementing}}},
		{name: "a typed task of an agent without a process", role: claim.RoleImplementer, id: "typed-1", claim: queued, set: `prompt_reason = 'operator task'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}, Reason: "operator task"}},
		{name: "a task an operator typed for the controller", role: claim.RoleController, id: "typed-1", set: `prompt_reason = 'operator task'`,
			want: &LeftMessage{Task: supervise.StartTask{Task: "Build it."}, Reason: "operator task"}},

		{name: "one that a session took", role: claim.RoleImplementer, id: "typed-1", set: `confirmed_at = now()`},
		{name: "a launch of a task", role: claim.RoleImplementer, id: "binding-1", set: `task_launch = '{"delivery_id":"binding-1"}'`},
		{name: "the sentence of a relaunch", role: claim.RoleImplementer, id: "relaunch:1"},
		{name: "work of a phase that ended with its process", role: claim.RoleImplementer, id: "outbox:7", claim: queued, set: `phase = 'implementing'`},
		{name: "the first words of the controller", role: claim.RoleController, id: "start-1"},
		{name: "news alone without a text", role: claim.RoleArchitect, id: "outbox:7", set: `task = ''`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			c := leftClaim(tc.role)
			if tc.role == claim.RoleController {
				c.Token, c.Tree, c.Issue = "legion-legion-controller", "", ""
			}
			if tc.claim != nil {
				tc.claim(&c)
			}
			r.message(c, tc.id, tc.set)
			carried := r.take("legion")
			if stored := r.stored(); len(stored) != 0 {
				t.Errorf("the boot left the messages %v, which no claim reads", stored)
			}
			if tc.want == nil {
				if len(carried) != 0 {
					t.Fatalf("the boot carried %+v, want nothing: the agent has it or gets it with its start", carried)
				}
				return
			}
			if len(carried) != 1 {
				t.Fatalf("the boot carried %d messages, want the one that no session took", len(carried))
			}
			got, want := carried[0], *tc.want
			if got.Claim.Token != c.Token {
				t.Errorf("the message is of claim %s, want %s", got.Claim.Token, c.Token)
			}
			if want.Task.Role == "" {
				want.Task.Role = tc.role
			}
			want.Claim, want.QueuedAt = got.Claim, r.at
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the boot carried\n%+v\nwant\n%+v", got, want)
			}
			if again := r.take("legion"); len(again) != 0 {
				t.Errorf("the next boot carried %+v again", again)
			}
		})
	}
}

// A message that no session took held the news it named, and each message held the decisions of a person that it named.
func TestTheBootFreesWhatALeftMessageHeld(t *testing.T) {
	t.Parallel()
	r := newLeftRig(t)
	r.message(leftClaim(claim.RoleArchitect), "outbox:7", "")
	taken := leftClaim(claim.RoleImplementer)
	taken.Token, taken.Tree, taken.Issue = "legion-legion-legion-300-implementer", "LEGION-300", "LEGION-300"
	r.message(taken, "outbox:8", "confirmed_at = now()")
	other := leftClaim(claim.RoleImplementer)
	other.Token, other.Project, other.Tree, other.Issue = "legion-other-other-1-implementer", "other", "OTHER-1", "OTHER-1"
	r.message(other, "outbox:9", "")
	for _, held := range []struct{ ref, token, delivery string }{
		{"ask-1", "legion-legion-legion-208-architect", "outbox:7"}, {"ask-2", "legion-legion-legion-208-architect", "outbox:6"},
		{"ask-3", "legion-legion-legion-300-implementer", "outbox:8"},
	} {
		r.exec(`insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
			values ($1, $2, 'ask-answered', 'user:alice', $3, $4, $5)`, rootIssue, held.ref, r.at, held.token, held.delivery)
	}

	r.take("legion")
	if want := []string{rootIssue}; !slices.Equal(r.looks, want) {
		t.Errorf("the boot looks at the news of %v, want only %v, whose agent did not take its message", r.looks, want)
	}
	held := rowsAsText(t, r.store, `select ref || ' ' || coalesce(held_by_delivery, 'free') from parked_decisions order by 1`)
	if want := []string{"ask-1 free", "ask-2 outbox:6", "ask-3 free"}; !slices.Equal(held, want) {
		t.Errorf("the decisions read %v, want %v", held, want)
	}
	if stored := r.stored(); !slices.Equal(stored, []string{"outbox:9"}) {
		t.Errorf("the boot left %v, want only the message of the other project", stored)
	}
}

// A message that could not be carried stays stored, so that the next boot carries it.
func TestALeftMessageThatIsNotCarriedStays(t *testing.T) {
	t.Parallel()
	r := newLeftRig(t)
	c := r.message(leftClaim(claim.RoleImplementer), "typed-1", "")
	refused := errors.New("the row was refused")
	err := r.store.TakeLeftMessages(t.Context(), "legion", func(context.Context, pgx.Tx, LeftMessage) error { return refused })
	if !errors.Is(err, refused) || !strings.Contains(fmt.Sprint(err), string(c.Token)) {
		t.Errorf("the boot returned %v, want the refusal with the claim %s", err, c.Token)
	}
	if stored := r.stored(); !slices.Equal(stored, []string{"typed-1"}) {
		t.Errorf("the database holds %v, want the message that was not carried", stored)
	}
}
