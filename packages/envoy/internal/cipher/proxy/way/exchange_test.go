// packages/envoy/internal/cipher/proxy/way/exchange_test.go
//
// The exchange row's code: the bound on every exchange (copied from proxy with its rows), the
// access slot and the strings main writes for it (copied from proxy), the token request it claims,
// the assertion it refuses before any call, and the access tokens of one name a reread drops.
package way

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	airlockslot "github.com/sjawhar/envoy/internal/cipher/slot"
)

// The azure-login secret behind the airlock: the application and tenant its document names, and
// what the exchange asks for, as proxy's azure tests write them.
const (
	azureName          = "AZURE_ADMIN"
	azureTenantID      = "the-tenant-id"
	azureTokenPath     = "/" + azureTenantID + "/oauth2/v2.0/token"
	azureScope         = "https://management.example.com/.default"
	azureClientID      = "11111111-2222-3333-4444-555555555555"
	azureOtherTenantID = "another-tenant-id"
	azureAuthorityHost = "login.example.net"
	azureRealFederated = "the.real.federated-token"
)

var azureFederatedPlaceholder = placeholder.Prefix + "azureFederatedazureFederated0001"

// TestAzureBoundReadsTheWholePathAndTheDocumentsOwnIDs: the bound itself, on what no request
// through the proxy reaches it with. A dot segment the decision refuses first in a command's own
// request, but a slot's endpoint never passes the decision; a document that names no tenant or
// no application the release refuses to split, and the bound holds an exchange to no empty id
// all the same; and a host is the authority's only when it is that host exactly, with no port.
func TestAzureBoundReadsTheWholePathAndTheDocumentsOwnIDs(t *testing.T) {
	app := secrets.AzureLoginValue{TenantID: azureTenantID, ClientID: azureClientID}
	one := []string{azureClientID}
	for _, row := range []struct {
		name      string
		authority string
		app       secrets.AzureLoginValue
		host      string
		clientIDs []string
		path      string
		// field is the field the refusal names, "" for an exchange the bound lets through.
		field string
	}{
		{"the v2.0 endpoint of the document's tenant", boundHost, app, boundHost, one, azureTokenPath, ""},
		{"the v1 endpoint of the document's tenant", boundHost, app, boundHost, one, "/" + azureTenantID + "/oauth2/token", ""},
		{"another tenant behind the document's own and a dot segment", boundHost, app, boundHost, one, "/" + azureTenantID + "/../" + azureOtherTenantID + "/oauth2/v2.0/token", "tenant"},
		{"a segment before the document's tenant", boundHost, app, boundHost, one, "/" + azureOtherTenantID + "/" + azureTenantID + "/oauth2/v2.0/token", "tenant"},
		{"the document's tenant in another case", boundHost, app, boundHost, one, "/" + strings.ToUpper(azureTenantID) + "/oauth2/v2.0/token", "tenant"},
		{"another endpoint of the document's tenant", boundHost, app, boundHost, one, "/" + azureTenantID + "/oauth2/v2.0/devicecode", "tenant"},
		{"no client_id", boundHost, app, boundHost, nil, azureTokenPath, "client_id"},
		{"a document that names no application", boundHost, secrets.AzureLoginValue{TenantID: azureTenantID}, boundHost, []string{""}, azureTokenPath, "client_id"},
		{"a document that names no tenant", boundHost, secrets.AzureLoginValue{ClientID: azureClientID}, boundHost, one, "//oauth2/v2.0/token", "tenant"},
		{"another host", azureAuthorityHost, app, boundHost, one, azureTokenPath, "host"},
		{"the authority's host on another port", boundHost, app, boundHost + ":8443", one, azureTokenPath, "host"},
		{"a host that ends with the authority's", boundHost, app, "login." + boundHost, one, azureTokenPath, "host"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := azureBound(azureName, row.authority, row.app, row.host, row.clientIDs, row.path)
			if row.field == "" {
				if err != nil {
					t.Fatalf("azureBound = %v; want the exchange let through", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("azureBound let the exchange through; want a refusal naming %s", row.field)
			}
			if words := err.Error(); !strings.Contains(words, azureName) || !strings.Contains(words, row.field) ||
				strings.Contains(words, azureTenantID) || strings.Contains(words, azureClientID) || strings.Contains(words, azureOtherTenantID) ||
				strings.Contains(words, boundHost) || strings.Contains(words, azureAuthorityHost) {
				t.Errorf("azureBound = %q; want the entry and the field named and no id or host of the document's, the authority's or the request's", words)
			}
		})
	}
}

// TestAnAccessSlotCarriesTheExchangeItWasMadeFor: the slot is what a pod that holds no token
// reads the exchange out of, so what it carries - and that it carries it unambiguously - is the
// whole of the two-pod case.
func TestAnAccessSlotCarriesTheExchangeItWasMadeFor(t *testing.T) {
	made := Exchange{Endpoint: "https://" + boundHost + azureTokenPath, Scope: azureScope, ClientID: azureClientID}
	slot := AccessSlot(made)
	if !strings.HasPrefix(slot, airlockslot.AzureAccessPrefix) {
		t.Fatalf("the slot %q does not open with %q", slot, airlockslot.AzureAccessPrefix)
	}
	if !isAzureAccessSlot(slot) {
		t.Fatalf("%q does not read as an access slot", slot)
	}
	if again := AccessSlot(made); again != slot {
		t.Fatalf("one exchange encoded to %q and then to %q; want one slot, so two pods name one", slot, again)
	}
	read, ok := exchangeOf(slot)
	if !ok || read != made {
		t.Fatalf("the slot read back as %+v, %v; want %+v", read, ok, made)
	}
	for _, no := range []string{"value", airlockslot.AzureFederated, airlockslot.AzureAccessPrefix + "not base64url!", airlockslot.AzureAccessPrefix + "e30"} {
		if read, ok := exchangeOf(no); ok {
			t.Errorf("%q read as the exchange %+v; want no exchange", no, read)
		}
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
		x    Exchange
		want string
	}{
		{
			name: "a v2.0 exchange with a scope",
			x:    Exchange{Endpoint: "https://login.microsoftonline.com/tenant-a/oauth2/v2.0/token", Scope: "https://management.azure.com/.default", ClientID: "client-a"},
			want: "azure-access:eyJlbmRwb2ludCI6Imh0dHBzOi8vbG9naW4ubWljcm9zb2Z0b25saW5lLmNvbS90ZW5hbnQtYS9vYXV0aDIvdjIuMC90b2tlbiIsInNjb3BlIjoiaHR0cHM6Ly9tYW5hZ2VtZW50LmF6dXJlLmNvbS8uZGVmYXVsdCIsImNsaWVudF9pZCI6ImNsaWVudC1hIn0",
		},
		{
			name: "a v1 exchange with a resource",
			x:    Exchange{Endpoint: "https://login.microsoftonline.com/tenant-a/oauth2/token", ClientID: "client-a", Resource: "https://management.azure.com/"},
			want: "azure-access:eyJlbmRwb2ludCI6Imh0dHBzOi8vbG9naW4ubWljcm9zb2Z0b25saW5lLmNvbS90ZW5hbnQtYS9vYXV0aDIvdG9rZW4iLCJzY29wZSI6IiIsImNsaWVudF9pZCI6ImNsaWVudC1hIiwicmVzb3VyY2UiOiJodHRwczovL21hbmFnZW1lbnQuYXp1cmUuY29tLyJ9",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := AccessSlot(row.x); got != row.want {
				t.Errorf("the slot is %q, the JSON %s; want %q, the JSON %s", got, slotJSON(got), row.want, slotJSON(row.want))
			}
			if read, ok := exchangeOf(row.want); !ok || read != row.x {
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

// TestClaimsTakesATokenRequestForTheFederatedSlot: a POST to a token endpoint is claimed for the
// federated slot, and any other request is handled for the slot the proxy chose.
func TestClaimsTakesATokenRequestForTheFederatedSlot(t *testing.T) {
	code := newExchange(boundHost)
	token := &Call{Request: httptest.NewRequest(http.MethodPost, "https://"+boundHost+azureTokenPath, nil), Slot: "value"}
	if slot, answers := code.Claims(token); slot != airlockslot.AzureFederated || !answers {
		t.Errorf("Claims of a token request = %q, %v; want %q, claimed", slot, answers, airlockslot.AzureFederated)
	}
	other := &Call{Request: httptest.NewRequest(http.MethodGet, "https://"+boundHost+"/v1/subscriptions", nil), Slot: "value"}
	if slot, answers := code.Claims(other); slot != "value" || answers {
		t.Errorf("Claims of GET /v1/subscriptions = %q, %v; want the call's slot, unclaimed", slot, answers)
	}
}

// countingUpstream is a token endpoint that counts the exchanges it is sent and answers each with
// a token of the scope it was asked for.
type countingUpstream struct {
	mu    sync.Mutex
	forms []url.Values
}

func (u *countingUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	u.mu.Lock()
	u.forms = append(u.forms, form)
	u.mu.Unlock()
	answer := `{"access_token":"access-for-` + form.Get("scope") + `","token_type":"Bearer","expires_in":3599}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

func (u *countingUpstream) sent() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.forms)
}

// azureCall is a Call of name's grant, whose document names the tenant and the application, on
// slot, with the proxy's lends wired to upstream.
func azureCall(name, slot string, upstream http.RoundTripper) *Call {
	return &Call{
		Request:   httptest.NewRequest(http.MethodGet, "https://"+boundHost+"/v1/subscriptions", nil),
		Grant:     proxyrules.Grant{Secret: name},
		GrantID:   "grant-1",
		Slot:      slot,
		Authority: boundHost,
		LiveHosts: func() []string { return []string{boundHost} },
		Placeholders: map[string]string{
			airlockslot.AzureFederated: azureFederatedPlaceholder,
		},
		Secret: Secret{
			Slots: map[string]string{airlockslot.AzureFederated: azureRealFederated},
			Facts: map[string]string{airlockslot.FactTenantID: azureTenantID, airlockslot.FactClientID: azureClientID},
			Type:  "azure-login",
		},
		Now:      time.Now,
		Fresh:    func(expires time.Time) bool { return expires.IsZero() || time.Until(expires) >= 5*time.Minute },
		Upstream: upstream,
		Reason:   func(err error) string { return err.Error() },
		SlotPlaceholder: func(context.Context, string) (string, error) {
			return placeholder.Prefix + "accessAccessAccessAccessAccess01", nil
		},
		Minted: func(string, string) {},
	}
}

// TestAnswerRefusesAnAssertionThatIsNotTheGrantsPlaceholder: a token request whose assertion is a
// credential the command holds of its own is refused 403 before the endpoint is called.
func TestAnswerRefusesAnAssertionThatIsNotTheGrantsPlaceholder(t *testing.T) {
	upstream := &countingUpstream{}
	c := azureCall(azureName, airlockslot.AzureFederated, upstream)
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {azureClientID}, "scope": {azureScope}, "client_assertion": {"an.assertion.of.its.own"}}
	c.Request = httptest.NewRequest(http.MethodPost, "https://"+boundHost+azureTokenPath, strings.NewReader(form.Encode()))
	_, refusal := newExchange(boundHost).(Answerer).Answer(context.Background(), c)
	if refusal == nil || refusal.Status != http.StatusForbidden || refusal.Code != CodeTokenAssertion || refusal.Reason != "refusing a token request whose client_assertion is not this grant's placeholder" {
		t.Fatalf("Answer = %+v; want 403 %s naming the assertion", refusal, CodeTokenAssertion)
	}
	if sent := upstream.sent(); sent != 0 {
		t.Errorf("the endpoint was sent %d exchanges; want none", sent)
	}
}

// TestDropForgetsTheAccessTokensOfOneName: a drop of one name makes that name's next fill exchange
// again, and leaves the token another name's fill holds where it is.
func TestDropForgetsTheAccessTokensOfOneName(t *testing.T) {
	upstream := &countingUpstream{}
	code := newExchange(boundHost)
	filler := code.(Filler)
	accessSlot := AccessSlot(Exchange{Endpoint: "https://" + boundHost + azureTokenPath, Scope: azureScope, ClientID: azureClientID})
	if !filler.Fills(accessSlot) || filler.Fills(airlockslot.Value) {
		t.Fatalf("Fills(%q) = %v, Fills(value) = %v; want the access slot alone", accessSlot, filler.Fills(accessSlot), filler.Fills(airlockslot.Value))
	}
	fill := func(name string) {
		t.Helper()
		token, err := filler.Fill(context.Background(), azureCall(name, accessSlot, upstream))
		if err != nil || token != "access-for-"+azureScope {
			t.Fatalf("Fill for %s = %q, %v; want the endpoint's token", name, token, err)
		}
	}
	fill("A")
	fill("B")
	fill("A")
	if sent := upstream.sent(); sent != 2 {
		t.Fatalf("the endpoint was sent %d exchanges for A, B and A again; want 2, one per name", sent)
	}
	filler.Drop("A")
	fill("A")
	fill("B")
	if sent := upstream.sent(); sent != 3 {
		t.Fatalf("the endpoint was sent %d exchanges; want 3, A's again after its drop and none for B", sent)
	}
}
