package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	carriedQuestion = "What is word 1?"
	carriedWriter   = "s1"
)

type release70Listener struct {
	mu           sync.Mutex
	routine      int
	sends        []listenerwire.SendRequest
	refuse       int
	refusal      string
	kept         bool
	roles        []string
	rolesOnSend  []string
	registryRead int
	registryDown bool
	registryGone bool
	state        listenerwire.SessionState
	lastSeen     int64
	stored       map[string]bool
	copies       []string
	held         map[string]string
	dropReply    bool
}

func (l *release70Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	l.mu.Lock()
	defer l.mu.Unlock()
	if session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/"); found && r.Method == http.MethodGet {
		l.registryRead++
		if l.registryDown && len(l.sends) > 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the registry cannot be read"}`))
			return
		}
		if l.registryGone {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"session not found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(listenerwire.SessionInfo{SessionID: session, State: cmp.Or(l.state, listenerwire.SessionLive),
			LastSeen: l.lastSeen, Roles: slices.Clone(l.roles)})
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
		if r.URL.Path == "/v1/messages/send/routine-v1" {
			l.routine++
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid json"}`))
		return
	}
	l.sends = append(l.sends, send)
	l.roles = append(l.roles, l.rolesOnSend...)
	if l.refuse != 0 {
		w.WriteHeader(l.refuse)
		_, _ = w.Write([]byte(cmp.Or(l.refusal, `{"error":"the listener refuses the classless send"}`)))
		return
	}
	repeat := send.IdempotencyKey != "" && l.stored[send.IdempotencyKey]
	if !repeat {
		if l.stored == nil {
			l.stored = map[string]bool{}
		}
		l.stored[send.IdempotencyKey] = true
		l.copies = append(l.copies, contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{Text: send.Message}).DedupeKey)
	}
	if l.dropReply {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	if repeat {
		_ = json.NewEncoder(w).Encode(map[string]any{"event_id": cmp.Or(l.held[send.IdempotencyKey], "ev-carried-side-question"), "recipient": send.TargetSession, "duplicate": true})
		return
	}
	if l.kept {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "ev-carried-side-question", "recipient": send.TargetSession,
			"kept": true, "kept_until": time.Now().Add(time.Hour).Unix()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"event_id": "ev-carried-side-question", "recipient": send.TargetSession})
}

func (l *release70Listener) taken() ([]listenerwire.SendRequest, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends), l.routine
}

func (l *release70Listener) storedCopies() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.copies)
}

func handedOverKey(dedupeKey string, seq uint64) string {
	sum := sha256.Sum256([]byte(dedupeKey + "|kept|" + strconv.FormatUint(seq, 10)))
	return "takeover." + hex.EncodeToString(sum[:16])
}

func (r carrierRig) copyEvent(t *testing.T) string {
	t.Helper()
	var event string
	if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(side_question_copy_event_id, '') from definitions where id = $1::uuid`, r.id).Scan(&event); err != nil {
		t.Fatalf("read the copy event id definition %s records: %v", r.id, err)
	}
	return event
}

type carriedRow struct {
	Owed, Unavailable, Sent bool
	Writer, Question        string
}

type carrierRig struct {
	database *store.Store
	listener *release70Listener
	url, id  string
}

func newCarrierRig(t *testing.T) carrierRig {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	listener := &release70Listener{}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CARRY', 'Carried questions', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('CARRY-1', 'CARRY', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CARRY-1', 'CARRY', 'glossary', 'glossary.md', 'doc', '{"kind":"user","id":"alice"}') returning id
		)
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, side_question_writer, side_question_text, created_at)
		select gen_random_uuid(), 'alice', document.id, array['word 1'], $1, $2, true, $1, $2, now() - interval '10 seconds' from document
		returning id::text`, carriedWriter, carriedQuestion).Scan(&id); err != nil {
		t.Fatalf("seed the side question: %v", err)
	}
	return carrierRig{database: database, listener: listener, url: server.URL, id: id}
}

func (r carrierRig) read(t *testing.T) carriedRow {
	t.Helper()
	var row carriedRow
	if err := r.database.Pool.QueryRow(t.Context(), `
		select question_owed, side_question_unavailable_at is not null, side_question_sent_at is not null,
			coalesce(writer, ''), coalesce(agent_question, '')
		from definitions where id = $1::uuid`, r.id).Scan(&row.Owed, &row.Unavailable, &row.Sent, &row.Writer, &row.Question); err != nil {
		t.Fatalf("read definition %s's side question: %v", r.id, err)
	}
	return row
}

func (r carrierRig) sendAsThisRelease(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	server := &core.Server{Deps: core.Deps{Store: r.database, Envoy: dispatchenvoy.New(r.url,
		dispatchenvoy.WithAccountTokenFile(carrierTokenFile(t)))}}
	if err := graphkit.Of(server).ResumeSideQuestion(ctx, ctx, r.id); err != nil {
		t.Fatalf("this release's send of the side question: %v", err)
	}
	if row := r.read(t); !row.Owed || !row.Unavailable {
		t.Fatalf("after this release's send to a listener of legion-envoy-v70.0.0: %+v, want the question owed and marked unavailable", row)
	}
}

func (r carrierRig) age(t *testing.T, by time.Duration) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `update definitions set created_at = now() - $2::interval where id = $1::uuid`,
		r.id, conversationkit.IntervalOf(by)); err != nil {
		t.Fatalf("make definition %s %s old: %v", r.id, by, err)
	}
}

const release82LapsedQuestion = `(question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))` +
	` and (agent_answer is not null or created_at + $1::interval <= now())`

const release82LapseSideQuestions = `
			update definitions set question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end
			where ` + release82LapsedQuestion + ` and id in (
				select id from definitions
				where ` + release82LapsedQuestion + `
				order by created_at
				limit $2
			)`

func (r carrierRig) lapseAsRelease82(t *testing.T) {
	t.Helper()
	r.lapseAsRelease82After(t, core.SideQuestionWait)
}

func (r carrierRig) lapseAsRelease82After(t *testing.T, wait time.Duration) {
	t.Helper()
	settled, err := r.database.Pool.Exec(t.Context(), release82LapseSideQuestions,
		conversationkit.IntervalOf(wait), 100, conversationkit.IntervalOf(graphkit.SideQuestionClaimBound))
	if err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("the lapse of legion-envoy-v82.0.0's sweep (b19cafb0 internal/dispatch/api/graph/delivery_sweep.go:103,116-123) settled %d questions (%v), want the one",
			settled.RowsAffected(), err)
	}
	if row := r.read(t); row.Owed || row.Writer != "" || row.Question != "" {
		t.Fatalf("after legion-envoy-v82.0.0's lapse: %+v, want it settled with its writer and question erased", row)
	}
}

func (r carrierRig) carry(t *testing.T) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runSubcommand(t.Context(), []string{"carry-side-questions"}, envGetter(map[string]string{
		"DATABASE_URL": r.database.Pool.Config().ConnString(), "ENVOY_URL": r.url,
		"ENVOY_ACCOUNT_TOKEN_FILE": carrierTokenFile(t),
	}), &out, &errOut)
	return code, "stdout:\n" + out.String() + "stderr:\n" + errOut.String()
}

func carrierTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(path, []byte("carrier-test-token\n"), 0o600); err != nil {
		t.Fatalf("write the Envoy account token: %v", err)
	}
	return path
}

func TestTheCarrierDeliversASideQuestionAnEarlierReleaseSettledAfterAWayBack(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.sendAsThisRelease(t)
	rig.age(t, model.IntentMaxRetryAge-time.Hour)
	rig.lapseAsRelease82(t)
	code, printed := rig.carry(t)
	sends, _ := rig.listener.taken()
	if code != 0 || len(sends) != 1 {
		t.Fatalf("after the way back, carry-side-questions exited %d and the listener of legion-envoy-v70.0.0 took %d sends on /v1/messages/send, want exit 0 and one send; the question is undelivered\n%s",
			code, len(sends), printed)
	}
	if send := sends[0]; send.Source != "dispatch" || send.TargetSession != carriedWriter || !strings.HasPrefix(send.Message, carriedQuestion) ||
		send.ControllerDelivery != "" || send.GuardAutomaticDelivery {
		t.Fatalf("send = %+v, want the classless Dispatch side question %q to %s", send, carriedQuestion, carriedWriter)
	}
	if row := rig.read(t); row.Owed || !row.Sent || row.Writer != carriedWriter || row.Question != carriedQuestion {
		t.Fatalf("after the carrier: %+v, want the question sent, side_question_sent_at set, with its writer and question back", row)
	}
	if want := "definition " + rig.id + ": session " + carriedWriter + ": delivered\n"; !strings.Contains(printed, want) {
		t.Fatalf("carry-side-questions printed no receipt line %q\n%s", want, printed)
	}
}

func TestTheCarrierLeavesWhatThisReleasesForwardPathLeaves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		unavailable bool
		earlier     bool
		age         time.Duration
		refuse      int
		code        int
		summary     string
		want        carriedRow
	}{
		{"control: its intent day has ended", true, false, model.IntentMaxRetryAge + time.Second, 0, 0,
			"carry-side-questions: 0 side questions owed after the way back", carriedRow{Unavailable: true}},
		{"control: the earlier release wrote it, so it keeps no copy", false, true, core.SideQuestionWait + time.Second, 0, 0,
			"carry-side-questions: 0 side questions owed after the way back", carriedRow{}},
		{"control: a listener of this release refuses the classless send", true, false, time.Hour, http.StatusServiceUnavailable, 3,
			"carry-side-questions: 1 side questions owed after the way back: delivered 0, kept 0, owed 1, unsent 0",
			carriedRow{Owed: true, Unavailable: true, Writer: carriedWriter, Question: carriedQuestion}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.listener.mu.Lock()
			rig.listener.refuse = row.refuse
			rig.listener.mu.Unlock()
			if row.unavailable {
				rig.sendAsThisRelease(t)
			}
			if row.earlier {
				if _, err := rig.database.Pool.Exec(t.Context(), `update definitions set side_question_writer = null, side_question_text = null where id = $1::uuid`, rig.id); err != nil {
					t.Fatalf("write the question as the earlier release does: %v", err)
				}
			}
			rig.age(t, row.age)
			rig.lapseAsRelease82(t)
			code, printed := rig.carry(t)
			sends, _ := rig.listener.taken()
			if code != row.code || !strings.Contains(printed, row.summary) {
				t.Fatalf("carry-side-questions exited %d, want %d with %q\n%s", code, row.code, row.summary, printed)
			}
			if row.refuse == 0 && len(sends) != 0 {
				t.Fatalf("the listener took %d sends, want none\n%s", len(sends), printed)
			}
			if got := rig.read(t); got != row.want {
				t.Fatalf("after the carrier: %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestTheCarrierReplaysNoSideQuestionWhoseDeliveryWasWitnessed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		unavailable bool
		witness     string
		want        carriedRow
	}{
		{"delivered while the dedicated endpoint served, with no send marked unavailable", false,
			`update definitions set question_owed = false, side_question_claimed_at = null, side_question_writer = null, side_question_text = null where id = $1::uuid`,
			carriedRow{Writer: carriedWriter, Question: carriedQuestion}},
		{"delivered by this release's forward path after a send marked it unavailable", true,
			`update definitions set question_owed = false, side_question_claimed_at = null, side_question_sent_at = now(), side_question_writer = null, side_question_text = null where id = $1::uuid`,
			carriedRow{Unavailable: true, Sent: true, Writer: carriedWriter, Question: carriedQuestion}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			if row.unavailable {
				rig.sendAsThisRelease(t)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), row.witness, rig.id); err != nil {
				t.Fatalf("store the witnessed delivery: %v", err)
			}
			rig.age(t, time.Hour)
			code, printed := rig.carry(t)
			sends, _ := rig.listener.taken()
			if len(sends) != 0 {
				t.Fatalf("the listener took %d sends, want none: the carrier replayed a delivered side question\n%s", len(sends), printed)
			}
			if code != 0 || !strings.Contains(printed, "carry-side-questions: 0 side questions owed after the way back") {
				t.Fatalf("carry-side-questions exited %d, want 0 with no side question owed\n%s", code, printed)
			}
			if got := rig.read(t); got != row.want {
				t.Fatalf("after the carrier: %+v, want %+v", got, row.want)
			}
		})
	}
}

func (r carrierRig) another(t *testing.T) carrierRig {
	t.Helper()
	next := r
	if err := r.database.Pool.QueryRow(t.Context(), `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, side_question_writer, side_question_text, created_at)
		select gen_random_uuid(), person, artifact_id, array['word 2'], $2, $3, true, $2, $3, now() from definitions where id = $1::uuid
		returning id::text`, r.id, carriedWriter, carriedQuestion).Scan(&next.id); err != nil {
		t.Fatalf("seed a second side question: %v", err)
	}
	return next
}

func TestTheCarrierDeliversAQuestionThatAppearedAfterItsFirstRun(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name  string
		lapse bool
	}{
		{"W1: the earlier release's sweep settled it before the final run", true},
		{"W2: this release's API still serves and keeps it owed", false},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			first := newCarrierRig(t)
			first.sendAsThisRelease(t)
			if shape.lapse {
				first.age(t, time.Hour)
				first.lapseAsRelease82(t)
			}
			if code, printed := first.carry(t); code != 0 || !strings.Contains(printed, "definition "+first.id+": session "+carriedWriter+": delivered\n") {
				t.Fatalf("the first run exited %d, want 0 with the first question delivered\n%s", code, printed)
			}
			later := first.another(t)
			later.sendAsThisRelease(t)
			if shape.lapse {
				later.lapseAsRelease82After(t, 0)
			}
			code, printed := later.carry(t)
			if code != 0 || !strings.Contains(printed, "definition "+later.id+": session "+carriedWriter+": delivered\n") {
				t.Fatalf("the final run exited %d, want 0 with the question that appeared after the first run delivered\n%s", code, printed)
			}
			if strings.Contains(printed, "definition "+first.id) {
				t.Fatalf("the final run sent the first run's question again\n%s", printed)
			}
			if sends, _ := first.listener.taken(); len(sends) != 2 || sends[1].TargetSession != carriedWriter || !strings.HasPrefix(sends[1].Message, carriedQuestion) {
				t.Fatalf("the listener took %+v, want the two questions, the second to %s", sends, carriedWriter)
			}
			if got := later.read(t); got != (carriedRow{Unavailable: true, Sent: true, Writer: carriedWriter, Question: carriedQuestion}) {
				t.Fatalf("after the final run: %+v, want it sent", got)
			}
		})
	}
}

func TestTheCarrierKeepsOwedAQuestionAnEarlierListenerRefuses(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.listener.mu.Lock()
			rig.listener.refuse = status
			rig.listener.mu.Unlock()
			rig.sendAsThisRelease(t)
			rig.age(t, time.Hour)
			rig.lapseAsRelease82(t)
			code, printed := rig.carry(t)
			summary := "carry-side-questions: 1 side questions owed after the way back: delivered 0, kept 0, owed 1, unsent 0"
			if code != 3 || !strings.Contains(printed, summary) {
				t.Fatalf("carry-side-questions exited %d, want 3 with %q: a refusal of the earlier release's route must keep the question owed\n%s",
					code, summary, printed)
			}
			if got, want := rig.read(t), (carriedRow{Owed: true, Unavailable: true, Writer: carriedWriter, Question: carriedQuestion}); got != want {
				t.Fatalf("after the carrier: %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheCarrierSettlesAQuestionToAGoneSessionAsTheForwardPathDoes(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.listener.mu.Lock()
	rig.listener.refuse = http.StatusNotFound
	rig.listener.refusal = `{"error":"no live session ` + carriedWriter + `; this listener does not know when it last registered","state":"gone"}`
	rig.listener.mu.Unlock()
	rig.sendAsThisRelease(t)
	rig.age(t, time.Hour)
	rig.lapseAsRelease82(t)
	code, printed := rig.carry(t)
	line := "definition " + rig.id + ": session " + carriedWriter + ": gone: "
	summary := "carry-side-questions: 1 side questions owed after the way back: delivered 0, kept 0, owed 0, unsent 0, gone 1"
	if code != 0 || !strings.Contains(printed, line) || !strings.Contains(printed, summary) {
		t.Fatalf("carry-side-questions exited %d, want 0 with the line %q and %q\n%s", code, line, summary, printed)
	}
	if !strings.Contains(printed, "; rule: ") || !strings.Contains(printed, "internal/dispatch/api/core/definitions.go:") {
		t.Fatalf("the gone line names no rule of this release's forward path by file and line\n%s", printed)
	}
	if got := rig.read(t); got != (carriedRow{}) {
		t.Fatalf("after the carrier: %+v, want it settled unsent as ResumeSideQuestion settles it", got)
	}
}

func (r carrierRig) deadline(t *testing.T) string {
	t.Helper()
	var created time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select created_at from definitions where id = $1::uuid`, r.id).Scan(&created); err != nil {
		t.Fatalf("read definition %s's creation: %v", r.id, err)
	}
	return created.Add(model.IntentMaxRetryAge).UTC().Format(time.RFC3339)
}

func TestTheCarrierKeepsAKeptQuestionKeptWhenARepeatOfItsKeyAnswers200(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		forget    bool
		duplicate string
	}{
		{"the listener answers the repeat as a duplicate of the copy it keeps", false, "duplicate true"},
		{"the listener answers the repeat with no duplicate mark", true, "duplicate false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.listener.mu.Lock()
			rig.listener.kept = true
			rig.listener.mu.Unlock()
			rig.sendAsThisRelease(t)
			rig.age(t, time.Hour)
			rig.lapseAsRelease82(t)
			kept := "definition " + rig.id + ": session " + carriedWriter + ": kept"
			deadline := "; deadline " + rig.deadline(t) + "\n"
			if code, printed := rig.carry(t); code != 3 || !strings.Contains(printed, kept+deadline) {
				t.Fatalf("the first run exited %d, want 3 with %q: a kept copy is no delivery\n%s", code, kept+deadline, printed)
			}
			rig.listener.mu.Lock()
			rig.listener.kept = false
			if row.forget {
				rig.listener.stored = nil
			}
			rig.listener.mu.Unlock()
			envelope := "definition " + rig.id + ": envelope ev-carried-side-question, " + row.duplicate + "\n"
			code, printed := rig.carry(t)
			if code != 3 || !strings.Contains(printed, kept+": ") || !strings.Contains(printed, deadline) || !strings.Contains(printed, envelope) ||
				strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": delivered") {
				t.Fatalf("the run whose send the listener answered 200 (%s) after it kept the question's copy exited %d, want 3 with the question still kept for %s with its deadline and %q: only a take proves a kept copy delivered\n%s",
					row.duplicate, code, carriedWriter, envelope, printed)
			}
			if got := rig.read(t); got.Sent || !got.Owed {
				t.Fatalf("after the 200 answer (%s): %+v, want it owed and unsent while no take of its copy is proven", row.duplicate, got)
			}
			sends, _ := rig.listener.taken()
			if len(sends) != 2 || sends[0].IdempotencyKey != "definition:"+rig.id || sends[1].IdempotencyKey != sends[0].IdempotencyKey {
				t.Fatalf("the listener took %+v, want two sends under the key definition:%s", sends, rig.id)
			}
		})
	}
}

func TestTheCarrierDeliversOnceAQuestionThatTCommittedAndNeverTried(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	plain := rig.another(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set created_at = now() - interval '1 hour', question_owed = false,
			side_question_writer = writer, side_question_text = agent_question, side_question_claimed_at = now() - $2::interval
		where id = $1::uuid`, rig.id, conversationkit.IntervalOf(graphkit.SideQuestionClaimBound+time.Second)); err != nil {
		t.Fatalf("commit a question whose claimed send never returned: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update definitions set created_at = now() - interval '1 hour', question_owed = false,
			side_question_writer = null, side_question_text = null where id = $1::uuid`, plain.id); err != nil {
		t.Fatalf("deliver the plain-path question: %v", err)
	}
	var earlier string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		select gen_random_uuid(), person, artifact_id, array['word 3'], writer, agent_question, true, now() from definitions where id = $1::uuid
		returning id::text`, plain.id).Scan(&earlier); err != nil {
		t.Fatalf("write a question as the earlier release does: %v", err)
	}
	rig.lapseAsRelease82(t)
	code, printed := rig.carry(t)
	if code != 0 || !strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": delivered\n") {
		t.Fatalf("the first run exited %d, want 0 with the question T committed and never tried delivered\n%s", code, printed)
	}
	if strings.Contains(printed, plain.id) || strings.Contains(printed, earlier) {
		t.Fatalf("the carrier sent the question T delivered on the plain path or the question the earlier release wrote and sends itself\n%s", printed)
	}
	if code, printed := rig.carry(t); code != 0 || !strings.Contains(printed, "carry-side-questions: 0 side questions owed after the way back") {
		t.Fatalf("the second run exited %d, want 0 with nothing owed: a delivered question is carried once\n%s", code, printed)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 1 || sends[0].TargetSession != carriedWriter || !strings.HasPrefix(sends[0].Message, carriedQuestion) {
		t.Fatalf("the listener took %+v, want the one question to %s", sends, carriedWriter)
	}
}

func TestTheCarrierTellsTheRecipientWhereTheEarlierReleaseTakesTheAnswer(t *testing.T) {
	t.Parallel()
	for _, subject := range []struct {
		name string
		ask  bool
	}{
		{"a document's definition: the document's comment route", false},
		{"the definition of an ask on an issue: the issue's comment route", true},
	} {
		t.Run(subject.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			var route string
			if subject.ask {
				if _, err := rig.database.Pool.Exec(t.Context(), `
					with ask as (
						insert into asks (issue_key, author, question, state)
						values ('CARRY-1', '{"kind":"user","id":"alice"}', 'Which word?', 'open') returning id
					)
					update definitions set artifact_id = null, ask_id = ask.id from ask where definitions.id = $1::uuid`, rig.id); err != nil {
					t.Fatalf("move the definition to an ask on CARRY-1: %v", err)
				}
				route = "POST /api/v2/issues/CARRY-1/comments"
			} else {
				var artifact string
				if err := rig.database.Pool.QueryRow(t.Context(), `select artifact_id::text from definitions where id = $1::uuid`, rig.id).Scan(&artifact); err != nil {
					t.Fatalf("read the definition's document: %v", err)
				}
				route = "POST /api/v2/artifacts/" + artifact + "/comments"
			}
			rig.sendAsThisRelease(t)
			rig.age(t, time.Hour)
			rig.lapseAsRelease82(t)
			code, printed := rig.carry(t)
			sends, _ := rig.listener.taken()
			if code != 0 || len(sends) != 1 {
				t.Fatalf("carry-side-questions exited %d with %d sends, want 0 with one\n%s", code, len(sends), printed)
			}
			start := `"Answer to definition ` + rig.id + `:"`
			if message := sends[0].Message; !strings.HasPrefix(message, carriedQuestion+"\n\n") || !strings.Contains(message, route) || !strings.Contains(message, start) {
				t.Fatalf("the carried question reads %q, want %q, then the route %s that the earlier release serves for an answer after 60 seconds, and the start %s",
					message, carriedQuestion, route, start)
			}
			if line := "definition " + rig.id + ": answer route: " + route + "\n"; !strings.Contains(printed, line) {
				t.Fatalf("carry-side-questions printed no line %q\n%s", line, printed)
			}
		})
	}
}

const carriedController = "legion-carry-controller"

func TestTheCarrierSendsNoQuestionToAControllerAsTheForwardPathSendsNone(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.sendAsThisRelease(t)
	rig.age(t, time.Hour)
	rig.lapseAsRelease82(t)
	rig.listener.mu.Lock()
	rig.listener.roles = []string{"legion-carry-architect", carriedController}
	rig.listener.mu.Unlock()
	code, printed := rig.carry(t)
	line := "definition " + rig.id + ": session " + carriedWriter + ": controller: the recipient holds the controller role " + carriedController
	summary := "delivered 0, kept 0, owed 0, unsent 0, gone 0, controller 1"
	if code != 0 || !strings.Contains(printed, line) || !strings.Contains(printed, summary) || !strings.Contains(printed, "; rule: ") {
		t.Fatalf("carry-side-questions exited %d, want 0 with %q, its rule and %q\n%s", code, line, summary, printed)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 0 {
		t.Fatalf("the listener took %+v, want no send to a session that holds a controller role", sends)
	}
	if got := rig.read(t); got != (carriedRow{}) {
		t.Fatalf("after the carrier: %+v, want it settled unsent as ResumeSideQuestion settles the guarded route's refusal", got)
	}
}

func TestTheCarrierFailsARunWhoseRecipientTookAControllerRoleDuringTheSend(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.sendAsThisRelease(t)
	rig.age(t, time.Hour)
	rig.lapseAsRelease82(t)
	rig.listener.mu.Lock()
	rig.listener.rolesOnSend = []string{carriedController}
	rig.listener.mu.Unlock()
	code, printed := rig.carry(t)
	line := "definition " + rig.id + ": session " + carriedWriter + ": unproven: "
	if code != 3 || !strings.Contains(printed, line) || !strings.Contains(printed, carriedController) {
		t.Fatalf("carry-side-questions exited %d, want 3 with %q naming %s\n%s", code, line, carriedController, printed)
	}
	rig.listener.mu.Lock()
	reads := rig.listener.registryRead
	rig.listener.mu.Unlock()
	if reads < 2 {
		t.Fatalf("the carrier read the recipient's roles %d times, want once before and once after the send", reads)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 1 {
		t.Fatalf("the listener stored %d copies, want the one copy that the bound accepts for this race, delivered with no keep", len(sends))
	}
	code, printed = rig.carry(t)
	line = "definition " + rig.id + ": session " + carriedWriter + ": controller: the recipient holds the controller role " + carriedController
	if code != 0 || !strings.Contains(printed, line) {
		t.Fatalf("the next run exited %d, want 0 with %q: an unproven question stays listed until a run proves it\n%s", code, line, printed)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 1 {
		t.Fatalf("the listener stored %d copies after the next run, want still the one copy", len(sends))
	}
}

func TestTheCarrierListsAnUnprovenQuestionAgainUntilARunProvesIt(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.sendAsThisRelease(t)
	rig.age(t, time.Hour)
	rig.lapseAsRelease82(t)
	rig.listener.mu.Lock()
	rig.listener.registryDown = true
	rig.listener.mu.Unlock()
	line := "definition " + rig.id + ": session " + carriedWriter + ": unproven: "
	for run := 1; run <= 2; run++ {
		if code, printed := rig.carry(t); code != 3 || !strings.Contains(printed, line) || !strings.Contains(printed, ", unproven 1") {
			t.Fatalf("run %d exited %d, want 3 with %q and the question counted unproven\n%s", run, code, line, printed)
		}
	}
	if sends, _ := rig.listener.taken(); len(sends) != 1 {
		t.Fatalf("the listener stored %d copies, want one: a run sends nothing while the recipient's roles cannot be read", len(sends))
	}
	rig.listener.mu.Lock()
	rig.listener.registryDown = false
	rig.listener.mu.Unlock()
	if code, printed := rig.carry(t); code != 0 || !strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": delivered\n") {
		t.Fatalf("the run after the roles read again exited %d, want 0 with the question delivered\n%s", code, printed)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 2 || sends[1].IdempotencyKey != "definition:"+rig.id || sends[0].IdempotencyKey != sends[1].IdempotencyKey {
		t.Fatalf("the listener took %+v, want the question sent again under its own key definition:%s", sends, rig.id)
	}
	if code, printed := rig.carry(t); code != 0 || !strings.Contains(printed, "carry-side-questions: 0 side questions owed after the way back") {
		t.Fatalf("the last run exited %d, want 0 with nothing owed\n%s", code, printed)
	}
}

func TestTheCarrierResendsAKeptQuestionOnlyInsideItsDeadline(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	lastSeen := time.Now().Add(-3 * time.Hour).UnixMilli()
	rig.listener.mu.Lock()
	rig.listener.kept = true
	rig.listener.state, rig.listener.lastSeen = listenerwire.SessionState("stopped"), lastSeen
	rig.listener.mu.Unlock()
	rig.sendAsThisRelease(t)
	rig.age(t, time.Hour)
	rig.lapseAsRelease82(t)
	if code, printed := rig.carry(t); code != 3 || !strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": kept; deadline "+rig.deadline(t)+"\n") {
		t.Fatalf("the first run exited %d, want 3 with the question kept to %s until its deadline\n%s", code, carriedWriter, printed)
	}
	rig.age(t, model.IntentMaxRetryAge+time.Second)
	expired := "definition " + rig.id + ": session " + carriedWriter + ": expired: "
	proof := "proof: the earlier listener last saw session " + carriedWriter + " at " + time.UnixMilli(lastSeen).UTC().Format(time.RFC3339) +
		" (state stopped), more than 15m0s before its copy was first kept at "
	code, printed := rig.carry(t)
	if code != 0 || !strings.Contains(printed, expired) || !strings.Contains(printed, proof) || !strings.Contains(printed, "; deadline "+rig.deadline(t)+"\n") ||
		!strings.Contains(printed, "carry-side-questions: 1 side questions owed after the way back") || !strings.Contains(printed, ", expired 1\n") {
		t.Fatalf("the run past created_at + %s exited %d, want 0 with the kept question printed expired with %q and its deadline: its writer was last seen 3 h before the keep, so it had no live session for the rest of the question's time\n%s",
			model.IntentMaxRetryAge, code, proof, printed)
	}
	if code, printed := rig.carry(t); code != 0 || !strings.Contains(printed, "carry-side-questions: 0 side questions owed after the way back") {
		t.Fatalf("the run after the expiry exited %d, want 0 with nothing listed: an expired question is listed once\n%s", code, printed)
	}
	if sends, _ := rig.listener.taken(); len(sends) != 1 {
		t.Fatalf("the listener took %d sends, want the one inside the question's deadline: a resend past it may store a second copy", len(sends))
	}
}

func TestTheCarrierExpiresAKeptQuestionOnlyWithProofItsWriterWasNotLiveAfterTheKeep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		lastSeen  time.Duration
		state     listenerwire.SessionState
		seenAgain bool
		gone      bool
	}{
		{"the writer was seen after the keep, before the deadline", -3 * time.Hour, listenerwire.SessionUnresponsive, true, false},
		{"the writer was last seen 5 minutes before the keep", -5 * time.Minute, listenerwire.SessionUnresponsive, false, false},
		{"the earlier listener holds no record of the writer", -3 * time.Hour, listenerwire.SessionState("stopped"), false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.listener.mu.Lock()
			rig.listener.kept = true
			rig.listener.state, rig.listener.lastSeen = row.state, time.Now().Add(row.lastSeen).UnixMilli()
			rig.listener.mu.Unlock()
			rig.sendAsThisRelease(t)
			rig.age(t, time.Hour)
			rig.lapseAsRelease82(t)
			if code, printed := rig.carry(t); code != 3 || !strings.Contains(printed, ": kept; deadline ") {
				t.Fatalf("the first run exited %d, want 3 with the question kept\n%s", code, printed)
			}
			rig.listener.mu.Lock()
			if row.seenAgain {
				rig.listener.lastSeen = time.Now().UnixMilli()
			}
			rig.listener.registryGone = row.gone
			rig.listener.mu.Unlock()
			rig.age(t, model.IntentMaxRetryAge+time.Second)
			unproven := "definition " + rig.id + ": session " + carriedWriter + ": unproven: "
			deadline := "; deadline " + rig.deadline(t) + "\n"
			for run := 2; run <= 3; run++ {
				code, printed := rig.carry(t)
				if code != 3 || !strings.Contains(printed, unproven) || !strings.Contains(printed, deadline) || strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": expired") ||
					!strings.Contains(printed, ", unproven 1") {
					t.Fatalf("run %d past the deadline exited %d, want 3 with %q and its deadline, never expired: nothing proves that %s had no live session after the keep (RunbookOrderReview v8 finding 3)\n%s",
						run, code, unproven, carriedWriter, printed)
				}
			}
			if got := rig.read(t); got.Sent || !got.Owed {
				t.Fatalf("after the runs past the deadline: %+v, want it owed and unsent, not settled", got)
			}
			if sends, _ := rig.listener.taken(); len(sends) != 1 {
				t.Fatalf("the listener took %d sends, want the one inside the question's deadline", len(sends))
			}
		})
	}
}

func TestTheCarrierPrintsTheDedupeKeyOfTheCopyTheListenerStoredWhetherOrNotItsReplyArrives(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		dropReply bool
		code      int
		answer    string
	}{
		{name: "the listener stores the copy and the connection closes before its reply", dropReply: true, code: 3, answer: "owed"},
		{name: "the listener's reply arrives", code: 0, answer: "delivered"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.sendAsThisRelease(t)
			rig.age(t, model.IntentMaxRetryAge-time.Hour)
			rig.lapseAsRelease82(t)
			rig.listener.mu.Lock()
			rig.listener.dropReply = row.dropReply
			rig.listener.mu.Unlock()
			code, printed := rig.carry(t)
			copies := rig.listener.storedCopies()
			if code != row.code || len(copies) == 0 || !strings.Contains(printed, "definition "+rig.id+": session "+carriedWriter+": "+row.answer) {
				t.Fatalf("carry-side-questions exited %d with the listener holding %d copies, want exit %d, the copy stored and the question %s\n%s",
					code, len(copies), row.code, row.answer, printed)
			}
			for _, key := range copies {
				if key != copies[0] {
					t.Fatalf("the listener stored copies under the dedupe keys %q, want one key on every try", copies)
				}
			}
			if want := "definition " + rig.id + ": dedupe key " + copies[0] + "\n"; !strings.Contains(printed, want) {
				t.Fatalf("carry-side-questions printed no line %q, the dedupe key of the copy the listener stored; a delivered copy cannot be matched to this run (RunbookOrderReview v9)\n%s",
					want, printed)
			}
			envelope := "definition " + rig.id + ": envelope ev-carried-side-question, duplicate false\n"
			if strings.Contains(printed, envelope) != !row.dropReply {
				t.Fatalf("carry-side-questions printed the envelope line %q: %t, want %t: only a reply that arrives names the envelope\n%s",
					envelope, strings.Contains(printed, envelope), !row.dropReply, printed)
			}
			if !row.dropReply {
				return
			}
			rig.listener.mu.Lock()
			rig.listener.dropReply = false
			rig.listener.mu.Unlock()
			code, printed = rig.carry(t)
			unproven := "definition " + rig.id + ": session " + carriedWriter + ": unproven: the listener answered 200 as a duplicate of copy ev-carried-side-question stored under this key before this send"
			envelope = "definition " + rig.id + ": envelope ev-carried-side-question, duplicate true\n"
			if code != 3 || !strings.Contains(printed, unproven) || !strings.Contains(printed, envelope) {
				t.Fatalf("the run after the lost reply exited %d, want 3 with %q and %q: no answer tied the stored copy to this carrier, and the earlier release's API sends the same key (RunbookOrderReview v10 finding 4)\n%s",
					code, unproven, envelope, printed)
			}
		})
	}
}

func TestTheCarrierCallsACopyItCannotTieToItsOwnSendUnproven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		ownFirst bool
	}{
		{name: "the earlier release's API stored the copy before the carrier's first send"},
		{name: "the listener holds another publisher's copy after the carrier recorded its own", ownFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCarrierRig(t)
			rig.sendAsThisRelease(t)
			rig.age(t, model.IntentMaxRetryAge-time.Hour)
			rig.lapseAsRelease82(t)
			key := "definition:" + rig.id
			sent := 0
			if row.ownFirst {
				rig.listener.mu.Lock()
				rig.listener.registryDown = true
				rig.listener.mu.Unlock()
				if code, printed := rig.carry(t); code != 3 || rig.copyEvent(t) != "ev-carried-side-question" {
					t.Fatalf("the first run exited %d and recorded copy %q, want 3 with copy ev-carried-side-question recorded\n%s", code, rig.copyEvent(t), printed)
				}
				sent = 1
			}
			rig.listener.mu.Lock()
			rig.listener.registryDown = false
			rig.listener.stored = map[string]bool{key: true}
			rig.listener.held = map[string]string{key: "ev-earlier-api"}
			rig.listener.mu.Unlock()
			unproven := "definition " + rig.id + ": session " + carriedWriter + ": unproven: the listener answered 200 as a duplicate of copy ev-earlier-api stored under this key before this send; the earlier release's API sends the same key definition:" + rig.id + ", and nothing ties that copy to this carrier; deadline "
			envelope := "definition " + rig.id + ": envelope ev-earlier-api, duplicate true\n"
			keyLine := "definition " + rig.id + ": dedupe key agent." + carriedWriter + ".definition:" + rig.id + "\n"
			for run := 1; run <= 2; run++ {
				code, printed := rig.carry(t)
				if code != 3 || !strings.Contains(printed, unproven) || !strings.Contains(printed, envelope) || !strings.Contains(printed, keyLine) {
					t.Fatalf("run %d with the copy ev-earlier-api under %s exited %d, want 3 with %q, %q and %q: nothing ties that copy to this carrier (RunbookOrderReview v10 finding 4)\n%s",
						run, key, code, unproven, envelope, keyLine, printed)
				}
			}
			if sends, _ := rig.listener.taken(); len(sends) != sent+2 {
				t.Fatalf("the listener took %d sends, want %d: the question stays listed while it is unproven", len(sends), sent+2)
			}
		})
	}
}

func TestTheCarrierRecordsTheEventIDThatItsCopyKeepsThroughAHandover(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	rig.sendAsThisRelease(t)
	rig.age(t, model.IntentMaxRetryAge-time.Hour)
	rig.lapseAsRelease82(t)
	code, printed := rig.carry(t)
	copies := rig.listener.storedCopies()
	if code != 0 || len(copies) != 1 {
		t.Fatalf("carry-side-questions exited %d with %d copies stored, want 0 with one\n%s", code, len(copies), printed)
	}
	handedEvent, handedKey := "ev-carried-side-question", handedOverKey(copies[0], 1)
	if !strings.Contains(printed, "definition "+rig.id+": envelope "+handedEvent+", duplicate false\n") || strings.Contains(printed, handedKey) {
		t.Fatalf("carry-side-questions printed %q, want the envelope line naming %s, the event id a handed-over copy keeps (legion-envoy-v70.0.0 9405a008 cmd/listener/role_handover.go:496,508-511), and not the takeover key %s",
			printed, handedEvent, handedKey)
	}
	if got := rig.copyEvent(t); got != handedEvent {
		t.Fatalf("definition %s records copy %q, want %s: the link to the copy is its event id, which a handover keeps", rig.id, got, handedEvent)
	}
}

func TestThisReleaseSendsASideQuestionOnlyOnTheRoutineRoute(t *testing.T) {
	t.Parallel()
	rig := newCarrierRig(t)
	ctx := t.Context()
	server := &core.Server{Deps: core.Deps{Store: rig.database, Envoy: dispatchenvoy.New(rig.url,
		dispatchenvoy.WithAccountTokenFile(carrierTokenFile(t)))}}
	for _, send := range []struct {
		name string
		run  func() error
	}{
		{name: "the API's first send (graphkit.Server.ResumeSideQuestion, called at graph/graphkit/definition_run.go:93)", run: func() error {
			return graphkit.Of(server).ResumeSideQuestion(ctx, ctx, rig.id)
		}},
		{name: "the delivery-resume worker's resend (graph.Server.SendOwedSideQuestions, graph/delivery_sweep.go:24-82)", run: func() error {
			(&graph.Server{Server: server}).SendOwedSideQuestions(ctx, []string{rig.id})()
			return nil
		}},
	} {
		_, before := rig.listener.taken()
		if err := send.run(); err != nil {
			t.Fatalf("%s: %v", send.name, err)
		}
		sends, routine := rig.listener.taken()
		if routine <= before || len(sends) != 0 {
			t.Fatalf("after %s the listener of legion-envoy-v70.0.0 saw %d sends on /v1/messages/send/routine-v1 (%d before) and %d on /v1/messages/send, want more on the routine route and none on the plain route: this release sends a side question only on the routine route, with no fallback (Spec 3)",
				send.name, routine, before, len(sends))
		}
		if row := rig.read(t); !row.Owed || !row.Unavailable {
			t.Fatalf("after %s: %+v, want the question still owed and marked unavailable", send.name, row)
		}
	}
}
