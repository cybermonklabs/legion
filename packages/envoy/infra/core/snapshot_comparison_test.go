package core_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// The snapshot comparison refuses every static user that admits one of the four protected
// subjects, judging core.AdmittedRequiredDenySubjects' whole answer: each row is one fixture user
// allowed every subject and denying the other three, and each is refused naming the subject it
// admits, the one missing only the flow-control form with the domain token _ among them; a user
// allowed every subject with all four denies passes. unknown-nkey-refused: an auth.conf entry whose
// nkey no input names is refused by its index, and an entry with no nkey is not.
// built-user-judged-at-head: a dispatchMachineId user whose deployed entry lacks the barrier deny is
// not refused, since it is judged as this tree renders it, while a hand-written user with
// the same deployed entry is. hand-written-judged-as-deployed: a hand-written user whose input holds
// all four denies, and whose deployed entry leaves the hold barrier's out, is refused.
// role-lease-key-reported: the passing user admits the three role-lease keys, and so does a second
// stack's dispatchMachineId user's deployed entry; the comparison refuses neither and reports each
// key of each, by stack and user index, with no name. Each finding is compared whole, against
// subjects and keys written out here.
func TestTheSnapshotComparisonRefusesAnAdmittingUser(t *testing.T) {
	t.Parallel()
	const key = "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"
	roleLeaseKeys := []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"}
	// deployed is a stack whose one user, u, has the auth.conf entry publish under its key.
	deployed := func(t *testing.T, u snapshotUser, publish core.Rules) snapshotStack {
		t.Helper()
		a := core.Authorization{Users: []core.User{{
			Name: u.Name, NKey: u.NKey, HasSeed: true,
			Publish: &publish, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
		}}}
		text, err := a.Render(nil)
		require.NoError(t, err)
		return snapshotStack{Type: "envoy-infra:gcp:ClusteredNatsHub", Users: []snapshotUser{u}, AuthConf: text}
	}
	handWritten := func(publish core.Rules) snapshotUser {
		u := snapshotUser{Name: "example-custom", NKey: key}
		u.Permissions = &struct {
			Publish   core.Rules `json:"publish"`
			Subscribe core.Rules `json:"subscribe"`
		}{Publish: publish, Subscribe: core.Rules{Allow: []string{"_INBOX.>"}}}
		return u
	}
	built := snapshotUser{Name: "example-dispatch", NKey: key, DispatchMachineID: "example-dispatch"}
	stack := func(t *testing.T, deny []string) snapshotStack {
		t.Helper()
		publish := core.Rules{Allow: []string{">"}, Deny: deny}
		return deployed(t, handWritten(publish), publish)
	}
	// admits is the one refusal of stack 0's user 0, which admits subjects.
	admits := func(subjects ...string) []snapshotFinding {
		return []snapshotFinding{{Stack: 0, Fault: snapshotAdmitsRequired, Entry: 0, Subjects: subjects}}
	}
	for _, row := range []struct {
		name, admits string
	}{
		{"admits-hold-barrier", requiredDenies[0]},
		{"admits-mailbox-barrier", requiredDenies[1]},
		{"admits-first-form", requiredDenies[2]},
		{"missing-underscore-form", requiredDenies[3]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refusals, _ := compareSnapshotStack(0, stack(t, without(row.admits)))
			require.Equal(t, admits(row.admits), refusals, "the comparison's refusal of a user that admits %s", row.admits)
			require.NotContains(t, fmt.Sprint(refusals), "example-custom", "a refusal names an identity by its name")
		})
	}
	t.Run("all-four-denies", func(t *testing.T) {
		t.Parallel()
		refusals, _ := compareSnapshotStack(0, stack(t, requiredDenies))
		require.Empty(t, refusals)
	})
	t.Run("unknown-nkey-refused", func(t *testing.T) {
		t.Parallel()
		narrow := `"permissions": {"publish": {"allow": ["_INBOX.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}`
		refusals, _ := compareSnapshotStack(0, snapshotStack{Type: "envoy-infra:gcp:ClusteredNatsHub", AuthConf: `authorization {
  users: [
    # example-unknown
    {"nkey": "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", ` + narrow + `}
    # example-password
    {user: example-password, password: placeholder, ` + narrow + `}
  ]
}
`})
		require.Equal(t, []snapshotFinding{{Stack: 0, Fault: snapshotUnknownNKey, Entry: 0}}, refusals)
	})
	t.Run("built-user-judged-at-head", func(t *testing.T) {
		t.Parallel()
		head, ok := core.KindGrant(core.KindDispatch, built.DispatchMachineID, false)
		require.True(t, ok)
		barriers := requiredDenies[:2]
		today := core.Rules{Allow: head.Publish.Allow, Deny: slices.DeleteFunc(slices.Clone(head.Publish.Deny), func(d string) bool { return slices.Contains(barriers, d) })}
		require.Equal(t, barriers, core.AdmittedRequiredDenySubjects(&today), "the deployed entry admits both barriers")
		refusals, _ := compareSnapshotStack(0, deployed(t, built, today))
		require.Empty(t, refusals, "a builder-key user was judged from its deployed entry")
		refusals, _ = compareSnapshotStack(0, deployed(t, handWritten(today), today))
		require.Equal(t, admits(barriers...), refusals, "the refusal of a hand-written user with the same deployed entry")
	})
	t.Run("hand-written-judged-as-deployed", func(t *testing.T) {
		t.Parallel()
		input := core.Rules{Allow: []string{">"}, Deny: requiredDenies}
		refusals, _ := compareSnapshotStack(0, deployed(t, handWritten(input), core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[0])}))
		require.Equal(t, admits(requiredDenies[0]), refusals, "the refusal of a hand-written user judged from its deployed entry")
	})
	t.Run("role-lease-key-reported", func(t *testing.T) {
		t.Parallel()
		for i, s := range []snapshotStack{stack(t, requiredDenies), deployed(t, built, core.Rules{Allow: []string{">"}, Deny: requiredDenies})} {
			refusals, reports := compareSnapshotStack(i, s)
			require.Empty(t, refusals, "a role-lease key refused stacks[%d]", i)
			require.Equal(t, []snapshotFinding{{Stack: i, Fault: snapshotAdmitsRoleLeaseKey, Entry: 0, Subjects: roleLeaseKeys}}, reports)
			require.NotContains(t, fmt.Sprint(reports), "example-", "a report names an identity by its name")
		}
	})
}
