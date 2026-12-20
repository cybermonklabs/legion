//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	capabilityChecksPath  = "/api/v2/me/capability-checks"
	capabilityLiveCommand = "dispatch_issue_update"
	capabilityLiveRoute   = "/api/v2/issues/{key}"
	// capabilityLiveProject is the project seed makes, the one the project-scoped token names.
	capabilityLiveProject = "SRV"
)

// capabilityLiveWant is the verdict, and for a denial the code, that a credential class must get.
// An empty verdict is a class held to its PATCH's answer alone, and an empty code on a denial one
// whose code only that answer decides: every class is held to that answer too.
type capabilityLiveWant struct{ verdict, code string }

var capabilityLiveWants = map[string]capabilityLiveWant{
	"browser":            {"allowed", ""},
	"person-broker":      {"allowed", ""},
	"person-pod":         {"allowed", ""},
	"project-scoped":     {"allowed", ""},
	"box-sign-in":        {},
	"service-broker":     {"denied", "SIGN_IN_REQUIRED"},
	"results-only":       {"denied", "RESULTS_ONLY_TOKEN"},
	"approve-only":       {"denied", "APPROVE_ONLY_TOKEN"},
	"delegated":          {"denied", "DELEGATION_ONLY_TOKEN"},
	"read-only-broker":   {"denied", "READ_ONLY_TOKEN"},
	"read-only-personal": {"denied", "READ_ONLY_TOKEN"},
	"read-with-a-cut":    {"denied", ""},
	"writing-personal":   {"allowed", ""},
	"shared-agent":       {"allowed", ""},
	"service-token":      {"allowed", ""},
}

// capabilityLiveActing are the classes whose credential proves no session, so their call names
// the acting session in its body and their check names it in its policy.
var capabilityLiveActing = map[string]bool{
	"read-only-personal": true, "writing-personal": true, "shared-agent": true, "service-token": true,
}

// capabilityLiveAnswer keeps gaps raw, so a null list is told apart from an empty one.
type capabilityLiveAnswer struct {
	Command  string               `json:"command"`
	Decision string               `json:"decision"`
	Steps    []capabilityLiveStep `json:"steps"`
	Gaps     json.RawMessage      `json:"gaps"`
}

type capabilityLiveStep struct {
	Method  string `json:"method"`
	Route   string `json:"route"`
	Path    string `json:"path"`
	Verdict string `json:"verdict"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type capabilityLiveRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// TestCapabilityChecksLive holds each credential class's capability check to the answer of the
// call it judges on the real head server, and holds the base build to answering no such route. A
// missing input fails the proof rather than skipping a subtest.
func TestCapabilityChecksLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	base := openAPILiveBinary(t, e2eBaseBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	dispatchSlots.reserve(t, 2)
	rig := newE2ERig(t)
	// No DISPATCH_PROJECT_REPOSITORY_READERS: while it lists a subject, the server refuses a
	// service-account token 401 on every route but the repository read, this one included.
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_OIDC_ISSUER"] = rig.issuer
	settings["DISPATCH_OIDC_AUDIENCE"] = liveOpenAPIAudience
	server := rig.start(t, head, settings)
	client := openAPILiveClient(t, "127.0.0.1")
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("issuer sign-in did not set a session cookie: %s; %s; %s", signIn.started, signIn.authorized, signIn.called)
	}
	const checked, twin = "The issue each capability check reads", "Its twin, which each call writes"
	server.seed(t, checked, twin)
	testwait.Until(t, "Dispatch to discover the service token issuer", func() (healthBody, bool) {
		answer := readOpenAPILive(t, client, http.MethodGet, server.process.url("/healthz"), "", nil, "")
		health := openAPILiveJSON[healthBody](t, answer)
		return health, answer.status == http.StatusOK && health.ServiceTokens != nil && *health.ServiceTokens
	})
	credentials := append(openAPILiveCredentials(t, rig, server, client, signIn.cookie),
		capabilityLiveProjectScoped(rig), capabilityLivePersonPod(rig), capabilityLiveDelegated(rig))

	t.Run("verdicts", func(t *testing.T) {
		for _, credential := range credentials {
			t.Run(credential.name, func(t *testing.T) {
				proveCapabilityVerdict(t, client, server.process, credential, server.issues[checked], server.issues[twin])
			})
		}
	})
	t.Run("no-credential", func(t *testing.T) {
		answer := readOpenAPILive(t, client, http.MethodPost, server.process.url(capabilityChecksPath), e2eCanonicalHost, nil,
			capabilityLiveCheck(t, server.issues[checked], capabilityLiveCall("Renamed by no credential", false)))
		if answer.status != http.StatusUnauthorized {
			t.Fatalf("%s answered %d, want 401: %.512s", answer.request, answer.status, answer.body)
		}
		members := openAPILiveJSON[map[string]json.RawMessage](t, answer)
		for _, verdict := range []string{"decision", "steps"} {
			if _, found := members[verdict]; found {
				t.Errorf("%s answered 401 with a %s: %.512s", answer.request, verdict, answer.body)
			}
		}
	})
	t.Run("read-only-message", func(t *testing.T) {
		var shared string
		for _, name := range []string{"read-only-broker", "read-only-personal"} {
			for _, answer := range capabilityLiveReadOnly(t, client, server.process, capabilityLiveCredential(t, credentials, name)) {
				message := openAPILiveJSON[capabilityLiveRefusal](t, answer).Error
				if shared == "" {
					shared = message
				}
				if message != shared {
					t.Errorf("%s, %s: message %q, want the one message %q", name, answer.request, message, shared)
				}
			}
		}
		t.Logf("read-only message: %s", shared)
		for _, named := range []string{"the GET routes Dispatch classes as reads", "POST " + capabilityChecksPath} {
			if !strings.Contains(shared, named) {
				t.Errorf("the read-only message names no %q: %q", named, shared)
			}
		}
	})
	t.Run("base", func(t *testing.T) {
		old, _ := startOpenAPILive(t, base, settings, true)
		for _, name := range []string{"shared-agent", "person-broker"} {
			credential := capabilityLiveCredential(t, credentials, name)
			answer := capabilityLiveSend(t, client, old, credential, http.MethodPost, capabilityChecksPath, "",
				capabilityLiveCheck(t, server.issues[checked], capabilityLiveCall("Renamed at the base", capabilityLiveActing[name])))
			answer.require(t, http.StatusNotFound, "NO_ROUTE")
		}
		var shared string
		for _, answer := range capabilityLiveReadOnly(t, client, old, capabilityLiveCredential(t, credentials, "read-only-broker")) {
			message := openAPILiveJSON[capabilityLiveRefusal](t, answer).Error
			if shared == "" {
				shared = message
			}
			if message != shared {
				t.Errorf("base %s: message %q, want the one message %q", answer.request, message, shared)
			}
			for _, named := range []string{"caller-introspection", "POST " + capabilityChecksPath, "GET " + liveOpenAPIPath} {
				if strings.Contains(message, named) {
					t.Errorf("base %s: the read-only message names %q: %q", answer.request, named, message)
				}
			}
		}
		t.Logf("base read-only message: %s", shared)
	})
}

// capabilityLiveProjectScoped is a person's broker token held to the one project seed makes.
func capabilityLiveProjectScoped(rig *e2eRig) openAPILiveCredential {
	const token = "capability-project-scoped"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "capability-checks-project-session", Person: e2ePerson,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{capabilityLiveProject}, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	})
	return openAPILiveCredential{name: "project-scoped", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

// capabilityLivePersonPod is a token the broker minted for a person's pod: the person's broker
// token, marked as its pod's, which acts for its person but is refused the person's own decisions.
// A title change is none of them, so it answers as the person's broker token does.
func capabilityLivePersonPod(rig *e2eRig) openAPILiveCredential {
	const token = "capability-person-pod"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "capability-checks-pod-session", Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID,
		Thumbprint: rig.agent.JKT(), PersonPod: true,
	})
	return openAPILiveCredential{name: "person-pod", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

// capabilityLiveDelegated is the broker's registered-session delegation: a token whose subject is
// the session it proves and whose act is the Legion daemon of the one project seed makes. It may
// write only text answers in that project, so a title change is refused it.
func capabilityLiveDelegated(rig *e2eRig) openAPILiveCredential {
	const token, session = "capability-delegated", "capability-checks-delegated-session"
	rig.broker.Says(token, ciphertoken.Introspection{
		Active: true, Subject: session, Session: session, Person: e2ePerson,
		ProjectScope: ciphertoken.ProjectScopeDelegated, Projects: []string{capabilityLiveProject},
		Act:       &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + capabilityLiveProject},
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	})
	return openAPILiveCredential{name: "delegated", headers: func(t *testing.T, method, path string) http.Header {
		return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
	}}
}

// proveCapabilityVerdict asks the capability route about one title change of checked, then makes
// that call on twin, which has checked's project, status and priority, so the call changes
// nothing the check reads.
func proveCapabilityVerdict(t *testing.T, client *http.Client, process *dispatchProcess, credential openAPILiveCredential, checked, twin string) {
	t.Helper()
	want, named := capabilityLiveWants[credential.name]
	if !named {
		t.Fatalf("no verdict is named for the class %s", credential.name)
	}
	call := capabilityLiveCall("Renamed by the "+credential.name+" call", capabilityLiveActing[credential.name])
	check := capabilityLiveSend(t, client, process, credential, http.MethodPost, capabilityChecksPath, "", capabilityLiveCheck(t, checked, call))
	check.require(t, http.StatusOK, "")
	answer := openAPILiveJSON[capabilityLiveAnswer](t, check)
	patch := capabilityLiveSend(t, client, process, credential, http.MethodPatch, "/api/v2/issues/"+twin,
		"capability-checks-"+credential.name, capabilityLiveJSON(t, call))
	verdict, code := "allowed", ""
	switch {
	case patch.status >= http.StatusOK && patch.status < http.StatusMultipleChoices:
	case patch.status >= http.StatusBadRequest && patch.status < http.StatusInternalServerError:
		verdict, code = "denied", errorCodeOf(string(patch.body))
	default:
		t.Fatalf("%s answered %d: %.512s", patch.request, patch.status, patch.body)
	}
	if len(answer.Steps) != 1 {
		t.Fatalf("%s answered %d steps, want one: %.1024s", check.request, len(answer.Steps), check.body)
	}
	step := answer.Steps[0]
	t.Logf("check: %s %q, %q; %s: %d %q", step.Verdict, step.Code, step.Message, patch.request, patch.status, code)
	if step.Method != http.MethodPatch || step.Route != capabilityLiveRoute || step.Path != "/api/v2/issues/"+checked {
		t.Errorf("step %s %s at %s, want %s %s at /api/v2/issues/%s", step.Method, step.Route, step.Path, http.MethodPatch, capabilityLiveRoute, checked)
	}
	if step.Verdict != verdict || step.Code != code {
		t.Errorf("verdict %s %q (reason %q), want the PATCH's %s %q", step.Verdict, step.Code, step.Reason, verdict, code)
	}
	if answer.Command != capabilityLiveCommand || answer.Decision != step.Verdict || string(bytes.TrimSpace(answer.Gaps)) != "[]" {
		t.Errorf("answer command %q, decision %q, gaps %s; want %s, the step's verdict and []", answer.Command, answer.Decision, answer.Gaps, capabilityLiveCommand)
	}
	if want.verdict != "" && (step.Verdict != want.verdict || (want.code != "" && step.Code != want.code)) {
		t.Errorf("verdict %s %q, want %s %q", step.Verdict, step.Code, want.verdict, want.code)
	}
}

// capabilityLiveCall is one dispatch_issue_update's arguments: the PATCH's body, and its check's
// policy. The acting session is the value the body takes, which the route copies into the step.
func capabilityLiveCall(title string, acting bool) map[string]any {
	call := map[string]any{"title": title}
	if acting {
		call["actor"] = map[string]string{"kind": "session", "id": e2eSession}
	}
	return call
}

func capabilityLiveCheck(t *testing.T, issue string, call map[string]any) string {
	t.Helper()
	return capabilityLiveJSON(t, map[string]any{
		"command": capabilityLiveCommand, "targets": map[string]string{"issue": issue}, "policy": call,
	})
}

func capabilityLiveJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// capabilityLiveSend sends one request as credential, with the Origin a browser's write carries
// and, where key is set, the Idempotency-Key an /api/v2 write takes.
func capabilityLiveSend(t *testing.T, client *http.Client, process *dispatchProcess, credential openAPILiveCredential, method, path, key, body string) serviceDescReply {
	t.Helper()
	headers := credential.headers(t, method, path)
	if headers.Get("Cookie") != "" {
		headers.Set("Origin", e2eCanonical)
	}
	if key != "" {
		headers.Set("Idempotency-Key", strconv.Quote(key))
	}
	return readOpenAPILive(t, client, method, process.url(path), e2eCanonicalHost, headers, body)
}

// capabilityLiveReadOnly sends a read-only credential to a write on /api/v2, a write on /api/v1
// and GET /ws/live, and answers each refusal once it is 403 READ_ONLY_TOKEN.
func capabilityLiveReadOnly(t *testing.T, client *http.Client, process *dispatchProcess, credential openAPILiveCredential) []serviceDescReply {
	t.Helper()
	call := capabilityLiveCall("Must not run", capabilityLiveActing[credential.name])
	call["project"] = capabilityLiveProject
	body := capabilityLiveJSON(t, call)
	var answers []serviceDescReply
	for _, request := range []struct{ method, path, key, body string }{
		{http.MethodPost, "/api/v2/issues", "capability-checks-read-only", body},
		{http.MethodPost, "/api/v1/issues", "", body},
		{http.MethodGet, "/ws/live", "", ""},
	} {
		answer := capabilityLiveSend(t, client, process, credential, request.method, request.path, request.key, request.body)
		answer.require(t, http.StatusForbidden, "READ_ONLY_TOKEN")
		answers = append(answers, answer)
	}
	return answers
}

func capabilityLiveCredential(t *testing.T, credentials []openAPILiveCredential, name string) openAPILiveCredential {
	t.Helper()
	for _, credential := range credentials {
		if credential.name == name {
			return credential
		}
	}
	t.Fatalf("no credential class %s", name)
	return openAPILiveCredential{}
}
