// packages/envoy/internal/cipher/proxy/way/exchange.go
// The exchange row's code: an azure-login secret, whose federated token is no credential a service
// takes but an assertion that has to be exchanged at Microsoft's token endpoint for an access
// token.
//
// Two paths. The exchange: a token request whose client_assertion is the grant's placeholder is
// not sent on as it came - the broker puts the real federated token in the form, calls the
// endpoint itself, keeps the access token it is given for that grant and that scope, and
// answers the command Microsoft's own answer with a placeholder where the access token was
// (Answer). The swap: a later request carrying that placeholder is an ordinary header swap of the
// access token behind it (proxyrules.Decide and proxyrules.Rewrite, like every other pair, and
// headerSwap's Inject), and a pod that holds no token for the slot does the exchange for itself
// from what the slot carries (Fill), as each pod mints the other types for itself.
//
// Both paths hold the exchange to the token authority's host and to the application and the
// tenant the name's own document names (azureBound), and build its form from fixed fields
// (Exchange.form), since the federated token is the broker's own and not the name's: Entra takes
// it as the assertion of every application whose federated credential trusts the broker, so an
// exchange made as whatever application the command named would sell the grant of one name for a
// token of any of them, and one made at another host its kind binds would hand that host the token
// itself. Nor does the federated token leave the broker any other way: the proxy refuses, ahead of
// every row, a request that is no token request and carries its placeholder in a header, since the
// header swap would put the token itself in it, whether it goes to the authority or to another
// host its kind binds, and whatever way its binding takes: an azure-login name's value is the
// federated token under any binding, and only this row claims a command's token request.
//
// The exchange is the one place the proxy writes an answer of its own. It still reads no answer
// of any API service, which is what the design's rule is about: what it reads here is the
// answer to a call the broker itself made to a token endpoint, and every answer to a call of
// the command's own is streamed back untouched, uncompressed and unread.
package way

import (
	"context"
	"encoding/base64"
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
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/slot"
	"github.com/sjawhar/envoy/internal/fold"
)

// The codes only this row refuses with.
const (
	// Answer: a token request whose form cannot be read.
	CodeTokenRequest = "TOKEN_REQUEST_INVALID"
	// Answer: a token request whose client_assertion is not this grant's placeholder.
	CodeTokenAssertion = "TOKEN_ASSERTION_REFUSED"
	// Answer: a token request to a host that is not the token authority's, or made as another
	// application or in another tenant than the name's own document names (azureBound).
	CodeTokenApplication = "TOKEN_APPLICATION_REFUSED"
	// Answer: an exchange the token endpoint did not answer, or answered with nothing the proxy
	// can hand on.
	CodeExchangeFailed = "TOKEN_EXCHANGE_FAILED"
	// Answer: an exchange the token endpoint answered with a status other than 200, which the
	// proxy answers with.
	CodeExchangeRefused = "TOKEN_EXCHANGE_REFUSED"
)

// The two bounds on what the broker reads of an exchange: a token request's form, which carries
// an assertion of a few kilobytes, and the endpoint's answer, which carries an access token of
// the same order. Neither is streamed, since the broker reads both whole.
const (
	maxTokenRequest = 1 << 20
	maxTokenAnswer  = 1 << 20
)

// Exchange is azureExchange moved verbatim: these fields in this order, with these tags, are the
// JSON AccessSlot encodes, which airlock_placeholders and every pod read.
//
// It is one exchange at a token endpoint: where it is made, what it asks a token for, and which
// application it is made as. It is what an azure-access slot carries.
//
// An access slot - slot.AzureAccessPrefix and what AccessSlot writes after it - names one access
// token the proxy exchanged a grant's federated token for. What follows the prefix is everything a
// broker pod needs to make that exchange for itself: this object as JSON, base64url with no
// padding.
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
type Exchange struct {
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
func (x Exchange) form(federated string) url.Values {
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

// AccessSlot is the slot the access token of x lives under.
func AccessSlot(x Exchange) string {
	// Four strings, so the marshal cannot fail.
	encoded, _ := json.Marshal(x)
	return slot.AzureAccessPrefix + base64.RawURLEncoding.EncodeToString(encoded)
}

// exchangeOf reads a slot back into the exchange it names, and answers false for a slot that is
// no access slot and for one whose text this encoding did not write.
func exchangeOf(s string) (Exchange, bool) {
	encoded, ok := strings.CutPrefix(s, slot.AzureAccessPrefix)
	if !ok {
		return Exchange{}, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Exchange{}, false
	}
	var x Exchange
	if err := json.Unmarshal(decoded, &x); err != nil || x.Endpoint == "" || (x.Scope == "" && x.Resource == "") {
		return Exchange{}, false
	}
	return x, true
}

// isAzureAccessSlot reports whether s is a slot of the proxy's own, which the broker's read of
// a grant answers no value for: the value behind it is an access token this pod exchanged or
// will exchange.
func isAzureAccessSlot(s string) bool {
	return strings.HasPrefix(s, slot.AzureAccessPrefix)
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

// microsoftAuthority is the host of Microsoft's token authority, the one host the exchange row
// exchanges at unless Settings.AzureAuthority names a stand-in.
const microsoftAuthority = "login.microsoftonline.com"

// azureBound refuses an exchange of name's federated token that is not made at the token
// authority, as the application and in the tenant name's own document names (app), before the
// broker puts its federated token in it. host is the host the exchange would be made at, ASCII
// lower-cased and with its port if it names one, and it must be authority itself
// (exchange.authority): an azure-login name's kind binds other hosts too - the service an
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

// appOf is the application and the tenant secret's document names, read from its facts.
func appOf(secret Secret) secrets.AzureLoginValue {
	return secrets.AzureLoginValue{TenantID: secret.Facts[slot.FactTenantID], ClientID: secret.Facts[slot.FactClientID]}
}

// accessKey is one access token this pod holds: whose grant, which name of it, and which
// exchange (the slot). The grant is in the key because two grants of one secret hold two
// federated tokens and so two access tokens.
type accessKey struct{ grant, name, slot string }

// accessHeld is one such token and the exchange that fills it: two requests of one grant
// arriving together take the exchange in turn, and the second reads what the first was given
// rather than making a second call to the endpoint.
type accessHeld struct {
	exchange sync.Mutex

	mu      sync.Mutex
	value   string
	expires time.Time // zero when the endpoint named no lifetime, which no clock then ends
}

// held is the token when it may still be used: fresh says whether its expiry leaves it so (the
// proxy's rule for a minted value too: a call it carries can run for minutes, and a token that
// lapses in the middle of one fails the call rather than being retried).
func (h *accessHeld) held(fresh func(time.Time) bool) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.value == "" {
		return "", false
	}
	if !fresh(h.expires) {
		return "", false
	}
	return h.value, true
}

func (h *accessHeld) keep(value string, expires time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.value, h.expires = value, expires
}

// exchange is the exchange row's code. authority is the host every exchange is made at; access is
// each access token this pod exchanged a grant's federated token for, by grant, name and slot. It
// is this pod's own: the placeholder that stands for one of them is the whole grant's, and a pod
// holding none for a slot exchanges for itself.
type exchange struct {
	headerSwap
	authority string

	accessMu sync.Mutex
	access   map[accessKey]*accessHeld
}

// newExchange is the exchange row's code, exchanging at authority, a host name in lower case with
// no port, which the host of a token request's connection, ASCII lower-cased, must equal exactly;
// "" is Microsoft's, login.microsoftonline.com. It answers token requests itself (Answerer) and
// fills access slots (Filler); everything else is headerSwap's.
func newExchange(authority string) Code {
	if authority == "" {
		authority = microsoftAuthority
	}
	return &exchange{authority: authority, access: map[accessKey]*accessHeld{}}
}

// Claims claims a token request for the federated slot: it carries the grant's placeholder in its
// form rather than in a header, so what it is handled for is the federated slot whatever the
// proxy read of its headers. It reads the request's method and path alone.
func (*exchange) Claims(c *Call) (string, bool) {
	if isTokenRequest(c.Request) {
		return slot.AzureFederated, true
	}
	return c.Slot, false
}

// accessFor is the entry this pod holds one grant's access token of a slot in, made on the
// first request that asks for it.
func (e *exchange) accessFor(key accessKey) *accessHeld {
	e.accessMu.Lock()
	defer e.accessMu.Unlock()
	held, ok := e.access[key]
	if !ok {
		held = &accessHeld{}
		e.access[key] = held
	}
	return held
}

// Drop forgets every access token exchanged for name, on every grant. The federated token behind
// them has a new version, so the tokens it bought are no longer the ones a request of that name
// must carry.
func (e *exchange) Drop(name string) {
	e.accessMu.Lock()
	defer e.accessMu.Unlock()
	for key := range e.access {
		if key.name == name {
			delete(e.access, key)
		}
	}
}

// Answer answers one token request of an azure name: the broker makes the exchange itself with the
// real federated token, keeps the access token, and answers the command the endpoint's own answer
// with a placeholder in place of that token. Nothing of this request reaches the endpoint as the
// command wrote it - the form is the exchange's own (Exchange.form), taking only the scope and the
// resource from the command's - and nothing of it reaches the endpoint at all unless it is made at
// the token authority and as the application and tenant the name's document names (its facts).
func (e *exchange) Answer(ctx context.Context, c *Call) (Answer, *Refusal) {
	r := c.Request
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTokenRequest))
	if err != nil {
		return Answer{}, &Refusal{Status: http.StatusBadRequest, Code: CodeTokenRequest, Reason: "reading this token request's form: " + err.Error()}
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return Answer{}, &Refusal{Status: http.StatusBadRequest, Code: CodeTokenRequest, Reason: "this token request's body is no application/x-www-form-urlencoded form"}
	}
	placeholder := c.Placeholders[slot.AzureFederated]
	if placeholder == "" || form.Get("client_assertion") != placeholder {
		// Refused rather than forwarded: an assertion that is not this grant's placeholder is
		// a credential the command holds of its own, and the airlock carries no such thing.
		return Answer{}, &Refusal{Status: http.StatusForbidden, Code: CodeTokenAssertion, Reason: "refusing a token request whose client_assertion is not this grant's placeholder"}
	}
	// The host as this connection reached it: the CONNECT target, which the decision has
	// already tied to its kind's hosts, the TLS name and the Host header, lower-cased and
	// with the port a bound connection is opened on left off.
	name, app := c.Grant.Secret, appOf(c.Secret)
	if err := azureBound(name, e.authority, app, fold.ASCII(c.Authority), form["client_id"], r.URL.Path); err != nil {
		return Answer{}, &Refusal{Status: http.StatusForbidden, Code: CodeTokenApplication, Reason: err.Error()}
	}
	x := Exchange{
		// The token authority's endpoint, which azureBound has held this connection's host to.
		Endpoint: "https://" + e.authority + r.URL.Path,
		Scope:    form.Get("scope"),
		ClientID: app.ClientID, // the one client_id the form carries, azureBound says
	}
	if strings.HasSuffix(r.URL.Path, tokenPathV1) {
		// The v1 endpoint reads the resource a token is for, where v2.0 reads a scope.
		x.Resource = form.Get("resource")
	}
	status, answer, err := exchangeAt(ctx, c, x.Endpoint, x.form(c.Secret.Slots[slot.AzureFederated]))
	if err != nil {
		return Answer{}, &Refusal{Status: http.StatusBadGateway, Code: CodeExchangeFailed, Reason: "the exchange of this grant's federated token could not be made at " + x.Endpoint + ": " + err.Error()}
	}
	if status != http.StatusOK {
		// The endpoint's own status, with the broker's own words: the endpoint's answer to a
		// refused exchange names the tenant and the application, and none of it is read out.
		return Answer{}, &Refusal{Status: status, Code: CodeExchangeRefused, Reason: "the token endpoint refused the exchange of this grant's federated token"}
	}
	fields, err := azureAnswerOf(answer)
	if err != nil {
		return Answer{}, &Refusal{Status: http.StatusBadGateway, Code: CodeExchangeFailed, Reason: "the token endpoint's answer to this exchange " + err.Error()}
	}
	token, expires := accessTokenOf(fields, c.Now())
	accessSlot := AccessSlot(x)
	c.Minted(accessSlot, token)
	// A read of this grant like any other, so the proxy answers it by its one rule for a grant
	// read (Refusal.Read): a grant that ended while the exchange ran is the read's own answer,
	// and a read that did not happen says nothing of the store it went to, which for Postgres
	// would be the database's user, its name and its address.
	minted, err := c.SlotPlaceholder(ctx, accessSlot)
	if err != nil {
		return Answer{}, &Refusal{Read: "azure access placeholder", Err: err}
	}
	e.accessFor(accessKey{grant: c.GrantID, name: name, slot: accessSlot}).keep(token, expires)
	document, err := answerWithPlaceholder(fields, minted)
	if err != nil {
		return Answer{}, &Refusal{Status: http.StatusBadGateway, Code: CodeExchangeFailed, Reason: "answering this exchange: " + err.Error()}
	}
	return Answer{Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json; charset=utf-8"}}, Body: document}, nil
}

// Fills is whether s is an access slot, whose token no broker read holds.
func (*exchange) Fills(s string) bool { return isAzureAccessSlot(s) }

// Fill is the real access token behind an azure-access slot: the one this pod holds for that grant
// and slot, and otherwise the one an exchange it makes for itself answers. A pod that minted no
// placeholder of this slot still serves it, which is what the slot's own contents are for: the
// proxy runs in several pods, a command's connections are spread over them, and a pod that could
// not exchange would have to refuse a placeholder the command was rightly given.
func (e *exchange) Fill(ctx context.Context, c *Call) (string, error) {
	name := c.Grant.Secret
	held := e.accessFor(accessKey{grant: c.GrantID, name: name, slot: c.Slot})
	held.exchange.Lock()
	defer held.exchange.Unlock()
	if token, ok := held.held(c.Fresh); ok {
		return token, nil
	}
	x, ok := exchangeOf(c.Slot)
	if !ok {
		return "", errors.New("this request carries a placeholder of a slot that names no exchange this broker made")
	}
	endpoint, err := url.Parse(x.Endpoint)
	if err != nil || endpoint.Scheme != "https" {
		return "", errors.New("the slot of this placeholder names no https token endpoint")
	}
	if !proxyrules.HostBound(c.LiveHosts(), fold.ASCII(endpoint.Hostname())) {
		// The exchange is a call the broker makes with the real federated token, so where it
		// is made is held to the same hosts as every other call of this name: its kind's, as
		// the rules in force now say, read again here and not taken from the copy the request
		// was decided with, so a policy change that lands after the request's read of the
		// grant's values takes the endpoint away before the token is sent there.
		return "", errors.New("the token endpoint this slot names is no host " + name + " is bound to")
	}
	if err := azureBound(name, e.authority, appOf(c.Secret), fold.ASCII(endpoint.Host), []string{x.ClientID}, endpoint.Path); err != nil {
		// The slot is the broker's own row, written by an exchange this check let through; one
		// written before the check existed is held to it all the same.
		return "", err
	}
	federated := c.Secret.Slots[slot.AzureFederated]
	if federated == "" {
		return "", errors.New("the broker released no federated token for " + name + ", so no access token can be exchanged for it")
	}
	// The same form the exchange that minted this slot sent, built from what the slot carries.
	status, answer, err := exchangeAt(ctx, c, x.Endpoint, x.form(federated))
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
	token, expires := accessTokenOf(fields, c.Now())
	c.Minted(c.Slot, token)
	held.keep(token, expires)
	return token, nil
}

// exchangeAt makes one exchange: the broker's own POST to the token endpoint, on the transport
// every upstream call of the proxy goes out on (c.Upstream), and the endpoint's status and whole
// answer. The endpoint was sent the real federated token, and the transport's error can quote
// what it sent back or list the names its certificate holds, so an error is answered as the proxy
// writes an upstream failure's (c.Reason): the refusal line and the answer the command is given
// repeat it.
func exchangeAt(ctx context.Context, c *Call, endpoint string, form url.Values) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New(c.Reason(err))
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	answer, err := c.Upstream.RoundTrip(request)
	if err != nil {
		return 0, nil, errors.New(c.Reason(err))
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxTokenAnswer))
	if err != nil {
		return answer.StatusCode, nil, errors.New(c.Reason(err))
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
