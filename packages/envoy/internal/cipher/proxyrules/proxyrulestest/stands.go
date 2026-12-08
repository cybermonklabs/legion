// packages/envoy/internal/cipher/proxyrules/proxyrulestest/stands.go
// The six stand-ins a Service answers as: Google's token endpoint, Microsoft's authority, an
// AWS service that checks the signature it was sent, the WebSocket upgrade a bound host answers,
// and two the broker's model judge reads — Dispatch's two issue reads, and the Compute Engine
// metadata server a machine reads its own identity token from. The model endpoint the judge
// calls is in model.go, and GitHub's App endpoints are in github.go, beside this file. Each is a
// value holding what it answers and what it was asked, and each installs its Answer on a Service
// (Service.AnswerWith), so one of them may play a host of its own in the command and the same
// one may play the bound host of a row that already has a service.
package proxyrulestest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

type GoogleOptions struct {
	AccessToken string
	// Lifetime is the answer's expires_in, and zero is an hour. A check that drives a minted
	// value to within the proxy's five-minute margin names a lifetime of minutes here.
	Lifetime time.Duration
}

// GoogleStand is the token endpoint secrets.GoogleLogin exchanges a refresh token at: it answers
// {"access_token", "expires_in"}, the two fields the minter reads, and records every form it was
// sent (the Service's own record). BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL points a google-login
// secret's minter at it.
type GoogleStand struct {
	options GoogleOptions
	// refreshes numbers the tokens this stand has answered, so two mints are told apart.
	refreshes atomic.Int64
}

func NewGoogleStand(o GoogleOptions) *GoogleStand { return &GoogleStand{options: o} }

func (g *GoogleStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	if seen.Method != http.MethodPost {
		http.Error(w, "the Google stand-in token endpoint takes POST, not "+seen.Method, http.StatusMethodNotAllowed)
		return true
	}
	form, err := formOf(seen)
	if err != nil || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_request"})
		return true
	}
	// A fresh token for each refresh, numbered, so a caller can tell one mint from the next:
	// Google answers a new access token every time, and a check that a value was minted again
	// cannot read a stand-in that answers one fixed string. AccessToken fixes it where a row
	// wants the same answer twice.
	token := g.options.AccessToken
	if token == "" {
		token = fmt.Sprintf("the-stand-in-google-access-token-%d", g.refreshes.Add(1))
	}
	lifetime := g.options.Lifetime
	if lifetime <= 0 {
		lifetime = time.Hour
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": token,
		"expires_in":   int64(lifetime / time.Second),
		"token_type":   "Bearer",
	})
	return true
}

type MicrosoftOptions struct {
	Tokens []string
	// IDToken is the id_token the answer carries beside the access token, so a row can pin
	// that the proxy hands the command no token but the access one. None leaves the field out
	// altogether, as Microsoft's own answer to a client-credentials exchange leaves it out: a
	// client's library reads an id_token that is there and an empty one makes it fail.
	IDToken string
	// Assertion is the client_assertion the endpoint accepts, and "" accepts any: an exchange
	// carrying another assertion is answered 401, as Microsoft answers an assertion that is not
	// the application's.
	Assertion string
	// Lifetime is the answer's expires_in, and zero is 3599 seconds, the life Microsoft gives
	// an access token.
	Lifetime time.Duration
	// Refuse is the status every exchange is refused with, and zero answers them.
	Refuse int
}

// MicrosoftStand is the authority the azure kind exchanges a federated token at: it answers
// the tenant's OpenID configuration document, which is the first thing a client reads of an
// authority, and the token endpoint itself, recording the client_assertion each exchange
// carried - readable back through Exchanges and in the Service's own record - and answering an
// access token. It answers those two alone and leaves every other request to the service's own
// body, because the host it stands in for serves an API beside its token endpoint and a row
// drives both.
type MicrosoftStand struct {
	options MicrosoftOptions

	mu     sync.Mutex
	forms  []url.Values
	tokens []string
	refuse int
}

// NewMicrosoftStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewMicrosoftStand(o MicrosoftOptions) *MicrosoftStand {
	return &MicrosoftStand{options: o, tokens: o.Tokens, refuse: o.Refuse}
}

// Answers replaces the access tokens the endpoint answers in turn from here on, which is how a
// row says that the next exchange is answered a second token.
func (m *MicrosoftStand) Answers(tokens ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens = tokens
}

// Refuse makes every exchange from here on answer status, and zero answers them again.
func (m *MicrosoftStand) Refuse(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refuse = status
}

// isTokenRequest reports whether a request is one to a token endpoint: Microsoft's are
// /{tenant}/oauth2/v2.0/token and /{tenant}/oauth2/token. It is the shape proxy's own
// isTokenRequest reads, written again here because that package's tests import this one and the
// two cannot both import the other.
func isTokenRequest(seen Request) bool {
	return seen.Method == http.MethodPost && strings.Contains(seen.Path, "/oauth2/") && strings.HasSuffix(seen.Path, "/token")
}

// openIDConfigurationSuffix is what a tenant's OpenID configuration document is served under,
// after the tenant itself: GET /{tenant}/v2.0/.well-known/openid-configuration. It is the
// first call `az login` makes against an authority, before any token request, and a client
// that cannot read it never gets as far as the exchange.
const openIDConfigurationSuffix = "/v2.0/.well-known/openid-configuration"

// configurationTenant is the tenant whose OpenID configuration a request asks for, and false
// for every other request. The tenant is one path segment, as Microsoft's authorities are.
func configurationTenant(seen Request) (string, bool) {
	if seen.Method != http.MethodGet {
		return "", false
	}
	tenant, ok := strings.CutSuffix(seen.Path, openIDConfigurationSuffix)
	if !ok {
		return "", false
	}
	tenant = strings.TrimPrefix(tenant, "/")
	if tenant == "" || strings.Contains(tenant, "/") {
		return "", false
	}
	return tenant, true
}

// configuration writes the tenant's OpenID configuration document, every endpoint of it on
// this stand's own base URL - the scheme and authority the request arrived on - so a client
// that reads the document makes every call after it against this process and none against
// Microsoft. The fields are the ones the Azure CLI's own library reads of it; a field it does
// not read is here because the document it reads from Microsoft carries it and a client that
// compares what it got with what it expected should find no difference.
func configuration(w http.ResponseWriter, seen Request, tenant string) {
	base := "https://" + seen.Host + "/" + tenant
	doc := map[string]any{
		"issuer":                                base + "/v2.0",
		"authorization_endpoint":                base + "/oauth2/v2.0/authorize",
		"token_endpoint":                        base + "/oauth2/v2.0/token",
		"device_authorization_endpoint":         base + "/oauth2/v2.0/devicecode",
		"end_session_endpoint":                  base + "/oauth2/v2.0/logout",
		"jwks_uri":                              base + "/discovery/v2.0/keys",
		"userinfo_endpoint":                     "https://" + seen.Host + "/oidc/userinfo",
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "private_key_jwt", "client_secret_basic"},
		"response_modes_supported":              []string{"query", "fragment", "form_post"},
		"response_types_supported":              []string{"code", "id_token", "code id_token", "id_token token"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token", "client_credentials", "implicit", "urn:ietf:params:oauth:grant-type:device_code"},
		"scopes_supported":                      []string{"openid", "profile", "email", "offline_access"},
		"subject_types_supported":               []string{"pairwise"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"claims_supported": []string{
			"sub", "iss", "aud", "exp", "iat", "auth_time", "acr", "nonce", "preferred_username",
			"name", "tid", "ver", "at_hash", "c_hash", "email",
		},
		"request_uri_parameter_supported": false,
		"http_logout_supported":           true,
		"frontchannel_logout_supported":   true,
		// The three a cloud's own metadata is read from, each this stand's own: the CLI reads
		// them to tell which cloud it is speaking to.
		"tenant_region_scope":   "NA",
		"cloud_instance_name":   seen.Host,
		"cloud_graph_host_name": seen.Host,
		"msgraph_host":          seen.Host,
		"rbac_url":              "https://" + seen.Host,
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(doc)
}

// Answer is Microsoft's answer to one exchange and to a tenant's OpenID configuration, and
// false for any other request.
func (m *MicrosoftStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	if tenant, ok := configurationTenant(seen); ok {
		configuration(w, seen, tenant)
		return true
	}
	if !isTokenRequest(seen) {
		return false
	}
	form, err := formOf(seen)
	if err != nil {
		http.Error(w, "the token endpoint read no form", http.StatusBadRequest)
		return true
	}
	m.mu.Lock()
	m.forms = append(m.forms, form)
	exchanges, refuse := len(m.forms), m.refuse
	token := "the-stand-in-microsoft-access-token"
	if len(m.tokens) > 0 {
		token = m.tokens[min(exchanges, len(m.tokens))-1]
	}
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if refuse != 0 {
		w.WriteHeader(refuse)
		fmt.Fprint(w, `{"error":"invalid_client","error_codes":[5002723]}`)
		return true
	}
	if m.options.Assertion != "" && form.Get("client_assertion") != m.options.Assertion {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_client","error_description":"the assertion is not this application's"}`)
		return true
	}
	lifetime := m.options.Lifetime
	if lifetime <= 0 {
		lifetime = 3599 * time.Second
	}
	seconds := int64(lifetime / time.Second)
	idToken := ""
	if m.options.IDToken != "" {
		idToken = fmt.Sprintf(`,"id_token":%q`, m.options.IDToken)
	}
	fmt.Fprintf(w, `{"token_type":"Bearer","expires_in":%d,"ext_expires_in":%d,"access_token":%q%s}`,
		seconds, seconds, token, idToken)
	return true
}

// Exchanges is every form the token endpoint was sent, in order.
func (m *MicrosoftStand) Exchanges() []url.Values {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]url.Values(nil), m.forms...)
}

// AzureResourceOptions is what an AzureResourceStand answers with.
type AzureResourceOptions struct {
	// Subscription is the subscription id the stand holds, and "" is one of its own. A client
	// that signs in to a cloud reads the subscriptions of the tenant it signed in to before it
	// will run anything, so the stand holds exactly one.
	Subscription string
	// Tenant is the tenant that subscription is in, and "" is the stand-in tenant.
	Tenant string
}

// AzureResourceStand is the Azure Resource Manager an access token is spent at: the two routes
// a signed-in client reads before it does anything - the tenant's subscriptions, and one
// subscription's resource groups - each answered as the Resource Manager answers them, so a
// client that reached this stand with a token is a client that signed in and ran a command
// rather than one that stopped at a body it could not read; and the reads an
// azure-resource-group target is held to (R12), GET on /subscriptions/{s}/resourceGroups/{rg} and
// under it, answered with the group, or with an empty list for anything under it, each leaving a
// receipt naming the group as {s}/{rg} in lower case, as Azure compares both.
//
// It answers those routes alone and leaves every other request to the service's own body,
// which is what lets one Service play the authority and the Resource Manager at once
// (Answers).
type AzureResourceStand struct {
	receipts
	options AzureResourceOptions
}

// NewAzureResourceStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewAzureResourceStand(o AzureResourceOptions) *AzureResourceStand {
	return &AzureResourceStand{options: o}
}

// Subscription is the subscription id this stand holds.
func (a *AzureResourceStand) Subscription() string {
	if a.options.Subscription == "" {
		return "4b6e1dcd-6f2a-4d0e-9a2c-7f9b0a1c2d3e"
	}
	return a.options.Subscription
}

// Tenant is the tenant that subscription is in.
func (a *AzureResourceStand) Tenant() string {
	if a.options.Tenant == "" {
		return "the-stand-in-tenant"
	}
	return a.options.Tenant
}

// Answer is the Resource Manager's answer to those routes, and false for every other request.
func (a *AzureResourceStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	if seen.Method != http.MethodGet {
		return false
	}
	segs := strings.Split(seen.Path, "/")
	var doc map[string]any
	switch {
	case seen.Path == "/subscriptions":
		doc = map[string]any{"value": []any{map[string]any{
			"id":             "/subscriptions/" + a.Subscription(),
			"subscriptionId": a.Subscription(),
			"tenantId":       a.Tenant(),
			"displayName":    "the stand-in subscription",
			"state":          "Enabled",
		}}}
	case len(segs) >= 5 && segs[0] == "" && strings.EqualFold(segs[1], "subscriptions") && segs[2] != "" &&
		strings.EqualFold(segs[3], "resourceGroups") && segs[4] != "":
		group := "/subscriptions/" + segs[2] + "/resourceGroups/" + segs[4]
		doc = map[string]any{"value": []any{}}
		if len(segs) == 5 {
			doc = map[string]any{"id": group, "name": segs[4], "location": "westeurope",
				"properties": map[string]string{"provisioningState": "Succeeded"}}
		}
		a.add("resource-group.get", http.StatusOK, strings.ToLower(segs[2]+"/"+segs[4]))
	case strings.HasPrefix(seen.Path, "/subscriptions/"):
		// Everything else under one subscription - its resource groups, its providers - is empty:
		// what a check drives here is the call and the token it carried, never a resource.
		doc = map[string]any{"value": []any{}}
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(doc)
	return true
}

// Answers is the one Answer a Service is given when several stand-ins share it: each in turn
// until one answers, and false when none did, which leaves the service its own body. It is how
// one process plays two hosts of one certificate - the Microsoft authority and the Resource
// Manager an access token is spent at - since a Service holds one Answer.
func Answers(answers ...Answer) Answer {
	return func(w http.ResponseWriter, r *http.Request, seen Request) bool {
		for _, answer := range answers {
			if answer(w, r, seen) {
				return true
			}
		}
		return false
	}
}

// AWSOptions is the key an AWSStand verifies a call with.
type AWSOptions struct {
	// KeyID and SecretKey are the real key pair behind the airlock: the one the broker signs a
	// call again with, and the only one a call this stand-in accepts can have been signed with.
	KeyID, SecretKey string
	// SessionToken is the real session token of a pair that has one, and "" is a pair that has
	// none, where a call carrying any X-Amz-Security-Token is refused.
	SessionToken string
	// Body is what it answers a call that verifies, and "" is a line of its own.
	Body string
}

// AWSStand is a stand-in AWS service: it verifies the Signature Version 4 of every call it is
// sent against the real key pair, answers 403 naming what did not verify when it does not, and
// records what it got (the Service's own record). Nothing of the signer the proxy signs with is
// used here, so a signature this stand-in accepts is one AWS would accept and not one the same
// code agreed with itself about.
type AWSStand struct {
	options AWSOptions

	mu       sync.Mutex
	refusals []string
}

// NewAWSStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewAWSStand(o AWSOptions) *AWSStand { return &AWSStand{options: o} }

// Answer verifies one call and answers it.
func (a *AWSStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	if err := VerifySigV4(seen, a.options.KeyID, a.options.SecretKey, a.options.SessionToken); err != nil {
		a.mu.Lock()
		a.refusals = append(a.refusals, err.Error())
		a.mu.Unlock()
		http.Error(w, "the stand-in service refused this call: "+err.Error(), http.StatusForbidden)
		return true
	}
	if body := a.options.Body; body != "" {
		fmt.Fprint(w, body)
		return true
	}
	if body, parsed := awsAnswerFor(seen); parsed {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, body)
		return true
	}
	fmt.Fprint(w, "the stand-in service verified the signature")
	return true
}

// awsAnswerFor is the answer its client parses for the calls a check drives through this
// stand-in, and whether there is one. A correctly signed call answered with a line of prose is
// a call the AWS CLI reports as a 500, which hides whether it worked: the signature verified
// and the call still reads as broken. So a list and an identity answer the service's own XML,
// empty, and every other call keeps the line. AWSOptions.Body, where a row sets one, wins over
// both.
func awsAnswerFor(seen Request) (string, bool) {
	const header = `<?xml version="1.0" encoding="UTF-8"?>`
	switch {
	case seen.Method == http.MethodPost && strings.Contains(seen.Body, "Action=GetCallerIdentity"):
		return header + `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">` +
			`<GetCallerIdentityResult><Arn>arn:aws:iam::123456789012:user/airlock-stand-in</Arn>` +
			`<UserId>AIDAAIRLOCKSTANDIN00</UserId><Account>123456789012</Account></GetCallerIdentityResult>` +
			`<ResponseMetadata><RequestId>airlock-stand-in</RequestId></ResponseMetadata>` +
			`</GetCallerIdentityResponse>`, true
	case seen.Method == http.MethodGet && (seen.Path == "" || seen.Path == "/"):
		return header + `<ListAllMyBucketsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
			`<Owner><ID>airlock-stand-in</ID><DisplayName>airlock-stand-in</DisplayName></Owner>` +
			`<Buckets></Buckets></ListAllMyBucketsResult>`, true
	case seen.Method == http.MethodGet:
		return header + `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
			`<Name>` + strings.Trim(seen.Path, "/") + `</Name><Prefix></Prefix><KeyCount>0</KeyCount>` +
			`<MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated></ListBucketResult>`, true
	}
	return "", false
}

// Refusals is why each call this stand-in refused did not verify, in order.
func (a *AWSStand) Refusals() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.refusals...)
}

// sigV4Scheme is the signing algorithm's name, which an Authorization header opens with. It is
// the name AWS gives it and the one proxy's aws.go spells out as well: a wire constant,
// not a setting, and the two cannot differ.
const sigV4Scheme = "AWS4-HMAC-SHA256"

// VerifySigV4 is one call's check against the real key: the Signature Version 4 specification
// itself - the canonical request, the string to sign, the derived key, the HMAC - carried out
// here rather than through an AWS library, and the refusal of any placeholder anywhere in the
// request. It answers nil for a call AWS would accept and what is wrong for every other.
func VerifySigV4(seen Request, keyID, secretKey, sessionToken string) error {
	if dump := fmt.Sprint(seen.Method, seen.Path, seen.Query, seen.Host, seen.Header, seen.Body); strings.Contains(dump, placeholder.Prefix) {
		return fmt.Errorf("this call carries a placeholder: %s", dump)
	}
	authorization := seen.Header.Get("Authorization")
	rest, isV4 := strings.CutPrefix(authorization, sigV4Scheme+" ")
	if !isV4 {
		return fmt.Errorf("the Authorization is no %s credential: %q", sigV4Scheme, authorization)
	}
	var credential, signedHeaders, signature string
	for _, part := range strings.Split(rest, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "Credential":
			credential = value
		case "SignedHeaders":
			signedHeaders = value
		case "Signature":
			signature = value
		}
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 {
		return fmt.Errorf("the Credential is no KEY/date/region/service/aws4_request scope: %q", credential)
	}
	if scope[0] != keyID {
		return fmt.Errorf("the Credential names the key id %q; want the real key id %q", scope[0], keyID)
	}
	if got := seen.Header.Get("X-Amz-Security-Token"); got != sessionToken {
		return fmt.Errorf("X-Amz-Security-Token = %q; want %q", got, sessionToken)
	}
	date, region, service := scope[1], scope[2], scope[3]
	payload := seen.Header.Get("X-Amz-Content-Sha256")
	if payload == "" {
		sum := sha256.Sum256([]byte(seen.Body))
		payload = hex.EncodeToString(sum[:])
	}
	var canonicalHeaders strings.Builder
	for _, name := range strings.Split(signedHeaders, ";") {
		var value string
		switch name {
		case "host":
			value = seen.Host
		case "content-length":
			if value = seen.Header.Get("Content-Length"); value == "" {
				value = strconv.Itoa(len(seen.Body))
			}
		default:
			value = strings.Join(seen.Header.Values(http.CanonicalHeaderKey(name)), ",")
		}
		canonicalHeaders.WriteString(name + ":" + strings.TrimSpace(value) + "\n")
	}
	query, err := url.ParseQuery(seen.Query)
	if err != nil {
		return fmt.Errorf("the query %q: %w", seen.Query, err)
	}
	for name := range query {
		slices.Sort(query[name])
	}
	canonical := strings.Join([]string{
		seen.Method,
		seen.Path,
		strings.ReplaceAll(query.Encode(), "+", "%20"),
		canonicalHeaders.String(),
		signedHeaders,
		payload,
	}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	credentialScope := strings.Join([]string{date, region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{sigV4Scheme, seen.Header.Get("X-Amz-Date"), credentialScope, hex.EncodeToString(sum[:])}, "\n")
	signing := hmacOf(hmacOf(hmacOf(hmacOf([]byte("AWS4"+secretKey), date), region), service), "aws4_request")
	if want := hex.EncodeToString(hmacOf(signing, stringToSign)); want != signature {
		return fmt.Errorf("the signature is %q; want %q, this call signed with the real key. canonical request:\n%s", signature, want, canonical)
	}
	return nil
}

func hmacOf(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

// UpgradeOptions is the one route an UpgradeStand answers.
type UpgradeOptions struct {
	// Path is the path it answers an upgrade at, and "" is "/socket". One path and not every
	// path, because the host that serves a WebSocket serves an API beside it: every other
	// request is left to the service's own body, as the Microsoft stand leaves everything
	// that is not its authority's.
	Path string
}

// UpgradeStand is the WebSocket upgrade a bound host answers: 101 on its one path and then the
// little line protocol a caller passes frames with - one line in, and "the service read
// <that line>" back. It is what shows an upgrade crossing the airlock: the request is decided
// and swapped like any other, and once this has answered 101 the proxy joins the two
// connections and the bytes pass both ways until either side closes.
//
// Past the 101 it says nothing about an error: the connection ends when the caller walks away
// or the proxy's idle limit closes it, and each caller reads the frames - or their absence -
// from its own side.
type UpgradeStand struct {
	options UpgradeOptions
}

// NewUpgradeStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewUpgradeStand(o UpgradeOptions) *UpgradeStand { return &UpgradeStand{options: o} }

// Path is the path this stand answers an upgrade at.
func (u *UpgradeStand) Path() string {
	if u.options.Path == "" {
		return "/socket"
	}
	return u.options.Path
}

// Answer answers one upgrade, and false for every request on another path.
func (u *UpgradeStand) Answer(w http.ResponseWriter, r *http.Request, seen Request) bool {
	if seen.Path != u.Path() {
		return false
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "the stand-in service cannot be taken over", http.StatusInternalServerError)
		return true
	}
	if r.Header.Get("Upgrade") != "websocket" {
		http.Error(w, "the stand-in service was sent no Upgrade header", http.StatusBadRequest)
		return true
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, "the stand-in service could not hijack: "+err.Error(), http.StatusInternalServerError)
		return true
	}
	defer conn.Close()
	if _, err := buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		return true
	}
	if err := buffered.Flush(); err != nil {
		return true
	}
	frame, err := buffered.ReadString('\n')
	if err != nil {
		return true
	}
	if _, err := buffered.WriteString("the service read " + strings.TrimSpace(frame) + "\n"); err != nil {
		return true
	}
	_ = buffered.Flush()
	return true
}

// DispatchIssue is one issue a DispatchStand holds.
type DispatchIssue struct {
	// Key is the issue's own key, the {key} every issue route names it by.
	Key string
	// Project, Title and Status are the other fields the issue read answers of it. A reader of
	// these routes treats the status done as work that is over, and the broker's model judge
	// decides only a request naming an open issue of a project its requester's credential names,
	// so a fixture holding a done issue, or one of another project, is how a check drives those
	// cases. Project is the project's key, the part of Key before its hyphen for an issue of
	// Dispatch's.
	Project, Title, Status string
	// Spec and Plan are the markdown of the issue's spec document and of its plan document
	// (plan.md), and "" is an issue holding no such document: the artifact list answers no row
	// for its slug, as Dispatch answers an issue with no spec or no plan. A document the stand
	// holds is at version 1, and no review has approved it.
	Spec, Plan string
}

// DispatchAsk is one ask a DispatchStand holds, as the judge's third read answers it.
type DispatchAsk struct {
	// ID is the ask's own id, the {id} the read names it by, and IssueKey the issue it
	// belongs to.
	ID, IssueKey string
	// State is open, answered or resolved, as Dispatch holds one, and the judge decides on
	// an answered ask alone.
	State string
	// Question is what the person was asked and Options the labels it offered.
	Question string
	Options  []string
	// AnsweredBy is the login of the person who answered, Selected the option labels they
	// chose and Text what they wrote. All three are empty for an ask nobody has answered,
	// which the answer then carries as null.
	AnsweredBy string
	Selected   []string
	Text       string
}

// DispatchOptions is the fixture a DispatchStand answers from.
type DispatchOptions struct {
	// Issues are the issues it holds. A key none of them carries is 404 on every issue route.
	Issues []DispatchIssue
	// Asks are the asks it holds. An id none of them carries is 404 on the ask route.
	Asks []DispatchAsk
}

// DispatchStand is the reads the broker's model judge makes of Dispatch: GET
// /api/v1/issues/{key}, which answers the issue; GET /api/v2/issues/{key}/artifacts with
// slug=spec or slug=plan-md and include=text, which answers that issue's spec or plan document
// with its approval; GET /api/v2/issues/{key}/asks, which answers the asks on the issue in the
// state its state names (all when it names none); and GET /api/v1/asks/{id}, which answers one
// ask. It also answers GET /api/v1/issues/{key}/artifacts/spec/text, the spec read the judge of a
// release whose broker judges in its own process makes, which Dispatch still serves: the
// document's markdown, token, unsettled and version, and 404 ARTIFACT_NOT_FOUND for an issue with
// no spec. Each v2 list answers the page its limit and offset name, as {items, total, limit, offset},
// and refuses a limit past 20 with include=text 400 INVALID_LIMIT, as Dispatch does
// (api.includedPageMax). It answers all of them from a fixture, since a Dispatch of its own would
// want Postgres and a sign-in, and it keeps the one thing of the real API a fixture could quietly
// lose: a request carrying no bearer is refused 401 before any route is read
// (api.requireAuthenticated), so a caller that presented no token reads that refusal rather than
// an issue.
//
// Each answer carries the fields of the real one that a reader of those routes reads — key,
// project, title and status of api.getIssue's issue; the name, markdown, version and approval of
// api.artifactV2's document row; the id, issue, state, question, options and answer of
// api.getAsk's ask, which the issue's asks list answers as its rows — and none of the
// artifacts, children, open asks, progress, replies, edits and followers those reads also
// answer: a caller that needs one of those is reading a route this stand does not stand in for.
type DispatchStand struct {
	issues map[string]DispatchIssue
	asks   map[string]DispatchAsk
}

// NewDispatchStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewDispatchStand(o DispatchOptions) *DispatchStand {
	issues := make(map[string]DispatchIssue, len(o.Issues))
	for _, issue := range o.Issues {
		issues[issue.Key] = issue
	}
	asks := make(map[string]DispatchAsk, len(o.Asks))
	for _, ask := range o.Asks {
		asks[ask.ID] = ask
	}
	return &DispatchStand{issues: issues, asks: asks}
}

// Answer is Dispatch's answer to the judge's reads, and false for every other request, which
// leaves the service its own body: a caller that asked for a route this stand does not serve has
// not asked Dispatch anything.
func (d *DispatchStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	name, kind, ok := dispatchRoute(seen)
	if !ok {
		return false
	}
	token, bearer := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
	if !bearer || token == "" {
		dispatchError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "the stand-in Dispatch takes a bearer token")
		return true
	}
	if kind == dispatchAskRoute {
		ask, held := d.asks[name]
		if !held {
			dispatchError(w, http.StatusNotFound, "NOT_FOUND", "the stand-in Dispatch holds no ask "+name)
			return true
		}
		dispatchJSON(w, map[string]any{"ask": askBody(ask), "replies": []any{}})
		return true
	}
	issue, held := d.issues[name]
	if !held {
		dispatchError(w, http.StatusNotFound, "NOT_FOUND", "the stand-in Dispatch holds no issue "+name)
		return true
	}
	query, _ := url.ParseQuery(seen.Query)
	if limit, err := strconv.Atoi(query.Get("limit")); err == nil && query.Get("include") == "text" && limit > includedPageMax {
		dispatchError(w, http.StatusBadRequest, "INVALID_LIMIT", "limit must be one integer from 1 to 20 with include=text, which renders each listed row")
		return true
	}
	switch kind {
	case dispatchSpecTextRoute:
		if issue.Spec == "" {
			dispatchError(w, http.StatusNotFound, "ARTIFACT_NOT_FOUND", "the stand-in Dispatch holds no spec document of issue "+name)
			return true
		}
		dispatchJSON(w, map[string]any{"markdown": issue.Spec, "token": "sha256:the-stand-in-document-token", "unsettled": false, "version": 1})
	case dispatchDocumentsRoute:
		markdown := map[string]string{"spec": issue.Spec, "plan-md": issue.Plan}[query.Get("slug")]
		items := []any{}
		if markdown != "" {
			items = append(items, documentBody(issue.Key, query.Get("slug"), markdown))
		}
		dispatchJSON(w, listPage(items, query))
	case dispatchAsksRoute:
		rows := []any{}
		state := query.Get("state")
		for _, id := range slices.Sorted(maps.Keys(d.asks)) {
			if ask := d.asks[id]; ask.IssueKey == issue.Key && (state == "" || state == "all" || ask.State == state) {
				rows = append(rows, askBody(ask))
			}
		}
		dispatchJSON(w, listPage(rows, query))
	default:
		dispatchJSON(w, map[string]any{"key": issue.Key, "project": issue.Project, "title": issue.Title, "status": issue.Status})
	}
	return true
}

// includedPageMax is the largest page a v2 list answers with include=text, which renders each
// listed row whole (api.includedPageMax), and the page it answers when the read names no limit.
const includedPageMax = 20

// listPage is the page of items a v2 list answers for query's limit and offset: 50 items when it
// names no limit (includedPageMax with include=text), and from the start when it names no offset.
func listPage(items []any, query url.Values) map[string]any {
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 {
		limit = 50
		if query.Get("include") == "text" {
			limit = includedPageMax
		}
	}
	offset, err := strconv.Atoi(query.Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	page := items[min(offset, len(items)):min(offset+limit, len(items))]
	return map[string]any{"items": page, "total": len(items), "limit": limit, "offset": offset}
}

// dispatchJSON writes body as a 200 answer.
func dispatchJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// documentBody is one document of an issue as the artifact list's row answers it with
// include=text: at version 1, and in draft, since no review has approved it.
func documentBody(key, slug, markdown string) map[string]any {
	name := map[string]string{"spec": "spec.md", "plan-md": "plan.md"}[slug]
	return map[string]any{
		"issue_key": key, "slug": slug, "name": name, "kind": "doc",
		"markdown": markdown, "version": 1, "token": "sha256:the-stand-in-document-token", "unsettled": false,
		"approval": map[string]any{"state": "draft", "latest_version": 1},
	}
}

// askBody is one ask as the read answers it: the options as the labelled objects the API sends,
// and the answer as an object or as null, since an ask nobody has answered carries no answer.
func askBody(ask DispatchAsk) map[string]any {
	options := make([]any, 0, len(ask.Options))
	for _, label := range ask.Options {
		options = append(options, map[string]any{"label": label})
	}
	body := map[string]any{
		"id": ask.ID, "issue_key": ask.IssueKey, "state": ask.State,
		"kind": "question", "question": ask.Question, "options": options, "answer": nil,
	}
	if ask.AnsweredBy != "" {
		selected := ask.Selected
		if selected == nil {
			selected = []string{}
		}
		body["answer"] = map[string]any{
			"user": ask.AnsweredBy, "selected": selected, "text": ask.Text,
			"at": "2026-01-01T00:00:00Z",
		}
	}
	return body
}

// The routes this stand serves, which dispatchRoute tells apart.
const (
	dispatchIssueRoute = iota
	dispatchSpecTextRoute
	dispatchDocumentsRoute
	dispatchAsksRoute
	dispatchAskRoute
)

// dispatchRoute reads which of the routes a request is and the issue key or ask id it names: the
// issue read itself, the list of that issue's documents, the asks on that issue, and one ask. All
// are GETs, and every other request is no route of this stand's.
func dispatchRoute(seen Request) (name string, kind int, ok bool) {
	if seen.Method != http.MethodGet {
		return "", 0, false
	}
	if id, found := strings.CutPrefix(seen.Path, "/api/v1/asks/"); found {
		return id, dispatchAskRoute, id != "" && !strings.Contains(id, "/")
	}
	if rest, found := strings.CutPrefix(seen.Path, "/api/v2/issues/"); found {
		if key, found := strings.CutSuffix(rest, "/asks"); found {
			return key, dispatchAsksRoute, key != "" && !strings.Contains(key, "/")
		}
		key, found := strings.CutSuffix(rest, "/artifacts")
		return key, dispatchDocumentsRoute, found && key != "" && !strings.Contains(key, "/")
	}
	rest, found := strings.CutPrefix(seen.Path, "/api/v1/issues/")
	if key, text := strings.CutSuffix(rest, "/artifacts/spec/text"); found && text {
		return key, dispatchSpecTextRoute, key != "" && !strings.Contains(key, "/")
	}
	return rest, dispatchIssueRoute, found && rest != "" && !strings.Contains(rest, "/")
}

// dispatchError is a refusal in the shape the API writes one (api.writeError), so a caller that
// reads the code out of a refusal reads the same field here.
func dispatchError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "code": code})
}

// MetadataOptions is what a MetadataStand answers with.
type MetadataOptions struct {
	// Token is the identity token every ask is answered with, and "" is a stand-in token of
	// its own.
	Token string
}

// MetadataStand is the Compute Engine metadata server a machine reads its own Google identity
// token from (internal/googleidentity): GET
// /computeMetadata/v1/instance/service-accounts/default/identity, answered with the token as
// the whole of the body, and answered only for a request carrying Metadata-Flavor: Google,
// which the real server refuses a request without. The audience asked for rides in the query,
// which the Service records, so a check reads back which audience a caller minted for.
//
// That is the whole of what that reader asks of a metadata server, so pointing GCE_METADATA_HOST
// at one of these is what lets a local stack run the production credential path itself rather
// than a test-only setting standing beside it.
type MetadataStand struct {
	options MetadataOptions
}

// NewMetadataStand builds one. Install it with Service.AnswerWith(stand.Answer).
func NewMetadataStand(o MetadataOptions) *MetadataStand { return &MetadataStand{options: o} }

// metadataIdentityPath is where the instance's default service account's identity token is
// minted, the path internal/googleidentity asks for.
const metadataIdentityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"

// Answer is the metadata server's answer to one identity token, and false for every other
// request, which leaves the service its own body.
func (m *MetadataStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	if seen.Path != metadataIdentityPath {
		return false
	}
	if seen.Header.Get("Metadata-Flavor") != "Google" {
		http.Error(w, "the stand-in metadata server takes the header Metadata-Flavor: Google", http.StatusForbidden)
		return true
	}
	token := m.options.Token
	if token == "" {
		token = "the-stand-in-google-identity-token"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, token)
	return true
}
