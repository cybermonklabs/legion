package oauth

import (
	"reflect"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// delegationDaemonClaims are claims of a daemon token's shape, and delegationDaemonSubject its
// subject.
var delegationDaemonClaims = oauthwire.Claims{Session: oauthwire.LegionDaemonSessionPrefix + "ACME", Person: "ada@example.com",
	ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"ACME"}}

const delegationDaemonSubject = "account:example-daemon"

// delegationDaemonSession is a session holding the daemon token's claims, with its service claim
// replaced by service when service is not nil.
func delegationDaemonSession(service any) *oauthstore.ExchangeSession {
	session := oauthstore.NewExchangeSession()
	session.Subject = delegationDaemonSubject
	session.SetClaims(delegationDaemonClaims)
	if service != nil {
		session.Extra[oauthwire.ClaimService] = service
	}
	return session
}

// TestARestoredActorTokenWithAMalformedClaimIsNoActor: restoredActorToken, with which the
// registered-session handler reads the actor token the library restored into the trade's own
// session, reads its claims through the one claims reader. A daemon token's claims read back whole,
// its client and scopes taken from the claims map the library builds of it; the same token with its
// service claim stored as a number reads as no actor rather than as a token with no service.
//
// Control: ignore the claims reader's error in restoredActorToken; the malformed token reads as one
// with no service, and the second case fails.
func TestARestoredActorTokenWithAMalformedClaimIsNoActor(t *testing.T) {
	t.Parallel()
	// The library's own map of the restored session (rfc8693's AccessTokenTypeHandler.validate):
	// the session's claims map, its client and its granted scopes; its aud, which nothing here
	// reads, is left out.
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

// TestAnIntrospectedActorTokenWithAMalformedClaimIsNoActor: delegationActorTokenOf, with which the
// delegation grant and its refusal line read the introspected actor token, reads its claims through
// the one claims reader. A daemon token's claims read back whole, with its client and granted
// scopes; the same token with its service claim stored as a number reads as no actor.
//
// Control: ignore the claims reader's error in delegationActorTokenOf; the malformed token reads as
// one with no service, and the second case fails.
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
