package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type podLacksFake struct {
	issue string
	lacks map[claim.Role]string
}

func (f podLacksFake) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	if issue != f.issue {
		return "", runtime.PodLack{}
	}
	var pod string
	lack := runtime.PodLacks(func(name claim.Role) bool {
		uid, lacks := f.lacks[name]
		if lacks {
			pod = uid
		}
		return lacks
	}, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return pod, lack
}

// SlotWaitsForCredential answers that every slot's launcher waits for a start's credential, as a
// launcher of this release does: the hold's reading tests what the pod lacks alone.
func (podLacksFake) SlotWaitsForCredential(string, claim.Agent) (string, bool, error) {
	return "", true, nil
}

var _ runtime.IssuePodRoles = podLacksFake{}

// A standing hold needed only by roles without a recorded process reads as unused only when one
// live pod was built without every one of those roles (podLacksAllRoles). If a pod is replaced
// between two PodLacks calls so the first call names the old pod and the second names the new
// one, no single live pod lacks every role, so podLacksAllRoles must answer false.
func TestAHoldIsUnusedOnlyWhereOneLivePodLacksEveryRole(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	roles := []claim.Role{"checker", "auditor"}

	for _, tc := range []struct {
		name  string
		rt    any
		roles []claim.Role
		want  bool
	}{
		{
			name:  "one live pod lacks every role",
			rt:    podLacksFake{issue: issue, lacks: map[claim.Role]string{"checker": "pod-1", "auditor": "pod-1"}},
			roles: roles,
			want:  true,
		},
		{
			name:  "two calls name different pods",
			rt:    podLacksFake{issue: issue, lacks: map[claim.Role]string{"checker": "pod-1", "auditor": "pod-2"}},
			roles: roles,
			want:  false,
		},
		{
			name:  "one role the pod does not lack",
			rt:    podLacksFake{issue: issue, lacks: map[claim.Role]string{"checker": "pod-1"}},
			roles: roles,
			want:  false,
		},
		{
			name:  "no roles",
			rt:    podLacksFake{issue: issue, lacks: map[claim.Role]string{"checker": "pod-1"}},
			roles: nil,
			want:  false,
		},
		{
			name:  "runtime without IssuePodRoles",
			rt:    struct{}{},
			roles: roles,
			want:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := podLacksAllRoles(tc.rt, issue, tc.roles); got != tc.want {
				t.Fatalf("podLacksAllRoles(%v) = %t, want %t", tc.roles, got, tc.want)
			}
		})
	}
}
