package runtime_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// PodLacks answers what a pod was built without of a launch whose claim runs in a slot on a step of
// a role: the role alone for a claim named for its role (slot and role one name), the slot of the
// claim's agent and the role of its step apart where they differ, both, or neither, and it names
// each as a wait's text reads it. A task's sub-owner (claim.RoleSubOwner) is asked its slot alone,
// since no pod is built with a launcher of its role: the control is a PodLacks that asks the role
// of a sub-owner's claim as of any step's, under which the pod that holds sub-owner-f's slot still
// lacks the role sub-owner, and both sub-owner rows fail.
func TestPodLacksNamesWhatThePodWasBuiltWithout(t *testing.T) {
	t.Parallel()
	lacks := func(names ...claim.Role) func(claim.Role) bool {
		return func(n claim.Role) bool { return slices.Contains(names, n) }
	}
	for _, tc := range []struct {
		name  string
		lacks func(claim.Role) bool
		slot  claim.Agent
		role  claim.Role
		want  runtime.PodLack
		names string
	}{
		{name: "the role alone, a claim named for its role", lacks: lacks("checker"), slot: "checker", role: "checker",
			want: runtime.PodLack{Role: true}, names: "checker"},
		{name: "neither, a role the pod holds", lacks: lacks(), slot: "checker", role: "checker",
			want: runtime.PodLack{}, names: ""},
		{name: "the slot of the claim's agent alone", lacks: lacks("implementer-2"), slot: "implementer-2", role: "implementer",
			want: runtime.PodLack{Slot: true}, names: "implementer-2, the slot of the claim's agent"},
		{name: "the role of its step alone", lacks: lacks("implementer"), slot: "implementer-2", role: "implementer",
			want: runtime.PodLack{Role: true}, names: "implementer, the role of its step"},
		{name: "both the slot and the role", lacks: lacks("implementer-2", "implementer"), slot: "implementer-2", role: "implementer",
			want: runtime.PodLack{Slot: true, Role: true}, names: "implementer-2, the slot of the claim's agent, and implementer, the role of its step"},
		{name: "an empty slot asks the role of its step", lacks: lacks("implementer"), slot: "", role: "implementer",
			want: runtime.PodLack{Role: true}, names: "implementer, the role of its step"},
		{name: "a sub-owner's slot alone, of a pod built before its plan named it", lacks: lacks("sub-owner-f", claim.RoleSubOwner), slot: "sub-owner-f",
			role: claim.RoleSubOwner, want: runtime.PodLack{Slot: true}, names: "sub-owner-f, the slot of the claim's agent"},
		{name: "neither, a sub-owner whose slot the pod holds", lacks: lacks(claim.RoleSubOwner), slot: "sub-owner-f", role: claim.RoleSubOwner,
			want: runtime.PodLack{}, names: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := runtime.PodLacks(tc.lacks, tc.slot, tc.role)
			if got != tc.want {
				t.Errorf("PodLacks(%q, %q) = %+v, want %+v", tc.slot, tc.role, got, tc.want)
			}
			if got.Any() != (tc.want.Slot || tc.want.Role) {
				t.Errorf("Any() = %t, want %t", got.Any(), tc.want.Slot || tc.want.Role)
			}
			if names := got.Names(tc.slot, tc.role); names != tc.names {
				t.Errorf("Names(%q, %q) = %q, want %q", tc.slot, tc.role, names, tc.names)
			}
		})
	}
}
