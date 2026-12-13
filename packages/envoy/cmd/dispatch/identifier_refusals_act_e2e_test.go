//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	actRowSideLeft  = "ACTCRLEFTA"
	actRowSideRight = "ACTCRRIGHTB"

	actRowOtherSession         = "0195d1a0-3242-7000-8000-00000000a2e9"
	actRowFollowerTarget       = "0195d1a0-3242-7000-8000-00000000a2f1"
	actRowSubscriberTarget     = "0195d1a0-3242-7000-8000-00000000a2f2"
	actRowBroadcastTarget      = "0195d1a0-3242-7000-8000-00000000a2f3"
	actRowInterruptTarget      = "0195d1a0-3242-7000-8000-00000000a2f4"
	actRowMessageTarget        = "0195d1a0-3242-7000-8000-00000000a2f5"
	actRowRewordSession        = "0195d1a0-3242-7000-8000-00000000a2f6"
	actRowApproveBrokerToken   = "actrow-broker-approve-only-token"
	actRowApproveBrokerSession = "0195d1a0-3242-7000-8000-00000000a2b1"
)

type actRowCredKind int

const (
	actRowCredPersonal actRowCredKind = iota
	actRowCredBrokerOwn
	actRowCredBrokerOther
)

type actRowSeedPair struct {
	Source string
	ID     string
}

type actRowStackState struct {
	mu                      sync.Mutex
	personalApproveToken    string
	personalApproveWarmedAt time.Time
	approveBrokerRegistered bool
	interruptSubscribed     bool
	broadcastRegistered     bool
	readFixtures            *actRowReadFixtures
}

type actRowReadFixtures struct {
	IssueKey        string
	PrimaryDocID    string
	ProjectDocID    string
	ProjectDocSlug  string
	AgentDocID      string
	AskID           string
	CommentID       string
	MessageID       string
	BroadcastID     string
	DefinitionID    string
	AgentTokenID    string
	DecisionBlockID string
	DecisionDocID   string
	DecisionSHA256  string
	ThreadID        string
}

var (
	actRowStackStatesMu sync.Mutex
	actRowStackStates   = map[*identifierRoleStack]*actRowStackState{}

	actRowSeedsMu sync.Mutex
	actRowSeeds   = map[int64]map[*identifierRoleStack][]actRowSeedPair{}
)

func actRowStateFor(stack *identifierRoleStack) *actRowStackState {
	actRowStackStatesMu.Lock()
	defer actRowStackStatesMu.Unlock()
	st := actRowStackStates[stack]
	if st == nil {
		st = &actRowStackState{}
		actRowStackStates[stack] = st
	}
	return st
}

func actRowRecordSeed(seq int64, stack *identifierRoleStack, source, id string) {
	if id == "" {
		return
	}
	actRowSeedsMu.Lock()
	defer actRowSeedsMu.Unlock()
	byStack := actRowSeeds[seq]
	if byStack == nil {
		byStack = map[*identifierRoleStack][]actRowSeedPair{}
		actRowSeeds[seq] = byStack
	}
	byStack[stack] = append(byStack[stack], actRowSeedPair{Source: source, ID: id})
}

func actRowReadSeeds(seq int64, stack *identifierRoleStack) []actRowSeedPair {
	actRowSeedsMu.Lock()
	defer actRowSeedsMu.Unlock()
	if byStack := actRowSeeds[seq]; byStack != nil {
		return slices.Clone(byStack[stack])
	}
	return nil
}

func actRowEnsurePersonalApproveToken(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.personalApproveToken == "" {
		h := stack.credentialHeaders(t, credPersonCookie, http.MethodPost, "/api/v1/me/agent-tokens")
		h.Set("User-Agent", "actrow-mint-approve-"+stack.Role)
		body := fmt.Sprintf(`{"name":"actrow-%s-approve","scopes":["person","approve"]}`, stack.Role)
		ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Process.url("/api/v1/me/agent-tokens"), idRefCanonicalHost, h, body)
		if ans.status != http.StatusCreated {
			t.Fatalf("%s mint personal person+approve token: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		var out struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(ans.body, &out); err != nil || out.Token == "" {
			t.Fatalf("%s decode minted person+approve token: err=%v body=%s", stack.Role, err, string(ans.body))
		}
		st.personalApproveToken = out.Token
	}
	// Touch last_used_at before the refusal effect snapshot so authentication within the
	// one-minute update window does not mutate agent_tokens during a refused request.
	if time.Since(st.personalApproveWarmedAt) > 30*time.Second {
		h := http.Header{
			"Authorization": {"Bearer " + st.personalApproveToken},
			"User-Agent":    {"actrow-warm-approve-" + stack.Role},
		}
		ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Process.url("/api/v1/whoami"), idRefCanonicalHost, h, "")
		if ans.status != http.StatusOK {
			t.Fatalf("%s warm personal person+approve token: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		st.personalApproveWarmedAt = time.Now()
	}
	return st.personalApproveToken
}

func actRowEnsureApproveBrokerToken(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.approveBrokerRegistered {
		return
	}
	stack.Rig.broker.Says(actRowApproveBrokerToken, ciphertoken.Introspection{
		Active:       true,
		Session:      actRowApproveBrokerSession,
		Person:       idRefPersonEmail,
		ProjectScope: ciphertoken.ProjectScopePerson,
		Scope:        ciphertoken.ScopeApprove,
		ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   stack.Rig.agentCaller.JKT(),
	})
	st.approveBrokerRegistered = true
}

func actRowBrokerSessionFor(needsApprove bool) string {
	if needsApprove {
		return actRowApproveBrokerSession
	}
	return idRefBrokerSession
}

func actRowApplyCredential(t *testing.T, stack *identifierRoleStack, req *identifierBuiltRequest, kind actRowCredKind, needsApprove bool) {
	t.Helper()
	if req.Headers == nil {
		req.Headers = http.Header{}
	}
	switch kind {
	case actRowCredPersonal:
		if needsApprove {
			tok := actRowEnsurePersonalApproveToken(t, stack)
			req.Credential = credUnauthenticated
			req.Headers.Set("Authorization", "Bearer "+tok)
		} else {
			req.Credential = credPersonalPerson
		}
	case actRowCredBrokerOwn, actRowCredBrokerOther:
		if needsApprove {
			actRowEnsureApproveBrokerToken(t, stack)
			signed := stack.Rig.agentCaller.Signed(t, req.Method, idRefCanonicalOrigin+req.Path, actRowApproveBrokerToken)
			req.Credential = credUnauthenticated
			req.Headers.Set("Authorization", signed.Header.Get("Authorization"))
			req.Headers.Set("DPoP", signed.Header.Get("DPoP"))
		} else {
			req.Credential = credBrokerPerson
		}
	}
}

func actRowCredKindFromBranch(branch string) actRowCredKind {
	switch {
	case strings.HasSuffix(branch, "broker-own-session"):
		return actRowCredBrokerOwn
	case strings.HasSuffix(branch, "broker-other-session"):
		return actRowCredBrokerOther
	default:
		return actRowCredPersonal
	}
}

func actRowSessionValue(form string, kind actRowCredKind, ownSession string) (string, []identifierSideTokenPair) {
	switch kind {
	case actRowCredPersonal:
		switch form {
		case "leading":
			return "\r" + actRowSideLeft + "-" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return actRowSideLeft + "-" + actRowSideRight + "\r", []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "only":
			return "\r", nil
		case "ordinary":
			return actRowSideLeft + "-clean-" + actRowSideRight, nil
		case "lf":
			return actRowSideLeft + "\n" + actRowSideRight, nil
		case "crlf":
			return actRowSideLeft + "\r\n" + actRowSideRight, nil
		}
	case actRowCredBrokerOwn:
		switch form {
		case "leading":
			return "\r" + ownSession, nil
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return ownSession + "\r", nil
		case "only":
			return "\r", nil
		case "ordinary":
			return ownSession, nil
		case "lf":
			return ownSession + "\n", nil
		case "crlf":
			return ownSession + "\r\n", nil
		}
	case actRowCredBrokerOther:
		switch form {
		case "leading":
			return "\r" + actRowSideLeft + "-" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "interior":
			return actRowSideLeft + "\r" + actRowSideRight, []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "trailing":
			return actRowSideLeft + "-" + actRowSideRight + "\r", []identifierSideTokenPair{{FieldID: "session", Left: actRowSideLeft, Right: actRowSideRight}}
		case "only":
			return "\r", nil
		case "ordinary":
			return actRowOtherSession, nil
		case "lf":
			return actRowSideLeft + "\n" + actRowSideRight, nil
		case "crlf":
			return actRowSideLeft + "\r\n" + actRowSideRight, nil
		}
	}
	panic("actRowSessionValue: unsupported form " + form)
}

func actRowAppendQueryParam(path, key, val string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + key + "=" + url.QueryEscape(val)
}

func actRowExtraTables(effects []string) []string {
	var tables []string
	for _, eff := range effects {
		if eff == "" || eff == "request_keys" || eff == "accesslog-note" || strings.Contains(eff, ":") {
			continue
		}
		if isSafeSQLIdent(eff) && !slices.Contains(tables, eff) {
			tables = append(tables, eff)
		}
	}
	return tables
}

func actRowMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(b)
}

func actRowSendAs(t *testing.T, stack *identifierRoleStack, cred identifierCredentialKind, method, path, body string) httpAnswer {
	t.Helper()
	h := stack.credentialHeaders(t, cred, method, path)
	h.Set("User-Agent", "actrow-seed-"+stack.Role)
	return doHTTPRequest(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
}

func actRowSendApprove(t *testing.T, stack *identifierRoleStack, method, path, body string) httpAnswer {
	t.Helper()
	tok := actRowEnsurePersonalApproveToken(t, stack)
	h := http.Header{
		"Authorization": {"Bearer " + tok},
		"User-Agent":    {"actrow-seed-approve-" + stack.Role},
	}
	return doHTTPRequest(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
}

func actRowRegisterListenerSession(t *testing.T, stack *identifierRoleStack, sessionID, title string, topics []string) {
	t.Helper()
	if topics == nil {
		topics = []string{}
	}
	body := actRowMustJSON(t, map[string]any{
		"session_id":      sessionID,
		"topics":          topics,
		"dir":             "/work/actrow",
		"title":           title,
		"self_subscribed": true,
		"delivery":        map[string]any{"consumer": true, "epoch": "e1"},
	})
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), "", h, body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s register listener session %s: status=%d body=%s", stack.Role, sessionID, ans.status, string(ans.body))
	}
}

func actRowEnsureBroadcastSession(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.broadcastRegistered {
		actRowRegisterListenerSession(t, stack, actRowBroadcastTarget, "actrow-broadcast", []string{})
		st.broadcastRegistered = true
	}
	return actRowBroadcastTarget
}

func actRowEnsureInterruptResponder(t *testing.T, stack *identifierRoleStack) string {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.interruptSubscribed {
		subject := contracts.AgentStreamControlSubject(actRowInterruptTarget)
		sub, err := stack.Probes.NATSConn.Subscribe(subject, func(msg *natsgo.Msg) {
			if msg.Reply == "" {
				return
			}
			stack.Probes.AgentStreamStops.Add(1)
			_ = stack.Probes.NATSConn.Publish(msg.Reply, []byte(`{"v":1,"outcome":"stopped","withdrawn":[]}`))
		})
		if err != nil {
			t.Fatalf("%s subscribe interrupt responder %s: %v", stack.Role, subject, err)
		}
		if err := stack.Probes.NATSConn.Flush(); err != nil {
			t.Fatalf("%s flush interrupt responder: %v", stack.Role, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		st.interruptSubscribed = true
	}
	return actRowInterruptTarget
}

// --- Seed helpers (all through real HTTP APIs on the target stack) ---

type actRowSeededIssue struct {
	Key          string
	PrimaryDocID string
}

func actRowSeedIssue(t *testing.T, env *identifierCaseEnv, title string) actRowSeededIssue {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"project": env.Project,
		"title":   fmt.Sprintf("%s %d", title, env.Seq),
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed issue: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
	var out struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("%s decode seeded issue: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "issues.key", out.Key)
	actRowRecordSeed(env.Seq, env.Stack, "artifacts.id", out.PrimaryArtifactID)
	return actRowSeededIssue{Key: out.Key, PrimaryDocID: out.PrimaryArtifactID}
}

func actRowSeedIssueDoc(t *testing.T, env *identifierCaseEnv, issueKey, name, content string) (id, slug string) {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed issue doc %s: status=%d body=%s", env.Stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode seeded issue doc: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "artifacts.id", out.Artifact.ID)
	return out.Artifact.ID, out.Artifact.Slug
}

func actRowSeedProjectDoc(t *testing.T, env *identifierCaseEnv, name, content string) (id, slug string) {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/projects/"+env.Project+"/artifacts", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed project doc %s: status=%d body=%s", env.Stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode seeded project doc: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "artifacts.id", out.Artifact.ID)
	return out.Artifact.ID, out.Artifact.Slug
}

func actRowSeedAsk(t *testing.T, env *identifierCaseEnv, issueKey, question string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"question": question,
		"options": []map[string]string{
			{"label": "Yes", "description": "Proceed"},
			{"label": "No", "description": "Hold"},
		},
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans := actRowSendAs(t, env.Stack, credSharedAgent, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed ask on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded ask: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "asks.id", out.ID)
	return out.ID
}

func actRowSeedPersonComment(t *testing.T, env *identifierCaseEnv, issueKey, text string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body": text,
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed person comment on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded comment: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "comments.id", out.ID)
	return out.ID
}

func actRowSeedSuggestionComment(t *testing.T, env *identifierCaseEnv, issueKey, docSlug string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body":       "Replace quick with brisk.",
		"anchor":     map[string]any{"artifact": docSlug, "quote": "quick"},
		"suggestion": map[string]string{"replace_with": "brisk"},
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed suggestion comment on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded suggestion comment: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "comments.id", out.ID)
	return out.ID
}

func actRowSeedPersonMessage(t *testing.T, env *identifierCaseEnv, issueKey, text string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"body": text,
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed person message on %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded message: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "messages.id", out.ID)
	return out.ID
}

func actRowSeedAgentToken(t *testing.T, env *identifierCaseEnv, label string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"name":   fmt.Sprintf("actrow-target-%s-%d", label, env.Seq),
		"scopes": []string{"person"},
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/me/agent-tokens", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s seed target agent token: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode seeded agent token: err=%v body=%s", env.Stack.Role, err, string(ans.body))
	}
	actRowRecordSeed(env.Seq, env.Stack, "agent_tokens.id", out.ID)
	return out.ID
}

func actRowSeedDecision(t *testing.T, env *identifierCaseEnv, issueKey, blockID string) (docID, textSHA string) {
	t.Helper()
	content := fmt.Sprintf(":::decision{#%s}\nKeep this decision for testing.\n:::\n", blockID)
	docID, _ = actRowSeedIssueDoc(t, env, issueKey, fmt.Sprintf("decisions-%d.md", env.Seq), content)
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodGet, "/api/v1/issues/"+issueKey+"/decisions", "")
	if ans.status != http.StatusOK {
		t.Fatalf("%s read issue decisions for %s: status=%d body=%s", env.Stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		Decisions []struct {
			BlockID    string `json:"block_id"`
			TextSHA256 string `json:"text_sha256"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil {
		t.Fatalf("%s decode decisions for %s: %v", env.Stack.Role, issueKey, err)
	}
	for _, d := range out.Decisions {
		if d.BlockID == blockID {
			return docID, d.TextSHA256
		}
	}
	t.Fatalf("%s decision block %s not found in %s", env.Stack.Role, blockID, string(ans.body))
	return "", ""
}

func actRowSeedSpecSource(t *testing.T, env *identifierCaseEnv) {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"branch": idRefGitHubBranch,
		"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	path := fmt.Sprintf("/api/v1/projects/%s/spec-sources/%s/%s", env.Project, idRefGitHubOwner, idRefGitHubRepo)
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, path, body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s seed spec source: status=%d body=%s", env.Stack.Role, ans.status, string(ans.body))
	}
}

func actRowSeedNodeForIssue(t *testing.T, env *identifierCaseEnv, issueKey string) string {
	t.Helper()
	body := actRowMustJSON(t, map[string]any{
		"kind": "trade-off",
		"on":   "dispatch://" + issueKey + "/spec",
	})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/lenses", body)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create node-state lens: status=%d", env.Stack.Role, ans.status)
	}
	var out struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" || out.Address == "" {
		t.Fatalf("%s decode node-state lens: err=%v", env.Stack.Role, err)
	}
	actRowRecordSeed(env.Seq, env.Stack, "graph_nodes.id", out.ID)
	actRowRecordSeed(env.Seq, env.Stack, "graph_nodes.address", out.Address)
	return url.PathEscape(out.Address)
}

func actRowSeedProposedNode(t *testing.T, env *identifierCaseEnv, issueKey string) string {
	t.Helper()
	nodeID := actRowSeedNodeForIssue(t, env, issueKey)
	body := actRowMustJSON(t, map[string]any{"state": "proposed"})
	ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/issues/"+issueKey+"/nodes/"+nodeID+"/state", body)
	if ans.status != http.StatusOK {
		t.Fatalf("%s move node %s to proposed: status=%d body=%s", env.Stack.Role, nodeID, ans.status, string(ans.body))
	}
	return nodeID
}

// --- DB-verified B-to-H comparison binder ---

var actRowBindableTables = []struct {
	table string
	query string
}{
	{"events", `SELECT EXISTS (SELECT 1 FROM events WHERE id::text = $1)`},
	{"issues", `SELECT EXISTS (SELECT 1 FROM issues WHERE key = $1)`},
	{"artifacts", `SELECT EXISTS (SELECT 1 FROM artifacts WHERE id::text = $1)`},
	{"artifact_versions", `SELECT EXISTS (SELECT 1 FROM artifact_versions WHERE id::text = $1)`},
	{"artifact_reviews", `SELECT EXISTS (SELECT 1 FROM artifact_reviews WHERE id::text = $1)`},
	{"asks", `SELECT EXISTS (SELECT 1 FROM asks WHERE id::text = $1)`},
	{"ask_rewrites", `SELECT EXISTS (SELECT 1 FROM ask_rewrites WHERE id::text = $1)`},
	{"comments", `SELECT EXISTS (SELECT 1 FROM comments WHERE id::text = $1)`},
	{"messages", `SELECT EXISTS (SELECT 1 FROM messages WHERE id::text = $1)`},
	{"broadcasts", `SELECT EXISTS (SELECT 1 FROM broadcasts WHERE id::text = $1)`},
	{"agent_tokens", `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE id::text = $1)`},
	{"definitions", `SELECT EXISTS (SELECT 1 FROM definitions WHERE id::text = $1)`},
	{"graph_nodes", `SELECT EXISTS (SELECT 1 FROM graph_nodes WHERE id::text = $1)`},
	{"graph_tuples", `SELECT EXISTS (SELECT 1 FROM graph_tuples WHERE id::text = $1)`},
	{"decision_keeps", `SELECT EXISTS (SELECT 1 FROM decision_keeps WHERE id::text = $1)`},
	{"writing_check_events", `SELECT EXISTS (SELECT 1 FROM writing_check_events WHERE id::text = $1)`},
}

func actRowBindComparison(seq int64) func(t *testing.T, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	return func(t *testing.T, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
		t.Helper()
		if built.IDPaths == nil {
			built.IDPaths = map[string]string{}
		}
		if built.TimestampPaths == nil {
			built.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		lSeeds := actRowReadSeeds(seq, leftStack)
		rSeeds := actRowReadSeeds(seq, rightStack)
		if len(lSeeds) == len(rSeeds) {
			for i := range lSeeds {
				if lSeeds[i].Source == rSeeds[i].Source && lSeeds[i].ID != "" && rSeeds[i].ID != "" {
					_ = binder.BindPair(lSeeds[i].ID, rSeeds[i].ID, lSeeds[i].Source)
				}
			}
		}
		if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
			return
		}
		lVal, lErr := decodeStrictJSON(leftAns.body)
		rVal, rErr := decodeStrictJSON(rightAns.body)
		if lErr != nil || rErr != nil {
			return
		}
		actRowBindWalk(t, "$", lVal, rVal, built, leftStack, rightStack, binder)
	}
}

func actRowBindWalk(
	t *testing.T, path string, left, right any,
	built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, binder *identifierIDBinder,
) {
	t.Helper()
	switch lv := left.(type) {
	case map[string]any:
		rv, ok := right.(map[string]any)
		if !ok {
			return
		}
		for k, lChild := range lv {
			if rChild, exists := rv[k]; exists {
				actRowBindWalk(t, path+"."+k, lChild, rChild, built, leftStack, rightStack, binder)
			}
		}
	case []any:
		rv, ok := right.([]any)
		if !ok || len(lv) != len(rv) {
			return
		}
		for i := range lv {
			actRowBindWalk(t, fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i], built, leftStack, rightStack, binder)
		}
	default:
		if jsonEqualExact(left, right) {
			return
		}
		ls, lok := jsonScalarString(left)
		rs, rok := jsonScalarString(right)
		if !lok || !rok || ls == "" || rs == "" {
			return
		}
		if src, ok := binder.match(ls, rs); ok {
			built.IDPaths[path] = src
			return
		}
		if lStr, ok1 := left.(string); ok1 {
			if rStr, ok2 := right.(string); ok2 {
				if lt, err1 := time.Parse(time.RFC3339Nano, lStr); err1 == nil {
					if rt, err2 := time.Parse(time.RFC3339Nano, rStr); err2 == nil {
						built.TimestampPaths[path] = identifierTimestampBinding{
							SourceColumn:  "response.timestamp",
							LeftExpected:  lt,
							RightExpected: rt,
						}
						return
					}
				}
				// Minted personal agent tokens are cryptographically random secret strings (dsp_...)
				// whose prefix is stored in agent_tokens.prefix; verify prefix in both DBs.
				if strings.HasPrefix(lStr, "dsp_") && strings.HasPrefix(rStr, "dsp_") && len(lStr) >= 12 && len(rStr) >= 12 {
					var lOK, rOK bool
					_ = leftStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE prefix = $1)`, lStr[:12]).Scan(&lOK)
					_ = rightStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE prefix = $1)`, rStr[:12]).Scan(&rOK)
					if lOK && rOK {
						if err := binder.BindPair(lStr, rStr, "agent_tokens.token"); err == nil {
							built.IDPaths[path] = "agent_tokens.token"
						}
						return
					}
				}
				if strings.HasSuffix(path, ".prefix") {
					var lOK, rOK bool
					_ = leftStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE prefix = $1)`, lStr).Scan(&lOK)
					_ = rightStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM agent_tokens WHERE prefix = $1)`, rStr).Scan(&rOK)
					if lOK && rOK {
						if err := binder.BindPair(lStr, rStr, "agent_tokens.prefix"); err == nil {
							built.IDPaths[path] = "agent_tokens.prefix"
						}
						return
					}
				}
			}
		}
		for _, tbl := range actRowBindableTables {
			var lOK, rOK bool
			if err := leftStack.Pool.QueryRow(context.Background(), tbl.query, ls).Scan(&lOK); err != nil || !lOK {
				continue
			}
			if err := rightStack.Pool.QueryRow(context.Background(), tbl.query, rs).Scan(&rOK); err != nil || !rOK {
				continue
			}
			if err := binder.BindPair(ls, rs, tbl.table+".id"); err == nil {
				built.IDPaths[path] = tbl.table + ".id"
			}
			return
		}
	}
}

// --- Declarative row-2 entry registration ---

type actRowEntryDef struct {
	ID           string
	Method       string
	Pattern      string
	Field        string
	Branch       string
	Forms        []string
	NeedsApprove bool
}

type actRowRouteBuilder func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string, credKind actRowCredKind, sessionVal string, sideTokens []identifierSideTokenPair) identifierBuiltRequest

var (
	actRowFormsPerson     = []string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"}
	actRowFormsBrokerOwn  = []string{"leading", "trailing", "only", "interior", "ordinary", "lf", "crlf"}
	actRowFormsBrokerOth  = []string{"leading", "interior", "trailing", "ordinary", "lf", "crlf"}
	actRowFormsRewordQ    = []string{"leading", "trailing", "only", "interior", "ordinary", "lf", "crlf"}
	actRowFormsRewordActP = []string{"only", "interior", "leading", "trailing", "ordinary", "lf", "crlf"}
	actRowFormsRewordActB = []string{"leading", "trailing", "interior", "only", "ordinary", "lf", "crlf"}
	actRowFormsRead       = []string{"ordinary", "lf", "crlf"}
)

func actRowExpectWarning(entry identifierInventoryEntry, form string) (bool, string) {
	if form == "ordinary" || form == "lf" || form == "crlf" {
		return false, ""
	}
	if _, answered := entry.AnsweredBy[form]; answered {
		return true, "actor.id"
	}
	if entry.Field == "?session" {
		return true, "session"
	}
	return true, "actor.id"
}

func actRowRegisterDefs(defs []actRowEntryDef, routeFn actRowRouteBuilder) {
	for _, d := range defs {
		def := d
		registerIdentifierEntryBuilder(
			def.ID,
			identifierEntryKey{
				Method:  def.Method,
				Pattern: def.Pattern,
				Field:   def.Field,
				Branch:  def.Branch,
			},
			def.Forms,
			func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
				t.Helper()
				credKind := actRowCredKindFromBranch(entry.Branch)
				ownSess := actRowBrokerSessionFor(def.NeedsApprove)
				val, sideToks := actRowSessionValue(form, credKind, ownSess)
				req := routeFn(t, env, entry, form, credKind, val, sideToks)
				if req.Method == "" {
					req.Method = entry.Method
				}
				if len(req.ExtraTables) == 0 {
					req.ExtraTables = actRowExtraTables(entry.Effects)
				}
				if len(req.SideTokens) == 0 && len(sideToks) > 0 {
					req.SideTokens = sideToks
				}
				if req.ExpectedWarningRoute == "" {
					req.ExpectedWarningRoute = entry.Method + " " + entry.Pattern
				}
				if req.ExpectedWarningField == "" {
					expectW, warnField := actRowExpectWarning(entry, form)
					req.ExpectWarning = expectW
					req.ExpectedWarningField = warnField
				}
				if entry.Keyed && req.IdempotencyKey == "" {
					req.IdempotencyKey = fmt.Sprintf("actrow-%s-%s-%d", entry.ID, form, env.Seq)
				}
				actRowApplyCredential(t, env.Stack, &req, credKind, def.NeedsApprove)
				if req.AfterComparison == nil {
					req.AfterComparison = actRowBindComparison(env.Seq)
				}
				return req
			},
		)
	}
}
