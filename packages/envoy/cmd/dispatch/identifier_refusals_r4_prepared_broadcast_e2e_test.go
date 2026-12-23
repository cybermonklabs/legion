//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func init() {
	for _, version := range []string{"v1", "v2"} {
		for _, name := range []string{"fresh-201", "new-recovery", "empty-refusal", "historical-answer", "historical-recovery", "session-id-fallback-guard"} {
			registerR4Case(r4Case{
				Name: "broadcast-title/" + version + "/" + name, PRow: "P11", DRows: []string{"D20", "D38"},
				Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedBroadcast(t, h, version, name) },
			})
		}
	}
}

func r4PreparedRegister(t *testing.T, s *r4PreparedStack, sessionID string, fields map[string]any) map[string]any {
	t.Helper()
	ans := r4PreparedTryRegister(t, s, sessionID, fields)
	if ans.status != http.StatusOK {
		t.Fatalf("native registration refused: status=%d response_sha=%s", ans.status, r4PreparedDigest(string(ans.body)))
	}
	var registered map[string]any
	if err := json.Unmarshal(ans.body, &registered); err != nil {
		t.Fatal(err)
	}
	return registered
}

// r4PreparedTryRegister registers sessionID with the stack's native listener and answers what the
// listener answered, which a case that seeds a value the listener may refuse records.
func r4PreparedTryRegister(t *testing.T, s *r4PreparedStack, sessionID string, fields map[string]any) httpAnswer {
	t.Helper()
	encoded, err := json.Marshal(r4PreparedRegisterBody(sessionID, fields))
	if err != nil {
		t.Fatal(err)
	}
	return doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/interests/subscribe"), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, string(encoded))
}

// r4PreparedRegisterBody is the body r4PreparedTryRegister sends for sessionID, with fields.
func r4PreparedRegisterBody(sessionID string, fields map[string]any) map[string]any {
	body := map[string]any{
		"session_id": sessionID, "dir": "/work/r4", "host": "r4-machine", "title": "R4 session",
		"topics": []string{"notifications.agent." + sessionID}, "capabilities": []string{"aside"},
		"delivery": map[string]bool{"consumer": true},
	}
	maps.Copy(body, fields)
	return body
}

// r4PreparedKeepSent keeps sent, the request obs's answer name answered, on that answer, so that
// the compatibility list sees its route (r4ListenerSubscribeSent).
func r4PreparedKeepSent(obs *r4Observation, name string, sent *identifierSentRequest) {
	answer := obs.Answers[name]
	answer.Sent = sent
	obs.Answers[name] = answer
}

func r4PreparedListenerRead(t *testing.T, s *r4PreparedStack, path string) httpAnswer {
	t.Helper()
	return doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Listener.url(path), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
}

func r4PreparedJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// r4PreparedAwaitBroadcastSettled waits until every message of broadcastID has an attempt that
// settled with an envelope or an error, so a later read of its attempts reads them as they stay.
func r4PreparedAwaitBroadcastSettled(t *testing.T, s *r4PreparedStack, what, broadcastID string) {
	t.Helper()
	r4PreparedPoll(t, what+" first sends settled", r4PreparedWait, func() (string, bool) {
		var owed int
		if err := s.Pool.QueryRow(context.Background(), `
			select count(*) from messages m where m.broadcast_id = $1 and not exists (
				select 1 from message_deliveries d
				where d.message_id = m.id and (d.envelope_id is not null or d.error is not null))`, broadcastID).Scan(&owed); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("owed=%d", owed), owed == 0
	})
}

func r4PreparedKeySnapshot(t *testing.T, s *r4PreparedStack, key string) string {
	t.Helper()
	var row string
	if err := s.Pool.QueryRow(context.Background(), `select row_to_json(k)::text from request_keys k where idempotency_key=$1`, key).Scan(&row); err != nil {
		t.Fatalf("read request key snapshot: %v", err)
	}
	return row
}

// r4PreparedExcludedTitle is the one exclusion's title an answer or recovery point holds, "" when
// it holds none.
func r4PreparedExcludedTitle(body []byte) (string, bool) {
	var read struct {
		Excluded []struct {
			Title string `json:"title"`
		} `json:"excluded"`
	}
	if err := json.Unmarshal(body, &read); err != nil || len(read.Excluded) != 1 {
		return "", false
	}
	return read.Excluded[0].Title, true
}

func r4PreparedFirstExcludedTitle(body []byte) string {
	title, _ := r4PreparedExcludedTitle(body)
	return title
}

// r4PreparedSendBroadcast sends one keyed broadcast and adds its answer, with the request it sent
// for it, to obs as name.
func r4PreparedSendBroadcast(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, version, body, key, prefer string) httpAnswer {
	t.Helper()
	header := http.Header{"Idempotency-Key": {key}}
	if prefer != "" {
		header.Set("Prefer", prefer)
	}
	path := "/api/" + version + "/broadcasts"
	win := identifierTimeWindow{Start: time.Now()}
	answer, effects := s.windowedCall(t, credPersonalPerson, http.MethodPost, path, body, header)
	win.End = time.Now()
	r4PreparedObserveAnswer(obs, name, http.MethodPost, answer, win)
	r4PreparedObserveSent(obs, name, s, identifierBuiltRequest{Method: http.MethodPost, Path: path, Body: body, Headers: header, Credential: credPersonalPerson}, path)
	r4ObserveWindow(obs, name, effects)
	return answer
}

// r4PreparedObserveListenerRecord adds the native listener's own record of sessionID to obs as the
// answer name, whole (r4PreparedObserveListenerAnswer): its title, which no broadcast or claim may
// change, among the rest. A read the listener does not answer 200 fails t by name.
func r4PreparedObserveListenerRecord(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, sessionID string) httpAnswer {
	t.Helper()
	stored := r4PreparedListenerRead(t, s, "/v1/registry/"+url.PathEscape(sessionID))
	if stored.status != http.StatusOK {
		t.Fatalf("%s native registry read for %s status=%d", s.Role, name, stored.status)
	}
	r4PreparedObserveListenerAnswer(t, obs, name, http.MethodGet, r4PreparedListenerOwnOf(t, s), stored, time.Now())
	return stored
}

// r4PreparedRememberBroadcastWrites records that operation, over window, wrote the created_at of
// broadcastID's row, of each of its messages and of their attempts, under the names the binder's
// catalog gives those rows, so a later answer that returns one of them binds it to the write that
// made it (r4PreparedWrittenBefore).
func r4PreparedRememberBroadcastWrites(t *testing.T, obs *r4Observation, s *r4PreparedStack, operation, broadcastID string, window identifierTimeWindow) {
	t.Helper()
	catalog := r4PreparedArchCatalog(t, s, "broadcasts", "messages", "message_deliveries")
	remember := func(table string, row map[string]any) {
		source := catalog.identity(table, row)
		value, stamped := row["created_at"].(string)
		if source == "" || !stamped {
			t.Errorf("%s %s: a %s row it wrote has no source identity or create time", s.Role, operation, table)
			return
		}
		r4PreparedRememberWrite(t, obs, source+".created_at", r4PreparedWrite{Operation: operation, Window: window, Value: value})
	}
	remember("broadcasts", catalog.find("broadcasts", map[string]any{"id": broadcastID}))
	for _, message := range catalog["messages"] {
		if message["broadcast_id"] != broadcastID {
			continue
		}
		remember("messages", message)
		for _, delivery := range catalog["message_deliveries"] {
			if delivery["message_id"] == message["id"] {
				remember("message_deliveries", delivery)
			}
		}
	}
}

// r4PreparedRouteLines are the lines Dispatch logs on a keyed write route's path, each a stream of
// its own: the keyed-write layer's (api/request_keys.go) as it renews a lease, stores an answer and
// its recipients and releases a key, and a handler fault's (api/handler_errors.go).
var r4PreparedRouteLines = map[string]string{
	"keyed-lease-renew": "dispatch: renew a keyed request's lease",
	"keyed-recipients":  "dispatch: store a keyed request's recipients",
	"keyed-answer":      "dispatch: store a keyed request's answer",
	"keyed-release":     "dispatch: release a keyed request's key",
	"handler-fault":     "dispatch: API handler failed",
}

// r4PreparedBroadcastLines are the lines Dispatch logs on a broadcast's path: the keyed route's
// (r4PreparedRouteLines) and a recipient's failed delivery (api/broadcasts.go).
func r4PreparedBroadcastLines() map[string]string {
	lines := maps.Clone(r4PreparedRouteLines)
	lines["broadcast-delivery"] = "dispatch: broadcast delivery"
	return lines
}

// r4PreparedObserveLines stops s's Dispatch process, so every line it was to write is written,
// and observes its lines as r4PreparedObserveWrittenLines does.
func r4PreparedObserveLines(t *testing.T, obs *r4Observation, s *r4PreparedStack, since int, lines map[string]string) {
	t.Helper()
	select {
	case <-s.Process.Exited:
	default:
		s.Process.Terminate(t)
		s.Process.WaitExit(t, "stop "+s.Role+" before reading its log")
	}
	r4PreparedObserveWrittenLines(obs, s, since, lines)
}

// r4PreparedObserveWrittenLines adds to obs as each stream of lines every line s's Dispatch
// process has written after the first since bytes of its output whose msg is that stream's. A
// stream no line holds is observed empty, so a line on one side alone is a difference. It is for
// a process that runs on past the case, whose lines on the case's path are written by the time
// the case's own reads of them have returned.
func r4PreparedObserveWrittenLines(obs *r4Observation, s *r4PreparedStack, since int, lines map[string]string) {
	output := s.Process.Output.String()[since:]
	for stream, msg := range lines {
		var held []string
		for line := range strings.Lines(output) {
			if strings.Contains(line, `msg="`+msg+`"`) {
				held = append(held, strings.TrimRight(line, "\n"))
			}
		}
		r4PreparedObserveLog(obs, stream, held)
	}
}

var r4PreparedLeaseRewindAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// r4PreparedLeaseRewound declares a rewound key's stored leased_at as the fixed instant the case
// rewound it to, on both programs.
func r4PreparedLeaseRewound(cfg *r4ComparisonConfig, table, rowKey string) {
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	cfg.TableTimestamps[fmt.Sprintf("table:%s[%s].leased_at", table, rowKey)] = identifierTimestampBinding{
		SourceColumn: "lease rewind", LeftExpected: r4PreparedLeaseRewindAt, RightExpected: r4PreparedLeaseRewindAt, Preexisting: true,
	}
}

// r4PreparedBroadcastVariant is one selected session left out of a broadcast: its id and the
// listener title the exclusion names. A fallback variant has no title, so its exclusion names the
// session id instead.
type r4PreparedBroadcastVariant struct {
	sessionID string
	title     string
	prepared  bool
}

func r4PreparedBroadcast(t *testing.T, h *identifierRefusalsHarness, version, name string) {
	if strings.HasPrefix(name, "historical-") {
		r4PreparedBroadcastHistorical(t, h, version, name)
		return
	}
	roles := r4PreparedRolesOf(h)
	raw := r4ExpectsRaw(h)
	variants := []r4PreparedBroadcastVariant{
		{"r4p-bc-no-0", "R4BCTITLEA\rR4BCTITLEB", true},
		{"r4p-bc-no-1", "R4BCPLAIN", false},
		{"r4p-bc-no-2", "R4BCLF\nTAIL", false},
		{"r4p-bc-no-3", "R4BCCRLF\r\nTAIL", false},
		{"r4p-bc-no-4", "R4BCMIX\r\r\nTAIL", true},
		{"r4p-bc-no-5", `R4BCLIT\rTAIL`, false},
	}
	if name == "session-id-fallback-guard" {
		variants = []r4PreparedBroadcastVariant{
			{"r4p-bc-fallback-plain", "", false},
			{"r4p-bc-fallback\r\ncrlf", "", false},
			{`r4p-bc-fallback\rliteral`, "", false},
		}
	}
	refusal := name == "empty-refusal" || name == "session-id-fallback-guard"

	run := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: true, Label: "broadcast-" + name})
		defer s.stop(t)
		for index, variant := range variants {
			prefix := fmt.Sprintf("v%d|", index)
			okID := fmt.Sprintf("r4p-bc-ok-%d", index)
			topics := []string{fmt.Sprintf("notifications.agent.r4p-bc-topic-%d", index)}
			fields := map[string]any{"title": variant.title, "capabilities": []string{"btw"}, "topics": topics}
			registration := r4PreparedTryRegister(t, s, variant.sessionID, fields)
			if registration.status != http.StatusOK {
				if name != "session-id-fallback-guard" {
					t.Fatalf("%s native registration refused: status=%d", role.Name, registration.status)
				}
				// The native listener refuses this session id at registration, so no send can name
				// it; the refusal is what the programs are compared on.
				r4PreparedObserveListenerAnswer(t, obs, prefix+"registration", http.MethodPost, r4PreparedListenerOwnOf(t, s), registration, time.Now())
				r4PreparedKeepSent(obs, prefix+"registration", r4ListenerSubscribeSent(r4PreparedRegisterBody(variant.sessionID, fields)))
				r4PreparedEvidence(t, []string{"D20", "D38"}, fmt.Sprintf("role=%s case=%s variant=%d native registration refused status=%d", role.Name, name, index, registration.status))
				continue
			}
			ids := []string{variant.sessionID}
			if !refusal {
				r4PreparedRegister(t, s, okID, nil)
				ids = []string{okID, variant.sessionID}
			}
			key := fmt.Sprintf("r4p-bc-%s-%d", name, index)
			// The binder's catalog names a broadcast and its messages by their body, so each
			// variant sends a body of its own.
			body := r4PreparedJSON(t, map[string]any{"body": fmt.Sprintf("R4 broadcast fixture %d", index), "delivery": "aside", "session_ids": ids})
			s.quiesce(t, role.Name+" before broadcast "+prefix)
			before := captureR4Probes(t, s.Probes)
			var left []map[string]int64
			var lastEvent int64
			if err := s.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&lastEvent); err != nil {
				t.Fatal(err)
			}
			answer := r4PreparedSendBroadcast(t, obs, prefix+"create", s, version, body, key, "")
			if broadcastID, _ := r4PreparedDecodeMember(answer.body, "id").(string); broadcastID != "" {
				r4PreparedRememberBroadcastWrites(t, obs, s, "the create under "+key, broadcastID, obs.Answers[prefix+"create"].Window)
			}
			wantStatus, wantCode := http.StatusCreated, ""
			if refusal {
				wantStatus, wantCode = http.StatusBadRequest, "BROADCAST_EMPTY"
			}
			if answer.status != wantStatus || answer.code() != wantCode {
				t.Errorf("%s broadcast-title/%s %s: status=%d code=%s, want %d %s", role.Name, name, prefix, answer.status, answer.code(), wantStatus, wantCode)
			}
			switch {
			case refusal:
				// The keyed refusal is stored; a repeat of the key answers it from the store.
				r4PreparedSendBroadcast(t, obs, prefix+"replay", s, version, body, key, "")
				if variant.title == "" && !strings.Contains(string(answer.body), strings.Trim(r4PreparedJSON(t, variant.sessionID), `"`)) {
					t.Errorf("%s broadcast-title/%s %s: the empty-title exclusion does not name the exact session id", role.Name, name, prefix)
				}
			case name == "new-recovery":
				// The replay reads every recipient's attempt as it stands, so it waits until each
				// copy the send owed has settled on this program.
				broadcastID, _ := r4PreparedDecodeMember(answer.body, "id").(string)
				r4PreparedAwaitBroadcastSettled(t, s, role.Name+" broadcast "+prefix, broadcastID)
				// The replay's window waits for the wakes the create's held copies owe, so they
				// are awaited here, in a slice the variant's probe span leaves out.
				left = append(left, r4AwaitHeldWakeSlice(t, s.identifierRoleStack, role.Name+" broadcast "+prefix+" before its replay", before["nats_stream_head"]))
				if _, err := s.Pool.Exec(context.Background(), `update request_keys set status=null,headers=null,response=null,leased_at=$2 where idempotency_key=$1`, key, r4PreparedLeaseRewindAt); err != nil {
					t.Fatal(err)
				}
				// The resume reads the listener for the owed recipients, so a changed title is what
				// tells a replay of the saved exclusion from one prepared again from a fresh read.
				r4PreparedRegister(t, s, variant.sessionID, map[string]any{"title": "R4 replacement title", "capabilities": []string{"btw"}, "topics": topics})
				replay := r4PreparedSendBroadcast(t, obs, prefix+"replay", s, version, body, key, "")
				if got, ok := r4PreparedExcludedTitle(replay.body); !ok || got != r4PreparedFirstExcludedTitle(answer.body) {
					t.Errorf("%s broadcast-title/new-recovery %s: the recovery replay did not answer its saved exclusion title (%s)", role.Name, prefix, r4PreparedShape(got))
				}
				r4PreparedRegister(t, s, variant.sessionID, map[string]any{"title": variant.title, "capabilities": []string{"btw"}, "topics": topics})
			}
			if !refusal {
				var recovery []byte
				if err := s.Pool.QueryRow(context.Background(), `select recovery from request_keys where idempotency_key=$1`, key).Scan(&recovery); err != nil {
					t.Fatal(err)
				}
				if got, ok := r4PreparedExcludedTitle(recovery); !ok || got != r4PreparedFirstExcludedTitle(answer.body) {
					t.Errorf("%s broadcast-title/%s %s: the recovery point's exclusion title is not the answer's (%s)", role.Name, name, prefix, r4PreparedShape(got))
				}
			}
			// The settle below waits for every copy the listener holds, which would bring each
			// copy's wake into the span, so the wakes are awaited first, in a slice it leaves out.
			left = append(left, r4AwaitHeldWakeSlice(t, s.identifierRoleStack, role.Name+" after broadcast "+prefix, before["nats_stream_head"]))
			s.quiesce(t, role.Name+" after broadcast "+prefix)
			for probe, delta := range r4SpanProbes(before, captureR4Probes(t, s.Probes), left...) {
				obs.Probes[prefix+probe] = delta
			}
			if !r4PreparedObserveRequestKey(t, obs, prefix+"request_keys", "idempotency_key="+key, s, key) {
				t.Errorf("%s broadcast-title/%s %s: the keyed broadcast left no request_keys row", role.Name, name, prefix)
			}
			r4PreparedObserveRows(t, obs, prefix+"events", []string{"id"}, s, `
				select row_to_json(r)::text from (
					select id, type, actor, payload, notify from events where id > $1 order by id
				) r`, lastEvent)
			if broadcastID, _ := r4PreparedDecodeMember(answer.body, "id").(string); broadcastID != "" {
				r4PreparedObserveRows(t, obs, prefix+"message_deliveries", []string{"message_id", "attempt"}, s, `
					select row_to_json(r)::text from (
						select d.message_id, d.attempt, d.delivery, d.session_id, d.state, d.error, d.duplicate
						from message_deliveries d join messages m on m.id = d.message_id
						where m.broadcast_id = $1 order by m.broadcast_position, d.attempt
					) r`, broadcastID)
			}
			r4PreparedObserveListenerRecord(t, obs, prefix+"listener", s, variant.sessionID)
			r4PreparedEvidence(t, []string{"D20", "D38"}, fmt.Sprintf("role=%s case=%s variant=%d status=%d", role.Name, name, index, answer.status),
				"answer_sha="+r4PreparedDigest(string(answer.body)))
		}
		if name == "session-id-fallback-guard" && raw {
			// The rehearsal refuses no lone-CR session id before its claim, so the head's answer
			// and window are held to B's.
			body := r4PreparedJSON(t, map[string]any{"body": "R4 bad id", "delivery": "aside", "session_ids": []string{"R4BCIDA\rR4BCIDB"}})
			r4PreparedSendBroadcast(t, obs, "invalid-id|create", s, version, body, "r4p-bc-invalid-id", "")
		}
		if name == "session-id-fallback-guard" && !raw && role.Name != "B" && role.Name != "W" {
			key := "r4p-bc-invalid-id"
			body := r4PreparedJSON(t, map[string]any{"body": "R4 bad id", "delivery": "aside", "session_ids": []string{"R4BCIDA\rR4BCIDB"}})
			path := "/api/" + version + "/broadcasts"
			ans, effects := s.windowedCall(t, credPersonalPerson, http.MethodPost, path, body, http.Header{"Idempotency-Key": {key}})
			if ans.status != http.StatusBadRequest || ans.code() != "BROADCAST_INPUT" {
				t.Errorf("invalid session_ids must be refused before claim: status=%d code=%s", ans.status, ans.code())
			}
			// A newly refused lone-CR form stores nothing, request_keys and its recovery rows among it.
			r4RequireOwnWrites(t, "broadcast-title/invalid-session-id", s.identifierRoleStack,
				identifierBuiltRequest{Method: http.MethodPost, Path: path, Body: body, IdempotencyKey: key, Credential: credPersonalPerson}, ans, effects, false)
			r4NativeAssertNoLeakOnH(t, "broadcast-title/invalid-session-id", ans.body, ans.header,
				strings.Split(s.Process.Output.String(), "\n"),
				[]identifierSideTokenPair{{FieldID: "session_ids[]", Left: "R4BCIDA", Right: "R4BCIDB"}}, nil)
			if ans.header.Get("Idempotency-Key") != "" {
				t.Error("invalid session_ids refusal echoed a key before its claim")
			}
			var count int
			if err := s.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key=$1`, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Errorf("invalid session_ids claimed %d request-key rows", count)
			}
		}
		r4PreparedObserveLines(t, obs, s, 0, r4PreparedBroadcastLines())
		r4PreparedObserveSources(t, obs, s)
		return obs
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs = run(*roles.Base)
	}
	hObs := run(roles.Head)
	if raw {
		for index, variant := range variants {
			if !variant.prepared {
				continue
			}
			answer := fmt.Sprintf("v%d|create", index)
			what := "broadcast-title/" + version + "/" + name + " " + answer
			if refusal {
				bText, _ := r4PreparedDecodeMember(bObs.Answers[answer].Body, "error").(string)
				hText, _ := r4PreparedDecodeMember(hObs.Answers[answer].Body, "error").(string)
				r4RequireRaw(t, what+" refusal", "P11-refusal", bText, hText)
				continue
			}
			r4RequireRaw(t, what+" exclusion title", "P11-title",
				r4PreparedFirstExcludedTitle(bObs.Answers[answer].Body), r4PreparedFirstExcludedTitle(hObs.Answers[answer].Body))
		}
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	// Each replay repeats the key its own build's create wrote: new-recovery's after the test
	// cleared the stored answer, so the build answers it from the recovery point, and a refusal's
	// from the kept refusal. Neither answer shows that state, so the list case names it.
	var wToB, bToH r4ComparisonConfig
	for index := range variants {
		answer := fmt.Sprintf("v%d|replay", index)
		if _, replayed := left.Answers[answer]; !replayed {
			continue
		}
		replay := wtobReplayBCreated
		if name == "new-recovery" {
			replay = wtobReplayRecovered
		}
		wToB = r4WToBReplay(wToB, answer, wtobReplayBCreated, replay)
	}
	for index, variant := range variants {
		if !variant.prepared {
			continue
		}
		prefix := fmt.Sprintf("v%d|", index)
		row := "idempotency_key=" + fmt.Sprintf("r4p-bc-%s-%d", name, index)
		if refusal {
			// The refusal's sentence names the left-out session by its title; only that title changes.
			slot := func(rule string, location r4Location) r4PermittedTransform {
				return r4PermittedTransform{RuleID: rule, Location: location, Kind: r4TransformLoneCRToLF, Slot: variant.title}
			}
			stored := slot("P11-refusal-stored", r4TableLocation(prefix+"request_keys", row, "response.error"))
			bToH.Permitted = append(bToH.Permitted,
				slot("P11-refusal", r4JSONLocation(prefix+"create", "$.error")),
				slot("P11-refusal-replay", r4JSONLocation(prefix+"replay", "$.error")),
				stored)
			r4PermitStoredErrors(&bToH, *left, *hObs, prefix+"create", stored.RuleID, r4FixedTransform(stored))
			continue
		}
		// Every copy of the title in the answers and stored rows, but the listener's own record,
		// which no broadcast changes.
		for _, permit := range r4PreparedPermitCopies("P11-title", left, variant.title) {
			if strings.HasSuffix(permit.Location.Answer, "|listener") {
				continue
			}
			bToH.Permitted = append(bToH.Permitted, permit)
		}
		r4PermitStoredAnswerBytes(&bToH, *left, *hObs, "P11-title", "excluded[0].title", variant.title)
	}
	if bObs == nil {
		for answerName, answer := range hObs.Answers {
			if r4PreparedJSONHoldsLoneCR(answer.Body) {
				t.Errorf("broadcast-title/%s: P answer %s holds a raw lone CR", name, answerName)
			}
		}
	}
	if name == "new-recovery" {
		for _, cfg := range []*r4ComparisonConfig{&wToB, &bToH} {
			for index := range variants {
				r4PreparedLeaseRewound(cfg, fmt.Sprintf("v%d|request_keys", index), "idempotency_key="+fmt.Sprintf("r4p-bc-%s-%d", name, index))
			}
		}
	}
	if wObs != nil && bObs != nil {
		r4BindWindows(&wToB, *wObs, *bObs)
		if !refusal {
			predicted, err := r4PreparedBroadcastPredictions(bObs, len(variants))
			if err != nil {
				t.Errorf("broadcast-title/%s/%s: %v", version, name, err)
			}
			wToB = r4WithWToB(wToB, func(c *identifierWToBObservationCase) { c.Fixture.Predicted = predicted })
		}
	}
	r4BindWindows(&bToH, *left, *hObs)
	r4PreparedCompareFor(t, h, "broadcast-title/"+version+"/"+name, wObs, nil, bObs, hObs, wToB, bToH)
}

// r4PreparedBroadcastPredictions is, by create answer, the write_recipients B names for each
// variant's broadcast to r4p-bc-ok-<n> and the variant's session. The variant's session advertises
// btw alone, so the aside broadcast leaves it out and stores one copy, to the ok session: B names
// that copy's message.created event and its attempt 1, pending as the write opens it
// (api/broadcasts.go:361-362 at B). The copy's message id is the one obs's own answer gives it.
func r4PreparedBroadcastPredictions(obs *r4Observation, variants int) (map[string]identifierWToBPrediction, error) {
	type broadcastCopy struct {
		SessionID string `json:"session_id"`
		Message   struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	predicted := map[string]identifierWToBPrediction{}
	for index := range variants {
		name, okID := fmt.Sprintf("v%d|create", index), fmt.Sprintf("r4p-bc-ok-%d", index)
		answer, ok := obs.Answers[name]
		if !ok {
			continue
		}
		var created struct {
			Recipients []broadcastCopy `json:"recipients"`
		}
		if err := json.Unmarshal(answer.Body, &created); err != nil {
			return predicted, fmt.Errorf("%s's %s answer: %w", obs.Role, name, err)
		}
		i := slices.IndexFunc(created.Recipients, func(c broadcastCopy) bool { return c.SessionID == okID })
		if i < 0 {
			return predicted, fmt.Errorf("%s's %s answer names no copy for %s", obs.Role, name, okID)
		}
		predicted[name] = r4NativeMessageWritePrediction(created.Recipients[i].Message.ID, true, "session:"+okID, okID,
			identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"})
	}
	return predicted, nil
}

func r4PreparedBroadcastHistorical(t *testing.T, h *identifierRefusalsHarness, version, name string) {
	roles := r4PreparedRolesOf(h)
	baseSeed, _ := r4PreparedHistoricalSeedRoles(h)
	for index, title := range []string{
		"R4HISTA\rR4HISTB", "R4HIST ordinary", "R4HISTLF\ntitle", "R4HISTCRLF\r\ntitle",
		"R4HISTMIXA\r\r\nR4HISTMIXB", `R4HISTLIT\rtitle`,
	} {
		t.Run(fmt.Sprintf("title-%d", index), func(t *testing.T) {
			bObs := r4PreparedNewObservation(baseSeed.Name)
			hObs := r4PreparedNewObservation(roles.Head.Name)
			base := r4PreparedStartHistorical(t, h, baseSeed, r4PreparedStackOptions{Listener: true, Label: name})
			defer base.stop(t)
			r4PreparedRegister(t, base, "r4p-bc-ok", nil)
			r4PreparedRegister(t, base, "r4p-bc-no", map[string]any{"title": title, "capabilities": []string{"btw"}})
			body := r4PreparedJSON(t, map[string]any{"body": "R4 historical broadcast", "delivery": "aside", "session_ids": []string{"r4p-bc-ok", "r4p-bc-no"}})
			keys := map[*r4Observation]string{bObs: "r4p-broadcast-" + name + "-b", hObs: "r4p-broadcast-" + name + "-h"}
			recoveries := map[*r4Observation]string{}
			broadcastIDs := map[*r4Observation]string{}
			requests, settled := map[*r4Observation]identifierTimeWindow{}, map[*r4Observation]identifierTimeWindow{}
			for _, obs := range []*r4Observation{bObs, hObs} {
				key := keys[obs]
				request := identifierTimeWindow{Start: time.Now()}
				first := base.call(t, credPersonalPerson, http.MethodPost, "/api/"+version+"/broadcasts", body, http.Header{"Idempotency-Key": {key}})
				request.End = time.Now()
				if first.status != http.StatusCreated {
					t.Fatalf("historical producer broadcast status=%d code=%s", first.status, first.code())
				}
				if got, ok := r4PreparedExcludedTitle(first.body); !ok || got != title {
					t.Fatalf("historical producer changed native exclusion title (got %s want %s)", r4PreparedShape(got), r4PreparedShape(title))
				}
				broadcastID, _ := r4PreparedDecodeMember(first.body, "id").(string)
				r4PreparedAwaitBroadcastSettled(t, base, "historical broadcast", broadcastID)
				requests[obs], settled[obs] = request, identifierTimeWindow{Start: request.Start, End: time.Now()}
				if name == "historical-recovery" {
					if _, err := base.Pool.Exec(context.Background(), `update request_keys set status=null,headers=null,response=null,leased_at=$2 where idempotency_key=$1`, key, r4PreparedLeaseRewindAt); err != nil {
						t.Fatal(err)
					}
				}
				var recovery string
				if err := base.Pool.QueryRow(context.Background(), `select recovery::text from request_keys where idempotency_key=$1`, key).Scan(&recovery); err != nil {
					t.Fatal(err)
				}
				if got, ok := r4PreparedExcludedTitle([]byte(recovery)); !ok || got != title {
					t.Fatal("historical recovery did not retain its producer's exact exclusion title")
				}
				recoveries[obs], broadcastIDs[obs] = recovery, broadcastID
			}
			// replay answers the offset of stack's output its replays' lines follow.
			replay := func(obs *r4Observation, stack *r4PreparedStack) int {
				since := len(stack.Process.Output.String())
				key := keys[obs]
				before := r4PreparedKeySnapshot(t, stack, key)
				stateBefore := r4PreparedBroadcastStorage(t, stack, broadcastIDs[obs])
				for _, prefer := range []string{"", "return=representation"} {
					answer := r4PreparedSendBroadcast(t, obs, "replay|prefer="+prefer, stack, version, body, key, prefer)
					if answer.status != http.StatusCreated {
						t.Errorf("%s historical broadcast replay status=%d code=%s", obs.Role, answer.status, answer.code())
					}
					if got, ok := r4PreparedExcludedTitle(answer.body); !ok || got != title {
						t.Errorf("%s historical replay changed stored exclusion title (got %s want %s)", obs.Role, r4PreparedShape(got), r4PreparedShape(title))
					}
				}
				stack.quiesce(t, obs.Role+" after historical replays")
				if !r4PreparedObserveRequestKey(t, obs, "request_keys", "historical", stack, key) {
					t.Errorf("%s historical broadcast: the key's row is gone", obs.Role)
				}
				var recovery string
				if err := stack.Pool.QueryRow(context.Background(), `select recovery::text from request_keys where idempotency_key=$1`, key).Scan(&recovery); err != nil {
					t.Fatal(err)
				}
				if recovery != recoveries[obs] {
					t.Errorf("%s %s: the stored recovery point changed during replay", obs.Role, name)
				}
				if name == "historical-answer" && r4PreparedKeySnapshot(t, stack, key) != before {
					t.Errorf("%s historical-answer: the kept request-key row changed during replay", obs.Role)
				}
				if after := r4PreparedBroadcastStorage(t, stack, broadcastIDs[obs]); after != stateBefore {
					t.Errorf("%s historical replay changed broadcast/message/attempt storage", obs.Role)
				}
				r4PreparedObserveListenerRecord(t, obs, "listener", stack, "r4p-bc-no")
				return since
			}
			lines := r4PreparedBroadcastLines()
			since := replay(bObs, base)
			base.Process.Terminate(t)
			base.Process.WaitExit(t, "stop historical broadcast producer before upgrade")
			r4PreparedObserveLines(t, bObs, base, since, lines)
			r4PreparedObserveSources(t, bObs, base)
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: base, Label: name + "-head"})
			defer head.stop(t)
			r4PreparedObserveLines(t, hObs, head, replay(hObs, head), lines)
			r4PreparedObserveSources(t, hObs, head)
			bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
			if err := bToH.IDBinder.BindPair(keys[bObs], keys[hObs], "idempotency key"); err != nil {
				t.Fatal(err)
			}
			// The B and H keys wrote two broadcasts of one body into one database, so each side's
			// rows are named by the send that wrote them (r4PreparedHistoryBroadcastSources).
			send := "broadcast-title/" + version + "/" + name + " send"
			for obs, stack := range map[*r4Observation]*r4PreparedStack{bObs: base, hObs: head} {
				r4PreparedHistoryBroadcastSources(t, obs, stack, send, "", keys[obs], broadcastIDs[obs], requests[obs], settled[obs])
			}
			if name == "historical-recovery" {
				r4PreparedLeaseRewound(&bToH, "request_keys", "historical")
			}
			r4PreparedCompareFor(t, h, "broadcast-title/"+version+"/"+name, nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
		})
	}
}

func r4PreparedBroadcastStorage(t *testing.T, stack *r4PreparedStack, id string) string {
	t.Helper()
	var snapshot string
	if err := stack.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'broadcasts', (select jsonb_agg(to_jsonb(b) order by b.id) from broadcasts b where b.id = $1),
			'messages', (select jsonb_agg(to_jsonb(m) order by m.id) from messages m where m.broadcast_id = $1),
			'message_deliveries', (select jsonb_agg(to_jsonb(d) order by d.message_id, d.attempt)
				from message_deliveries d join messages m on m.id = d.message_id where m.broadcast_id = $1)
		)::text`, id).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
