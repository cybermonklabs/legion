//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
	body := map[string]any{
		"session_id": sessionID, "dir": "/work/r4", "host": "r4-machine", "title": "R4 session",
		"topics": []string{"notifications.agent." + sessionID}, "capabilities": []string{"aside"},
		"delivery": map[string]bool{"consumer": true},
	}
	for key, value := range fields {
		body[key] = value
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/interests/subscribe"), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, string(encoded))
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

// r4PreparedSendBroadcast sends one keyed broadcast and adds its answer to obs as name.
func r4PreparedSendBroadcast(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, version, body, key, prefer string) httpAnswer {
	t.Helper()
	header := http.Header{"Idempotency-Key": {key}}
	if prefer != "" {
		header.Set("Prefer", prefer)
	}
	win := identifierTimeWindow{Start: time.Now()}
	answer := s.call(t, credPersonalPerson, http.MethodPost, "/api/"+version+"/broadcasts", body, header)
	win.End = time.Now()
	r4PreparedObserveAnswer(obs, name, http.MethodPost, answer, win)
	return answer
}

// r4PreparedObserveListenerTitle adds the native listener's own record of sessionID's title,
// which no broadcast may change.
func r4PreparedObserveListenerTitle(t *testing.T, obs *r4Observation, table string, s *r4PreparedStack, sessionID string) {
	t.Helper()
	stored := r4PreparedListenerRead(t, s, "/v1/registry/"+url.PathEscape(sessionID))
	if stored.status != http.StatusOK {
		t.Fatalf("%s native registry read status=%d", s.Role, stored.status)
	}
	var native struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(stored.body, &native); err != nil {
		t.Fatal(err)
	}
	r4PreparedObserveRow(obs, table, "session", map[string]any{"title": native.Title})
}

// r4PreparedBroadcastFacts is what one program's own database stored for one broadcast: the create
// time of the broadcast and of each of its messages, and each delivery attempt's envelope id.
type r4PreparedBroadcastFacts struct {
	created  map[string]time.Time
	envelope map[string]string
}

func r4PreparedReadBroadcastFacts(t *testing.T, s *r4PreparedStack, broadcastID string) r4PreparedBroadcastFacts {
	t.Helper()
	ctx := context.Background()
	facts := r4PreparedBroadcastFacts{created: map[string]time.Time{}, envelope: map[string]string{}}
	var created time.Time
	if err := s.Pool.QueryRow(ctx, `select created_at from broadcasts where id = $1`, broadcastID).Scan(&created); err != nil {
		t.Fatalf("%s read broadcast create time: %v", s.Role, err)
	}
	facts.created[broadcastID] = created
	messages, err := s.Pool.Query(ctx, `select id::text, created_at from messages where broadcast_id = $1`, broadcastID)
	if err != nil {
		t.Fatalf("%s read broadcast messages: %v", s.Role, err)
	}
	for messages.Next() {
		var id string
		var at time.Time
		if err := messages.Scan(&id, &at); err != nil {
			t.Fatalf("%s scan broadcast message: %v", s.Role, err)
		}
		facts.created[id] = at
	}
	messages.Close()
	deliveries, err := s.Pool.Query(ctx, `
		select d.message_id::text, d.attempt, d.envelope_id from message_deliveries d
		join messages m on m.id = d.message_id where m.broadcast_id = $1 and d.envelope_id is not null`, broadcastID)
	if err != nil {
		t.Fatalf("%s read broadcast deliveries: %v", s.Role, err)
	}
	for deliveries.Next() {
		var messageID, envelope string
		var attempt int
		if err := deliveries.Scan(&messageID, &attempt, &envelope); err != nil {
			t.Fatalf("%s scan broadcast delivery: %v", s.Role, err)
		}
		facts.envelope[fmt.Sprintf("%s/%d", messageID, attempt)] = envelope
	}
	deliveries.Close()
	return facts
}

// r4PreparedDeclareBroadcastFacts declares, at every broadcast or message object that the two
// observations' answers and stored responses share, its created_at as each program's own stored
// create time, and each delivery's envelope_id as the pair of envelope ids the two databases
// stored for that attempt. factsOf answers the facts of the broadcast an answer or table names.
// An id or attempt a database stored nothing for is an error, so a wrong value fails.
func r4PreparedDeclareBroadcastFacts(cfg *r4ComparisonConfig, left, right *r4Observation, leftFacts, rightFacts func(name string) (r4PreparedBroadcastFacts, bool)) error {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	if cfg.TableIDPaths == nil {
		cfg.TableIDPaths = map[string]string{}
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	var walk func(path string, l, r any, lf, rf r4PreparedBroadcastFacts, ids map[string]string, times map[string]identifierTimestampBinding) error
	walk = func(path string, l, r any, lf, rf r4PreparedBroadcastFacts, ids map[string]string, times map[string]identifierTimestampBinding) error {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok {
				return nil
			}
			lid, _ := lv["id"].(string)
			rid, _ := rv["id"].(string)
			if lid == "" || rid == "" {
				break
			}
			if _, has := lv["created_at"]; has {
				lt, lok := lf.created[lid]
				rt, rok := rf.created[rid]
				if !lok || !rok {
					return fmt.Errorf("%s names an id whose create time its database did not store (left=%t right=%t)", path, lok, rok)
				}
				times[path+".created_at"] = identifierTimestampBinding{SourceColumn: "stored created_at", LeftExpected: lt, RightExpected: rt}
			}
			ld, _ := lv["deliveries"].([]any)
			rd, _ := rv["deliveries"].([]any)
			for index := range min(len(ld), len(rd)) {
				lo, _ := ld[index].(map[string]any)
				ro, _ := rd[index].(map[string]any)
				if lo == nil || ro == nil || lo["envelope_id"] == nil || ro["envelope_id"] == nil {
					continue
				}
				la, _ := lo["attempt"].(json.Number)
				ra, _ := ro["attempt"].(json.Number)
				le, lok := lf.envelope[lid+"/"+la.String()]
				re, rok := rf.envelope[rid+"/"+ra.String()]
				if !lok || !rok {
					return fmt.Errorf("%s.deliveries[%d] answers an envelope id its database did not store for that attempt (left=%t right=%t)", path, index, lok, rok)
				}
				ids[fmt.Sprintf("%s.deliveries[%d].envelope_id", path, index)] = "message_deliveries.envelope_id"
				if err := cfg.IDBinder.BindPair(le, re, "message_deliveries.envelope_id"); err != nil {
					return err
				}
			}
		case []any:
			rv, ok := r.([]any)
			if !ok {
				return nil
			}
			for index := range min(len(lv), len(rv)) {
				if err := walk(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index], lf, rf, ids, times); err != nil {
					return err
				}
			}
			return nil
		default:
			return nil
		}
		lv, rv := l.(map[string]any), r.(map[string]any)
		for key, member := range lv {
			if other, ok := rv[key]; ok {
				if err := walk(path+"."+key, member, other, lf, rf, ids, times); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for name, leftAnswer := range left.Answers {
		rightAnswer, ok := right.Answers[name]
		lf, lok := leftFacts(name)
		rf, rok := rightFacts(name)
		if !ok || !lok || !rok {
			continue
		}
		lb, lerr := decodeStrictJSON(leftAnswer.Body)
		rb, rerr := decodeStrictJSON(rightAnswer.Body)
		if lerr != nil || rerr != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.IDPaths == nil {
			answerCfg.IDPaths = map[string]string{}
		}
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		if err := walk("$", lb, rb, lf, rf, answerCfg.IDPaths, answerCfg.TimestampPaths); err != nil {
			return fmt.Errorf("answer %s: %w", name, err)
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
	for table, leftRows := range left.Tables {
		lf, lok := leftFacts(table)
		rf, rok := rightFacts(table)
		if !strings.HasSuffix(table, "request_keys") || !lok || !rok {
			continue
		}
		rightRows := right.Tables[table]
		for index := range min(len(leftRows), len(rightRows)) {
			root := fmt.Sprintf("table:%s[%s].response", table, leftRows[index].Key)
			if err := walk(root, leftRows[index].Columns["response"], rightRows[index].Columns["response"], lf, rf, cfg.TableIDPaths, cfg.TableTimestamps); err != nil {
				return fmt.Errorf("table %s: %w", table, err)
			}
		}
	}
	return nil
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

	facts := map[*r4Observation]map[string]r4PreparedBroadcastFacts{}
	run := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		facts[obs] = map[string]r4PreparedBroadcastFacts{}
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: true, Label: "broadcast-" + name})
		defer s.stop(t)
		for index, variant := range variants {
			prefix := fmt.Sprintf("v%d|", index)
			okID := fmt.Sprintf("r4p-bc-ok-%d", index)
			topics := []string{fmt.Sprintf("notifications.agent.r4p-bc-topic-%d", index)}
			registration := r4PreparedTryRegister(t, s, variant.sessionID, map[string]any{"title": variant.title, "capabilities": []string{"btw"}, "topics": topics})
			if registration.status != http.StatusOK {
				if name != "session-id-fallback-guard" {
					t.Fatalf("%s native registration refused: status=%d", role.Name, registration.status)
				}
				// The native listener refuses this session id at registration, so no send can name
				// it; the refusal's status is what the programs are compared on.
				r4PreparedObserveRow(obs, prefix+"registration", "session", map[string]any{"status": registration.status})
				r4PreparedEvidence(t, []string{"D20", "D38"}, fmt.Sprintf("role=%s case=%s variant=%d native registration refused status=%d", role.Name, name, index, registration.status))
				continue
			}
			ids := []string{variant.sessionID}
			if !refusal {
				r4PreparedRegister(t, s, okID, nil)
				ids = []string{okID, variant.sessionID}
			}
			key := fmt.Sprintf("r4p-bc-%s-%d", name, index)
			body := r4PreparedJSON(t, map[string]any{"body": "R4 broadcast fixture", "delivery": "aside", "session_ids": ids})
			s.quiesce(t, role.Name+" before broadcast "+prefix)
			before := captureR4Probes(t, s.Probes)
			var lastEvent int64
			if err := s.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&lastEvent); err != nil {
				t.Fatal(err)
			}
			answer := r4PreparedSendBroadcast(t, obs, prefix+"create", s, version, body, key, "")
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
			s.quiesce(t, role.Name+" after broadcast "+prefix)
			for probe, delta := range r4ProbeDelta(before, captureR4Probes(t, s.Probes)) {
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
				facts[obs][prefix] = r4PreparedReadBroadcastFacts(t, s, broadcastID)
			}
			r4PreparedObserveListenerTitle(t, obs, prefix+"listener", s, variant.sessionID)
			r4PreparedEvidence(t, []string{"D20", "D38"}, fmt.Sprintf("role=%s case=%s variant=%d status=%d", role.Name, name, index, answer.status),
				"answer_sha="+r4PreparedDigest(string(answer.body)))
		}
		if name == "session-id-fallback-guard" && role.Name != "B" && role.Name != "W" {
			key := "r4p-bc-invalid-id"
			body := r4PreparedJSON(t, map[string]any{"body": "R4 bad id", "delivery": "aside", "session_ids": []string{"R4BCIDA\rR4BCIDB"}})
			ans := s.call(t, credPersonalPerson, http.MethodPost, "/api/"+version+"/broadcasts", body, http.Header{"Idempotency-Key": {key}})
			if ans.status != http.StatusBadRequest || ans.code() != "BROADCAST_INPUT" {
				t.Errorf("invalid session_ids must be refused before claim: status=%d code=%s", ans.status, ans.code())
			}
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

	var permitted []r4PermittedTransform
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
			permitted = append(permitted,
				slot("P11-refusal", r4JSONLocation(prefix+"create", "$.error")),
				slot("P11-refusal-replay", r4JSONLocation(prefix+"replay", "$.error")),
				slot("P11-refusal-stored", r4TableLocation(prefix+"request_keys", row, "response.error")))
			continue
		}
		// Every copy of the title in the answers and stored rows, but the listener's own record,
		// which no broadcast changes.
		for _, permit := range r4PreparedPermitCopies("P11-title", bObs, variant.title) {
			if permit.Location.Kind == r4LocTableColumn && strings.HasSuffix(permit.Location.Table, "|listener") {
				continue
			}
			permitted = append(permitted, permit)
		}
	}
	if bObs == nil {
		for answerName, answer := range hObs.Answers {
			if r4PreparedJSONHoldsLoneCR(answer.Body) {
				t.Errorf("broadcast-title/%s: P answer %s holds a raw lone CR", name, answerName)
			}
		}
	}
	// Compatibility list v1 maps neither fresh broadcast answers nor broadcast recovery replays,
	// so W-to-B applies no rule and any write_recipients difference stays an unexplained failure.
	factsOf := func(obs *r4Observation) func(name string) (r4PreparedBroadcastFacts, bool) {
		return func(name string) (r4PreparedBroadcastFacts, bool) {
			prefix, _, found := strings.Cut(name, "|")
			if !found {
				return r4PreparedBroadcastFacts{}, false
			}
			got, ok := facts[obs][prefix+"|"]
			return got, ok
		}
	}
	declare := func(cfg *r4ComparisonConfig, left, right *r4Observation) {
		if left == nil || right == nil {
			return
		}
		if err := r4PreparedDeclareBroadcastFacts(cfg, left, right, factsOf(left), factsOf(right)); err != nil {
			t.Errorf("broadcast-title/%s/%s: %s-to-%s stored facts: %v", version, name, left.Role, right.Role, err)
		}
		if name == "new-recovery" {
			for index := range variants {
				r4PreparedLeaseRewound(cfg, fmt.Sprintf("v%d|request_keys", index), "idempotency_key="+fmt.Sprintf("r4p-bc-%s-%d", name, index))
			}
		}
	}
	wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{Permitted: permitted}
	declare(&wToB, wObs, bObs)
	declare(&bToH, bObs, hObs)
	r4PreparedCompare(t, "broadcast-title/"+version+"/"+name, wObs, nil, bObs, hObs, wToB, bToH)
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
			for _, obs := range []*r4Observation{bObs, hObs} {
				key := keys[obs]
				first := base.call(t, credPersonalPerson, http.MethodPost, "/api/"+version+"/broadcasts", body, http.Header{"Idempotency-Key": {key}})
				if first.status != http.StatusCreated {
					t.Fatalf("historical producer broadcast status=%d code=%s", first.status, first.code())
				}
				if got, ok := r4PreparedExcludedTitle(first.body); !ok || got != title {
					t.Fatalf("historical producer changed native exclusion title (got %s want %s)", r4PreparedShape(got), r4PreparedShape(title))
				}
				broadcastID, _ := r4PreparedDecodeMember(first.body, "id").(string)
				r4PreparedAwaitBroadcastSettled(t, base, "historical broadcast", broadcastID)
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
			replay := func(obs *r4Observation, stack *r4PreparedStack) {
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
				r4PreparedObserveListenerTitle(t, obs, "listener", stack, "r4p-bc-no")
				r4PreparedObserveSources(t, obs, stack)
			}
			replay(bObs, base)
			base.Process.Terminate(t)
			base.Process.WaitExit(t, "stop historical broadcast producer before upgrade")
			head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: base, Label: name + "-head"})
			defer head.stop(t)
			replay(hObs, head)
			bToH := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
			if err := bToH.IDBinder.BindPair(keys[bObs], keys[hObs], "idempotency key"); err != nil {
				t.Fatal(err)
			}
			storedFacts := map[*r4Observation]r4PreparedBroadcastFacts{}
			for obs, id := range broadcastIDs {
				storedFacts[obs] = r4PreparedReadBroadcastFacts(t, base, id)
			}
			factsOf := func(obs *r4Observation) func(string) (r4PreparedBroadcastFacts, bool) {
				return func(string) (r4PreparedBroadcastFacts, bool) { return storedFacts[obs], true }
			}
			if err := r4PreparedDeclareBroadcastFacts(&bToH, bObs, hObs, factsOf(bObs), factsOf(hObs)); err != nil {
				t.Errorf("broadcast-title/%s/%s: stored facts: %v", version, name, err)
			}
			if name == "historical-recovery" {
				r4PreparedLeaseRewound(&bToH, "request_keys", "historical")
			}
			r4PreparedCompare(t, "broadcast-title/"+version+"/"+name, nil, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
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
