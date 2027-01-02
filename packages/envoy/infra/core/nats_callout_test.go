package core_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	authServiceKey = "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"
	calloutIssuer  = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey    = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func authService() core.User {
	return core.User{
		Name:      "example-auth",
		NKey:      authServiceKey,
		Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		HasSeed:   true,
	}
}

func withCallout() core.Authorization {
	a := hubShaped()
	a.Users = append(a.Users, authService())
	a.Callout = &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"}
	return a
}

func privateOnly() core.Authorization {
	return core.Authorization{
		Users:           []core.User{authService()},
		Callout:         &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		PrivateProjects: true,
	}
}

// If this test fails because it is brittle, delete it.
func TestAuthCalloutRendersTheCalloutBlock(t *testing.T) {
	t.Parallel()
	text, err := withCallout().Render(hubHeader)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization-callout.golden"), text)
}

func TestValidateRefusesACalloutThatCannotKeepAProjectApart(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userSeed, err := user.Seed()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountSeed, err := account.Seed()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	curveSeed, err := curve.Seed()
	require.NoError(t, err)

	callout := func(a *core.Authorization) *core.AuthCallout { return a.Callout }
	issuer := func(key string) func(a *core.Authorization) {
		return func(a *core.Authorization) { callout(a).Issuer = key }
	}
	xkey := func(key string) func(a *core.Authorization) {
		return func(a *core.Authorization) { callout(a).XKey = key }
	}
	sessions := func(a *core.Authorization) {
		a.Users = append(a.Users, hubShaped().Users[4])
		a.NoAuthUser = "example-sessions"
	}
	service := func(a *core.Authorization) *core.User { return &a.Users[0] }
	grant := func(publish, subscribe []string) func(a *core.Authorization) {
		return func(a *core.Authorization) {
			service(a).Publish = &core.Rules{Allow: publish}
			service(a).Subscribe = &core.Rules{Allow: subscribe}
		}
	}
	const wider = "is wider than the auth service's grant, which subscribes $SYS.REQ.USER.AUTH and publishes only its replies under $SYS._INBOX."
	const callouts, private, seedRow = "callout", "privateProjects", ""
	rows := []struct {
		name   string
		base   func() core.Authorization
		change func(a *core.Authorization)
		input  string
		err    string
	}{
		{"an account seed for the issuer", withCallout, issuer(string(accountSeed)), seedRow, "callout.issuer holds an nkey seed (not echoed)"},
		{"a curve seed for the xkey", withCallout, xkey(string(curveSeed)), seedRow, "callout.xkey holds an nkey seed (not echoed)"},
		{"a seed for the service user", withCallout, func(a *core.Authorization) { callout(a).ServiceUser = string(userSeed) }, seedRow, "callout.serviceUser holds an nkey seed (not echoed)"},

		{"no issuer", withCallout, issuer(""), callouts, "callout.issuer is not an account public key"},
		{"a user key for the issuer", withCallout, issuer(userKey), callouts, "callout.issuer is not an account public key"},
		{"a curve key for the issuer", withCallout, issuer(calloutXKey), callouts, "callout.issuer is not an account public key"},
		{"an issuer whose checksum fails", withCallout, issuer(calloutIssuer[:55] + "A"), callouts, "callout.issuer is not an account public key"},
		{"a lower-case issuer", withCallout, issuer(strings.ToLower(calloutIssuer)), callouts, "callout.issuer is not an account public key"},
		{"an issuer of small order", withCallout, issuer(smallOrderAccount(t)), callouts, "callout.issuer is not an account public key"},
		{"a user key for the xkey", withCallout, xkey(userKey), callouts, "callout.xkey is not a curve public key"},
		{"an account key for the xkey", withCallout, xkey(calloutIssuer), callouts, "callout.xkey is not a curve public key"},
		{"an xkey of another length", withCallout, xkey(calloutXKey[:55]), callouts, "callout.xkey is not a curve public key"},
		{"no xkey", withCallout, xkey(""), callouts, "callout.xkey is required: without it nats-server sends each connecting client's token to the auth service unsealed, on $SYS.REQ.USER.AUTH"},
		{"no service user", withCallout, func(a *core.Authorization) { callout(a).ServiceUser = "" }, callouts, `callout.serviceUser "" names no keyed user`},
		{"a service user naming nobody", withCallout, func(a *core.Authorization) { callout(a).ServiceUser = "example-nobody" }, callouts, `callout.serviceUser "example-nobody" names no keyed user`},
		{"a pending service user", withCallout, func(a *core.Authorization) { callout(a).ServiceUser = "example-pending" }, callouts, `callout.serviceUser "example-pending" names no keyed user`},
		{"the session user as the service user", withCallout, func(a *core.Authorization) { callout(a).ServiceUser = "example-sessions" }, callouts,
			`callout.serviceUser "example-sessions" is noAuthUser: a client presenting no credential would become the auth service`},

		{"private projects without the callout", privateOnly, func(a *core.Authorization) { a.Callout = nil }, private,
			"privateProjects: a project can be private only while the server admits each client through the auth service, and the authorization has no callout"},
		{"private projects beside a session user", privateOnly, sessions, private,
			`privateProjects: users[1] "example-sessions" is noAuthUser: a client presenting no credential would become it while a project is private`},
		{"private projects with a service user publishing everywhere", privateOnly, grant([]string{">"}, []string{"$SYS.REQ.USER.AUTH"}), private,
			`privateProjects: callout.serviceUser "example-auth": publish.allow[0] ">" ` + wider},
		{"private projects with a service user publishing beyond its replies", privateOnly, grant([]string{"$SYS._INBOX.>", "notifications.>"}, []string{"$SYS.REQ.USER.AUTH"}), private,
			`privateProjects: callout.serviceUser "example-auth": publish.allow[1] "notifications.>" ` + wider},
		{"private projects with a service user publishing to a look-alike inbox", privateOnly, grant([]string{"$SYS._INBOX_.>"}, []string{"$SYS.REQ.USER.AUTH"}), private,
			`privateProjects: callout.serviceUser "example-auth": publish.allow[0] "$SYS._INBOX_.>" ` + wider},
		{"private projects with a service user subscribing to $SYS", privateOnly, grant([]string{"$SYS._INBOX.>"}, []string{"$SYS.>"}), private,
			`privateProjects: callout.serviceUser "example-auth": subscribe.allow[0] "$SYS.>" ` + wider},
		{"private projects with a service user subscribing to its inbox too", privateOnly, grant([]string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH", "_INBOX.>"}), private,
			`privateProjects: callout.serviceUser "example-auth": subscribe.allow[1] "_INBOX.>" ` + wider},
		{"private projects beside a client user with a seed", privateOnly, func(a *core.Authorization) { a.Users = append(a.Users, hubShaped().Users[1]) }, private,
			`privateProjects: users[1] "example-dispatch": a stored client seed while a project is private`},
		{"private projects beside a pending client user", privateOnly, func(a *core.Authorization) { a.Users = append(a.Users, hubShaped().Users[3]) }, private,
			`privateProjects: users[1] "example-pending": a stored client seed while a project is private`},
		{"private projects beside a keyed client user without a seed", privateOnly, func(a *core.Authorization) {
			u := hubShaped().Users[1]
			u.HasSeed = false
			a.Users = append(a.Users, u)
		}, private, `privateProjects: users[1] "example-dispatch": a static client user while a project is private`},
		{"private projects beside a client user named before the service's", privateOnly, func(a *core.Authorization) {
			a.Users = append([]core.User{hubShaped().Users[0]}, a.Users...)
		}, private, `privateProjects: users[0] "example-hub": a stored client seed while a project is private`},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			a := r.base()
			require.NoError(t, a.Validate(), "the row's base must be accepted for its refusal to mean anything")
			r.change(&a)
			require.ErrorContains(t, a.Validate(), r.err)
			var input *core.InputError
			if r.input == seedRow {
				require.False(t, errors.As(a.Validate(), &input), "a seed's refusal is a plain error: %v", a.Validate())
			} else {
				requireInputError(t, a.Validate(), r.input, r.err)
			}
			_, err := a.Render(hubHeader)
			require.ErrorContains(t, err, r.err, "Render renders only what Validate accepts")
			_, err = a.StartScript(hubHeader, nil, "/tmp/nats-server.conf")
			requireInputError(t, err, "authorization", r.err)
			require.EqualError(t, err, "authorization: "+a.Validate().Error(), "StartScript renders only what Validate accepts")
			if r.input == seedRow {
				for _, seed := range [][]byte{userSeed, accountSeed, curveSeed} {
					require.NotContains(t, err.Error(), string(seed))
				}
			}
		})
	}
}

// A static user never asks the auth service, so only the render can see that one reaches the move of the log: the
// messages that the command reads, the service's own answers, and the requests, which only the command may write.
func TestValidateRefusesAStaticUserThatReachesTheMoveOfTheLog(t *testing.T) {
	t.Parallel()
	const answers, toTheService, requests = "_INBOX_envoy._log_move.>", "_INBOX_envoy._log_stores.>", "envoy.log_stores.v1.>"
	with := func(subscribes bool, allow, deny []string) core.Authorization {
		a := withCallout()
		if subscribes {
			a.Users[1].Subscribe = &core.Rules{Allow: append([]string{"_INBOX.>"}, allow...), Deny: deny}
		} else {
			a.Users[1].Publish = &core.Rules{Allow: append([]string{"notifications.>"}, allow...), Deny: deny}
		}
		return a
	}
	for _, r := range []struct {
		subscribes     bool
		allow, reached string
	}{
		{true, answers, answers},
		{true, "_INBOX_envoy._log_move.a.1", answers},
		{true, answers + " workers", answers},
		{true, "_INBOX_envoy.>", answers},
		{true, "_INBOX_envoy.*.>", answers},
		{true, "*._log_move.>", answers},
		{true, "*.>", answers},
		{true, ">", answers},
		{true, toTheService, toTheService},
		{true, requests, requests},
		{true, "envoy.log_stores.v1.ENVOY_NOTIFICATIONS.> log-stores", requests},
		{false, requests, requests},
		{false, "envoy.log_stores.v1.ENVOY_NOTIFICATIONS.hold", requests},
		{false, "envoy.>", requests},
		{false, ">", requests},
	} {
		where := map[bool]string{true: "subscribe", false: "publish"}[r.subscribes]
		t.Run(where+"/"+r.allow, func(t *testing.T) {
			t.Parallel()
			a := with(r.subscribes, []string{r.allow}, []string{"_INBOX_envoy._log_move.a.>"})
			require.ErrorContains(t, a.Validate(), fmt.Sprintf(`users[1] "example-dispatch": %s.allow %q reaches %s, where envoy-infra log-`, where, r.allow, r.reached))
			_, err := a.Render(hubHeader)
			require.ErrorContains(t, err, a.Validate().Error())
			a.Callout = nil
			require.NoError(t, a.Validate(), "a hub without the auth service admits no login of the move")
		})
	}
	for _, r := range []struct {
		subscribes  bool
		allow, deny []string
	}{
		{true, nil, nil},
		{true, []string{"_INBOX_envoy._topology.>", "_INBOX_envoy._log_move_else.>", "envoy.log_stores.v2.>"}, nil},
		{true, []string{">"}, []string{answers, toTheService, requests}},
		{true, []string{"_INBOX_envoy.>"}, []string{"_INBOX_envoy._log_move.>", "_INBOX_envoy._log_stores.>"}},
		{false, []string{answers, "envoy.log_stores.v2.>"}, nil},
		{false, []string{">"}, []string{requests}},
	} {
		require.NoError(t, with(r.subscribes, r.allow, r.deny).Validate(), "%v without %v", r.allow, r.deny)
	}
}

func TestValidateAcceptsACallout(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		a    func() core.Authorization
	}{
		{"today's users beside the callout", withCallout},
		{"private projects with the service user alone", privateOnly},
		{"private projects with the service user in a queue group", func() core.Authorization {
			a := privateOnly()
			a.Users[0].Subscribe.Allow = []string{"$SYS.REQ.USER.AUTH auth-service"}
			return a
		}},
		{"private projects with the service user's replies narrowed", func() core.Authorization {
			a := privateOnly()
			a.Users[0].Publish = &core.Rules{Allow: []string{"$SYS._INBOX.*.*"}, Deny: []string{"$SYS._INBOX.x.>"}}
			return a
		}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, r.a().Validate())
		})
	}
}

func smallOrderAccount(t *testing.T) string {
	t.Helper()
	key, err := nkeys.Encode(nkeys.PrefixByteAccount, make([]byte, 32))
	require.NoError(t, err)
	require.False(t, nkeys.IsValidPublicAccountKey(string(key)), "nkeys takes the small-order account key")
	return string(key)
}
