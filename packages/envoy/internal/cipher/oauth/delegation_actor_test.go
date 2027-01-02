package oauth

import (
	"reflect"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

var delegationDaemonClaims = oauthwire.Claims{Session: oauthwire.LegionDaemonSessionPrefix + "ACME", Person: "ada@example.com",
	ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"ACME"}}

const delegationDaemonSubject = "account:example-daemon"

func delegationDaemonSession(service any) *oauthstore.ExchangeSession {
	session := oauthstore.NewExchangeSession()
	session.Subject = delegationDaemonSubject
	session.SetClaims(delegationDaemonClaims)
	if service != nil {
		session.Extra[oauthwire.ClaimService] = service
	}
	return session
}

func TestARestoredActorTokenWithAMalformedClaimIsNoActor(t *testing.T) {
	t.Parallel()
	libraryMap := func(session *oauthstore.ExchangeSession) map[string]any {
		actor := session.AccessTokenClaimsMap()
		actor["client_id"] = oauthwire.ExchangeClientID
		actor["scope"] = oauth2.Arguments{oauthwire.ScopeLegionStatus}
		return actor
	}

	restored := delegationDaemonSession(nil)
	token, read := restoredActorToken(restored, libraryMap(restored))
	if !read || token.subject != delegationDaemonSubject || token.clientID != oauthwire.ExchangeClientID ||
		!token.scopes.ExactOne(oauthwire.ScopeLegionStatus) || !reflect.DeepEqual(token.claims, delegationDaemonClaims) {
		t.Fatalf("restoredActorToken of a daemon token = %+v, %t; want the daemon's claims, subject, client and scope", token, read)
	}

	malformed := delegationDaemonSession(float64(7))
	if token, read := restoredActorToken(malformed, libraryMap(malformed)); read {
		t.Errorf("restoredActorToken of a token whose service claim is a number = %+v, read; want no actor", token)
	}
}

func TestAnIntrospectedActorTokenWithAMalformedClaimIsNoActor(t *testing.T) {
	t.Parallel()
	introspected := func(session *oauthstore.ExchangeSession) *oauth2.AccessRequest {
		return &oauth2.AccessRequest{Request: oauth2.Request{Client: &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID},
			GrantedScope: oauth2.Arguments{oauthwire.ScopeLegionStatus}, Session: session}}
	}

	token, read := delegationActorTokenOf(introspected(delegationDaemonSession(nil)))
	if !read || token.subject != delegationDaemonSubject || token.clientID != oauthwire.ExchangeClientID ||
		!token.scopes.ExactOne(oauthwire.ScopeLegionStatus) || !reflect.DeepEqual(token.claims, delegationDaemonClaims) {
		t.Fatalf("delegationActorTokenOf of a daemon token = %+v, %t; want the daemon's claims, subject, client and scope", token, read)
	}

	if token, read := delegationActorTokenOf(introspected(delegationDaemonSession(float64(7)))); read {
		t.Errorf("delegationActorTokenOf of a token whose service claim is a number = %+v, read; want no actor", token)
	}
}
