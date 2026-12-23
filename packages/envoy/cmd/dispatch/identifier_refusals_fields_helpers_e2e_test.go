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
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// fieldRowOwnProjects holds each Seq whose build takes a project of its own while the build runs:
// mixed-build's H request, built on the database H shares with B (famMiscMixed.runEntry), so the
// rows H's builder seeds never land in the project B's builder seeds there. Every other build of an
// entry and form shares its project: the keyed family's W seeds and mixed-build's B and B-own
// builds meet it.
var fieldRowOwnProjects = struct {
	sync.Mutex
	seqs map[int64]bool
}{seqs: map[int64]bool{}}

// fieldRowOwnProject gives the build of seq a project of its own until release is called.
func fieldRowOwnProject(seq int64) (release func()) {
	fieldRowOwnProjects.Lock()
	defer fieldRowOwnProjects.Unlock()
	fieldRowOwnProjects.seqs[seq] = true
	return func() {
		fieldRowOwnProjects.Lock()
		defer fieldRowOwnProjects.Unlock()
		delete(fieldRowOwnProjects.seqs, seq)
	}
}

// fieldRowIsolatedProject gives each (row, version, form) class its own project key so
// tests-only lone-CR writes accepted on H cannot shift issue numbers or near-copy state
// on ordinary/lf/crlf twins compared B-to-H, and a build fieldRowOwnProject names one of its own.
func fieldRowIsolatedProject(t *testing.T, stack *identifierRoleStack, tag, form string, seq int64) string {
	t.Helper()
	key := fieldRowIsolatedProjectKey(tag, form, seq)
	fieldRowEnsureProject(t, stack, key)
	return key
}

// fieldRowIsolatedProjectKey is fieldRowIsolatedProject's key.
func fieldRowIsolatedProjectKey(tag, form string, seq int64) string {
	name := tag + "|" + form
	fieldRowOwnProjects.Lock()
	own := fieldRowOwnProjects.seqs[seq]
	fieldRowOwnProjects.Unlock()
	if own {
		name = fmt.Sprintf("%s|%d", name, seq)
	}
	sum := sha256.Sum256([]byte(name))
	const alpha = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var b strings.Builder
	b.WriteByte('F')
	for i := range 7 {
		b.WriteByte(alpha[int(sum[i])%len(alpha)])
	}
	return b.String()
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

func fieldRowIdemKey(entry identifierInventoryEntry, form string, seq int64) string {
	if !entry.Keyed {
		return ""
	}
	return fmt.Sprintf("idref-%s-%s-%d", entry.ID, form, seq)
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
	h.Set("User-Agent", stack.nextUserAgent("field-setup-"+stack.Role))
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
		identifierBrokerSays(stack.Rig.broker, token, ciphertoken.Introspection{
			Active:       true,
			Session:      "legion-daemon:" + project,
			Person:       idRefPersonEmail,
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
// stack's NATS server so interrupt requests complete deterministically, and keeps each frame
// Dispatch sends there in the agent-stream call log (recordAgentStreamFrame).
func fieldRowEnsureInterruptResponder(t *testing.T, stack *identifierRoleStack, sessionID string) {
	t.Helper()
	c := fieldRowCacheOf(stack)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.interruptResponders[sessionID] {
		return
	}
	if _, err := stack.Probes.NATSConn.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(msg *natsgo.Msg) {
		stack.Probes.recordAgentStreamFrame(msg)
		var frame struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(msg.Data, &frame) == nil && frame.Type == "interrupt" && msg.Reply != "" {
			_ = msg.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":[]}`))
		}
	}); err != nil {
		t.Fatalf("%s subscribe agent stream control for %s: %v", stack.Role, sessionID, err)
	}
	if err := stack.Probes.NATSConn.Flush(); err != nil {
		t.Fatalf("%s flush agent stream subscription: %v", stack.Role, err)
	}
	c.interruptResponders[sessionID] = true
}

func fieldRowAwaitBroadcastDeliveries(t testing.TB, stack *identifierRoleStack, broadcastID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	testwait.Until(t, stack.Role+": the broadcast's deliveries to leave pending, or 15s to pass", func() (int, bool) {
		var pending int
		err := stack.Pool.QueryRow(context.Background(), `
			SELECT COUNT(*) FROM message_deliveries md
			JOIN messages m ON m.id = md.message_id
			WHERE m.broadcast_id = $1::uuid AND md.state = 'pending'`, broadcastID).Scan(&pending)
		return pending, (err == nil && pending == 0) || !time.Now().Before(deadline)
	})
}

func fieldRowAwaitStopLog(t testing.TB, stack *identifierRoleStack, beforeLen int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	// A request refused before it reaches the relay logs no stop line, so the bound, not a failure,
	// ends this wait.
	testwait.Until(t, stack.Role+": the agent stop line, or 5s to pass", func() (bool, bool) {
		out := stack.Process.Output.String()
		logged := beforeLen <= len(out) && strings.Contains(out[beforeLen:], "dispatch: agent stop")
		return logged, logged || !time.Now().Before(deadline)
	})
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
	if kind == "session-group" {
		// The warning release's group write stores a member as this one row; the members table's
		// trigger writes its delivery_changes row as it does for that write's insert.
		_, err := stack.Pool.Exec(ctx,
			`INSERT INTO delivery_session_group_members (session_id, group_id) VALUES ($2, $1::uuid)`,
			targetID, sessionID)
		if err != nil {
			t.Fatalf("%s seed session group member: %v", stack.Role, err)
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

func fieldRowBindDynamicResponse(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindRequestPath(t, built, leftStack, rightStack, binder)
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

type fieldRowBindingResource struct {
	Table string
	Key   string
	Value any
}

func fieldRowObjectResource(obj map[string]any, parent fieldRowBindingResource) fieldRowBindingResource {
	id := obj["id"]
	switch {
	case obj["key"] != nil && obj["primary_artifact_id"] != nil:
		return fieldRowBindingResource{Table: "issues", Key: "key", Value: obj["key"]}
	case obj["slug"] != nil && id != nil:
		return fieldRowBindingResource{Table: "artifacts", Key: "id", Value: id}
	case obj["screenshots"] != nil && obj["check_block_id"] != nil && id != nil:
		return fieldRowBindingResource{Table: "check_results", Key: "id", Value: id}
	case obj["sessions"] != nil && obj["updated_by"] != nil && id != nil:
		return fieldRowBindingResource{Table: "delivery_session_groups", Key: "id", Value: id}
	case obj["program"] != nil && obj["repo"] != nil && id != nil:
		return fieldRowBindingResource{Table: "deploys", Key: "id", Value: id}
	case obj["recipients"] != nil && id != nil:
		return fieldRowBindingResource{Table: "broadcasts", Key: "id", Value: id}
	case obj["deliveries"] != nil && obj["body"] != nil && id != nil:
		return fieldRowBindingResource{Table: "messages", Key: "id", Value: id}
	case obj["deploy_workflow_path"] != nil && obj["deploy_repo"] != nil:
		return fieldRowBindingResource{Table: "delivery_settings"}
	}
	return parent
}

// fieldRowSingletonTimes is each time column of a row its table holds alone, by table.column, as one
// exchange hook read it; a row not yet written holds none.
type fieldRowSingletonTimes map[string]time.Time

func fieldRowTimestampSource(t testing.TB, stack *identifierRoleStack, built *identifierBuiltRequest, obj map[string]any, res fieldRowBindingResource, key string) (time.Time, string, bool) {
	t.Helper()
	ctx := context.Background()
	var actual time.Time
	table, column := res.Table, key
	var query string
	var args []any
	switch {
	case res.Table == "artifacts" && key == "latest_version_at":
		query = `SELECT created_at FROM artifact_versions WHERE artifact_id = $1::uuid ORDER BY number DESC LIMIT 1`
		args = []any{res.Value}
		table, column = "artifact_versions", "created_at"
	case res.Table == "artifacts" && key == "created_at" && obj["number"] != nil:
		query = `SELECT created_at FROM artifact_versions WHERE artifact_id = $1::uuid AND number = $2`
		args = []any{res.Value, obj["number"].(json.Number).String()}
		table = "artifact_versions"
	case res.Table == "messages" && key == "created_at" && obj["attempt"] != nil && obj["delivery"] != nil:
		query = `SELECT created_at FROM message_deliveries WHERE message_id = $1::uuid AND attempt = $2`
		args = []any{res.Value, obj["attempt"].(json.Number).String()}
		table = "message_deliveries"
	case res.Table != "" && res.Key == "" && fieldRowIsTimestampKey(key):
		// A resource with no key is the one row its table holds, which every form of the stack
		// rewrites: its time binds as the row stood right after the side's own request, which the
		// case's exchange hook read (fieldRowDeliverySettingsHook), never as a later form left it.
		at, ok := identifierBoundExchangeRead[fieldRowSingletonTimes](stack, built)[table+"."+column]
		return at, table + "." + column, ok
	case res.Table != "" && fieldRowIsTimestampKey(key):
		query = fmt.Sprintf(`SELECT %s FROM %s WHERE %s::text = $1`, column, table, res.Key)
		args = []any{fmt.Sprint(res.Value)}
	case key == "since" && strings.Contains(built.Path, "/followers/"):
		query = `SELECT since FROM ask_followers WHERE session_id = $1 ORDER BY since DESC LIMIT 1`
		args = []any{obj["session_id"]}
		table = "ask_followers"
	case key == "written_at" && strings.Contains(built.Path, "/controller"):
		parts := strings.Split(strings.SplitN(built.Path, "?", 2)[0], "/")
		if len(parts) >= 6 {
			query = `SELECT written_at FROM project_controllers WHERE project_key = $1`
			args = []any{parts[4]}
			table = "project_controllers"
		}
	}
	if query == "" {
		return time.Time{}, "", false
	}
	if err := stack.Pool.QueryRow(ctx, query, args...).Scan(&actual); err != nil {
		t.Fatalf("%s bind source %s.%s: %v", stack.Role, table, column, err)
	}
	return actual, table + "." + column, true
}

func fieldRowConfirmID(t testing.TB, stack *identifierRoleStack, table, id string) {
	t.Helper()
	var exists bool
	if err := stack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id::text = $1)`, id).Scan(&exists); err != nil || !exists {
		t.Fatalf("%s generated identifier has no %s.id row: exists=%v err=%v", stack.Role, table, exists, err)
	}
}

func fieldRowWalkAndBind(t testing.TB, path, key string, lVal, rVal any, leftStack, rightStack *identifierRoleStack, built *identifierBuiltRequest, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindValues(t, path, key, lVal, rVal, nil, nil, fieldRowBindingResource{}, fieldRowBindingResource{}, leftStack, rightStack, built, binder)
}

func fieldRowBindValues(t testing.TB, path, key string, lVal, rVal any, lObj, rObj map[string]any, lRes, rRes fieldRowBindingResource, leftStack, rightStack *identifierRoleStack, built *identifierBuiltRequest, binder *identifierIDBinder) {
	t.Helper()
	switch lv := lVal.(type) {
	case map[string]any:
		rv, ok := rVal.(map[string]any)
		if !ok {
			return
		}
		lRes = fieldRowObjectResource(lv, lRes)
		rRes = fieldRowObjectResource(rv, rRes)
		for k, lChild := range lv {
			if rChild, exists := rv[k]; exists {
				lChildRes, rChildRes := lRes, rRes
				switch k {
				case "actor", "author", "created_by", "updated_by", "recorded_by", "act", "credential":
					lChildRes, rChildRes = fieldRowBindingResource{}, fieldRowBindingResource{}
				}
				if k == "version" {
					if art, ok := lv["artifact"].(map[string]any); ok {
						lChildRes = fieldRowObjectResource(art, lRes)
					}
					if art, ok := rv["artifact"].(map[string]any); ok {
						rChildRes = fieldRowObjectResource(art, rRes)
					}
				}
				fieldRowBindValues(t, path+"."+k, k, lChild, rChild, lv, rv, lChildRes, rChildRes, leftStack, rightStack, built, binder)
			}
		}
	case []any:
		rv, ok := rVal.([]any)
		if !ok || len(lv) != len(rv) {
			return
		}
		for i := range lv {
			fieldRowBindValues(t, fmt.Sprintf("%s[%d]", path, i), key, lv[i], rv[i], lObj, rObj, lRes, rRes, leftStack, rightStack, built, binder)
		}
	case string:
		rv, ok := rVal.(string)
		if !ok || lv == rv {
			return
		}
		if fieldRowIsTimestampKey(key) {
			lt, source, lOK := fieldRowTimestampSource(t, leftStack, built, lObj, lRes, key)
			rt, rSource, rOK := fieldRowTimestampSource(t, rightStack, built, rObj, rRes, key)
			if lOK && rOK && source == rSource {
				built.TimestampPaths[path] = identifierTimestampBinding{
					SourceColumn:  source,
					LeftExpected:  lt,
					RightExpected: rt,
					Preexisting:   fieldRowIsPreexistingTimestamp(built.Method, source),
				}
			}
			return
		}
		table := ""
		if key == "id" && lRes.Table == rRes.Table {
			table = lRes.Table
		}
		switch key {
		case "primary_artifact_id", "verification_artifact_id", "plan_artifact_id", "check_artifact_id", "artifact_id":
			table = "artifacts"
		case "broadcast_id":
			table = "broadcasts"
		case "message_id":
			table = "messages"
		case "item_id":
			if lObj["delivery"] != nil {
				table = "messages"
			}
		case "token_id":
			table = "agent_tokens"
		}
		if table != "" {
			fieldRowConfirmID(t, leftStack, table, lv)
			fieldRowConfirmID(t, rightStack, table, rv)
			source := table + ".id"
			built.IDPaths[path] = source
			if err := binder.BindPair(lv, rv, source); err != nil {
				t.Fatalf("bind %s from %s: %v", path, source, err)
			}
		}
	case json.Number:
		rv, ok := rVal.(json.Number)
		if !ok || lv.String() == rv.String() {
			return
		}
		table := ""
		if key == "event_ids" {
			table = "events"
		} else if key == "id" && lRes.Table == "deploys" && rRes.Table == "deploys" {
			table = "deploys"
		}
		if table != "" {
			fieldRowConfirmID(t, leftStack, table, lv.String())
			fieldRowConfirmID(t, rightStack, table, rv.String())
			source := table + ".id"
			built.IDPaths[path] = source
			if err := binder.BindPair(lv.String(), rv.String(), source); err != nil {
				t.Fatalf("bind %s from %s: %v", path, source, err)
			}
		}
	}
}

func fieldRowIsTimestampKey(key string) bool {
	return key == "since" || key == "at" || strings.HasSuffix(key, "_at")
}

func fieldRowIsPreexistingTimestamp(method, source string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return true
	}
	if method == http.MethodPatch {
		switch source {
		case "issues.created_at", "artifacts.created_at", "artifact_versions.created_at", "delivery_session_groups.created_at":
			return true
		}
	}
	return false
}

func fieldRowBindRequestPath(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, binder *identifierIDBinder) {
	t.Helper()
	path := strings.Split(strings.SplitN(built.Path, "?", 2)[0], "/")
	if len(path) < 5 {
		return
	}
	var rightID, leftID, source string
	var naturalKey, naturalValue string
	switch path[3] {
	case "asks":
		rightID, source = path[4], "asks.id"
		if err := rightStack.Pool.QueryRow(context.Background(), `SELECT issue_key, question FROM asks WHERE id = $1::uuid`, rightID).Scan(&naturalKey, &naturalValue); err != nil {
			t.Fatalf("read H ask path identity: %v", err)
		}
		if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM asks WHERE issue_key = $1 AND question = $2`, naturalKey, naturalValue).Scan(&leftID); err != nil {
			t.Fatalf("read B ask path identity: %v", err)
		}
		fieldRowBindAskScope(t, leftStack, rightStack, leftID, rightID, binder)
	case "comments":
		rightID, source = path[4], "comments.id"
		if err := rightStack.Pool.QueryRow(context.Background(), `SELECT issue_key, body FROM comments WHERE id = $1::uuid`, rightID).Scan(&naturalKey, &naturalValue); err != nil {
			t.Fatalf("read H comment path identity: %v", err)
		}
		if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM comments WHERE issue_key = $1 AND body = $2`, naturalKey, naturalValue).Scan(&leftID); err != nil {
			t.Fatalf("read B comment path identity: %v", err)
		}
	case "artifacts":
		rightID, source = path[4], "artifacts.id"
		if err := rightStack.Pool.QueryRow(context.Background(), `SELECT COALESCE(issue_key, ''), ref_key FROM artifacts WHERE id = $1::uuid`, rightID).Scan(&naturalKey, &naturalValue); err != nil {
			t.Fatalf("read H artifact path identity: %v", err)
		}
		if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE COALESCE(issue_key, '') = $1 AND ref_key = $2`, naturalKey, naturalValue).Scan(&leftID); err != nil {
			t.Fatalf("read B artifact path identity: %v", err)
		}
	case "session-groups":
		rightID, source = path[4], "delivery_session_groups.id"
		if err := rightStack.Pool.QueryRow(context.Background(), `SELECT name FROM delivery_session_groups WHERE id = $1::uuid`, rightID).Scan(&naturalValue); err != nil {
			t.Fatalf("read H session group path identity: %v", err)
		}
		if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM delivery_session_groups WHERE name = $1`, naturalValue).Scan(&leftID); err != nil {
			t.Fatalf("read B session group path identity: %v", err)
		}
	case "delivery":
		if len(path) >= 6 && path[4] == "session-groups" {
			rightID, source = path[5], "delivery_session_groups.id"
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT name FROM delivery_session_groups WHERE id = $1::uuid`, rightID).Scan(&naturalValue); err != nil {
				t.Fatalf("read H v1 session group path identity: %v", err)
			}
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM delivery_session_groups WHERE name = $1`, naturalValue).Scan(&leftID); err != nil {
				t.Fatalf("read B v1 session group path identity: %v", err)
			}
		} else {
			return
		}
	default:
		return
	}
	if err := binder.BindPair(leftID, rightID, source); err != nil {
		t.Fatalf("bind request path from %s: %v", source, err)
	}
}

// fieldRowAskScope reads an ask's scope with Dispatch's own expressions (refs.AskScopeColumn), the
// document every ask.* event of the ask names as scope_artifact_id; null for an ask on no document.
var fieldRowAskScope = `SELECT ` + refs.AskScopeColumn("a", "sp") + `::text FROM asks a ` + refs.AskScopeJoin("a", "sp") + ` WHERE a.id = $1::uuid`

// fieldRowBindAskScope binds the scope of each side's own ask to its counterpart. A side whose ask
// belongs to no document binds nothing, so a scope the other side names stays a difference.
func fieldRowBindAskScope(t testing.TB, leftStack, rightStack *identifierRoleStack, leftAsk, rightAsk string, binder *identifierIDBinder) {
	t.Helper()
	var lScope, rScope *string
	if err := leftStack.Pool.QueryRow(context.Background(), fieldRowAskScope, leftAsk).Scan(&lScope); err != nil {
		t.Fatalf("read %s ask scope: %v", leftStack.Role, err)
	}
	if err := rightStack.Pool.QueryRow(context.Background(), fieldRowAskScope, rightAsk).Scan(&rScope); err != nil {
		t.Fatalf("read %s ask scope: %v", rightStack.Role, err)
	}
	if lScope == nil || rScope == nil {
		return
	}
	if err := binder.BindPair(*lScope, *rScope, "artifacts.id"); err != nil {
		t.Fatalf("bind ask scope: %v", err)
	}
}

func fieldRowBindIssueAfterComparison(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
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
				built.TimestampPaths["$.created_at"] = identifierTimestampBinding{
					SourceColumn:  "issues.created_at",
					LeftExpected:  lCreated,
					RightExpected: rCreated,
					Preexisting:   fieldRowIsPreexistingTimestamp(built.Method, "issues.created_at"),
				}
				built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{
					SourceColumn:  "issues.updated_at",
					LeftExpected:  lUpdated,
					RightExpected: rUpdated,
					Preexisting:   fieldRowIsPreexistingTimestamp(built.Method, "issues.updated_at"),
				}
			}
		}
	}
}

func fieldRowBindExternalLinksIssueAfterComparison(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindIssueAfterComparison(t, built, leftStack, rightStack, leftAns, rightAns, binder)
	// An external_links-only PATCH reads the returned issue before events.Append bumps
	// issues.updated_at, so the response's updated_at equals the preexisting issues.created_at.
	if created, ok := built.TimestampPaths["$.created_at"]; ok {
		built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{
			SourceColumn:  "issues.created_at",
			LeftExpected:  created.LeftExpected,
			RightExpected: created.RightExpected,
			Preexisting:   true,
		}
	}
}

// fieldRowBindDesignGatesIssueAfterComparison is fieldRowBindIssueAfterComparison for a
// design_gates-only PATCH, which answers the issue's updated_at as the request found it: the value
// binds to each side's stored issues.updated_at as preexisting, so a request that moved it answers
// a value its own row no longer holds and fails.
func fieldRowBindDesignGatesIssueAfterComparison(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindIssueAfterComparison(t, built, leftStack, rightStack, leftAns, rightAns, binder)
	if updated, ok := built.TimestampPaths["$.updated_at"]; ok {
		updated.Preexisting = true
		built.TimestampPaths["$.updated_at"] = updated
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

func fieldRowRequireCode(t testing.TB, ans httpAnswer, wantCode string) {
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

// TestFieldRowAskScopeBindingRejectsOtherDocuments holds the follower path binder's scope pair to
// each side's own ask, in a follower event's stored row and in its notification: the document
// Dispatch reads as the ask's scope binds, and another issue's spec fails, as does the issue's own
// spec where the ask stands on another document.
func TestFieldRowAskScopeBindingRejectsOtherDocuments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type seeded struct {
		stack                                      *identifierRoleStack
		ask, blockAsk, spec, notes, otherIssueSpec string
	}
	seed := func(role string) seeded {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		s := seeded{stack: &identifierRoleStack{Role: role, Pool: pool}}
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('FSCP', 'Ask scope', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank) values
				('FSCP-1', 'FSCP', 1, 'Followed', '{"kind":"session","id":"s"}', 'U'),
				('FSCP-2', 'FSCP', 2, 'Other', '{"kind":"session","id":"s"}', 'V')`,
		} {
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatalf("seed the asks' issues: %v", err)
			}
		}
		document := func(issue, slug string, primary bool) string {
			t.Helper()
			var id string
			if err := pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, 'FSCP', $2, $2 || '.md', 'doc', $3, '{"kind":"session","id":"s"}') returning id::text
			`, issue, slug, primary).Scan(&id); err != nil {
				t.Fatalf("seed document %s of %s: %v", slug, issue, err)
			}
			return id
		}
		s.spec = document("FSCP-1", "spec", true)
		s.notes = document("FSCP-1", "notes", false)
		s.otherIssueSpec = document("FSCP-2", "spec", true)
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ('FSCP-1', '{"kind":"session","id":"s"}', 'Who follows?')
			returning id::text
		`).Scan(&s.ask); err != nil {
			t.Fatalf("seed the issue's ask: %v", err)
		}
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('FSCP-1', '{"kind":"session","id":"s"}', 'Which block?', $1::uuid, 'q1') returning id::text
		`, s.notes).Scan(&s.blockAsk); err != nil {
			t.Fatalf("seed the block's ask: %v", err)
		}
		return s
	}
	left, right := seed("W"), seed("B")
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	effects := func(win identifierTimeWindow, eventID, ask, scope string) *identifierRequestEffectDelta {
		t.Helper()
		payload := map[string]any{"ask_id": ask, "session_id": "idref-follower", "scope_artifact_id": scope}
		data, err := json.Marshal(map[string]any{"event_id": "dispatch-1", "type": "ask.follower_added", "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"events": {{Key: "id=" + eventID, Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"id": json.Number(eventID), "type": "ask.follower_added", "payload": payload},
			}}}},
			Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"nats": {{
				"stream": "S", "sequence": json.Number("1"), "subject": "notifications.dispatch.issue.FSCP-1.ask.follower_added",
				"headers": map[string]any{}, "data": identifierEffectPayload(data),
			}}},
			Window: win,
		}
	}
	compare := func(askOf func(seeded) string, lScope, rScope string) identifierComparisonResult {
		t.Helper()
		binder := newIdentifierIDBinder()
		built := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v2/asks/" + askOf(right) + "/followers/idref-follower"}
		fieldRowBindRequestPath(t, &built, left.stack, right.stack, binder)
		answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPut, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
		}
		return compareIdentifierAnswersUnrecorded(
			answer(effects(lWin, "5", askOf(left), lScope)),
			answer(effects(rWin, "9", askOf(right), rScope)),
			identifierComparisonConfig{Mode: compareWToB, IDBinder: binder},
		)
	}
	issueAsk := func(s seeded) string { return s.ask }
	blockAsk := func(s seeded) string { return s.blockAsk }

	t.Run("each-side's-issue-spec-binds", func(t *testing.T) {
		if res := compare(issueAsk, left.spec, right.spec); !res.Equal {
			t.Fatalf("the scope each side's own ask belongs to must bind: %v", res.Differences)
		}
	})
	t.Run("another-issue's-spec-fails", func(t *testing.T) {
		res := compare(issueAsk, left.spec, right.otherIssueSpec)
		if res.Equal {
			t.Fatal("the right side naming another issue's spec passed")
		}
		t.Logf("rejected another issue's spec: %v", res.Differences)
	})
	t.Run("an-ask-on-a-block-binds-its-document", func(t *testing.T) {
		if res := compare(blockAsk, left.notes, right.notes); !res.Equal {
			t.Fatalf("the document each side's own ask stands on must bind: %v", res.Differences)
		}
	})
	t.Run("the-issue-spec-of-an-ask-on-a-block-fails", func(t *testing.T) {
		res := compare(blockAsk, left.spec, right.spec)
		if res.Equal {
			t.Fatal("the issue's spec passed as the scope of an ask that stands on another document")
		}
		t.Logf("rejected the issue's spec: %v", res.Differences)
	})
}
