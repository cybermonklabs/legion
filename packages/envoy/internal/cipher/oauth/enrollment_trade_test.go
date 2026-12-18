package oauth_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABoxTradesItsEnrollmentKeyForItsSessionsTokenAsItsPerson is the trade: a box the person's
// machine login enrolled for a session presents an assertion signed with the enrolled key, with a
// DPoP proof of the same key, and is answered the token of that session, acting as the person,
// bound to that key, with the name held by the person's principal and no launcher credential
// minted. It is answered with the session named and with none, and with launcher_credential=false
// and with the parameter absent.
//
// Control: decide answering the enrollment's trade with any principal but the person's fails the
// holder check (and, with the binding the enrollment made, the trade itself); a person read from
// anywhere but the enrollment's credential fails the person check; a credential time read from
// anywhere but the machine login's row, the mint's own moment among them, fails the time check,
// since that login was made a day before.
func TestABoxTradesItsEnrollmentKeyForItsSessionsTokenAsItsPerson(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	box := newKey(t)
	login := f.launcherCredential(t, person)
	made := f.credentialMade(t, login.ID.String())
	enrollment := f.enrol(t, login, box, boxSession)
	credentials := f.count(t, "launcher_credentials")

	for _, c := range []struct {
		name string
		form func() url.Values
	}{
		{"naming its session, declining a launcher credential", func() url.Values {
			return enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession)
		}},
		{"naming no session and no launcher credential", func() url.Values {
			form := exchangeForm(f.assertion(t, box, box, enrollment, nil), oauthwire.SubjectTokenTypeEnrollment, "")
			form.Del(oauthwire.FormSession)
			return form
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := f.exchange(t, c.form(), box)
			token := accessTokenOf(t, status, body)
			if body["token_type"] != "DPoP" || body["credential_id"] != nil {
				t.Errorf("the trade answered token_type %v and credential_id %v, want a DPoP token and no credential", body["token_type"], body["credential_id"])
			}
			answer := f.introspected(t, token)
			for _, field := range []struct {
				name      string
				got, want any
			}{
				{"active", answer.Active, true},
				{"session", answer.Session, boxSession},
				{"person", answer.Person, person},
				{"service", answer.Service, ""},
				{"machine", answer.Machine, ""},
				{"project_scope", answer.ProjectScope, oauthwire.ProjectScopePerson},
				{"projects", len(answer.Projects), 0},
				{"scope", answer.Scope, ""},
				{"client_id", answer.ClientID, oauthwire.ExchangeClientID},
				{"jkt", answer.Thumbprint, thumbprint(t, box)},
			} {
				if field.got != field.want {
					t.Errorf("introspection answered %s %v, want %v", field.name, field.got, field.want)
				}
			}
			// The machine login's own creation time, as its token's trade records it
			// (approverAccount): the credential behind the token is that login.
			if answer.CredentialCreatedAt != made {
				t.Errorf("the token answers its credential was made at %d, want %d, when the machine login was made", answer.CredentialCreatedAt, made)
			}
		})
	}
	if holder := f.holderOf(t, boxSession); holder != "person:ada@example.com" {
		t.Errorf("the session name is held by %q, want the person's principal, person:ada@example.com", holder)
	}
	if now := f.count(t, "launcher_credentials"); now != credentials {
		t.Errorf("the trades left %d launcher credentials, want the %d there were: an enrollment trade mints none", now, credentials)
	}
}

// TestAnEnrollmentTradeNamesTheEnrollmentsPersonAndSessionAlone: the token names the person the
// enrollment's credential acts for and the session the enrollment names, whatever the trade asks:
// another person's enrolled box is answered as that person, and a trade naming another session,
// even one the same person holds, is refused quoting the name it asked for and not the
// enrollment's.
//
// Control: decide taking FormSession over the enrollment's session mints the second subtest a
// token for the other session.
func TestAnEnrollmentTradeNamesTheEnrollmentsPersonAndSessionAlone(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	adaBox, otherAdaBox, strangerBox := newKey(t), newKey(t), newKey(t)
	ada := f.launcherCredential(t, person)
	adas := f.enrol(t, ada, adaBox, boxSession)
	f.enrol(t, ada, otherAdaBox, otherBoxSession)
	strangers := f.enrol(t, f.launcherCredential(t, otherPerson), strangerBox, strangerSession)

	t.Run("another person's box is that person", func(t *testing.T) {
		answer := f.introspected(t, f.exchanged(t, enrollmentForm(f.assertion(t, strangerBox, strangerBox, strangers, nil), strangerSession), strangerBox))
		if answer.Person != otherPerson || answer.Session != strangerSession {
			t.Errorf("the trade introspects as person %q session %q, want %q %q", answer.Person, answer.Session, otherPerson, strangerSession)
		}
		if holder := f.holderOf(t, strangerSession); holder != "person:mallory@example.com" {
			t.Errorf("the session name is held by %q, want person:mallory@example.com", holder)
		}
	})
	t.Run("another session is refused", func(t *testing.T) {
		for _, session := range []string{otherBoxSession, strangerSession, "unheld-session"} {
			status, body := f.exchange(t, enrollmentForm(f.assertion(t, adaBox, adaBox, adas, nil), session), adaBox)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The trade names the session '"+session+"', and the enrollment its subject token names was made for another session.")
			if description, _ := body["error_description"].(string); strings.Contains(description, boxSession) {
				t.Errorf("the refusal reads %q, which quotes the enrollment's own session %s, a name the trade never sent", description, boxSession)
			}
		}
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, adaBox, adaBox, adas, nil), "no such*name"), adaBox)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The trade names a session of 12 bytes, which is no session name.")
	})
}

// TestAnEnrollmentTradeIsRefusedForAKeyNoLiveEnrollmentHolds: an assertion naming an enrollment
// nobody made, one revoked, and one whose lease has run out are refused invalid_grant, and none
// mints a token. TestABoxTradesItsEnrollmentKeyForItsSessionsTokenAsItsPerson is the control: the
// same assertion of a live enrollment trades.
//
// Control: the enrollment read taking a revoked row, or one past its lease, as live mints the
// second or third row a token.
func TestAnEnrollmentTradeIsRefusedForAKeyNoLiveEnrollmentHolds(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	ada := f.launcherCredential(t, person)
	for _, c := range []struct {
		name  string
		spoil string
	}{
		{"an enrollment nobody made", ""},
		{"a revoked enrollment", `update enrollments set revoked_at = now() where id = $1`},
		{"an enrollment past its lease", `update enrollments set lease_expires_at = now() - interval '1 second' where id = $1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			box := newKey(t)
			enrollment := uuid.NewString()
			if c.spoil != "" {
				enrollment = f.enrol(t, ada, box, "box-"+uuid.NewString())
				if _, err := f.pool.Exec(context.Background(), c.spoil, enrollment); err != nil {
					t.Fatalf("spoil the enrollment: %v", err)
				}
			}
			rows := f.tokenRows(t)
			status, body := f.exchange(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), ""), box)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names is unknown, revoked or past its lease")
			if now := f.tokenRows(t); now != rows {
				t.Errorf("the refused trade left %d token rows, want %d", now, rows)
			}
		})
	}
}

// TestAnEnrollmentTradeTakesTheEnrolledKeyAlone: the assertion must be signed by the key the
// enrollment pins, and so must the trade's DPoP proof, and an assertion trades once. An assertion
// of another key naming the enrollment, an assertion naming the enrolled key's JWK but signed by
// another, a DPoP proof of another key, and a second presentation of one assertion are each
// refused; the first presentation is the control.
//
// Control: the verifier returning the header's key without comparing its thumbprint to the
// enrollment's mints the first row a token; exchangeGrant skipping the DPoP key's comparison mints
// the third a token bound to the stranger's key.
func TestAnEnrollmentTradeTakesTheEnrolledKeyAlone(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	box, stranger := newKey(t), newKey(t)
	enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)

	t.Run("an assertion of another key", func(t *testing.T) {
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, stranger, stranger, enrollment, nil), boxSession), stranger)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The subject token is signed with a key other than the one its enrollment was made with")
	})
	t.Run("the enrolled key's JWK signed by another key", func(t *testing.T) {
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, stranger, box, enrollment, nil), boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "An enrollment assertion's signature does not verify with the key its jwk header carries.")
	})
	t.Run("a DPoP proof of another key", func(t *testing.T) {
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), stranger)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The DPoP proof is signed with a key other than the enrolled key the subject token proves")
	})
	t.Run("an assertion presented twice", func(t *testing.T) {
		assertion := f.assertion(t, box, box, enrollment, nil)
		f.exchanged(t, enrollmentForm(assertion, boxSession), box)
		status, body := f.exchange(t, enrollmentForm(assertion, boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "An enrollment assertion's jti has been presented before.")
	})
}

// TestAnEnrollmentAssertionIsHeldToItsShape: each part of the assertion's shape is refused
// invalid_request when it is wrong, and the forms the shape allows are taken: its serialization,
// the compact one alone; its typ and its algorithm; its jwk, which must be a P-256 public key; its
// iss and sub, which must both be the enrollment's id as the broker spells it; its audience, one
// string or an array of one; its iat and exp, at most five minutes apart and within
// BROKER_PROOF_SKEW_SECONDS (thirty seconds here) of the broker's clock; an nbf, which it may leave
// out, a number no later than that skew ahead; and its jti.
//
// Control: dropping any one check of enrollmentTypeHandler.verify, embeddedKey or enrollmentBound
// mints its row a token, since every row is otherwise the control's assertion; holding iat or nbf
// to no skew refuses "an iat ten seconds ahead" or "an nbf ten seconds ahead".
func TestAnEnrollmentAssertionIsHeldToItsShape(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(c *oauth.Config) { c.ProofSkew = 30 * time.Second })
	box := newKey(t)
	enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	private, err := json.Marshal(jose.JSONWebKey{Key: box})
	if err != nil {
		t.Fatal(err)
	}
	at := func(ahead time.Duration) func(_, claims map[string]any) {
		return func(_, claims map[string]any) {
			issued := time.Now().Add(ahead).Unix()
			claims["iat"], claims["exp"] = issued, issued+60
		}
	}
	const (
		shape    = "An enrollment assertion is a compact JWS signed with ES256 by the enrolled P-256 key."
		jwk      = "An enrollment assertion carries the enrolled key's public P-256 JWK in its jwk header."
		subject  = "An enrollment assertion names its enrollment's id, spelled as the broker issued it, as both iss and sub."
		lifetime = "An enrollment assertion carries iat and exp, and lives at most 300 seconds from one to the other."
		audience = "An enrollment assertion's aud is the token endpoint's URL exactly as the request's DPoP proof spells it in htu, and nothing beside it."
		once     = "An enrollment assertion carries a jti, which the broker takes once."
	)
	for _, c := range []struct {
		name   string
		signer crypto.Signer
		spoil  func(header, claims map[string]any)
		saying string // "" for an assertion the trade takes
	}{
		{name: "the control"},
		{name: "an audience of an array of one", spoil: func(_, claims map[string]any) { claims["aud"] = []string{f.url + "/token"} }},
		{name: "an iat ten seconds ahead", spoil: at(10 * time.Second)},
		{name: "another typ", spoil: func(header, _ map[string]any) { header["typ"] = "JWT" }, saying: "An enrollment assertion carries the header typ 'enrollment+jwt'."},
		{name: "ES384 by a P-384 key", signer: p384, spoil: func(header, _ map[string]any) { header["alg"] = "ES384" }, saying: shape},
		{name: "alg none", spoil: func(header, _ map[string]any) { header["alg"] = "none" }, saying: shape},
		{name: "alg HS256", spoil: func(header, _ map[string]any) { header["alg"] = "HS256" }, saying: shape},
		{name: "ES256 by a P-384 key", signer: p384, saying: jwk},
		{name: "no jwk", spoil: func(header, _ map[string]any) { delete(header, "jwk") }, saying: jwk},
		{name: "a jwk with its private part", spoil: func(header, _ map[string]any) { header["jwk"] = json.RawMessage(private) }, saying: shape},
		{name: "an iss that is not its sub", spoil: func(_, claims map[string]any) { claims["iss"] = uuid.NewString() }, saying: subject},
		{name: "no sub", spoil: func(_, claims map[string]any) { delete(claims, "sub") }, saying: subject},
		{name: "an empty iss and sub", spoil: func(_, claims map[string]any) { claims["iss"], claims["sub"] = "", "" }, saying: subject},
		{name: "the enrollment's id spelled as a URN", spoil: func(_, claims map[string]any) {
			claims["iss"], claims["sub"] = "urn:uuid:"+enrollment, "urn:uuid:"+enrollment
		}, saying: subject},
		{name: "another audience", spoil: func(_, claims map[string]any) { claims["aud"] = "https://broker.example/v1/oauth/token" }, saying: audience},
		{name: "two audiences", spoil: func(_, claims map[string]any) {
			claims["aud"] = []string{f.url + "/token", "https://elsewhere.example"}
		}, saying: audience},
		{name: "an empty audience", spoil: func(_, claims map[string]any) { claims["aud"] = "" }, saying: audience},
		{name: "no audience", spoil: func(_, claims map[string]any) { delete(claims, "aud") }, saying: audience},
		{name: "a lifetime of five minutes and a second", spoil: func(_, claims map[string]any) { claims["exp"] = claims["iat"].(int64) + 301 }, saying: lifetime},
		{name: "no iat", spoil: func(_, claims map[string]any) { delete(claims, "iat") }, saying: lifetime},
		{name: "no exp", spoil: func(_, claims map[string]any) { delete(claims, "exp") }, saying: lifetime},
		{name: "an iat ninety seconds ahead", spoil: at(90 * time.Second), saying: "An enrollment assertion's iat is later than the broker's clock by more than BROKER_PROOF_SKEW_SECONDS: check the box's clock."},
		{name: "an expired assertion", spoil: at(-2 * time.Minute), saying: "An enrollment assertion has expired by the broker's clock. A box signs a new one for each trade: check the box's clock."},
		{name: "no jti", spoil: func(_, claims map[string]any) { delete(claims, "jti") }, saying: once},
		{name: "an empty jti", spoil: func(_, claims map[string]any) { claims["jti"] = "" }, saying: once},
		{name: "an nbf ten seconds past", spoil: func(_, claims map[string]any) { claims["nbf"] = time.Now().Add(-10 * time.Second).Unix() }},
		{name: "an nbf ten seconds ahead", spoil: func(_, claims map[string]any) { claims["nbf"] = time.Now().Add(10 * time.Second).Unix() }},
		{name: "an nbf ninety seconds ahead", spoil: func(_, claims map[string]any) { claims["nbf"] = time.Now().Add(90 * time.Second).Unix() },
			saying: "An enrollment assertion's nbf is later than the broker's clock by more than BROKER_PROOF_SKEW_SECONDS: check the box's clock."},
		{name: "an nbf that is no number", spoil: func(_, claims map[string]any) { claims["nbf"] = "soon" },
			saying: "An enrollment assertion's nbf, where it carries one, is a time in seconds since the epoch."},
	} {
		t.Run(c.name, func(t *testing.T) {
			signer := c.signer
			if signer == nil {
				signer = box
			}
			status, body := f.exchange(t, enrollmentForm(f.assertion(t, signer, signer, enrollment, c.spoil), boxSession), box)
			if c.saying == "" {
				accessTokenOf(t, status, body)
				return
			}
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", c.saying)
		})
	}
	// The same assertion in the JWS JSON Serialization (RFC 7515 Section 7.2.2), whose protected
	// header, payload and signature are the compact one's, is no compact JWS.
	t.Run("the JSON serialization", func(t *testing.T) {
		protected, rest, _ := strings.Cut(f.assertion(t, box, box, enrollment, nil), ".")
		payload, signature, _ := strings.Cut(rest, ".")
		serialized, err := json.Marshal(map[string]string{"protected": protected, "payload": payload, "signature": signature})
		if err != nil {
			t.Fatal(err)
		}
		status, body := f.exchange(t, enrollmentForm(string(serialized), boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", shape)
	})
}

// TestAMachineCannotTakeTheSessionNameAnEnrolledBoxHolds: once the person's enrolled box holds its
// session name, the machine's own Google identity, a principal of its own, is refused that name
// with the claim's own refusal, while it still trades under a name of its own (the control).
//
// Control: claimSession binding the name to whoever asks last mints the machine's trade under the
// box's session a token.
func TestAMachineCannotTakeTheSessionNameAnEnrolledBoxHolds(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	box := newKey(t)
	enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
	f.exchanged(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)

	machine := func(session string) url.Values {
		form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
		form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
		return form
	}
	f.exchanged(t, machine("example-machine"), newKey(t))
	status, body := f.exchange(t, machine(boxSession), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The session name '"+boxSession+"' belongs to another identity")
	if holder := f.holderOf(t, boxSession); holder != "person:ada@example.com" {
		t.Errorf("the session name is held by %q after the machine's trade, want person:ada@example.com still", holder)
	}
}

// TestAnEnrollmentTradeIsAPersonsBoxsAlone: an enrollment whose session name no person holds, a
// machine's own session and a pod's, is refused invalid_request, saying the trade is a person's
// box's, and a person's enrollment that names no session is refused invalid_grant, since its token
// would have no session to write under.
//
// Control: decide reading the trade's own session where the enrollment names none mints the
// last row a token for "asked-session"; TradedEnrollments answering the operator of a pod's
// enrollment mints the second a token as the person.
func TestAnEnrollmentTradeIsAPersonsBoxsAlone(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	machineBox, podBox, sessionlessBox := newKey(t), newKey(t), newKey(t)
	machines := f.enrolledRow(t, f.launcherCredential(t, ""), "session", machineBox, "example-machine-session")
	pods := f.enrolledRow(t, f.launcherCredential(t, person), "pod", podBox, "example-pod-session")
	sessionless := f.enrol(t, f.launcherCredential(t, person), sessionlessBox, "")
	const nobody = "The enrollment the subject token names holds its session's name for no person, and this trade is a person's box's"

	status, body := f.exchange(t, enrollmentForm(f.assertion(t, machineBox, machineBox, machines, nil), "example-machine-session"), machineBox)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", nobody)
	status, body = f.exchange(t, enrollmentForm(f.assertion(t, podBox, podBox, pods, nil), "example-pod-session"), podBox)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", nobody)
	status, body = f.exchange(t, enrollmentForm(f.assertion(t, sessionlessBox, sessionlessBox, sessionless, nil), "asked-session"), sessionlessBox)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names names no session")
}

// TestAnEnrollmentTradesTokenEndsByItsLease: a token minted for an enrollment whose lease ends
// before the broker's access lifetime would expires at the lease's end, in the answer, the
// introspection and the stored row alike, and so does a read token, whose row is the narrowed
// table's.
//
// Control: dropping the lease bound (ExchangeSession.AccessNotAfter) expires the token fifteen
// minutes from now, past the lease's two.
func TestAnEnrollmentTradesTokenEndsByItsLease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, scope string
		row         func(t *testing.T, f *signInFixture, token string, box *ecdsa.PrivateKey) time.Time
	}{
		{"a token", "", func(t *testing.T, f *signInFixture, token string, _ *ecdsa.PrivateKey) time.Time {
			return f.storedExpiry(t, token)
		}},
		{"a read token", oauthwire.ScopeRead, func(t *testing.T, f *signInFixture, _ string, box *ecdsa.PrivateKey) time.Time {
			var row time.Time
			if err := f.pool.QueryRow(context.Background(), `select expires_at from oauth_narrowed_access_tokens where jwk_thumbprint = $1`, thumbprint(t, box)).Scan(&row); err != nil {
				t.Fatalf("read the read token's row: %v", err)
			}
			return row
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newEnrollmentFixture(t, func(*oauth.Config) {})
			box := newKey(t)
			enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
			var lease time.Time
			if err := f.pool.QueryRow(context.Background(), `update enrollments set lease_expires_at = now() + interval '2 minutes' where id = $1 returning lease_expires_at`, enrollment).Scan(&lease); err != nil {
				t.Fatalf("shorten the lease: %v", err)
			}
			form := enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession)
			if c.scope != "" {
				form.Set("scope", c.scope)
			}
			status, body := f.exchange(t, form, box)
			token := accessTokenOf(t, status, body)
			if expiresIn, _ := body["expires_in"].(float64); expiresIn <= 0 || expiresIn > 120 {
				t.Errorf("the answer's expires_in is %v, want at most the lease's 120 seconds", body["expires_in"])
			}
			if answer := f.introspected(t, token); !answer.Active || answer.ExpiresAt > lease.Unix() {
				t.Errorf("the token introspects as %+v, want it live and expiring by the lease's end %d", answer, lease.Unix())
			}
			if stored := c.row(t, f, token, box); stored.After(lease) {
				t.Errorf("the token's row expires at %s, after the lease's end %s", stored, lease)
			}
		})
	}
}

// TestAnEnrollmentTradesTokenEndsByTheLeaseItsTransactionReads: the lease that bounds the token is
// the one the exchange's transaction reads, not the decision's: a lease shortened between the two
// bounds the token by its new end, and a lease that ends between them, by this statement's clock
// rather than the transaction's start, refuses the trade and stores no token.
//
// Control: taking the lease from the decision's read mints the first row a token of the hour's
// lifetime; reading the lease against now(), the transaction's start, mints the second a token born
// expired.
func TestAnEnrollmentTradesTokenEndsByTheLeaseItsTransactionReads(t *testing.T) {
	t.Parallel()
	t.Run("a lease shortened since the decision", func(t *testing.T) {
		t.Parallel()
		var enrollment string
		var lease atomic.Int64
		f := newEnrollmentFixtureActing(t, true, func(f *signInFixture) {
			var end time.Time
			if err := f.pool.QueryRow(context.Background(), `update enrollments set lease_expires_at = now() + interval '90 seconds' where id = $1 returning lease_expires_at`, enrollment).Scan(&end); err != nil {
				t.Errorf("shorten the lease: %v", err)
			}
			lease.Store(end.Unix())
		})
		box := newKey(t)
		enrollment = f.enrol(t, f.launcherCredential(t, person), box, boxSession)
		token := f.exchanged(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)
		if answer := f.introspected(t, token); lease.Load() == 0 || answer.ExpiresAt > lease.Load() {
			t.Errorf("the token introspects as expiring at %d, want by the lease's new end %d", answer.ExpiresAt, lease.Load())
		}
	})
	t.Run("a lease ended since the decision", func(t *testing.T) {
		t.Parallel()
		var enrollment string
		f := newEnrollmentFixtureActing(t, true, func(f *signInFixture) {
			if _, err := f.pool.Exec(context.Background(), `update enrollments set lease_expires_at = clock_timestamp() where id = $1`, enrollment); err != nil {
				t.Errorf("end the lease: %v", err)
			}
		})
		box := newKey(t)
		enrollment = f.enrol(t, f.launcherCredential(t, person), box, boxSession)
		rows := f.tokenRows(t)
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names is unknown, revoked or past its lease")
		if now := f.tokenRows(t); now != rows {
			t.Errorf("the refused trade left %d token rows, want %d", now, rows)
		}
	})
}

// TestAnEnrollmentTradesTokenEndsWithItsEnrollment: a token traded for an enrollment, a read token
// among them, ends when the enrollment does, to this release's reader and to the reader of the
// release before migration 0064 alike (notLive): revoked after the trade, revoked with the machine
// login that made it, or revoked by any statement the release before writes, since migration
// 0064's trigger on enrollments.revoked_at ends the tokens whoever writes it. Revoked between the
// decision and the trade's commit, before the transaction's read of it or after, the trade is
// refused and stores no token. A machine login that is only past its expiry ends no session it
// enrolled, so neither does it end the token, nor does a write of the enrollment that leaves it
// unrevoked; both readers answer such a token live, which is also what shows the older reader can
// answer live at all.
//
// Control: dropping the trigger fails every revoke row on the older reader; the trigger firing on
// any write of revoked_at fails the row that leaves it null; the exchange committing without
// holding the enrollment after its name claim (enrollmentHeld) mints "revoked after the
// transaction's read" an active token.
func TestAnEnrollmentTradesTokenEndsWithItsEnrollment(t *testing.T) {
	t.Parallel()
	service := func(f *signInFixture) *enroll.Service {
		return &enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}
	}
	trade := func(t *testing.T, f *signInFixture) (login enroll.Credential, enrollment string, tokens map[string]string) {
		t.Helper()
		box := newKey(t)
		login = f.launcherCredential(t, person)
		enrollment = f.enrol(t, login, box, boxSession)
		read := enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession)
		read.Set("scope", oauthwire.ScopeRead)
		return login, enrollment, map[string]string{
			"the token":      f.exchanged(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box),
			"the read token": f.exchanged(t, read, box),
		}
	}
	t.Run("the enrollment revoked after the trade", func(t *testing.T) {
		t.Parallel()
		f := newEnrollmentFixture(t, func(*oauth.Config) {})
		login, enrollment, tokens := trade(t, f)
		if err := service(f).Revoke(context.Background(), login, enrollment, "launcher:"+login.ID.String()); err != nil {
			t.Fatalf("revoke the enrollment: %v", err)
		}
		for what, token := range tokens {
			f.notLive(t, what, token)
		}
	})
	t.Run("the machine login revoked after the trade", func(t *testing.T) {
		t.Parallel()
		f := newEnrollmentFixture(t, func(*oauth.Config) {})
		login, _, tokens := trade(t, f)
		if err := service(f).RevokeCredential(context.Background(), login.ID.String(), person, "human:"+person); err != nil {
			t.Fatalf("revoke the machine login: %v", err)
		}
		for what, token := range tokens {
			f.notLive(t, what, token)
		}
	})
	// The statements the release before migration 0064 revokes an enrollment with (its
	// endEnrollment's and handOver's, character for character, beside the plain form), which write
	// the row alone and know no token: a release rolled back to, or one still serving through a
	// rolling update, ends the enrollment's tokens by them all the same.
	for _, revoke := range []string{
		`update enrollments set revoked_at = now() where id = $1`,
		`update enrollments set revoked_at=coalesce(revoked_at, now()), dormant_since=null where id=$1`,
		`update enrollments set revoked_at=now(), dormant_since=now() where id=$1`,
	} {
		t.Run("the enrollment revoked by the release before: "+revoke, func(t *testing.T) {
			t.Parallel()
			f := newEnrollmentFixture(t, func(*oauth.Config) {})
			_, enrollment, tokens := trade(t, f)
			if _, err := f.pool.Exec(context.Background(), revoke, enrollment); err != nil {
				t.Fatalf("revoke the enrollment: %v", err)
			}
			for what, token := range tokens {
				f.notLive(t, what, token)
			}
		})
	}
	// Writes to the enrollment that end nothing: a renewal's longer lease, and an update that names
	// revoked_at and leaves it null.
	for _, write := range []string{
		`update enrollments set lease_expires_at = now() + interval '2 hours' where id = $1`,
		`update enrollments set revoked_at = revoked_at, dormant_since = null where id = $1`,
	} {
		t.Run("the enrollment written without ending it: "+write, func(t *testing.T) {
			t.Parallel()
			f := newEnrollmentFixture(t, func(*oauth.Config) {})
			_, enrollment, tokens := trade(t, f)
			if _, err := f.pool.Exec(context.Background(), write, enrollment); err != nil {
				t.Fatalf("write the enrollment: %v", err)
			}
			for what, token := range tokens {
				if answer, err := f.provider.Introspect(context.Background(), token); err != nil || !answer.Active {
					t.Errorf("Introspect of %s = %+v, %v, want it live", what, answer, err)
				}
				if !f.olderReplicaLive(t, token) {
					t.Errorf("%s reads not live to the release before migration 0064, want it live", what)
				}
			}
		})
	}
	t.Run("the machine login past its expiry", func(t *testing.T) {
		t.Parallel()
		f := newEnrollmentFixture(t, func(*oauth.Config) {})
		login, _, tokens := trade(t, f)
		if _, err := f.pool.Exec(context.Background(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, login.ID); err != nil {
			t.Fatalf("expire the machine login: %v", err)
		}
		for what, token := range tokens {
			if answer, err := f.provider.Introspect(context.Background(), token); err != nil || !answer.Active {
				t.Errorf("Introspect of %s = %+v, %v, want it live: an expired login ends no session it enrolled", what, answer, err)
			}
			if !f.olderReplicaLive(t, token) {
				t.Errorf("%s reads not live to the release before migration 0064, want it live", what)
			}
		}
	})
	t.Run("the enrollment revoked between the decision and the transaction's read", func(t *testing.T) {
		t.Parallel()
		var login enroll.Credential
		var enrollment string
		f := newEnrollmentFixtureActing(t, true, func(f *signInFixture) {
			if err := service(f).Revoke(context.Background(), login, enrollment, "launcher:"+login.ID.String()); err != nil {
				t.Errorf("revoke the enrollment: %v", err)
			}
		})
		box := newKey(t)
		login = f.launcherCredential(t, person)
		enrollment = f.enrol(t, login, box, boxSession)
		rows := f.tokenRows(t)
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names is unknown, revoked or past its lease")
		if now := f.tokenRows(t); now != rows {
			t.Errorf("the refused trade left %d token rows, want %d", now, rows)
		}
	})
	t.Run("the enrollment revoked after the transaction's read", func(t *testing.T) {
		t.Parallel()
		var login enroll.Credential
		var enrollment string
		f := newEnrollmentFixtureActing(t, false, func(f *signInFixture) {
			if err := service(f).Revoke(context.Background(), login, enrollment, "launcher:"+login.ID.String()); err != nil {
				t.Errorf("revoke the enrollment: %v", err)
			}
		})
		box := newKey(t)
		login = f.launcherCredential(t, person)
		enrollment = f.enrol(t, login, box, boxSession)
		rows := f.tokenRows(t)
		status, body := f.exchange(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names is unknown, revoked or past its lease")
		if now := f.tokenRows(t); now != rows {
			t.Errorf("the refused trade left %d token rows, want %d", now, rows)
		}
	})
}

// TestAMachineLoginsRevokeCountsTheTokensItsEnrollmentsTraded: a revoke of a machine login that
// reports how many live access tokens it ended (enroll.Service.RevokePersonSubject, which ends the
// replaced account's machine logins, answers tokens_ended) counts the tokens its enrollments'
// keys traded for, the token and the read token alike, beside its own, since revoking the login
// ends them with its enrollments. The login itself minted none here, so the count is the trade's
// two alone.
//
// Control: endCredential counting the credential's own tokens alone answers 0.
func TestAMachineLoginsRevokeCountsTheTokensItsEnrollmentsTraded(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	box := newKey(t)
	login := f.launcherCredential(t, person)
	enrollment := f.enrol(t, login, box, boxSession)
	read := enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession)
	read.Set("scope", oauthwire.ScopeRead)
	tokens := []string{f.exchanged(t, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box), f.exchanged(t, read, box)}

	service := &enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}
	revoked, err := service.RevokePersonSubject(context.Background(), person, "https://accounts.google.com", "109replaced", "109holder", 1)
	if err != nil {
		t.Fatalf("revoke the replaced account: %v", err)
	}
	if revoked.MachineLogins != 1 || revoked.Tokens != 2 {
		t.Errorf("the revoke ended %d machine logins and answered %d tokens ended, want the one login and the two tokens its enrollment's key traded for",
			revoked.MachineLogins, revoked.Tokens)
	}
	for _, token := range tokens {
		f.notLive(t, "a token the revoked login's enrollment traded for", token)
	}
}

// TestAnEnrollmentTradeAndItsEnrollmentsEndWaitOnEachOther: an exchange holds the enrollment's row
// from after its name claim to its commit (enrollmentHeld), and an end of the enrollment takes the
// same row before it deactivates the enrollment's tokens, so the two run one after the other,
// whichever takes the row first, and neither deadlocks the other. An end arriving while the
// exchange holds the row waits for its commit and then deactivates the token it committed; an
// exchange arriving while an end holds the row waits for that end's commit and is then refused,
// storing no token. In each row the later side is seen waiting on a lock before the earlier one is
// let go, so the order is the one the row names, and neither side answers an error.
//
// Control: enrollmentHeld taking no lock fails both rows' waits: the end never waits for the
// exchange, nor the exchange for the end. Holding the row with no trigger deactivating its tokens
// leaves the first row's token active to the older reader.
func TestAnEnrollmentTradeAndItsEnrollmentsEndWaitOnEachOther(t *testing.T) {
	t.Parallel()
	t.Run("an end arriving while the exchange holds the enrollment", func(t *testing.T) {
		t.Parallel()
		held, release := make(chan struct{}), make(chan struct{})
		var released sync.Once
		f := newEnrollmentFixtureHooked(t, func(*signInFixture) enrollmentHooks {
			return enrollmentHooks{hold: func(hold func() (time.Time, error)) (time.Time, error) {
				lease, err := hold()
				close(held)
				<-release
				return lease, err
			}}
		})
		// After the fixture, so it runs before the fixture's own cleanup, whose server waits for
		// the exchange this lets go.
		t.Cleanup(func() { released.Do(func() { close(release) }) })
		box := newKey(t)
		login := f.launcherCredential(t, person)
		enrollment := f.enrol(t, login, box, boxSession)
		form, proof := enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), dpopProof(t, box, f.url+"/token")
		exchanged := make(chan tokenAnswer, 1)
		go func() { exchanged <- postToken(f.url+"/token", form, proof) }()
		testwait.Receive(t, "the exchange to hold the enrollment", held)

		revoked := make(chan error, 1)
		go func() {
			service := &enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}
			revoked <- service.Revoke(context.Background(), login, enrollment, "launcher:"+login.ID.String())
		}()
		waitForAWait(t, f.pool, "%for update of e%", func() bool { return len(revoked) > 0 })
		released.Do(func() { close(release) })

		answer := testwait.Receive(t, "the exchange's answer", exchanged)
		if answer.err != nil {
			t.Fatalf("the exchange: %v", answer.err)
		}
		token := accessTokenOf(t, answer.status, answer.body)
		if err := testwait.Receive(t, "the revoke, once the exchange committed", revoked); err != nil {
			t.Fatalf("the revoke: %v", err)
		}
		f.notLive(t, "the token the exchange committed while the revoke waited", token)
	})
	t.Run("an exchange arriving while an end holds the enrollment", func(t *testing.T) {
		t.Parallel()
		f := newEnrollmentFixture(t, func(*oauth.Config) {})
		ctx := context.Background()
		box := newKey(t)
		login := f.launcherCredential(t, person)
		enrollment := f.enrol(t, login, box, boxSession)
		rows := f.tokenRows(t)
		// The end of the machine login in a transaction of the test's own, which ends its
		// enrollments as every revoke of the login does (endCredential), and holds their rows.
		ending, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer ending.Rollback(ctx)
		if err := enroll.RevokeReusedCredential(ctx, ending, login.ID.String()); err != nil {
			t.Fatalf("end the machine login: %v", err)
		}
		form, proof := enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), dpopProof(t, box, f.url+"/token")
		exchanged := make(chan tokenAnswer, 1)
		go func() { exchanged <- postToken(f.url+"/token", form, proof) }()
		waitForBlocked(t, f.pool, ending.Conn().PgConn().PID(), "%for share%")
		if err := ending.Commit(ctx); err != nil {
			t.Fatalf("commit the end: %v", err)
		}

		answer := testwait.Receive(t, "the exchange's answer", exchanged)
		if answer.err != nil {
			t.Fatalf("the exchange: %v", answer.err)
		}
		refusedSaying(t, answer.status, answer.body, http.StatusBadRequest, "invalid_grant", "The enrollment the subject token names is unknown, revoked or past its lease")
		if now := f.tokenRows(t); now != rows {
			t.Errorf("the refused trade left %d token rows, want %d", now, rows)
		}
	})
}

// TestASubjectTokenWhoseJTITheBrokerCannotRecordIsAServerError: a single-use subject token, a
// workflow run's and a box's enrollment assertion alike, whose jti the broker fails to record is
// answered 500 server_error, not the replay the library writes for every failure of that write;
// once the record works, a token presented twice is refused invalid_request as a replay, and the
// first presentation is the control.
//
// Control: SetTokenExchangeCustomJWT leaving its failure out of the request's ReplayRecord answers
// the workflow run's first row 400 invalid_request, saying its jti was used.
func TestASubjectTokenWhoseJTITheBrokerCannotRecordIsAServerError(t *testing.T) {
	t.Parallel()
	unrecorded := func(t *testing.T, f *exchangeFixture, form url.Values, key *ecdsa.PrivateKey) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), `alter table oauth_exchange_jtis rename to oauth_exchange_jtis_away`); err != nil {
			t.Fatalf("take the jti table away: %v", err)
		}
		status, body := f.exchange(t, form, key)
		if _, err := f.pool.Exec(context.Background(), `alter table oauth_exchange_jtis_away rename to oauth_exchange_jtis`); err != nil {
			t.Fatalf("put the jti table back: %v", err)
		}
		if status != http.StatusInternalServerError || body["error"] != "server_error" {
			t.Errorf("a trade whose jti could not be recorded = %d %v, want 500 server_error", status, body)
		}
	}
	replayed := func(t *testing.T, f *exchangeFixture, form url.Values, key *ecdsa.PrivateKey, saying string) {
		t.Helper()
		f.exchanged(t, form, key)
		status, body := f.exchange(t, form, key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", saying)
	}
	t.Run("a workflow run's token", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(*oauth.Config) {})
		run := func() url.Values {
			return exchangeForm(f.workflowToken(t, "4242", nil), oauthwire.SubjectTokenTypeGitHub, "ci-release")
		}
		unrecorded(t, f, run(), newKey(t))
		replayed(t, f, run(), newKey(t), "Claim 'jti' from the token must be used only once.")
	})
	t.Run("a box's enrollment assertion", func(t *testing.T) {
		t.Parallel()
		f := newEnrollmentFixture(t, func(*oauth.Config) {})
		box := newKey(t)
		enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
		unrecorded(t, f.exchangeFixture, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box)
		replayed(t, f.exchangeFixture, enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), box, "An enrollment assertion's jti has been presented before.")
	})
}

// TestARestrictedMembersEnrollmentTradeIsNamedToItsOneProject: the box of a person Dispatch calls a
// restricted member trades as that person's machine login's own token would: for a token of the
// named scope listing the one project it asked for, living at most exchange.RestrictedLifetime
// however long the broker's access lifetime is; a trade asking for no project is refused naming the
// rule, and one asking for a project the person does not see is refused as a machine login's
// trade is.
//
// Control: projectAccess judging an enrollment's named token as an entry's
// (projectaccess.ListAllowed) refuses the last trade in an entry's words.
func TestARestrictedMembersEnrollmentTradeIsNamedToItsOneProject(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newEnrollmentFixture(t, func(c *oauth.Config) {
		c.Exchange.Projects = access
		c.AccessLifetime = time.Hour
	})
	box := newKey(t)
	enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
	trade := func(projects string) (int, map[string]any) {
		return f.exchange(t, withProjects(enrollmentForm(f.assertion(t, box, box, enrollment, nil), boxSession), projects), box)
	}

	status, body := trade(project)
	answer := f.introspected(t, accessTokenOf(t, status, body))
	if answer.Person != person || answer.Session != boxSession || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
		t.Errorf("the restricted member's trade introspects as %+v, want %s's session %s, project scope %s naming exactly [%s]",
			answer, person, boxSession, oauthwire.ProjectScopeNamed, project)
	}
	if got := expiresIn(t, body); got > exchange.RestrictedLifetime {
		t.Errorf("the trade's expires_in is %s, want at most %s", got, exchange.RestrictedLifetime)
	}
	status, body = trade("")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oneProjectRule)
	status, body = trade("SECRET")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
}

// TestAnEnrollmentReadTradeBindsTheEnrolledKey: a box's trade that asks for read and sends no
// DPoP-Holder proof, as a machine login's read trade may, is answered a narrowed token of the
// person's session bound to the enrolled key, holding read and person.
//
// Control: requiring a holder proof of an enrollment's read trade refuses it.
func TestAnEnrollmentReadTradeBindsTheEnrolledKey(t *testing.T) {
	t.Parallel()
	f := newEnrollmentFixture(t, func(*oauth.Config) {})
	box := newKey(t)
	enrollment := f.enrol(t, f.launcherCredential(t, person), box, boxSession)
	form := exchangeForm(f.assertion(t, box, box, enrollment, nil), oauthwire.SubjectTokenTypeEnrollment, boxSession)
	form.Set("scope", oauthwire.ScopeRead)
	answer := f.introspected(t, f.exchanged(t, form, box))
	if answer.Session != boxSession || answer.Person != person || answer.ProjectScope != oauthwire.ProjectScopeReadPerson ||
		answer.Scope != oauthwire.ScopeRead+" "+oauthwire.ScopePerson || answer.Thumbprint != thumbprint(t, box) {
		t.Errorf("the read trade introspects as %+v, want session %s, person %s, %s, scope %q and the box's key", answer, boxSession, person,
			oauthwire.ProjectScopeReadPerson, oauthwire.ScopeRead+" "+oauthwire.ScopePerson)
	}
}

// TestTheExchangeTakesAnEnrollmentWhereTheBrokerReadsEnrollments: a provider given the enrollment
// read names the enrollment's type among the types its metadata document lists, and its exchange
// client may present it; one given none lists it nowhere and refuses its trade.
//
// Control: registering the type whatever the configuration lists it on the second provider.
func TestTheExchangeTakesAnEnrollmentWhereTheBrokerReadsEnrollments(t *testing.T) {
	t.Parallel()
	with := newEnrollmentFixture(t, func(*oauth.Config) {})
	without := newExchangeFixture(t, func(*oauth.Config) {})
	if !slices.Contains(with.provider.SubjectTokenTypes(), oauthwire.SubjectTokenTypeEnrollment) {
		t.Errorf("SubjectTokenTypes = %v, want the enrollment's type", with.provider.SubjectTokenTypes())
	}
	if slices.Contains(without.provider.SubjectTokenTypes(), oauthwire.SubjectTokenTypeEnrollment) {
		t.Errorf("SubjectTokenTypes = %v on a provider that reads no enrollment, want no enrollment type", without.provider.SubjectTokenTypes())
	}
	box := newKey(t)
	status, body := without.exchange(t, exchangeForm(signCompact(t, box, map[string]any{"typ": "enrollment+jwt", "alg": "ES256"}, map[string]any{"sub": uuid.NewString()}),
		oauthwire.SubjectTokenTypeEnrollment, boxSession), box)
	if description, _ := body["error_description"].(string); status != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.Contains(description, oauthwire.SubjectTokenTypeEnrollment) {
		t.Errorf("an enrollment trade on a provider that reads no enrollment = %d %v, want invalid_request naming the type", status, body)
	}
}
