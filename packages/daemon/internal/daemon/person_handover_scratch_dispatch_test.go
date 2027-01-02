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
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	apply            func(context.Context, string, string, intake.Fact) (intake.Result, error)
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

func (e scratchEvent) version() int {
	var payload struct {
		Version int `json:"version"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return payload.Version
}

func (h *handoverHold) hold(issue string, generation uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = map[string]*heldHandover{}
	}
	h.held[issue] = &heldHandover{generation: generation, read: make(chan struct{})}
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
	board.env = append(slices.Clone(createsStaged), board.env...)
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
	dispatchCall(t, baseURL, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "A person's handover " + project}, nil)
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v2/projects/"+project,
		map[string]any{"default_repository": repository}, nil)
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
	handOver := o.supervising
	o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
		if handOver != nil {
			handOver(sup, apply)
		}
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
	dispatchCall(r.t, r.baseURL, http.MethodPost, "/api/v2/me/agent-tokens",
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
	upload := map[string]any{"name": name, "content": content}
	if token := r.documentToken(key, name); token != "" {
		upload["precondition"] = map[string]string{"document": token}
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", upload, &uploaded, asSession)
	if uploaded.Artifact.ID == "" || uploaded.Artifact.Primary {
		r.t.Fatalf("Dispatch uploaded %s to %s as %+v; want a second document with an id, not the primary one", name, key, uploaded.Artifact)
	}
	return uploaded.Artifact.ID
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
	subject := dispatchSubject(r.cfg.Project+"."+key, event.Type)
	testwait.Eventually(r.t, fmt.Sprintf("Dispatch event %s to be the newest on %s", event.factID(), subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		return err == nil && json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID()
	})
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

func (r *personHandoverRig) controllerNotices(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1 and issue = $2`,
		string(record.OutboxKindControllerNotice), key).Scan(&count); err != nil {
		r.t.Fatalf("count the controller notices queued on %s: %v", key, err)
	}
	return count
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

func (r *personHandoverRig) handoverQueues(key string) int {
	r.t.Helper()
	return r.personHandoverLogLines(key, "event") + r.personHandoverLogLines(key, "listing")
}

func (r *personHandoverRig) daemonsTodos(key string) int {
	r.t.Helper()
	todos := 0
	for _, event := range r.issueEvents(key) {
		if event.Type == "issue.updated" && event.Actor == (scratchActor{Kind: "session", ID: dispatch.DaemonSession(key)}) && event.status() == "todo" {
			todos++
		}
	}
	return todos
}

func (r *personHandoverRig) handedOverOnce(key string) {
	t := r.t
	t.Helper()
	awaitDispatchStatus(t, r.baseURL, key, "todo")
	_, body := r.waiting(key)
	testwait.Eventually(t, "the outbox to finish the handover rows of "+key, func() bool {
		return len(r.personHandoverRows(key)) == 0
	})
	if todos := r.daemonsTodos(key); todos != 1 {
		t.Fatalf("Dispatch holds %d todo writes of the daemon's on %s; want one; the daemon's log:\n%s", todos, key, r.logs.String())
	}
	t.Logf("the daemon wrote the todo of the person's handover of %s once, as %s, and holds it in its waiting line:\n%s", key, dispatch.DaemonSession(key), body)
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
	return r.admitted(key)
}

func (r *personHandoverRig) admitted(key string) func() string {
	t := r.t
	t.Helper()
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

// registerGate applies the registration of version 1 of artifactID, key's primary document, to the
// old phase engine's design gate through the daemon's own fact intake. The grant parameter stays
// for composed_workflows_capture_test.go, which also compiles in the pinned producer release, where
// this helper posts the registration as key's architect.
func (r *personHandoverRig) registerGate(key, artifactID string, _ func() string) {
	t := r.t
	t.Helper()
	if err := registerGateFact(t.Context(), r.apply, r.baseURL, r.scratch.token, key, record.DesignStepSpec, artifactID, 1); err != nil {
		t.Fatal(err)
	}
	state, body := settled(t, r.d, "record the design gate of "+key, func(s api.State) bool {
		return s.Issues[key].DesignGate != nil
	})
	if gate := state.Issues[key].DesignGate; gate.ApprovedVersion != nil {
		t.Fatalf("the design gate of %s opened at its registration, approved at %d, though nobody approved its document\nstate %s", key, *gate.ApprovedVersion, body)
	}
}

// registerGateFact applies intake.GateRegistered for version of artifactID, the document of issue's
// step, through apply: the daemon's own fact intake, which its supervising override gives a test at
// boot. No route of the daemon takes this fact now, but the old phase engine still keeps its design
// gate on it. The fact holds the issue's last sequence and the review that Dispatch at base shows on
// the document now, read with the daemon's bearer token.
func registerGateFact(ctx context.Context, apply func(context.Context, string, string, intake.Fact) (intake.Result, error),
	base, token, issue string, step record.DesignStep, artifactID string, version int) error {
	if apply == nil {
		return fmt.Errorf("the daemon gave the test no fact intake at its boot, so the registration of %s cannot apply", issue)
	}
	client := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	shown, err := client.IssueRow(ctx, issue)
	if err != nil {
		return fmt.Errorf("read Dispatch's issue %s before the registration of %s: %w", issue, artifactID, err)
	}
	approval, err := client.Approval(ctx, artifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch's approval of %s: %w", artifactID, err)
	}
	read := intake.ReadApproval(approval, shown.LastSeq, time.Now().UTC(), false)
	fact := intake.GateRegistered{Issue: issue, Step: step, ArtifactID: artifactID, Version: version, DispatchVersion: approval.LatestVersion,
		Since: record.EventMark{Seq: shown.LastSeq}, ReviewedBy: read.Actor, RequestAsk: approval.AskID,
		RequestWaitsOnAgent: approval.AskID != "" && approval.WaitingOn == "agent",
		DigestOwed:          read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256}
	switch read.Kind {
	case intake.DispatchArtifactApproved:
		fact.ApprovedVersion, fact.ApprovedMark = read.Version, read.Mark
	case intake.DispatchArtifactChangesRequested:
		fact.ChangesRequestedVersion, fact.ChangesReason, fact.ChangesRequestedMark = read.Version, read.Reason, read.Mark
	}
	result, err := apply(ctx, "api", fmt.Sprintf("gate:%s:%s:%s:%d:%d", issue, step, artifactID, version, shown.LastSeq), fact)
	switch {
	case err != nil:
		return fmt.Errorf("apply the registration of version %d of %s on %s: %w", version, artifactID, issue, err)
	case result.Refusal != nil:
		return fmt.Errorf("the daemon refused the registration of version %d of %s on %s: %s: %s",
			version, artifactID, issue, result.Refusal.Code, result.Refusal.Message)
	}
	return nil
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
	if notices := r.controllerNotices(handed.Key); notices != 0 {
		t.Fatalf("the daemon queued %d controller notices on %s, a root a person labelled; want none: the daemon queued its todo instead", notices, handed.Key)
	}
	if lines := r.personHandoverLogLines(handed.Key, "listing") + r.personHandoverLogLines(handed.Key, "approval"); lines != 0 {
		t.Fatalf("the daemon logged %d queues of %s from a source other than its label's event; its log:\n%s", lines, handed.Key, r.logs.String())
	}
	t.Logf("the person's label on %s (Dispatch sequence %d) was queued by the daemon as the root's todo", handed.Key, labelled.LastSeq)

	agentRoot := r.create(asSession, "Sibling an agent files", nil)
	agentLabel := r.addLabel(agentRoot.Key, asSession, "legion")
	r.applied(r.newestEvent(agentRoot.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == agentLabel.LastSeq }))
	if notices := r.controllerNotices(agentRoot.Key); notices != 0 {
		t.Fatalf("the daemon queued %d controller notices on %s for a session's label; want none", notices, agentRoot.Key)
	}
	r.notQueued(agentRoot.Key, "triage", 0)
	t.Logf("a session's label on %s told the controller nothing and queued no todo", agentRoot.Key)

	r.comment(agentRoot.Key, "Looks like the docs need a pass first.")
	unrelated := r.addLabel(agentRoot.Key, asPerson, "legion", "docs")
	r.applied(r.newestEvent(agentRoot.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == unrelated.LastSeq }))
	if notices := r.controllerNotices(agentRoot.Key); notices != 0 {
		t.Fatalf("the daemon queued %d controller notices on %s once a person added an unrelated label; want none", notices, agentRoot.Key)
	}
	r.notQueued(agentRoot.Key, "triage", 0)
	t.Logf("a person's unrelated label on %s, after a comment of theirs, left the session's label the session's: no todo", agentRoot.Key)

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

// The daemon lists Dispatch again while it runs, so a listing can queue a label before its event does.
// A listing that read the issue before the daemon's todo can also queue the handover once more: the outbox then finds Dispatch at todo and writes nothing.
// So the test counts the held row and the todo that Dispatch holds, not which of the two logged first.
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
	if lines := r.personHandoverLogLines(booted.Key, "listing"); lines < 1 {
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
	if notices := r.controllerNotices(booted.Key); notices != 0 {
		t.Fatalf("the daemon queued %d controller notices on %s, a root a person labelled; want none", notices, booted.Key)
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
	testwait.Eventually(t, "the daemon to queue the person's handover of "+live.Key+" while it runs", func() bool {
		return r.handoverQueues(live.Key) == 1
	})
	if rows := r.personHandoverRows(live.Key); len(rows) != 1 {
		t.Fatalf("the daemon holds %d handover rows on %s after the person's label while it ran; want one, held: %+v", len(rows), live.Key, rows)
	}
	t.Logf("the person's label on %s while the daemon ran was queued once, its row held", live.Key)
	bootedQueues := r.handoverQueues(booted.Key)

	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if count, _ := boots(t, r.cfg); count != 2 {
		t.Fatalf("the store records %d boots; want two", count)
	}
	if queues := r.handoverQueues(booted.Key); queues != bootedQueues {
		t.Fatalf("across two boots the daemon logged %d queues of %s; want the first boot's %d; its log:\n%s", queues, booted.Key, bootedQueues, r.logs.String())
	}
	if rows := r.personHandoverRows(booted.Key); len(rows) != 0 {
		t.Fatalf("the second boot queued a person's handover on %s, a root already recorded: %+v", booted.Key, rows)
	}
	if todos := r.daemonsTodos(booted.Key); todos != 1 {
		t.Fatalf("Dispatch holds %d todo writes of the daemon's on %s; want the first boot's one", todos, booted.Key)
	}
	if lines, rows := r.personHandoverLogLines(waiting.Key, "listing"), r.personHandoverRows(waiting.Key); lines != 1 || len(rows) != 1 {
		t.Fatalf("across two boots the daemon logged %d queues of %s from its listing and holds %d handover rows on it; want the first boot's one of each, the row still held: %+v; its log:\n%s",
			lines, waiting.Key, len(rows), rows, r.logs.String())
	}
	held.release(waiting.Key)
	r.handedOverOnce(waiting.Key)
	if queues, rows := r.handoverQueues(live.Key), r.personHandoverRows(live.Key); queues != 1 || len(rows) != 1 {
		t.Fatalf("across two boots the daemon logged %d queues of %s and holds %d handover rows on it; want the first boot's one of each, the row still held: %+v; its log:\n%s",
			queues, live.Key, len(rows), rows, r.logs.String())
	}
	held.release(live.Key)
	r.handedOverOnce(live.Key)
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

func TestAStoppedRootNeedsAPersonsTodoAfterDecisionAndRestart(t *testing.T) {
	t.Parallel()
	for _, parked := range []string{"backlog", "icebox"} {
		for _, decision := range []string{"approval", "answer"} {
			t.Run(parked+"/"+decision, func(t *testing.T) {
				t.Parallel()
				r := newPersonHandoverRig(t, 1)
				r.boot()
				root := r.create(asSession, "Keep the stopped root's work", map[string]any{"labels": []string{"legion"}})
				r.admit(root.Key)
				client := dispatch.New(r.baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, nil))
				plan, err := client.PutTaskPlan(t.Context(), root.Key, "960a796b-4361-4068-832a-984b7be9f4a9", dispatch.TaskPlanWrite{
					Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
						{ID: "check-export", Role: "tester", Agent: "tester", Needs: []string{}},
					},
				})
				if err != nil || len(plan.Tasks) != 1 {
					t.Fatalf("keep one selected task before the stop: %+v (%v)", plan, err)
				}
				var ask scratchAsk
				if decision == "answer" {
					dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v2/issues/"+root.Key+"/asks",
						map[string]any{"question": "Which export header should we keep?"}, &ask, asSession)
					if ask.ID == "" {
						t.Fatal("Dispatch created no ask to answer")
					}
				}
				first := r.setStatus(root.Key, parked)
				testwait.Eventually(t, "the first Stop to hold the root", func() bool {
					return r.record(root.Key).StoppedBy == root.Key
				})
				held := r.record(root.Key)
				if held.StopSeq != first.LastSeq {
					t.Fatalf("first Stop sequence = %d, want %d", held.StopSeq, first.LastSeq)
				}
				r.setStatus(root.Key, parked)
				other := "icebox"
				if parked == other {
					other = "backlog"
				}
				for _, status := range []string{other, parked} {
					r.setStatus(root.Key, status)
					facts, err := client.WorkflowSnapshot(t.Context(), root.Key)
					if err != nil || facts.Lifecycle == nil || facts.Lifecycle.HoldSeq != first.LastSeq {
						t.Fatalf("moving to %s did not keep Stop sequence %d: %+v (%v)", status, first.LastSeq, facts.Lifecycle, err)
					}
				}
				askCount := len(r.asks(root.Key))
				checkHeld := func(status string, starts int) {
					t.Helper()
					local := r.record(root.Key)
					if current := r.issue(root.Key); current.Status != status ||
						local.StoppedBy != root.Key || local.Generation != held.Generation || local.StopSeq != held.StopSeq {
						t.Fatalf("the root moved or resumed before an authorized Todo: Dispatch %s, generation %d, stop %q at %d",
							current.Status, local.Generation, local.StoppedBy, local.StopSeq)
					}
					facts, err := client.WorkflowSnapshot(t.Context(), root.Key)
					stillSelected := slices.ContainsFunc(facts.Tasks, func(task dispatch.WorkflowTaskSlot) bool {
						return task.ID == "check-export" && !task.Cancelled
					})
					if err != nil || !stillSelected || len(r.asks(root.Key)) != askCount || len(launchesOf(r.rt, r.architectToken(root.Key))) != starts ||
						len(r.personHandoverRows(root.Key)) != 0 {
						t.Fatalf("a parked decision changed the selected task, asks, handover rows or starts (%v)", err)
					}
				}
				originalStarts := len(launchesOf(r.rt, r.architectToken(root.Key)))
				var event scratchEvent
				if decision == "approval" {
					r.approve(root.PrimaryArtifactID)
					event = r.newestEvent(root.Key, "artifact.approved", nil)
				} else {
					dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
						map[string]any{"text": "Keep the existing header.", "expected_edited_at": nil}, nil, asPerson)
					event = r.newestEvent(root.Key, "ask.answered", nil)
				}
				r.applied(event)
				checkHeld(parked, originalStarts)
				r.d.stop()
				rebindHeldPorts(t, &r.cfg)
				r.boot()
				raw, found, err := client.IssueEvent(t.Context(), root.Key, event.ID)
				if err != nil || !found {
					t.Fatalf("read the original parked decision: found=%t, %v", found, err)
				}
				fact, unread, err := intake.DecodeDispatchEvent(r.cfg.Project, root.Key, raw)
				if err != nil || fact == nil || len(unread) != 0 {
					t.Fatalf("decode the original parked decision for replay: unread %v, %v", unread, err)
				}
				replayed, err := r.apply(t.Context(), "dispatch", event.factID(), fact)
				if err != nil || !replayed.Duplicate {
					t.Fatalf("the restarted daemon did not acknowledge the same decision as a duplicate: %+v (%v)", replayed, err)
				}
				checkHeld(parked, 0)
				status, body := scratchControllerTodo(t, r.scratch, client, root.Key)
				switch status {
				case http.StatusConflict, http.StatusForbidden:
					checkHeld(parked, 0)
				case http.StatusOK:
					r.applied(r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "todo" }))
					checkHeld("todo", 0)
				default:
					t.Fatalf("controller Todo of the stopped root returned %d %s", status, body)
				}
				r.handovers.hold(root.Key, held.Generation+1)
				todo := r.setStatus(root.Key, "todo")
				testwait.Eventually(t, "the person's Todo to advance the stopped generation", func() bool {
					return r.record(root.Key).Generation == held.Generation+1
				})
				kept := r.heldStartTask(root.Key).Kept
				if decision == "approval" {
					if kept.Artifact != root.PrimaryArtifactID || kept.Approved != event.version() {
						t.Fatalf("resumed start got approval %+v, want artifact %s version %d", kept.KeptApproval, root.PrimaryArtifactID, event.version())
					}
				} else if !slices.ContainsFunc(kept.Decisions, func(mark record.DecisionMark) bool {
					return mark.Ref == "dispatch://"+root.Key+"/ask/"+ask.ID && mark.Decision == record.DecisionAskAnswered
				}) {
					t.Fatalf("resumed start did not name the original answered ask: %+v", kept.Decisions)
				}
				r.admitted(root.Key)
				if got := r.record(root.Key); got.StoppedBy != "" || got.Generation != held.Generation+1 || got.ReadmittedSeq != todo.LastSeq {
					t.Fatalf("the person's Todo did not resume exactly one generation: %+v", got)
				}
				if starts := launchesOf(r.rt, r.architectToken(root.Key)); len(starts) != 1 {
					t.Fatalf("the person's Todo launched %d architects, want one", len(starts))
				}
				if decision == "approval" {
					if r.approvedLatest(root.PrimaryArtifactID) == 0 {
						t.Fatal("the person's Todo lost the parked spec approval")
					}
				} else if !slices.ContainsFunc(r.asks(root.Key), func(got scratchAsk) bool {
					return got.ID == ask.ID && got.State == "answered"
				}) {
					t.Fatal("the person's Todo lost the original answered ask")
				}
			})
		}
	}
}
