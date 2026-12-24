package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const probeMarker = "Quillhaven"

const ownerReadOfComment = "from public.comments c where c.id = $1"

type probeRig struct {
	handler  http.Handler
	database *store.Store
}

func newProbeRig(t *testing.T, tracer pgx.QueryTracer) probeRig {
	t.Helper()
	database := storetest.Open(t)
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, tracer)})
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "PROBE", "name": "Probe project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the public project: status=%d body=%s", created.Code, created.Body.String())
	}
	var visibility string
	if err := database.Pool.QueryRow(context.Background(), `select visibility from projects where key = 'PROBE'`).Scan(&visibility); err != nil || visibility != "public" {
		t.Fatalf("the probe's project is %q (%v), want public", visibility, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `alter table comments drop constraint comments_one_owner`); err != nil {
		t.Fatalf("drop comments_one_owner: %v", err)
	}
	return probeRig{handler: handler, database: database}
}

func (rig probeRig) directMessage(t *testing.T) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s1')
		returning id::text
	`, probeMarker+" opens a direct message.").Scan(&id); err != nil {
		t.Fatalf("write the direct message: %v", err)
	}
	return id
}

func (rig probeRig) copyMessage(t *testing.T, id string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, artifact_id, author, body)
		select id, null, null, author, body from messages where id = $1
	`, id); err != nil {
		t.Errorf("write the later build's copy of the message: %v", err)
	}
}

func (rig probeRig) heldKeyedEdit(t *testing.T, row, message, key string) (*heldBody, chan *httptest.ResponseRecorder) {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/comments/"+message, map[string]any{"body": "An edit."}, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	request.Header.Set("Expect", "100-continue")
	body := holdBody(row, request.Body)
	request.Body = io.NopCloser(body)
	served := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		served <- answer
	}()
	answer, read := body.first(t, served)
	if answer != nil {
		t.Fatalf("%s: PATCH /api/v1/comments/%s answered before it read its body: status=%d body=%s", row, message, answer.Code, answer.Body.String())
	}
	if !read {
		t.FailNow()
	}
	return body, served
}

func requireMessageRefused(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(answer.Body.String(), probeMarker) || answer.Code != http.StatusForbidden ||
		refusalCode(answer.Body.Bytes()) != "THREAD_FORBIDDEN" {
		t.Errorf("%s: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text of the message", what, answer.Code, answer.Body.String())
	}
}

func readOfAMessagesIDWhoseCopyCommitsAfterTheFirstRun(t *testing.T) {
	commits := storetest.NewCommitBetweenReads(ownerReadOfComment)
	rig := newProbeRig(t, commits)
	message := rig.directMessage(t)
	commits.Arm(func() { rig.copyMessage(t, message) })
	answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+message, nil, "alice")
	if !commits.Fired() {
		t.Fatal("the copy did not commit at the end of the first run's read")
	}
	requireMessageRefused(t, "GET /api/v1/comments/{id} of the message whose copy committed after the first run", answer)
}

func keyedWriteHeldAtItsBody(t *testing.T) {
	const row = "the keyed edit held at its body until the copy committed"
	recorder := &storetest.StatementArgsRecorder{}
	rig := newProbeRig(t, recorder)
	message := rig.directMessage(t)
	key := "ownerless-probe-held-" + uuid.NewString()
	body, served := rig.heldKeyedEdit(t, row, message, key)
	rig.copyMessage(t, message)
	close(body.release)
	answer := awaitHeldAnswer(t, row, served)
	if answer == nil {
		return
	}
	requireMessageRefused(t, row, answer)
	for _, statement := range recorder.Matching("insert into request_keys") {
		if slices.Contains(statement.Args, any(key)) {
			t.Errorf("the keyed edit held at its body claimed its key %s before its refusal: %s", key, statement.SQL)
		}
	}
}

func keyedWriteWhoseCopyCommitsAfterTheSecondRun(t *testing.T) {
	const row = "the keyed edit whose copy committed after the second run"
	commits := storetest.NewCommitBetweenReads(ownerReadOfComment)
	recorder := &storetest.StatementArgsRecorder{}
	rig := newProbeRig(t, bothTracers{commits, recorder})
	message := rig.directMessage(t)
	key := "ownerless-probe-claimed-" + uuid.NewString()
	body, served := rig.heldKeyedEdit(t, row, message, key)
	commits.Arm(func() { rig.copyMessage(t, message) })
	close(body.release)
	answer := awaitHeldAnswer(t, row, served)
	if answer == nil {
		return
	}
	if !commits.Fired() {
		t.Fatal("the copy did not commit at the end of the second run's read")
	}
	requireMessageRefused(t, row, answer)
	if !slices.ContainsFunc(recorder.Matching("insert into request_keys"), func(statement storetest.RecordedStatement) bool {
		return slices.Contains(statement.Args, any(key))
	}) {
		t.Errorf("the keyed edit whose copy committed after the second run never claimed its key %s", key)
	}
	if echoed := answer.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("the refusal names the key %q, want no key named on it", echoed)
	}
	var stored int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", key, err)
	}
	if stored != 0 {
		t.Errorf("request_keys holds %d rows under %s after the refusal, want none", stored, key)
	}
}

type bothTracers struct{ first, second pgx.QueryTracer }

func (tracers bothTracers) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tracers.second.TraceQueryStart(tracers.first.TraceQueryStart(ctx, conn, data), conn, data)
}

func (tracers bothTracers) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	tracers.first.TraceQueryEnd(ctx, conn, data)
	tracers.second.TraceQueryEnd(ctx, conn, data)
}
