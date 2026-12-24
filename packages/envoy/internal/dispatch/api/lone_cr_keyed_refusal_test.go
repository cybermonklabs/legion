package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALoneCRIdentifierRefusalClaimsNoKey holds every new refusal of an identifier that holds a
// lone carriage return to the keyed layer's boundary. Each keyed refusal of
// testdata/identifier-inventory.json, sent under a fresh Idempotency-Key, is refused with no key
// named back and no replay, sends no statement on request_keys, request_key_steps or
// message_send_request_keys but the liveness read every keyed request makes before it spools its
// body, leaves every row of every table as it was, and leaves the key free: the same route's clean
// request under that key then runs. Each state the key can be found in when such a request comes
// keeps the answer the keyed state table gives it, and each parser and multipart form keeps the
// layer it is answered at today.
//
//nolint:paralleltest // its body-limit cases set the environment variable TMPDIR of the whole process (t.Setenv), so the keyed layer spools their bodies where the test reads them.
func TestALoneCRIdentifierRefusalClaimsNoKey(t *testing.T) {
	inventory := readIdentifierInventory(t)
	rig := newKeyedRefusalRig(t)
	t.Run("snapshot-control", func(t *testing.T) { rig.snapshotControl(t) })
	t.Run("fresh-key", func(t *testing.T) { rig.freshKeys(t, inventory) })
	t.Run("key-state", func(t *testing.T) { rig.keyStates(t) })
	t.Run("parsers", func(t *testing.T) { rig.parsers(t) })
	t.Run("multipart", func(t *testing.T) { rig.multiparts(t) })
	t.Run("body-limits", func(t *testing.T) { rig.bodyLimits(t) })
}

// TestAnAssigneesLoneCRActIsRefusedBeforeTheKeyClaim holds the person writer of the keyed step
// and commits writes, the issue's assignee recording an acceptance (requireStepWriter), to the
// keyed layer's boundary: a lone CR in the session of its act, named by ?session or by the body's
// actor, sent under a fresh key by alice's personal token or by her broker token acting for its own
// session, is refused 400 ACT_SESSION_INPUT with no key claimed and no row changed, and the clean
// acceptance then runs under that key.
func TestAnAssigneesLoneCRActIsRefusedBeforeTheKeyClaim(t *testing.T) {
	t.Parallel()
	rig := newKeyedRefusalRig(t)
	for _, pattern := range []string{"/api/v2/issues/{key}/steps/{id}", "/api/v2/issues/{key}/steps/{id}/commit-set"} {
		base, built := keyedRefusalBaseOf(identifierEntry{Method: http.MethodPut, Pattern: pattern})
		if !built {
			t.Fatalf("no request is built for PUT %s", pattern)
		}
		for _, field := range []string{"?session", "actor.id"} {
			for _, branch := range []struct{ name, form string }{{"person-token", "interior"}, {"broker-own-session", "trailing"}} {
				entry := assigneeActEntry(t, pattern, field, branch.name, branch.form)
				t.Run(entry.ID, func(t *testing.T) { rig.freshKey(t, entry, entry, base) })
			}
		}
	}
}

func assigneeActEntry(t *testing.T, pattern, field, branch, form string) identifierEntry {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id": fmt.Sprintf("PUT %s %s %s", pattern, field, branch), "row": 2, "method": http.MethodPut, "pattern": pattern,
		"version": 2, "field": field, "branch": branch, "class": classRefuses, "code": "ACT_SESSION_INPUT",
		"status": http.StatusBadRequest, "keyed": true, "control": map[string]any{"form": form},
		"ordinary": map[string]any{"status": http.StatusOK},
	})
	if err != nil {
		t.Fatal(err)
	}
	var entry identifierEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

// TestABrokerTokensLoneCRRunIsLeftToTheRunGrant holds the run create's keyed rule to
// createGoingRun's order, which refuses a credential that starts no run (goingGrantOf) before it
// reads ?session. A broker-issued token's lone CR that trims to its own session or to nothing,
// which the act's check alone (loneCRActQueryRule) refuses, is answered 403
// RUN_NEEDS_PERSON_CREDENTIAL under its claimed key, as the same request sent with no key is. The
// same lone CR sent by alice's personal token is refused 400 ACT_SESSION_INPUT with no key claimed.
func TestABrokerTokensLoneCRRunIsLeftToTheRunGrant(t *testing.T) {
	t.Parallel()
	rig := newKeyedRefusalRig(t)
	route := rig.route(t, http.MethodPost, "/api/v2/going-runs")
	for _, form := range []struct{ name, value string }{
		{"leading", "\r" + brokerTestSession}, {"trailing", brokerTestSession + "\r"}, {"only", "\r"},
	} {
		t.Run(form.name, func(t *testing.T) {
			request := rig.step(t, http.MethodPost, "/going-runs", "")
			request.Query = url.Values{"session": {form.value}}
			request.As = tourCaller{Token: keyedRefusalBrokerToken, Broker: rig.broker}

			probe := rig.request(t, route, request, "")
			caller, human, err := rig.served.optionalActor(probe)
			if err != nil {
				t.Fatalf("resolve the broker token: %v", err)
			}
			probe = probe.WithContext(context.WithValue(probe.Context(), resolvedCallerKey{}, resolvedCaller{actor: caller, human: human}))
			if loneCRActQueryRule(rig.served, probe, caller, human, nil) == nil {
				t.Fatalf("the act's check leaves the %s form to the handler, so this case cannot tell the run grant's order from it", form.name)
			}
			if refusal := loneCRGoingRunCreateRule(rig.served, probe, caller, human, nil); refusal != nil {
				t.Errorf("the run create's rule refused the %s form (%v) ahead of goingGrantOf's refusal", form.name, refusal)
			}

			key := rig.key()
			keyed, _ := rig.sendWatched(t, route, request, key)
			rig.requireStoredUnder(t, "the broker token's "+form.name+" run", keyed, key, http.StatusForbidden, "RUN_NEEDS_PERSON_CREDENTIAL")
			unkeyed := rig.send(t, route, request, "")
			if answer := keyedAnswerOf(unkeyed); unkeyed.Code != http.StatusForbidden || answer.Code != "RUN_NEEDS_PERSON_CREDENTIAL" {
				t.Errorf("the broker token's %s run with no key answered %d %s, want 403 RUN_NEEDS_PERSON_CREDENTIAL", form.name, unkeyed.Code, unkeyed.Body.String())
			}

			request.As = tourBearer(rig.approveToken)
			refused, work := rig.sendWatched(t, route, request, rig.key())
			requireNewRefusal(t, "alice's personal token's "+form.name+" run", refused, work, http.StatusBadRequest, "ACT_SESSION_INPUT", []string{brokerTestSession})
		})
	}
}

const (
	keyedRefusalBrokerToken      = "lone-cr-keyed-broker-token"
	keyedRefusalApproveOnlyToken = "lone-cr-keyed-approve-only-token"
	keyedRefusalDaemonToken      = "lone-cr-keyed-daemon-token"
	keyedRefusalDaemonSession    = legionDaemonSessionPrefix + brokerTestProject
)

type keyedRefusalRig struct {
	*routeTour
	statements        *keyedStatements
	mounted           map[string]apiRoute
	steps             []tourStep
	broker            *brokerCaller
	daemon            *brokerCaller
	approveToken      string
	settingsToken     string
	settingsOnlyToken string
	sequence          atomic.Int64
}

func newKeyedRefusalRig(t *testing.T) *keyedRefusalRig {
	t.Helper()
	statements := &keyedStatements{}
	tour := newRouteTourWith(t, statements)
	tour.served.requestKeyRenewal = pastTheRun
	rig := &keyedRefusalRig{
		routeTour: tour, statements: statements, mounted: map[string]apiRoute{}, steps: tourSteps(),
		broker: newBrokerCaller(t), daemon: newBrokerCaller(t),
		approveToken:      personalTokenOwnedBy(t, tour.database, "alice", model.ScopePerson, model.ScopeApprove, model.ScopeSettings),
		settingsToken:     personalTokenOwnedBy(t, tour.database, "alice", model.ScopePerson, model.ScopeSettings),
		settingsOnlyToken: personalTokenOwnedBy(t, tour.database, "alice", model.ScopeSettings),
	}
	tour.brokerTokens.Says(keyedRefusalBrokerToken, signInApproveAnswer(rig.broker.jkt))
	tour.brokerTokens.Says(keyedRefusalApproveOnlyToken, approveOnlyAnswer(rig.broker.jkt))
	tour.brokerTokens.Says(keyedRefusalDaemonToken, liveDaemonToken(rig.daemon.jkt))
	for _, route := range tour.served.routes() {
		rig.mounted[route.Method+" "+route.Pattern] = route
	}
	if created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": brokerTestProject, "name": "The daemon's project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", brokerTestProject, created.Code, created.Body.String())
	}
	return rig
}

func (rig *keyedRefusalRig) route(t *testing.T, method, pattern string) apiRoute {
	t.Helper()
	route, mounted := rig.mounted[method+" "+pattern]
	if !mounted {
		t.Fatalf("the server mounts no %s %s", method, pattern)
	}
	return route
}

func (rig *keyedRefusalRig) step(t *testing.T, method, pattern, name string) tourRequest {
	t.Helper()
	var fallback *tourStep
	for index, step := range rig.steps {
		if step.Method != method || step.Pattern != pattern {
			continue
		}
		if step.Name == name {
			return step.Setup(t, rig.routeTour)
		}
		if fallback == nil || step.Name == "" {
			fallback = &rig.steps[index]
		}
	}
	if fallback == nil {
		t.Fatalf("the route tour has no step of %s /api/v2%s", method, pattern)
	}
	return fallback.Setup(t, rig.routeTour)
}

func (rig *keyedRefusalRig) key() string {
	return "lone-cr-" + uuid.NewString()
}

func onlyFormOfASessionActor(entry identifierEntry) bool {
	if entry.Field != "actor.id" || entry.Control == nil || entry.Control.Form == "only" || !slices.Contains(entry.Control.Forms, "only") {
		return false
	}
	_, answeredElsewhere := entry.AnsweredBy["only"]
	return !answeredElsewhere
}

func (rig *keyedRefusalRig) freshKeyOnly(t *testing.T, entry identifierEntry, base keyedRefusalBase) {
	t.Helper()
	route := rig.route(t, entry.Method, entry.Pattern)
	refused := rig.prepared(t, entry, entry, base(t, rig, entry), "\r")
	before := rig.quiet(t)
	response, work := rig.sendWatched(t, route, refused, rig.key())
	requireNewRefusal(t, entry.named()+" (only)", response, work, entry.Status, entry.Code, nil)
	assertUnchanged(t, "the refused "+entry.named()+" (only)", before, rig.quiet(t))
}

func (rig *keyedRefusalRig) quiet(t *testing.T) map[string]string {
	t.Helper()
	awaitBackgroundWrites(t, rig.served)
	awaitNoSettlementOwed(t, rig.database)
	awaitLoneCRDeliveriesSettled(t, rig.database)
	tables := databaseFingerprint(t, rig.database)
	delete(tables, "dpop_proofs")
	delete(tables, "session_owners")
	if _, present := tables["agent_tokens"]; present {
		var digest string
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select count(*) || ':' || coalesce(md5(string_agg((to_jsonb(t) - 'last_used_at')::text, ',' order by t.id::text)), '') from agent_tokens t`,
		).Scan(&digest); err != nil {
			t.Fatalf("fingerprint agent_tokens without last_used_at: %v", err)
		}
		tables["agent_tokens"] = digest
	}
	return tables
}

func (rig *keyedRefusalRig) snapshotControl(t *testing.T) {
	before := rig.quiet(t)
	key := rig.key()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path) values ('alice', $1, 'control', 'POST', '/api/v1/issues')
	`, key); err != nil {
		t.Fatalf("insert control request_keys row: %v", err)
	}
	afterKey := rig.quiet(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from request_keys where idempotency_key = $1`, key); err != nil {
		t.Fatalf("clean control request_keys row: %v", err)
	}
	if before["request_keys"] == afterKey["request_keys"] {
		t.Fatalf("quiet snapshot missed an added request_keys row")
	}
	var tokenID, oldName string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text, name from agent_tokens order by id limit 1`).Scan(&tokenID, &oldName); err != nil {
		t.Fatalf("read control agent_tokens row: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update agent_tokens set name = $2 where id = $1::uuid`, tokenID, oldName+"-control"); err != nil {
		t.Fatalf("update control agent_tokens name: %v", err)
	}
	afterToken := rig.quiet(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update agent_tokens set name = $2 where id = $1::uuid`, tokenID, oldName); err != nil {
		t.Fatalf("restore control agent_tokens name: %v", err)
	}
	if before["agent_tokens"] == afterToken["agent_tokens"] {
		t.Fatalf("quiet snapshot missed a non-last_used_at change on agent_tokens")
	}
}

type keyedStatements struct {
	mu   sync.Mutex
	key  string
	sent []string
}

func (r *keyedStatements) watch(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.sent = key, nil
}

func (r *keyedStatements) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.key, r.sent = "", nil
	return sent
}

func (r *keyedStatements) record(sql string, args []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.key == "" {
		return
	}
	if slices.ContainsFunc(args, func(arg any) bool { text, ok := arg.(string); return ok && text == r.key }) {
		r.sent = append(r.sent, sql)
	}
}

func (r *keyedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(data.SQL, data.Args)
	return ctx
}

func (r *keyedStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart sees each statement a batch queues as it is sent, whatever its result.
func (r *keyedStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			r.record(queued.SQL, queued.Arguments)
		}
	}
	return ctx
}

func (r *keyedStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *keyedStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func keyedWork(statement string) string {
	statement = strings.ToLower(strings.Join(strings.Fields(statement), " "))
	if !strings.Contains(statement, "request_key") && !strings.Contains(statement, "message_send_request_keys") {
		return ""
	}
	holds := slices.ContainsFunc([]string{
		"request_key_steps", "message_send_request_keys", "response", "headers", "recovery", "request_digest", "committed_at",
	}, func(name string) bool { return strings.Contains(statement, name) })
	if strings.HasPrefix(statement, "select ") && !holds {
		return ""
	}
	return statement
}

func (rig *keyedRefusalRig) sendWatched(t *testing.T, route apiRoute, request tourRequest, key string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	return rig.serveWatched(rig.request(t, route, request, key), key)
}

func (rig *keyedRefusalRig) serveWatched(sending *http.Request, key string) (*httptest.ResponseRecorder, []string) {
	rig.statements.watch(key)
	response := rig.serve(sending)
	var work []string
	for _, statement := range rig.statements.take() {
		if done := keyedWork(statement); done != "" {
			work = append(work, done)
		}
	}
	return response, work
}

func keyedAnswerOf(response *httptest.ResponseRecorder) errorBody {
	var answer errorBody
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	return answer
}

func requireNewRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, work []string, status int, code string, sides []string) {
	t.Helper()
	if answer := keyedAnswerOf(response); response.Code != status || answer.Code != code {
		t.Errorf("%s answered %d %s, want the refusal %d %s before its key is claimed", what, response.Code, response.Body.String(), status, code)
	}
	if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("%s named its key back (%s %q), which a refusal before the claim does not", what, contracts.IdempotencyKeyHeader, echoed)
	}
	if replayed(response) {
		t.Errorf("%s was answered as a replay", what)
	}
	if len(work) > 0 {
		t.Errorf("%s sent %d statements on its key's tables beside the liveness read:\n\t%s", what, len(work), strings.Join(work, "\n\t"))
	}
	requireNoValue(t, what, response, sides)
}

func requireNoValue(t *testing.T, what string, response *httptest.ResponseRecorder, sides []string) {
	t.Helper()
	texts := []string{response.Body.String()}
	for name, values := range response.Header() {
		texts = append(texts, name+": "+strings.Join(values, ", "))
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, spelling := range []string{"\r", `\r`, `\u000d`, "%0d"} {
			if strings.Contains(lower, spelling) {
				t.Errorf("%s answered %q, which holds %q", what, text, spelling)
			}
		}
		for _, side := range sides {
			if strings.Contains(text, side) {
				t.Errorf("%s answered %q, which holds %q of the value it was sent", what, text, side)
			}
		}
	}
}

func requireRan(t *testing.T, what string, response *httptest.ResponseRecorder, key string, status int) {
	t.Helper()
	if response.Code != status || keyedAnswerOf(response).Code == contracts.IdempotencyKeyReused {
		t.Errorf("%s answered %d %s, want %d: it runs", what, response.Code, response.Body.String(), status)
	}
	if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
		t.Errorf("%s named the key %q back, want %q", what, echoed, key)
	}
	if replayed := response.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
		t.Errorf("%s was answered as a replay (%s %q), want it run", what, contracts.IdempotencyReplayedHeader, replayed)
	}
}

func (rig *keyedRefusalRig) requireStoredUnder(t *testing.T, what string, response *httptest.ResponseRecorder, key string, status int, code string) {
	t.Helper()
	if response.Code != status || keyedAnswerOf(response).Code != code {
		t.Errorf("%s answered %d %s, want %d %s as today", what, response.Code, response.Body.String(), status, code)
	}
	if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
		t.Errorf("%s named the key %q back, want %q: today it is answered under its claimed key", what, echoed, key)
	}
	var stored *int
	if err := rig.database.Pool.QueryRow(t.Context(), `select status from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Errorf("%s left no row under its key (%v), want today's stored %d", what, err, status)
		return
	}
	if stored == nil || *stored != status {
		t.Errorf("%s left its key holding status %v, want today's %d", what, stored, status)
	}
}

func (rig *keyedRefusalRig) requireUnclaimed(t *testing.T, what string, response *httptest.ResponseRecorder, key string, status int, code string) {
	t.Helper()
	if response.Code != status || (code != "" && keyedAnswerOf(response).Code != code) {
		t.Errorf("%s answered %d %s, want %d %s as today", what, response.Code, response.Body.String(), status, code)
	}
	if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("%s named its key %q back, want none: it is answered before the key is claimed", what, echoed)
	}
	if rows := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Errorf("%s left %d rows under its key, want none", what, rows)
	}
}

func (rig *keyedRefusalRig) keyHeld(t *testing.T, key string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce((select to_jsonb(k)::text from request_keys k where idempotency_key = $1), 'no row') || ' | ' ||
		       coalesce((select string_agg(to_jsonb(s)::text, ',' order by s.id) from request_key_steps s where idempotency_key = $1), 'no step')
	`, key).Scan(&held); err != nil {
		t.Fatalf("read what the key %s holds: %v", key, err)
	}
	return held
}

func (rig *keyedRefusalRig) holdDigest(t *testing.T, key string, route apiRoute, request tourRequest) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(t.Context(), `update request_keys set request_digest = $2 where idempotency_key = $1`,
		key, rig.digestOf(t, route, request))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the key %s for another request: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

func (rig *keyedRefusalRig) digestOf(t *testing.T, route apiRoute, request tourRequest) string {
	t.Helper()
	sending := rig.request(t, route, request, "")
	for _, name := range patternWildcards(route.Pattern) {
		sending.SetPathValue(name, request.Path[name])
	}
	return requestDigestOf(t, sending, route.Pattern)
}

func (rig *keyedRefusalRig) freshKeys(t *testing.T, inventory identifierInventory) {
	byID := map[string]identifierEntry{}
	for _, entry := range inventory.Entries {
		byID[entry.ID] = entry
	}
	var unreachable []string
	for _, entry := range inventory.Entries {
		if entry.Class != "refuses" || !entry.Keyed {
			continue
		}
		if entry.Unreachable {
			unreachable = append(unreachable, entry.ID)
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			base, built := keyedRefusalBaseOf(entry)
			if !built {
				t.Fatalf("no request is built for %s, so its refusal is not held to its key's boundary", entry.named())
			}
			rig.freshKey(t, entry, expectedRefusal(t, entry, byID), base)
			if onlyFormOfASessionActor(entry) {
				t.Run("only", func(t *testing.T) { rig.freshKeyOnly(t, entry, base) })
			}
		})
	}
	t.Logf("%d keyed refusals no credential of their branch reaches send no request: %s", len(unreachable), strings.Join(unreachable, ", "))
}

func expectedRefusal(t *testing.T, entry identifierEntry, byID map[string]identifierEntry) identifierEntry {
	t.Helper()
	if id, answered := entry.AnsweredBy[loneCRFormName(entry)]; answered {
		named, held := byID[id]
		if !held || named.Class != "refuses" {
			t.Fatalf("%s is answered by %s, which is no refusal of %s", entry.named(), id, identifierInventoryPath)
		}
		return named
	}
	if entry.Control == nil {
		t.Fatalf("%s has no control and answeredBy names no refusal of its %s form: %q", entry.named(), loneCRFormName(entry), entry.NoControl)
	}
	return entry
}

func (rig *keyedRefusalRig) freshKey(t *testing.T, entry, refusal identifierEntry, base keyedRefusalBase) {
	t.Helper()
	route := rig.route(t, entry.Method, entry.Pattern)
	key := rig.key()
	made := base(t, rig, entry)
	clean := rig.cleanValueOf(entry, made)
	refused := rig.prepared(t, entry, refusal, made, loneCRFormOf(entry, clean))
	before := rig.quiet(t)
	response, work := rig.sendWatched(t, route, refused, key)
	requireNewRefusal(t, entry.named(), response, work, refusal.Status, refusal.Code, sideTokensOf(entry, clean))
	assertUnchanged(t, "the refused "+entry.named(), before, rig.quiet(t))

	made = base(t, rig, entry)
	what := "the clean request of " + entry.named() + " under the refused request's key"
	request := rig.prepared(t, entry, refusal, made, rig.cleanValueOf(entry, made))
	awaitLoneCRDeliveriesSettled(t, rig.database)
	answered := rig.send(t, route, request, key)
	requireRan(t, what, answered, key, entry.Ordinary.Status)
	if code := entry.Ordinary.Code; code != "" && keyedAnswerOf(answered).Code != code {
		t.Errorf("%s answered %s, want the route's own %d %s", what, answered.Body.String(), entry.Ordinary.Status, code)
	}
}

func (rig *keyedRefusalRig) prepared(t *testing.T, entry, refusal identifierEntry, made tourRequest, value string) tourRequest {
	t.Helper()
	request := rig.placed(t, entry, made, value)
	if rig.needsSettings(entry) || entry.Pattern == "/api/v2/projects/{key}" {
		request = rig.controllerSeeded(t, entry, request)
	}
	if refusal.ID != entry.ID && refusal.Field != entry.Field {
		request = placeField(t, refusal, request, value)
	}
	if own, held := keyedRefusalOwners[entry.Method+" "+entry.Pattern]; held && (entry.Row == 1 || entry.Row == 3) {
		own(t, rig, request, value)
	}
	return request
}

func loneCRFormName(entry identifierEntry) string {
	if entry.Control != nil && entry.Control.Form != "" {
		return entry.Control.Form
	}
	return "interior"
}

func loneCRFormOf(entry identifierEntry, clean string) string {
	switch loneCRFormName(entry) {
	case "trailing", "after-ref":
		return clean + "\r"
	case "after-ref-tail":
		return clean + "\rtail"
	case "leading":
		return "\r" + clean
	case "only":
		return "\r"
	}
	middle := len(clean) / 2
	return clean[:middle] + "\r" + clean[middle:]
}

func sideTokensOf(entry identifierEntry, clean string) []string {
	if loneCRFormName(entry) == "only" {
		return nil
	}
	sides := []string{clean}
	if loneCRFormName(entry) == "interior" {
		middle := len(clean) / 2
		sides = []string{clean[:middle], clean[middle:]}
	}
	return slices.DeleteFunc(sides, func(side string) bool { return len(side) < 4 })
}

func issueCreate(project, label string) tourRequest {
	return tourRequest{
		Body: map[string]any{"project": project, "title": "An issue under a held key", "labels": []string{label}},
		As:   tourPerson("alice"),
	}
}

func (rig *keyedRefusalRig) labels() (clean, lone string, sides []string) {
	n := rig.sequence.Add(1)
	side, other := fmt.Sprintf("Keyed%06d", n), fmt.Sprintf("Label%06d", n)
	return side + " " + other, side + "\r" + other, []string{side, other}
}

func (rig *keyedRefusalRig) keyStates(t *testing.T) {
	create := rig.route(t, http.MethodPost, "/api/v1/issues")
	alice := tourPerson("alice")

	t.Run("no header", func(t *testing.T) {
		_, lone, sides := rig.labels()
		request := issueCreate(rig.project(t), lone)
		before := rig.quiet(t)
		response := rig.send(t, create, request, "")
		requireNewRefusal(t, "a lone CR in labels sent with no key", response, nil, http.StatusBadRequest, "LABELS_INPUT", sides)
		assertUnchanged(t, "a lone CR in labels sent with no key", before, rig.quiet(t))
	})

	t.Run("a malformed header", func(t *testing.T) {
		_, lone, sides := rig.labels()
		request := issueCreate(rig.project(t), lone)
		before := rig.quiet(t)
		response, work := rig.sendWatched(t, create, request, "not a key")
		requireNewRefusal(t, "a lone CR in labels under a malformed key", response, work, http.StatusBadRequest, contracts.IdempotencyKeyInvalid, sides)
		assertUnchanged(t, "a lone CR in labels under a malformed key", before, rig.quiet(t))
	})

	t.Run("not held", func(t *testing.T) {
		clean, lone, sides := rig.labels()
		project := rig.project(t)
		key := rig.key()
		before := rig.quiet(t)
		response, work := rig.sendWatched(t, create, issueCreate(project, lone), key)
		requireNewRefusal(t, "a lone CR in labels under a fresh key", response, work, http.StatusBadRequest, "LABELS_INPUT", sides)
		assertUnchanged(t, "a lone CR in labels under a fresh key", before, rig.quiet(t))
		requireRan(t, "the clean create under the refused request's key", rig.send(t, create, issueCreate(project, clean), key), key, http.StatusCreated)
	})

	held := []struct {
		name    string
		route   apiRoute
		request func(fixture, value string) tourRequest
		fixture func(t *testing.T) string
		code    string
	}{
		{
			name: "a create's answer", route: create, code: "LABELS_INPUT",
			fixture: func(t *testing.T) string { return rig.project(t) },
			request: issueCreate,
		},
		{
			name: "an upload's answer", route: rig.route(t, http.MethodPost, "/api/v1/issues/{key}/artifacts"), code: "INVALID_ARTIFACT",
			fixture: func(t *testing.T) string { return rig.issue(t).Key },
			request: func(issue, name string) tourRequest {
				return tourRequest{Path: map[string]string{"key": issue}, Body: map[string]any{"name": name + ".md", "content": "# Notes\n\nWhat the upload holds.\n"}, As: alice}
			},
		},
	}
	for _, row := range held {
		t.Run("held and finished by the warning build: "+row.name, func(t *testing.T) {
			clean, lone, sides := rig.labels()
			fixture := row.fixture(t)
			key := rig.key()
			requireRan(t, "the first request under the key", rig.send(t, row.route, row.request(fixture, clean), key), key, http.StatusCreated)
			repeat := row.request(fixture, lone)
			rig.holdDigest(t, key, row.route, repeat)
			was := rig.keyHeld(t, key)
			before := rig.quiet(t)
			response, work := rig.sendWatched(t, row.route, repeat, key)
			requireNewRefusal(t, "a repeat of the warning build's accepted request", response, work, http.StatusBadRequest, row.code, sides)
			if now := rig.keyHeld(t, key); now != was {
				t.Errorf("the repeat changed the held key from %s to %s", was, now)
			}
			assertUnchanged(t, "a repeat of the warning build's accepted request", before, rig.quiet(t))
		})
	}

	t.Run("held in flight", func(t *testing.T) {
		_, lone, _ := rig.labels()
		request := issueCreate(rig.project(t), lone)
		key := rig.key()
		seedExec(t, rig.database, "a key a first request still holds", `
			insert into request_keys (login, idempotency_key, request_digest, method, path) values ('alice', $1, $2, 'POST', '/api/v1/issues')
		`, key, rig.digestOf(t, create, request))
		var found atomic.Int32
		rig.served.repeatFoundInFlight = func() { found.Add(1) }
		testcleanup.Add(t, func() { rig.served.repeatFoundInFlight = nil })
		was := rig.keyHeld(t, key)
		before := rig.quiet(t)
		response := rig.send(t, create, request, key)
		if keyedAnswerOf(response).Code != contracts.IdempotencyKeyInFlight || response.Code != http.StatusConflict ||
			response.Header().Get("Retry-After") != "1" {
			t.Errorf("a repeat while its first request runs answered %d %s (Retry-After %q), want 409 %s with Retry-After 1",
				response.Code, response.Body.String(), response.Header().Get("Retry-After"), contracts.IdempotencyKeyInFlight)
		}
		if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
			t.Errorf("a repeat while its first request runs named the key %q back, want %q", echoed, key)
		}
		if found.Load() != 1 {
			t.Errorf("the key layer found the key in flight before the body %d times, want once", found.Load())
		}
		if now := rig.keyHeld(t, key); now != was {
			t.Errorf("the repeat changed the held key from %s to %s", was, now)
		}
		assertUnchanged(t, "a repeat while its first request runs", before, rig.quiet(t))
	})

	t.Run("the run withinGoingRun refused", func(t *testing.T) {
		clean, lone, _ := rig.labels()
		project := rig.project(t)
		inRun := func(label string) tourRequest {
			request := issueCreate(project, label)
			request.Header = http.Header{contracts.GoingRunHeader: {uuid.NewString()}}
			return request
		}
		t.Run("a key that holds nothing", func(t *testing.T) {
			key := rig.key()
			before := rig.quiet(t)
			response := rig.send(t, create, inRun(lone), key)
			rig.requireUnclaimed(t, "a refused run's lone-CR request", response, key, http.StatusNotFound, apicode.GoingRequestNotFound.V1Name())
			assertUnchanged(t, "a refused run's lone-CR request", before, rig.quiet(t))
		})
		t.Run("a key that holds an answer", func(t *testing.T) {
			key := rig.key()
			first := rig.send(t, create, issueCreate(project, clean), key)
			requireRan(t, "the first request under the key", first, key, http.StatusCreated)
			repeat := inRun(lone)
			rig.holdDigest(t, key, create, repeat)
			was := rig.keyHeld(t, key)
			before := rig.quiet(t)
			response := rig.send(t, create, repeat, key)
			if response.Code != http.StatusCreated || !replayed(response) || response.Body.String() != first.Body.String() ||
				response.Header().Get(contracts.IdempotencyKeyHeader) != key {
				t.Errorf("a refused run's repeat answered %d %s (replayed %t), want the first answer replayed under its key",
					response.Code, response.Body.String(), replayed(response))
			}
			if now := rig.keyHeld(t, key); now != was {
				t.Errorf("the repeat changed the held key from %s to %s", was, now)
			}
			assertUnchanged(t, "a refused run's repeat", before, rig.quiet(t))
		})
	})

	t.Run("held by an abandoned status change", func(t *testing.T) { rig.abandonedStatusChange(t) })

	t.Run("a clean request whose key holds a lone-CR path", func(t *testing.T) {
		follow := rig.route(t, http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}")
		ask := rig.ask(t, rig.issue(t))
		n := rig.sequence.Add(1)
		side, other := fmt.Sprintf("held%06d", n), fmt.Sprintf("path%06d", n)
		key := rig.key()
		ok := http.StatusOK
		holdRequestKey(t, rig.database, heldKey{
			login: "alice", key: key, pattern: follow.Pattern, status: &ok,
			request: jsonRequest(t, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+url.PathEscape(side+"\r"+other), nil,
				map[string]string{"id": ask, "session_id": side + "\r" + other}),
		})
		was := rig.keyHeld(t, key)
		response := rig.send(t, follow, tourRequest{Path: map[string]string{"id": ask, "session_id": side + other}, As: alice}, key)
		if response.Code != http.StatusUnprocessableEntity || keyedAnswerOf(response).Code != contracts.IdempotencyKeyReused {
			t.Errorf("a clean request under a key held for another path answered %d %s, want 422 %s",
				response.Code, response.Body.String(), contracts.IdempotencyKeyReused)
		}
		if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != key {
			t.Errorf("the refusal named the key %q back, want %q", echoed, key)
		}
		requireNoValue(t, "the refusal of a key held for a lone-CR path", response, []string{side, other})
		if now := rig.keyHeld(t, key); now != was {
			t.Errorf("the refusal changed the held key from %s to %s", was, now)
		}
	})
}

func (rig *keyedRefusalRig) child(t *testing.T, parent tourIssue, title string) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rig.projectOf(t, parent), "parent": parent.Key, "title": title,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create a child of %s: %d %s", parent.Key, response.Code, response.Body.String())
	}
	awaitSettled(t, rig.database, decodeBody[tourIssue](t, response).Document)
}

func (rig *keyedRefusalRig) abandonedStatusChange(t *testing.T) {
	change := rig.route(t, http.MethodPost, "/api/v1/issues/{key}/status-change")
	named := rig.issue(t)
	rig.child(t, named, "Wire the retry worker into the payment queue")
	rig.child(t, named, "Draft the glossary for the onboarding guide")
	write := func(session string) tourRequest {
		return tourRequest{
			Path: map[string]string{"key": named.Key},
			Body: map[string]any{"status": "in_progress", "include_children": true, "actor": sessionActorOf(session)},
			As:   tourBearer("agent-token"),
		}
	}
	n := rig.sequence.Add(1)
	side, other := fmt.Sprintf("step%06d", n), fmt.Sprintf("held%06d", n)
	key := rig.key()

	stopped := make(chan struct{})
	release, releaseHeld := heldUntilReleased(t)
	var once sync.Once
	rig.served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step != 0 {
			return
		}
		stops := false
		once.Do(func() { stops = true })
		if stops {
			close(stopped)
			<-release
		}
	}
	testcleanup.Add(t, func() { rig.served.statusChangeAfterStep = nil })
	answered := make(chan *httptest.ResponseRecorder, 1)
	sending := rig.request(t, change, write(side+other), key)
	go func() { answered <- rig.serve(sending) }()
	select {
	case <-stopped:
	case response := <-answered:
		t.Fatalf("the status change answered %d %s before its first step committed", response.Code, response.Body.String())
	case <-testwait.Context(t).Done():
		t.Fatal("the status change had not committed its first step by the test's deadline")
	}
	defer func() {
		releaseHeld()
		testwait.Receive(t, "the stopped status change to answer once it went on", answered)
	}()
	if tag, err := rig.database.Pool.Exec(t.Context(), `
		update request_keys set leased_at = now() - interval '2 hours' where idempotency_key = $1 and status is null
	`, key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lapse the lease of %s: %v (%d rows)", key, err, tag.RowsAffected())
	}
	lone := write(side + "\r" + other)
	rig.holdDigest(t, key, change, lone)
	issues := func() string {
		var stood string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select string_agg(key || ' ' || status || ' ' || last_seq, ', ' order by key) from issues where key = $1 or parent_key = $1
		`, named.Key).Scan(&stood); err != nil {
			t.Fatalf("read the issues of the status change: %v", err)
		}
		return stood
	}
	was, before := rig.keyHeld(t, key), issues()
	response, work := rig.sendWatched(t, change, lone, key)
	requireNewRefusal(t, "a lone-CR repeat of an abandoned status change", response, work, http.StatusBadRequest, "ACTOR_KIND", []string{side, other})
	if now := rig.keyHeld(t, key); now != was {
		t.Errorf("the repeat changed the held key and its recovery point from %s to %s", was, now)
	}
	if after := issues(); after != before {
		t.Errorf("the repeat moved the status change's issues from %s to %s: it ran a step the point does not hold", before, after)
	}
}

type keyedPart struct {
	name, filename, content string
	file                    bool
}

func keyedMultipart(t *testing.T, parts ...keyedPart) (string, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		header := textproto.MIMEHeader{}
		disposition := fmt.Sprintf(`form-data; name=%q`, part.name)
		if part.file {
			disposition += fmt.Sprintf(`; filename=%q`, part.filename)
			header.Set("Content-Type", "text/plain")
		}
		header.Set("Content-Disposition", disposition)
		written, err := writer.CreatePart(header)
		if err != nil {
			t.Fatalf("write a part: %v", err)
		}
		if _, err := written.Write([]byte(part.content)); err != nil {
			t.Fatalf("write a part: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the multipart body: %v", err)
	}
	return writer.FormDataContentType(), body.Bytes()
}

func (rig *keyedRefusalRig) raw(t *testing.T, method, target, contentType string, body []byte, as tourCaller, key string) *http.Request {
	t.Helper()
	sending := httptest.NewRequest(method, target, bytes.NewReader(body))
	sending.Header.Set("Content-Type", contentType)
	if as.Login != "" {
		sending.Header.Set("X-Dispatch-User", as.Login)
	}
	if as.Token != "" {
		sending.Header.Set("Authorization", "Bearer "+as.Token)
	}
	if key != "" {
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return sending
}

func (rig *keyedRefusalRig) parsers(t *testing.T) {
	alice := tourPerson("alice")
	const issues = "/api/v1/issues"
	refused := func(t *testing.T, what string, body func(project, label string) string) {
		t.Helper()
		_, _, sides := rig.labels()
		key := rig.key()
		sent := rig.raw(t, http.MethodPost, issues, "application/json", []byte(body(rig.project(t), sides[0]+`\r`+sides[1])), alice, key)
		before := rig.quiet(t)
		response, work := rig.serveWatched(sent, key)
		requireNewRefusal(t, what, response, work, http.StatusBadRequest, "LABELS_INPUT", sides)
		assertUnchanged(t, what, before, rig.quiet(t))
	}
	ran := func(t *testing.T, what, body string) {
		t.Helper()
		key := rig.key()
		requireRan(t, what, rig.serve(rig.raw(t, http.MethodPost, issues, "application/json", []byte(body), alice, key)), key, http.StatusCreated)
	}
	escaped := func(cr string) func(project, label string) string {
		return func(project, label string) string {
			return fmt.Sprintf(`{"project":%q,"title":"An escaped CR","labels":["%s"]}`, project, strings.Replace(label, `\r`, cr, 1))
		}
	}
	t.Run("a member named in another case", func(t *testing.T) {
		refused(t, "labels named Labels", func(project, label string) string {
			return fmt.Sprintf(`{"project":%q,"title":"A member in another case","Labels":["%s"]}`, project, label)
		})
	})
	t.Run("a member given twice, the lone CR last", func(t *testing.T) {
		refused(t, "labels given twice, the lone CR last", func(project, label string) string {
			return fmt.Sprintf(`{"project":%q,"title":"A member given twice","labels":["Plain label"],"labels":["%s"]}`, project, label)
		})
	})
	t.Run("a member given twice, the clean value last", func(t *testing.T) {
		ran(t, "labels given twice, the clean value last",
			fmt.Sprintf(`{"project":%q,"title":"A member given twice","labels":["Lone\rlabel"],"labels":["Plain label"]}`, rig.project(t)))
	})
	t.Run(`an escaped \u000d`, func(t *testing.T) { refused(t, `labels holding \u000d`, escaped(`\u000d`)) })
	t.Run(`an escaped \u000D`, func(t *testing.T) { refused(t, `labels holding \u000D`, escaped(`\u000D`)) })
	t.Run("a first value followed by a stray closing bracket", func(t *testing.T) {
		refused(t, "labels in a first value followed by ]", func(project, label string) string {
			return fmt.Sprintf(`{"project":%q,"title":"A stray bracket","labels":["%s"]}]`, project, label)
		})
		ran(t, "a clean first value followed by ]",
			fmt.Sprintf(`{"project":%q,"title":"A stray bracket","labels":["Plain label"]}]`, rig.project(t)))
	})

	malformed := []struct {
		name    string
		target  func(t *testing.T) string
		body    func(project string) string
		claimed bool
	}{
		{"malformed JSON at /api/v1", func(*testing.T) string { return issues }, func(project string) string {
			return fmt.Sprintf(`{"project":%q,"title":"Malformed","labels":["Lone\rlabel"]`, project)
		}, true},
		{"malformed JSON at /api/v2", func(*testing.T) string { return "/api/v2/issues" }, func(project string) string {
			return fmt.Sprintf(`{"project":%q,"title":"Malformed","labels":["Lone\rlabel"]`, project)
		}, false},
		{"malformed JSON of a /api/v2 upload", func(t *testing.T) string { return "/api/v2/issues/" + rig.issue(t).Key + "/artifacts" }, func(string) string {
			return `{"name":"Lone\rnotes.md","content":"# Notes\n"`
		}, true},
		{"a member of the wrong type at /api/v1", func(*testing.T) string { return issues }, func(project string) string {
			return fmt.Sprintf(`{"project":%q,"title":"Wrong type","labels":"Lone\rlabel"}`, project)
		}, true},
		{"a member of the wrong type at /api/v2", func(*testing.T) string { return "/api/v2/issues" }, func(project string) string {
			return fmt.Sprintf(`{"project":%q,"title":"Wrong type","labels":"Lone\rlabel"}`, project)
		}, false},
		{"no body at /api/v1", func(*testing.T) string { return issues }, func(string) string { return "" }, true},
		{"no body at /api/v2", func(*testing.T) string { return "/api/v2/issues" }, func(string) string { return "" }, false},
	}
	for _, row := range malformed {
		t.Run(row.name, func(t *testing.T) {
			key := rig.key()
			response := rig.serve(rig.raw(t, http.MethodPost, row.target(t), "application/json", []byte(row.body(rig.project(t))), alice, key))
			if row.claimed {
				rig.requireStoredUnder(t, row.name, response, key, http.StatusBadRequest, "INVALID_JSON")
				return
			}
			rig.requireUnclaimed(t, row.name, response, key, http.StatusBadRequest, "INVALID_JSON")
		})
	}

	t.Run("an arm the union does not declare", func(t *testing.T) {
		ask := rig.ask(t, rig.issue(t))
		key := rig.key()
		body := `{"state":"bogus","actor":{"kind":"session","id":"Lone\rsession"}}`
		response := rig.serve(rig.raw(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", "application/json", []byte(body), tourBearer("agent-token"), key))
		rig.requireUnclaimed(t, "an undeclared state", response, key, http.StatusBadRequest, "STATE_INVALID")
	})

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		t.Run("a /api/v1 "+method+" takes no key", func(t *testing.T) {
			ask := rig.ask(t, rig.issue(t))
			n := rig.sequence.Add(1)
			side, other := fmt.Sprintf("follow%06d", n), fmt.Sprintf("er%06d", n)
			follow := rig.route(t, method, "/api/v1/asks/{id}/followers/{session_id}")
			for _, key := range []string{rig.key(), "not a key"} {
				request := tourRequest{Path: map[string]string{"id": ask, "session_id": side + "\r" + other}, As: alice}
				if own, held := keyedRefusalOwners[method+" /api/v1/asks/{id}/followers/{session_id}"]; held {
					own(t, rig, request, side+"\r"+other)
				}
				before := rig.quiet(t)
				response, work := rig.sendWatched(t, follow, request, key)
				requireNewRefusal(t, "a /api/v1 "+method+" of a lone-CR follower under "+strconv.Quote(key), response, work,
					http.StatusBadRequest, "FOLLOWER_INPUT", []string{side, other})
				assertUnchanged(t, "a /api/v1 "+method+" of a lone-CR follower", before, rig.quiet(t))
			}
		})
	}
}

func (rig *keyedRefusalRig) multiparts(t *testing.T) {
	alice := tourPerson("alice")
	file := keyedPart{name: "file", filename: "keyed-notes.txt", content: "A file the upload holds.\n", file: true}
	refused := func(t *testing.T, what, target string, as tourCaller, code string, sides []string, parts ...keyedPart) {
		t.Helper()
		key := rig.key()
		contentType, body := keyedMultipart(t, parts...)
		sent := rig.raw(t, http.MethodPost, target, contentType, body, as, key)
		before := rig.quiet(t)
		response, work := rig.serveWatched(sent, key)
		requireNewRefusal(t, what, response, work, http.StatusBadRequest, code, sides)
		assertUnchanged(t, what, before, rig.quiet(t))
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+": a clean file part named name before a lone-CR name", func(t *testing.T) {
			_, lone, sides := rig.labels()
			refused(t, "a lone-CR name after a file part named name", prefix+"/issues/"+rig.issue(t).Key+"/artifacts", alice, "INVALID_ARTIFACT", sides,
				keyedPart{name: "name", filename: "clean-name.txt", content: "Clean name", file: true},
				keyedPart{name: "name", content: lone + ".txt"}, file)
		})
		t.Run(prefix+": a part with an empty filename is a form value", func(t *testing.T) {
			_, lone, sides := rig.labels()
			refused(t, "a lone-CR name in a part with an empty filename", prefix+"/issues/"+rig.issue(t).Key+"/artifacts", alice, "INVALID_ARTIFACT", sides,
				keyedPart{name: "name", content: lone + ".txt", file: true}, file)
		})
	}
	owners := map[string]func(t *testing.T) string{
		"issues":   func(t *testing.T) string { return "/api/v1/issues/" + rig.issue(t).Key + "/artifacts" },
		"projects": func(t *testing.T) string { return "/api/v1/projects/" + rig.project(t) + "/artifacts" },
		"agents": func(*testing.T) string {
			return fmt.Sprintf("/api/v1/agents/session-keyed-files-%d/artifacts", rig.sequence.Add(1))
		},
	}
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		t.Run("/api/v1 "+owner+": a lone-CR query actor before a clean actor part", func(t *testing.T) {
			_, _, sides := rig.labels()
			query := url.Values{"actor": {actorText(t, sides[0]+"\r"+sides[1])}}
			refused(t, "a lone-CR query actor", owners[owner](t)+"?"+query.Encode(), tourBearer("agent-token"), "ACTOR_KIND", sides,
				keyedPart{name: "actor", content: actorText(t, tourSession)}, keyedPart{name: "name", content: "keyed-notes.txt"}, file)
		})
		t.Run("/api/v1 "+owner+": an empty query actor before a lone-CR actor part", func(t *testing.T) {
			_, lone, _ := rig.labels()
			key := rig.key()
			contentType, body := keyedMultipart(t, keyedPart{name: "actor", content: actorText(t, lone)}, keyedPart{name: "name", content: "keyed-notes.txt"}, file)
			response := rig.serve(rig.raw(t, http.MethodPost, owners[owner](t)+"?actor=", contentType, body, tourBearer("agent-token"), key))
			rig.requireStoredUnder(t, "an empty query actor, which the form reader reads first", response, key, http.StatusBadRequest, "ACTOR_KIND")
		})
	}
	t.Run("/api/v2: a name given twice", func(t *testing.T) {
		clean, lone, _ := rig.labels()
		key := rig.key()
		contentType, body := keyedMultipart(t, keyedPart{name: "name", content: lone + ".txt"}, keyedPart{name: "name", content: clean + ".txt"}, file)
		response := rig.serve(rig.raw(t, http.MethodPost, "/api/v2/issues/"+rig.issue(t).Key+"/artifacts", contentType, body, alice, key))
		rig.requireStoredUnder(t, "a /api/v2 upload naming its name twice", response, key, http.StatusBadRequest, "INVALID_BODY")
	})
}

func (rig *keyedRefusalRig) bodyLimits(t *testing.T) {
	spool := t.TempDir()
	t.Setenv("TMPDIR", spool)
	requireNoSpool := func(t *testing.T, what string) {
		t.Helper()
		left, err := os.ReadDir(spool)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 0 {
			names := make([]string, 0, len(left))
			for _, entry := range left {
				names = append(names, entry.Name())
			}
			t.Errorf("%s left %v in its temporary directory", what, names)
		}
	}
	alice := tourPerson("alice")
	create := rig.route(t, http.MethodPost, "/api/v1/issues")
	for _, declared := range []bool{true, false} {
		t.Run(fmt.Sprintf("a body past the limit, its length declared %t", declared), func(t *testing.T) {
			_, lone, _ := rig.labels()
			body, err := json.Marshal(map[string]any{
				"project": rig.project(t), "title": "Past the limit", "labels": []string{lone},
				"padding": strings.Repeat("p", int(create.BodyLimit.Bytes)),
			})
			if err != nil {
				t.Fatal(err)
			}
			key := rig.key()
			sending := rig.raw(t, http.MethodPost, create.Pattern, "application/json", body, alice, key)
			if !declared {
				sending.ContentLength = -1
			}
			before := rig.quiet(t)
			response := rig.serve(sending)
			rig.requireUnclaimed(t, "a lone-CR body past the limit", response, key, http.StatusRequestEntityTooLarge, "")
			assertUnchanged(t, "a lone-CR body past the limit", before, rig.quiet(t))
			requireNoSpool(t, "a lone-CR body past the limit")
		})
	}
	t.Run("a lone-CR upload that spills", func(t *testing.T) {
		clean, lone, sides := rig.labels()
		target := "/api/v1/issues/" + rig.issue(t).Key + "/artifacts"
		large := keyedPart{name: "file", filename: "keyed-large.txt", content: strings.Repeat("A line the upload holds.\n", 2<<20/25+1), file: true}
		key := rig.key()
		contentType, body := keyedMultipart(t, keyedPart{name: "name", content: lone + ".txt"}, large)
		sent := rig.raw(t, http.MethodPost, target, contentType, body, alice, key)
		before := rig.quiet(t)
		response, work := rig.serveWatched(sent, key)
		requireNewRefusal(t, "a lone-CR upload that spills", response, work, http.StatusBadRequest, "INVALID_ARTIFACT", sides)
		assertUnchanged(t, "a lone-CR upload that spills", before, rig.quiet(t))
		requireNoSpool(t, "a lone-CR upload that spills")
		contentType, body = keyedMultipart(t, keyedPart{name: "name", content: clean + ".txt"}, large)
		requireRan(t, "its clean twin under the same key", rig.serve(rig.raw(t, http.MethodPost, target, contentType, body, alice, key)), key, http.StatusCreated)
		rig.quiet(t)
		requireNoSpool(t, "the clean twin of a lone-CR upload that spills")
	})
}
