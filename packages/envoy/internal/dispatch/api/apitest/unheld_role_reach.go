//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const RestrictedCarol = "carol@example.com"

func RolePublishes(t *testing.T, listener *stoppedAgentListener, role string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, publish := range listener.Published() {
		if publish["topic"] != subjectnamestest.RoleTopic(role) {
			continue
		}
		post, _ := publish["dispatch_post"].(map[string]any)
		kind, _ := post["kind"].(string)
		id, _ := post["id"].(string)
		if publish["keep"] != true || publish["source"] != "dispatch" || kind == "" || id == "" {
			t.Fatalf("publish %#v on role %s's topic, want it kept, from dispatch, naming its post", publish, role)
		}
		found[kind+"/"+id] = role
	}
	return found
}

type RoleHolderFront struct {
	*httptest.Server
	Reads atomic.Int64
}

func NewRoleHolderFront(t *testing.T, listener *stoppedAgentListener, role, holder, holderState string) *RoleHolderFront {
	t.Helper()
	behind, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	pass := httputil.NewSingleHostReverseProxy(behind)
	front := &RoleHolderFront{}
	front.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+holder && (holderState == "live" || holderState == "unresponsive") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": holder, "title": "reviewer " + holder, "machine_id": "m1", "host": "m1",
				"capabilities": []string{"aside", "btw", "steer"}, "topics": []string{}, "roles": []string{role},
				"last_seen": 1, "state": holderState,
			})
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v1/roles/"+role {
			pass.ServeHTTP(w, r)
			return
		}
		front.Reads.Add(1)
		switch holderState {
		case "":
			pass.ServeHTTP(w, r)
			return
		case "lapsed":
			released := false
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{
				Error:  "role " + role + " holder " + holder + " lapsed; claim retained (last seen unavailable)",
				Reason: roleholder.HolderLapsed, Holder: holder, HolderState: "unresponsive", ClaimReleased: &released,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": role, "holder": holder, "holder_state": holderState, "title": "reviewer " + holder,
			"capabilities": []string{"aside", "btw", "steer"},
		})
	}))
	testcleanup.Add(t, front.Close)
	return front
}

func SeedRestrictedCarol(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps) {
	t.Helper()
	if issue := CreateInteractionIssue(t, handler, "TEST", "A public issue", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1", issue.Key)
	}
	if issue := CreateInteractionIssue(t, handler, PrivateTestProject, "A private role", "before"); issue.Key != "PRIV-1" {
		t.Fatalf("the private issue is %s, want PRIV-1", issue.Key)
	}
	SeedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
		values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, RestrictedCarol)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, PrivateTestProject, "bob", by); err != nil {
		t.Fatalf("give %s to bob: %v", PrivateTestProject, err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, PrivateTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", PrivateTestProject, err)
	}
	if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, RestrictedCarol, by); err != nil {
		t.Fatalf("list carol on TEST: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
}

func PrivateAndPublicHolders() map[string]FakeSession {
	capabilities := []string{"aside", "btw", "steer"}
	return map[string]FakeSession{
		"priv-held-session": {Title: "reviewer of PRIV-1", Capabilities: capabilities, Roles: []string{"legion-priv-priv-1-reviewer"}},
		"test-held-session": {Title: "reviewer of TEST-1", Capabilities: capabilities, Roles: []string{"legion-test-test-1-reviewer"}},
	}
}
