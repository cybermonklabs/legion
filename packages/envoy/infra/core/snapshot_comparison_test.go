package core_test

import (
	"fmt"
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
// allowed every subject with all four denies passes. unknown-nkey-refused: an auth.conf entry whose
// nkey no input names is refused by its index, and an entry with no nkey is not.
// built-user-judged-at-head: a dispatchMachineId user whose deployed entry lacks the barrier deny is
// not refused, since it is judged as this merge's head renders it, while a hand-written user with
// the same deployed entry is. hand-written-judged-as-deployed: a hand-written user whose input holds
// all four denies, and whose deployed entry leaves the hold barrier's out, is refused.
// role-lease-key-reported: the passing user admits the three role-lease keys, and so does a second
// stack's dispatchMachineId user's deployed entry; the comparison refuses neither and reports each
// key of each, by stack and user index, with no name.
func TestTheSnapshotComparisonRefusesAnAdmittingUser(t *testing.T) {
	t.Parallel()
	required := core.RequiredDenySubjects()
	const key = "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"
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
		require.Equal(t, []string{"stacks[0]: the auth.conf's user 0 is no user, listener, session user or callout service user of the stack"}, refusals)
	})
	t.Run("built-user-judged-at-head", func(t *testing.T) {
		t.Parallel()
		head, ok := core.KindGrant(core.KindDispatch, built.DispatchMachineID, false)
		require.True(t, ok)
		barriers := required[:2]
		today := core.Rules{Allow: head.Publish.Allow, Deny: slices.DeleteFunc(slices.Clone(head.Publish.Deny), func(d string) bool { return slices.Contains(barriers, d) })}
		require.Equal(t, barriers, core.AdmittedRequiredDenySubjects(&today), "the deployed entry admits both barriers")
		refusals, _ := compareSnapshotStack(0, deployed(t, built, today))
		require.Empty(t, refusals, "a builder-key user was judged from its deployed entry")
		refusals, _ = compareSnapshotStack(0, deployed(t, handWritten(today), today))
		require.Len(t, refusals, 1, "a hand-written user with the same deployed entry passed")
	})
	t.Run("hand-written-judged-as-deployed", func(t *testing.T) {
		t.Parallel()
		input := core.Rules{Allow: []string{">"}, Deny: required}
		refusals, _ := compareSnapshotStack(0, deployed(t, handWritten(input), core.Rules{Allow: []string{">"}, Deny: without(required[0])}))
		require.Len(t, refusals, 1, "a hand-written user was judged from its input")
		require.Contains(t, refusals[0], required[0])
	})
	t.Run("role-lease-key-reported", func(t *testing.T) {
		t.Parallel()
		keys := strings.Join(natsgrant.RoleLeaseKeys(), ", ")
		for i, s := range []snapshotStack{stack(t, required), deployed(t, built, core.Rules{Allow: []string{">"}, Deny: required})} {
			refusals, reports := compareSnapshotStack(i, s)
			require.Empty(t, refusals, "a role-lease key refused stacks[%d]", i)
			require.Equal(t, []string{fmt.Sprintf("stacks[%d]: the auth.conf's static user 0 admits the role-lease key %s", i, keys)}, reports)
			require.NotContains(t, reports[0], "example-", "a report names an identity by its name")
		}
	})
}
