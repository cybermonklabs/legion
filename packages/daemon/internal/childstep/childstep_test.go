package childstep

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

const (
	root  = "LEGION-1"
	sub   = "LEGION-2"
	child = "LEGION-3"
	other = "LEGION-9"
)

// running is a member of the tree root's tree in a phase of its run.
func running(key, parent string) Member {
	return Member{Key: key, Tree: root, Parent: parent, Phase: phase.Implementing, Status: "in_progress"}
}

// closed is a member that stands out of the workflow at done.
func closed(key, parent string) Member {
	return Member{Key: key, Tree: root, Parent: parent, Phase: phase.Done, Status: "done"}
}

// parked is a member out of the workflow in backlog, which is not closed.
func parked(key, parent string) Member {
	return Member{Key: key, Tree: root, Parent: parent, Phase: phase.Done, Status: "backlog"}
}

func TestTodo(t *testing.T) {
	queued := Member{Key: child, Tree: child, Phase: phase.Admitted, Status: "todo"}
	recorded := running(child, root)
	for _, tc := range []struct {
		name    string
		state   TodoState
		effects Effects
		code    string
		status  int
		names   []string
	}{
		{
			name:    "a backlog child of the root is written todo",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Members: []Member{running(root, "")}},
			effects: Effects{Write: true},
		},
		{
			name:    "a triage child is written todo",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "triage"}, Members: []Member{running(root, "")}},
			effects: Effects{Write: true},
		},
		{
			name:    "an icebox child is written todo",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "icebox"}, Members: []Member{running(root, "")}},
			effects: Effects{Write: true},
		},
		{
			name:    "a recorded child already todo is written nothing",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "todo"}, Members: []Member{running(root, ""), recorded}, Record: &recorded},
			effects: Effects{},
		},
		{
			name:    "a running child is written nothing",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "in_progress"}, Members: []Member{running(root, ""), recorded}, Record: &recorded},
			effects: Effects{},
		},
		{
			name:    "an unrecorded child already todo is recorded from Dispatch's view of it",
			state:   TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "todo"}, Members: []Member{running(root, "")}},
			effects: Effects{Observe: true},
		},
		{
			name: "a root queued in admission under the tree is adopted and written todo",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"},
				Members: []Member{running(root, "")}, Record: &queued},
			effects: Effects{Adopt: true, Write: true},
		},
		{
			name: "a root queued in admission already todo is adopted and written nothing",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "todo"},
				Members: []Member{running(root, "")}, Record: &queued},
			effects: Effects{Adopt: true},
		},
		{
			name: "a sub-architect's child under its own issue is written todo",
			state: TodoState{GrantIssue: sub, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Below: []string{sub},
				Members: []Member{running(root, ""), running(sub, root)}},
			effects: Effects{Write: true},
		},
		{
			name: "a sub-architect's sibling is not its own",
			state: TodoState{GrantIssue: sub, Tree: root, Child: Reading{Key: child, Status: "backlog"},
				Members: []Member{running(root, ""), running(sub, root)}},
			code: "ISSUE_NOT_OWNED", status: http.StatusForbidden, names: []string{child, sub},
		},
		{
			name: "a sub-architect's own issue is not its own",
			state: TodoState{GrantIssue: sub, Tree: root, Child: Reading{Key: sub, Status: "backlog"},
				Members: []Member{running(root, "")}},
			code: "ISSUE_NOT_OWNED", status: http.StatusForbidden, names: []string{sub},
		},
		{
			name: "a sub-architect's tree root is not its own",
			state: TodoState{GrantIssue: sub, Tree: root, Child: Reading{Key: root, Status: "in_progress"},
				Members: []Member{running(root, ""), running(sub, root)}},
			code: "ISSUE_NOT_OWNED", status: http.StatusForbidden, names: []string{root},
		},
		{
			name:  "the tree root is no child",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: root, Status: "backlog"}, Members: []Member{running(root, "")}},
			code:  "CHILD_REQUIRED", status: http.StatusForbidden, names: []string{root},
		},
		{
			name:  "a done child is refused, naming rerun_child",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "done"}, Members: []Member{running(root, ""), closed(child, root)}},
			code:  "CHILD_DONE", status: http.StatusConflict, names: []string{child, "rerun_child"},
		},
		{
			name: "a child under a closed parent is refused, naming the parent",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Below: []string{sub},
				Members: []Member{running(root, ""), closed(sub, root)}},
			code: "PARENT_CLOSED", status: http.StatusConflict, names: []string{child, sub, "person", "controller"},
		},
		{
			name: "a child under a closed tree root is refused, naming the root",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Below: []string{sub},
				Members: []Member{closed(root, ""), running(sub, root)}},
			code: "PARENT_CLOSED", status: http.StatusConflict, names: []string{child, root},
		},
		{
			name: "a child under a parent in backlog is no child under a closed parent",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Below: []string{sub},
				Members: []Member{running(root, ""), parked(sub, root)}},
			effects: Effects{Write: true},
		},
		{
			name: "a child whose parent the daemon has not recorded is refused, naming the parent",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "backlog"}, Below: []string{sub},
				Members: []Member{running(root, "")}},
			code: "PARENT_NOT_RECORDED", status: http.StatusConflict, names: []string{child, sub},
		},
		{
			name: "a child whose parent is recorded in another tree is refused, naming the parent",
			state: TodoState{GrantIssue: root, Tree: root, Child: Reading{Key: child, Status: "todo"}, Below: []string{other},
				Members: []Member{running(root, ""), {Key: other, Tree: other, Phase: phase.Admitted, Status: "todo"}}},
			code: "PARENT_NOT_RECORDED", status: http.StatusConflict, names: []string{child, other},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			effects, refusal := Todo(tc.state)
			if tc.code == "" {
				if refusal != nil {
					t.Fatalf("Todo refused %+v, want effects %+v", refusal, tc.effects)
				}
				if !reflect.DeepEqual(effects, tc.effects) {
					t.Fatalf("Todo = %+v, want %+v", effects, tc.effects)
				}
				return
			}
			if refusal == nil {
				t.Fatalf("Todo = %+v and no refusal, want %s", effects, tc.code)
			}
			if effects != (Effects{}) {
				t.Fatalf("Todo refused %s with effects %+v, want none", refusal.Code, effects)
			}
			if refusal.Code != tc.code || refusal.Status != tc.status {
				t.Fatalf("Todo refused %d %s, want %d %s", refusal.Status, refusal.Code, tc.status, tc.code)
			}
			for _, name := range tc.names {
				if !strings.Contains(refusal.Message, name) {
					t.Errorf("refusal %q does not name %s", refusal.Message, name)
				}
			}
		})
	}
}

func TestUnderClosedParent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		members  []Member
		key      string
		ancestor string
	}{
		{name: "a child of a running root", members: []Member{running(root, ""), parked(child, root)}, key: child},
		{name: "a child of a closed root", members: []Member{closed(root, ""), parked(child, root)}, key: child, ancestor: root},
		{name: "a grandchild under a closed parent", members: []Member{running(root, ""), closed(sub, root), parked(child, sub)}, key: child, ancestor: sub},
		{name: "a grandchild under a parent in backlog", members: []Member{running(root, ""), parked(sub, root), parked(child, sub)}, key: child},
		{name: "the nearest closed ancestor is named", members: []Member{closed(root, ""), closed(sub, root), parked(child, sub)}, key: child, ancestor: sub},
		{name: "a parent chain that comes round on itself ends", members: []Member{
			{Key: sub, Tree: root, Parent: child, Phase: phase.Implementing, Status: "in_progress"}, parked(child, sub)}, key: child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := UnderClosedParent(tc.members, tc.key, "rerun_child")
			if tc.ancestor == "" {
				if refusal != nil {
					t.Fatalf("UnderClosedParent refused %+v, want none", refusal)
				}
				return
			}
			if refusal == nil || refusal.Code != "PARENT_CLOSED" || refusal.Status != http.StatusConflict {
				t.Fatalf("UnderClosedParent = %+v, want 409 PARENT_CLOSED", refusal)
			}
			for _, name := range []string{tc.key, tc.ancestor, "rerun_child", "person", "controller"} {
				if !strings.Contains(refusal.Message, name) {
					t.Errorf("refusal %q does not name %s", refusal.Message, name)
				}
			}
		})
	}
}

func TestTodoAnswer(t *testing.T) {
	waiting := &Why{State: "waiting", Reason: "It waits in the admission line."}
	blocked := &Why{State: "blocked", Reason: "It waits on LEGION-300, which is not done."}
	for _, tc := range []struct {
		name string
		view View
		want Answer
	}{
		{
			name: "a child at work runs a phase",
			view: View{Recorded: true, Phase: phase.Planning},
			want: Answer{Issue: child, Status: "todo", Running: true},
		},
		{
			name: "a child in the line says why",
			view: View{Recorded: true, Phase: phase.Admitted, Why: waiting},
			want: Answer{Issue: child, Status: "todo", Why: waiting},
		},
		{
			name: "a child a blocker holds says why",
			view: View{Recorded: true, Phase: phase.Admitted, Why: blocked},
			want: Answer{Issue: child, Status: "todo", Why: blocked},
		},
		{
			name: "a held child says why",
			view: View{Recorded: true, Phase: phase.Held, Why: blocked},
			want: Answer{Issue: child, Status: "todo", Why: blocked},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TodoAnswer(child, "todo", tc.view); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("TodoAnswer = %+v, want %+v", got, tc.want)
			}
		})
	}
	// A child the daemon holds no record of, or whose todo its record has not taken yet, runs
	// nothing and is told so, since no projection says why.
	for _, view := range []View{{}, {Recorded: true, Phase: phase.Done}, {Recorded: true, Phase: phase.Admitted}} {
		got := TodoAnswer(child, "todo", view)
		if got.Running || got.Why == nil || got.Why.State != Unlisted || !strings.Contains(got.Why.Reason, child) || !strings.Contains(got.Why.Reason, "read_record") {
			t.Errorf("TodoAnswer of %+v = %+v, want it not running, unlisted and naming %s and read_record", view, got, child)
		}
	}
}
