//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	fieldRowGitHubRepo   = idRefGitHubFullRepo
	fieldRowGitHubCommit = idRefGitHubCommit
	fieldRowTwoChecks    = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n"
)

var (
	fieldRowStandardForms   = []string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"}
	fieldRowReadForms       = []string{"only", "ordinary", "lf", "crlf"}
	fieldRowScreenshotForms = []string{"leading", "interior", "only", "after-ref", "after-ref-tail", "ordinary", "lf", "crlf"}
)

type fieldRowStackCache struct {
	mu                  sync.Mutex
	projects            map[string]bool
	daemonTokens        map[string]bool
	broadcastSessions   map[string]bool
	interruptResponders map[string]bool
	controllerRev       map[string]int64
}

var (
	fieldRowCachesMu sync.Mutex
	fieldRowCaches   = map[*identifierRoleStack]*fieldRowStackCache{}
)

func fieldRowCacheOf(stack *identifierRoleStack) *fieldRowStackCache {
	fieldRowCachesMu.Lock()
	defer fieldRowCachesMu.Unlock()
	c, ok := fieldRowCaches[stack]
	if !ok {
		c = &fieldRowStackCache{
			projects:            map[string]bool{},
			daemonTokens:        map[string]bool{},
			broadcastSessions:   map[string]bool{},
			interruptResponders: map[string]bool{},
			controllerRev:       map[string]int64{},
		}
		fieldRowCaches[stack] = c
	}
	return c
}

func fieldRowEnsureProject(t *testing.T, stack *identifierRoleStack, key string) {
	t.Helper()
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.projects[key] {
		return
	}
	stack.ensureSeedProject(t, key)
	c.projects[key] = true
}

// fieldRowIsolatedProject gives each (row, version, form) class its own project key so
// tests-only lone-CR writes accepted on H cannot shift issue numbers or near-copy state
// on ordinary/lf/crlf twins compared B-to-H.
func fieldRowIsolatedProject(t *testing.T, stack *identifierRoleStack, tag, form string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(tag + "|" + form))
	const alpha = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var b strings.Builder
	b.WriteByte('F')
	for i := range 7 {
		b.WriteByte(alpha[int(sum[i])%len(alpha)])
	}
	key := b.String()
	fieldRowEnsureProject(t, stack, key)
	return key
}

func fieldRowTokens(tag string) (left, right string) {
	sum := sha256.Sum256([]byte("l3242-field-" + tag))
	h := strings.ToUpper(hex.EncodeToString(sum[:6]))
	return "FL" + h[:6] + "L", "FR" + h[6:12] + "R"
}

func fieldRowFormValue(form, left, right string) string {
	switch form {
	case "interior":
		return left + "\r" + right
	case "leading":
		return "\r" + left + "-" + right
	case "trailing":
		return left + "-" + right + "\r"
	case "only":
		return "\r"
	case "ordinary":
		return left + "-clean-" + right
	case "lf":
		return left + "\n" + right
	case "crlf":
		return left + "\r\n" + right
	default:
		panic("fieldRowFormValue: unexpected form " + form)
	}
}

func fieldRowURLFormValue(form, left, right string) string {
	base := "https://example.test/tracker/" + left + "-" + right
	switch form {
	case "interior":
		return "https://example.test/tracker/" + left + "\r" + right
	case "leading":
		return "\r" + base
	case "trailing":
		return base + "\r"
	case "only":
		return "\r"
	case "ordinary":
		return base
	case "lf":
		return base + "/lf\n"
	case "crlf":
		return base + "/crlf\r\n"
	default:
		panic("fieldRowURLFormValue: unexpected form " + form)
	}
}

func fieldRowShotFormValue(form, shotRef, left, right string) string {
	switch form {
	case "leading":
		return "\r" + shotRef + " " + left + "-" + right
	case "interior":
		mid := len(shotRef) / 2
		return shotRef[:mid] + "\r" + shotRef[mid:]
	case "only":
		return "\r"
	case "after-ref":
		return shotRef + " " + left + right + "\r"
	case "after-ref-tail":
		return shotRef + " " + left + "\r" + right
	case "ordinary":
		return shotRef
	case "lf":
		return shotRef + "\n" + left + "-" + right
	case "crlf":
		return shotRef + "\r\n" + left + "-" + right
	default:
		panic("fieldRowShotFormValue: unexpected form " + form)
	}
}

func fieldRowSideTokens(fieldID, form, left, right string) []identifierSideTokenPair {
	if form == "only" {
		return nil
	}
	return []identifierSideTokenPair{{FieldID: fieldID, Left: left, Right: right}}
}

func fieldRowIsLoneCRForm(form string) bool {
	switch form {
	case "leading", "interior", "trailing", "only", "after-ref", "after-ref-tail":
		return true
	default:
		return false
	}
}

func fieldRowDeterministicUUID(seed string) string {
	sum := sha256.Sum256([]byte("l3242-uuid-" + seed))
	var u uuid.UUID
	copy(u[:], sum[:16])
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return u.String()
}

func fieldRowDirectSend(t *testing.T, stack *identifierRoleStack, cred identifierCredentialKind, method, path, body string, extraHeaders http.Header) httpAnswer {
	t.Helper()
	h := stack.credentialHeaders(t, cred, method, path)
	for k, vals := range extraHeaders {
		h[k] = slices.Clone(vals)
	}
	h.Set("User-Agent", "l3242-field-setup-"+stack.Role)
	return doHTTPRequest(t, stack.DirectHTTP, method, stack.Process.url(path), idRefCanonicalHost, h, body)
}

func fieldRowCreateIssue(t *testing.T, stack *identifierRoleStack, project, title string) (key string, primaryArtifactID string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"project": project,
		"title":   title,
		"force":   true,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues", string(payload), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create issue in %s: status=%d body=%s", stack.Role, project, ans.status, string(ans.body))
	}
	var out struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		t.Fatalf("%s decode created issue: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.Key, out.PrimaryArtifactID
}

func fieldRowCreateAsk(t *testing.T, stack *identifierRoleStack, issueKey, question string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"question": question,
		"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", string(payload), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create ask on %s: status=%d body=%s", stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode created ask: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.ID
}

func fieldRowCreateComment(t *testing.T, stack *identifierRoleStack, issueKey, body string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"body":  body,
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", string(payload), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create comment on %s: status=%d body=%s", stack.Role, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode created comment: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.ID
}

func fieldRowUploadDocument(t *testing.T, stack *identifierRoleStack, issueKey, name, content string) (id string, slug string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"name":    name,
		"content": content,
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", string(payload), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s upload doc %s on %s: status=%d body=%s", stack.Role, name, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode uploaded doc: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.Artifact.ID, out.Artifact.Slug
}

func fieldRowUploadImage(t *testing.T, stack *identifierRoleStack, issueKey, name string) (id string, slug string) {
	t.Helper()
	// Minimal valid 1x1 PNG bytes so upload MIME sniffing accepts image/png.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	body, ct := fieldRowBuildMultipart(t, []fieldRowMPPart{
		{Field: "name", Body: []byte(name)},
		{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
		{Field: "file", Filename: "shot.png", ContentType: "image/png", Body: pngBytes},
	})
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", string(body), http.Header{"Content-Type": {ct}})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s upload image %s on %s: status=%d body=%s", stack.Role, name, issueKey, ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.ID == "" {
		t.Fatalf("%s decode uploaded image: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.Artifact.ID, out.Artifact.Slug
}

type fieldRowMPPart struct {
	Field       string
	Filename    string
	ContentType string
	Body        []byte
}

func fieldRowBuildMultipart(t *testing.T, parts []fieldRowMPPart) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		var h textproto.MIMEHeader = make(textproto.MIMEHeader)
		if p.Filename != "" {
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, p.Field, p.Filename))
			ct := p.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			h.Set("Content-Type", ct)
		} else {
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q`, p.Field))
		}
		pw, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(p.Body); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func fieldRowCreateSessionGroup(t *testing.T, stack *identifierRoleStack, name string, sessions []string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"name":     name,
		"sessions": sessions,
		"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/delivery/session-groups", string(payload), nil)
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create session group %s: status=%d body=%s", stack.Role, name, ans.status, string(ans.body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode session group: err=%v body=%s", stack.Role, err, string(ans.body))
	}
	return out.ID
}

func fieldRowEnsureDaemonToken(t *testing.T, stack *identifierRoleStack, project string) string {
	t.Helper()
	token := "idref-daemon-" + project
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.daemonTokens[project] {
		stack.Rig.broker.Says(token, ciphertoken.Introspection{
			Active:       true,
			Session:      "legion-daemon:" + project,
			Service:      "idref-daemon-" + project,
			ProjectScope: ciphertoken.ProjectScopeNamed,
			Projects:     []string{project},
			Scope:        ciphertoken.ScopeLegionStatus,
			ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
			ClientID:     ciphertoken.ExchangeClientID,
			Thumbprint:   stack.Rig.agentCaller.JKT(),
		})
		c.daemonTokens[project] = true
		// Warm the server's broker introspection cache before effect snapshots run.
		signed := stack.Rig.agentCaller.Signed(t, http.MethodGet, idRefCanonicalOrigin+"/api/v1/whoami", token)
		h := http.Header{
			"Authorization": {signed.Header.Get("Authorization")},
			"DPoP":          {signed.Header.Get("DPoP")},
			"User-Agent":    {"l3242-warm-daemon-" + project},
		}
		_ = doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Process.url("/api/v1/whoami"), idRefCanonicalHost, h, "")
	}
	return token
}

func fieldRowDaemonHeaders(t *testing.T, stack *identifierRoleStack, project, method, path string) http.Header {
	t.Helper()
	token := fieldRowEnsureDaemonToken(t, stack, project)
	signed := stack.Rig.agentCaller.Signed(t, method, idRefCanonicalOrigin+path, token)
	h := http.Header{}
	h.Set("Authorization", signed.Header.Get("Authorization"))
	h.Set("DPoP", signed.Header.Get("DPoP"))
	return h
}

func fieldRowNextControllerRev(stack *identifierRoleStack, project string) int64 {
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.controllerRev[project]++
	return c.controllerRev[project]
}

// fieldRowRegisterLiveSession registers a session directly with the stack's native listener,
// bypassing ListenerProxy so setup does not alter the proxy's request counter.
func fieldRowRegisterLiveSession(t *testing.T, stack *identifierRoleStack, sessionID, title string) {
	t.Helper()
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broadcastSessions[sessionID] {
		return
	}
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"dir":             "/work/idref",
		"title":           title,
		"capabilities":    []string{"btw", "aside", "steer"},
		"self_subscribed": true,
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": "idref-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{
		"Authorization": {"Bearer " + idRefListenerAPIToken},
		"Content-Type":  {"application/json"},
	}
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), "", h, string(body))
	if ans.status != http.StatusOK {
		t.Fatalf("%s register live listener session %s: status=%d body=%s", stack.Role, sessionID, ans.status, string(ans.body))
	}
	c.broadcastSessions[sessionID] = true
}

// fieldRowEnsureInterruptResponder subscribes to the agent stream control subject on the
// stack's NATS server so interrupt requests complete deterministically and increment the
// AgentStreamStops probe.
func fieldRowEnsureInterruptResponder(t *testing.T, stack *identifierRoleStack, sessionID string) {
	t.Helper()
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.interruptResponders[sessionID] {
		return
	}
	sub, err := stack.Probes.NATSConn.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(msg *natsgo.Msg) {
		var frame struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(msg.Data, &frame) == nil && frame.Type == "interrupt" {
			stack.Probes.AgentStreamStops.Add(1)
			if msg.Reply != "" {
				_ = msg.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":[]}`))
			}
		}
	})
	if err != nil {
		t.Fatalf("%s subscribe agent stream control for %s: %v", stack.Role, sessionID, err)
	}
	if err := stack.Probes.NATSConn.Flush(); err != nil {
		t.Fatalf("%s flush agent stream subscription: %v", stack.Role, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	c.interruptResponders[sessionID] = true
}

func fieldRowAwaitBroadcastDeliveries(t *testing.T, stack *identifierRoleStack, broadcastID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var pending int
		err := stack.Pool.QueryRow(context.Background(), `
			SELECT COUNT(*) FROM message_deliveries md
			JOIN messages m ON m.id = md.message_id
			WHERE m.broadcast_id = $1::uuid AND md.state = 'pending'`, broadcastID).Scan(&pending)
		if err == nil && pending == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fieldRowAwaitStopLog(t *testing.T, stack *identifierRoleStack, beforeLen int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out := stack.Process.Output.String()
		if beforeLen <= len(out) && strings.Contains(out[beforeLen:], "dispatch: agent stop") {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func fieldRowPutStep(t *testing.T, stack *identifierRoleStack, issueKey, stepID, project string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"actor":      map[string]string{"kind": "session", "id": "legion-daemon:" + project},
		"task":       "default",
		"step":       2,
		"kind":       "step",
		"role":       "implementer",
		"type":       "implementation",
		"generation": 1,
		"agent":      "legion-" + strings.ToLower(project) + "-implementer",
		"started_at": "2026-12-13T10:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	ans := fieldRowDirectSend(t, stack, credSharedAgent, http.MethodPut, "/api/v1/issues/"+issueKey+"/steps/"+stepID, string(payload), nil)
	if ans.status != http.StatusOK {
		t.Fatalf("%s put step %s on %s: status=%d body=%s", stack.Role, stepID, issueKey, ans.status, string(ans.body))
	}
}

func fieldRowSeedFollowerSQL(t *testing.T, stack *identifierRoleStack, kind, targetID, sessionID string) {
	t.Helper()
	ctx := context.Background()
	if kind == "ask" {
		_, err := stack.Pool.Exec(ctx,
			`INSERT INTO ask_followers (ask_id, session_id, since) VALUES ($1::uuid, $2, NOW()) ON CONFLICT DO NOTHING`,
			targetID, sessionID)
		if err != nil {
			t.Fatalf("%s seed ask follower: %v", stack.Role, err)
		}
		return
	}
	_, err := stack.Pool.Exec(ctx,
		`INSERT INTO comment_thread_follows (comment_id, session_id, follows, since) VALUES ($1::uuid, $2, true, clock_timestamp()) ON CONFLICT (comment_id, session_id) DO UPDATE SET follows = true`,
		targetID, sessionID)
	if err != nil {
		t.Fatalf("%s seed comment thread follower: %v", stack.Role, err)
	}
}

func fieldRowPathEscape(s string) string {
	return url.PathEscape(s)
}

func fieldRowBindDynamicResponse(t *testing.T, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
		return
	}
	lVal, lErr := decodeStrictJSON(leftAns.body)
	rVal, rErr := decodeStrictJSON(rightAns.body)
	if lErr != nil || rErr != nil {
		return
	}
	if built.IDPaths == nil {
		built.IDPaths = map[string]string{}
	}
	if built.TimestampPaths == nil {
		built.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	fieldRowWalkAndBind(t, "$", "", lVal, rVal, leftStack, rightStack, built, binder)
}

func fieldRowWalkAndBind(t *testing.T, path, key string, lVal, rVal any, leftStack, rightStack *identifierRoleStack, built *identifierBuiltRequest, binder *identifierIDBinder) {
	t.Helper()
	switch lv := lVal.(type) {
	case map[string]any:
		rv, ok := rVal.(map[string]any)
		if !ok {
			return
		}
		for k, lChild := range lv {
			if rChild, exists := rv[k]; exists {
				fieldRowWalkAndBind(t, path+"."+k, k, lChild, rChild, leftStack, rightStack, built, binder)
			}
		}
	case []any:
		rv, ok := rVal.([]any)
		if !ok || len(lv) != len(rv) {
			return
		}
		for i := range lv {
			fieldRowWalkAndBind(t, fmt.Sprintf("%s[%d]", path, i), key, lv[i], rv[i], leftStack, rightStack, built, binder)
		}
	case string:
		rv, ok := rVal.(string)
		if !ok {
			return
		}
		if fieldRowIsTimestampKey(key) {
			if lt, err := time.Parse(time.RFC3339Nano, lv); err == nil {
				if rt, err := time.Parse(time.RFC3339Nano, rv); err == nil {
					built.TimestampPaths[path] = identifierTimestampBinding{
						SourceColumn:  path,
						LeftExpected:  lt,
						RightExpected: rt,
					}
					return
				}
			}
		}
		if lv != rv && fieldRowIsUUIDKey(key, lv, rv) {
			built.IDPaths[path] = path
			if err := binder.BindPair(lv, rv, path); err != nil {
				t.Fatalf("bind %s (%s <-> %s): %v", path, lv, rv, err)
			}
		}
	case json.Number:
		rv, ok := rVal.(json.Number)
		if !ok || lv.String() == rv.String() {
			return
		}
		if key == "event_ids" || key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_seq") || key == "seq" {
			built.IDPaths[path] = path
			if err := binder.BindPair(lv.String(), rv.String(), path); err != nil {
				t.Fatalf("bind %s (%s <-> %s): %v", path, lv.String(), rv.String(), err)
			}
		}
	}
}

func fieldRowIsTimestampKey(key string) bool {
	if key == "since" || key == "at" || key == "deployed_at" || key == "written_at" || key == "recorded_at" {
		return true
	}
	return strings.HasSuffix(key, "_at")
}

func fieldRowIsUUIDKey(key, lv, rv string) bool {
	if _, err := uuid.Parse(lv); err != nil {
		return false
	}
	if _, err := uuid.Parse(rv); err != nil {
		return false
	}
	return key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_ids")
}

func fieldRowBindIssueAfterComparison(t *testing.T, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindDynamicResponse(t, built, leftStack, rightStack, leftAns, rightAns, binder)
	var l, r struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if json.Unmarshal(leftAns.body, &l) == nil && json.Unmarshal(rightAns.body, &r) == nil && l.Key != "" && r.Key != "" {
		var lCreated, lUpdated, rCreated, rUpdated time.Time
		if err := leftStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, l.Key).Scan(&lCreated, &lUpdated); err == nil {
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, r.Key).Scan(&rCreated, &rUpdated); err == nil {
				built.TimestampPaths["$.created_at"] = identifierTimestampBinding{SourceColumn: "issues.created_at", LeftExpected: lCreated, RightExpected: rCreated}
				built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{SourceColumn: "issues.updated_at", LeftExpected: lUpdated, RightExpected: rUpdated}
			}
		}
	}
}

func fieldRowAssertWarningRowExists(t *testing.T, stack *identifierRoleStack, query string, args ...any) {
	t.Helper()
	var n int
	if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("W verify storage (%s): %v", query, err)
	}
	if n < 1 {
		t.Fatalf("W did not persist expected row (%s): count=%d", query, n)
	}
}

func fieldRowRequireCode(t *testing.T, ans httpAnswer, wantCode string) {
	t.Helper()
	rb, err := parseRefusalBody(ans.body)
	if err != nil {
		t.Fatalf("expected refusal code %s, decode failed: %v (status=%d)", wantCode, err, ans.status)
	}
	if rb.Code != wantCode {
		t.Fatalf("refusal code=%q, want %q", rb.Code, wantCode)
	}
}

func fieldRowHashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func fieldRowDeliverySettingsPayload(field, val string) map[string]any {
	body := map[string]any{
		"deploy_repo":                fieldRowGitHubRepo,
		"deploy_workflow_path":       ".github/workflows/deploy.yml",
		"pr_checks_workflow_path":    ".github/workflows/checks.yml",
		"production_apply_step_name": "apply-prod",
		"staging_e2e_job_name":       "staging-e2e",
		"staging_apply_job_name":     "staging-apply",
		"pr_checks_rollup_job_name":  "pr-rollup",
		"production_job_names":       []string{"prod-release"},
		"population_authors":         []string{"ada"},
		"excluded_repos":             []string{"acme/retired"},
		"actor":                      map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}
	switch field {
	case "production_job_names[]":
		body["production_job_names"] = []string{val}
	case "population_authors[]":
		body["population_authors"] = []string{val}
	case "excluded_repos[]":
		body["excluded_repos"] = []string{val}
	default:
		body[field] = val
	}
	return body
}
