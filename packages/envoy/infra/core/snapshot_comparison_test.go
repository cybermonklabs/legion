package core_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

// The snapshot comparison refuses every static user that admits one of the four protected
// subjects, judging core.AdmittedRequiredDenySubjects' whole answer: each row is one fixture user
// allowed every subject and denying the other three, and each is refused naming the subject it
// admits, the one missing only the flow-control form with the domain token _ among them; a user
// allowed every subject with all four denies passes. role-lease-key-reported: that passing user
// admits the three role-lease keys, and the comparison refuses nothing and reports each key, by
// stack and user index, with no name.
func TestTheSnapshotComparisonRefusesAnAdmittingUser(t *testing.T) {
	t.Parallel()
	required := core.RequiredDenySubjects()
	stack := func(t *testing.T, deny []string) snapshotStack {
		t.Helper()
		const key = "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"
		a := core.Authorization{Users: []core.User{{
			Name: "example-custom", NKey: key, HasSeed: true,
			Publish: &core.Rules{Allow: []string{">"}, Deny: deny}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
		}}}
		text, err := a.Render(nil)
		require.NoError(t, err)
		u := snapshotUser{Name: "example-custom", NKey: key}
		u.Permissions = &struct {
			Publish   core.Rules `json:"publish"`
			Subscribe core.Rules `json:"subscribe"`
		}{Publish: core.Rules{Allow: []string{">"}, Deny: deny}, Subscribe: core.Rules{Allow: []string{"_INBOX.>"}}}
		return snapshotStack{Type: "envoy-infra:gcp:ClusteredNatsHub", Users: []snapshotUser{u}, AuthConf: text}
	}
	without := func(subject string) []string {
		return slices.DeleteFunc(slices.Clone(required), func(s string) bool { return s == subject })
	}
	for _, row := range []struct {
		name, admits string
	}{
		{"admits-hold-barrier", required[0]},
		{"admits-mailbox-barrier", required[1]},
		{"admits-first-form", required[2]},
		{"missing-underscore-form", required[3]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refusals, _ := compareSnapshotStack(0, stack(t, without(row.admits)))
			require.Len(t, refusals, 1, "the comparison passed a user that admits %s", row.admits)
			require.Contains(t, refusals[0], row.admits)
			require.NotContains(t, refusals[0], "example-custom", "a refusal names an identity by its name")
		})
	}
	t.Run("all-four-denies", func(t *testing.T) {
		t.Parallel()
		refusals, _ := compareSnapshotStack(0, stack(t, required))
		require.Empty(t, refusals)
	})
	t.Run("role-lease-key-reported", func(t *testing.T) {
		t.Parallel()
		refusals, reports := compareSnapshotStack(0, stack(t, required))
		require.Empty(t, refusals, "a role-lease key refused the stack")
		require.Equal(t, []string{"stacks[0]: the auth.conf's static user 0 admits the role-lease key " + strings.Join(natsgrant.RoleLeaseKeys(), ", ")}, reports)
		require.NotContains(t, reports[0], "example-custom", "a report names an identity by its name")
	})
}
