package core_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// withClickHouseUser is the placeholder authorization with the event store's reader as its last
// user, keyed by a new user key.
func withClickHouseUser(t *testing.T, change func(*core.User)) core.Authorization {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	key, err := pair.PublicKey()
	require.NoError(t, err)
	u := core.User{Name: "example-event-store", NKey: key, ClickHouse: true, HasSeed: true}
	change(&u)
	a := placeholder()
	a.Users = append(a.Users, u)
	return a
}

// A clickHouse user is rendered with ClickHousePermissions' rules, exactly as a user given those
// rules by hand, in the block and in the start script, so a hub admits the reader with Legion's
// one grant for it.
func TestAClickHouseUserIsRenderedWithItsGrant(t *testing.T) {
	t.Parallel()
	a := withClickHouseUser(t, func(*core.User) {})
	text, err := a.Render(header)
	require.NoError(t, err)

	grant := core.ClickHousePermissions()
	byHand := a
	byHand.Users = append([]core.User(nil), a.Users...)
	last := &byHand.Users[len(byHand.Users)-1]
	last.ClickHouse, last.Publish, last.Subscribe = false, &grant.Publish, &grant.Subscribe
	want, err := byHand.Render(header)
	require.NoError(t, err)
	require.Equal(t, want, text)
	require.Contains(t, text, `"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications"`)

	script, err := a.StartScript(header, nil, "/tmp/nats-server.conf")
	require.NoError(t, err)
	wantScript, err := byHand.StartScript(header, nil, "/tmp/nats-server.conf")
	require.NoError(t, err)
	require.Equal(t, wantScript, script)
}

// A clickHouse user takes no rules of its own, which its grant would set aside, and needs an nkey,
// without which it is never rendered: each refusal names that field of the user.
func TestAClickHouseUserTakesNoRulesOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input  string
		change func(*core.User)
	}{
		{"users[4].publish", func(u *core.User) { u.Publish = &core.Rules{Allow: []string{">"}} }},
		{"users[4].subscribe", func(u *core.User) { u.Subscribe = &core.Rules{Allow: []string{"_INBOX.>"}} }},
		{"users[4].nkey", func(u *core.User) { u.NKey = "" }},
	} {
		t.Run(row.input, func(t *testing.T) {
			t.Parallel()
			a := withClickHouseUser(t, row.change)
			err := a.Validate()
			var refused *core.InputError
			require.True(t, errors.As(err, &refused), "%v is a core.InputError", err)
			require.Equal(t, row.input, refused.Input)
			require.ErrorContains(t, err, `"example-event-store"`)
			_, err = a.Render(header)
			require.EqualError(t, err, a.Validate().Error(), "Render renders only what Validate accepts")
		})
	}
}
