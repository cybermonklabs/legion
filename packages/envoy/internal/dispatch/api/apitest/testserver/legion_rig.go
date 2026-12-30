//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type LegionStatusRig struct {
	*BrokerTokenRig
	Credentials []apitest.LegionCredential
	made        int
}

func NewLegionStatusRig(t *testing.T) *LegionStatusRig {
	t.Helper()
	return NewLegionStatusRigOn(t, TestServerOptions{})
}

func NewLegionStatusRigOn(t *testing.T, serving TestServerOptions) *LegionStatusRig {
	t.Helper()
	return newLegionStatusRigOn(t, serving, apitest.CleanupsOf(t))
}

// UseLegionStatusRigOn runs use with a rig that shuts down before returning, so the
// caller can close and copy its store.
func UseLegionStatusRigOn(t *testing.T, serving TestServerOptions, use func(*LegionStatusRig)) {
	t.Helper()
	lifetime := serving.Lifetime
	if lifetime == nil {
		lifetime = t.Context()
	}
	lifetime, cancel := context.WithCancel(lifetime)
	serving.Lifetime = lifetime
	var steps []func()
	defer func() {
		cancel()
		for _, step := range slices.Backward(steps) {
			step()
		}
	}()
	use(newLegionStatusRigOn(t, serving, func(step func()) { steps = append(steps, step) }))
}

func newLegionStatusRigOn(t *testing.T, serving TestServerOptions, atEnd func(func())) *LegionStatusRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	serving.Oidc = issuer.Verifier(t)
	rig := &LegionStatusRig{
		BrokerTokenRig: newBrokerTokenRigOn(t, serving, atEnd, func(options *ciphertoken.Options) {
			options.AddressLimit = ciphertoken.DefaultAddressLimit
			options.AddressLimit.Burst = 1000
		}),
	}
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	caller := NewBrokerCaller(t)
	broker := func(token string, answer ciphertoken.Introspection) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		rig.Broker.Says(token, answer)
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, token, body))
		}
	}
	bearer := rig.Bearer
	personScoped := apitest.LiveNamedToken(caller.Jkt)
	personScoped.ProjectScope, personScoped.Projects = ciphertoken.ProjectScopePerson, nil
	rig.Credentials = []apitest.LegionCredential{
		{Name: apitest.LegionSharedToken, Send: bearer("agent-token", apitest.SessionActor())},
		{Name: "the shared token naming the daemon's session", Send: bearer("agent-token", apitest.DaemonSessionOf(apitest.BrokerTestProject))},
		{Name: "a personal token holding no scope", Send: bearer(PersonalTokenHolding(t, rig.Database), apitest.SessionActor())},
		{Name: "a project's broker token", Send: broker("a-project-token", apitest.LiveNamedToken(caller.Jkt))},
		{Name: "a job's named broker token", Send: broker("a-job-named-token", apitest.LiveJobNamedToken(caller.Jkt))},
		{Name: "a job's public broker token", Send: broker("a-job-public-token", apitest.LiveJobPublicToken(caller.Jkt))},
		{Name: "a pod's Kubernetes token", Send: bearer(issuer.MintMethod(t, apitest.ServiceTokenAudience), apitest.SessionActor())},
		{Name: apitest.LegionBrowserSignIn, Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, apitest.BrokerTestPerson)
		}},
		{Name: "a personal token holding person", Send: bearer(PersonalTokenHolding(t, rig.Database, model.ScopePerson), apitest.SessionActor())},
		{Name: apitest.LegionPersonScopedToken, Send: broker("a-person-scoped-token", personScoped)},
		{Name: apitest.LegionDaemonToken, Send: broker("the-daemon-token", LiveDaemonToken(caller.Jkt))},
		{Name: "a read-only broker token", Verdict: apitest.LegionRefusedFirst, Code: contracts.DispatchReadOnlyToken,
			Send: broker("a-read-only-token", apitest.ReadOnlyToken(caller.Jkt))},
		{Name: "the broker token of a machine nobody signed in on", Verdict: apitest.LegionRefusedFirst, Code: contracts.DispatchSignInRequired,
			Send: broker("a-service-token", apitest.ServiceOnlyToken(caller.Jkt))},
	}
	return rig
}

func (rig *LegionStatusRig) Bearer(token string, actor map[string]any) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
	return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		named := maps.Clone(body)
		if named == nil {
			named = map[string]any{}
		}
		if _, ok := named["actor"]; !ok {
			named["actor"] = actor
		}
		return rig.Serve(apitest.BrokerRequest(t, method, path, named, "Bearer "+token, ""))
	}
}

func (rig *LegionStatusRig) Credential(t *testing.T, name string) apitest.LegionCredential {
	t.Helper()
	for _, credential := range rig.Credentials {
		if credential.Name == name {
			return credential
		}
	}
	t.Fatalf("the inventory holds no credential named %q", name)
	return apitest.LegionCredential{}
}

func (rig *LegionStatusRig) Title() string {
	rig.made++
	return fmt.Sprintf("Legion status probe %d", rig.made)
}

func (rig *LegionStatusRig) Issue(t *testing.T, labels []string, parent, status string) string {
	t.Helper()
	body := map[string]any{"project": apitest.BrokerTestProject, "title": rig.Title(), "force": true}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	if status != "" && status != model.IssueStatusTriage {
		if moved := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}); moved.Code != http.StatusOK {
			t.Fatalf("move %s to %s as a person: status=%d body=%s", key, status, moved.Code, moved.Body.String())
		}
	}
	return key
}

func (rig *LegionStatusRig) BrokerCredential(t *testing.T, name string, shape func(answer *ciphertoken.Introspection)) apitest.LegionCredential {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	shape(&answer)
	token := "token." + caller.Jkt
	rig.Broker.Says(token, answer)
	return apitest.LegionCredential{Name: name, Send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, method, path, token, body))
	}}
}

func (rig *LegionStatusRig) ProvenSession(t *testing.T, session string) apitest.LegionCredential {
	t.Helper()
	return rig.BrokerCredential(t, "the broker token of "+session, func(answer *ciphertoken.Introspection) { answer.Session = session })
}

func (rig *LegionStatusRig) PublishRoles(t *testing.T, issue string, holders ...api.IssueRoleHolderForTest) {
	t.Helper()
	if holders == nil {
		holders = []api.IssueRoleHolderForTest{}
	}
	published := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders", map[string]any{"holders": holders})
	if published.Code != http.StatusOK {
		t.Fatalf("the daemon's own token publishes %v on %s: status=%d body=%s", holders, issue, published.Code, published.Body.String())
	}
}

func ArchitectOf(session string) api.IssueRoleHolderForTest {
	return api.IssueRoleHolderForTest{Role: "architect", Session: session}
}

func (rig *LegionStatusRig) ManagedTree(t *testing.T, shape apitest.TreeShape) apitest.ManagedTree {
	t.Helper()
	tree := apitest.ManagedTree{Root: rig.Issue(t, []string{"legion"}, "", "in_progress")}
	rootHolders := []api.IssueRoleHolderForTest{ArchitectOf(apitest.ChildStatusArchitect)}
	if shape.Whole {
		rootHolders = append(rootHolders, api.IssueRoleHolderForTest{Role: "implementer", Session: apitest.ImplementerOfTheRoot})
	}
	rig.PublishRoles(t, tree.Root, rootHolders...)
	if shape.Child != "" {
		tree.Child = rig.Issue(t, nil, tree.Root, shape.Child)
	}
	if shape.Whole {
		apitest.RequireTaken(t, "the daemon publishes the child's task holder", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
			"/api/v2/issues/"+tree.Child+"/role-holder-session-set", map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{
				{Role: "implementer", Session: apitest.TaskHolderOfTheChild, Claim: ClaimTokenOf(tree.Child, "implementer"), WorksStep: true},
			}}), http.StatusOK)
		tree.Sibling = rig.Issue(t, nil, tree.Root, "todo")
		tree.Other = rig.Issue(t, []string{"legion"}, "", "in_progress")
		otherArchitect := apitest.ArchitectOfAnotherTree
		if shape.SharedArchitect {
			otherArchitect = apitest.ChildStatusArchitect
		}
		rig.PublishRoles(t, tree.Other, ArchitectOf(otherArchitect))
	}
	return tree
}
