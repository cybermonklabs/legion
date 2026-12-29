// legion_rig_test.go is a server whose broker-token check asks a stub broker, the project
// brokerTestProject, and one inventory of the credentials that may write in that project
// (newLegionStatusRig), which the tests of the P0 scope, the resolved priorities, the role
// holders, the consented tokens, the legion label and the broker tokens send their writes from.
// The tests need DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	legionSharedToken       = "the shared token"
	legionDaemonToken       = "the daemon's broker token"
	legionBrowserSignIn     = "a browser sign-in"
	legionPersonScopedToken = "a broker token scoped to a person"
)

type legionVerdict int

const (
	_ legionVerdict = iota
	legionRefusedFirst
)

type legionCredential struct {
	name    string
	verdict legionVerdict
	status  int
	code    string
	send    func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

type legionStatusRig struct {
	*brokerTokenRig
	credentials []legionCredential
	made        int
}

func newLegionStatusRig(t *testing.T) *legionStatusRig {
	t.Helper()
	return newLegionStatusRigOn(t, testServerOptions{})
}

func newLegionStatusRigOn(t *testing.T, serving testServerOptions) *legionStatusRig {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	serving.oidc = issuer.verifier(t)
	rig := &legionStatusRig{
		brokerTokenRig: newBrokerTokenRigOn(t, serving),
	}
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	caller := newBrokerCaller(t)
	broker := func(token string, answer ciphertoken.Introspection) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		rig.broker.Says(token, answer)
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, token, body))
		}
	}
	bearer := rig.bearer
	personScoped := liveNamedToken(caller.jkt)
	personScoped.ProjectScope, personScoped.Projects = ciphertoken.ProjectScopePerson, nil
	rig.credentials = []legionCredential{
		{name: legionSharedToken, send: bearer("agent-token", sessionActor())},
		{name: "the shared token naming the daemon's session", send: bearer("agent-token", daemonSessionOf(brokerTestProject))},
		{name: "a personal token holding no scope", send: bearer(personalTokenHolding(t, rig.database), sessionActor())},
		{name: "a project's broker token", send: broker("a-project-token", liveNamedToken(caller.jkt))},
		{name: "a job's named broker token", send: broker("a-job-named-token", liveJobNamedToken(caller.jkt))},
		{name: "a job's public broker token", send: broker("a-job-public-token", liveJobPublicToken(caller.jkt))},
		{name: "a pod's Kubernetes token", verdict: legionRefusedFirst, status: http.StatusUnauthorized, code: "UNAUTHORIZED",
			send: bearer(issuer.mint(t, serviceTokenAudience), sessionActor())},
		{name: legionBrowserSignIn, send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, body, brokerTestPerson)
		}},
		{name: "a personal token holding person", send: bearer(personalTokenHolding(t, rig.database, model.ScopePerson), sessionActor())},
		{name: legionPersonScopedToken, send: broker("a-person-scoped-token", personScoped)},
		{name: legionDaemonToken, send: broker("the-daemon-token", liveDaemonToken(caller.jkt))},
		{name: "a read-only broker token", verdict: legionRefusedFirst, status: http.StatusForbidden, code: contracts.DispatchReadOnlyToken,
			send: broker("a-read-only-token", readOnlyToken(caller.jkt))},
		{name: "the broker token of a machine nobody signed in on", verdict: legionRefusedFirst, status: http.StatusForbidden, code: contracts.DispatchSignInRequired,
			send: broker("a-service-token", serviceOnlyToken(caller.jkt))},
	}
	return rig
}

func (rig *legionStatusRig) bearer(token string, actor map[string]any) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
	return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		named := maps.Clone(body)
		if named == nil {
			named = map[string]any{}
		}
		if _, ok := named["actor"]; !ok {
			named["actor"] = actor
		}
		return rig.serve(brokerRequest(t, method, path, named, "Bearer "+token, ""))
	}
}

func (rig *legionStatusRig) credential(t *testing.T, name string) legionCredential {
	t.Helper()
	for _, credential := range rig.credentials {
		if credential.name == name {
			return credential
		}
	}
	t.Fatalf("the inventory holds no credential named %q", name)
	return legionCredential{}
}

func (rig *legionStatusRig) title() string {
	rig.made++
	return fmt.Sprintf("Legion status probe %d", rig.made)
}

func (rig *legionStatusRig) issue(t *testing.T, labels []string, parent, status string) string {
	t.Helper()
	body := map[string]any{"project": brokerTestProject, "title": rig.title(), "force": true}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	if status != "" && status != model.IssueStatusTriage {
		if moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}); moved.Code != http.StatusOK {
			t.Fatalf("move %s to %s as a person: status=%d body=%s", key, status, moved.Code, moved.Body.String())
		}
	}
	return key
}

func requireRefused(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != status || refusal.Code != code {
		t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

const legionOtherProject = "OTH"

func (rig *legionStatusRig) brokerCredential(t *testing.T, name string, shape func(answer *ciphertoken.Introspection)) legionCredential {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	shape(&answer)
	token := "token." + caller.jkt
	rig.broker.Says(token, answer)
	return legionCredential{name: name, send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, method, path, token, body))
	}}
}

func (rig *legionStatusRig) provenSession(t *testing.T, session string) legionCredential {
	t.Helper()
	return rig.brokerCredential(t, "the broker token of "+session, func(answer *ciphertoken.Introspection) { answer.Session = session })
}

func (rig *legionStatusRig) publishRoles(t *testing.T, issue string, holders ...issueRoleHolder) {
	t.Helper()
	if holders == nil {
		holders = []issueRoleHolder{}
	}
	published := rig.credential(t, legionDaemonToken).send(t, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders", map[string]any{"holders": holders})
	if published.Code != http.StatusOK {
		t.Fatalf("the daemon's own token publishes %v on %s: status=%d body=%s", holders, issue, published.Code, published.Body.String())
	}
}

func architectOf(session string) issueRoleHolder {
	return issueRoleHolder{Role: "architect", Session: session}
}

func legionStatusChangePath(key string) string { return "/api/v1/issues/" + key + "/status-change" }

func (rig *legionStatusRig) managedTree(t *testing.T, shape treeShape) managedTree {
	t.Helper()
	tree := managedTree{root: rig.issue(t, []string{"legion"}, "", "in_progress")}
	rootHolders := []issueRoleHolder{architectOf(childStatusArchitect)}
	if shape.whole {
		rootHolders = append(rootHolders, issueRoleHolder{Role: "implementer", Session: implementerOfTheRoot})
	}
	rig.publishRoles(t, tree.root, rootHolders...)
	if shape.child != "" {
		tree.child = rig.issue(t, nil, tree.root, shape.child)
	}
	if shape.whole {
		requireTaken(t, "the daemon publishes the child's task holder", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
			"/api/v2/issues/"+tree.child+"/role-holder-session-set", map[string]any{"holders": []issueRoleHolderSetEntry{
				{Role: "implementer", Session: taskHolderOfTheChild, Claim: claimTokenOf(tree.child, "implementer"), WorksStep: true},
			}}), http.StatusOK)
		tree.sibling = rig.issue(t, nil, tree.root, "todo")
		tree.other = rig.issue(t, []string{"legion"}, "", "in_progress")
		otherArchitect := architectOfAnotherTree
		if shape.sharedArchitect {
			otherArchitect = childStatusArchitect
		}
		rig.publishRoles(t, tree.other, architectOf(otherArchitect))
	}
	return tree
}
