package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type scratchIdentity int

const (
	asPerson scratchIdentity = iota
	asSession
)

func (identity scratchIdentity) String() string {
	if identity == asSession {
		return "the session " + scratchSession
	}
	return "the person smoke"
}

const (
	scratchAgentToken = "scratch-dispatch-agent-token"
	scratchSession    = "session-smoke"
)

func dispatchAnswerWith(t *testing.T, baseURL, method, path string, body any, credential func(*http.Request)) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, scratchDispatchClient, baseURL, method, path, body, credential)
}

func dispatchAnswerWithClient(t *testing.T, client *http.Client, baseURL, method, path string, body any, credential func(*http.Request)) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	credential(request)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, answer
}

func dispatchAnswerAs(t *testing.T, baseURL, method, path string, body any, identity scratchIdentity) (int, []byte) {
	t.Helper()
	credential := signedInAsThePerson
	if identity == asSession {
		credential = bearing(scratchAgentToken)
	}
	return dispatchAnswerWith(t, baseURL, method, path, body, credential)
}

func signedInAsThePerson(request *http.Request) { request.Header.Set("X-Dispatch-User", "smoke") }

func bearing(token string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
}

func withSessionActor(t *testing.T, body any) map[string]any {
	t.Helper()
	fields := map[string]any{}
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode a session's request: %v", err)
		}
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatalf("a session's request body %s is not an object: %v", encoded, err)
		}
	}
	fields["actor"] = map[string]string{"kind": "session", "id": scratchSession}
	return fields
}

func dispatchCallAs(t *testing.T, baseURL, method, path string, body, into any, identity scratchIdentity) {
	t.Helper()
	if identity == asSession && method != http.MethodGet {
		body = withSessionActor(t, body)
	}
	status, answer := dispatchAnswerAs(t, baseURL, method, path, body, identity)
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("%s %s as %s = %d: %s", method, path, identity, status, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode the answer to %s %s from %s: %v", method, path, answer, err)
		}
	}
}

type scratchActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type scratchIssue struct {
	Key               string   `json:"key"`
	Status            string   `json:"status"`
	Labels            []string `json:"labels"`
	PrimaryArtifactID string   `json:"primary_artifact_id"`
	LastSeq           int64    `json:"last_seq"`
	Parent            *string  `json:"parent"`
}

type scratchEvent struct {
	ID      int64           `json:"id"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Actor   scratchActor    `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func (e scratchEvent) status() string {
	var payload struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return payload.Status
}

func (e scratchEvent) version() int {
	var payload struct {
		Version int `json:"version"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return payload.Version
}

func (e scratchEvent) factID() string { return fmt.Sprintf("dispatch-%d", e.ID) }

func scratchIssueOf(t *testing.T, baseURL, key string) scratchIssue {
	t.Helper()
	var read scratchIssue
	dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	return read
}

func movedByPerson(t *testing.T, baseURL, key, status string) scratchIssue {
	t.Helper()
	var moved scratchIssue
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, &moved, asPerson)
	if moved.Status != status {
		t.Fatalf("Dispatch answered the person's move of %s to %s with %s", key, status, moved.Status)
	}
	return moved
}

func scratchEventsOf(t *testing.T, baseURL, key string) []scratchEvent {
	t.Helper()
	var events []scratchEvent
	dispatchCallAs(t, baseURL, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, &events, asSession)
	return events
}

func requireEventsUnchanged(t *testing.T, baseURL, key, after string, before []scratchEvent) {
	t.Helper()
	now := scratchEventsOf(t, baseURL, key)
	if len(now) != len(before) {
		t.Fatalf("Dispatch holds %d events of %s after %s, want the %d it held before: %+v", len(now), key, after, len(before), now)
	}
	for i := range now {
		if now[i].ID != before[i].ID || now[i].Seq != before[i].Seq || now[i].Type != before[i].Type {
			t.Fatalf("Dispatch's events of %s after %s are %+v, want %+v, those it held before", key, after, now, before)
		}
	}
}

type scratchReview struct {
	Version        int          `json:"version"`
	State          string       `json:"state"`
	Actor          scratchActor `json:"actor"`
	Reason         *string      `json:"reason"`
	CreatedAt      time.Time    `json:"created_at"`
	CarriesVersion *int         `json:"carries_version"`
}

type personHandoverRig struct {
	t                *testing.T
	baseURL          string
	scratch          *scratchDispatch
	cfg              config.Config
	pool             *store.Pool
	logs             *syncBuffer
	github           string
	rt               *fake.Runtime
	bootRuntime      *fake.Runtime
	d                *daemon
	owedPasses       *owedPassTimer
	architects       map[string]rigArchitect
	handovers        handoverHold
	tune             func(*overrides)
	experimentSource func(uint64) (uint64, error)
	daemonLog        io.Writer
}

type rigArchitect struct {
	launch  runtime.SpawnSpec
	session string
	secret  string
}

type handoverHold struct {
	mu   sync.Mutex
	held map[string]*heldHandover
}

type heldHandover struct {
	generation uint64
	read       chan struct{}
	once       sync.Once
	row        int64
}

func (h *handoverHold) hold(issue string, generation uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]*heldHandover{}
	}
	h.held[issue] = &heldHandover{generation: generation, read: make(chan struct{})}
}

func (h *handoverHold) before(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
	if payload.Role != claim.RoleArchitect {
		return
	}
	h.mu.Lock()
	held := h.held[row.Issue]
	if held != nil && held.generation != payload.Generation {
		held = nil
	}
	if held != nil && held.row == 0 {
		held.row = row.ID
	}
	h.mu.Unlock()
	if held == nil {
		return
	}
	select {
	case <-held.read:
	case <-ctx.Done():
	}
}

func (h *handoverHold) readOnce(issue string) {
	h.mu.Lock()
	held := h.held[issue]
	h.mu.Unlock()
	if held != nil {
		held.once.Do(func() { close(held.read) })
	}
}

func (h *handoverHold) row(issue string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if held := h.held[issue]; held != nil {
		return held.row
	}
	return 0
}

func (h *handoverHold) generation(issue string) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if held := h.held[issue]; held != nil {
		return held.generation
	}
	return 0
}

type storedTask struct {
	ID         string
	Generation int64
	Kept       record.KeptDecisions
}

func (r *personHandoverRig) storedTask(token claim.Token) storedTask {
	t := r.t
	t.Helper()
	var task storedTask
	var kept []byte
	err := r.pool.QueryRow(t.Context(), `select delivery_id, generation, kept_decisions from pending_task_deliveries where claim_token = $1`,
		string(token)).Scan(&task.ID, &task.Generation, &kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTask{}
	}
	if err != nil {
		t.Fatalf("read the task claim %s holds: %v", token, err)
	}
	if len(kept) > 0 {
		if err := json.Unmarshal(kept, &task.Kept); err != nil {
			t.Fatalf("decode the kept decisions of the task claim %s holds: %v", token, err)
		}
	}
	return task
}

func (r *personHandoverRig) heldStartTask(key string) storedTask {
	t := r.t
	t.Helper()
	generation := r.handovers.generation(key)
	if generation == 0 {
		t.Fatalf("the rig holds no architect start of %s", key)
	}
	if recorded := r.record(key).Generation; recorded != generation {
		t.Fatalf("%s stands at generation %d, want %d, the generation whose architect start the rig holds", key, recorded, generation)
	}
	token := r.architectToken(key)
	task := testwait.Until(t, fmt.Sprintf("the claim of the architect of %s to hold the start task of generation %d", key, generation), func() (storedTask, bool) {
		held := r.storedTask(token)
		r.handovers.readOnce(key)
		return held, held.Generation == int64(generation)
	})
	switch row := r.handovers.row(key); {
	case row == 0:
		t.Errorf("no architect start of generation %d of %s had reached the hand-over when its claim was read, and the claim holds delivery %q of generation %d",
			generation, key, task.ID, task.Generation)
	case task.ID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, row):
		t.Errorf("the claim of the architect of %s holds delivery %q of generation %d, want %s%d, the start row the hand-over held",
			key, task.ID, task.Generation, outboxDeliveryPrefix, row)
	}
	return task
}

const personHandoverSpec = "# Plan\n\nThe service ships behind a flag.\n"

func newPersonHandoverRig(t *testing.T, admissionCap int) *personHandoverRig {
	t.Helper()
	return newPersonHandoverRigOn(t, scratchDispatchOptions{natsURL: testnats.URL(t)}, admissionCap)
}

func newPersonHandoverRigOn(t *testing.T, board scratchDispatchOptions, admissionCap int) *personHandoverRig {
	t.Helper()
	if board.natsURL == "" {
		t.Fatal("newPersonHandoverRigOn was given no NATS server, and the daemon reads Dispatch's events off one")
	}
	return newProjectRigOn(t, startScratchDispatchOn(t, board), board.natsURL, "P"+randomSuffix(t)[:9], "acme/widgets", admissionCap)
}

func newProjectRigOn(t *testing.T, scratch *scratchDispatch, natsURL, project, repository string, admissionCap int) *personHandoverRig {
	t.Helper()
	baseURL := scratch.base
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = admissionCap
	cfg.ControllerWakeInterval = time.Hour
	cfg.DispatchURL = baseURL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(scratch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	scratchProject(t, baseURL, cfg.Project, repository)
	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	return &personHandoverRig{t: t, baseURL: baseURL, scratch: scratch, cfg: cfg, pool: pool, logs: &syncBuffer{}, github: blockersGitHub(t),
		architects: map[string]rigArchitect{}}
}

func scratchProject(t *testing.T, baseURL, project, repository string) {
	t.Helper()
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A person's handover " + project}, nil)
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
		map[string]any{"repo": repository}, nil)
}

func (r *personHandoverRig) boot() {
	r.t.Helper()
	r.bootFor(r.t)
}

func (r *personHandoverRig) bootFor(fail *testing.T) {
	fail.Helper()
	t := r.t
	t.Helper()
	rt := r.bootRuntime
	if rt == nil {
		rt = fake.NewRuntime()
	}
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	o.controllerFirstWake = time.Hour
	o.experimentSource = r.experimentSource
	o.beforeStartTask = r.handovers.before
	if r.tune != nil {
		r.tune(&o)
	}
	hearOwedPasses := o.owedPasses
	o.owedPasses = func(timer *owedPassTimer) {
		r.owedPasses = timer
		if hearOwedPasses != nil {
			hearOwedPasses(timer)
		}
	}
	r.rt = rt
	var logged io.Writer = r.logs
	if r.daemonLog != nil {
		logged = io.MultiWriter(r.logs, r.daemonLog)
	}
	r.d = startDaemonLoggingFor(t, fail, r.cfg, o, slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func (r *personHandoverRig) create(identity scratchIdentity, title string, fields map[string]any) scratchIssue {
	r.t.Helper()
	body := map[string]any{"project": r.cfg.Project, "title": title, "spec": personHandoverSpec}
	maps.Copy(body, fields)
	var created scratchIssue
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/issues", body, &created, identity)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		r.t.Fatalf("Dispatch created %q as %+v; want a key and a primary document", title, created)
	}
	return created
}

func (r *personHandoverRig) issue(key string) scratchIssue {
	r.t.Helper()
	return scratchIssueOf(r.t, r.baseURL, key)
}

func (r *personHandoverRig) patch(key string, identity scratchIdentity, fields map[string]any) scratchIssue {
	r.t.Helper()
	var patched scratchIssue
	dispatchCallAs(r.t, r.baseURL, http.MethodPatch, "/api/v1/issues/"+key, fields, &patched, identity)
	return patched
}

func (r *personHandoverRig) addLabel(key string, identity scratchIdentity, labels ...string) scratchIssue {
	r.t.Helper()
	patched := r.patch(key, identity, map[string]any{"labels": labels})
	if got, want := slices.Sorted(slices.Values(patched.Labels)), slices.Sorted(slices.Values(labels)); !slices.Equal(got, want) {
		r.t.Fatalf("Dispatch answered the labels %v on %s with %v", labels, key, patched.Labels)
	}
	return patched
}

func (r *personHandoverRig) setStatus(key, status string) scratchIssue {
	r.t.Helper()
	return movedByPerson(r.t, r.baseURL, key, status)
}

func (r *personHandoverRig) comment(key, body string) {
	r.t.Helper()
	dispatchCall(r.t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, nil)
}

func (r *personHandoverRig) approveDocument(artifactID string, credential func(*http.Request)) (int, []byte, scratchReview) {
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.baseURL, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews",
		map[string]any{"state": "approved"}, credential)
	var review scratchReview
	if status == http.StatusCreated {
		if err := json.Unmarshal(answer, &review); err != nil {
			r.t.Fatalf("decode the review of %s from %s: %v", artifactID, answer, err)
		}
	}
	return status, answer, review
}

func (r *personHandoverRig) approve(artifactID string) scratchReview {
	r.t.Helper()
	return r.approvedBy(artifactID, signedInAsThePerson, "the person's own")
}

func (r *personHandoverRig) approvedBy(artifactID string, credential func(*http.Request), whose string) scratchReview {
	r.t.Helper()
	status, answer, review := r.approveDocument(artifactID, credential)
	if status != http.StatusCreated || review.State != "approved" || review.Actor != (scratchActor{Kind: "user", ID: "smoke"}) {
		r.t.Fatalf("%s approval of %s = %d %s; want 201 and an approved review in the person's name", whose, artifactID, status, answer)
	}
	return review
}

func (r *personHandoverRig) mintPersonalToken(name string, scopes ...string) string {
	r.t.Helper()
	var minted struct {
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	dispatchCall(r.t, r.baseURL, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": name, "scopes": scopes}, &minted)
	if minted.Token == "" || !slices.Equal(minted.Scopes, scopes) {
		r.t.Fatalf("Dispatch minted the person's token %q holding %v; want a token holding %v", name, minted.Scopes, scopes)
	}
	return minted.Token
}

func (r *personHandoverRig) reviews(artifactID string) []scratchReview {
	r.t.Helper()
	var listed []scratchReview
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/reviews", nil, &listed)
	return listed
}

func (r *personHandoverRig) editDocument(artifactID string, ops ...map[string]string) int {
	r.t.Helper()
	return r.editAs(artifactID, asPerson, ops...)
}

func (r *personHandoverRig) editAs(artifactID string, identity scratchIdentity, ops ...map[string]string) int {
	r.t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": ops}, &edited, identity)
	if edited.Version == nil {
		r.t.Fatalf("the edit of %s wrote no version", artifactID)
	}
	return edited.Version.Number
}

func (r *personHandoverRig) revise(artifactID, find, with string) int {
	r.t.Helper()
	return r.editDocument(artifactID, map[string]string{"op": "replace", "find": find, "with": with})
}

func (r *personHandoverRig) uploadDocument(key, name, content string) string {
	r.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID      string `json:"id"`
			Primary bool   `json:"primary"`
		} `json:"artifact"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": name, "content": content}, &uploaded, asSession)
	if uploaded.Artifact.ID == "" || uploaded.Artifact.Primary {
		r.t.Fatalf("Dispatch uploaded %s to %s as %+v; want a second document with an id, not the primary one", name, key, uploaded.Artifact)
	}
	return uploaded.Artifact.ID
}

func (r *personHandoverRig) requestChanges(artifactID, reason string) scratchReview {
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.baseURL, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": reason}, signedInAsThePerson)
	var review scratchReview
	if status == http.StatusCreated {
		if err := json.Unmarshal(answer, &review); err != nil {
			r.t.Fatalf("decode the changes request on %s from %s: %v", artifactID, answer, err)
		}
	}
	if status != http.StatusCreated || review.State != "changes_requested" || review.Actor != (scratchActor{Kind: "user", ID: "smoke"}) {
		r.t.Fatalf("the person's changes request on %s = %d %s; want 201 and a changes request in the person's name", artifactID, status, answer)
	}
	return review
}

func (r *personHandoverRig) requestApproval(artifactID, summary string) string {
	r.t.Helper()
	return r.approvalRequest(artifactID, map[string]any{"summary": summary})
}

func (r *personHandoverRig) approvalRequest(artifactID string, request map[string]any) string {
	r.t.Helper()
	var requested struct {
		Ask *struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", request, &requested, asSession)
	if requested.Ask == nil || requested.Ask.ID == "" {
		r.t.Fatalf("Dispatch opened no ask for the approval request %v of %s", request, artifactID)
	}
	return requested.Ask.ID
}

func (r *personHandoverRig) writeDocument(key, name, content string) string {
	t := r.t
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID      string `json:"id"`
			Primary bool   `json:"primary"`
		} `json:"artifact"`
	}
	upload := map[string]any{"name": name, "content": content}
	if token := r.documentToken(key, name); token != "" {
		upload["precondition"] = map[string]string{"document": token}
	}
	var last []byte
	testwait.Eventually(t, "Dispatch to take "+name+" on "+key, func() bool {
		status, answer := dispatchAnswerAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", upload, asPerson)
		last = answer
		switch {
		case status == http.StatusOK || status == http.StatusCreated:
			if err := json.Unmarshal(answer, &uploaded); err != nil {
				t.Fatalf("decode the upload of %s to %s from %s: %v", name, key, answer, err)
			}
			return true
		case strings.Contains(string(answer), "which no document holds"):
			return false
		}
		t.Fatalf("Dispatch refused %s on %s: %d %s", name, key, status, answer)
		return false
	})
	if uploaded.Artifact.ID == "" || uploaded.Artifact.Primary {
		t.Fatalf("Dispatch took %s on %s as %+v (%s); want a document with an id, not the primary one", name, key, uploaded.Artifact, last)
	}
	return uploaded.Artifact.ID
}

func (r *personHandoverRig) documentToken(key, name string) string {
	r.t.Helper()
	path := "/api/v1/issues/" + key + "/artifacts/" + url.PathEscape(name) + "/text"
	status, answer := dispatchAnswerAs(r.t, r.baseURL, http.MethodGet, path, nil, asSession)
	switch status {
	case http.StatusOK:
		var text struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(answer, &text); err != nil {
			r.t.Fatalf("decode the text read of %s's document %s from %s: %v", key, name, answer, err)
		}
		if text.Token == "" {
			r.t.Fatalf("the text read of %s's document %s names no token: %s", key, name, answer)
		}
		return text.Token
	case http.StatusNotFound:
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(answer, &refusal); err == nil && refusal.Code == "ARTIFACT_NOT_FOUND" {
			return ""
		}
	}
	r.t.Fatalf("GET %s as %s = %d: %s, want 200 with the document's token or 404 ARTIFACT_NOT_FOUND", path, asSession, status, answer)
	return ""
}

func requirementsMarkdown(title string, ids ...string) string {
	return fmt.Sprintf("# %s\n\nWhat this issue states, one requirement to a block.\n\n", title) + requirementBlocks(ids...)
}

func requirementBlocks(ids ...string) string {
	var text strings.Builder
	for _, id := range ids {
		text.WriteString(requirementBlock(id) + "\n")
	}
	return text.String()
}

func requirementBlock(id string) string {
	return fmt.Sprintf(":::requirement{#%s}\n**%s.** The change delivers %s.\n:::\n", id, id, id)
}

type verificationCheck struct {
	id     string
	serves []string
}

func checksMarkdown(checks ...verificationCheck) string {
	var text strings.Builder
	text.WriteString("# Verification\n\n")
	for _, check := range checks {
		if len(check.serves) == 0 {
			fmt.Fprintf(&text, ":::check{#%s surface=\"api\"}\nThe check %s.\n:::\n\n", check.id, check.id)
			continue
		}
		fmt.Fprintf(&text, ":::check{#%s serves=\"%s\" surface=\"api\"}\nThe check %s.\n:::\n\n", check.id, strings.Join(check.serves, " "), check.id)
	}
	return text.String()
}

func specBlock(key, id string) string {
	var encoded strings.Builder
	for i := range len(id) {
		c := id[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' {
			encoded.WriteByte(c)
			continue
		}
		fmt.Fprintf(&encoded, "%%%02X", c)
	}
	return "dispatch://" + key + "/spec#b-" + encoded.String()
}

type scratchAsk struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	State   string  `json:"state"`
	BlockID *string `json:"block_id"`
}

func (r *personHandoverRig) asks(key string) []scratchAsk {
	r.t.Helper()
	var asks []scratchAsk
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, &asks)
	return asks
}

func (r *personHandoverRig) daemonPosts(key string) []string {
	r.t.Helper()
	var bodies []string
	for _, event := range r.issueEvents(key) {
		if event.Type != "comment.created" || !strings.HasPrefix(event.Actor.ID, dispatch.DaemonSessionPrefix) {
			continue
		}
		var payload struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			r.t.Fatalf("decode the comment event %+v of %s: %v", event, key, err)
		}
		bodies = append(bodies, payload.Body)
	}
	return bodies
}

func (r *personHandoverRig) notices(key, kind string) []record.Notice {
	r.t.Helper()
	return noticesOfKind(r.t, r.pool, key, record.NoticeKind(kind))
}

func (r *personHandoverRig) processed(source, id string) bool {
	r.t.Helper()
	var marked bool
	if err := store.Transact(r.t.Context(), r.pool, func(_ context.Context, tx pgx.Tx) error {
		var err error
		marked, err = record.NewStore().Processed(r.t.Context(), tx, source, id)
		return err
	}); err != nil {
		r.t.Fatalf("read the processed mark %s %s: %v", source, id, err)
	}
	return marked
}

func (r *personHandoverRig) record(key string) record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.pool, record.NewStore(), key)
}

func (r *personHandoverRig) gates(key string) map[record.DesignStep]record.DesignGate {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(r.t.Context(), r.pool, func(_ context.Context, tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(r.t.Context(), tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the design gates of %s: %v", key, err)
	}
	return gates
}

func (r *personHandoverRig) quiet(keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		events := r.issueEvents(key)
		for i := len(events) - 1; i >= 0; i-- {
			if factEvent(events[i].Type) {
				r.applied(events[i])
				break
			}
		}
	}
}

func factEvent(kind string) bool {
	switch kind {
	case "issue.created", "issue.updated", "issue.closed", "artifact.approved", "artifact.changes_requested", "artifact.version",
		"ask.opened", "ask.answered", "ask.resolved", "ask.handed_back":
		return true
	}
	return false
}

const (
	personHandoverBlock   = ":::ask{#wave urgency=\"med\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
	personHandoverAnswer  = "Two"
	personHandoverReading = "The answer reads as the two quietest regions first."
)

func (r *personHandoverRig) blockAsk(key, blockID string) string {
	r.t.Helper()
	var found string
	testwait.Eventually(r.t, "Dispatch to index the ask block "+blockID+" of "+key, func() bool {
		var asks []struct {
			ID      string  `json:"id"`
			BlockID *string `json:"block_id"`
			State   string  `json:"state"`
		}
		dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, &asks)
		for _, ask := range asks {
			if ask.BlockID != nil && *ask.BlockID == blockID && ask.State == "open" {
				found = ask.ID
				return true
			}
		}
		return false
	})
	return found
}

func (r *personHandoverRig) answerBlock(askID, selected string) {
	r.t.Helper()
	dispatchCall(r.t, r.baseURL, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{selected}, "expected_edited_at": nil}, nil)
}

func (r *personHandoverRig) addReading(key, artifactID, blockID, reading string) int {
	r.t.Helper()
	var text struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, &text, asPerson)
	opening := ":::ask{#" + blockID + " "
	start := strings.Index(text.Markdown, opening)
	end := -1
	if start >= 0 {
		end = strings.Index(text.Markdown[start:], "\n:::\n")
	}
	if start < 0 || end < 0 || text.Token == "" {
		r.t.Fatalf("%s's document holds no ask block %s to write a reading in, or its read names no token (%q):\n%s", key, blockID, text.Token, text.Markdown)
	}
	end += start
	markdown := text.Markdown[:start] + ":" + text.Markdown[start:end] +
		"\n\n:::reading{#" + blockID + "-reading}\n" + reading + "\n:::\n::::\n" + text.Markdown[end+len("\n:::\n"):]
	var uploaded struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]any{"name": "spec.md", "content": markdown, "precondition": map[string]string{"document": text.Token}}, &uploaded, asPerson)
	if uploaded.Version.Number == 0 {
		r.t.Fatalf("the upload of %s's document with its reading wrote no version", key)
	}
	return uploaded.Version.Number
}

func (r *personHandoverRig) approvedLatest(artifactID string) int {
	r.t.Helper()
	approval, err := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(scratchAgentToken, nil)).Approval(r.t.Context(), artifactID)
	if err != nil {
		r.t.Fatalf("read the approval of %s as the daemon's design gate reads it: %v", artifactID, err)
	}
	return approval.ApprovedLatest()
}

func (r *personHandoverRig) carriedReview(artifactID string, from int) scratchReview {
	r.t.Helper()
	var newest scratchReview
	testwait.Eventually(r.t, fmt.Sprintf("Dispatch to carry the approval of version %d of %s forward", from, artifactID), func() bool {
		reviews := r.reviews(artifactID)
		if len(reviews) == 0 {
			return false
		}
		newest = reviews[0]
		return newest.Version > from && newest.CarriesVersion != nil
	})
	if newest.State != "approved" || newest.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || *newest.CarriesVersion != from {
		r.t.Fatalf("the carried review of %s = %+v (carries_version %d); want approved in the person's name, carrying version %d", artifactID, newest,
			*newest.CarriesVersion, from)
	}
	return newest
}

func (r *personHandoverRig) issueEvents(key string) []scratchEvent {
	r.t.Helper()
	return scratchEventsOf(r.t, r.baseURL, key)
}

func (r *personHandoverRig) newestEvent(key, kind string, want func(scratchEvent) bool) scratchEvent {
	r.t.Helper()
	events := r.issueEvents(key)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == kind && (want == nil || want(events[i])) {
			return events[i]
		}
	}
	r.t.Fatalf("the event log of %s holds no %s event the proof looks for among %+v", key, kind, events)
	return scratchEvent{}
}

func (r *personHandoverRig) applied(event scratchEvent) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the daemon to apply Dispatch event %s (%s, seq %d)", event.factID(), event.Type, event.Seq), func() bool {
		return r.processed("dispatch", event.factID())
	})
}

func (r *personHandoverRig) onTheBus(key string, event scratchEvent) {
	r.t.Helper()
	js, err := jetstream.New(testnats.Connect(r.t, r.cfg.NatsURLs[0]))
	if err != nil {
		r.t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(r.t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("open the notification stream: %v", err)
	}
	for _, subject := range []string{dispatchSubject(key, event.Type), dispatchSubject(r.cfg.Project+"."+key, event.Type)} {
		testwait.Eventually(r.t, fmt.Sprintf("Dispatch event %s to be the newest on %s", event.factID(), subject), func() bool {
			message, err := stream.GetLastMsgForSubject(ctx, subject)
			var envelope struct {
				EventID string `json:"event_id"`
			}
			return err == nil && json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID()
		})
	}
}

func (r *personHandoverRig) mirrored(key string, seq int64) string {
	r.t.Helper()
	var status string
	var mirroredSeq int64
	testwait.Eventually(r.t, fmt.Sprintf("the daemon to mirror %s at Dispatch's sequence %d", key, seq), func() bool {
		if err := r.pool.QueryRow(r.t.Context(), `select status, dispatch_seq from dispatch_issues where key = $1`, key).Scan(&status, &mirroredSeq); err != nil {
			return false
		}
		return mirroredSeq >= seq
	})
	return status
}

func (r *personHandoverRig) statusRows(key string) []record.StatusWrite {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id`, key)
	if err != nil {
		r.t.Fatalf("read the status writes queued on %s: %v", key, err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatalf("scan a status write queued on %s: %v", key, err)
		}
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			r.t.Fatalf("decode the status write %s queued on %s: %v", payload, key, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the status writes queued on %s: %v", key, err)
	}
	return writes
}

func (r *personHandoverRig) personHandoverRows(key string) []record.StatusWrite {
	r.t.Helper()
	var marked []record.StatusWrite
	for _, write := range r.statusRows(key) {
		if write.Kind == record.PersonHandoverStatusRow {
			marked = append(marked, write)
		}
	}
	return marked
}

func (r *personHandoverRig) outboxRows(key string, kind record.OutboxKind, payloadKind string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3`,
		string(kind), key, payloadKind).Scan(&count); err != nil {
		r.t.Fatalf("count the %s rows of kind %s queued on %s: %v", kind, payloadKind, key, err)
	}
	return count
}

func (r *personHandoverRig) triageNotices(key string) int {
	r.t.Helper()
	return r.outboxRows(key, record.OutboxKindControllerNotice, string(record.TriageNotice))
}

func (r *personHandoverRig) designApprovedNotices(key string) int {
	r.t.Helper()
	return r.outboxRows(key, record.OutboxKindNotice, "design-approved")
}

func (r *personHandoverRig) personHandoverLogLines(key, source string) int {
	r.t.Helper()
	lines := 0
	for _, line := range loggedLines(r.t, r.logs.String(), "admission: queued a person's handover") {
		if line["msg"] == "admission: queued a person's handover" && line["issue"] == key && line["source"] == source {
			lines++
		}
	}
	return lines
}

func (r *personHandoverRig) waiting(key string) (api.State, string) {
	r.t.Helper()
	return settled(r.t, r.d, "name "+key+" in its waiting line", func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, key)
	})
}

func (r *personHandoverRig) queuedByThePerson(key, source string, lines int) {
	t := r.t
	t.Helper()
	awaitDispatchStatus(t, r.baseURL, key, "todo")
	written := r.newestEvent(key, "issue.updated", nil)
	if written.Actor != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(key)}) || written.status() != "todo" {
		t.Fatalf("the newest issue.updated of %s = %+v; want the daemon's own todo under %s", key, written, dispatch.DaemonSession(key))
	}
	_, body := r.waiting(key)
	t.Logf("the daemon queued the person's handover of %s from %s, wrote its todo as %s, and holds it in its waiting line:\n%s",
		key, source, dispatch.DaemonSession(key), body)
	if got := r.personHandoverLogLines(key, source); got != lines {
		t.Fatalf("the daemon logged %d queues of a person's handover of %s from %s, want %d; its log:\n%s", got, key, source, lines, r.logs.String())
	}
	if rows := r.personHandoverRows(key); len(rows) != 0 {
		t.Fatalf("the person's handover rows still queued on %s = %+v after its todo was written; want none", key, rows)
	}
}

func (r *personHandoverRig) notQueued(key, status string, lines int) {
	t := r.t
	t.Helper()
	if shown := r.issue(key).Status; shown != status {
		t.Fatalf("Dispatch shows %s %s; want %s, with no todo of the daemon's", key, shown, status)
	}
	if rows := r.personHandoverRows(key); len(rows) != 0 {
		t.Fatalf("the daemon queued a person's handover on %s: %+v; want none", key, rows)
	}
	total := 0
	for _, source := range []string{"event", "listing", "approval"} {
		total += r.personHandoverLogLines(key, source)
	}
	if total != lines {
		t.Fatalf("the daemon logged %d queues of a person's handover of %s, want %d; its log:\n%s", total, key, lines, r.logs.String())
	}
}

func (r *personHandoverRig) admit(key string) func() string {
	t := r.t
	t.Helper()
	setDispatchStatus(t, r.baseURL, key, "todo")
	settled(t, r.d, "admit "+key+" into a slot", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, key)
	})
	architect := r.architectToken(key)
	testwait.Eventually(t, "the daemon to launch the architect of "+key, func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	launch := lastLaunch(t, r.rt, architect)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[key] = rigArchitect{launch: launch, session: session, secret: secret}
	awaitDispatchStatus(t, r.baseURL, key, "in_progress")
	return sessionGrants(t, r.d, session, secret, key)
}

func (r *personHandoverRig) architectToken(key string) claim.Token {
	r.t.Helper()
	return r.roleToken(key, claim.RoleArchitect)
}

func (r *personHandoverRig) roleToken(key string, role claim.Role) claim.Token {
	r.t.Helper()
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		r.t.Fatalf("the project token of %s: %v", r.cfg.Project, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		r.t.Fatalf("the %s claim token of %s: %v", role, key, err)
	}
	return token
}

func (r *personHandoverRig) ready(key string) {
	t := r.t
	t.Helper()
	architect, ok := r.architects[key]
	if !ok {
		t.Fatalf("no architect of %s was launched and registered by admit", key)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: architect.launch.Claim, SessionID: architect.session, Secret: architect.secret, Generation: architect.launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("the ready of the architect of %s = %d; body %s", key, status, body)
	}
}

func (r *personHandoverRig) registerGate(key, artifactID string, grant func() string) {
	t := r.t
	t.Helper()
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: artifactID, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", key, status, answer)
	}
	state, body := settled(t, r.d, "record the design gate of "+key, func(s api.State) bool {
		return s.Issues[key].DesignGate != nil
	})
	if gate := state.Issues[key].DesignGate; gate.ApprovedVersion != nil {
		t.Fatalf("the design gate of %s opened at its registration, approved at %d, though nobody approved its document\nstate %s", key, *gate.ApprovedVersion, body)
	}
}

func (r *personHandoverRig) cleaned(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the cleanup of "+key+"'s tree to be confirmed", func() bool {
		var cleaned bool
		if err := r.pool.QueryRow(r.t.Context(), `select cleanup_confirmed_at is not null from tree_lifecycles where tree = $1`, key).Scan(&cleaned); err != nil {
			return false
		}
		return cleaned
	})
}

func TestAPersonsLabelOnATriageRootIsQueuedByTheDaemonAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	r.boot()

	taker := r.create(asSession, "Occupant keeps the cap", map[string]any{"labels": []string{"legion"}})
	r.admit(taker.Key)

	handed := r.create(asPerson, "Rollout handed over by hand", nil)
	labelled := r.addLabel(handed.Key, asPerson, "legion")
	r.queuedByThePerson(handed.Key, "event", 1)
	if notices := r.triageNotices(handed.Key); notices != 0 {
		t.Fatalf("the daemon queued %d triage notices on %s, a root a person labelled; want none: the daemon queued its todo instead", notices, handed.Key)
	}
	if lines := r.personHandoverLogLines(handed.Key, "listing") + r.personHandoverLogLines(handed.Key, "approval"); lines != 0 {
		t.Fatalf("the daemon logged %d queues of %s from a source other than its label's event; its log:\n%s", lines, handed.Key, r.logs.String())
	}
	t.Logf("the person's label on %s (Dispatch sequence %d) was queued by the daemon as the root's todo", handed.Key, labelled.LastSeq)

	agentRoot := r.create(asSession, "Sibling an agent files", nil)
	r.addLabel(agentRoot.Key, asSession, "legion")
	testwait.Eventually(t, "the daemon to queue the triage wake of "+agentRoot.Key, func() bool {
		return r.triageNotices(agentRoot.Key) >= 1
	})
	if notices := r.triageNotices(agentRoot.Key); notices != 1 {
		t.Fatalf("the daemon queued %d triage notices on %s for a session's label; want one", notices, agentRoot.Key)
	}
	r.notQueued(agentRoot.Key, "triage", 0)
	t.Logf("a session's label on %s woke the controller once and queued no todo", agentRoot.Key)

	r.comment(agentRoot.Key, "Looks like the docs need a pass first.")
	r.addLabel(agentRoot.Key, asPerson, "legion", "docs")
	testwait.Eventually(t, "the daemon to queue the second triage wake of "+agentRoot.Key, func() bool {
		return r.triageNotices(agentRoot.Key) >= 2
	})
	if notices := r.triageNotices(agentRoot.Key); notices != 2 {
		t.Fatalf("the daemon queued %d triage notices on %s once a person added an unrelated label; want two, one per labelled observation", notices, agentRoot.Key)
	}
	r.notQueued(agentRoot.Key, "triage", 0)
	t.Logf("a person's unrelated label on %s, after a comment of theirs, left the session's label the session's: a triage wake again, no todo", agentRoot.Key)

	back := r.setStatus(handed.Key, "triage")
	r.applied(r.newestEvent(handed.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == back.LastSeq }))
	settled(t, r.d, "take "+handed.Key+" out of the waiting line once it went back to triage", func(s api.State) bool {
		return !slices.Contains(s.Admission.Waiting, handed.Key)
	})
	r.notQueued(handed.Key, "triage", 1)
	state, body := settled(t, r.d, "answer its own state", func(api.State) bool { return true })
	if slices.Contains(state.Admission.Waiting, handed.Key) || slices.Contains(state.Admission.Active, handed.Key) {
		t.Fatalf("Legion holds %s, moved back to triage by a person, in its line or a slot\nstate %s", handed.Key, body)
	}
	t.Logf("the recorded root %s, moved back to triage by the person, got no todo:\n%s", handed.Key, body)
}

func TestABootListingQueuesAPersonsLabelAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	held := &outboxHold{}
	r := newPersonHandoverRig(t, 1)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }

	booted := r.create(asPerson, "Nightly rotation configured offline", nil)
	labelled := r.addLabel(booted.Key, asPerson, "legion")
	r.onTheBus(booted.Key, r.newestEvent(booted.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == labelled.LastSeq }))
	t.Logf("the person labelled %s at Dispatch's sequence %d, and its event was on the bus, before the daemon's first boot", booted.Key, labelled.LastSeq)
	unlabelled := r.create(asPerson, "Invoice footer wording", nil)
	waiting := r.create(asPerson, "Search index warmup budget", nil)
	held.hold(waiting.Key, record.OutboxKindDispatchStatus)
	r.addLabel(waiting.Key, asPerson, "legion")

	r.boot()
	if lines := r.personHandoverLogLines(booted.Key, "listing"); lines != 1 {
		t.Fatalf("the first boot logged %d queues of %s from its listing; want one; its log:\n%s", lines, booted.Key, r.logs.String())
	}
	daemonsTodo := func(e scratchEvent) bool {
		return e.Actor == (scratchActor{Kind: "session", ID: dispatch.DaemonSession(booted.Key)}) && e.status() == "todo"
	}
	testwait.Eventually(t, "the daemon to write the todo of "+booted.Key, func() bool {
		return slices.ContainsFunc(r.issueEvents(booted.Key), func(e scratchEvent) bool { return e.Type == "issue.updated" && daemonsTodo(e) })
	})
	written := r.newestEvent(booted.Key, "issue.updated", daemonsTodo)
	_, body := settled(t, r.d, "record "+booted.Key+" from its own todo write", func(s api.State) bool {
		_, recorded := s.Issues[booted.Key]
		return recorded
	})
	t.Logf("the first boot's listing queued the person's handover of %s, written as %s at Dispatch's sequence %d:\n%s",
		booted.Key, dispatch.DaemonSession(booted.Key), written.Seq, body)
	if lines := r.personHandoverLogLines(booted.Key, "event"); lines != 0 {
		t.Fatalf("the first boot's consumer saw the person's label of %s and queued it from the event: the consumer was not positioned after it; its log:\n%s", booted.Key, r.logs.String())
	}
	if notices := r.triageNotices(booted.Key); notices != 0 {
		t.Fatalf("the daemon queued %d triage notices on %s, a root a person labelled; want none", notices, booted.Key)
	}
	testwait.Eventually(t, "the outbox to finish the handover row of "+booted.Key, func() bool {
		return len(r.personHandoverRows(booted.Key)) == 0
	})
	r.notQueued(unlabelled.Key, "triage", 0)
	if lines, rows := r.personHandoverLogLines(waiting.Key, "listing"), r.personHandoverRows(waiting.Key); lines != 1 || len(rows) != 1 {
		t.Fatalf("the first boot logged %d queues of %s from its listing and left %d handover rows on it; want one of each, the row held: %+v", lines, waiting.Key, len(rows), rows)
	}
	t.Logf("the first boot's listing queued nothing on %s, a triage root nobody labelled, and queued %s once, its row held", unlabelled.Key, waiting.Key)
	live := r.create(asPerson, "Quarterly audit export schedule", nil)
	held.hold(live.Key, record.OutboxKindDispatchStatus)
	r.addLabel(live.Key, asPerson, "legion")
	testwait.Eventually(t, "the daemon to queue the person's handover of "+live.Key+" from its label's event", func() bool {
		return r.personHandoverLogLines(live.Key, "event") == 1
	})
	if rows := r.personHandoverRows(live.Key); len(rows) != 1 {
		t.Fatalf("the daemon holds %d handover rows on %s after the person's label while it ran; want the event's one, held: %+v", len(rows), live.Key, rows)
	}
	t.Logf("the person's label on %s while the daemon ran was queued from its event, its row held", live.Key)

	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if count, _ := boots(t, r.cfg); count != 2 {
		t.Fatalf("the store records %d boots; want two", count)
	}
	if lines := r.personHandoverLogLines(booted.Key, "listing"); lines != 1 {
		t.Fatalf("across two boots the daemon logged %d queues of %s from its listing; want the first boot's one; its log:\n%s", lines, booted.Key, r.logs.String())
	}
	if rows := r.personHandoverRows(booted.Key); len(rows) != 0 {
		t.Fatalf("the second boot queued a person's handover on %s, a root already recorded: %+v", booted.Key, rows)
	}
	todos := 0
	for _, event := range r.issueEvents(booted.Key) {
		if event.Type == "issue.updated" && daemonsTodo(event) {
			todos++
		}
	}
	if todos != 1 {
		t.Fatalf("Dispatch holds %d todo writes of the daemon's on %s; want the first boot's one", todos, booted.Key)
	}
	if lines, rows := r.personHandoverLogLines(waiting.Key, "listing"), r.personHandoverRows(waiting.Key); lines != 1 || len(rows) != 1 {
		t.Fatalf("across two boots the daemon logged %d queues of %s from its listing and holds %d handover rows on it; want the first boot's one of each, the row still held: %+v; its log:\n%s",
			lines, waiting.Key, len(rows), rows, r.logs.String())
	}
	held.release(waiting.Key)
	r.queuedByThePerson(waiting.Key, "listing", 1)
	if lines, rows := r.personHandoverLogLines(live.Key, "listing"), r.personHandoverRows(live.Key); lines != 0 || len(rows) != 1 {
		t.Fatalf("the second boot logged %d queues of %s from its listing and left %d handover rows on it; want none from the listing and the event's row, still held: %+v; its log:\n%s",
			lines, live.Key, len(rows), rows, r.logs.String())
	}
	held.release(live.Key)
	r.queuedByThePerson(live.Key, "event", 1)
	r.notQueued(unlabelled.Key, "triage", 0)
	t.Logf("the second boot found %s recorded and wrote nothing more", booted.Key)
}

func TestPersonHandoverIsQueuedForAnApprovalMadeWithThePersonsTokenAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}

	occupant := r.create(asSession, "Flagship tree occupies everything", labelled)
	r.admit(occupant.Key)

	token := r.mintPersonalToken("handover-approver", "person", "approve")

	parked := r.create(asSession, "Parked proposal awaiting approval", labelled)
	r.setStatus(parked.Key, "backlog")
	review := r.approvedBy(parked.PrimaryArtifactID, bearing(token), "the person's token's")
	r.queuedByThePerson(parked.Key, "approval", 1)
	t.Logf("the approval of %s's spec at version %d, made with the person's own token rather than at their browser, queued the root as their handover",
		parked.Key, review.Version)
}

func TestAPersonsResumeMadeWhileTheDaemonWasDownClearsTheStopAfterTheBootAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		restarted bool
		mover     scratchIdentity
		cleared   bool
	}{
		{name: "the person's todo with the daemon running", mover: asPerson, cleared: true},
		{name: "the person's todo while the daemon was down", restarted: true, mover: asPerson, cleared: true},
		{name: "a session's todo while the daemon was down", restarted: true, mover: asSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 1)
			r.boot()
			root := r.create(asSession, "Ledger export retries", map[string]any{"labels": []string{"legion"}})
			r.admit(root.Key)
			stopped := r.setStatus(root.Key, "backlog")
			testwait.Eventually(t, "the person's backlog at sequence "+fmt.Sprint(stopped.LastSeq)+" to stop "+root.Key, func() bool {
				return r.record(root.Key).StoppedBy == root.Key
			})
			if tc.restarted {
				r.d.stop()
				rebindHeldPorts(t, &r.cfg)
			}
			resumed := r.patch(root.Key, tc.mover, map[string]any{"status": "todo"})
			if resumed.Status != "todo" {
				t.Fatalf("Dispatch answered the todo of %s by %s with %s", root.Key, tc.mover, resumed.Status)
			}
			if tc.restarted {
				r.boot()
			}
			bound := testwait.Bounded(t, 60*time.Second, 30*time.Second)
			if !tc.cleared {
				bound = testwait.Bounded(t, 20*time.Second, 30*time.Second)
			}
			cleared := testwait.Holds(bound, 50*time.Millisecond, func() bool {
				return r.record(root.Key).StoppedBy == ""
			})
			if held := r.record(root.Key); cleared != tc.cleared {
				t.Fatalf("the record of %s after the todo by %s at sequence %d is stopped by %q at %s, status %s, Dispatch sequence %d; want the stop cleared: %t",
					root.Key, tc.mover, resumed.LastSeq, held.StoppedBy, held.Phase, held.Status, held.LastDispatchSeq, tc.cleared)
			}
		})
	}
}

func TestAPersonReopeningAVerifiedRootStartsItsArchitectOnceWithTheRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newPersonHandoverRig(t, 1)
	const title, repo = "Ledger export retries", "acme/widgets"
	root := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}}).Key
	active := r.setStatus(root, "in_progress")
	recordScratchProtectedMerge(t, r.scratch.database, root)
	client := dispatch.New(r.baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, nil))
	closed, err := client.RequestClose(ctx, root, dispatch.CloseRequest{
		RequestID: "41ff9f7b-0408-42f0-a2c2-2175b182f28d", ExpectedRevision: active.LastSeq,
	})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("verify the close of the merged root %s: %+v, %v", root, closed, err)
	}
	closeEvent := r.newestEvent(root, "issue.closed", func(e scratchEvent) bool { return e.Seq == closed.Revision })
	var closePayload struct {
		ClosedAt time.Time `json:"closed_at"`
		Close    struct {
			Disposition string `json:"disposition"`
		} `json:"close"`
	}
	if err := json.Unmarshal(closeEvent.Payload, &closePayload); err != nil || closePayload.ClosedAt.IsZero() ||
		closePayload.Close.Disposition != "verified" {
		t.Fatalf("close event %d of %s: %s, %v, want a verified close with a close time", closeEvent.ID, root, closeEvent.Payload, err)
	}
	putOutboxIssue(t, r.pool, record.NewStore(), record.Issue{
		Key: root, Tree: root, Project: r.cfg.Project, Title: title, Rank: "U", HandedOver: true,
		Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, LastDispatchSeq: closeEvent.Seq,
		ClosedOnChecksAt: &closePayload.ClosedAt,
	})
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		wrote, err := record.NewStore().PutMergeSnapshot(ctx, tx, root, record.Merge{
			Repo: repo, Number: 42, Base: "main", Head: strings.Repeat("a", 40), SHA: strings.Repeat("b", 40),
			MergedAt: closePayload.ClosedAt,
		})
		if err == nil && !wrote {
			return fmt.Errorf("no merge snapshot was written")
		}
		return err
	}); err != nil {
		t.Fatalf("record the native merge snapshot for %s: %v", root, err)
	}
	r.boot()
	token := r.architectToken(root)
	if got := r.record(root); !got.VerifiedClosedRoot() || got.Merge.Number != 42 || got.Merge.Repo != repo || r.launches(string(token)) != 0 {
		t.Fatalf("%s before the person's todo: verified closed=%t, merge=%+v, architect starts=%d, want the closed root, its merge, and no start",
			root, got.VerifiedClosedRoot(), got.Merge, r.launches(string(token)))
	}

	reopened := r.setStatus(root, "todo")
	move := r.newestEvent(root, "issue.updated", func(e scratchEvent) bool { return e.Seq == reopened.LastSeq })
	if move.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || move.status() != "todo" {
		t.Fatalf("reopen event %+v, want the person's todo", move)
	}
	r.applied(move)
	wantText := fmt.Sprintf("person smoke set %s to todo (issue.updated, Dispatch sequence %d)", root, move.Seq)
	requireChange := func() int64 {
		t.Helper()
		issue := r.record(root)
		if issue.Generation != 2 || issue.NextChange != 2 || issue.NextChanges != 1 ||
			issue.ReadmittedSeq != move.Seq || issue.NextChangeFollows != 42 || issue.NextChangeFollowsRepo != repo {
			t.Fatalf("%s after the person's todo: generation %d, next change %d (%d total), readmitted at %d, follows %s#%d",
				root, issue.Generation, issue.NextChange, issue.NextChanges, issue.ReadmittedSeq, issue.NextChangeFollowsRepo, issue.NextChangeFollows)
		}
		requests, err := store.ReadOnly(ctx, r.pool, "read the carried request", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
			return record.NewStore().Defects(ctx, tx, root)
		})
		if err != nil || len(requests) != 1 || requests[0].Kind != record.DefectKindRequest ||
			requests[0].Role != record.RequesterPerson || requests[0].Person != "smoke" ||
			requests[0].CarriedBy != 2 || !requests[0].Open() || requests[0].Text != wantText {
			t.Fatalf("requests on %s: %+v, %v, want one open request carried into change 2 with text %q", root, requests, err, wantText)
		}
		return requests[0].ID
	}
	requestID := requireChange()
	testwait.Eventually(t, "one architect process to start for the reopened root "+root, func() bool {
		return r.launches(string(token)) != 0
	})
	if got := r.launches(string(token)); got != 1 {
		t.Fatalf("%s started %d architect processes after the person's todo, want one", root, got)
	}
	if !slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == token }) {
		t.Fatalf("%s's one architect start after the person's todo must spawn a process", root)
	}
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[root] = rigArchitect{launch: launch, session: session, secret: secret}
	worker := dialShim(t, "unix://"+filepath.Join(r.cfg.StateDir, streamSocket), launch.BootToken)
	r.ready(root)
	first := worker.prompt()
	if first.DeliveryID == "" || strings.Count(first.Message, wantText) != 1 {
		t.Fatalf("the reopened architect's first prompt %q: %q, want the request %q once", first.DeliveryID, first.Message, wantText)
	}

	raw, found, err := client.IssueEvent(ctx, root, move.ID)
	if err != nil || !found {
		t.Fatalf("read the committed todo event %d for replay: found=%t, %v", move.ID, found, err)
	}
	subject := dispatchSubject(root, move.Type)
	replay, err := json.Marshal(dispatchEnvelope(subject, move.ID, raw))
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(testnats.Connect(t, r.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatal(err)
	}
	published, err := js.Publish(ctx, subject, replay)
	if err != nil || published.Duplicate {
		t.Fatalf("publish the repeat of event %d as a new stream message: %+v, %v", move.ID, published, err)
	}
	dispatchHandled(t, js, r.cfg.Project, published.Sequence)
	if after := requireChange(); after != requestID {
		t.Fatalf("replaying the person's todo replaced request %d with %d", requestID, after)
	}
	if got := r.launches(string(token)); got != 1 {
		t.Fatalf("%s started %d architect processes after replaying the same todo, want the original one", root, got)
	}
}

func TestAnAuthorizedActiveRootWaitsForAdmissionAtTheCap(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}
	occupant := r.create(asPerson, "The only admission slot is held", labelled)
	r.admit(occupant.Key)
	waiting := r.create(asPerson, "Move the waiting root directly to active", nil)
	r.addLabel(waiting.Key, asPerson, "legion")
	r.queuedByThePerson(waiting.Key, "event", 1)
	queued := r.issue(waiting.Key)
	before := len(linesOf(t, r.logs, loadPassMsg))
	active := r.setStatus(waiting.Key, "in_progress")
	if active.Status != "in_progress" || active.LastSeq <= queued.LastSeq {
		t.Fatalf("direct active move returned %+v, want in_progress at a later revision than %d", active, queued.LastSeq)
	}
	move := r.newestEvent(waiting.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == active.LastSeq })
	if move.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || move.status() != "in_progress" {
		t.Fatalf("direct active event %+v, want the person's in_progress move", move)
	}
	r.onTheBus(waiting.Key, move)
	testwait.Eventually(t, "an admission pass after the active move with the cap full", func() bool {
		return len(linesOf(t, r.logs, loadPassMsg)) > before
	})
	token := r.architectToken(waiting.Key)
	var holds, pending, occupied bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from slots where issue = $1),
		exists (select 1 from admission_slot_reservations where issue = $1),
		exists (select 1 from slots where issue = $2)`, waiting.Key, occupant.Key).Scan(&holds, &pending, &occupied); err != nil {
		t.Fatalf("read held and pending admissions for %s: %v", waiting.Key, err)
	}
	if !occupied {
		t.Fatalf("the capacity control lost the slot held by %s before the release", occupant.Key)
	}
	if starts := r.launches(string(token)); holds || pending || starts != 0 {
		t.Fatalf("%s at full cap holds a slot %t, reserves a slot %t, starts %d architects, want none", waiting.Key, holds, pending, starts)
	}

	parked := r.setStatus(occupant.Key, "backlog")
	r.applied(r.newestEvent(occupant.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == parked.LastSeq }))
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "give the released slot to the active root without another status change", func() bool {
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from slots where issue = $1),
			exists (select 1 from slots where issue = $2)`, waiting.Key, occupant.Key).Scan(&holds, &occupied); err != nil {
			t.Fatalf("read admission after parking %s: %v", occupant.Key, err)
		}
		return holds && !occupied
	})
	testwait.Eventually(t, "launch the active root's architect after it holds admission", func() bool {
		return r.launches(string(token)) > 0
	})
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	r.architects[waiting.Key] = rigArchitect{launch: launch, session: session, secret: secret}
	worker := dialShim(t, "unix://"+filepath.Join(r.cfg.StateDir, streamSocket), launch.BootToken)
	r.ready(waiting.Key)
	first := worker.prompt()
	if first.DeliveryID == "" || !strings.Contains(first.Message, waiting.Key) || r.launches(string(token)) != 1 {
		t.Fatalf("%s got prompt %q with delivery %q after %d starts, want one first turn naming the root",
			waiting.Key, first.Message, first.DeliveryID, r.launches(string(token)))
	}
	if current := r.issue(waiting.Key); current.Status != "in_progress" || current.LastSeq < active.LastSeq {
		t.Fatalf("%s was re-written to a different status on admission: %+v", waiting.Key, current)
	}
	for _, event := range r.issueEvents(waiting.Key) {
		if event.Seq <= active.LastSeq || event.Type != "issue.updated" {
			continue
		}
		var changed struct {
			Fields []string `json:"changed"`
		}
		if err := json.Unmarshal(event.Payload, &changed); err != nil {
			t.Fatalf("read fields changed by %s: %v", event.factID(), err)
		}
		if slices.Contains(changed.Fields, "status") {
			t.Fatalf("admission changed the already active status of %s at sequence %d (%s)", waiting.Key, event.Seq, event.status())
		}
	}
}
