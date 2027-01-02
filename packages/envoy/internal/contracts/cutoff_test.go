package contracts

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestACutoffIsNoRoleAndNoCopyOfAMessage(t *testing.T) {
	t.Parallel()
	for _, group := range []CutoffGroup{CutoffSmall, CutoffRest} {
		key := CutoffKey(group)
		if project, role := ParseRoleClaimKey(key); !IsCutoffKey(key) || project != NoProject || role != "" {
			t.Errorf("the key %q names role %q of project %q, want no role", key, role, project)
		}
		if subject := RoleMailboxCutoffSubject(2, group, 0, 17); !IsRoleMailboxCutoff(subject) {
			t.Errorf("%q counts as no cutoff", subject)
		}
	}
	for _, role := range []struct{ project, name string }{{NoProject, "cutoff"}, {"ACME", "cutoff"}, {"ACME", "cutoff-small-0"}} {
		key := RoleClaimKey(role.project, role.name)
		if project, name := ParseRoleClaimKey(key); IsCutoffKey(key) || project != role.project || name != role.name {
			t.Errorf("the key %q names role %q of project %q, want %+v", key, name, project, role)
		}
		mailbox, err := native.RoleMailboxSubject(role.project, role.name)
		if err != nil {
			t.Fatal(err)
		}
		if copied := mailbox + ".m1"; IsRoleMailboxCutoff(copied) {
			t.Errorf("%q, a copy for a role, counts as a cutoff", copied)
		}
	}
}

func TestTheNamesOfTheCutoffs(t *testing.T) {
	t.Parallel()
	for want, got := range map[string]string{
		"notifications.envoy.kept.cutoff.small-0":               KeptCutoffSubject(CutoffSmall, 0),
		"notifications.envoy.mailbox.role.2.cutoff.rest-1.n.17": RoleMailboxCutoffSubject(2, CutoffRest, 1, 17),
		"notifications.envoy.mailbox.role.2.cutoff.rest-1.n.*":  RoleMailboxCutoffFilter(2, CutoffRest, 1),
		"cutoff.rest-0": CutoffKey(CutoffRest),
	} {
		if got != want {
			t.Errorf("a cutoff is called %q, and the other writers and readers call it %q", got, want)
		}
	}
}

func TestWhichCutoffARoleHas(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]uint64{"ACME.reviewer": 0, "ACME.planner": 1, "ACME.architect": 2, "planner": 3} {
		if got := RoleCutoffNumber(role); got != want {
			t.Errorf("role %s has the cutoff %d, and the other writers and readers look at %d", role, got, want)
		}
	}
	of := map[uint64]int{}
	for i := range 4000 {
		of[RoleCutoffNumber(fmt.Sprintf("ACME.legion-acme-acme-%d-implementer", i))]++
	}
	for number := range uint64(RoleCutoffs) {
		if of[number] < 800 {
			t.Errorf("%d of 4000 roles have the cutoff %d, and about 1000 should", of[number], number)
		}
	}
	if len(of) != RoleCutoffs {
		t.Errorf("the roles have the cutoffs %v, and each group has %d", of, RoleCutoffs)
	}
}

func TestWhatTheValueOfACutoffSays(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]CutoffRecord{
		`{"v":1,"number":1798387200}`:   {Ours: true, Number: 1798387200},
		`{"v":2,"number":7,"why":"x"}`:  {Ours: true, Number: 7},
		`{"v":1}`:                       {Ours: true},
		`{"v":1,"number":0}`:            {Ours: true},
		`{"number":7}`:                  {},
		`{"v":null,"number":7}`:         {},
		`{"v":1.5,"number":7}`:          {},
		`{"v":"1","number":7}`:          {},
		`{"holder_session_id":"ses_a"}`: {},
		`[1]`:                           {},
		`7`:                             {},
		``:                              {},
		`{"v":1`:                        {},
	} {
		if got := ReadCutoff([]byte(text)); got != want {
			t.Errorf("ReadCutoff(%s) = %+v, want %+v", text, got, want)
		}
	}
	if got := ReadCutoff(CutoffValue(7)); got != (CutoffRecord{Ours: true, Number: 7}) || string(CutoffValue(7)) != `{"v":1,"number":7}` {
		t.Errorf("CutoffValue(7) = %s, which reads as %+v", CutoffValue(7), got)
	}
}
