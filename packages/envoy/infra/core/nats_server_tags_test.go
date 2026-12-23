package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const privateProjectsTagLines = "# this hub is rendered with privateProjects: nats-server names this tag in each authorization request it sends the auth service\n" +
	`server_tags: ["envoy-private-projects"]` + "\n"

// TestAPrivateHubCarriesTheServerTag: with privateProjects the text ends with the server tag's two
// lines, after the ping lines (authorization-callout-private.golden), and CalloutLines ends with
// them, so a hub that rolls its servers on a change of the callout's lines rolls them when the tag
// comes or goes. Without privateProjects no line holds server_tags, and the text is what it was
// before the tag existed.
//
// Control: make calloutParts leave the two lines out; the golden row fails at the golden's last
// two lines.
func TestAPrivateHubCarriesTheServerTag(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.PrivateProjectsServerTag, "envoy-private-projects",
		"the golden spells the tag natsgrant names")

	private, err := privateOnly().Render(header)
	require.NoError(t, err)
	requireSameText(t, golden(t, "authorization-callout-private.golden"), private)
	require.True(t, strings.HasSuffix(private, calloutPingLines+privateProjectsTagLines), "%q", private)
	require.True(t, strings.HasSuffix(privateOnly().CalloutLines(), calloutPingLines+privateProjectsTagLines),
		"CalloutLines leaves out the server tag, so a roll keyed on it would not follow the tag: %q", privateOnly().CalloutLines())

	public := privateOnly()
	public.PrivateProjects = false
	for name, a := range map[string]core.Authorization{
		"the private hub's users without privateProjects": public,
		"a hub with a callout and its static users":       withCallout(),
		"a hub with no callout":                           hubShaped(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text, err := a.Render(header)
			require.NoError(t, err)
			require.NotContains(t, text, "server_tags", "a hub rendered without privateProjects carries the server tag")
			require.NotContains(t, a.CalloutLines(), "server_tags")
		})
	}
	withoutTag, err := public.Render(header)
	require.NoError(t, err)
	requireSameText(t, strings.TrimSuffix(private, privateProjectsTagLines), withoutTag)
}

// TestTheServerTagReachesTheAuthorizationRequest: nats-server v2.15.4, started in this process on
// the rendered text, copies the server tag into the authorization request it sends the auth
// service (server/auth_callout.go, claim.Server.Tags), so the auth service can read from the
// request alone whether the hub was rendered private. A stub auth service, the rendered service
// user, opens each sealed request and refuses the client.
//
// Control: the same server rendered without privateProjects; its requests carry no tag, and the
// row fails if it sees one.
func TestTheServerTagReachesTheAuthorizationRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		private bool
	}{
		{"rendered with privateProjects", true},
		{"rendered without privateProjects", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tags := authorizationRequestTags(t, row.private)
			if row.private {
				require.Equal(t, jwt.TagList{natsgrant.PrivateProjectsServerTag}, tags,
					"the authorization request of a hub rendered private does not carry the server tag")
				return
			}
			require.False(t, slices.Contains(tags, natsgrant.PrivateProjectsServerTag),
				"a hub rendered without privateProjects sent the server tag: %v", tags)
			require.Empty(t, tags)
		})
	}
}

func authorizationRequestTags(t *testing.T, private bool) jwt.TagList {
	t.Helper()
	serviceSeed, serviceKey := testnats.User(t)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuerKey, err := issuer.PublicKey()
	require.NoError(t, err)
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	curveKey, err := curve.PublicKey()
	require.NoError(t, err)
	a := core.Authorization{
		Users: []core.User{{
			Name:      "example-auth",
			NKey:      serviceKey,
			Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			HasSeed:   true,
		}},
		Callout:         &core.AuthCallout{Issuer: issuerKey, XKey: curveKey, ServiceUser: "example-auth"},
		PrivateProjects: private,
	}
	text, err := a.Render(header)
	require.NoError(t, err)
	configPath := filepath.Join(t.TempDir(), "nats-server.conf")
	require.NoError(t, os.WriteFile(configPath, []byte(text), 0o600))
	opts, err := natsserver.ProcessConfigFile(configPath)
	require.NoError(t, err)
	opts.NoSigs, opts.Host, opts.Port = true, "127.0.0.1", natsserver.RANDOM_PORT
	server, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go server.Start()
	t.Cleanup(server.Shutdown)
	require.True(t, server.ReadyForConnections(10*time.Second), "nats-server did not start")

	service, err := testnats.ConnectSeed(t, server.ClientURL(), serviceSeed)
	require.NoError(t, err, "the auth service's user, in auth_users, connects without a callout")
	t.Cleanup(service.Close)
	requests := make(chan *jwt.AuthorizationRequestClaims, 1)
	_, err = service.Subscribe("$SYS.REQ.USER.AUTH", refuseEachClient(curve, issuer, requests, t.Errorf))
	require.NoError(t, err)
	require.NoError(t, service.Flush())

	client, err := natsgo.Connect(server.ClientURL(), natsgo.Token("example-client-token"), natsgo.NoReconnect(), natsgo.Timeout(5*time.Second))
	if err == nil {
		client.Close()
	}
	require.Error(t, err, "the stub refuses every client")
	select {
	case claims := <-requests:
		return claims.Server.Tags
	case <-time.After(10 * time.Second):
		t.Fatal("the server sent the auth service no authorization request for the client")
		return nil
	}
}

func refuseEachClient(curve, issuer nkeys.KeyPair, requests chan<- *jwt.AuthorizationRequestClaims, report func(format string, args ...any)) natsgo.MsgHandler {
	return func(m *natsgo.Msg) {
		opened, err := curve.Open(m.Data, m.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			report("open the sealed authorization request: %v", err)
			return
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			report("decode the authorization request: %v", err)
			return
		}
		response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
		response.Audience = claims.Server.ID
		response.Error = "example: this stub admits no client"
		token, err := response.Encode(issuer)
		if err != nil {
			report("sign the refusal: %v", err)
			return
		}
		sealed, err := curve.Seal([]byte(token), claims.Server.XKey)
		if err != nil {
			report("seal the refusal: %v", err)
			return
		}
		if err := m.Respond(sealed); err != nil {
			report("answer the authorization request: %v", err)
			return
		}
		select {
		case requests <- claims:
		default:
		}
	}
}

// TestTheStubHandsOverTheClaimsOnlyAfterItsAnswer: refuseEachClient hands a request's claims to
// the test only after its answer is sent, so its last report comes before the test can read them.
// The row gives it a well-formed sealed request whose answer cannot be sent
// (unboundAuthorizationRequest): the stub reports that failure, and hands over nothing.
//
// Control: hand the claims over before m.Respond; the row fails with "the stub handed over the
// claims of a request it did not answer".
func TestTheStubHandsOverTheClaimsOnlyAfterItsAnswer(t *testing.T) {
	t.Parallel()
	curve, curveKey := newKeyPair(t, nkeys.CreateCurveKeys)
	issuer, issuerKey := newKeyPair(t, nkeys.CreateAccount)

	var reports []string
	requests := make(chan *jwt.AuthorizationRequestClaims, 1)
	refuseEachClient(curve, issuer, requests, func(format string, args ...any) {
		reports = append(reports, fmt.Sprintf(format, args...))
	})(unboundAuthorizationRequest(t, issuerKey, curveKey, ""))

	require.Equal(t, []string{"answer the authorization request: " + natsgo.ErrMsgNotBound.Error()}, reports,
		"the stub opened, decoded, signed and sealed the request, and reported only the answer it could not send")
	require.Empty(t, requests, "the stub handed over the claims of a request it did not answer")
}

func newKeyPair(t *testing.T, create func() (nkeys.KeyPair, error)) (nkeys.KeyPair, string) {
	t.Helper()
	pair, err := create()
	require.NoError(t, err)
	key, err := pair.PublicKey()
	require.NoError(t, err)
	return pair, key
}

func unboundAuthorizationRequest(t *testing.T, issuerKey, curveKey, token string) *natsgo.Msg {
	t.Helper()
	server, serverKey := newKeyPair(t, nkeys.CreateServer)
	serverCurve, serverCurveKey := newKeyPair(t, nkeys.CreateCurveKeys)
	_, userKey := newKeyPair(t, nkeys.CreateUser)
	request := jwt.NewAuthorizationRequestClaims(issuerKey)
	request.UserNkey = userKey
	request.Server = jwt.ServerID{ID: serverKey, XKey: serverCurveKey}
	request.ConnectOptions.Token = token
	encoded, err := request.Encode(server)
	require.NoError(t, err)
	sealed, err := serverCurve.Seal([]byte(encoded), curveKey)
	require.NoError(t, err)
	return &natsgo.Msg{
		Subject: "$SYS.REQ.USER.AUTH",
		Reply:   "$SYS._INBOX.example",
		Header:  natsgo.Header{"Nats-Server-Xkey": []string{serverCurveKey}},
		Data:    sealed,
	}
}
