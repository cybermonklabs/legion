//go:build twobuild && testhooks

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rollPersonEvents     = 27_000
	rollPersonRecipients = 50_000
	rollAgentRecipients  = 1_000
	rollSessions         = 600

	rollConnections = 4
	rollPace        = 250 * time.Millisecond
	rollKinds       = 4
	rollOfEachSort  = 50

	rollRoutedSession   = "roll-routed"
	rollFollowerSession = "roll-follower"
	rollAskerSession    = "roll-asker"
	rollWriterSession   = "roll-writer"
	rollHeldSession     = "roll-held"
	rollToldSession     = "roll-told"

	rollBesides = 12
	rollRetries = 6

	rollWriteWithin = 3 * time.Second
	rollWaitWithin  = 20 * time.Second
)

var rollTiedBefore = []string{rollRoutedSession, rollFollowerSession, "roll-mentioned-0", "roll-mentioned-1", rollHolderOf("roll-role-0")}

const rollCommentIDFillMigration = 20270101061119

const (
	rollPrevious = "previous"
	rollCurrent  = "current"
)

const sendsOfAttemptsSQL = `
	select coalesce(d.comment_id, i.post_id)::text, coalesce(d.target, i.target), coalesce(d.attempt, i.attempt), coalesce(d.send_key, ''),
		i.state is not distinct from 'pending' or d.send_key is not null and d.send_ended_at is null,
		row(d.send_event_id, d.send_event_owner, d.send_event_seq, d.send_key, d.send_queued_at, d.send_tries, d.send_first_tried_at, d.send_next_try_at,
			d.send_last_error, d.send_holder, d.send_holder_epoch, d.send_ended_at, coalesce(d.send_outcome, 'pending'), d.send_receipt_event_id)::text,
		row(i.event_id, i.event_owner, i.event_seq, i.dedupe_id, i.created_at, i.attempt_count, i.first_tried_at, i.next_attempt_at,
			i.last_error, i.holder_at_send, i.holder_epoch_at_send, i.settled_at, i.state, i.receipt_event_id)::text
	from comment_deliveries d full join delivery_intents i on i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
	where coalesce(d.comment_id, i.post_id) = any($1::uuid[])
	order by 1, 2, 3`

type rollSend struct {
	Post, Target       string
	Attempt            int64
	Key                string
	Waits              bool
	OnAttempt, InQueue string
}

const rollAboutAComment = `(type like 'comment.%' and type <> 'comment.delivery')`

var rollMaintenancePassLine = logLine("dispatch duty: leased pass ran", "lease", usecases.MaintenanceLeaseForTest)

const rollSeedPersonsComments = `
	with said as (
		insert into events (seq, type, actor, payload, notify, created_at,
			owner, parties, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties,
			writer_person, writer_recorded, writer_decides, writer_project_known, writer_origin)
		select 0, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()), true, at,
			'person:alice', '{person:alice}', '{*}', false, '{}', '{}', false, '{}', 'alice', false, true, true, 'owner'
		from generate_series(1, $1::int) n, lateral (select now() - interval '3 days' + n * interval '1 second' as at) times
		order by n
		returning id, created_at
	), sent as (
		select id, created_at, array(select 'notifications.agent.seeded-' || (n + k) % $3 from generate_series(1, case when n <= $2 - $1 then 2 else 1 end) k) as destinations
		from (select id, created_at, row_number() over (order by id) as n from said) numbered
	), delivered as (
		insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, destinations from sent
	), caught_up as (
		insert into event_recipients_catch_up (published_at, event_id)
		select created_at, id from said order by created_at desc, id desc limit 1
		on conflict (one) do update set published_at = excluded.published_at, event_id = excluded.event_id
	)
	insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
	select sent.id, 'session', substr(copy.subject, length('notifications.agent.') + 1), 'published', copy.place, true, false, sent.created_at
	from sent, unnest(sent.destinations) with ordinality as copy(subject, place)`

const rollSeedAgentsComments = `
	with said as (
		insert into events (seq, type, actor, payload, notify, created_at,
			target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties,
			writer_recorded, writer_project_known, writer_origin)
		select 0, 'comment.created', '{"kind":"session","id":"seeded-writer"}', jsonb_build_object('id', gen_random_uuid()), true, at,
			'{*}', false, '{}', '{}', false, '{}', false, true, 'conversation'
		from generate_series(1, $1::int) n, lateral (select now() - interval '12 hours' + n * interval '1 second' as at) times
		order by n
		returning id, created_at
	), sent as (
		select id, created_at, 'seeded-' || row_number() over (order by id) % $2 as session from said
	), delivered as (
		insert into event_delivery_state (id, published_at, published_destinations)
		select id, created_at, array['notifications.agent.' || session] from sent
	)
	insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
	select id, 'session', session, 'route', 1, false, false, created_at
	from sent`

type rollListener struct {
	intentListener
	urls    map[string]string
	holding map[string]bool
	held    chan struct{}
}

func startRollListener(t *testing.T) *rollListener {
	t.Helper()
	l := &rollListener{urls: map[string]string{}, holding: map[string]bool{}, held: make(chan struct{}, 8)}
	for _, build := range []string{rollPrevious, rollCurrent} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.answer(build, w, r) }))
		t.Cleanup(server.Close)
		l.urls[build] = server.URL
	}
	return l
}

func (l *rollListener) envOf(build string) map[string]string {
	env := l.quickSweepEnv()
	env["ENVOY_URL"] = l.urls[build]
	return env
}

func (l *rollListener) sentBy(build string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := 0
	for _, send := range l.answered {
		if send.by == build {
			sent++
		}
	}
	return sent
}

func rollHolderOf(role string) string { return "holder-of-" + role }

func (l *rollListener) holdAnswersTo(sessions ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, session := range sessions {
		l.holding[session] = true
	}
}

func (l *rollListener) answer(build string, w http.ResponseWriter, r *http.Request) {
	role, named := strings.CutPrefix(r.URL.Path, "/v1/roles/")
	switch {
	case r.Method == http.MethodGet && named:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": role, "holder": rollHolderOf(role), "holder_state": "live", "title": rollHolderOf(role),
			"capabilities": []string{"steer", "aside", "btw"},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		l.store(build, w, r)
	default:
		l.serve(w, r)
	}
}

func (l *rollListener) store(build string, w http.ResponseWriter, r *http.Request) {
	var send struct {
		TargetSession  string `json:"target_session"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || json.Unmarshal(body, &send) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	duplicate := slices.ContainsFunc(l.answered, func(prior intentSend) bool {
		return prior.key == send.IdempotencyKey && prior.recipient == send.TargetSession
	})
	l.answered = append(l.answered, intentSend{key: send.IdempotencyKey, recipient: send.TargetSession, duplicate: duplicate, by: build})
	envelope := fmt.Sprintf("envelope-%d", len(l.answered))
	hold := l.holding[send.TargetSession]
	delete(l.holding, send.TargetSession)
	l.mu.Unlock()
	if hold {
		l.held <- struct{}{}
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": send.TargetSession, "state": "connected", "duplicate": duplicate,
	})
}

type deliveryRoll struct {
	*twoBuilds
	listener     *rollListener
	load         *rollLoad
	began, phase time.Time
}

func (r *deliveryRoll) ended(t *testing.T, phase string) {
	t.Helper()
	now := time.Now()
	t.Logf("delivery-roll phase=%s ms=%d total_ms=%d", phase, now.Sub(r.phase).Milliseconds(), now.Sub(r.began).Milliseconds())
	r.phase = now
}

func (r *deliveryRoll) counted(t *testing.T, what string, value int) {
	t.Helper()
	t.Logf("delivery-roll count=%s value=%d", what, value)
}

func (r *deliveryRoll) wantAtLeast(t *testing.T, what string, got, want int) {
	t.Helper()
	r.counted(t, what, got)
	if got < want {
		t.Errorf("%s = %d, want at least %d", what, got, want)
	}
}

func (r *deliveryRoll) wantNone(t *testing.T, what, want string, found []string) {
	t.Helper()
	r.counted(t, what, len(found))
	if len(found) != 0 {
		t.Errorf("%s = %d, want none: %s; the first of them:\n%s", what, len(found), want, strings.Join(found[:min(len(found), 5)], "\n"))
	}
}

func (r *deliveryRoll) databaseNow(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func (r *deliveryRoll) seedSentEvents(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := storetest.WithoutStatementTimeout(ctx, r.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, seed := range []struct {
			statement string
			arguments []any
			rows      int64
		}{
			{rollSeedPersonsComments, []any{rollPersonEvents, rollPersonRecipients, rollSessions}, rollPersonRecipients},
			{rollSeedAgentsComments, []any{rollAgentRecipients, rollSessions}, rollAgentRecipients},
		} {
			written, err := tx.Exec(ctx, seed.statement, seed.arguments...)
			if err != nil {
				return err
			}
			if written.RowsAffected() != seed.rows {
				return fmt.Errorf("%d recipients written, want %d", written.RowsAffected(), seed.rows)
			}
		}
		return fillSeededCommentIDs(ctx, tx)
	}); err != nil {
		t.Fatalf("write the recipients of events that are sent already: %v", err)
	}
	if _, err := r.database.Pool.Exec(ctx, `analyze events, event_delivery_state, event_recipients`); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
	r.counted(t, "seeded_recipients", rollPersonRecipients+rollAgentRecipients)
}

func fillSeededCommentIDs(ctx context.Context, tx pgx.Tx) error {
	var ranBeforeTheSeed bool
	if err := tx.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, rollCommentIDFillMigration).Scan(&ranBeforeTheSeed); err != nil || !ranBeforeTheSeed {
		return err
	}
	fill, err := store.MigrationText(rollCommentIDFillMigration)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, fill)
	return err
}

func (r *deliveryRoll) tellTroublesOnFailure(t *testing.T, process *dispatchProcess) {
	t.Helper()
	name := r.buildName(process)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		troubles := process.linesMatching(lineWant{what: "a severity above INFO", holds: func(line dispatchlog.Line) bool {
			return line.Level != "INFO" && line.Level != "DEBUG"
		}})
		t.Logf("the %s logged %d lines above INFO, the last of them:\n%s", name, len(troubles), rawLines(troubles[max(0, len(troubles)-20):]))
	})
}

func (r *deliveryRoll) startRollPrevious(t *testing.T) *dispatchProcess {
	t.Helper()
	previous := r.startPrevious(t, r.listener.envOf(rollPrevious))
	r.tellTroublesOnFailure(t, previous)
	t.Logf("delivery-roll previous=%q", r.previousName())
	return previous
}

func (r *deliveryRoll) awaitLine(t *testing.T, process *dispatchProcess, want lineWant) {
	t.Helper()
	untilWithin(t, rollWaitWithin, testwait.Poll, "the "+r.buildName(process)+" to log a line of "+want.String(), func() (int, bool) {
		lines := len(process.linesMatching(want))
		return lines, lines > 0
	})
}

func (r *deliveryRoll) awaitSent(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	untilWithin(t, rollWaitWithin, testwait.Poll, "no event to be left unsent and no mention to be left owed", func() (string, bool) {
		var unsent, owed int
		if err := r.database.Pool.QueryRow(ctx, `select (select count(*) from event_delivery where `+unpublishedEventPredicate+`),
			(`+owedSendsSQL+`)`).Scan(&unsent, &owed); err != nil {
			t.Fatalf("count the unsent events and the owed mentions: %v", err)
		}
		return fmt.Sprintf("%d events unsent, %d mentions owed", unsent, owed), unsent == 0 && owed == 0
	})
}

func (r *deliveryRoll) killDuringSend(t *testing.T, previous, current *dispatchProcess) {
	t.Helper()
	current.awaitLinesQueuedSoFar(t)
	if current.loggedLine(outboxHoldTookLine) {
		t.Errorf("the %s took the right to send while the %s ran, so an event sent before the kill can be of either", r.buildName(current), r.previousName())
	}
	r.listener.holdAnswersTo(rollHeldSession)
	r.load.mention(previous, rollPrevious, "session:"+rollHeldSession, rollHeldSession, false)
	untilWithin(t, rollWaitWithin, testwait.Poll, "the listener to hold back the answer to the "+r.previousName()+"'s send", func() (int, bool) {
		return len(r.listener.held), len(r.listener.held) > 0
	})
	r.kill(t, previous)
}

func (r *deliveryRoll) kill(t *testing.T, process *dispatchProcess) {
	t.Helper()
	if err := process.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s: %v", r.buildName(process), err)
	}
	process.WaitExit(t, "SIGKILL")
}

func (r *deliveryRoll) ageAgentsRowsPastTheCleanUp(t *testing.T) {
	t.Helper()
	aged, err := r.database.Pool.Exec(testwait.Context(t), `update events set created_at = created_at - interval '1 day' where actor ->> 'id' = 'seeded-writer'`)
	if err != nil || aged.RowsAffected() != rollAgentRecipients {
		t.Fatalf("age the events of the rows that a clean-up of the %s can delete: %d changed, want %d: %v", r.previousName(), aged.RowsAffected(), rollAgentRecipients, err)
	}
}

type rollPost struct {
	id, build, target, recipient, reaches, reason string
	follows, onNoIssue                            bool
	attempts                                      int
}

type rollWrite struct {
	build, what string
	began       time.Time
	took        time.Duration
	repeat      bool
}

type rollLoad struct {
	listener       *rollListener
	plain, routed  string
	threads, roots string
	asks, question string
	serial         atomic.Int64

	mu      sync.Mutex
	posts   []rollPost
	asked   []rollPost
	retried []rollPost
	routes  []string
	answers map[string]int
	besides map[string]int
	writes  []rollWrite
	faults  []string
}

func newRollLoad(t *testing.T, listener *rollListener, process *dispatchProcess) *rollLoad {
	t.Helper()
	l := &rollLoad{listener: listener, answers: map[string]int{}, besides: map[string]int{}}
	project := uniqueProjectKey(t, "DR")
	process.createProject(t, project, "Delivery across a roll")
	l.plain, _ = process.createIssueIn(t, project, "Mentions across a roll", "")
	l.routed, _ = process.createIssueIn(t, project, "A route across a roll", "")
	l.threads, _ = process.createIssueIn(t, project, "A thread across a roll", "")
	process.call(t, http.MethodPatch, "/api/v1/issues/"+l.routed, jsonBody(t, map[string]string{"route": "session:" + rollRoutedSession}), http.StatusOK)
	l.roots = process.mention(t, l.threads, "The first comment of the thread")
	process.call(t, http.MethodPut, "/api/v2/comments/"+l.roots+"/followers/"+rollFollowerSession, "", http.StatusOK)
	l.asks, _ = process.createIssueIn(t, project, "A question across a roll", "")
	var ask struct {
		ID string `json:"id"`
	}
	opened := process.call(t, http.MethodPost, "/api/v1/issues/"+l.asks+"/asks", `{"question":"Ship it?","options":[{"label":"Ship"},{"label":"Hold"}]}`, http.StatusCreated)
	if err := json.Unmarshal(opened, &ask); err != nil || ask.ID == "" {
		t.Fatalf("decode the question of the load: %v: %s", err, opened)
	}
	l.question = ask.ID
	if answer := process.send(t, http.MethodPut, "/api/v1/asks/"+l.question+"/followers/"+rollAskerSession,
		jsonBody(t, map[string]any{"actor": map[string]string{"kind": "session", "id": rollAskerSession}}), agentBearer()); answer.status != http.StatusNoContent {
		t.Fatalf("%s follows the question: %s", rollAskerSession, answer)
	}
	return l
}

func (l *rollLoad) issues() []string { return []string{l.plain, l.routed, l.threads, l.asks} }

func (l *rollLoad) write(process *dispatchProcess, build, what, path string, body map[string]any, header http.Header, repeat bool) (id string, landed bool) {
	encoded, err := json.Marshal(body)
	if err != nil {
		l.fault("%s on the %s build: encode the body: %v", what, build, err)
		return "", false
	}
	header.Set("Idempotency-Key", fmt.Sprintf("roll-%d", l.serial.Add(1)))
	id, landed = l.post(process, build, what, path, string(encoded), header, false)
	if !landed || !repeat {
		return id, landed
	}
	again, landed := l.post(process, build, what, path, string(encoded), header, true)
	if landed && again != id {
		l.fault("the repeat of %s on the %s build answers %s, want %s, the write that it repeats", what, build, again, id)
	}
	return id, landed
}

func (l *rollLoad) send(process *dispatchProcess, build, what, method, path, body string, header http.Header, want int, repeat bool) (answer httpAnswer, landed bool) {
	began := time.Now()
	answer, err := process.trySend(method, path, body, header)
	took := time.Since(began)
	l.mu.Lock()
	l.writes = append(l.writes, rollWrite{build: build, what: what, began: began, took: took, repeat: repeat})
	l.mu.Unlock()
	switch {
	case err != nil:
		l.fault("%s on the %s build (repeat %t): %v", what, build, repeat, err)
	case answer.status != want:
		l.fault("%s on the %s build (repeat %t): %s", what, build, repeat, answer)
	default:
		return answer, true
	}
	return answer, false
}

func (l *rollLoad) post(process *dispatchProcess, build, what, path, body string, header http.Header, repeat bool) (id string, landed bool) {
	answer, landed := l.send(process, build, what, http.MethodPost, path, body, header, http.StatusCreated, repeat)
	if !landed {
		return "", false
	}
	var written struct {
		ID string `json:"id"`
	}
	switch {
	case repeat && answer.header.Get(contracts.IdempotencyReplayedHeader) == "":
		l.fault("the repeat of %s on the %s build was written again: %s", what, build, answer)
	case json.Unmarshal(answer.body, &written) != nil || written.ID == "":
		l.fault("%s on the %s build answers no id: %s", what, build, answer)
	default:
		return written.ID, true
	}
	return "", false
}

func (l *rollLoad) fault(format string, arguments ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.faults = append(l.faults, fmt.Sprintf(format, arguments...))
}

func (l *rollLoad) wrote(post rollPost) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.posts = append(l.posts, post)
	switch {
	case post.reason == model.RecipientReasonRoute:
		l.routes = append(l.routes, post.id)
	case post.target == "" || post.onNoIssue:
	case len(l.posts)%rollRetries == 0:
		l.retried = append(l.retried, post)
	default:
		l.asked = append(l.asked, post)
	}
}

func (l *rollLoad) mention(process *dispatchProcess, build, target, recipient string, repeat bool) {
	id, landed := l.write(process, build, "a mention of "+target, "/api/v2/issues/"+l.plain+"/comments", map[string]any{
		"body": "A mention across the roll", "mentions": []map[string]string{{"target": target}},
	}, asUser(dispatchTestLogin), repeat)
	if landed {
		l.wrote(rollPost{id: id, build: build, target: target, recipient: recipient, attempts: 1})
	}
}

func (l *rollLoad) comment(process *dispatchProcess, build, issue string, reached rollPost, fields map[string]any, header http.Header, repeat bool) {
	body := map[string]any{"body": "A comment across the roll"}
	maps.Copy(body, fields)
	if id, landed := l.write(process, build, "a comment that reaches "+reached.reaches, "/api/v2/issues/"+issue+"/comments", body, header, repeat); landed {
		reached.id, reached.build = id, build
		l.wrote(reached)
	}
}

func (l *rollLoad) writeOne(process *dispatchProcess, build string, n int64) {
	round, repeat := n/rollKinds, n%3 == 0
	switch n % rollKinds {
	case 0:
		session := fmt.Sprintf("roll-mentioned-%d", round%5)
		l.mention(process, build, "session:"+session, session, repeat)
	case 1:
		if round%2 == 0 {
			l.comment(process, build, l.routed, rollPost{reaches: rollRoutedSession, reason: model.RecipientReasonRoute}, nil, asUser(dispatchTestLogin), repeat)
			return
		}
		l.comment(process, build, l.asks, rollPost{reaches: rollAskerSession, reason: model.RecipientReasonFollower}, map[string]any{
			"ask_id": l.question, "actor": map[string]string{"kind": "session", "id": rollWriterSession},
		}, agentBearer(), repeat)
	case 2:
		role := fmt.Sprintf("roll-role-%d", round%5)
		l.mention(process, build, "role:"+role, rollHolderOf(role), repeat)
	case 3:
		l.comment(process, build, l.threads, rollPost{reaches: rollFollowerSession, reason: model.RecipientReasonAuthor, follows: true},
			map[string]any{"reply_to": l.roots}, asUser(dispatchTestLogin), repeat)
	}
}

func (l *rollLoad) writeBeside(process *dispatchProcess, build string, n int64) {
	switch n % rollBesides {
	case 2:
		l.message(process, build)
	case 5:
		l.broadcast(process, build)
	case 8:
		l.retryOne(process, build)
	case 11:
		l.changeOne(process, build)
	}
}

func (l *rollLoad) wroteBeside(kind, build string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.besides[kind+"_"+build]++
}

func (l *rollLoad) message(process *dispatchProcess, build string) {
	id, landed := l.write(process, build, "a direct message", "/api/v1/issues/"+l.plain+"/messages", map[string]any{
		"body": "A message across the roll", "delivery": "aside", "target": "session:" + rollToldSession,
	}, asUser(dispatchTestLogin), false)
	if landed {
		l.wroteBeside("messages", build)
		l.wrote(rollPost{id: id, build: build, target: "session:" + rollToldSession, recipient: rollToldSession, attempts: 1})
	}
}

func (l *rollLoad) broadcast(process *dispatchProcess, build string) {
	sessions := []string{intentSessionOne, intentSessionTwo}
	body, err := json.Marshal(map[string]any{"body": "A broadcast across the roll", "delivery": "aside", "session_ids": sessions})
	if err != nil {
		l.fault("encode a broadcast: %v", err)
		return
	}
	answer, landed := l.send(process, build, "a broadcast", http.MethodPost, "/api/v2/broadcasts", string(body),
		asKeyed(dispatchTestLogin, fmt.Sprintf("roll-%d", l.serial.Add(1))), http.StatusCreated, false)
	if !landed {
		return
	}
	var written struct {
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(answer.body, &written); err != nil || len(written.Recipients) != len(sessions) {
		l.fault("a broadcast on the %s build names not its %d sessions: %s (%v)", build, len(sessions), answer, err)
		return
	}
	l.wroteBeside("broadcasts", build)
	for _, copied := range written.Recipients {
		l.wrote(rollPost{id: copied.Message.ID, build: build, target: "session:" + copied.SessionID, recipient: copied.SessionID, attempts: 1, onNoIssue: true})
	}
}

func (l *rollLoad) retryOne(process *dispatchProcess, build string) {
	asked, found := l.takeStored(&l.retried)
	if !found {
		return
	}
	body, err := json.Marshal(map[string]any{"delivery": "steer", "target": asked.target})
	if err != nil {
		l.fault("encode a Retry: %v", err)
		return
	}
	if _, landed := l.send(process, build, "the Retry of a mention of "+asked.target, http.MethodPost, "/api/v1/comments/"+asked.id+"/deliveries", string(body),
		asKeyed(dispatchTestLogin, fmt.Sprintf("roll-%d", l.serial.Add(1))), http.StatusCreated, false); !landed {
		return
	}
	l.wroteBeside("retries", build)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.posts[slices.IndexFunc(l.posts, func(post rollPost) bool { return post.id == asked.id })].attempts++
}

func (l *rollLoad) changeOne(process *dispatchProcess, build string) {
	l.mu.Lock()
	if len(l.routes) == 0 {
		l.mu.Unlock()
		return
	}
	comment := "/api/v2/comments/" + l.routes[0]
	l.routes = l.routes[1:]
	l.mu.Unlock()
	for _, change := range []struct{ what, method, path, body string }{
		{"the edit of a comment", http.MethodPatch, comment, `{"body":"An edited comment across the roll"}`},
		{"the resolve of a comment", http.MethodPut, comment + "/state", `{"state":"resolved"}`},
		{"the deletion of a comment", http.MethodDelete, comment, ""},
	} {
		if _, landed := l.send(process, build, change.what, change.method, change.path, change.body, asUser(dispatchTestLogin), http.StatusOK, false); !landed {
			return
		}
	}
	l.wroteBeside("changes", build)
}

func (l *rollLoad) takeStored(from *[]rollPost) (taken rollPost, found bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := slices.IndexFunc(*from, func(post rollPost) bool {
		return post.recipient != rollHeldSession && len(l.listener.storedOf(post.id)) != 0
	})
	if at < 0 {
		return rollPost{}, false
	}
	taken = (*from)[at]
	*from = slices.Delete(*from, at, at+1)
	return taken, true
}

func (l *rollLoad) answerOne(process *dispatchProcess, build string, repeat bool) {
	asked, found := l.takeStored(&l.asked)
	if !found {
		return
	}
	if _, landed := l.write(process, build, "the answer of "+asked.recipient, "/api/v2/comments/"+asked.id+"/replies", map[string]any{
		"actor": map[string]string{"kind": "session", "id": asked.recipient}, "attempt": 1, "target": asked.target, "body": "An answer across the roll",
	}, agentBearer(), repeat); landed {
		l.mu.Lock()
		l.answers[build]++
		l.mu.Unlock()
	}
}

func (l *rollLoad) readers() map[string][]string {
	readers := map[string][]string{}
	for id, post := range l.reached() {
		readers[id] = []string{post.reaches}
	}
	return readers
}

func (l *rollLoad) reached() map[string]rollPost {
	reached := map[string]rollPost{}
	for _, post := range l.posts {
		if post.reaches != "" {
			reached[post.id] = post
		}
	}
	return reached
}

type rollShare struct {
	finishing, done chan struct{}
}

func (l *rollLoad) start(t *testing.T, process *dispatchProcess, build string, posts int64) *rollShare {
	t.Helper()
	share := &rollShare{finishing: make(chan struct{}), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	var next atomic.Int64
	var connections sync.WaitGroup
	for range rollConnections {
		connections.Go(func() {
			for ctx.Err() == nil {
				n := next.Add(1) - 1
				select {
				case <-share.finishing:
					if n >= posts {
						return
					}
				default:
				}
				l.writeOne(process, build, n)
				l.writeBeside(process, build, n)
				l.answerOne(process, build, n%3 == 1)
				select {
				case <-ctx.Done():
				case <-share.finishing:
				case <-time.After(rollPace):
				}
			}
		})
	}
	go func() {
		connections.Wait()
		close(share.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-share.done
	})
	return share
}

func (s *rollShare) finish(t *testing.T) {
	t.Helper()
	close(s.finishing)
	select {
	case <-s.done:
	case <-time.After(rollWaitWithin):
		t.Fatalf("a share of the load did not end within %v", rollWaitWithin)
	}
}

func (l *rollLoad) writesBetween(build string, from, to time.Time) (writes, repeats int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, write := range l.writes {
		if write.build != build || write.began.Before(from) || write.began.Add(write.took).After(to) {
			continue
		}
		writes++
		if write.repeat {
			repeats++
		}
	}
	return writes, repeats
}

type rollRow struct {
	Event     int64
	Kind      string
	Addressee string
	Words     bool
	Comment   string
	Reason    string
	Place     int
	Follows   bool
}

func (row rollRow) stored() rollRow {
	row.Comment = ""
	return row
}

func (r *deliveryRoll) rows(t *testing.T) []rollRow {
	t.Helper()
	found, err := r.database.Pool.Query(testwait.Context(t), `
		select r.event_id, r.addressee_kind, r.addressee, r.person_words, coalesce(r.comment_id::text, ''), r.reason, r.place, r.follows_thread
		from event_recipients r join events e on e.id = r.event_id
		where e.issue_key = any($1) order by r.event_id, r.place`, r.load.issues())
	if err != nil {
		t.Fatalf("read the recipients' rows: %v", err)
	}
	rows, err := pgx.CollectRows(found, pgx.RowToStructByPos[rollRow])
	if err != nil {
		t.Fatalf("read the recipients' rows: %v", err)
	}
	return rows
}

type rollEvent struct {
	ID          int64
	Issue       string
	Type        string
	ByPerson    bool
	Comment     string
	Sent        bool
	BeforeKill  bool
	ByCurrent   bool
	CurrentOnly bool
	About       bool
	Subjects    []string
}

func (r *deliveryRoll) events(t *testing.T, currentAlone, currentStops time.Time) []rollEvent {
	t.Helper()
	found, err := r.database.Pool.Query(testwait.Context(t), `
		select id, issue_key, type, coalesce(actor ->> 'kind' = 'user', false), coalesce(payload ->> 'id', ''), published_at is not null,
			coalesce(published_at < $2, false), coalesce(published_at between $2 and $3, false),
			coalesce(created_at >= $2 and published_at <= $3, false), `+rollAboutAComment+`, published_destinations
		from event_delivery where issue_key = any($1) and (payload ->> 'pending') is distinct from 'true' order by id`,
		r.load.issues(), currentAlone, currentStops)
	if err != nil {
		t.Fatalf("read the load's events: %v", err)
	}
	events, err := pgx.CollectRows(found, pgx.RowToStructByPos[rollEvent])
	if err != nil {
		t.Fatalf("read the load's events: %v", err)
	}
	return events
}

func (r *deliveryRoll) requireWritesDuringTheMigrations(t *testing.T, migrating, migrated time.Time) {
	t.Helper()
	writes, repeats := r.load.writesBetween(rollPrevious, migrating, migrated)
	r.wantAtLeast(t, "writes_during_the_migrations", writes, 1)
	r.wantAtLeast(t, "repeats_during_the_migrations", repeats, 1)
}

func (r *deliveryRoll) requireWrites(t *testing.T, began time.Time) {
	t.Helper()
	sorts := map[string]int{}
	for _, post := range r.load.posts {
		sort := "comments_"
		if post.target != "" {
			sort = "mentions_"
		}
		sorts[sort+post.build]++
	}
	for _, build := range []string{rollPrevious, rollCurrent} {
		r.wantAtLeast(t, "mentions_"+build, sorts["mentions_"+build], rollOfEachSort)
		r.wantAtLeast(t, "comments_"+build, sorts["comments_"+build], rollOfEachSort)
		r.wantAtLeast(t, "answers_"+build, r.load.answers[build], 1)
		for _, kind := range []string{"messages_", "broadcasts_", "retries_", "changes_"} {
			r.wantAtLeast(t, kind+build, r.load.besides[kind+build], 1)
		}
	}
	r.wantNone(t, "writes_refused", "each write lands, and each repeat answers the write that it repeats", r.load.faults)

	var slowest time.Duration
	var late []string
	for _, write := range r.load.writes {
		slowest = max(slowest, write.took)
		if write.took > rollWriteWithin {
			late = append(late, fmt.Sprintf("%s on the %s build waited %v, from %v after the load began", write.what, write.build, write.took, write.began.Sub(began)))
		}
	}
	r.counted(t, "writes", len(r.load.writes))
	r.counted(t, "slowest_write_ms", int(slowest.Milliseconds()))
	r.wantNone(t, "writes_over_3s", fmt.Sprintf("no write waits over %v", rollWriteWithin), late)

	var comments int
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select count(*) from comments where issue_key = any($1)`, r.load.issues()).Scan(&comments); err != nil {
		t.Fatalf("count the comments: %v", err)
	}
	r.counted(t, "comments_stored", comments)
	onIssues := slices.DeleteFunc(slices.Clone(r.load.posts), func(post rollPost) bool { return post.onNoIssue })
	if want := 1 + len(onIssues) + r.load.answers[rollPrevious] + r.load.answers[rollCurrent]; comments != want {
		t.Errorf("the database holds %d comments, want %d: the thread's first, and each post and answer once", comments, want)
	}
}

func (r *deliveryRoll) requireEachAttemptStoredOnce(t *testing.T) (repeated int) {
	t.Helper()
	var wrong []string
	attempts, sent, keys := 0, 0, map[string]int{}
	for _, post := range r.load.posts {
		if post.target == "" {
			continue
		}
		attempts += post.attempts
		stored := map[string]int{}
		for _, send := range r.listener.sendsOf(post.id) {
			sent++
			keys[send.key]++
			if !send.duplicate {
				stored[send.key]++
			}
			if send.recipient != post.recipient {
				wrong = append(wrong, fmt.Sprintf("post %s of the %s build for %s went to %s", post.id, post.build, post.recipient, send.recipient))
			}
		}
		if len(stored) != post.attempts || slices.ContainsFunc(slices.Collect(maps.Values(stored)), func(times int) bool { return times != 1 }) {
			wrong = append(wrong, fmt.Sprintf("post %s of the %s build for %s has %d attempts and is stored as %v, want one key for each attempt, and each once",
				post.id, post.build, post.target, post.attempts, stored))
		}
	}
	r.counted(t, "attempts", attempts)
	r.counted(t, "sends", sent)
	r.counted(t, "most_sends_of_one_key", slices.Max(append(slices.Collect(maps.Values(keys)), 0)))
	r.wantNone(t, "posts_not_stored_once", "the listener stores each attempt of a post once, under one key", wrong)
	return sent - attempts
}

func (r *deliveryRoll) requireAttemptsAndQueueAlike(t *testing.T) {
	t.Helper()
	var posts []string
	attempts := 0
	for _, post := range r.load.posts {
		if post.target != "" {
			posts = append(posts, post.id)
			attempts += post.attempts
		}
	}
	found, err := r.database.Pool.Query(testwait.Context(t), sendsOfAttemptsSQL, posts)
	if err != nil {
		t.Fatalf("read the attempts and the queue: %v", err)
	}
	sends, err := pgx.CollectRows(found, pgx.RowToStructByPos[rollSend])
	if err != nil {
		t.Fatalf("read the attempts and the queue: %v", err)
	}
	var waiting, different, unsent []string
	for _, send := range sends {
		at := fmt.Sprintf("post %s to %s, attempt %d", send.Post, send.Target, send.Attempt)
		if send.Waits {
			waiting = append(waiting, at)
		}
		if send.OnAttempt != send.InQueue {
			different = append(different, fmt.Sprintf("%s: the attempt holds %s, and its row in the queue %s", at, send.OnAttempt, send.InQueue))
		}
		if !slices.ContainsFunc(r.listener.storedOf(send.Post), func(stored intentSend) bool { return stored.key == send.Key }) {
			unsent = append(unsent, fmt.Sprintf("%s under the key %q", at, send.Key))
		}
	}
	r.wantNone(t, "attempts_that_wait", "the sending of each attempt has ended", waiting)
	r.wantNone(t, "attempts_unlike_their_row", "an attempt and its row in the queue hold the same", different)
	r.wantNone(t, "keys_that_the_listener_never_took", "the listener took each attempt under the key that the attempt holds", unsent)
	if len(sends) != attempts {
		t.Errorf("the posts of the load have %d attempts, want %d", len(sends), attempts)
	}
}

func (r *deliveryRoll) requireEventsInStreamOnce(t *testing.T, js natsgo.JetStreamContext, head uint64, events []rollEvent) (currentOnly int) {
	t.Helper()
	stored := map[string]map[string]int{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if stored[message.item.SourceEventID] == nil {
			stored[message.item.SourceEventID] = map[string]int{}
		}
		stored[message.item.SourceEventID][message.subject]++
	}
	readers := r.load.readers()
	var unsent, wrong []string
	comments, copies := 0, 0
	for _, event := range events {
		if !event.Sent {
			unsent = append(unsent, fmt.Sprintf("event %d, %s of comment %s", event.ID, event.Type, event.Comment))
		}
		subjects := stored[strconv.FormatInt(event.ID, 10)]
		topics, reached := 0, []string(nil)
		for subject, times := range subjects {
			copies += times
			if times != 1 {
				wrong = append(wrong, fmt.Sprintf("event %d, %s, is in the stream %d times on %s", event.ID, event.Type, times, subject))
			}
			if session, ok := subjectnames.AgentSession(subject); ok {
				reached = append(reached, session)
			} else if strings.HasPrefix(subject, envoybustest.DispatchTopicPrefix) {
				topics++
			}
		}
		if !event.About {
			continue
		}
		comments++
		project, _, _ := strings.Cut(event.Issue, "-")
		onProject := subjects[contracts.DispatchIssueSubject(project, event.Issue, event.Type)]
		onOld := subjects[contracts.LegacyDispatchIssueSubject(event.Issue, event.Type)]
		if event.CurrentOnly {
			currentOnly++
		}
		want := readers[event.Comment]
		if onProject != 1 || onOld > 1 || event.CurrentOnly && onOld != 0 || topics != onProject+onOld ||
			!slices.Equal(reached, want) || !slices.Equal(rollSessionsOf(event.Subjects), want) {
			wrong = append(wrong, fmt.Sprintf("event %d, %s of comment %s, sent by the current build alone %t, is in the stream on %v and recorded as sent on %v, want its issue's subject with the project, the one without it only from the previous build, and the sessions %v",
				event.ID, event.Type, event.Comment, event.CurrentOnly, slices.Sorted(maps.Keys(subjects)), event.Subjects, want))
		}
	}
	r.counted(t, "events", len(events))
	r.counted(t, "comment_events", comments)
	r.counted(t, "copies_in_the_stream", copies)
	r.wantNone(t, "events_unsent", "each event is recorded as sent", unsent)
	r.wantNone(t, "events_not_in_the_stream_once", "the stream holds each comment's event once on its issue's subject with the project, at most once on the one without it and only from the previous build, and once for each session that the load wrote it for", wrong)
	return currentOnly
}

func rollSessionsOf(subjects []string) []string {
	var sessions []string
	for _, subject := range subjects {
		if session, ok := subjectnames.AgentSession(subject); ok {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

type rollSessionsWithARow struct {
	ofCurrent, ofAgentsBefore, ofAgentsByCurrent int
}

func (r *deliveryRoll) requireRows(t *testing.T, events []rollEvent, atMigration []rollRow) (sessions rollSessionsWithARow) {
	t.Helper()
	rows := r.rows(t)
	recorded, older, stored := map[string]bool{}, map[string]bool{}, map[string]rollRow{}
	place := func(event int64, kind, addressee string) string {
		return fmt.Sprintf("event %d, %s %s", event, kind, addressee)
	}
	for _, row := range atMigration {
		stored[place(row.Event, row.Kind, row.Addressee)] = row.stored()
		if row.Comment == "" && row.Words && row.Kind == model.RecipientKindSession {
			older[place(row.Event, row.Kind, row.Addressee)] = true
		}
	}
	comments := map[int64]rollEvent{}
	for _, event := range events {
		if event.About {
			comments[event.ID] = event
		}
	}
	readers, reached := r.load.readers(), r.load.reached()
	var unnamed, misjudged, strangers, changed, misfiled []string
	without := 0
	for _, row := range rows {
		at := place(row.Event, row.Kind, row.Addressee)
		recorded[at] = true
		if before, ok := stored[at]; ok && row.stored() != before {
			changed = append(changed, fmt.Sprintf("%s: %+v, want %+v as before the migrations", at, row.stored(), before))
		}
		event, about := comments[row.Event]
		if !about {
			continue
		}
		if row.Kind != model.RecipientKindSession || !slices.Contains(readers[event.Comment], row.Addressee) {
			strangers = append(strangers, fmt.Sprintf("%s, %s of comment %s, want the sessions %v", at, event.Type, event.Comment, readers[event.Comment]))
		}
		if want := reached[event.Comment]; row.Reason != want.reason || row.Place != 1 || row.Follows != want.follows {
			misfiled = append(misfiled, fmt.Sprintf("%s, %s: reason %s, place %d, follows_thread %t, want %s, 1 and %t", at, event.Type, row.Reason, row.Place, row.Follows, want.reason, want.follows))
		}
		if words := event.ByPerson && strings.Contains(model.PersonWordsEventTypesSQL, "'"+event.Type+"'"); row.Words != words {
			misjudged = append(misjudged, fmt.Sprintf("%s, %s: person_words %t, want %t", at, event.Type, row.Words, words))
		}
		switch {
		case row.Comment == event.Comment:
		case row.Comment == "" && older[at]:
			without++
		default:
			unnamed = append(unnamed, fmt.Sprintf("%s: comment_id %q, want %q", at, row.Comment, event.Comment))
		}
	}
	r.counted(t, "rows", len(rows))
	r.counted(t, "rows_from_before_the_migrations_with_no_comment_id", without)
	r.wantNone(t, "rows_without_their_comment_id", "each row written after the migrations, and each older one that a clean-up could delete, names its comment", unnamed)
	r.wantNone(t, "rows_with_wrong_person_words", "person_words is true for a person's new comment alone", misjudged)
	r.wantNone(t, "rows_changed_by_the_migrations", "a row from before the migrations keeps its reason, place, follows_thread and person_words", changed)
	r.wantNone(t, "rows_with_another_reason_or_place", "a comment's row says why and in which place the comment reaches its one session, and whether that session follows the thread", misfiled)
	r.wantNone(t, "rows_of_others", "a comment's event has a row for no one but the sessions that the load wrote it for", strangers)

	var lost []string
	late, agentsLate := 0, 0
	for _, event := range events {
		if !event.About {
			continue
		}
		for _, session := range readers[event.Comment] {
			if event.ByCurrent {
				sessions.ofCurrent++
			}
			byAgent := !event.ByPerson && event.Type == model.CommentCreated.Type()
			if recorded[place(event.ID, model.RecipientKindSession, session)] {
				switch {
				case byAgent && event.BeforeKill:
					sessions.ofAgentsBefore++
				case byAgent && event.ByCurrent:
					sessions.ofAgentsByCurrent++
				}
				continue
			}
			if event.ByCurrent || event.ByPerson && event.Type == model.CommentCreated.Type() {
				lost = append(lost, fmt.Sprintf("event %d, %s of comment %s, sent by the current build %t: session %s", event.ID, event.Type, event.Comment, event.ByCurrent, session))
				continue
			}
			late++
			if byAgent {
				agentsLate++
			}
		}
	}
	r.counted(t, "sessions_that_the_previous_build_sent_to_without_a_row", late)
	r.counted(t, "sessions_of_agents_comments_without_a_row_previous", agentsLate)
	r.wantNone(t, "sessions_without_a_row", "each session that the current build sent to has its row, and each of a person's new comment too whichever build sent it", lost)
	return sessions
}

func rollPersonOf(session string) string { return "person-of-" + session }

func (r *deliveryRoll) tieToPeople(t *testing.T, sessions ...string) {
	t.Helper()
	if _, err := r.database.Pool.Exec(testwait.Context(t), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'session', session, 'alias_of', 'person', $2 || session, now(), jsonb_build_object('kind', 'session', 'id', session), 0
		from unnest($1::text[]) session`, sessions, rollPersonOf("")); err != nil {
		t.Fatalf("tie the sessions %v to people: %v", sessions, err)
	}
}

func (r *deliveryRoll) requireLists(t *testing.T) {
	t.Helper()
	want := map[string]map[string]string{}
	for _, post := range r.load.posts {
		person := rollPersonOf(cmp.Or(post.reaches, post.recipient))
		if want[person] == nil {
			want[person] = map[string]string{}
		}
		if post.onNoIssue {
			continue
		}
		want[person][post.id] = fmt.Sprintf("a comment of the %s build, a mention of %q", post.build, post.target)
	}
	var others []string
	for person := range want {
		if session := strings.TrimPrefix(person, rollPersonOf("")); !slices.Contains(rollTiedBefore, session) {
			others = append(others, session)
		}
	}
	r.tieToPeople(t, others...)
	found, err := r.database.Pool.Query(testwait.Context(t), `select login, id from person_nodes where login like $1 || '%' and received`, rollPersonOf(""))
	if err != nil {
		t.Fatalf("read the lists: %v", err)
	}
	var person, comment string
	var missing, strange []string
	listed := 0
	if _, err := pgx.ForEachRow(found, []any{&person, &comment}, func() error {
		if _, wanted := want[person][comment]; !wanted {
			strange = append(strange, fmt.Sprintf("comment %s on the list of %s", comment, person))
		}
		delete(want[person], comment)
		listed++
		return nil
	}); err != nil {
		t.Fatalf("read the lists: %v", err)
	}
	for person, comments := range want {
		for comment, of := range comments {
			missing = append(missing, fmt.Sprintf("comment %s, %s, on the list of %s", comment, of, person))
		}
	}
	r.wantAtLeast(t, "comments_on_lists", listed, rollOfEachSort)
	r.wantNone(t, "comments_on_no_list", "each comment that reached a session is on the list of the session's person, whichever build wrote or sent it", missing)
	r.wantNone(t, "comments_on_a_wrong_list", "a person's list holds what reached their sessions alone", strange)
}

func (r *deliveryRoll) requireStoredRows(t *testing.T) {
	t.Helper()
	var persons, agents, named int
	if err := r.database.Pool.QueryRow(testwait.Context(t), `
		select count(*) filter (where r.person_words and r.reason = 'published'
				and r.place = array_position(s.published_destinations, 'notifications.agent.' || r.addressee) and not r.follows_thread),
			count(*) filter (where not r.person_words and r.reason = 'route' and r.place = 1 and not r.follows_thread),
			count(*) filter (where not r.person_words and r.comment_id::text = e.payload ->> 'id')
		from event_recipients r join events e on e.id = r.event_id join event_delivery_state s on s.id = e.id where e.issue_key is null and r.addressee like 'seeded-%'`).Scan(&persons, &agents, &named); err != nil {
		t.Fatalf("count the seeded rows: %v", err)
	}
	r.counted(t, "stored_rows_of_persons", persons)
	r.counted(t, "stored_rows_of_agents", agents)
	r.counted(t, "stored_rows_of_agents_with_their_comment_id", named)
	if persons != rollPersonRecipients || agents != rollAgentRecipients || named != rollAgentRecipients {
		t.Errorf("after the last clean-up the table holds %d rows of persons' comments and %d of agents' as they were written, and %d of agents' with their comment's id; want %d, %d and %d",
			persons, agents, named, rollPersonRecipients, rollAgentRecipients, rollAgentRecipients)
	}
}

func (r *deliveryRoll) requireNoDeadlockSince(t *testing.T, before int64) {
	t.Helper()
	ended := rollDeadlocks(t, r.database) - before
	r.counted(t, "deadlocks", int(ended))
	if ended != 0 {
		t.Errorf("PostgreSQL ended %d statement(s) on a deadlock, want none", ended)
	}
}

func TestTwoBuildsKeepEachPostThroughTheMigrations(t *testing.T) {
	t.Parallel()
	began := time.Now()
	openReleaseBeforeBuild(t)
	roll := &deliveryRoll{twoBuilds: newTwoBuildsOnThePreviousSchema(t), began: began, phase: began}
	roll.listener = startRollListener(t)
	conn := testnats.Connect(t, roll.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	roll.ended(t, "previous_schema")
	roll.seedSentEvents(t)
	roll.ended(t, "seed")
	dispatchSlots.reserve(t, 2)
	previous := roll.startRollPrevious(t)
	deadlocks, head := rollDeadlocks(t, roll.database), streamHead(t, js)
	roll.load = newRollLoad(t, roll.listener, previous)
	roll.tieToPeople(t, rollTiedBefore...)
	roll.ended(t, "start_previous")

	first := roll.load.start(t, previous, rollPrevious, 2*rollOfEachSort)
	migrating := time.Now()
	roll.migrateLane(t, roll.executable)
	migrated, atMigration := time.Now(), roll.rows(t)
	roll.ended(t, "migrate")
	current := roll.startCurrent(t, roll.listener.envOf(rollCurrent))
	roll.tellTroublesOnFailure(t, current)
	roll.ended(t, "start_current")
	beside := roll.load.start(t, current, rollCurrent, rollOfEachSort)
	beside.finish(t)
	first.finish(t)
	roll.ended(t, "both_write")

	roll.killDuringSend(t, previous, current)
	currentAlone := roll.databaseNow(t)
	roll.ended(t, "kill_previous")
	second := roll.load.start(t, current, rollCurrent, rollOfEachSort)
	roll.awaitLine(t, current, outboxHoldTookLine)
	roll.ended(t, "current_takes_the_right")
	second.finish(t)
	roll.ended(t, "current_writes")

	roll.ageAgentsRowsPastTheCleanUp(t)
	previous = roll.startPrevious(t, roll.listener.envOf(rollPrevious))
	roll.tellTroublesOnFailure(t, previous)
	roll.ended(t, "restart_previous")
	currentStops := roll.databaseNow(t)
	stop(t, current)
	roll.ended(t, "stop_current")
	roll.load.start(t, previous, rollPrevious, rollKinds).finish(t)
	roll.awaitLine(t, previous, outboxHoldTookLine)
	roll.awaitSent(t)
	roll.awaitLine(t, previous, rollMaintenancePassLine)
	roll.ended(t, "back_on_previous")
	stop(t, previous)
	roll.ended(t, "stop_previous")

	roll.requireWrites(t, migrating)
	roll.requireWritesDuringTheMigrations(t, migrating, migrated)
	roll.wantAtLeast(t, "sends_repeated_after_the_kill", roll.requireEachAttemptStoredOnce(t), 1)
	roll.requireAttemptsAndQueueAlike(t)
	events := roll.events(t, currentAlone, currentStops)
	roll.wantAtLeast(t, "comment_events_sent_by_the_current_build_alone", roll.requireEventsInStreamOnce(t, js, head, events), 1)
	sessions := roll.requireRows(t, events, atMigration)
	roll.wantAtLeast(t, "sessions_that_the_current_build_sent_to", sessions.ofCurrent, 1)
	roll.wantAtLeast(t, "sessions_of_agents_comments_with_a_row_previous", sessions.ofAgentsBefore, 1)
	roll.wantAtLeast(t, "sessions_of_agents_comments_with_a_row_current", sessions.ofAgentsByCurrent, 1)
	roll.requireLists(t)
	roll.requireStoredRows(t)
	roll.requireNoDeadlockSince(t, deadlocks)
	roll.ended(t, "checks")
}
