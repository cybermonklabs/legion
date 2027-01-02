package contracts

import (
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
