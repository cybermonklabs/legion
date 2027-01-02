package api_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	containerKinds = `[` +
		`{"name": "github", "hosts": ["api.github.com"], "ways": ["swap", "mint"]}, ` +
		`{"name": "githubtoken", "hosts": ["api.github.com"], "ways": ["swap"]}, ` +
		`{"name": "gcloudread", "hosts": ["*.googleapis.com"], "ways": ["mint"]}]`
	containerKindsSetting = `[` +
		`{"kind": "github", "type": "github-app", "tiers": ["agent"], "github_owners": "acme"}, ` +
		`{"kind": "githubtoken", "type": "", "tiers": ["agent", "human"]}, ` +
		`{"kind": "gcloudread", "type": "google-login", "tiers": ["agent"], "scopes": "cloud-platform.read-only userinfo.email"}]`
)

func newContainerServer(t *testing.T) *testServer {
	t.Helper()
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", containerKindsSetting)
	if err != nil {
		t.Fatal(err)
	}
	file := `{"profiles": [], "kinds": ` + containerKinds + `, "namespaces": ["legion"]}`
	return newProfiledTestServer(t, file, func(d *api.Deps) {
		d.PersonContainers = api.PersonContainers{Domain: "example.com", Kinds: kinds, Writer: memory.NewWriter(d.Machine.Secrets.(*memory.Store), policytest.Prefix)}
	})
}

type wireContainer struct {
	Name    string `json:"name"`
	Created bool   `json:"created"`
	Tier    string `json:"tier"`
	Served  bool   `json:"served"`
	Reason  string `json:"reason"`
}

func TestAPersonStoresTheirOwnContainerAndTheBrokerServesIt(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")

	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.sami", map[string]string{"value": "token-one"})
	if status != http.StatusOK {
		t.Fatalf("the first store = %d %s, want 200", status, body)
	}
	if got := decode[wireContainer](t, body); got != (wireContainer{Name: "githubtoken.sami", Created: true, Tier: policy.TierAgent, Served: true}) {
		t.Fatalf("the first store answered %+v, want githubtoken.sami created at agent tier and served", got)
	}
	stored, ok := ts.Secrets.Get(policytest.ID("githubtoken.sami"))
	if !ok || stored.Value != "token-one" || stored.Tags[policy.TagOwner] != testApprover || stored.Tags[policy.TagTier] != policy.TierAgent || stored.Tags[policy.TagProxy] != "githubtoken" {
		t.Fatalf("the store holds %+v, %t; want token-one owned by %s at agent tier behind githubtoken", stored, ok, testApprover)
	}
	if _, typed := stored.Tags[policy.TagType]; typed {
		t.Fatalf("the stored token carries a type tag %q, want none: githubtoken holds a stored value", stored.Tags[policy.TagType])
	}

	status, body = ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.sami", map[string]string{"value": "token-two", "tier": policy.TierHuman})
	if status != http.StatusOK {
		t.Fatalf("the second store = %d %s, want 200", status, body)
	}
	if got := decode[wireContainer](t, body); got != (wireContainer{Name: "githubtoken.sami", Tier: policy.TierHuman, Served: true}) {
		t.Fatalf("the second store answered %+v, want a value added to githubtoken.sami at human tier, served", got)
	}
	if stored, _ := ts.Secrets.Get(policytest.ID("githubtoken.sami")); stored.Value != "token-two" || stored.Tags[policy.TagTier] != policy.TierHuman {
		t.Fatalf("after the second store the container holds %q at %s, want token-two at human tier", stored.Value, stored.Tags[policy.TagTier])
	}
}

func TestAContainerWriteChecksTheHoldAfterActivationDuringItsBody(t *testing.T) {
	t.Parallel()
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", containerKindsSetting)
	if err != nil {
		t.Fatal(err)
	}
	const file = `{"profiles": [], "kinds": ` + containerKinds + `, "namespaces": ["legion"]}`
	const name, value = "githubtoken.sami", "fixture-container-token"
	const path = "/v1/operator/containers/" + name
	for _, row := range []struct {
		name string
		held bool
	}{
		{"held", true},
		{"unheld", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{testApprover: projectaccess.MemberFull})
			access := projectaccess.New(dispatch.URL, projectaccesstest.StaticAccount(dispatch.Token), nil)
			next := memory.New()
			ts := newProfiledTestServer(t, file, func(d *api.Deps) {
				access.Keep(d.Enroll.Store, nil, nil)
				d.Hold = hold.New(hold.Config{Access: access})
				d.Machine.Projects, d.Machine.ProjectsUnder = access, requests.ProjectsByPolicy
				first := d.Policy.Get().Head.ProfileGeneration
				oldWriter := memory.NewWriter(d.Machine.Secrets.(*memory.Store), policytest.Prefix)
				nextWriter := memory.NewWriter(next, policytest.Prefix)
				d.PersonContainers = api.PersonContainers{Domain: "example.com", Kinds: kinds}
				d.StoreOf = func(set *policy.Set) api.StoreSettings {
					if set.Head.ProfileGeneration == first {
						return api.StoreSettings{Prefix: policytest.Prefix, Writer: oldWriter}
					}
					return api.StoreSettings{Prefix: policytest.Prefix, Writer: nextWriter}
				}
			})
			credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
			dispatch.SetHeld(testApprover, row.held)
			current := ts.deps.Policy
			first := current.Get()
			if first.Configuration().ProjectChecks {
				t.Fatal("the initial policy checks projects")
			}
			activate := ts.holdNext(t, file, next, func(c *policy.Configuration) { c.ProjectChecks = true })
			body := &overtakenBody{Reader: strings.NewReader(`{"value":"` + value + `"}`), activate: activate}
			signed, err := proof.SignLauncher(key, credID, http.MethodPut, ts.URL+path, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, ts.URL+path, body)
			r.Header.Set("Proof", signed)
			w := httptest.NewRecorder()
			ts.handler.ServeHTTP(w, r)

			if set := current.Get(); set.Head.ProfileGeneration != first.Head.ProfileGeneration+1 || !set.Configuration().ProjectChecks {
				t.Fatalf("the request did not reach the activated policy that checks projects: generation %d, checks %t", set.Head.ProfileGeneration, set.Configuration().ProjectChecks)
			}
			id := policytest.ID(name)
			if _, written := ts.Secrets.Get(id); written {
				t.Error("the write reached the previous policy's store")
			}
			stored, written := next.Get(id)
			if row.held {
				expectRefused(t, "the held operator's container write", testApprover, w.Code, w.Body.Bytes())
				if written {
					t.Error("the write of the held operator reached the new policy's store")
				}
				return
			}
			if w.Code != http.StatusOK || !written || stored.Value != value {
				t.Errorf("the unheld operator's write = %d %s, stored %t; want 200 and the fixture value in the new policy's store", w.Code, w.Body.Bytes(), written)
			}
		})
	}
}

func TestAPersonsGoogleLoginContainerCarriesItsKindsScopes(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/gcloudread.sami", map[string]string{"value": policytest.TypeValue(policy.TypeGoogleLogin)})
	if status != http.StatusOK || !decode[wireContainer](t, body).Served {
		t.Fatalf("store gcloudread.sami = %d %s, want 200 and served", status, body)
	}
	stored, _ := ts.Secrets.Get(policytest.ID("gcloudread.sami"))
	if stored.Tags[policy.TagType] != policy.TypeGoogleLogin || stored.Tags[policy.TagScopes] != "cloud-platform.read-only userinfo.email" || stored.Tags[policy.TagOwner] != testApprover {
		t.Fatalf("gcloudread.sami carries %v, want a google-login owned by %s with the kind's scopes", stored.Tags, testApprover)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonsGitHubAppContainerIsAnsweredServedThroughItsAccessWords(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/github.sami", map[string]string{"value": policytest.TypeValue(policy.TypeGitHubApp)})
	if status != http.StatusOK {
		t.Fatalf("store github.sami = %d %s, want 200", status, body)
	}
	if got := decode[wireContainer](t, body); got != (wireContainer{Name: "github.sami", Created: true, Tier: policy.TierAgent, Served: true}) {
		t.Fatalf("store github.sami answered %+v, want it created at agent tier and served", got)
	}
	set := ts.machine.Policy.Get()
	for _, word := range policy.AccessWords() {
		if _, served := set.Secrets["github.sami."+word]; !served {
			t.Errorf("github.sami.%s is not served after the store; want each access word served", word)
		}
	}
	stored, _ := ts.Secrets.Get(policytest.ID("github.sami"))
	if stored.Tags[policy.TagType] != policy.TypeGitHubApp || stored.Tags[policy.TagGitHubOwners] != "acme" || stored.Tags[policy.TagProxy] != "github" {
		t.Fatalf("github.sami carries %v, want a github-app behind github for acme", stored.Tags)
	}
}

// If this test fails because it is brittle, delete it.
func TestNoPersonStoresInAnotherPersonsContainer(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.bob", map[string]string{"value": "planted-token"})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_YOUR_CONTAINER" || !strings.Contains(string(body), "githubtoken.sami") {
		t.Fatalf("sami storing in githubtoken.bob = %d %s, want 403 NOT_YOUR_CONTAINER naming githubtoken.sami", status, body)
	}
	if strings.Contains(string(body), "planted-token") {
		t.Fatalf("the refusal quotes the value: %s", body)
	}
	if held, ok := ts.Secrets.Get(policytest.ID("githubtoken.bob")); ok {
		t.Fatalf("the store holds githubtoken.bob %+v after the refusal, want nothing written", held)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachContainerRefusalWritesNothing(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	ts.Secrets.Put(policytest.Secret("githubtoken.held", policy.OwnerShared, policy.TierAgent, "theirs"))
	samiID, samiKey := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	heldID, heldKey := ts.mintLauncherCredential(t, "held@example.com", "example-host-devbox-h")
	otherID, otherKey := ts.mintLauncherCredential(t, "mallory@other.example", "example-host-devbox-m")
	legionID, legionKey := ts.mintLauncherCredential(t, "legion@example.com", "example-host-devbox-l")
	const secretValue = "do-not-echo-this-value"
	for _, c := range []struct {
		name, credential, path string
		key                    *ecdsa.PrivateKey
		body                   any
		status                 int
		code                   string
	}{
		{"three labels", samiID, "githubtoken.sami.extra", samiKey, map[string]string{"value": secretValue}, http.StatusBadRequest, "CONTAINER_NAME"},
		{"an uppercase name", samiID, "GITHUB_TOKEN", samiKey, map[string]string{"value": secretValue}, http.StatusBadRequest, "CONTAINER_NAME"},
		{"an undeclared kind", samiID, "slack.sami", samiKey, map[string]string{"value": secretValue}, http.StatusBadRequest, "CONTAINER_KIND_UNDECLARED"},
		{"a person of another domain", otherID, "githubtoken.mallory", otherKey, map[string]string{"value": secretValue}, http.StatusForbidden, "NOT_YOUR_CONTAINER"},
		{"a namespace the profiles file declares", legionID, "githubtoken.legion", legionKey, map[string]string{"value": secretValue}, http.StatusForbidden, "NOT_YOUR_CONTAINER"},
		{"a field the body does not take", samiID, "githubtoken.sami", samiKey, map[string]string{"value": secretValue, "owner": "sami@example.com"}, http.StatusBadRequest, "CONTAINER_BODY"},
		{"a tier the kind does not offer", samiID, "github.sami", samiKey, map[string]string{"value": secretValue, "tier": policy.TierHuman}, http.StatusBadRequest, "TIER_NOT_OFFERED"},
		{"an empty value", samiID, "githubtoken.sami", samiKey, map[string]string{"value": ""}, http.StatusBadRequest, "VALUE_MALFORMED"},
		{"a value no App key", samiID, "github.sami", samiKey, map[string]string{"value": secretValue}, http.StatusBadRequest, "VALUE_MALFORMED"},
		{"a secret of the name another owns", heldID, "githubtoken.held", heldKey, map[string]string{"value": secretValue}, http.StatusConflict, "CONTAINER_HELD"},
	} {
		status, body := ts.launcher(t, c.key, c.credential, http.MethodPut, "/v1/operator/containers/"+c.path, c.body)
		if status != c.status || decode[wireError](t, body).Code != c.code {
			t.Errorf("%s: PUT %s = %d %s, want %d %s", c.name, c.path, status, body, c.status, c.code)
		}
		if strings.Contains(string(body), secretValue) {
			t.Errorf("%s: the refusal quotes the value: %s", c.name, body)
		}
	}
	for _, tail := range []string{"]", "}", "} garbage", `] {"value":"two"}`, "{}"} {
		const path = "/v1/operator/containers/githubtoken.sami"
		proven, err := proof.SignLauncher(samiKey, samiID, http.MethodPut, ts.URL+path, time.Now())
		if err != nil {
			t.Fatalf("proof.SignLauncher: %v", err)
		}
		request, err := http.NewRequest(http.MethodPut, ts.URL+path, strings.NewReader(`{"value":"`+secretValue+`"}`+tail))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		request.Header.Set("Proof", proven)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("PUT %s: %v", path, err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatalf("read the answer of PUT %s: %v", path, err)
		}
		if response.StatusCode != http.StatusBadRequest || decode[wireError](t, body).Code != "CONTAINER_BODY" {
			t.Errorf("PUT %s with the tail %q after its body = %d %s, want 400 CONTAINER_BODY", path, tail, response.StatusCode, body)
		}
	}
	for _, name := range []string{"githubtoken.sami", "github.sami", "githubtoken.mallory", "githubtoken.legion"} {
		if held, ok := ts.Secrets.Get(policytest.ID(name)); ok {
			t.Errorf("the store holds %s %+v after the refusals, want nothing written", name, held)
		}
	}
	if held, _ := ts.Secrets.Get(policytest.ID("githubtoken.held")); held.Value != "theirs" || held.Tags[policy.TagOwner] != policy.OwnerShared {
		t.Errorf("githubtoken.held is %+v after the refusal, want it as it was", held)
	}
}

func TestABrokerThatDeclaresNoContainerKindWritesNone(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.sami", map[string]string{"value": "token"})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "PERSON_CONTAINERS_OFF" {
		t.Fatalf("store with no kinds = %d %s, want 403 PERSON_CONTAINERS_OFF", status, body)
	}
	if held, ok := ts.Secrets.Get(policytest.ID("githubtoken.sami")); ok {
		t.Fatalf("the store holds %+v, want nothing written", held)
	}
}

type failingSetWriter struct {
	*memory.Writer
	failSet atomic.Bool
}

func (w *failingSetWriter) Set(ctx context.Context, id, value string) error {
	if w.failSet.Load() {
		return errors.New("planted: AddSecretVersion refused")
	}
	return w.Writer.Set(ctx, id, value)
}

func TestAMoveToAgentTierWhoseValueWriteFailsKeepsTheOldValueAtHumanTier(t *testing.T) {
	t.Parallel()
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", containerKindsSetting)
	if err != nil {
		t.Fatal(err)
	}
	var writer *failingSetWriter
	ts := newProfiledTestServer(t, `{"profiles": [], "kinds": `+containerKinds+`, "namespaces": ["legion"]}`, func(d *api.Deps) {
		writer = &failingSetWriter{Writer: memory.NewWriter(d.Machine.Secrets.(*memory.Store), policytest.Prefix)}
		d.PersonContainers = api.PersonContainers{Domain: "example.com", Kinds: kinds, Writer: writer}
	})
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	store := func(value, tier string) int {
		status, _ := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/githubtoken.sami", map[string]string{"value": value, "tier": tier})
		return status
	}
	if status := store("old", policy.TierHuman); status != http.StatusOK {
		t.Fatalf("the first store = %d, want 200", status)
	}
	writer.failSet.Store(true)
	if status := store("new", policy.TierAgent); status != http.StatusBadGateway {
		t.Fatalf("the refused store = %d, want 502", status)
	}
	if held, _ := ts.Secrets.Get(policytest.ID("githubtoken.sami")); held.Value != "old" || held.Tags[policy.TagTier] != policy.TierHuman {
		t.Fatalf("after the refused store the container holds %q at %s, want old at human tier", held.Value, held.Tags[policy.TagTier])
	}
	writer.failSet.Store(false)
	if status := store("new", policy.TierAgent); status != http.StatusOK {
		t.Fatalf("the second store = %d, want 200", status)
	}
	if held, _ := ts.Secrets.Get(policytest.ID("githubtoken.sami")); held.Value != "new" || held.Tags[policy.TagTier] != policy.TierAgent {
		t.Fatalf("after the second store the container holds %q at %s, want new at agent tier", held.Value, held.Tags[policy.TagTier])
	}
}

// If this test fails because it is brittle, delete it.
func TestAContainerOfAnotherTypeOrScheduledForDeletionIsNotWritten(t *testing.T) {
	t.Parallel()
	ts := newContainerServer(t)
	ts.Secrets.Put(policytest.Secret("gcloudread.sami", testApprover, policy.TierAgent, "untyped"))
	gone := policytest.Secret("githubtoken.sami", testApprover, policy.TierAgent, "old")
	deletedAt := time.Now()
	gone.DeletedAt = &deletedAt
	ts.Secrets.Put(gone)
	credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
	for name, value := range map[string]string{"gcloudread.sami": policytest.TypeValue(policy.TypeGoogleLogin), "githubtoken.sami": "new"} {
		status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/"+name, map[string]string{"value": value})
		if status != http.StatusConflict || decode[wireError](t, body).Code != "CONTAINER_HELD" {
			t.Errorf("PUT %s = %d %s, want 409 CONTAINER_HELD", name, status, body)
		}
	}
	if held, _ := ts.Secrets.Get(policytest.ID("gcloudread.sami")); held.Value != "untyped" || held.Tags[policy.TagType] != "" {
		t.Errorf("gcloudread.sami is %+v after the refusal, want it as it was", held)
	}
}
