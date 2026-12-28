package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const agentMarkReplayReader = "mark-replay@example.com"
const agentMarkReplaySession = "retained-mark-session"
const agentMarkReplayPath = "/api/v2/me/marks/agent/" + agentMarkReplaySession

type agentMarkReplayRig struct {
	handler             http.Handler
	database            *store.Store
	deps                Deps
	root, middle, reply string
}

// hideAProject makes a project private to alice. A keyed mark keeps evidence of what it counted only while a row can be
// hidden from its caller.
func hideAProject(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "a project hidden from some readers", `insert into projects (key, name, default_assignee, visibility, owner)
		values ('HIDE', 'Hidden', 'alice', 'private', 'alice')`)
}

func newAgentMarkReplayRig(t *testing.T) agentMarkReplayRig {
	t.Helper()
	rig := newPublicAgentMarkRig(t)
	hideAProject(t, rig.database)
	return rig
}

func newPublicAgentMarkRig(t *testing.T) agentMarkReplayRig {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedMember(t, database, deps, agentMarkReplayReader, "full", "")
	seedStoredSessions(t, database, agentMarkReplaySession)
	rig := agentMarkReplayRig{handler: handler, database: database, deps: deps, root: uuid.NewString(), middle: uuid.NewString(), reply: uuid.NewString()}
	seedExec(t, database, "the original direct reply path", `
		insert into messages (id, target, author, body, created_at) values
		($1, $2, jsonb_build_object('kind', 'user', 'id', $3::text), 'root', '2026-01-01T10:00:00Z')
	`, rig.root, "session:"+agentMarkReplaySession, agentMarkReplayReader)
	seedExec(t, database, "the original intermediate", `insert into messages (id, target, author, body, in_reply_to, created_at)
		values ($1, $3, jsonb_build_object('kind', 'user', 'id', $4::text), 'middle', $2, '2026-01-01T10:01:00Z')`,
		rig.middle, rig.root, "person:"+agentMarkReplayReader, agentMarkReplayReader)
	seedExec(t, database, "the original counted reply", `insert into messages (id, target, author, body, in_reply_to, created_at)
		values ($1, $3, jsonb_build_object('kind', 'session', 'id', $4::text), 'reply', $2, '2026-01-01T10:02:00Z')`,
		rig.reply, rig.middle, "person:"+agentMarkReplayReader, agentMarkReplaySession)
	return rig
}

func (rig agentMarkReplayRig) send(t *testing.T, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, rig.handler, http.MethodPatch, agentMarkReplayPath, body, agentMarkReplayReader, key)
}

// writtenInHide gives a message the private project that its author wrote it in. The reader sees it for as long as
// allowHide lets them see that project.
func (rig agentMarkReplayRig) writtenInHide(t *testing.T, id string) {
	t.Helper()
	seedExec(t, rig.database, "a message written in the private project",
		`update messages set author = author || '{"project":"HIDE"}' where id = $1`, id)
	rig.allowHide(t, true)
}

func (rig agentMarkReplayRig) allowHide(t *testing.T, allowed bool) {
	t.Helper()
	change := access.RemovePrincipal
	if allowed {
		change = access.AddPrincipal
	}
	accessWrite(t, rig.database, "change whether the reader may see the private project", func(tx pgx.Tx) error {
		_, _, err := change(t.Context(), tx, rig.deps.Events, "HIDE", access.PrincipalPerson, agentMarkReplayReader,
			model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func agentMarkReplayValue(t *testing.T, answer *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	value := decodeBody[map[string]any](t, answer)
	delete(value, "write_recipients")
	return value
}

func requireAgentMarkReplay(t *testing.T, first, again *httptest.ResponseRecorder) {
	t.Helper()
	requireTaken(t, "replay the original observation", again, http.StatusOK)
	if !replayed(again) || !reflect.DeepEqual(agentMarkReplayValue(t, first), agentMarkReplayValue(t, again)) {
		t.Fatalf("retained observation changed: first=%s again=%s", first.Body, again.Body)
	}
	if strings.Contains(again.Body.String(), "dependencies") || strings.Contains(again.Body.String(), "agent_mark_version") {
		t.Fatalf("private replay evidence escaped: %s", again.Body)
	}
}

func agentMarkStoredRecord(t *testing.T, rig agentMarkReplayRig, key string) string {
	t.Helper()
	var record string
	if err := rig.database.Pool.QueryRow(t.Context(), `select row_to_json(k)::text from request_keys k where login=$1 and idempotency_key=$2`, agentMarkReplayReader, key).Scan(&record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestAgentMarkReplayRetainsOriginalCountAndMarks(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "original-observation", body)
	requireTaken(t, "capture the original observation", first, http.StatusOK)
	if got := agentMarkReplayValue(t, first)["unread_replies"]; got != float64(1) {
		t.Fatalf("first unread count = %v, want one original reply: %s", got, first.Body)
	}
	seedExec(t, rig.database, "a later readable reply", `insert into messages (target, author, body, in_reply_to, created_at)
		values ($1, jsonb_build_object('kind','session','id',$2::text), 'later', $3, '2026-01-01T10:03:00Z')`,
		"person:"+agentMarkReplayReader, agentMarkReplaySession, rig.root)
	later := dispatchRequest(t, rig.handler, http.MethodPatch, agentMarkReplayPath, map[string]any{
		"pinned": false, "cleared_before": "2026-01-01T11:00:00Z", "read_through": "2026-01-01T11:00:00Z",
	}, agentMarkReplayReader)
	requireTaken(t, "change later personal marks", later, http.StatusOK)
	if got := agentMarkReplayValue(t, later)["unread_replies"]; got != float64(0) {
		t.Fatalf("later unread count = %v, want zero", got)
	}
	before := agentMarkStoredRecord(t, rig, "original-observation")
	agents := countRows(t, rig.database, `select count(*) from agent_sessions`)
	requireAgentMarkReplay(t, first, rig.send(t, "original-observation", body))
	if after := agentMarkStoredRecord(t, rig, "original-observation"); after != before {
		t.Fatal("replay rewrote the retained key")
	}
	if got := countRows(t, rig.database, `select count(*) from agent_sessions`); got != agents {
		t.Fatalf("mark replay changed the number of session identities from %d to %d", agents, got)
	}
}

func TestAgentMarkReplayRequiresEveryOriginalDependency(t *testing.T) {
	for _, dependency := range []string{"root", "intermediate", "leaf"} {
		t.Run(dependency, func(t *testing.T) {
			t.Parallel()
			rig := newAgentMarkReplayRig(t)
			body := map[string]any{"pinned": true}
			id := map[string]string{"root": rig.root, "intermediate": rig.middle, "leaf": rig.reply}[dependency]
			rig.writtenInHide(t, id)
			first := rig.send(t, "dependency-grant", body)
			requireTaken(t, "capture the original dependencies", first, http.StatusOK)
			rig.allowHide(t, false)
			before := agentMarkStoredRecord(t, rig, "dependency-grant")
			denied := rig.send(t, "dependency-grant", body)
			requireTaken(t, "withdraw the whole retained answer", denied, http.StatusNotFound)
			if strings.Contains(denied.Body.String(), id) || strings.Contains(denied.Body.String(), "unread_replies") || replayed(denied) {
				t.Fatalf("withdrawal exposed retained content: %s %v", denied.Body, denied.Header())
			}
			if after := agentMarkStoredRecord(t, rig, "dependency-grant"); after != before {
				t.Fatal("withdrawal changed the retained key or answer")
			}
			rig.allowHide(t, true)
			requireAgentMarkReplay(t, first, rig.send(t, "dependency-grant", body))
		})
	}
}

func TestAgentMarkReplayRejectsSameCountReplacement(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	rig.writtenInHide(t, rig.reply)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "same-sized-replacement", body)
	requireTaken(t, "capture before replacement", first, http.StatusOK)
	rig.allowHide(t, false)
	seedExec(t, rig.database, "add the same number of replacement inputs", `insert into messages (target, author, body, in_reply_to, created_at)
		values ($1, jsonb_build_object('kind','session','id',$2::text), 'replacement', $3, '2026-01-01T10:04:00Z')`,
		"person:"+agentMarkReplayReader, agentMarkReplaySession, rig.root)
	fresh := dispatchRequest(t, rig.handler, http.MethodGet, agentMarkReplayPath, nil, agentMarkReplayReader)
	requireTaken(t, "read the equally sized replacement set", fresh, http.StatusOK)
	if got := agentMarkReplayValue(t, fresh)["unread_replies"]; got != float64(1) {
		t.Fatalf("replacement fixture counted %v, want one", got)
	}
	requireTaken(t, "refuse substitution of a different counted input", rig.send(t, "same-sized-replacement", body), http.StatusNotFound)
	rig.allowHide(t, true)
	requireAgentMarkReplay(t, first, rig.send(t, "same-sized-replacement", body))
}

func TestAgentMarkReplayKeepsSoftDeletedCountedInputs(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "soft-delete", body)
	requireTaken(t, "capture before soft deletion", first, http.StatusOK)
	seedExec(t, rig.database, "soft-delete a counted reply", `update messages set body='', deleted_at=now() where id=$1`, rig.reply)
	requireAgentMarkReplay(t, first, rig.send(t, "soft-delete", body))
}

func TestAgentMarkReplayRejectsDamagedEvidenceWithoutRewritingKey(t *testing.T) {
	for name, expression := range map[string]string{
		"omitted":              `null`,
		"missing-units":        `recovery #- '{observation,units}'`,
		"missing-dependencies": `recovery #- '{observation,dependencies}'`,
		"extra-arm":            `recovery || '{"message_id":"10000000-0000-4000-8000-000000000001"}'::jsonb`,
		"cross-attempt":        `jsonb_set(recovery, '{attempt}', '99')`,
		"wrong-count":          `jsonb_set(recovery, '{observation,mark,unread_replies}', '9')`,
		"empty-path":           `jsonb_set(recovery, '{observation,units,0,path}', '[]')`,
		"extra-dependency":     `jsonb_set(recovery, '{observation,dependencies}', (recovery #> '{observation,dependencies}') || jsonb_build_array(recovery #> '{observation,dependencies,0}'))`,
		"missing-version":      `recovery - 'agent_mark_version'`,
		"null-version":         `jsonb_set(recovery, '{agent_mark_version}', 'null')`,
		"extra-mark-member":    `jsonb_set(recovery, '{observation,mark,pinned_items}', '[]')`,
		"wrong-path":           `jsonb_set(recovery, '{path}', '"/api/v2/me/marks/agent/other"')`,
		"wrong-key":            `jsonb_set(recovery, '{key}', '"another-key"')`,
		"wrong-digest":         `jsonb_set(recovery, '{digest}', '"another-digest"')`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAgentMarkReplayRig(t)
			body := map[string]any{"pinned": true}
			first := rig.send(t, "damaged-evidence", body)
			requireTaken(t, "capture intact evidence", first, http.StatusOK)
			seedExec(t, rig.database, "damage private evidence", `update request_keys set recovery=`+expression+` where login=$1 and idempotency_key=$2`, agentMarkReplayReader, "damaged-evidence")
			before := agentMarkStoredRecord(t, rig, "damaged-evidence")
			status := http.StatusNotFound
			if name == "omitted" {
				// A caller who saw every row left no evidence, so its absence is no damage.
				status = http.StatusConflict
			}
			again := rig.send(t, "damaged-evidence", body)
			requireTaken(t, "withhold an answer without its evidence", again, status)
			if code, _ := refusalOf(t, again); replayed(again) || (code == "KEY_COMMITTED") != (name == "omitted") {
				t.Fatalf("the repeat with %s evidence answered %s", name, again.Body)
			}
			if after := agentMarkStoredRecord(t, rig, "damaged-evidence"); after != before {
				t.Fatal("damaged evidence replay changed the key")
			}
		})
	}
}

func TestAgentMarkReplayControlStatesAreNeutralAndNonexecuting(t *testing.T) {
	for _, state := range []string{"in-flight", "committed", "reused", "expired"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			rig := newAgentMarkReplayRig(t)
			body := map[string]any{"pinned": true}
			first := rig.send(t, "control-state", body)
			requireTaken(t, "capture the control key", first, http.StatusOK)
			switch state {
			case "in-flight":
				seedExec(t, rig.database, "hold a live attempt", `update request_keys set status=null, headers=null, response=null, leased_at=now() where idempotency_key='control-state'`)
			case "committed":
				seedExec(t, rig.database, "lose settlement after capture", `update request_keys set status=null, response=null, headers=null, leased_at=null where idempotency_key='control-state'`)
			case "reused":
				body = map[string]any{"pinned": false}
			case "expired":
				seedExec(t, rig.database, "expire the key", `update request_keys set created_at=now()-interval '8 days' where idempotency_key='control-state'`)
			}
			before := countRows(t, rig.database, `select count(*) from events where type='user_agent_state.updated'`)
			again := rig.send(t, "control-state", body)
			if state == "expired" {
				requireTaken(t, "run after retention expiry", again, http.StatusOK)
				if replayed(again) {
					t.Fatal("expired key replayed")
				}
				return
			}
			status := http.StatusConflict
			if state == "reused" {
				status = http.StatusUnprocessableEntity
			}
			requireTaken(t, "answer a safe control state", again, status)
			code, text := refusalOf(t, again)
			want := map[string]string{"in-flight": "KEY_IN_FLIGHT", "committed": "KEY_COMMITTED", "reused": "KEY_REUSED"}[state]
			if code != want || strings.Contains(text, "unread_replies") || strings.Contains(again.Body.String(), "dependencies") {
				t.Fatalf("control answer = %s, want neutral %s", again.Body, want)
			}
			if after := countRows(t, rig.database, `select count(*) from events where type='user_agent_state.updated'`); after != before {
				t.Fatal("control response repeated the mutation")
			}
		})
	}
}

func TestAgentMarkReplayZeroEvidenceIsExplicit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	hideAProject(t, database)
	seedStoredSessions(t, database, "absent-zero")
	first := keyedRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/agent/absent-zero", map[string]any{"pinned": false}, "alice", "complete-zero")
	requireTaken(t, "capture a genuinely empty counted set", first, http.StatusOK)
	var point map[string]any
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(), `select recovery from request_keys where idempotency_key='complete-zero'`).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &point); err != nil {
		t.Fatal(err)
	}
	observation, ok := point["observation"].(map[string]any)
	if !ok || !reflect.DeepEqual(observation["units"], []any{}) || !reflect.DeepEqual(observation["dependencies"], []any{}) {
		t.Fatalf("zero evidence is incomplete: %s", encoded)
	}
	again := keyedRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/agent/absent-zero", map[string]any{"pinned": false}, "alice", "complete-zero")
	requireAgentMarkReplay(t, first, again)
}

func TestAgentMarkReplayPreservesCapturedProtections(t *testing.T) {
	t.Parallel()
	private := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, private.database, private.deps, agentMarkReplayReader, "restricted", brokerTestProject)
	seedMember(t, private.database, private.deps, agentMarkReplayReader, "restricted", privateTestProject)
	seedExec(t, private.database, "the marked session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, agentMarkReplaySession, brokerTestProject)
	private.makePrivate(t)
	rig := agentMarkReplayRig{handler: private.handler, database: private.database, root: uuid.NewString(), reply: uuid.NewString()}
	seedExec(t, rig.database, "a project-protected original root", `insert into messages (id,target,author,body,created_at)
		values ($1,$2,jsonb_build_object('kind','user','id',$3::text,'project',$4::text),'protected root','2026-01-01T10:00:00Z')`,
		rig.root, "session:"+agentMarkReplaySession, agentMarkReplayReader, privateTestProject)
	seedExec(t, rig.database, "a counted protected reply", `insert into messages (id,target,author,body,in_reply_to,created_at)
		values ($1,$2,jsonb_build_object('kind','session','id',$3::text),'protected reply',$4,'2026-01-01T10:01:00Z')`,
		rig.reply, "person:"+agentMarkReplayReader, agentMarkReplaySession, rig.root)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "captured-protection", body)
	requireTaken(t, "capture an authorized private-project dependency", first, http.StatusOK)
	if got := agentMarkReplayValue(t, first)["unread_replies"]; got != float64(1) {
		t.Fatalf("private fixture counts %v, want one", got)
	}
	requireAgentMarkReplay(t, first, rig.send(t, "captured-protection", body))
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "revoke the original project's grant", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, private.deps.Events, privateTestProject, access.PrincipalPerson, agentMarkReplayReader, by)
		return err
	})
	before := agentMarkStoredRecord(t, rig, "captured-protection")
	requireTaken(t, "withhold after original grant loss", rig.send(t, "captured-protection", body), http.StatusNotFound)
	if after := agentMarkStoredRecord(t, rig, "captured-protection"); after != before {
		t.Fatal("grant loss changed the retained record")
	}
	seedExec(t, rig.database, "make the live root readable in another project", `update messages
		set author=jsonb_build_object('kind','user','id',$2::text,'project',$3::text) where id=$1`,
		rig.root, agentMarkReplayReader, brokerTestProject)
	live := dispatchRequest(t, rig.handler, http.MethodGet, agentMarkReplayPath, nil, agentMarkReplayReader)
	requireTaken(t, "read the moved current input", live, http.StatusOK)
	if got := agentMarkReplayValue(t, live)["unread_replies"]; got != float64(1) {
		t.Fatalf("moved root no longer supplies the live control: %s", live.Body)
	}
	requireTaken(t, "current readability does not erase captured protection", rig.send(t, "captured-protection", body), http.StatusNotFound)
	seedExec(t, rig.database, "restore original source protection", `update messages
		set author=jsonb_build_object('kind','user','id',$2::text,'project',$3::text) where id=$1`,
		rig.root, agentMarkReplayReader, privateTestProject)
	seedMember(t, rig.database, private.deps, agentMarkReplayReader, "restricted", privateTestProject)
	requireAgentMarkReplay(t, first, rig.send(t, "captured-protection", body))
}

func TestAgentMarkReplayRetainsOriginalValidationTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(at)
	handler, database, _ := newTestServer(t, testServerOptions{clock: fake})
	hideAProject(t, database)
	seedStoredSessions(t, database, agentMarkReplaySession)
	body := map[string]any{"read_through": at.Add(2 * time.Hour).Format(time.RFC3339Nano)}
	first := keyedRequest(t, handler, http.MethodPatch, agentMarkReplayPath, body, "alice", "future-verdict")
	requireTaken(t, "refuse the originally future timestamp", first, http.StatusBadRequest)
	fake.Set(at.Add(3 * time.Hour))
	again := keyedRequest(t, handler, http.MethodPatch, agentMarkReplayPath, body, "alice", "future-verdict")
	requireTaken(t, "replay the original validation-time verdict", again, http.StatusBadRequest)
	if !replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("original future verdict changed: first=%s replay=%s", first.Body, again.Body)
	}
	if got := countRows(t, database, `select count(*) from user_agent_read where login='alice' and session_id=$1`, agentMarkReplaySession); got != 0 {
		t.Fatalf("future-verdict replay wrote %d read marks", got)
	}
	fresh := keyedRequest(t, handler, http.MethodPatch, agentMarkReplayPath, body, "alice", "now-valid")
	requireTaken(t, "accept the same timestamp under a new key after time advances", fresh, http.StatusOK)
}

func TestAgentMarkReplayRejectsContentDependentAndAlteredRefusals(t *testing.T) {
	for _, name := range []string{"database-verdict", "extra-member", "precedence"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAgentMarkReplayRig(t)
			body := map[string]any{"read_through": "not-a-time"}
			if name == "database-verdict" {
				body = map[string]any{"read_replies": []string{uuid.NewString()}}
			}
			first := rig.send(t, "refusal-provenance", body)
			requireTaken(t, "capture the refused input", first, http.StatusBadRequest)
			switch name {
			case "extra-member":
				seedExec(t, rig.database, "add an unproved refusal member", `update request_keys
					set response=convert_to((convert_from(response,'UTF8')::jsonb || '{"state":"private"}'::jsonb)::text,'UTF8')
					where idempotency_key='refusal-provenance'`)
			case "precedence":
				seedExec(t, rig.database, "replace the original validation verdict", `update request_keys
					set response=convert_to('{"code":"INVALID_STATE","error":"cleared_before must be an RFC3339 timestamp"}','UTF8')
					where idempotency_key='refusal-provenance'`)
			}
			before := agentMarkStoredRecord(t, rig, "refusal-provenance")
			again := rig.send(t, "refusal-provenance", body)
			requireTaken(t, "withdraw an unproved saved refusal", again, http.StatusNotFound)
			if after := agentMarkStoredRecord(t, rig, "refusal-provenance"); after != before {
				t.Fatal("refusal withdrawal changed the saved key")
			}
		})
	}
}

func TestAgentMarkReplayExpectReleasesOnlyExactSafeControl(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	seedStoredSessions(t, rig.database, "another-session")
	body := map[string]any{"pinned": true}
	first := rig.send(t, "expect-control", body)
	requireTaken(t, "capture the held attempt", first, http.StatusOK)
	seedExec(t, rig.database, "hold the exact attempt live", `update request_keys
		set status=null, headers=null, response=null, leased_at=now() where idempotency_key='expect-control'`)
	before := agentMarkStoredRecord(t, rig, "expect-control")
	for _, path := range []string{agentMarkReplayPath, "/api/v2/me/marks/agent/another-session"} {
		request := newDispatchRequest(t, http.MethodPatch, path, body, agentMarkReplayReader)
		request.Header.Set(contracts.IdempotencyKeyHeader, "expect-control")
		request.Header.Set("Expect", "100-continue")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		if path == agentMarkReplayPath {
			requireTaken(t, "return only the exact live control", answer, http.StatusConflict)
			if code, _ := refusalOf(t, answer); code != "KEY_IN_FLIGHT" || answer.Header().Get("Retry-After") != "1" {
				t.Fatalf("unexpected live control: %s %v", answer.Body, answer.Header())
			}
		} else {
			requireTaken(t, "hide a different held route", answer, http.StatusNotFound)
		}
		if replayed(answer) || strings.Contains(answer.Body.String(), "unread_replies") || strings.Contains(answer.Body.String(), rig.reply) {
			t.Fatalf("undigested control exposed a retained answer: %s", answer.Body)
		}
	}
	if after := agentMarkStoredRecord(t, rig, "expect-control"); after != before {
		t.Fatal("undigested control changed the key")
	}
}

func TestAgentMarkCaptureFailureCommitsNoAnswerAndNeverReruns(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	const key = "capture-loss"
	seedExec(t, rig.database, "make the private capture fail", `create function refuse_agent_mark_capture() returns trigger
		language plpgsql as $$ begin
			if new.idempotency_key = 'capture-loss' and new.recovery is distinct from old.recovery then
				raise exception 'agent mark evidence unavailable';
			end if;
			return new;
		end $$`)
	seedExec(t, rig.database, "attach the capture failure", `create trigger refuse_agent_mark_capture before update on request_keys
		for each row execute function refuse_agent_mark_capture()`)
	body := map[string]any{"pinned": true}
	first := rig.send(t, key, body)
	if first.Code < http.StatusInternalServerError {
		t.Fatalf("a failed capture released an answer: %d %s", first.Code, first.Body)
	}
	seedExec(t, rig.database, "end the capture failure", `drop trigger refuse_agent_mark_capture on request_keys`)
	pins := `select count(*) from user_agent_pin where login = $1 and session_id = $2`
	if got := countRows(t, rig.database, pins, agentMarkReplayReader, agentMarkReplaySession); got != 1 {
		t.Fatalf("the first request committed %d pins, want one", got)
	}
	before := agentMarkStoredRecord(t, rig, key)
	again := rig.send(t, key, body)
	requireTaken(t, "refuse a committed write that kept no answer", again, http.StatusConflict)
	if code, _ := refusalOf(t, again); code != "KEY_COMMITTED" {
		t.Fatalf("a lost capture answered %s, want KEY_COMMITTED", again.Body)
	}
	if after := agentMarkStoredRecord(t, rig, key); after != before {
		t.Fatal("the repeat ran the mark again or replaced its key")
	}
}

func TestAgentMarkSettlementFailureLeavesOnlyCommittedNoAnswer(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	const key = "settlement-loss"
	seedExec(t, rig.database, "make the settlement fail", `create function refuse_agent_mark_settlement() returns trigger
		language plpgsql as $$ begin
			if new.idempotency_key = 'settlement-loss' and new.status is not null and old.status is null then
				raise exception 'settlement unavailable';
			end if;
			return new;
		end $$`)
	seedExec(t, rig.database, "attach the settlement failure", `create trigger refuse_agent_mark_settlement before update on request_keys
		for each row execute function refuse_agent_mark_settlement()`)
	body := map[string]any{"pinned": true}
	requireTaken(t, "answer the first request from its bound observation", rig.send(t, key, body), http.StatusOK)
	seedExec(t, rig.database, "end the settlement failure", `drop trigger refuse_agent_mark_settlement on request_keys`)
	seedExec(t, rig.database, "lapse the unsettled lease", `update request_keys set leased_at = now() - interval '1 hour' where idempotency_key = $1`, key)
	events := `select count(*) from events where type = 'user_agent_state.updated'`
	wrote := countRows(t, rig.database, events)
	before := agentMarkStoredRecord(t, rig, key)
	again := rig.send(t, key, body)
	requireTaken(t, "refuse an unsettled observation", again, http.StatusConflict)
	if code, _ := refusalOf(t, again); code != "KEY_COMMITTED" || replayed(again) {
		t.Fatalf("a lost settlement answered %s, want KEY_COMMITTED", again.Body)
	}
	if after := agentMarkStoredRecord(t, rig, key); after != before {
		t.Fatal("the repeat replaced the bound observation")
	}
	if after := countRows(t, rig.database, events); after != wrote {
		t.Fatalf("the repeat wrote %d more mark events", after-wrote)
	}
}

func TestAgentMarkStaleAttemptCannotReplaceEvidence(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	const key = "stale-attempt"
	seedExec(t, rig.database, "a key its second attempt holds", `insert into request_keys
		(login, idempotency_key, request_digest, method, path, source_relation, source_id, attempt)
		values ($1, $2, 'digest', 'PATCH', $3, $4, $5, 2)`,
		agentMarkReplayReader, key, agentMarkReplayPath, agentMarkRecoverySource, agentMarkReplaySession)
	request := newDispatchRequest(t, http.MethodPatch, agentMarkReplayPath, nil, agentMarkReplayReader)
	request.SetPathValue("kind", "agent")
	request.SetPathValue("id", agentMarkReplaySession)
	point := agentMarkPoint(request, requestKeyClaim{login: agentMarkReplayReader, key: key, digest: "digest", attempt: 1}, agentMarkReplayReader)
	point.Observation = &agentMarkObservation{
		Complete: true, Mark: agentMark(agentMarkReplaySession, userAgentState{}),
		Units: []agentMarkCountedUnit{}, Dependencies: []agentMarkDependency{},
	}
	err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		return bindAgentMarkRecovery(t.Context(), tx, point)
	})
	if !errors.Is(err, errRequestKeyTakenOver) {
		t.Fatalf("the stale attempt's bind = %v, want taken over", err)
	}
	if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1 and attempt = 2 and recovery is null`, key); got != 1 {
		t.Fatal("the stale attempt changed the key its successor holds")
	}
}

func TestAgentMarkReplayCaptureAndAuthorizationUseOneGrantSnapshot(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	rig.writtenInHide(t, rig.middle)
	body := map[string]any{"pinned": true}
	run := func(key string, change bool) *httptest.ResponseRecorder {
		t.Helper()
		seen := 0
		request := newDispatchRequest(t, http.MethodPatch, agentMarkReplayPath, body, agentMarkReplayReader)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
			if !strings.HasPrefix(state.SQL, "begin isolation level repeatable read") {
				return
			}
			seen++
			if state.Role != store.RequestRole || state.Viewer.Person != agentMarkReplayReader {
				t.Errorf("the observation snapshot used role=%s person=%s", state.Role, state.Viewer.Person)
			}
			if change {
				rig.allowHide(t, false)
			}
		}))
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		if seen != 1 {
			t.Fatalf("the request opened %d authoritative observation snapshots, want one", seen)
		}
		return answer
	}
	first := run("one-snapshot", true)
	requireTaken(t, "capture the first answer inside its original snapshot", first, http.StatusOK)
	if got := agentMarkReplayValue(t, first)["unread_replies"]; got != float64(1) {
		t.Fatalf("capture mixed snapshots and counted %v, want one original reply", got)
	}
	requireTaken(t, "a later snapshot sees the denial", run("one-snapshot", false), http.StatusNotFound)
	rig.allowHide(t, true)
	requireAgentMarkReplay(t, first, run("one-snapshot", true))
	requireTaken(t, "the next replay sees the committed denial", run("one-snapshot", false), http.StatusNotFound)
}

func TestAgentMarkReplayRecipientAndHeaderProjectionDoesNotPublishEvidence(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "recipient-projection", body)
	requireTaken(t, "capture recipients with the first mark", first, http.StatusOK)
	original := decodeBody[map[string]any](t, first)
	if recipients, ok := original["write_recipients"].(map[string]any); !ok || recipients["items"] == nil {
		t.Fatalf("the original recipient projection is missing: %s", first.Body)
	}
	before := agentMarkStoredRecord(t, rig, "recipient-projection")
	for _, preference := range []string{"", `return=representation; include="dispatch-recipients"`} {
		request := newDispatchRequest(t, http.MethodPatch, agentMarkReplayPath, body, agentMarkReplayReader)
		request.Header.Set(contracts.IdempotencyKeyHeader, "recipient-projection")
		request.Header.Set("Prefer", preference)
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		requireAgentMarkReplay(t, first, answer)
		if answer.Header().Get("Content-Type") != first.Header().Get("Content-Type") ||
			answer.Header().Get(contracts.IdempotencyKeyHeader) != "recipient-projection" {
			t.Fatalf("replay lost its public headers: %v", answer.Header())
		}
		for name, values := range answer.Header() {
			if strings.Contains(strings.ToLower(name), "recovery") ||
				strings.Contains(strings.Join(values, " "), rig.root) || strings.Contains(strings.Join(values, " "), rig.reply) {
				t.Fatalf("replay exposed evidence in headers: %v", answer.Header())
			}
		}
	}
	if after := agentMarkStoredRecord(t, rig, "recipient-projection"); after != before {
		t.Fatal("recipient projection changed the private saved observation")
	}
}

func TestAgentMarkReplayCannotReadAnotherPersonsKey(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "personal-isolation", body)
	requireTaken(t, "capture the original person's mark", first, http.StatusOK)
	second := keyedRequest(t, rig.handler, http.MethodPatch, agentMarkReplayPath, body, "alice", "personal-isolation")
	requireTaken(t, "independently claim another person's key", second, http.StatusOK)
	if replayed(second) || agentMarkReplayValue(t, second)["unread_replies"] != float64(0) {
		t.Fatalf("another person read the original saved count: %s", second.Body)
	}
	if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key='personal-isolation'`); got != 2 {
		t.Fatalf("personal key isolation kept %d keys, want two", got)
	}
	requireAgentMarkReplay(t, first, rig.send(t, "personal-isolation", body))
}

func TestAgentMarkReplayRequiresPhysicallyPresentOriginalInput(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "missing-original", body)
	requireTaken(t, "capture before physical removal", first, http.StatusOK)
	seedExec(t, rig.database, "physically remove an original counted reply", `delete from messages where id=$1`, rig.reply)
	before := agentMarkStoredRecord(t, rig, "missing-original")
	requireTaken(t, "withhold an answer with an absent original input", rig.send(t, "missing-original", body), http.StatusNotFound)
	if after := agentMarkStoredRecord(t, rig, "missing-original"); after != before {
		t.Fatal("the missing-input refusal changed the retained key")
	}
}

func TestAgentMarkReplayRejectsMissingZeroEvidence(t *testing.T) {
	for _, member := range []string{"units", "dependencies", "complete"} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			rig := newAgentMarkReplayRig(t)
			body := map[string]any{"pinned": false, "read_through": "2026-01-01T11:00:00Z"}
			first := rig.send(t, "zero-omission", body)
			requireTaken(t, "capture a complete zero after reading", first, http.StatusOK)
			if got := agentMarkReplayValue(t, first)["unread_replies"]; got != float64(0) {
				t.Fatalf("zero control count=%v", got)
			}
			requireAgentMarkReplay(t, first, rig.send(t, "zero-omission", body))
			seedExec(t, rig.database, "omit zero evidence", `update request_keys set recovery=recovery #- $1::text[]
				where idempotency_key='zero-omission'`, []string{"observation", member})
			before := agentMarkStoredRecord(t, rig, "zero-omission")
			requireTaken(t, "refuse omitted zero evidence", rig.send(t, "zero-omission", body), http.StatusNotFound)
			if after := agentMarkStoredRecord(t, rig, "zero-omission"); after != before {
				t.Fatal("zero-evidence refusal changed the key")
			}
		})
	}
}

func TestAgentMarkReplayKeepsCopiedPartiesAfterSourceBecomesReadable(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	seedExec(t, rig.database, "retain the original copied parties", `update messages
		set copied_owner_required=true, copied_parties=array[$2::text] where id=$1`, rig.reply, "person:"+agentMarkReplayReader)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "copied-parties", body)
	requireTaken(t, "capture an answer that its copied parties may read", first, http.StatusOK)
	seedExec(t, rig.database, "remove a live copied restriction", `update messages set copied_owner_required=false, copied_parties='{}' where id=$1`, rig.reply)
	fresh := dispatchRequest(t, rig.handler, http.MethodGet, agentMarkReplayPath, nil, agentMarkReplayReader)
	requireTaken(t, "read the live input after removing its restriction", fresh, http.StatusOK)
	if got := agentMarkReplayValue(t, fresh)["unread_replies"]; got != float64(1) {
		t.Fatalf("live control no longer counts its input: %s", fresh.Body)
	}
	requireTaken(t, "do not silently replace captured protection", rig.send(t, "copied-parties", body), http.StatusNotFound)
	seedExec(t, rig.database, "restore the original copied parties", `update messages
		set copied_owner_required=true, copied_parties=array[$2::text] where id=$1`, rig.reply, "person:"+agentMarkReplayReader)
	requireAgentMarkReplay(t, first, rig.send(t, "copied-parties", body))
}

func TestAgentMarkReplayRetainsLegacyDispositionAndClockFreeInput(t *testing.T) {
	t.Parallel()
	private := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, private.database, private.deps, agentMarkReplayReader, "restricted", brokerTestProject)
	seedExec(t, private.database, "the marked session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, agentMarkReplaySession, brokerTestProject)
	private.makePrivate(t)
	body := map[string]any{"read_through": "not-a-time"}
	request := func(key string, body any, login string) *httptest.ResponseRecorder {
		t.Helper()
		return keyedRequest(t, private.handler, http.MethodPatch, agentMarkReplayPath, body, login, key)
	}
	first := request("legacy-clock-free", body, agentMarkReplayReader)
	requireTaken(t, "save a timestamp syntax refusal", first, http.StatusBadRequest)
	seedExec(t, private.database, "restore the legacy refusal storage shape", `update request_keys
		set source_relation=null, source_id=null, recovery=null where idempotency_key='legacy-clock-free'`)
	again := request("legacy-clock-free", body, agentMarkReplayReader)
	requireTaken(t, "replay the complete clock-free legacy refusal", again, http.StatusBadRequest)
	if !replayed(again) || first.Body.String() != again.Body.String() {
		t.Fatalf("legacy syntax replay changed: first=%s replay=%s", first.Body, again.Body)
	}
	future := map[string]any{"read_through": "2999-01-01T00:00:00Z"}
	requireTaken(t, "save an original-clock refusal", request("legacy-clock-dependent", future, agentMarkReplayReader), http.StatusBadRequest)
	seedExec(t, private.database, "remove unavailable legacy validation-time provenance", `update request_keys
		set source_relation=null, source_id=null, recovery=null where idempotency_key='legacy-clock-dependent'`)
	requireTaken(t, "do not invent the original legacy validation time", request("legacy-clock-dependent", future, agentMarkReplayReader), http.StatusNotFound)
	pin := map[string]any{"pinned": true}
	legacySuccess := func(login string) string { return "legacy-success-" + strings.ReplaceAll(login, "@", "-") }
	marks := map[string]*httptest.ResponseRecorder{}
	for _, login := range []string{brokerTestPerson, agentMarkReplayReader} {
		key := legacySuccess(login)
		marks[login] = request(key, pin, login)
		requireTaken(t, "save an own-state success", marks[login], http.StatusOK)
		seedExec(t, private.database, "restore the legacy scalar-only success", `update request_keys
			set source_relation=null, source_id=null, recovery=null where login=$1 and idempotency_key=$2`, login, key)
	}
	requireCommitted := func(what, login string) {
		t.Helper()
		again := request(legacySuccess(login), pin, login)
		requireTaken(t, what, again, http.StatusConflict)
		if code, _ := refusalOf(t, again); code != "KEY_COMMITTED" || replayed(again) {
			t.Fatalf("%s: %s, want KEY_COMMITTED", what, again.Body)
		}
	}
	requireCommitted("refuse a full member a count without evidence", brokerTestPerson)
	requireCommitted("refuse a limited member a count without evidence", agentMarkReplayReader)
	accessWrite(t, private.database, "open the private project", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, private.deps.Events, privateTestProject, model.ProjectPublic, model.Actor{Kind: "user", ID: brokerTestPerson}, nil)
		return err
	})
	requireAgentMarkReplay(t, marks[brokerTestPerson], request(legacySuccess(brokerTestPerson), pin, brokerTestPerson))
	requireCommitted("refuse a limited member while nothing is private", agentMarkReplayReader)
}

func TestAgentMarkInputRefusalSettlementFailureDoesNotInventCommittedWrite(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	seedExec(t, rig.database, "fail refusal settlement", `create function refuse_agent_input_settlement() returns trigger
		language plpgsql as $$ begin
			if new.idempotency_key='input-settlement-loss' and new.status is not null then
				raise exception 'input refusal settlement unavailable';
			end if;
			return new;
		end $$`)
	seedExec(t, rig.database, "attach refusal settlement failure", `create trigger refuse_agent_input_settlement
		before update on request_keys for each row execute function refuse_agent_input_settlement()`)
	body := map[string]any{"read_through": "not-a-time"}
	requireTaken(t, "return an input-only verdict despite lost settlement", rig.send(t, "input-settlement-loss", body), http.StatusBadRequest)
	seedExec(t, rig.database, "end refusal settlement failure", `drop trigger refuse_agent_input_settlement on request_keys`)
	if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key='input-settlement-loss'
		and committed_at is null and recovery is null and status is null`); got != 1 {
		t.Fatal("a failed refusal settlement invented committed work or durable evidence")
	}
	seedExec(t, rig.database, "lapse an input-only attempt", `update request_keys set leased_at=null where idempotency_key='input-settlement-loss'`)
	again := rig.send(t, "input-settlement-loss", body)
	requireTaken(t, "safely revalidate an input that never wrote", again, http.StatusBadRequest)
	if replayed(again) {
		t.Fatal("a lost refusal was mislabeled replayed")
	}
	if got := countRows(t, rig.database, `select count(*) from events where type='user_agent_state.updated'`); got != 0 {
		t.Fatal("input-only refusal created mark events")
	}
}

func TestAgentMarkReplayUnknownSourceCannotFallThroughToRawCache(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	requireTaken(t, "capture the new-format key", rig.send(t, "unknown-source", body), http.StatusOK)
	seedExec(t, rig.database, "simulate an unrecognized source discriminator", `update request_keys
		set source_relation='unrecognized_agent_mark_recovery' where idempotency_key='unknown-source'`)
	before := agentMarkStoredRecord(t, rig, "unknown-source")
	answer := rig.send(t, "unknown-source", body)
	if answer.Code < http.StatusBadRequest || replayed(answer) || strings.Contains(answer.Body.String(), "unread_replies") {
		t.Fatalf("unknown source released saved content: %d %s", answer.Code, answer.Body)
	}
	if after := agentMarkStoredRecord(t, rig, "unknown-source"); after != before {
		t.Fatal("unknown-source refusal changed the key")
	}
}

func TestAgentMarkStaleSettlementCannotReplaceSuccessor(t *testing.T) {
	t.Parallel()
	rig := newAgentMarkReplayRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "stale-settlement", body)
	requireTaken(t, "capture the original attempt", first, http.StatusOK)
	seedExec(t, rig.database, "hold the successor attempt", `update request_keys set attempt=attempt+1 where idempotency_key='stale-settlement'`)
	before := agentMarkStoredRecord(t, rig, "stale-settlement")
	request := newDispatchRequest(t, http.MethodPatch, agentMarkReplayPath, body, agentMarkReplayReader)
	response := httptest.NewRecorder()
	answer := &keyedAnswer{w: response, request: request}
	answer.Header().Set("Content-Type", "application/json")
	answer.WriteHeader(http.StatusOK)
	_, _ = answer.Write([]byte("{\"kind\":\"agent\",\"id\":\"wrong\",\"unread_replies\":99}\n"))
	directServer(Deps{Store: rig.database}).settleRequestKey(t.Context(), request,
		requestKeyClaim{login: agentMarkReplayReader, key: "stale-settlement", attempt: 1}, answer, true, false)
	if after := agentMarkStoredRecord(t, rig, "stale-settlement"); after != before {
		t.Fatal("stale settlement replaced its successor's saved answer")
	}
}
