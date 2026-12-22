//go:build unix

package natscallout

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// A deny list narrows a direction and never opens one: a grant whose publish allow list is empty
// is refused even with a publish deny entry beside it, since the user it would encode may publish
// to every subject the deny does not name.
func TestADenyEntryDoesNotCloseAnEmptyAllowList(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	grant := natsgrant.Permissions{Subscribe: []string{"_INBOX.>"}, PublishDeny: []string{"notifications.dispatch.>"}}
	encoded, err := encodeAnswer(issuer, Request{UserNkey: userKey, ServerID: "NSERVER"},
		Decision{Name: "session/ses_a", Grant: grant, Expires: time.Now().Add(time.Hour)}, nil)
	require.NoError(t, err)
	response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
	require.NoError(t, err)
	require.Equal(t, "grant opens every subject: its publish allow list is empty", response.Error)
	require.Empty(t, response.Jwt)
}

// The edge deny list must survive encoding and take precedence over an allow rule. Both test
// grants allow all notifications to isolate the deny list: the control removes only that list.
func TestADenyEntryIsEncodedAndEnforced(t *testing.T) {
	t.Parallel()
	edge, err := natsgrant.Edge("edge-a")
	require.NoError(t, err)
	blocked := []string{"notifications.dispatch.x", "notifications.github.x", "notifications.ci.x"}
	for _, row := range []struct {
		name   string
		deny   []string
		denied bool
	}{
		{"the edge deny list", edge.PublishDeny, true},
		{"control: the same grant with no deny", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			readerSeed, readerKey := testnats.User(t)
			url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: readerKey, Publish: []string{"_INBOX.>"}, Subscribe: []string{"notifications.>"}})
			reader, err := testnats.ConnectSeed(t, url, readerSeed)
			require.NoError(t, err)
			defer reader.Close()
			lane, err := reader.SubscribeSync("notifications.>")
			require.NoError(t, err)
			require.NoError(t, reader.Flush())

			a := newSession(t, "ses_a", 15*time.Minute)
			startService(t, url, keys, Deps{Introspect: introspector(a)}, answering(natsgrant.Permissions{
				Publish: []string{"_INBOX.>", "notifications.>"}, Subscribe: []string{"_INBOX.>"},
				PublishDeny: row.deny,
			}))
			errs := make(chan error, 16)
			nc, err := connectSession(t, url, a, errs)
			require.NoError(t, err)
			for _, subject := range blocked {
				require.NoError(t, nc.Publish(subject, []byte(subject)))
			}
			require.NoError(t, nc.Publish("notifications.other.x", []byte("other")))
			require.NoError(t, nc.Flush())

			// The allowed marker arrives after any of this connection's accepted publishes.
			ctx := testwait.Context(t)
			var got []string
			for len(got) == 0 || got[len(got)-1] != "other" {
				msg, err := lane.NextMsgWithContext(ctx)
				require.NoError(t, err, "the lane received %q and then not the allowed publish", got)
				got = append(got, string(msg.Data))
			}
			if row.denied {
				require.Equal(t, []string{"other"}, got, "the denied publish reached the subscriber")
				for _, subject := range blocked {
					err := testwait.Receive(t, "the server's permissions violation for "+subject, errs)
					require.Contains(t, err.Error(), `Permissions Violation for Publish to "`+subject+`"`)
				}
				return
			}
			require.Equal(t, append(slices.Clone(blocked), "other"), got, "the grant without denies did not deliver every publish")
		})
	}
}
