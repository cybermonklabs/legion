package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sourceRollPrecedingCommit = "5d31354332e46caf706d01c6787d93132781d175"
const sourceRollPrecedingRelease = "legion-envoy-v45.0.3"
const sourceRollPreFixCommit = "e69a507f7053bbce2291d1360eba99829a97312d"

const sourceRollPrecedingArchitectureColumns = `project_key, id, repo, branch, enabled, installation_id, created_by, created_at, last_sync_at, last_commit, last_error, last_tree_sha,
	(select count(*) from components where components.project_key = architecture_sources.project_key and components.source_id = architecture_sources.id)`
const sourceRollPrecedingSpecColumns = `project_key, repo, branch, enabled, created_by, created_at, updated_at`

type sourceRollOldResult struct {
	status int
	err    error
}

type sourceRollOldWrite func(context.Context, *store.Store, *events.Broker, model.Actor, func()) sourceRollOldResult

type sourceRollTrace struct {
	*storetest.StatementGate
	deadlocked atomic.Bool
}

func (trace *sourceRollTrace) note(err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		trace.deadlocked.Store(true)
	}
}

func (trace *sourceRollTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.note(data.Err)
	trace.StatementGate.TraceQueryEnd(ctx, conn, data)
}

func (trace *sourceRollTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (trace *sourceRollTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.note(data.Err)
}

func (trace *sourceRollTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.note(data.Err)
}

func TestSourceWritesAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	t.Logf("preceding release %s transaction excerpts=%s; successor pre-fix input=%s; successor handlers are this test binary's source", sourceRollPrecedingRelease, sourceRollPrecedingCommit, sourceRollPreFixCommit)
	for _, surface := range []struct {
		name         string
		architecture bool
		version      string
		scoped       bool
	}{
		{"architecture_v1_person", true, "v1", false},
		{"architecture_v2_settings", true, "v2", true},
		{"spec_v1_person", false, "v1", false},
		{"spec_v1_settings", false, "v1", true},
	} {
		for _, pair := range []struct {
			name                           string
			existing, oldDelete, newDelete bool
		}{
			{"insert_put_put", false, false, false},
			{"update_put_put", true, false, false},
			{"put_delete", true, false, true},
			{"delete_put", true, true, false},
			{"delete_delete", true, true, true},
		} {
			for _, precedingFirst := range []bool{true, false} {
				name := fmt.Sprintf("%s/%s/preceding_first=%t", surface.name, pair.name, precedingFirst)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					sourceRollRace(t, surface.architecture, surface.version, pair.existing, pair.oldDelete, pair.newDelete, surface.scoped, precedingFirst)
				})
			}
		}
	}
}

func sourceRollRace(t *testing.T, architectureSource bool, version string, existing, oldDelete, newDelete, scoped, precedingFirst bool) {
	t.Helper()
	fake := specSourceFake("acme/app")
	fake.repos["acme/app"].files = archFiles()
	handler, database, deps := newTestServer(t, architectureAppOptions(t, fake))
	createReferenceAPIProject(t, handler, "CORE")
	table, eventType, routePath := "spec_sources", "settings.spec_source.updated", specSourcePath("CORE", "acme/app")
	var oldWrite sourceRollOldWrite = sourceRollPrecedingPutSpec
	eventStrings := specSourceEvents
	if architectureSource {
		table, eventType, routePath = "architecture_sources", "settings.architecture_source.updated", sourcePath("CORE", "acme/app")
		eventStrings = sourceEvents
		oldWrite = sourceRollPrecedingPutArchitecture
	}
	if oldDelete {
		oldWrite = sourceRollPrecedingDeleteSpec
		if architectureSource {
			oldWrite = sourceRollPrecedingDeleteArchitecture
		}
	}
	if existing {
		answer := dispatchRequest(t, handler, http.MethodPut, routePath, map[string]string{"branch": "main"}, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("seed source: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if architectureSource {
			if synced := syncSource(t, handler, "CORE", "acme/app"); synced.Components != 2 || synced.LastError != nil {
				t.Fatalf("seed real architecture projection: %+v", synced)
			}
		}
	}
	oldActor := model.Actor{Kind: "user", ID: "bob"}
	newActorID := "alice"
	var token string
	if scoped {
		token = personalTokenHolding(t, database, model.ScopeSettings)
		oldActor = model.Actor{Kind: "session", ID: "preceding-source-writer"}
		newActorID = "successor-source-writer"
	}
	trace := &sourceRollTrace{StatementGate: storetest.NewStatementGate()}
	config := database.Pool.Config()
	if config.ConnConfig.Tracer == nil {
		config.ConnConfig.Tracer = trace
	} else {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
	}
	callHandler, newPID := oneConnectionHandlerOn(t, deps, config)
	oldStore, oldPID := oneConnectionStoreOn(t, database.Pool.Config())
	awaitSettledDocuments(t, database)
	baseline := slices.Clone(eventStrings(t, database))
	before := sourceRollReadState(t, database, architectureSource)
	var lastEventID int64
	var lastSeq int
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select max(id) from events), 0), last_seq from projects where key = 'CORE'`).Scan(&lastEventID, &lastSeq); err != nil {
		t.Fatalf("read event baseline: %v", err)
	}

	resume := make(chan struct{})
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	defer release()
	oldAtRow := make(chan struct{})
	newAtRow := make(chan struct{})
	if !precedingFirst {
		trace.Arm(func(data pgx.TraceQueryStartData) bool {
			sql := strings.TrimSpace(data.SQL)
			return strings.HasPrefix(sql, "insert into "+table) || strings.HasPrefix(sql, "delete from "+table)
		}, func(ctx context.Context, _ *pgx.Conn) {
			close(newAtRow)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
	}
	oldAnswered := make(chan sourceRollOldResult, 1)
	newAnswered := make(chan *httptest.ResponseRecorder, 1)
	ctx := testwait.Context(t)
	startOld := func() {
		go func() {
			oldAnswered <- oldWrite(ctx, oldStore, events.NewBroker(), oldActor, func() {
				close(oldAtRow)
				if precedingFirst {
					select {
					case <-resume:
					case <-ctx.Done():
					}
				}
			})
		}()
	}
	method := http.MethodPut
	var body any = map[string]any{"branch": "release"}
	if newDelete {
		method, body = http.MethodDelete, nil
	}
	if scoped {
		if newDelete && !architectureSource {
			routePath += "?session=" + newActorID
		} else {
			input := map[string]any{"actor": map[string]string{"kind": "session", "id": newActorID}}
			if !newDelete {
				input["branch"] = "release"
			}
			body = input
		}
	}
	if version == "v2" {
		routePath = strings.Replace(routePath, "/api/v1/", "/api/v2/", 1)
	}
	request := func() *http.Request {
		r := newDispatchRequest(t, method, routePath, body, "alice").WithContext(ctx)
		if scoped {
			r.Header.Del("X-Dispatch-User")
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return r
	}
	firstRequest := request()
	startNew := func() {
		go func() {
			answer := httptest.NewRecorder()
			callHandler.ServeHTTP(answer, firstRequest)
			newAnswered <- answer
		}()
	}
	if precedingFirst {
		startOld()
		sourceRollAwaitMilestone(t, "the preceding release's real source row write", oldAtRow, oldAnswered)
		startNew()
		if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswered); early {
			t.Fatalf("successor answered before waiting on preceding row: status=%d body=%s", answer.Code, answer.Body.String())
		}
		sourceRollRequireProjectOwner(t, database, newPID)
		release()
	} else {
		startNew()
		sourceRollAwaitMilestone(t, "the successor's first source row write after its owner acquisition", newAtRow, newAnswered)
		sourceRollRequireProjectOwner(t, database, newPID)
		startOld()
		sourceRollAwaitMilestone(t, "the preceding release's real source row write", oldAtRow, oldAnswered)
		if answer, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswered); early {
			t.Fatalf("preceding release answered before waiting on successor owner: status=%d error=%v", answer.status, answer.err)
		}
		release()
	}
	oldAnswer := testwait.Receive(t, "the preceding source operation's answer", oldAnswered)
	newAnswer := testwait.Receive(t, "the successor source operation's answer", newAnswered)
	if err := ctx.Err(); err != nil {
		t.Fatalf("source operations reached their deadline: %v", err)
	}
	var oldPG *pgconn.PgError
	oldDeadlocked := errors.As(oldAnswer.err, &oldPG) && oldPG.Code == "40P01"
	if oldAnswer.err != nil && !oldDeadlocked {
		t.Fatalf("preceding operation failed without observed 40P01: status=%d error=%v", oldAnswer.status, oldAnswer.err)
	}
	if oldDeadlocked && oldAnswer.status != http.StatusInternalServerError {
		t.Fatalf("preceding 40P01 status=%d, want its existing 500", oldAnswer.status)
	}
	if oldDeadlocked == trace.deadlocked.Load() {
		t.Fatalf("staged row/owner cycle has preceding 40P01=%t successor 40P01=%t, want exactly one actual victim", oldDeadlocked, trace.deadlocked.Load())
	}
	t.Logf("observed 40P01: preceding=%t (%v), successor=%t; initial statuses=%d/%d", oldDeadlocked, oldAnswer.err, trace.deadlocked.Load(), oldAnswer.status, newAnswer.Code)
	modelState := sourceRollModel{exists: existing, branch: "main", creator: "alice", components: before.components}
	var expected []string
	apply := func(deleting bool, branch, actor string) int {
		status, event := modelState.apply(deleting, branch, actor, architectureSource)
		if event != "" {
			expected = append(expected, event)
		}
		return status
	}
	requireNew := func(answer *httptest.ResponseRecorder, status int) {
		if answer.Code != status {
			t.Fatalf("successor status=%d body=%s, want %d", answer.Code, answer.Body.String(), status)
		}
		if status == http.StatusNotFound && responseCode(t, answer) != apicode.SourceNotFound.Name() {
			t.Fatalf("successor missing source: %s", answer.Body.String())
		}
		if status == http.StatusOK {
			var source struct {
				Project string `json:"project"`
				Repo    string `json:"repo"`
				Branch  string `json:"branch"`
				Enabled bool   `json:"enabled"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &source); err != nil || source.Project != "CORE" || source.Repo != "acme/app" || source.Branch != "release" || !source.Enabled {
				t.Fatalf("successor success did not report its source: %s (%v)", answer.Body.String(), err)
			}
		} else if status == http.StatusNoContent && answer.Body.Len() != 0 {
			t.Fatalf("source deletion returned a body: %s", answer.Body.String())
		}
	}
	if oldDeadlocked {
		requireNew(newAnswer, apply(newDelete, "release", newActorID))
		sourceRollRequireOutcome(t, database, architectureSource, eventType, baseline, expected, lastEventID, lastSeq, modelState, before)
		repeated := oldWrite(ctx, oldStore, events.NewBroker(), oldActor, func() {})
		if want := apply(oldDelete, "main", oldActor.ID); repeated.err != nil || repeated.status != want {
			t.Fatalf("normal preceding request repeat: status=%d error=%v, want %d", repeated.status, repeated.err, want)
		}
	} else {
		if want := apply(oldDelete, "main", oldActor.ID); oldAnswer.status != want {
			t.Fatalf("preceding status=%d, want %d", oldAnswer.status, want)
		}
		if newAnswer.Code == http.StatusServiceUnavailable {
			if !trace.deadlocked.Load() || responseCode(t, newAnswer) != apicode.WriteConflict.Name() || newAnswer.Header().Get("Retry-After") != "1" || newAnswer.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("successor refusal is not its observed rollback's WRITE_CONFLICT: status=%d headers=%v body=%s", newAnswer.Code, newAnswer.Header(), newAnswer.Body.String())
			}
			sourceRollRequireOutcome(t, database, architectureSource, eventType, baseline, expected, lastEventID, lastSeq, modelState, before)
			newAnswer = httptest.NewRecorder()
			callHandler.ServeHTTP(newAnswer, request())
		}
		requireNew(newAnswer, apply(newDelete, "release", newActorID))
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("normal source request repeat reached its deadline: %v", err)
	}
	sourceRollRequireOutcome(t, database, architectureSource, eventType, baseline, expected, lastEventID, lastSeq, modelState, before)
}

func sourceRollAwaitMilestone[T any](t *testing.T, what string, reached <-chan struct{}, answered <-chan T) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what, "the source operation", answered, func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		default:
			return false, false
		}
	})
}

func sourceRollRequireProjectOwner(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.pid = $1 and a.datname = current_database()
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock'
			  and l.classid = $2::integer::oid and l.objid = hashtext('project:CORE')::oid and l.objsubid = 2
		)
	`, pid, store.OwnerLockNamespace).Scan(&held); err != nil || !held {
		t.Fatalf("successor backend %d before its source row write holds project:CORE=%t: %v", pid, held, err)
	}
}

type sourceRollModel struct {
	exists        bool
	branch        string
	creator       string
	components    int
	deleted       bool
	eventCreators []string
}

func (state *sourceRollModel) apply(deleting bool, branch, actor string, architectureSource bool) (int, string) {
	if deleting {
		if !state.exists {
			return http.StatusNotFound, ""
		}
		state.exists, state.components, state.deleted = false, 0, true
		state.eventCreators = append(state.eventCreators, state.creator)
		return http.StatusNoContent, fmt.Sprintf("CORE acme/app@%s deleted=true by %s", state.branch, actor)
	}
	if !state.exists || architectureSource {
		state.creator = actor
	}
	state.exists, state.branch = true, branch
	state.eventCreators = append(state.eventCreators, state.creator)
	return http.StatusOK, fmt.Sprintf("CORE acme/app@%s deleted=false by %s", branch, actor)
}

type sourceRollState struct {
	rows       []map[string]any
	components int
	projection map[string]json.RawMessage
}

func sourceRollReadState(t *testing.T, database *store.Store, architectureSource bool) sourceRollState {
	t.Helper()
	table := "spec_sources"
	if architectureSource {
		table = "architecture_sources"
	}
	var encoded []byte
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(s) order by project_key, repo), '[]'::jsonb) from `+table+` s`).Scan(&encoded); err != nil {
		t.Fatalf("read complete %s state: %v", table, err)
	}
	var state sourceRollState
	if err := json.Unmarshal(encoded, &state.rows); err != nil {
		t.Fatalf("decode complete source state: %v", err)
	}
	state.projection = map[string]json.RawMessage{}
	if architectureSource {
		for _, related := range []string{"components", "component_depends", "component_facts", "architecture_snapshots"} {
			var rows []byte
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(encoded order by encoded::text), '[]'::jsonb) from (select to_jsonb(s) as encoded from `+related+` s where project_key = 'CORE') q`).Scan(&rows); err != nil {
				t.Fatalf("read complete %s state: %v", related, err)
			}
			state.projection[related] = rows
		}
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from components where project_key = 'CORE'`).Scan(&state.components); err != nil {
			t.Fatalf("count projected components: %v", err)
		}
	}
	return state
}

func sourceRollRequireOutcome(t *testing.T, database *store.Store, architectureSource bool, eventType string, baseline, expected []string, lastEventID int64, lastSeq int, want sourceRollModel, before sourceRollState) {
	t.Helper()
	readEvents := specSourceEvents
	if architectureSource {
		readEvents = sourceEvents
	}
	allExpected := append(slices.Clone(baseline), expected...)
	if got := readEvents(t, database); !slices.Equal(got, allExpected) {
		t.Fatalf("complete source event multiset/order=%v, want %v", got, allExpected)
	}
	var total, correctlyOwned, seq int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where type = $2 and project_key = 'CORE' and issue_key is null and artifact_id is null),
		       (select last_seq from projects where key = 'CORE')
		from events where id > $1
	`, lastEventID, eventType).Scan(&total, &correctlyOwned, &seq); err != nil {
		t.Fatalf("read every event after the baseline: %v", err)
	}
	if total != len(expected) || correctlyOwned != len(expected) || seq != lastSeq+len(expected) {
		t.Fatalf("events=%d correctly owned=%d project sequence=%d, want %d/%d/%d", total, correctlyOwned, seq, len(expected), len(expected), lastSeq+len(expected))
	}
	payloadRows, err := database.Pool.Query(t.Context(), `
		select payload from events where id > $1 order by id
	`, lastEventID)
	if err != nil {
		t.Fatalf("read complete source event payloads: %v", err)
	}
	payloads, err := pgx.CollectRows(payloadRows, func(row pgx.CollectableRow) (map[string]any, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return nil, err
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		return payload, nil
	})
	if err != nil {
		t.Fatalf("decode complete source event payloads: %v", err)
	}
	for i, payload := range payloads {
		source, ok := payload["source"].(map[string]any)
		creator, _ := source["created_by"].(map[string]any)
		deleted, hasDeleted := payload["deleted"].(bool)
		if !ok || !hasDeleted || len(payload) != 2 || source["project"] != "CORE" || source["repo"] != "acme/app" ||
			source["enabled"] != true || source["created_at"] == nil || creator["id"] != want.eventCreators[i] {
			t.Fatalf("source event %d has an incomplete or wrong payload: %v", i, payload)
		}
		if !strings.Contains(expected[i], fmt.Sprintf("@%v deleted=%t ", source["branch"], deleted)) {
			t.Fatalf("source event %d payload=%v, want %s", i, payload, expected[i])
		}
		if architectureSource {
			components, countOK := source["components"].(float64)
			if len(source) != 10 || !countOK || (components != 0 && components != float64(before.components)) ||
				(!deleted && (source["last_sync_at"] != nil || source["last_commit"] != nil || source["last_error"] != nil)) {
				t.Fatalf("architecture event %d did not preserve its full source snapshot: %v", i, source)
			}
		} else if len(source) != 7 || source["updated_at"] == nil {
			t.Fatalf("spec event %d did not preserve its full source snapshot: %v", i, source)
		}
	}
	got := sourceRollReadState(t, database, architectureSource)
	count := 0
	if want.exists {
		count = 1
	}
	if len(got.rows) != count {
		t.Fatalf("complete source rows=%v, want %d", got.rows, count)
	}
	if want.exists {
		row := got.rows[0]
		creator, _ := row["created_by"].(map[string]any)
		if row["project_key"] != "CORE" || row["repo"] != "acme/app" || row["branch"] != want.branch || row["enabled"] != true || creator["id"] != want.creator || row["created_at"] == nil {
			t.Fatalf("stored source=%v, want CORE acme/app@%s enabled by %s", row, want.branch, want.creator)
		}
		if !want.deleted && len(before.rows) == 1 {
			prior := before.rows[0]
			if row["created_at"] != prior["created_at"] || (architectureSource && row["id"] != prior["id"]) {
				t.Fatalf("upsert replaced the source identity: before=%v after=%v", prior, row)
			}
		}
		if architectureSource {
			if row["installation_id"] != float64(77) || row["last_sync_at"] != nil || row["last_commit"] != nil || row["last_tree_sha"] != nil || row["last_error"] != nil {
				t.Fatalf("architecture save did not retain installation/reset sync bookkeeping: %v", row)
			}
			var succeededAt any
			if !want.deleted && len(before.rows) == 1 {
				succeededAt = before.rows[0]["succeeded_at"]
			}
			if row["succeeded_at"] != succeededAt {
				t.Fatalf("architecture save changed succeeded_at=%v, want %v", row["succeeded_at"], succeededAt)
			}
		} else if row["updated_at"] == nil {
			t.Fatalf("spec source has no updated_at: %v", row)
		}
	}
	if architectureSource {
		if got.components != want.components {
			t.Fatalf("stored components=%d, want %d", got.components, want.components)
		}
		for table, original := range before.projection {
			expectedRows := original
			if want.components == 0 && table != "architecture_snapshots" {
				expectedRows = json.RawMessage(`[]`)
			}
			if !slices.Equal(got.projection[table], expectedRows) {
				t.Fatalf("complete %s state=%s, want %s", table, got.projection[table], expectedRows)
			}
		}
	}
}

func sourceRollPrecedingPutArchitecture(ctx context.Context, database *store.Store, broker *events.Broker, actor model.Actor, afterWrite func()) sourceRollOldResult {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	defer tx.Rollback(ctx)
	source, err := architecture.ScanSource(tx.QueryRow(ctx, `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ($1, $2, $3, true, $4, $5)
		on conflict (project_key, repo) do update set
			branch = excluded.branch,
			enabled = true,
			installation_id = excluded.installation_id,
			created_by = excluded.created_by,
			last_sync_at = null,
			last_commit = null,
			last_tree_sha = null,
			last_error = null
		returning `+sourceRollPrecedingArchitectureColumns,
		"CORE", "acme/app", "main", int64(77), actorJSON))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	afterWrite()
	_, err = broker.Append(ctx, tx, projectOwner("CORE").event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": false},
	))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	if err := tx.Commit(ctx); err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	return sourceRollOldResult{status: http.StatusOK}
}

func sourceRollPrecedingDeleteArchitecture(ctx context.Context, database *store.Store, broker *events.Broker, actor model.Actor, afterWrite func()) sourceRollOldResult {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	defer tx.Rollback(ctx)
	source, err := architecture.ScanSource(tx.QueryRow(ctx, `
		delete from architecture_sources where project_key = $1 and repo = $2
		returning `+sourceRollPrecedingArchitectureColumns,
		"CORE", "acme/app"))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourceRollOldResult{status: http.StatusNotFound}
	}
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	if _, err := tx.Exec(ctx, `
		delete from component_facts f
		where f.project_key = $1
		  and not exists (select 1 from components c where c.project_key = f.project_key and c.id = f.id)
	`, source.Project); err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, fmt.Errorf("delete the facts of retired components: %w", err)}
	}
	afterWrite()
	_, err = broker.Append(ctx, tx, projectOwner("CORE").event(
		"settings.architecture_source.updated", actor, map[string]any{"source": source, "deleted": true},
	))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	if err := tx.Commit(ctx); err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	return sourceRollOldResult{status: http.StatusNoContent}
}

func sourceRollPrecedingPutSpec(ctx context.Context, database *store.Store, broker *events.Broker, actor model.Actor, afterWrite func()) sourceRollOldResult {
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	defer tx.Rollback(ctx)
	source, err := scanSpecSource(tx.QueryRow(ctx, `
		insert into spec_sources (project_key, repo, branch, enabled, created_by)
		values ($1, $2, $3, true, $4)
		on conflict (project_key, repo) do update set branch = excluded.branch, enabled = true, updated_at = now()
		returning `+sourceRollPrecedingSpecColumns, "CORE", "acme/app", "main", actorJSON))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	afterWrite()
	_, err = broker.Append(ctx, tx, projectOwner("CORE").event(
		"settings.spec_source.updated", actor, map[string]any{"source": source, "deleted": false},
	))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	if err := tx.Commit(ctx); err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	return sourceRollOldResult{status: http.StatusOK}
}

func sourceRollPrecedingDeleteSpec(ctx context.Context, database *store.Store, broker *events.Broker, actor model.Actor, afterWrite func()) sourceRollOldResult {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	defer tx.Rollback(ctx)
	source, err := scanSpecSource(tx.QueryRow(ctx, `
		delete from spec_sources where project_key = $1 and repo = $2
		returning `+sourceRollPrecedingSpecColumns, "CORE", "acme/app"))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourceRollOldResult{status: http.StatusNotFound}
	}
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	afterWrite()
	_, err = broker.Append(ctx, tx, projectOwner("CORE").event(
		"settings.spec_source.updated", actor, map[string]any{"source": source, "deleted": true},
	))
	if err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	if err := tx.Commit(ctx); err != nil {
		return sourceRollOldResult{http.StatusInternalServerError, err}
	}
	return sourceRollOldResult{status: http.StatusNoContent}
}
