package proxy

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deliveryProfile = `{"name": "github.alice.deliveries", "source": "github.alice", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app", "operations": "webhook-deliveries"}}`
const deliveryList = "/app/hook/deliveries"
const deliveryAttempt = deliveryList + "/73/attempts"

// deliveryStand adds the webhook routes to the rig's existing GitHub stand-in. Each App has a
// different verification key and issuer, and delivery ids belong to that App alone. A bearer
// signed by another key cannot list this App's deliveries or redeliver its ids.
func deliveryStand(pr *profileRig, apps map[string]*rsa.PublicKey) {
	pr.answerWith(func(w http.ResponseWriter, r *http.Request, seen seenRequest) bool {
		if seen.Path != deliveryList && !(strings.HasPrefix(seen.Path, deliveryList+"/") && strings.HasSuffix(seen.Path, "/attempts")) {
			return pr.stand.Answer(w, r, seen)
		}
		token, _ := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
		app := ""
		for issuer, key := range apps {
			if got, signedFor, err := proxyrulestest.AppJWTClaims(key, token); err == nil && got == issuer && signedFor > 0 && signedFor <= 10*time.Minute {
				app = issuer
				break
			}
		}
		if app == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		id := 73
		if app != "123456" {
			id = 84
		}
		w.Header().Set("Content-Type", "application/json")
		if seen.Method == http.MethodGet && seen.Path == deliveryList {
			if r.URL.Query().Get("cursor") == "" {
				w.Header().Set("Link", `<https://`+gitHubHost+deliveryList+`?cursor=next-page>; rel="next"`)
			}
			_ = json.NewEncoder(w).Encode([]map[string]int{{"id": id}})
			return true
		}
		if seen.Method == http.MethodPost && seen.Path == fmt.Sprintf("%s/%d/attempts", deliveryList, id) {
			w.WriteHeader(http.StatusAccepted)
			return true
		}
		w.WriteHeader(http.StatusNotFound)
		return true
	})
}

func deliveryRig(t *testing.T) *profileRig {
	t.Helper()
	alice := policytest.Proxied(policytest.TypeSecret("github.alice", appPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)
	pr := newProfileRig(t, appFile(deliveryProfile), appWorld(t, alice), Options{})
	deliveryStand(pr, map[string]*rsa.PublicKey{"123456": appKey(t)})
	return pr
}

// TestWebhookDeliveriesAreAnExactOperationSet drives the real broker, App minter, cached grant
// metadata and proxy. Every refusal must be APP_TOKEN_REFUSED and send nothing upstream.
func TestWebhookDeliveriesAreAnExactOperationSet(t *testing.T) {
	pr := deliveryRig(t)
	_, released := pr.grant(t, "github.alice.deliveries", "")
	held := placeholderOf(t, released, "github.alice.deliveries", requests.SlotValue)
	client := pr.client(released.ProxyPassword)
	key := appKey(t)
	for _, row := range []struct{ name, method, path string }{
		{"bare list", http.MethodGet, deliveryList},
		{"per_page", http.MethodGet, deliveryList + "?per_page=100"},
		{"cursor", http.MethodGet, deliveryList + "?cursor=next-page"},
		{"status", http.MethodGet, deliveryList + "?status=failed"},
		{"combined filters", http.MethodGet, deliveryList + "?per_page=25&cursor=next-page&status=failed"},
		{"decimal redelivery", http.MethodPost, deliveryAttempt},
	} {
		t.Run(row.name, func(t *testing.T) {
			sent := len(pr.requests())
			answer, body := pr.do(client, row.method, "https://"+gitHubHost+row.path, "", "Authorization", "Bearer "+held)
			want := http.StatusOK
			if row.method == http.MethodPost {
				want = http.StatusAccepted
			}
			if answer.StatusCode != want {
				t.Fatalf("%s %s = %d %s; want %d", row.method, row.path, answer.StatusCode, body, want)
			}
			upstream := pr.upstream(sent)
			path, query, _ := strings.Cut(row.path, "?")
			if len(upstream) != 1 || upstream[0].Method != row.method || upstream[0].Path != path || upstream[0].Query != query || upstream[0].Body != "" {
				t.Fatalf("admitted request reached the service incorrectly: count %d", len(upstream))
			}
			if issuer, signedFor := appClaims(t, key, upstream[0].Header.Get("Authorization")); issuer != "123456" || signedFor > 10*time.Minute {
				t.Errorf("upstream App issuer %q, lifetime %s; want 123456 for at most ten minutes", issuer, signedFor)
			}
		})
	}
	// Follow the stand-in's actual pagination link, rather than only constructing a cursor row.
	first, _ := pr.get(client, "https://"+gitHubHost+deliveryList, "Authorization", "Bearer "+held)
	next, _, found := strings.Cut(strings.TrimPrefix(first.Header.Get("Link"), "<"), ">")
	if !found || !strings.Contains(next, "cursor=next-page") {
		t.Fatal("the delivery listing supplied no pagination cursor")
	}
	if answer, body := pr.get(client, next, "Authorization", "Bearer "+held); answer.StatusCode != http.StatusOK || !strings.Contains(body, `"id":73`) {
		t.Fatalf("the cursor page = %d %s; want this App's delivery", answer.StatusCode, body)
	}

	type refusalRow struct {
		name, method, path, body string
		headers                  []string
		chunked                  bool
	}
	rows := []refusalRow{
		{name: "unknown query", method: http.MethodGet, path: deliveryList + "?unknown=1"},
		{name: "malformed query escape", method: http.MethodGet, path: deliveryList + "?cursor=%zz"},
		{name: "malformed query separator", method: http.MethodGet, path: deliveryList + "?cursor=x;status=failed"},
		{name: "single delivery", method: http.MethodGet, path: deliveryList + "/73"},
		{name: "attempts GET", method: http.MethodGet, path: deliveryAttempt},
		{name: "list POST", method: http.MethodPost, path: deliveryList},
		{name: "extra attempts segment", method: http.MethodPost, path: deliveryAttempt + "/extra"},
		{name: "list trailing slash", method: http.MethodGet, path: deliveryList + "/"},
		{name: "attempts trailing slash", method: http.MethodPost, path: deliveryAttempt + "/"},
		{name: "App root GET", method: http.MethodGet, path: "/app"},
		{name: "App root HEAD", method: http.MethodHead, path: "/app"},
		{name: "installations", method: http.MethodGet, path: "/app/installations"},
		{name: "hook config", method: http.MethodPatch, path: "/app/hook/config"},
		{name: "installation mint", method: http.MethodPost, path: "/app/installations/41/access_tokens"},
		{name: "installation delete", method: http.MethodDelete, path: "/app/installations/41"},
		{name: "missing id", method: http.MethodPost, path: deliveryList + "//attempts"},
		{name: "nondecimal id", method: http.MethodPost, path: deliveryList + "/73x/attempts"},
		{name: "negative id", method: http.MethodPost, path: deliveryList + "/-73/attempts"},
		{name: "positive sign", method: http.MethodPost, path: deliveryList + "/+73/attempts"},
		{name: "Unicode id", method: http.MethodPost, path: deliveryList + "/７３/attempts"},
		{name: "encoded slash", method: http.MethodGet, path: "/app/hook%2fdeliveries"},
		{name: "encoded id slash", method: http.MethodPost, path: deliveryList + "/7%2f3/attempts"},
		{name: "backslash", method: http.MethodPost, path: deliveryList + "/7\\3/attempts"},
		{name: "encoded backslash", method: http.MethodPost, path: deliveryList + "/7%5c3/attempts"},
		{name: "double encoding", method: http.MethodPost, path: deliveryList + "/%2537/attempts"},
		{name: "dot segment", method: http.MethodGet, path: "/app/hook/./deliveries"},
		{name: "parent segment", method: http.MethodPost, path: deliveryList + "/../73/attempts"},
		{name: "dot parameter", method: http.MethodGet, path: "/app/hook/..;x/hook/deliveries"},
		{name: "empty segment", method: http.MethodGet, path: "/app//hook/deliveries"},
		{name: "method override header", method: http.MethodGet, path: deliveryList, headers: []string{"X-HTTP-Method-Override", http.MethodPost}},
		{name: "POST override header", method: http.MethodPost, path: deliveryAttempt, headers: []string{"X-Method-Override", http.MethodGet}},
		{name: "method override query", method: http.MethodGet, path: deliveryList + "?_method=POST"},
		{name: "POST query", method: http.MethodPost, path: deliveryAttempt + "?status=failed"},
		{name: "POST empty query marker", method: http.MethodPost, path: deliveryAttempt + "?"},
		{name: "fixed POST body", method: http.MethodPost, path: deliveryAttempt, body: "{}"},
		{name: "chunked POST body", method: http.MethodPost, path: deliveryAttempt, body: "{}", chunked: true},
	}
	for _, path := range []string{deliveryList, deliveryAttempt} {
		for _, method := range []string{http.MethodHead, http.MethodPut, http.MethodOptions, "PROPFIND", http.MethodDelete, http.MethodPatch} {
			rows = append(rows, refusalRow{name: method + " " + path, method: method, path: path})
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			sent, refused := len(pr.requests()), len(pr.logs.refusals())
			request, err := newRequest(testwait.Context(t), row.method, "https://"+gitHubHost+row.path, row.body, append([]string{"Authorization", "Bearer " + held}, row.headers...)...)
			if err != nil {
				t.Fatal(err)
			}
			if row.chunked {
				request.ContentLength = -1
				request.Body = io.NopCloser(strings.NewReader(row.body))
			}
			answer, err := client.Do(request)
			if err != nil {
				t.Fatalf("the proxy did not answer: %v", err)
			}
			defer answer.Body.Close()
			body, err := io.ReadAll(answer.Body)
			if err != nil {
				t.Fatal(err)
			}
			if answer.StatusCode != http.StatusForbidden {
				t.Errorf("%s %s = %d %s; want 403", row.method, row.path, answer.StatusCode, body)
			}
			if got := len(pr.upstream(sent)); got != 0 {
				t.Errorf("refused request reached upstream %d times", got)
			}
			if lines := pr.logs.refusals()[refused:]; len(lines) != 1 || lines[0].fields["code"] != codeAppTokenRefused {
				t.Errorf("refusal = %+v; want one %s", lines, codeAppTokenRefused)
			}
		})
	}
	t.Run("wrong bound host", func(t *testing.T) {
		sent := len(pr.requests())
		answer, _ := pr.get(client, "https://"+boundHost+deliveryList, "Authorization", "Bearer "+held)
		if answer.StatusCode != http.StatusForbidden || len(pr.upstream(sent)) != 0 {
			t.Fatalf("delivery list on another bound host = %d; want refusal before upstream", answer.StatusCode)
		}
	})
}

// TestWebhookDeliveryAppsStaySeparate uses separate RSA keys and issuers. The second App lists
// only its delivery and cannot redeliver an id of the first App, even through the same proxy.
func TestWebhookDeliveryAppsStaySeparate(t *testing.T) {
	pr := deliveryRig(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(map[string]string{"app_id": "654321", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	if err != nil {
		t.Fatal("encode the second local test App")
	}
	bob := policytest.Proxied(policytest.TypeSecret("github.bob", "bob@example.com", policy.TierAgent, policy.TypeGitHubApp, string(value)), profileKind)
	pr.local.Put(bob)
	second := strings.ReplaceAll(deliveryProfile, "github.alice", "github.bob")
	pr.roll(t, appFile(deliveryProfile, second))
	deliveryStand(pr, map[string]*rsa.PublicKey{"123456": appKey(t), "654321": &key.PublicKey})
	for _, row := range []struct {
		name, person string
		id           int
	}{
		{"github.alice.deliveries", appPerson, 73},
		{"github.bob.deliveries", "bob@example.com", 84},
	} {
		pr.enrollmentID, pr.key = ciphertest.InsertSession(t, pr.st.Pool, row.person)
		_, released := pr.grant(t, row.name, "")
		held := placeholderOf(t, released, row.name, requests.SlotValue)
		client := pr.client(released.ProxyPassword)
		answer, body := pr.get(client, "https://"+gitHubHost+deliveryList, "Authorization", "Bearer "+held)
		var listed []struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(body), &listed); err != nil || answer.StatusCode != http.StatusOK || len(listed) != 1 || listed[0].ID != row.id {
			t.Fatalf("%s list = %d; want only delivery %d", row.name, answer.StatusCode, row.id)
		}
		other := 73
		if row.id == 73 {
			other = 84
		}
		for _, attempt := range []struct{ id, status int }{{row.id, http.StatusAccepted}, {other, http.StatusNotFound}} {
			answer, _ := pr.do(client, http.MethodPost, fmt.Sprintf("https://%s%s/%d/attempts", gitHubHost, deliveryList, attempt.id), "", "Authorization", "Bearer "+held)
			if answer.StatusCode != attempt.status {
				t.Errorf("%s redelivery %d = %d; want %d", row.name, attempt.id, answer.StatusCode, attempt.status)
			}
		}
	}
}

// TestWebhookDeliveryServicesStaySeparate proves a second registered service neither receives
// the first service's profile grant nor releases that service's existing grant.
func TestWebhookDeliveryServicesStaySeparate(t *testing.T) {
	const name = "github.legion.deliveries"
	source := policytest.Proxied(policytest.TypeSecret("github.legion", "legion-daemon", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)
	profile := strings.ReplaceAll(deliveryProfile, "github.alice", "github.legion")
	profile = strings.Replace(profile, `"source": "github.legion",`, `"source": "github.legion", "requesters": ["legion-daemon"],`, 1)
	pr := newProfileRig(t, appFile(profile), appWorld(t, source), Options{})
	deliveryStand(pr, map[string]*rsa.PublicKey{"123456": appKey(t)})
	m := pr.grants.machine.Load()
	m.ServicesByAccount = map[string]string{
		"system:serviceaccount:example:daemon": "legion-daemon",
		"system:serviceaccount:example:worker": "legion-worker",
	}
	serviceSession := func(service, account string) {
		pr.enrollmentID, pr.key = ciphertest.InsertSession(t, pr.st.Pool, appPerson)
		if _, err := pr.st.Pool.Exec(t.Context(), `update enrollments set kind='pod', operator=null, subject=$2 where id=$1`, pr.enrollmentID, account); err != nil {
			t.Fatal(err)
		}
		if _, err := pr.st.Pool.Exec(t.Context(), `update launcher_credentials set operator=null, service=$2 where id=(select launcher_credential_id from enrollments where id=$1)`, pr.enrollmentID, service); err != nil {
			t.Fatal(err)
		}
	}
	serviceSession("legion-daemon", "system:serviceaccount:example:daemon")
	grantID, released := pr.grant(t, name, "")
	client := pr.client(released.ProxyPassword)
	held := placeholderOf(t, released, name, requests.SlotValue)
	if answer, body := pr.get(client, "https://"+gitHubHost+deliveryList, "Authorization", "Bearer "+held); answer.StatusCode != http.StatusOK {
		t.Fatalf("the listed service's delivery list = %d %s; want 200", answer.StatusCode, body)
	}
	serviceSession("legion-worker", "system:serviceaccount:example:worker")
	signed, err := record.Sign(pr.key, profileAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, "list the webhook deliveries", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	denied, err := m.Create(t.Context(), fixturePrincipal(t, m, pr.enrollmentID), signed, "")
	if err != nil || denied.State != "denied" || denied.GrantID != nil {
		t.Fatalf("second service's request = state %q, grant present %t, error %v; want denied", denied.State, denied.GrantID != nil, err)
	}
	if _, err := m.Values(t.Context(), grantID, pr.enrollmentID, requests.ReleaseCall{}); !errors.Is(err, requests.ErrNotYours) {
		t.Fatalf("second service's read of the first grant = %v; want ErrNotYours", err)
	}
}

// TestAnEditedWebhookDeliverySelectorEndsTheProxysHeldToken removes the selector after the
// proxy cached its App JWT. The stale grant ends instead of gaining default GET/HEAD scope.
func TestAnEditedWebhookDeliverySelectorEndsTheProxysHeldToken(t *testing.T) {
	pr := deliveryRig(t)
	grantID, released := pr.grant(t, "github.alice.deliveries", "")
	held := placeholderOf(t, released, "github.alice.deliveries", requests.SlotValue)
	client := pr.client(released.ProxyPassword)
	if answer, body := pr.get(client, "https://"+gitHubHost+deliveryList, "Authorization", "Bearer "+held); answer.StatusCode != http.StatusOK {
		t.Fatalf("initial list = %d %s; want 200", answer.StatusCode, body)
	}
	pr.roll(t, appFile(strings.Replace(deliveryProfile, `, "operations": "webhook-deliveries"`, "", 1)))
	sent := len(pr.requests())
	if answer, body := pr.get(client, "https://"+gitHubHost+"/app", "Authorization", "Bearer "+held); answer.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("call after selector edit = %d %s; want 407", answer.StatusCode, body)
	}
	if len(pr.upstream(sent)) != 0 {
		t.Error("the stale grant spent its held token after operations changed")
	}
	var revokedBy *string
	if err := pr.st.Pool.QueryRow(t.Context(), `select revoked_by from grants where id=$1`, grantID).Scan(&revokedBy); err != nil {
		t.Fatal(err)
	}
	if revokedBy == nil || *revokedBy != requests.GrantEndedActor {
		t.Errorf("selector edit did not end the stale grant under %s", requests.GrantEndedActor)
	}
}
