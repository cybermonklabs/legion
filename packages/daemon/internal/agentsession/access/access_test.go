package access

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestCallerRetainsToolUserPerToken(t *testing.T) {
	t.Parallel()
	actor := event.Service("registrar")
	first := Caller{Actor: actor, Token: []byte("first"), ToolUser: "user-a"}
	second := Caller{Actor: actor, Token: []byte("second"), ToolUser: "user-b"}
	if first.Actor != second.Actor || first.ToolUser != "user-a" || second.ToolUser != "user-b" {
		t.Fatalf("callers did not retain independent users: %+v %+v", first, second)
	}
}

func TestPermits(t *testing.T) {
	t.Parallel()
	actions := []Action{Message, Cancel, Stop, Rewind, Fork, Compact, Workspace, Read, StartChild}
	rows := []struct {
		relation Relation
		want     [9]bool
	}{
		{Owner, [9]bool{true, true, true, true, true, true, true, true, true}},
		{Operator, [9]bool{true, true, true, true, true, true, true, true, true}},
		{Ancestor, [9]bool{true, true, true, false, false, false, false, false, false}},
		{Self, [9]bool{true, false, false, false, true, true, false, false, true}},
		{Other, [9]bool{true, false, false, false, false, false, false, false, false}},
		{None, [9]bool{false, false, false, false, false, false, false, false, false}},
	}
	for _, row := range rows {
		for i, action := range actions {
			if got := Permits(row.relation, action); got != row.want[i] {
				t.Errorf("%s may %s: %v, want %v", row.relation, action, got, row.want[i])
			}
		}
		if Permits(row.relation, Action("unknown")) {
			t.Errorf("%s may take an unknown action", row.relation)
		}
		if Permits(row.relation, Action("close")) {
			t.Errorf("%s may take the obsolete close action", row.relation)
		}
	}
}

func TestRelate(t *testing.T) {
	t.Parallel()
	root, child, grandchild := uuid.New(), uuid.New(), uuid.New()
	owner := event.Person("owner@example.com")
	via := owner
	via.Via = "dispatch"
	for _, tc := range []struct {
		name      string
		sid       uuid.UUID
		owner     event.Actor
		ancestors []uuid.UUID
		operators []string
		actor     event.Actor
		want      Relation
	}{
		{"operator before owner", root, owner, nil, []string{owner.ID}, owner, Operator},
		{"self", root, owner, nil, nil, event.SessionActor(root), Self},
		{"grandparent", grandchild, owner, []uuid.UUID{root, child}, nil, event.SessionActor(root), Ancestor},
		{"descendant", root, owner, nil, nil, event.SessionActor(grandchild), Other},
		{"service", root, owner, nil, nil, event.Service("dispatch"), Other},
		{"relayed owner", root, owner, nil, nil, via, Owner},
		{"unlisted person", root, owner, nil, []string{owner.ID}, event.Person("peer@example.com"), None},
		{"unrecorded owner is not an owner credential", root, event.Service("unrecorded"), nil, nil, event.Service("unrecorded"), Other},
		{"unrecorded owner, operator", root, event.Service("unrecorded"), nil, []string{owner.ID}, owner, Operator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Relate(tc.sid, tc.owner, tc.ancestors, tc.operators, tc.actor); got != tc.want {
				t.Errorf("relation of %s to %s: %s, want %s", tc.actor, tc.sid, got, tc.want)
			}
		})
	}
}
