package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// policyRoutes is every JSON route of Cipher's policy write path, read from the route table
// itself: a route added there is covered here without anyone remembering to add it, and a run
// that enumerated none fails rather than passing over an empty list.
func policyRoutes(t *testing.T, changeID string) []struct{ method, path string } {
	t.Helper()
	var rows []struct{ method, path string }
	for _, route := range api.LauncherRoutes() {
		if !strings.HasPrefix(route[1], "/v1/policy") {
			continue
		}
		path := strings.ReplaceAll(route[1], "{id}", changeID)
		rows = append(rows, struct{ method, path string }{route[0], strings.ReplaceAll(path, "{revision}", "1")})
	}
	if len(rows) == 0 {
		t.Fatal("the broker's route table holds no /v1/policy route under launcher authentication")
	}
	return rows
}

// TestPolicyRoutesRefuseWorkloadsAndPodLogins requires every policy route to refuse a service's
// machine login and a person's pod login, which are the logins a workload calls with. The control
// is in the same test: the person's own machine login reaches the handler on each of those routes,
// so the refusals are the login's and not the route's.
func TestPolicyRoutesRefuseWorkloadsAndPodLogins(t *testing.T) {
	t.Parallel()
	t.Run("a service's machine login", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		id, key := ts.mintServiceLauncherCredential(t)
		for _, route := range policyRoutes(t, uuid.NewString()) {
			status, body := ts.launcher(t, key, id, route.method, route.path, nil)
			if status != http.StatusForbidden || decode[wireError](t, body).Code != "SERVICE_CREDENTIAL" {
				t.Fatalf("a service's login on %s %s = %d %s; want 403 SERVICE_CREDENTIAL", route.method, route.path, status, body)
			}
		}
	})
	t.Run("a person's pod login", func(t *testing.T) {
		t.Parallel()
		rig := newPersonPodRig(t)
		login, key := personPodTokenLogin(t, rig, personPodUID)
		for _, route := range policyRoutes(t, uuid.NewString()) {
			status, body := launcherCall(t, rig, key, login, route.method, route.path, nil)
			if status != http.StatusForbidden || decode[wireError](t, body).Code != "PERSON_POD_LOGIN" {
				t.Fatalf("a person's pod login on %s %s = %d %s; want 403 PERSON_POD_LOGIN", route.method, route.path, status, body)
			}
		}
		requirePolicyRoutesReachTheHandler(t, rig)
	})
}

// requirePolicyRoutesReachTheHandler is the control of the refusals above: the person's own
// machine login is not refused by the login check on any policy route. This rig wires no policy
// store, so each route answers 404 NOT_FOUND there; what matters is that it is not the 403 a
// workload's login gets: a build that refused every caller would pass the test above.
func requirePolicyRoutesReachTheHandler(t *testing.T, rig *ciphertest.Rig) {
	t.Helper()
	machine, _, login := approvedLogin(t, rig)
	for _, route := range policyRoutes(t, uuid.NewString()) {
		status, body := launcherCall(t, rig, machine.key, login, route.method, route.path, nil)
		if status == http.StatusForbidden {
			t.Fatalf("the person's own machine login on %s %s = %d %s; want it past the login check", route.method, route.path, status, body)
		}
	}
}

// TestRetagRefusesPolicyTagOnAppType requires the API's container retag to refuse a policy tag on
// a GitHub App credential: once a credential is in the policy store, that store owns its owner,
// its tier and its requesters, and they are changed with agent-secrets policy propose.
//
// The control is the same retag, with the same policy tags, on a container that is not an App
// type, which is the one thing the rule reads: it is accepted and the value lands. So the refusal
// above is this rule's and not the retag path's, and a build that refused every retag fails here.
func TestRetagRefusesPolicyTagOnAppType(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, container, value string
		refused                bool
	}{
		{"a GitHub App container", "github.sami", policytest.TypeValue(policy.TypeGitHubApp), true},
		{"a stored-value container", "githubtoken.sami", "token-two", false},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			ts := newContainerServer(t)
			credID, key := ts.mintLauncherCredential(t, testApprover, "example-host-devbox-a")
			if status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/"+c.container,
				map[string]string{"value": c.value}); status != http.StatusOK {
				t.Fatalf("the first store of %s = %d %s; want 200", c.container, status, body)
			}
			// Taking the kind's proxy tag off the stored secret makes the next store a retag,
			// which is the call under test. Both cases are mutated the same way, so the type is
			// all that differs between them.
			stored, held := ts.Secrets.Get(policytest.ID(c.container))
			if !held {
				t.Fatalf("the store holds no %s after its first store", c.container)
			}
			tags := map[string]string{}
			for tag, value := range stored.Tags {
				if tag != policy.TagProxy {
					tags[tag] = value
				}
			}
			stored.Tags = tags
			ts.Secrets.Put(stored)

			status, body := ts.launcher(t, key, credID, http.MethodPut, "/v1/operator/containers/"+c.container,
				map[string]string{"value": c.value})
			after, _ := ts.Secrets.Get(policytest.ID(c.container))
			if !c.refused {
				if status != http.StatusOK {
					t.Fatalf("the retag of %s = %d %s; want 200, so that the refusal of an App type is this rule's", c.container, status, body)
				}
				if after.Tags[policy.TagProxy] == "" {
					t.Fatalf("the retag of %s landed no tags, so it exercised no retag", c.container)
				}
				return
			}
			if status != http.StatusConflict || decode[wireError](t, body).Code != "POLICY_STORE_OWNS_TAG" {
				t.Fatalf("the retag of %s = %d %s; want 409 POLICY_STORE_OWNS_TAG", c.container, status, body)
			}
			if after.Tags[policy.TagProxy] != "" {
				t.Fatalf("the refused retag of %s wrote its tags anyway: %v", c.container, after.Tags)
			}
		})
	}
}
