// legion_rig_test.go is a server whose broker-token check asks a stub broker, the project
// brokerTestProject, and one inventory of the credentials that may write in that project
// (newLegionStatusRig), which the tests of the P0 scope, the resolved priorities, the role
// holders, the consented tokens, the legion label and the broker tokens send their writes from.
// The tests need DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The names of the four credentials of the inventory that a test selects by name.
const (
	legionSharedToken       = "the shared token"
	legionDaemonToken       = "the daemon's broker token"
	legionBrowserSignIn     = "a browser sign-in"
	legionPersonScopedToken = "a broker token scoped to a person"
)

// legionVerdict is what the checks in front of the handler do with a credential's write.
type legionVerdict int

const (
	// legionTaken is a credential that the checks in front of the handler let through.
	legionTaken legionVerdict = iota
	// legionRefusedFirst is a credential that a check in front of the handler refuses for every
	// write, with a code of its own.
	legionRefusedFirst
)

// legionCredential is one credential of the inventory.
type legionCredential struct {
	name    string
	verdict legionVerdict
	// code is the code of the check in front of the handler, for a legionRefusedFirst credential.
	code string
	// send sends one request with the credential. A bearer that proves no session of its own
	// must name one in the body's actor, so send adds the actor when the body names none.
	send func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

// legionStatusRig is a server whose broker-token check asks a stub broker, the project
// brokerTestProject, and the inventory of credentials that may write in that project.
type legionStatusRig struct {
	*brokerTokenRig
	credentials []legionCredential
	// made counts the issues the rig made, so that each title is a new one.
	made int
}

// newLegionStatusRig builds the server with the test server's default options
// (newLegionStatusRigOn).
func newLegionStatusRig(t *testing.T) *legionStatusRig {
	t.Helper()
	return newLegionStatusRigOn(t, testServerOptions{})
}

// newLegionStatusRigOn builds the server from serving, with the project and the inventory:
//
//   - The checks in front of the handler let through: the shared token; the shared token whose
//     body's actor names the daemon's session, since a bearer's body can name any session and
//     proves none; a personal token that holds no scope; a project's broker token, named and
//     acting for a person; a job's broker token, named (of the rig's project) and public, each
//     naming a service and no person and holding no scope, which the sign-in check lets write as
//     its service; a pod's own Kubernetes token; a browser sign-in; a personal token that holds
//     person; a broker token scoped to a person; the daemon's broker token, named, of the daemon's
//     session, whose scope is legion-status.
//   - A check in front of the handler refuses, each with its own code: a read-only broker token
//     (403 READ_ONLY_TOKEN), and the broker token of a machine nobody signed in on, which names a
//     service and no person under the project scope person (403 SIGN_IN_REQUIRED).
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
		{name: "a pod's Kubernetes token", send: bearer(issuer.mint(t, serviceTokenAudience), sessionActor())},
		{name: legionBrowserSignIn, send: func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, body, brokerTestPerson)
		}},
		{name: "a personal token holding person", send: bearer(personalTokenHolding(t, rig.database, model.ScopePerson), sessionActor())},
		{name: legionPersonScopedToken, send: broker("a-person-scoped-token", personScoped)},
		{name: legionDaemonToken, send: broker("the-daemon-token", liveDaemonToken(caller.jkt))},
		{name: "a read-only broker token", verdict: legionRefusedFirst, code: contracts.DispatchReadOnlyToken,
			send: broker("a-read-only-token", readOnlyToken(caller.jkt))},
		{name: "the broker token of a machine nobody signed in on", verdict: legionRefusedFirst, code: contracts.DispatchSignInRequired,
			send: broker("a-service-token", serviceOnlyToken(caller.jkt))},
	}
	return rig
}

// bearer sends a request with token as its bearer, naming actor in the body where the body names
// no actor: a bearer that proves no session names the one it acts as.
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

// credential is the credential of the inventory named name.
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

// title is a new issue title.
func (rig *legionStatusRig) title() string {
	rig.made++
	return fmt.Sprintf("Legion status probe %d", rig.made)
}

// issue makes an issue of brokerTestProject as a person: with labels, under parent (a root when
// parent is empty), and then moved to status. An empty status keeps triage, the status of every
// new issue.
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

// guardedIssueState is an issue's status, labels and parent, and the sequence that every write of
// the issue moves.
type guardedIssueState struct {
	status  string
	labels  []string
	parent  *string
	lastSeq int
}

func readLegionIssue(t *testing.T, database *store.Store, key string) guardedIssueState {
	t.Helper()
	var state guardedIssueState
	if err := database.Pool.QueryRow(context.Background(),
		`select status, labels, parent_key, last_seq from issues where key = $1`, key,
	).Scan(&state.status, &state.labels, &state.parent, &state.lastSeq); err != nil {
		t.Fatalf("read issue %s: %v", key, err)
	}
	return state
}

// requireRefused fails unless response is a refusal with status and code.
func requireRefused(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != status || refusal.Code != code {
		t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

// legionOtherProject is a project beside brokerTestProject. A parent may be an issue of another
// project (validateIssueParent).
const legionOtherProject = "OTH"

// brokerCredential readies a broker-issued token on the rig's stub broker and answers its
// credential: liveNamedToken, a token of brokerTestProject that acts for brokerTestPerson and
// holds no scope, with shape applied to it. Each call presents a token and a key of its own, so
// no answer that the server keeps for one token answers another.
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

// provenSession is a broker-issued token of brokerTestProject that proves session and holds no
// scope: the token an architect's claim presents once it is ready.
func (rig *legionStatusRig) provenSession(t *testing.T, session string) legionCredential {
	t.Helper()
	return rig.brokerCredential(t, "the broker token of "+session, func(answer *ciphertoken.Introspection) { answer.Session = session })
}

// publishRoles publishes holders as the role holders of issue from the daemon's own broker
// token (putIssueRoleHolders).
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

// architectOf is the pair that names session as an issue's architect.
func architectOf(session string) issueRoleHolder {
	return issueRoleHolder{Role: "architect", Session: session}
}

// legionStatusChangePath is the status-change route of key.
func legionStatusChangePath(key string) string { return "/api/v1/issues/" + key + "/status-change" }
