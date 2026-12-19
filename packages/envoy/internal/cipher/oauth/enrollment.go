package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"authelia.com/provider/oauth2/token/jose"
	"authelia.com/provider/oauth2/token/jwt"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock"
)

// A session in a box holds the key its launcher enrolled through the person's machine login and
// nothing of the person's own, and the enrollment already holds the session's name for that person
// (enroll.Service.Create). So the box proves the key (oauthwire.SubjectTokenTypeEnrollment) and is
// answered the token that machine login's own trade would answer for the person, under the
// enrollment's session, bound to the key, ending with the enrollment and by its lease.

// Enrollment is the enrollment an enrollment trade's assertion names, as the broker's enrollment
// service reads it (ExchangeConfig.Enrollments).
type Enrollment struct {
	// ID is the enrollment's id, in its canonical spelling.
	ID string
	// Thumbprint is the RFC 7638 thumbprint of the key the enrollment is pinned to.
	Thumbprint string
	// Session is the session name the enrollment names, "" for none.
	Session string
	// Operator is the person the enrollment's session name is held under
	// (exchange.PersonPrincipal), "" for an enrollment whose name no person holds: a machine's own
	// session and a pod's.
	Operator string
	// Credential is the id of the launcher credential that made the enrollment.
	Credential string
	// LeaseExpires is when the enrollment's lease ends.
	LeaseExpires time.Time
}

// ErrEnrollmentNotLive is the Enrollments error (wrapped or not) for an id no live enrollment has:
// none was made, it was revoked, or its lease has run out. Any other error from it is a 500
// server_error.
var ErrEnrollmentNotLive = errors.New("the enrollment is unknown, revoked or past its lease")

// Enrollments is the broker's enrollment service as an enrollment trade reads it
// (ExchangeConfig.Enrollments, enroll.Service.TradedEnrollments).
type Enrollments interface {
	// Enrollment reads the enrollment id names, in the transaction ctx carries when it carries
	// one, and takes no lock.
	Enrollment(ctx context.Context, id string) (Enrollment, error)
	// Hold takes the enrollment's row for share in the exchange's transaction ctx carries, until
	// that transaction ends, and answers the end of its lease. The exchange holds it after it has
	// claimed the session's name and stored the token, the order an enrollment's Create takes
	// them in (the credential, the name, then enrollments), so the two cannot deadlock; and an end
	// of the enrollment, whose write of revoked_at takes the row and then deactivates its tokens
	// (migration 0064's trigger), either commits first and Hold answers ErrEnrollmentNotLive, or
	// waits for the token's commit and ends it.
	Hold(ctx context.Context, id string) (time.Time, error)
}

// enrollmentAssertionLifetime is the longest an enrollment assertion lives from its iat to its exp.
// A box signs a new one for each trade, good for a minute, so this bounds how long one copied off
// the wire could be spent, which its jti already makes once.
const enrollmentAssertionLifetime = 5 * time.Minute

// enrollmentTypeHandler verifies an enrollment trade's assertion and decides the trade, in place of
// the library's handler of a JWT subject token (rfc8693.CustomJWTTypeHandler), which offers no
// clock skew on iat, gives a key function no access to the jwk header, and answers every failure
// to record a jti as a replay. The exchange registers the type as a plain one
// (rfc8693.DefaultTokenType), which no library handler reads, and composes this one before the
// actor-token check, which refuses a request whose subject token no handler recorded.
type enrollmentTypeHandler struct {
	enrollments Enrollments
	storage     rfc8693.Storage
	// skew is BROKER_PROOF_SKEW_SECONDS, the skew every broker proof is held to: an assertion's iat
	// may be that far ahead of the broker's clock, and its exp that far behind.
	skew  time.Duration
	clock clock.Clock
}

// enrollmentTypeFactory composes the enrollment trade's handler on the provider's store.
func (c ExchangeConfig) enrollmentTypeFactory(skew time.Duration) compose.Factory {
	return func(_ oauth2.Configurator, storage, _ any) any {
		store, _ := storage.(rfc8693.Storage)
		return &enrollmentTypeHandler{enrollments: c.Enrollments, storage: store, skew: skew, clock: c.lifetimeClock()}
	}
}

func (h *enrollmentTypeHandler) CanSkipClientAuth(context.Context, oauth2.AccessRequester) bool {
	return false
}

func (h *enrollmentTypeHandler) CanHandleTokenEndpointRequest(_ context.Context, request oauth2.AccessRequester) bool {
	return request.GetGrantTypes().ExactOne(string(oauth2.GrantTypeTokenExchange)) &&
		request.GetRequestForm().Get(FormSubjectTokenType) == oauthwire.SubjectTokenTypeEnrollment
}

// HandleTokenEndpointRequest records the verified assertion's claims as the subject token and
// decides the trade (Store.GetSubjectForTokenExchange, decide), as the library's JWT handler does.
func (h *enrollmentTypeHandler) HandleTokenEndpointRequest(ctx context.Context, request oauth2.AccessRequester) error {
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		return oauth2.ErrServerError.WithDebugf("the exchange ran on a %T session", request.GetSession())
	}
	claims, err := h.verify(ctx, request.GetRequestForm().Get("subject_token"))
	if err != nil {
		return err
	}
	session.SetSubjectToken(claims)
	subject, err := h.storage.GetSubjectForTokenExchange(ctx, request, claims)
	if err != nil {
		return err
	}
	session.SetSubject(subject)
	return nil
}

func (h *enrollmentTypeHandler) PopulateTokenEndpointResponse(context.Context, oauth2.AccessRequester, oauth2.AccessResponder) error {
	return nil
}

// verify holds raw, an enrollment assertion, to its shape, its signature by the key it embeds, its
// times (iat, exp and an nbf it may carry) within skew of the broker's clock, the live enrollment
// it names, whose pinned key must be the embedded one, and a jti never presented before, which it
// then spends. It answers the assertion's claims. Each refusal says what to fix and repeats
// nothing of the assertion: invalid_request for an assertion of the wrong shape, time or jti,
// invalid_grant for one naming no live enrollment or signed by another key, since the broker's
// record refuses it, and server_error for a jti the broker could not record.
func (h *enrollmentTypeHandler) verify(ctx context.Context, raw string) (map[string]any, error) {
	key, thumbprint, parsed, err := embeddedKey(raw)
	if err != nil {
		return nil, err
	}
	payload, err := parsed.Verify(key)
	if err != nil {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's signature does not verify with the key its jwk header carries.").WithWrap(err).WithDebugError(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion is a compact JWS signed with ES256 by the enrolled P-256 key.").WithWrap(err).WithDebugError(err)
	}
	sub, _ := claims["sub"].(string)
	iss, _ := claims["iss"].(string)
	if canonical, err := uuid.Parse(sub); err != nil || canonical.String() != sub || iss != sub {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion names its enrollment's id, spelled as the broker issued it, as both iss and sub.")
	}
	issued, issuedOK := unixSecondsOf(claims["iat"])
	expires, expiresOK := unixSecondsOf(claims["exp"])
	if !issuedOK || !expiresOK || expires < issued || expires-issued > int64(enrollmentAssertionLifetime/time.Second) {
		return nil, oauth2.ErrInvalidRequest.WithHintf("An enrollment assertion carries iat and exp, and lives at most %d seconds from one to the other.",
			int(enrollmentAssertionLifetime/time.Second))
	}
	now, skew := h.clock.Now().Unix(), int64(h.skew/time.Second)
	if issued > now+skew {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's iat is later than the broker's clock by more than BROKER_PROOF_SKEW_SECONDS: check the box's clock.")
	}
	if expires <= now-skew {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion has expired by the broker's clock. A box signs a new one for each trade: check the box's clock.")
	}
	if claim, present := claims["nbf"]; present {
		notBefore, ok := unixSecondsOf(claim)
		if !ok {
			return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's nbf, where it carries one, is a time in seconds since the epoch.")
		}
		if notBefore > now+skew {
			return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's nbf is later than the broker's clock by more than BROKER_PROOF_SKEW_SECONDS: check the box's clock.")
		}
	}
	jti, _ := claims["jti"].(string)
	if jti == "" {
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion carries a jti, which the broker takes once.")
	}
	enrollment, err := readEnrollment(ctx, h.enrollments, sub)
	if err != nil {
		return nil, err
	}
	if thumbprint != enrollment.Thumbprint {
		return nil, oauth2.ErrInvalidGrant.WithHint("The subject token is signed with a key other than the one its enrollment was made with. A box signs its assertion with the key in its key directory, the one its launcher enrolled.")
	}
	switch err := h.storage.SetTokenExchangeCustomJWT(ctx, jti, time.Unix(expires+skew, 0)); {
	case errors.Is(err, oauthstore.ErrSubjectTokenReplayed):
		return nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's jti has been presented before. A box signs a new assertion for each trade.").WithWrap(err).WithDebugError(err)
	case err != nil:
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return claims, nil
}

// unixSecondsOf is a numeric claim decoded from JSON as whole seconds, ok false for an absent claim,
// one of another type, and one no int64 holds.
func unixSecondsOf(claim any) (int64, bool) {
	seconds, ok := claim.(float64)
	if !ok || math.IsNaN(seconds) || seconds < math.MinInt64 || seconds >= math.MaxInt64 {
		return 0, false
	}
	return int64(seconds), true
}

// embeddedKey parses raw, an enrollment assertion: a JWS in the compact serialization alone, of
// ES256, whose protected header is typ oauthwire.EnrollmentAssertionType and embeds a P-256 public
// key as its jwk (the parse itself refuses an embedded private key). It answers that key, its RFC
// 7638 thumbprint, the spelling a DPoP proof's key is bound by, and the parsed JWS, whose
// signature it has not checked.
func embeddedKey(raw string) (*ecdsa.PublicKey, string, *jose.JSONWebSignature, error) {
	parsed, err := jose.ParseSignedCompact(raw, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return nil, "", nil, oauth2.ErrInvalidRequest.WithHint("An enrollment assertion is a compact JWS signed with ES256 by the enrolled P-256 key.")
	}
	header := parsed.Signatures[0].Protected
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != oauthwire.EnrollmentAssertionType {
		return nil, "", nil, oauth2.ErrInvalidRequest.WithHintf("An enrollment assertion carries the header typ '%s'.", oauthwire.EnrollmentAssertionType)
	}
	refused := oauth2.ErrInvalidRequest.WithHint("An enrollment assertion carries the enrolled key's public P-256 JWK in its jwk header.")
	jwk := header.JSONWebKey
	if jwk == nil {
		return nil, "", nil, refused
	}
	key, ok := jwk.Key.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, "", nil, refused
	}
	thumbprint, err := jwt.ThumbprintJWK(jwk)
	if err != nil {
		return nil, "", nil, refused.WithWrap(err).WithDebugError(err)
	}
	return key, thumbprint, parsed, nil
}

// readEnrollment reads the enrollment id names through enrollments, answering one that is not live
// invalid_grant naming the cure and any other failure server_error.
func readEnrollment(ctx context.Context, enrollments Enrollments, id string) (Enrollment, error) {
	enrollment, err := enrollments.Enrollment(ctx, id)
	switch {
	case errors.Is(err, ErrEnrollmentNotLive):
		return Enrollment{}, enrollmentNotLive(err)
	case err != nil:
		return Enrollment{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return enrollment, nil
}

// enrollmentNotLive is the refusal of an enrollment trade whose enrollment is unknown, revoked or
// past its lease.
func enrollmentNotLive(err error) error {
	return oauth2.ErrInvalidGrant.WithHint("The enrollment the subject token names is unknown, revoked or past its lease, so its key trades nothing. The box's launcher enrols it again, which writes the new enrollment id beside its key.").WithWrap(err).WithDebugError(err)
}

// enrollmentBound holds an enrollment trade to the key and the endpoint its assertion names, once
// the library has verified the request's DPoP proof, which no handler can read before: the proof
// is signed with the key the assertion embeds, so the token is bound to the enrolled key, and the
// assertion's one audience is the URL the proof names in htu, exactly, so an assertion is spent at
// the endpoint it was signed for.
func enrollmentBound(r *http.Request, request oauth2.AccessRequester, session *oauthstore.ExchangeSession) error {
	_, thumbprint, _, err := embeddedKey(request.GetRequestForm().Get("subject_token"))
	if err != nil {
		return err
	}
	if thumbprint != session.GetDPoPJWKThumbprint() {
		return oauth2.ErrInvalidRequest.WithHint("The DPoP proof is signed with a key other than the enrolled key the subject token proves: an enrollment trade signs both with the enrolled key, and its token is bound to it.")
	}
	target, err := proofTarget(r)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if audience, ok := soleAudience(session.GetSubjectToken()["aud"]); !ok || audience != target {
		return oauth2.ErrInvalidRequest.WithHint("An enrollment assertion's aud is the token endpoint's URL exactly as the request's DPoP proof spells it in htu, and nothing beside it.")
	}
	return nil
}

// proofTarget is the htu of the DPoP proof on r, which the library has already verified against
// the request. The header is read again here, as proofKey reads its key, because the library
// publishes the parsed proof only inside its own request handling.
func proofTarget(r *http.Request) (string, error) {
	proof, err := jose.ParseSigned(r.Header.Get("DPoP"), subjectTokenAlgorithms)
	if err != nil {
		return "", fmt.Errorf("oauth: re-read the request's DPoP proof: %w", err)
	}
	var claims struct {
		Target string `json:"htu"`
	}
	if err := json.Unmarshal(proof.UnsafePayloadWithoutVerification(), &claims); err != nil {
		return "", fmt.Errorf("oauth: read the request's DPoP proof's htu: %w", err)
	}
	return claims.Target, nil
}

// soleAudience is the one audience an aud claim decoded from JSON names: the string itself, or the
// one entry of an array of one (RFC 7519 Section 4.1.3 allows either).
func soleAudience(claim any) (string, bool) {
	switch audience := claim.(type) {
	case string:
		return audience, true
	case []any:
		if len(audience) == 1 {
			text, ok := audience[0].(string)
			return text, ok
		}
	}
	return "", false
}

// tradedEnrollment is the enrollment an enrollment trade's assertion names, read again for the
// decision, since a revoke may have committed since the assertion's check: one whose session name
// a person holds, and the session the trade names held to the enrollment's. The refusal of
// another session quotes only the name the trade sent, since a client prints no text it did not
// send; the enrollment's own session is in its debug text alone.
func (p *Provider) tradedEnrollment(ctx context.Context, subjectToken map[string]any, name string) (Enrollment, error) {
	id, _ := subjectToken["sub"].(string)
	enrollment, err := readEnrollment(ctx, p.exchange.Enrollments, id)
	if err != nil {
		return Enrollment{}, err
	}
	switch {
	case enrollment.Operator == "":
		return Enrollment{}, oauth2.ErrInvalidRequest.WithHint("The enrollment the subject token names holds its session's name for no person, and this trade is a person's box's: a machine trades its own Google identity token, and a pod its service-account token.")
	case enrollment.Session == "":
		return Enrollment{}, oauth2.ErrInvalidGrant.WithHint("The enrollment the subject token names names no session, so its token would write under none. The box's launcher enrols it under the session's name.")
	case name != "" && name != enrollment.Session && !exchange.ValidSession(name):
		return Enrollment{}, oauth2.ErrInvalidGrant.WithHintf("The trade names a session of %d bytes, which is no session name. Trade under the enrollment's session, or name none.",
			len(name)).WithDebugf("the enrollment names the session %q", enrollment.Session)
	case name != "" && name != enrollment.Session:
		return Enrollment{}, oauth2.ErrInvalidGrant.WithHintf("The trade names the session '%s', and the enrollment its subject token names was made for another session. Trade under the enrollment's session, or name none.",
			name).WithDebugf("the enrollment names the session %q", enrollment.Session)
	}
	return enrollment, nil
}

// liveEnrollment reads the enrollment an enrollment trade's assertion names once more, in the
// exchange's transaction and taking no lock, and refuses one revoked since the decision or whose
// lease has run out by the exchange's clock. It holds the token to that enrollment
// (oauthstore.ExchangeSession.Enrollment), whose end deactivates the token, and to the lease this
// read answers (AccessNotAfter), which a renewal since the decision may have moved. It records the
// machine login behind the token as that login's own trade does (approverAccount).
func (p *Provider) liveEnrollment(ctx context.Context, session *oauthstore.ExchangeSession) error {
	id, _ := session.GetSubjectToken()["sub"].(string)
	enrollment, err := readEnrollment(ctx, p.exchange.Enrollments, id)
	if err != nil {
		return err
	}
	if !enrollment.LeaseExpires.After(p.exchange.lifetimeClock().Now()) {
		return enrollmentNotLive(ErrEnrollmentNotLive)
	}
	session.Enrollment, session.AccessNotAfter = enrollment.ID, enrollment.LeaseExpires
	return p.approverAccount(ctx, session, enrollment.Credential)
}

// enrollmentHeld holds the enrollment an enrollment trade's token is held to until the exchange's
// transaction ends (Enrollments.Hold), after the token is stored and its session's name claimed,
// and refuses the trade invalid_grant when the enrollment has ended since, or its lease now ends
// before the token would, so no token commits active for an enrollment that has ended.
func (p *Provider) enrollmentHeld(ctx context.Context, session *oauthstore.ExchangeSession) error {
	lease, err := p.exchange.Enrollments.Hold(ctx, session.Enrollment)
	switch {
	case errors.Is(err, ErrEnrollmentNotLive):
		return enrollmentNotLive(err)
	case err != nil:
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	case lease.Before(session.GetExpiresAt(oauth2.AccessToken)):
		return enrollmentNotLive(ErrEnrollmentNotLive)
	}
	return nil
}
