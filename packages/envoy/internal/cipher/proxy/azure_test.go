// packages/envoy/internal/cipher/proxy/azure_test.go
//
// The exchange way, end to end: the exchange the broker makes itself at the stand-in token
// endpoint, the placeholder access token the command is answered, the swap of the real token
// into a later request, and the second pod that holds no token of its own and exchanges for
// itself. The stand-in plays both parts of the bound host - the token endpoint and the API
// service - because that is the shape of the design: the proxy reads one of them and streams
// the other.
package proxy

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	airlockslot "github.com/sjawhar/envoy/internal/cipher/slot"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The azure-login secret behind the airlock: the federated token the broker holds, the
// placeholder the command holds in its place, the application and tenant its document names,
// and what the exchange asks for.
const (
	azureName          = "AZURE_ADMIN"
	azureTenantID      = "the-tenant-id"
	azureTokenPath     = "/" + azureTenantID + "/oauth2/v2.0/token"
	azureScope         = "https://management.example.com/.default"
	azureClientID      = "11111111-2222-3333-4444-555555555555"
	azureRealFederated = "the.real.federated-token"
	azureRealAccess    = "the-real-access-token"
	azureNextAccess    = "the-second-real-access-token"
	azureRealIDToken   = "the-real-id-token"
	azureLifetime      = 3599
)

var azureFederatedPlaceholder = placeholder.Prefix + "azureFederatedazureFederated0001"

// azureRules is the airlock's rules of an azure-login secret: the azure kind on the one host,
// whose one way is exchange and whose access token travels in Authorization as every other token
// does, and the secret's name bound to it by way of exchange.
func azureRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: "azure", Hosts: []string{boundHost}, Headers: []string{"authorization"}, Ways: []string{proxyrules.WayExchange}}},
		Names: []proxyrules.Binding{{Name: azureName, Kind: "azure", Way: proxyrules.WayExchange}},
	}
}

// newAzureRig is newAzureRuledRig under azureRules.
func newAzureRig(t *testing.T, o Options) (*rig, *proxyrulestest.MicrosoftStand) {
	t.Helper()
	return newAzureRuledRig(t, azureRules(), o)
}

// newAzureRuledRig is the rig with the azure-login secret as the grant's one name, under rules,
// and the stand-in token endpoint behind the bound host: the stand-in package's Microsoft
// endpoint, which answers an exchange that carries the real federated token and records each form
// it was sent. It answers token requests alone, so the same service plays the API these rows then
// call with the access token: that is the shape of the design, since the proxy reads one of them
// and streams the other. The bound host is the token authority, unless the row names another.
func newAzureRuledRig(t *testing.T, rules proxyrules.Rules, o Options) (*rig, *proxyrulestest.MicrosoftStand) {
	t.Helper()
	if o.AzureAuthority == "" {
		o.AzureAuthority = boundHost
	}
	r := newRuledRig(t, rules, o)
	r.grants.connections[azureFederatedPlaceholder] = requests.AirlockConnection{
		GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{
			azureName: {Type: "azure-login", Slots: map[string]string{airlockslot.AzureFederated: azureFederatedPlaceholder}},
		},
	}
	// No expiry on the federated token itself: what these rows are about is the life of the
	// access token the proxy exchanges it for, which is the endpoint's own expires_in. The
	// application and tenant are the document's, which every exchange is held to.
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		azureName: {
			Type:  "azure-login",
			Slots: map[string]string{airlockslot.AzureFederated: azureRealFederated},
			Azure: secrets.AzureLoginValue{TenantID: azureTenantID, ClientID: azureClientID},
		},
	})
	// One token for every exchange, as a real endpoint answers one identity's calls: a row
	// about a second token says so itself. The endpoint takes the real federated token as its
	// assertion and refuses any other, as Microsoft refuses an assertion that is not the
	// application's.
	stand := proxyrulestest.NewMicrosoftStand(proxyrulestest.MicrosoftOptions{
		Tokens:    []string{azureRealAccess},
		IDToken:   azureRealIDToken,
		Assertion: azureRealFederated,
		Lifetime:  azureLifetime * time.Second,
	})
	r.answerWith(stand.Answer)
	return r, stand
}

// tokenRequest is one token request a command makes: the form az and the azure-identity library
// send, with the client_assertion the caller names.
func tokenRequest(t *testing.T, r *rig, client *http.Client, assertion string) (*http.Response, string) {
	t.Helper()
	return tokenRequestAt(t, r, client, azureTokenPath, tokenForm(assertion))
}

// tokenForm is the form az and the azure-identity library send, as the document's application
// and for azureScope, with the client_assertion the caller names. A row about another field
// writes that field over it.
func tokenForm(assertion string) url.Values {
	return url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {azureClientID},
		"scope":                 {azureScope},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
	}
}

// tokenRequestAt is one token request with the form given, to the token endpoint path given.
func tokenRequestAt(t *testing.T, r *rig, client *http.Client, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	return r.do(client, http.MethodPost, "https://"+boundHost+path, form.Encode(),
		"Content-Type", "application/x-www-form-urlencoded")
}

// placeholderTokenOf reads the access token out of the answer the command was given and fails t
// unless the answer is Microsoft's own shape with a placeholder where the token was.
func placeholderTokenOf(t *testing.T, body string) string {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("the answer to the exchange is no JSON object: %q", body)
	}
	token, _ := answer["access_token"].(string)
	if !strings.HasPrefix(token, placeholder.Prefix) {
		t.Fatalf("the answer's access_token = %q; want a placeholder", token)
	}
	if answer["token_type"] != "Bearer" || answer["expires_in"] != float64(azureLifetime) {
		t.Errorf("the answer = %v; want the endpoint's own token_type and expires_in", answer)
	}
	for _, never := range []string{azureRealAccess, azureNextAccess, azureRealIDToken, azureRealFederated} {
		if strings.Contains(body, never) {
			t.Fatalf("the answer carries a real token: %q", body)
		}
	}
	if _, held := answer["id_token"]; held {
		t.Errorf("the answer carries an id_token: %v; want every other token of the endpoint's answer left out", answer)
	}
	return token
}

// TestAnAzureTokenRequestIsExchangedByTheBrokerAndItsTokenSwappedIn: the command's assertion is
// a placeholder, the exchange the endpoint sees carries the real federated token, the command
// is answered a placeholder access token, and the request it then makes with that placeholder
// reaches the service carrying the real access token - from the token this pod already holds,
// so one exchange serves both.
func TestAnAzureTokenRequestIsExchangedByTheBrokerAndItsTokenSwappedIn(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	answer, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the exchange answered %d %q; want 200", answer.StatusCode, body)
	}
	placeholder := placeholderTokenOf(t, body)

	exchanges := stand.Exchanges()
	if len(exchanges) != 1 {
		t.Fatalf("the endpoint was sent %d exchanges; want one", len(exchanges))
	}
	if got := exchanges[0].Get("client_assertion"); got != azureRealFederated {
		t.Fatalf("the endpoint was sent the assertion %q; want the real federated token", got)
	}
	if exchanges[0].Get("scope") != azureScope || exchanges[0].Get("client_id") != azureClientID {
		t.Errorf("the endpoint was sent %v; want the command's own scope and client_id", exchanges[0])
	}
	if mints := r.grants.accessMints(); mints != 1 {
		t.Errorf("the broker was asked for %d access placeholders; want one", mints)
	}

	// A later connection, which is what a command makes: the token endpoint and the API are
	// different hosts in production, and the placeholder this mints reaches a connection opened
	// after it, as the broker's own row does.
	r.get(r.client(azureFederatedPlaceholder), "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+placeholder)
	seen := r.requests()
	if len(seen) != 2 {
		t.Fatalf("the host saw %d calls; want the exchange and the API call", len(seen))
	}
	if got, want := seen[1].Header.Get("Authorization"), "Bearer "+azureRealAccess; got != want {
		t.Fatalf("the service saw Authorization %q; want %q", got, want)
	}
	if later := stand.Exchanges(); len(later) != 1 {
		t.Errorf("the endpoint was sent %d exchanges; want the one, since this pod holds the token", len(later))
	}
}

// TestASecondPodExchangesTheSlotForItself: the proxy runs in several pods and a command's
// connections are spread over them, so the pod that serves a request carrying an access
// placeholder is not the pod that minted it. That pod does the exchange for itself from what
// the slot carries - the endpoint, the scope and the application - and swaps the same real
// token in.
func TestASecondPodExchangesTheSlotForItself(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	_, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	placeholder := placeholderTokenOf(t, body)

	second := secondPod(t, r)
	r.get(r.clientAt(second, azureFederatedPlaceholder), "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+placeholder)

	seen := r.requests()
	if len(seen) != 3 {
		t.Fatalf("the host saw %d calls; want the first pod's exchange, the second pod's, and the API call", len(seen))
	}
	if got, want := seen[2].Header.Get("Authorization"), "Bearer "+azureRealAccess; got != want {
		t.Fatalf("the service saw Authorization %q; want %q, the token the second pod exchanged for itself", got, want)
	}
	exchanges := stand.Exchanges()
	if len(exchanges) != 2 {
		t.Fatalf("the endpoint was sent %d exchanges; want one per pod", len(exchanges))
	}
	if got := exchanges[1].Get("client_assertion"); got != azureRealFederated {
		t.Errorf("the second pod's exchange carried the assertion %q; want the real federated token", got)
	}
	if got, want := exchanges[1].Get("scope"), azureScope; got != want {
		t.Errorf("the second pod asked for the scope %q; want %q, the one the slot carries", got, want)
	}
	if got, want := exchanges[1].Get("client_id"), azureClientID; got != want {
		t.Errorf("the second pod exchanged as %q; want %q, the application the slot carries", got, want)
	}
	if mints := r.grants.accessMints(); mints != 1 {
		t.Errorf("the broker was asked for %d access placeholders; want the one the first pod minted", mints)
	}
}

// secondPod is another broker pod: a Server of its own, with a cache of its own and no token in
// it, given the same grants - and with them the same rules - and the same way out as the rig's.
// It answers the address this returns.
func secondPod(t *testing.T, r *rig) string {
	t.Helper()
	second := New(Options{
		Grants:         r.grants,
		CA:             r.authority,
		Log:            slog.New(r.logs),
		Dial:           r.dial,
		Clock:          r.proxy.clock,
		Resolve:        r.resolve,
		UpstreamRoots:  r.service.Authority().Pool(),
		AzureAuthority: r.proxy.azureAuthority,
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the second pod's proxy port: %v", err)
	}
	go func() {
		if err := second.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("the second pod stopped serving: %v", err)
		}
	}()
	t.Cleanup(func() {
		second.Shutdown(testwait.Context(t))
	})
	return listener.Addr().String()
}

// TestATokenRequestWithoutThisGrantsPlaceholderIsRefused: an assertion that is not the
// placeholder is a credential the command holds of its own, and the airlock carries no such
// thing - nothing reaches the endpoint.
func TestATokenRequestWithoutThisGrantsPlaceholderIsRefused(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	answer, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), "an.assertion.of.its.own")
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "client_assertion is not this grant's placeholder") {
		t.Fatalf("the token request answered %d %q; want 403 naming the assertion it refused", answer.StatusCode, body)
	}
	if sent := stand.Exchanges(); len(sent) != 0 {
		t.Fatalf("the endpoint was sent %d exchanges; want none", len(sent))
	}
	if mints := r.grants.accessMints(); mints != 0 {
		t.Errorf("the broker was asked for %d access placeholders; want none", mints)
	}
}

// TestAnExchangeTheEndpointRefusesKeepsItsStatus: the command has to read the endpoint's own
// verdict - an application that may not have that scope answers 400, not a proxy error - and
// the words name the exchange, so an operator reading them knows which call failed.
func TestAnExchangeTheEndpointRefusesKeepsItsStatus(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	stand.Refuse(http.StatusBadRequest)
	answer, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	if answer.StatusCode != http.StatusBadRequest {
		t.Fatalf("the exchange answered %d %q; want the endpoint's own 400", answer.StatusCode, body)
	}
	if !strings.Contains(body, "the token endpoint refused the exchange of this grant's federated token") {
		t.Fatalf("the exchange answered %q; want words naming the exchange", body)
	}
	if sent := stand.Exchanges(); len(sent) != 1 {
		t.Errorf("the endpoint was sent %d exchanges; want the one it refused", len(sent))
	}
	if mints := r.grants.accessMints(); mints != 0 {
		t.Errorf("the broker minted %d access placeholders for a refused exchange; want none", mints)
	}
}

// TestAnAccessTokenNearItsExpiryIsExchangedAgain: a call the proxy carries can run for minutes,
// so a token within mintAgainBefore of its expiry is exchanged again rather than handed to a
// call that then fails on it - the same rule a minted value follows.
func TestAnAccessTokenNearItsExpiryIsExchangedAgain(t *testing.T) {
	fake := clocktest.New(time.Now())
	r, stand := newAzureRig(t, Options{Clock: fake})
	// A token of its own for the second exchange, so what leaves says which exchange it came
	// from.
	stand.Answers(azureRealAccess, azureNextAccess)
	_, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	placeholder := placeholderTokenOf(t, body)
	client := r.client(azureFederatedPlaceholder)

	// Well inside the token's life: the one this pod holds.
	fake.Advance(time.Hour - 10*time.Minute)
	r.get(client, "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+placeholder)
	seen := r.requests()
	if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer "+azureRealAccess; got != want {
		t.Fatalf("the service saw Authorization %q; want %q, the token this pod holds", got, want)
	}
	if sent := stand.Exchanges(); len(sent) != 1 {
		t.Fatalf("the endpoint was sent %d exchanges; want the one, since the token is not near its expiry", len(sent))
	}

	// Within five minutes of the expiry: exchanged again, and the new token is what leaves.
	fake.Advance(6 * time.Minute)
	r.get(client, "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+placeholder)
	seen = r.requests()
	if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer "+azureNextAccess; got != want {
		t.Fatalf("the service saw Authorization %q; want %q, the token of the second exchange", got, want)
	}
	if sent := stand.Exchanges(); len(sent) != 2 {
		t.Fatalf("the endpoint was sent %d exchanges; want a second one for the token about to end", len(sent))
	}
	if mints := r.grants.accessMints(); mints != 1 {
		t.Errorf("the broker was asked for %d access placeholders; want the one, since the scope is the same", mints)
	}
}

// TestAnAccessSlotCarriesTheExchangeItWasMadeFor: the slot is what a pod that holds no token
// reads the exchange out of, so what it carries - and that it carries it unambiguously - is the
// whole of the two-pod case.
func TestAnAccessSlotCarriesTheExchangeItWasMadeFor(t *testing.T) {
	made := azureExchange{Endpoint: "https://" + boundHost + azureTokenPath, Scope: azureScope, ClientID: azureClientID}
	slot := azureAccessSlot(made)
	if !strings.HasPrefix(slot, airlockslot.AzureAccessPrefix) {
		t.Fatalf("the slot %q does not open with %q", slot, airlockslot.AzureAccessPrefix)
	}
	if !isAzureAccessSlot(slot) {
		t.Fatalf("%q does not read as an access slot", slot)
	}
	if again := azureAccessSlot(made); again != slot {
		t.Fatalf("one exchange encoded to %q and then to %q; want one slot, so two pods name one", slot, again)
	}
	read, ok := azureExchangeOf(slot)
	if !ok || read != made {
		t.Fatalf("the slot read back as %+v, %v; want %+v", read, ok, made)
	}
	for _, no := range []string{"value", airlockslot.AzureFederated, airlockslot.AzureAccessPrefix + "not base64url!", airlockslot.AzureAccessPrefix + "e30"} {
		if read, ok := azureExchangeOf(no); ok {
			t.Errorf("%q read as the exchange %+v; want no exchange", no, read)
		}
	}
}

// TestARereadOfAnAzureNameDropsItsAccessTokens: a reread of an azure-login name moves its
// federated token to a new version, so the access tokens this pod exchanged for the old one go
// with it (DropName), and the next call carrying the access placeholder exchanges again. The
// control is in the same test: a second call with no reread between makes no new exchange, so
// the exchange after the reread is the reread's doing.
func TestARereadOfAnAzureNameDropsItsAccessTokens(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	_, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
	placeholder := placeholderTokenOf(t, body)
	client := r.client(azureFederatedPlaceholder)
	call := func(what string) {
		t.Helper()
		r.get(client, "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+placeholder)
		seen := r.requests()
		if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer "+azureRealAccess; got != want {
			t.Fatalf("%s: the service saw Authorization %q; want %q", what, got, want)
		}
	}

	call("the first call")
	call("a second call with no reread between")
	if sent := stand.Exchanges(); len(sent) != 1 {
		t.Fatalf("the endpoint was sent %d exchanges before any reread; want the one, since this pod holds the token", len(sent))
	}

	r.proxy.DropName(azureName)
	call("the call after the reread")
	if sent := stand.Exchanges(); len(sent) != 2 {
		t.Fatalf("the endpoint was sent %d exchanges; want a second one, since the reread dropped the token this pod held", len(sent))
	}
}

// TestAnAccessSlotIsTheStringMainWrites: an access slot is a key of airlock_placeholders
// (migration 0031) and a name every pod reads, the pods of the release before a change and of
// the one after it alike during a rollout, so these strings change only with a migration of
// every stored access slot. They are the strings main writes at 50452754a028, whose
// azureExchange and azureAccessSlot this test first ran green against: a v2.0 exchange with a
// scope, and a v1 exchange with a resource, which is where an order of the fields shows. A
// round trip of the encoder alone (TestAnAccessSlotCarriesTheExchangeItWasMadeFor) passes under
// any order.
func TestAnAccessSlotIsTheStringMainWrites(t *testing.T) {
	for _, row := range []struct {
		name string
		x    azureExchange
		want string
	}{
		{
			name: "a v2.0 exchange with a scope",
			x:    azureExchange{Endpoint: "https://login.microsoftonline.com/tenant-a/oauth2/v2.0/token", Scope: "https://management.azure.com/.default", ClientID: "client-a"},
			want: "azure-access:eyJlbmRwb2ludCI6Imh0dHBzOi8vbG9naW4ubWljcm9zb2Z0b25saW5lLmNvbS90ZW5hbnQtYS9vYXV0aDIvdjIuMC90b2tlbiIsInNjb3BlIjoiaHR0cHM6Ly9tYW5hZ2VtZW50LmF6dXJlLmNvbS8uZGVmYXVsdCIsImNsaWVudF9pZCI6ImNsaWVudC1hIn0",
		},
		{
			name: "a v1 exchange with a resource",
			x:    azureExchange{Endpoint: "https://login.microsoftonline.com/tenant-a/oauth2/token", ClientID: "client-a", Resource: "https://management.azure.com/"},
			want: "azure-access:eyJlbmRwb2ludCI6Imh0dHBzOi8vbG9naW4ubWljcm9zb2Z0b25saW5lLmNvbS90ZW5hbnQtYS9vYXV0aDIvdG9rZW4iLCJzY29wZSI6IiIsImNsaWVudF9pZCI6ImNsaWVudC1hIiwicmVzb3VyY2UiOiJodHRwczovL21hbmFnZW1lbnQuYXp1cmUuY29tLyJ9",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := azureAccessSlot(row.x); got != row.want {
				t.Errorf("the slot is %q, the JSON %s; want %q, the JSON %s", got, slotJSON(got), row.want, slotJSON(row.want))
			}
			if read, ok := azureExchangeOf(row.want); !ok || read != row.x {
				t.Errorf("%q, the JSON %s, read back as %+v, %v; want %+v", row.want, slotJSON(row.want), read, ok, row.x)
			}
		})
	}
}

// slotJSON is the JSON an access slot carries after its prefix, as a failure prints it.
func slotJSON(s string) string {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, airlockslot.AzureAccessPrefix))
	if err != nil {
		return "(no base64url: " + err.Error() + ")"
	}
	return string(decoded)
}

// TestAnAccessPlaceholderTheBrokerDoesNotKnowIsRefused: a request carrying a placeholder whose
// slot names no exchange reaches no service, because there is nothing to exchange for it.
func TestAnAccessPlaceholderTheBrokerDoesNotKnowIsRefused(t *testing.T) {
	r, stand := newAzureRig(t, Options{})
	brokenSlot := airlockslot.AzureAccessPrefix + "not-the-encoding"
	strange := placeholder.Prefix + "strangeAccessStrangeAccess000001"
	r.grants.connections[azureFederatedPlaceholder].Names[azureName].Slots[brokenSlot] = strange
	answer, body := r.get(r.client(azureFederatedPlaceholder), "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+strange)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "names no exchange this broker made") {
		t.Fatalf("the call answered %d %q; want 403 naming the slot it could not read", answer.StatusCode, body)
	}
	if sent := stand.Exchanges(); len(sent) != 0 {
		t.Fatalf("the endpoint was sent %d exchanges; want none", len(sent))
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service was sent %d calls; want none", len(seen))
	}
}
