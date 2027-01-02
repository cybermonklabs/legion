// packages/envoy/internal/cipher/proxy/azure.go
// The exchange way: an azure-login secret, whose federated token is no credential a service takes
// but an assertion that has to be exchanged at Microsoft's token endpoint for an access token.
//
// Two paths. The exchange: a token request whose client_assertion is the grant's placeholder is
// not sent on as it came - the broker puts the real federated token in the form, calls the
// endpoint itself, keeps the access token it is given for that grant and that scope, and
// answers the command Microsoft's own answer with a placeholder where the access token was.
// The swap: a later request carrying that placeholder is an ordinary header swap of the access
// token behind it (proxyrules.Decide and proxyrules.Rewrite, like every other pair), and a pod that
// holds no token for the slot does the exchange for itself from what the slot carries, as each
// pod mints the other types for itself.
//
// Both paths hold the exchange to the token authority's host and to the application and the
// tenant the name's own document names (azureBound), and build its form from fixed fields
// (azureExchange.form), since the federated token is the broker's own and not the name's:
// Entra takes it as the assertion of every application whose federated credential trusts the
// broker, so an exchange made as whatever application the command named would sell the grant
// of one name for a token of any of them, and one made at another host its kind binds would
// hand that host the token itself. Nor does the federated token leave the broker any other way:
// a request that is no token request and carries its placeholder in a header is refused before
// anything is sent (serveBound), since the header swap would put the token itself in it, whether
// it goes to the authority or to another host its kind binds, and whatever way its binding takes:
// an azure-login name's value is the federated token under any binding, and only the exchange
// way exchanges a command's token request.
//
// The exchange is the one place the proxy writes an answer of its own. It still reads no answer
// of any API service, which is what the design's rule is about: what it reads here is the
// answer to a call the broker itself made to a token endpoint, and every answer to a call of
// the command's own is streamed back untouched, uncompressed and unread.
package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/fold"
)

// The two bounds on what the broker reads of an exchange: a token request's form, which carries
// an assertion of a few kilobytes, and the endpoint's answer, which carries an access token of
// the same order. Neither is streamed, since the broker reads both whole.
const (
	maxTokenRequest = 1 << 20
	maxTokenAnswer  = 1 << 20
)

// azureExchange is one exchange at a token endpoint: where it is made, what it asks a token
// for, and which application it is made as. It is what an azure-access slot carries.
//
// An access slot - requests.SlotAzureAccessPrefix and what azureAccessSlot writes after it -
// names one access token the proxy exchanged a grant's federated token for. What follows the
// prefix is everything a broker pod needs to make that exchange for itself: this object as
// JSON, base64url with no padding.
//
//	{"endpoint":"https://login.microsoftonline.com/<tenant>/oauth2/v2.0/token",
//	 "scope":"https://management.azure.com/.default",
//	 "client_id":"<the application the federated token stands for>"}
//
// with "resource" beside them for an exchange at the v1 endpoint, which reads the resource a
// token is for where v2.0 reads a scope.
//
// All of them, because the pod that serves a request carrying this placeholder is not always
// the pod that minted it: a slot naming the scope alone would leave that pod with no endpoint
// to call - the endpoint is the tenant's own URL, which nothing else of the grant holds - one
// naming the endpoint alone with no scope to ask a token for, and one naming neither with no
// application to ask as. Nothing else of the exchange is in it: the grant type and the
// assertion type are the federated flow's own constants, and the assertion itself is the real
// federated token, which a pod reads from the broker and never from a slot.
//
// base64url with no padding because a slot travels as a database key, a map key and part of a
// log line: that alphabet has no "+", "/" or "=" to escape anywhere, and the same object always
// encodes to the same string - encoding/json writes a struct's fields in the struct's own order,
// and leaves out a resource no exchange at v2.0 has - so two pods that exchange one scope name
// one slot and share one placeholder.
type azureExchange struct {
	Endpoint string `json:"endpoint"`
	Scope    string `json:"scope"`
	ClientID string `json:"client_id"`
	Resource string `json:"resource,omitempty"`
}

// form is the whole form of the exchange x names, with federated as its assertion: the
// federated flow's two constants, the application, the scope and, at the v1 endpoint, the
// resource the exchange asks a token for, and the real federated token. It is built from these
// fields and from nothing a command wrote, so a field a command adds - a second client_id
// spelled in another case, a parameter this code does not know - never reaches the endpoint,
// and one exchange is the same form whichever pod makes it.
func (x azureExchange) form(federated string) url.Values {
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {x.ClientID},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {federated},
	}
	if x.Scope != "" {
		form.Set("scope", x.Scope)
	}
	if x.Resource != "" {
		form.Set("resource", x.Resource)
	}
	return form
}

// azureAccessSlot is the slot the access token of x lives under.
func azureAccessSlot(x azureExchange) string {
	// Four strings, so the marshal cannot fail.
	encoded, _ := json.Marshal(x)
	return requests.SlotAzureAccessPrefix + base64.RawURLEncoding.EncodeToString(encoded)
}

// azureExchangeOf reads a slot back into the exchange it names, and answers false for a slot
// that is no access slot and for one whose text this encoding did not write.
func azureExchangeOf(slot string) (azureExchange, bool) {
	encoded, ok := strings.CutPrefix(slot, requests.SlotAzureAccessPrefix)
	if !ok {
		return azureExchange{}, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return azureExchange{}, false
	}
	var x azureExchange
	if err := json.Unmarshal(decoded, &x); err != nil || x.Endpoint == "" || (x.Scope == "" && x.Resource == "") {
		return azureExchange{}, false
	}
	return x, true
}

// isAzureAccessSlot reports whether slot is one of the proxy's own, which the broker's read of
// a grant answers no value for: the value behind it is an access token this pod exchanged or
// will exchange.
func isAzureAccessSlot(slot string) bool {
	return strings.HasPrefix(slot, requests.SlotAzureAccessPrefix)
}

// isTokenRequest reports whether r is a request to a token endpoint. Microsoft's are
// /{tenant}/oauth2/v2.0/token and /{tenant}/oauth2/token, and the measured clients - az login
// --federated-token, and the azure-identity library through MSAL - POST a form to one of them.
func isTokenRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/oauth2/") && strings.HasSuffix(r.URL.Path, "/token")
}

// The two paths of a token endpoint after its tenant: Microsoft's v2.0 endpoint and its v1 one,
// the two isTokenRequest reads a request to.
const (
	tokenPathV2 = "/oauth2/v2.0/token"
	tokenPathV1 = "/oauth2/token"
)

// microsoftAuthority is the host of Microsoft's token authority, the one host the azure kind
// exchanges at unless Options.AzureAuthority names a stand-in.
const microsoftAuthority = "login.microsoftonline.com"

// azureBound refuses an exchange of name's federated token that is not made at the token
// authority, as the application and in the tenant name's own document names (app), before the
// broker puts its federated token in it. host is the host the exchange would be made at, ASCII
// lower-cased and with its port if it names one, and it must be authority itself
// (Server.azureAuthority): an azure-login name's kind binds other hosts too - the service an
// access token is spent at - and an exchange made at one of them would hand that host the
// federated token.
// clientIDs is every client_id the exchange's form carries: exactly one, since of two the
// endpoint and not this check would choose the one that counts. path is the token endpoint's
// path, which is where the tenant is, and it is read whole - "/", the tenant, then one of the
// two token paths - so no spelling of another tenant's endpoint, a dot segment or a second
// segment before the tenant, reads as this one's. scope is not bounded: one application asks
// for tokens of several resources, and what a token of it may do is Entra's to say.
//
// The ids compare exactly, as the document writes them: the session was released that
// document and signs in with the ids it holds. A spelling that differs, even in case alone, is
// refused rather than read as the same, which costs a client that respells them a refusal and
// never reads one application or tenant as another. The refusal names the name and the field
// and no value, the document's, the command's or the authority's.
func azureBound(name, authority string, app secrets.AzureLoginValue, host string, clientIDs []string, path string) error {
	if host != authority {
		return errors.New("refusing an exchange of " + name + "'s federated token whose host is not the token authority's")
	}
	if app.ClientID == "" || len(clientIDs) != 1 || clientIDs[0] != app.ClientID {
		return errors.New("refusing an exchange of " + name + "'s federated token whose client_id is not the application " + name + "'s secret names")
	}
	rest, ok := strings.CutPrefix(path, "/")
	if ok {
		rest, ok = strings.CutPrefix(rest, app.TenantID)
	}
	if app.TenantID == "" || !ok || (rest != tokenPathV2 && rest != tokenPathV1) {
		return errors.New("refusing an exchange of " + name + "'s federated token whose tenant, the token endpoint's path, is not the tenant " + name + "'s secret names")
	}
	return nil
}

// accessSlot is one access token a grant's entry of the value cache holds (grantValues.access):
// which name of the grant, and which exchange (the slot). Two grants of one secret hold two
// federated tokens and so two access tokens, each in its own grant's entry.
type accessSlot struct{ name, slot string }

// accessHeld is one such token and the exchange that fills it: two requests of one grant
// arriving together take the exchange in turn, and the second reads what the first was given
// rather than making a second call to the endpoint.
type accessHeld struct {
	exchange sync.Mutex

	// cache and owner are the value cache and the grant's entry the token is held in, whose place
	// in the cache's expiry index the token's expiry moves (keep), and key is the token's place in
	// the entry (grantValues.access). Both are nil for a token of one request alone, whose grant's
	// entry had left the cache when it asked (valueCache.accessFor).
	cache *valueCache
	owner *grantValues
	key   accessSlot
	// uses is how many requests use the token now (valueCache.accessFor, valueCache.releaseAccess),
	// read and written under valueCache.mu.
	uses int

	mu      sync.Mutex
	value   string
	expires time.Time // zero when the endpoint named no lifetime, which no clock then ends
	// gone is whether the token has left its entry: at its expiry, at a reread of its name, at the
	// first read of the grant's values under another policy version, or with the whole entry. keep
	// holds nothing in it after that, so an exchange that ran across the leaving answers its own
	// request with its token and holds it for no later one.
	gone bool
}

// held is the token when it may still be used: within mintAgainBefore of its expiry it may not,
// for the reason a minted value may not - a call the proxy carries can run for minutes, and a
// token that lapses in the middle of one fails the call rather than being retried.
func (h *accessHeld) held(now time.Time) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.value == "" {
		return "", false
	}
	if nearExpiry(h.expires, now) {
		return "", false
	}
	return h.value, true
}

// keep holds the token one exchange got, unless the token has left its entry, and moves the
// grant's entry in the cache's expiry index to the token's expiry where that comes first, so the
// token leaves at it.
func (h *accessHeld) keep(value string, expires time.Time) {
	h.mu.Lock()
	gone := h.gone
	if !gone {
		h.value, h.expires = value, expires
	}
	h.mu.Unlock()
	if !gone && h.owner != nil {
		h.cache.reindex(h.owner)
	}
}

// expiry is when the token stops working, zero for no lifetime.
func (h *accessHeld) expiry() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.expires
}

// empty reports whether the token holds no value: no exchange has kept one in it, or it has left
// its entry.
func (h *accessHeld) empty() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.value == ""
}

// clear empties a token that has left its entry.
func (h *accessHeld) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.value, h.expires, h.gone = "", time.Time{}, true
}

// tokenRequestForm reads the form of one token request, bounded by maxTokenRequest, or answers the
// refusal's status, code and words, status being 0 only without one. serveBound reads it before
// it reads the grant's values again (valuesAfterBody), so the exchange is made with the federated
// token of a read after the form, which the command holds open for as long as it likes.
func tokenRequestForm(r *http.Request) (form url.Values, status int, code, why string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTokenRequest))
	if err != nil {
		return nil, http.StatusBadRequest, codeTokenRequest, "reading this token request's form: " + err.Error()
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	form, err = url.ParseQuery(string(body))
	if err != nil {
		return nil, http.StatusBadRequest, codeTokenRequest, "this token request's body is no application/x-www-form-urlencoded form"
	}
	return form, 0, "", ""
}

// exchangeToken makes the exchange that one token request of an azure name asks for, form being
// its form (tokenRequestForm), with the real federated token secret releases, keeps the access
// token, and answers the document the command is given: the endpoint's own answer with a
// placeholder in place of that token. For a request it refuses, it answers the refusal's status,
// code and words instead, and status is 0 only without one. Nothing of this request reaches the
// endpoint as the command wrote it - the form is the exchange's own (azureExchange.form), taking
// only the scope and the resource from the command's - and nothing of it reaches the endpoint at
// all unless it is made at the token authority and as secret.Azure, the application and tenant the
// name's document names.
func (s *Server) exchangeToken(info connInfo, r *http.Request, chosen pair, secret requests.AirlockSecret, form url.Values) (document []byte, status int, code, why string, unsentErr error) {
	placeholder := info.grant.Names[chosen.name].Slots[requests.SlotAzureFederated]
	if placeholder == "" || form.Get("client_assertion") != placeholder {
		// Refused rather than forwarded: an assertion that is not this grant's placeholder is
		// a credential the command holds of its own, and the airlock carries no such thing.
		return nil, http.StatusForbidden, codeTokenAssertion, "refusing a token request whose client_assertion is not this grant's placeholder", nil
	}
	// The host as this connection reached it: the CONNECT target, which the decision has
	// already tied to its kind's hosts, the TLS name and the Host header, lower-cased and
	// with the port a bound connection is opened on left off.
	host := fold.ASCII(hostHeaderOf(info.target))
	if err := azureBound(chosen.name, s.azureAuthority, secret.Azure, host, form["client_id"], r.URL.Path); err != nil {
		return nil, http.StatusForbidden, codeTokenApplication, err.Error(), nil
	}
	x := azureExchange{
		// The token authority's endpoint, which azureBound has held this connection's host to.
		Endpoint: "https://" + s.azureAuthority + r.URL.Path,
		Scope:    form.Get("scope"),
		ClientID: secret.Azure.ClientID, // the one client_id the form carries, azureBound says
	}
	if strings.HasSuffix(r.URL.Path, tokenPathV1) {
		// The v1 endpoint reads the resource a token is for, where v2.0 reads a scope.
		x.Resource = form.Get("resource")
	}
	// The entry the token is kept in, taken before the exchange: a reread of the name, or the
	// grant's entry leaving, while the exchange runs takes it out, and keep then holds nothing of
	// a token the federated token's old version bought. An exchange that keeps no token leaves it
	// empty, and the end of this request's use takes it out again (releaseAccess).
	slot := azureAccessSlot(x)
	held := s.values.accessFor(info.grant.GrantID, chosen.name, slot)
	defer s.values.releaseAccess(held)
	status, answer, err := s.exchangeAt(r.Context(), x.Endpoint, x.form(secret.Slots[requests.SlotAzureFederated]), info.decided.policy)
	if errors.Is(err, errUnsent) {
		return nil, 0, "", "", err
	}
	if err != nil {
		return nil, http.StatusBadGateway, codeExchangeFailed, "the exchange of this grant's federated token could not be made at " + x.Endpoint + ": " + err.Error(), nil
	}
	if status != http.StatusOK {
		// The endpoint's own status, with the broker's own words: the endpoint's answer to a
		// refused exchange names the tenant and the application, and none of it is read out.
		return nil, status, codeExchangeRefused, "the token endpoint refused the exchange of this grant's federated token", nil
	}
	fields, err := azureAnswerOf(answer)
	if err != nil {
		return nil, http.StatusBadGateway, codeExchangeFailed, "the token endpoint's answer to this exchange " + err.Error(), nil
	}
	token, expires := accessTokenOf(fields, s.clock.Now())
	s.logExchanged(info, chosen.name, slot, secret.Type, token)
	// A read of this grant like any other, so it answers by the one rule (grantRefusal): a
	// grant that ended while the exchange ran is the read's own answer, and a read that did
	// not happen says nothing of the store it went to, which for Postgres would be the
	// database's user, its name and its address. It takes a bound of its own from here
	// (grantReads), not the one serveBound took for the request's reads: it comes after the
	// exchange, which takes as long as the token endpoint does, so that bound could have run
	// out already and failed a read that never stalled.
	reads, endReads := s.grantReads(r.Context())
	defer endReads()
	minted, err := s.grants.AirlockAccessPlaceholder(reads, info.grant.GrantID, info.grant.EnrollmentID, chosen.name, slot)
	if err != nil {
		status, code, why := s.grantRefusal(reads, "azure access placeholder", err)
		return nil, status, code, why, nil
	}
	if err := s.stillHolds(r.Context(), info.decided.policy); err != nil {
		status, code, why := s.grantRefusal(r.Context(), "policy", err)
		return nil, status, code, why, nil
	}
	held.keep(token, expires)
	document, err = answerWithPlaceholder(fields, minted)
	if err != nil {
		return nil, http.StatusBadGateway, codeExchangeFailed, "answering this exchange: " + err.Error(), nil
	}
	return document, 0, "", "", nil
}

// azureAccess is the real access token behind an azure-access slot: the one this pod holds for
// that grant and slot, and otherwise the one an exchange it makes for itself answers. A pod
// that minted no placeholder of this slot still serves it, which is what the slot's own
// contents are for: the proxy runs in several pods, a command's connections are spread over
// them, and a pod that could not exchange would have to refuse a placeholder the command was
// rightly given. A token this pod holds was exchanged under the policy version this request's values
// were read under (valueCache.keep), and is spent only where this request's policy would let the pod
// make that exchange now.
func (s *Server) azureAccess(ctx context.Context, info connInfo, chosen pair, secret requests.AirlockSecret) (string, error) {
	x, ok := azureExchangeOf(chosen.slot)
	if !ok {
		return "", errors.New("this request carries a placeholder of a slot that names no exchange this broker made")
	}
	endpoint, err := url.Parse(x.Endpoint)
	if err != nil || endpoint.Scheme != "https" {
		return "", errors.New("the slot of this placeholder names no https token endpoint")
	}
	if !proxyrules.HostBound(info.decided.policy.Rules.HostsOf(chosen.name), fold.ASCII(endpoint.Hostname())) {
		// The exchange is a call the broker makes with the real federated token, so where it
		// is made is held to the same hosts as every other call of this name: its kind's.
		return "", errors.New("the token endpoint this slot names is no host " + chosen.name + " is bound to")
	}
	if err := azureBound(chosen.name, s.azureAuthority, secret.Azure, fold.ASCII(endpoint.Host), []string{x.ClientID}, endpoint.Path); err != nil {
		// The slot is the broker's own row, written by an exchange this check let through; one
		// written before the check existed is held to it all the same.
		return "", err
	}
	held := s.values.accessFor(info.grant.GrantID, chosen.name, chosen.slot)
	defer s.values.releaseAccess(held)
	held.exchange.Lock()
	defer held.exchange.Unlock()
	if token, ok := held.held(s.clock.Now()); ok {
		return token, nil
	}
	federated := secret.Slots[requests.SlotAzureFederated]
	if federated == "" {
		return "", errors.New("the broker released no federated token for " + chosen.name + ", so no access token can be exchanged for it")
	}
	// The same form the exchange that minted this slot sent, built from what the slot carries.
	status, answer, err := s.exchangeAt(ctx, x.Endpoint, x.form(federated), info.decided.policy)
	if errors.Is(err, errUnsent) {
		return "", err
	}
	if err != nil {
		return "", errors.New("the exchange of this grant's federated token could not be made at " + x.Endpoint + ": " + err.Error())
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("the token endpoint refused the exchange of this grant's federated token (%d)", status)
	}
	fields, err := azureAnswerOf(answer)
	if err != nil {
		return "", errors.New("the token endpoint's answer to this exchange " + err.Error())
	}
	token, expires := accessTokenOf(fields, s.clock.Now())
	s.logExchanged(info, chosen.name, chosen.slot, secret.Type, token)
	held.keep(token, expires)
	return token, nil
}

// logExchanged writes the one line (requests.MintMessage) of an access token an exchange got for
// a grant: the grant, the name, the way, the slot it fills and the SHA-256 of the token, and never
// the token, so a scan that finds a token on a pod can be compared with what the broker got.
func (s *Server) logExchanged(info connInfo, name, slot, secretType, token string) {
	sum := sha256.Sum256([]byte(token))
	s.log.Info(requests.MintMessage, "enrollment", info.grant.EnrollmentID, "grant", info.grant.GrantID, "secret", name,
		"way", proxyrules.WayExchange, "type", secretType, "slot", slot, "sha256", hex.EncodeToString(sum[:]))
}

// exchangeAt makes one exchange: the broker's own POST to the token endpoint, on the transport
// every upstream call of this proxy goes out on, and the endpoint's status and whole answer. The
// endpoint was sent the real federated token, and the transport's error can quote what it sent
// back or list the names its certificate holds, so an error is answered as upstreamReason writes
// it, as an upstream failure's is: the refusal line and the answer the command is given repeat
// it. It is a send like any other, made under decided: an exchange its last check refused was not
// made, and answers errUnsent.
func (s *Server) exchangeAt(ctx context.Context, endpoint string, form url.Values, decided requests.AirlockPolicy) (int, []byte, error) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New(upstreamReason(err))
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request, last := s.beforeSend(nil, request, decided)
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		if refused := unsent(last); refused != nil {
			return 0, nil, refused
		}
		return 0, nil, errors.New(upstreamReason(err))
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxTokenAnswer))
	if err != nil {
		return answer.StatusCode, nil, errors.New(upstreamReason(err))
	}
	return answer.StatusCode, body, nil
}

// azureAnswerOf takes the endpoint's answer apart once, keeping every field's own bytes, so the
// command is answered the shape Microsoft wrote and not one rebuilt from the fields this code
// happens to know.
func azureAnswerOf(answer []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer, &fields); err != nil {
		return nil, errors.New("is no JSON object")
	}
	var token string
	if err := json.Unmarshal(fields["access_token"], &token); err != nil || token == "" {
		return nil, errors.New("holds no access_token")
	}
	return fields, nil
}

// accessTokenOf is the access token the endpoint answered and when it stops working:
// expires_in seconds from now, and no expiry at all for an answer that named no lifetime, which
// is then held until the name is reread.
func accessTokenOf(fields map[string]json.RawMessage, now time.Time) (string, time.Time) {
	var token string
	_ = json.Unmarshal(fields["access_token"], &token)
	var seconds json.Number
	if err := json.Unmarshal(fields["expires_in"], &seconds); err != nil {
		return token, time.Time{}
	}
	lifetime, err := seconds.Int64()
	if err != nil || lifetime <= 0 {
		return token, time.Time{}
	}
	return token, now.Add(time.Duration(lifetime) * time.Second)
}

// answerWithPlaceholder is the endpoint's own answer with the placeholder where the access
// token was: every other field as the endpoint wrote it, except a field whose name ends in
// _token, which is left out. An id_token or a refresh_token is a credential of its own, and the
// airlock hands the command no credential - the one token it names is the one it holds a
// placeholder for.
func answerWithPlaceholder(fields map[string]json.RawMessage, placeholder string) ([]byte, error) {
	document := make(map[string]json.RawMessage, len(fields))
	for name, value := range fields {
		if name != "access_token" && strings.HasSuffix(name, "_token") {
			continue
		}
		document[name] = value
	}
	minted, err := json.Marshal(placeholder)
	if err != nil {
		return nil, err
	}
	document["access_token"] = minted
	return json.Marshal(document)
}
