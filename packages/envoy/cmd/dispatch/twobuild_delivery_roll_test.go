//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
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

	rollWriteWithin = 3 * time.Second
	rollWaitWithin  = 20 * time.Second
)

const rollCommentIDFillMigration = 20270101061119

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
	holding string
	held    chan struct{}
}

func startRollListener(t *testing.T) *rollListener {
	t.Helper()
	l := &rollListener{held: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(l.answer))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func rollHolderOf(role string) string { return "holder-of-" + role }

func (l *rollListener) holdAnswerTo(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holding = session
}

func (l *rollListener) answer(w http.ResponseWriter, r *http.Request) {
	role, named := strings.CutPrefix(r.URL.Path, "/v1/roles/")
	switch {
	case r.Method == http.MethodGet && named:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": role, "holder": rollHolderOf(role), "holder_state": "live", "title": rollHolderOf(role),
			"capabilities": []string{"steer", "aside", "btw"},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		l.store(w, r)
	default:
		l.serve(w, r)
	}
}

func (l *rollListener) store(w http.ResponseWriter, r *http.Request) {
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
	l.answered = append(l.answered, intentSend{key: send.IdempotencyKey, recipient: send.TargetSession, duplicate: duplicate})
	envelope := fmt.Sprintf("envelope-%d", len(l.answered))
	hold := send.TargetSession == l.holding
	if hold {
		l.holding = ""
	}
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
	listener        *rollListener
	load            *rollLoad
	previousRecords bool
	began, phase    time.Time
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

func (r *deliveryRoll) startPreviousAndReadItsKind(t *testing.T) *dispatchProcess {
	t.Helper()
	previous := r.startPrevious(t, r.listener.quickSweepEnv())
	r.tellTroublesOnFailure(t, previous)
	previous.awaitLinesQueuedSoFar(t)
	r.previousRecords = previous.loggedLine(recipientsCatchUpBootLine)
	t.Logf("delivery-roll previous=%q records_recipients=%t", r.previousName(), r.previousRecords)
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
			(select count(*) from delivery_intents where state = 'pending')`).Scan(&unsent, &owed); err != nil {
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
	r.listener.holdAnswerTo(rollHeldSession)
	r.load.mention(previous, "previous", "session:"+rollHeldSession, rollHeldSession, false)
	untilWithin(t, rollWaitWithin, testwait.Poll, "the listener to hold back the answer to the "+r.previousName()+"'s send", func() (int, bool) {
		return len(r.listener.held), len(r.listener.held) > 0
	})
	if err := previous.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL the %s: %v", r.previousName(), err)
	}
	previous.WaitExit(t, "SIGKILL")
}

func (r *deliveryRoll) ageAgentsRowsPastTheCleanUp(t *testing.T) {
	t.Helper()
	aged, err := r.database.Pool.Exec(testwait.Context(t), `update events set created_at = created_at - interval '1 day' where actor ->> 'id' = 'seeded-writer'`)
	if err != nil || aged.RowsAffected() != rollAgentRecipients {
		t.Fatalf("age the events of the rows that a clean-up of the %s can delete: %d changed, want %d: %v", r.previousName(), aged.RowsAffected(), rollAgentRecipients, err)
	}
}

type rollPost struct {
	id, build, target, recipient, reaches string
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
	answers map[string]int
	writes  []rollWrite
	faults  []string
}

func newRollLoad(t *testing.T, listener *rollListener, process *dispatchProcess) *rollLoad {
	t.Helper()
	l := &rollLoad{listener: listener, answers: map[string]int{}}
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
	id, landed = l.send(process, build, what, path, string(encoded), header, false)
	if !landed || !repeat {
		return id, landed
	}
	again, landed := l.send(process, build, what, path, string(encoded), header, true)
	if landed && again != id {
		l.fault("the repeat of %s on the %s build answers %s, want %s, the write that it repeats", what, build, again, id)
	}
	return id, landed
}

func (l *rollLoad) send(process *dispatchProcess, build, what, path, body string, header http.Header, repeat bool) (id string, landed bool) {
	began := time.Now()
	answer, err := process.trySend(http.MethodPost, path, body, header)
	took := time.Since(began)
	l.mu.Lock()
	l.writes = append(l.writes, rollWrite{build: build, what: what, began: began, took: took, repeat: repeat})
	l.mu.Unlock()
	var written struct {
		ID string `json:"id"`
	}
	switch {
	case err != nil:
		l.fault("%s on the %s build (repeat %t): %v", what, build, repeat, err)
	case answer.status != http.StatusCreated:
		l.fault("%s on the %s build (repeat %t): %s", what, build, repeat, answer)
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
	if post.target != "" {
		l.asked = append(l.asked, post)
	}
}

func (l *rollLoad) mention(process *dispatchProcess, build, target, recipient string, repeat bool) {
	id, landed := l.write(process, build, "a mention of "+target, "/api/v2/issues/"+l.plain+"/comments", map[string]any{
		"body": "A mention across the roll", "mentions": []map[string]string{{"target": target}},
	}, asUser(dispatchTestLogin), repeat)
	if landed {
		l.wrote(rollPost{id: id, build: build, target: target, recipient: recipient})
	}
}

func (l *rollLoad) comment(process *dispatchProcess, build, issue, reaches string, fields map[string]any, header http.Header, repeat bool) {
	body := map[string]any{"body": "A comment across the roll"}
	maps.Copy(body, fields)
	if id, landed := l.write(process, build, "a comment that reaches "+reaches, "/api/v2/issues/"+issue+"/comments", body, header, repeat); landed {
		l.wrote(rollPost{id: id, build: build, reaches: reaches})
	}
}

func (l *rollLoad) post(process *dispatchProcess, build string, n int64) {
	round, repeat := n/rollKinds, n%3 == 0
	switch n % rollKinds {
	case 0:
		session := fmt.Sprintf("roll-mentioned-%d", round%5)
		l.mention(process, build, "session:"+session, session, repeat)
	case 1:
		if round%2 == 0 {
			l.comment(process, build, l.routed, rollRoutedSession, nil, asUser(dispatchTestLogin), repeat)
			return
		}
		l.comment(process, build, l.asks, rollAskerSession, map[string]any{
			"ask_id": l.question, "actor": map[string]string{"kind": "session", "id": rollWriterSession},
		}, agentBearer(), repeat)
	case 2:
		role := fmt.Sprintf("roll-role-%d", round%5)
		l.mention(process, build, "role:"+role, rollHolderOf(role), repeat)
	case 3:
		l.comment(process, build, l.threads, rollFollowerSession, map[string]any{"reply_to": l.roots}, asUser(dispatchTestLogin), repeat)
	}
}

func (l *rollLoad) answerOne(process *dispatchProcess, build string, repeat bool) {
	l.mu.Lock()
	at := slices.IndexFunc(l.asked, func(post rollPost) bool {
		return post.recipient != rollHeldSession && len(l.listener.storedOf(post.id)) != 0
	})
	if at < 0 {
		l.mu.Unlock()
		return
	}
	asked := l.asked[at]
	l.asked = slices.Delete(l.asked, at, at+1)
	l.mu.Unlock()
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
	for _, post := range l.posts {
		if post.reaches != "" {
			readers[post.id] = []string{post.reaches}
		}
	}
	return readers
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
				l.post(process, build, n)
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
}

func (r *deliveryRoll) rows(t *testing.T) []rollRow {
	t.Helper()
	found, err := r.database.Pool.Query(testwait.Context(t), `
		select r.event_id, r.addressee_kind, r.addressee, r.person_words, coalesce(r.comment_id::text, '')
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

func (r *deliveryRoll) requireWrites(t *testing.T, migrating, migrated time.Time) {
	t.Helper()
	sorts := map[string]int{}
	for _, post := range r.load.posts {
		sort := "comments_"
		if post.target != "" {
			sort = "mentions_"
		}
		sorts[sort+post.build]++
	}
	for _, build := range []string{"previous", "current"} {
		r.wantAtLeast(t, "mentions_"+build, sorts["mentions_"+build], rollOfEachSort)
		r.wantAtLeast(t, "comments_"+build, sorts["comments_"+build], rollOfEachSort)
		r.wantAtLeast(t, "answers_"+build, r.load.answers[build], 1)
	}
	writes, repeats := r.load.writesBetween("previous", migrating, migrated)
	r.wantAtLeast(t, "writes_during_the_migrations", writes, 1)
	r.wantAtLeast(t, "repeats_during_the_migrations", repeats, 1)
	r.wantNone(t, "writes_refused", "each write and each repeat is answered 201", r.load.faults)

	var slowest time.Duration
	var late []string
	for _, write := range r.load.writes {
		slowest = max(slowest, write.took)
		if write.took > rollWriteWithin {
			late = append(late, fmt.Sprintf("%s on the %s build waited %v, from %v after the migrations began", write.what, write.build, write.took, write.began.Sub(migrating)))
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
	if want := 1 + len(r.load.posts) + r.load.answers["previous"] + r.load.answers["current"]; comments != want {
		t.Errorf("the database holds %d comments, want %d: the thread's first, and each post and answer once", comments, want)
	}
}

func (r *deliveryRoll) requireMentionsStoredOnce(t *testing.T) {
	t.Helper()
	var wrong []string
	mentions, repeated := 0, 0
	for _, post := range r.load.posts {
		if post.target == "" {
			continue
		}
		mentions++
		sends, stored := r.listener.sendsOf(post.id), r.listener.storedOf(post.id)
		repeated += len(sends) - len(stored)
		if len(stored) != 1 || stored[0].recipient != post.recipient {
			wrong = append(wrong, fmt.Sprintf("comment %s of the %s build, a mention of %s: stored %+v, want once for %s", post.id, post.build, post.target, stored, post.recipient))
		}
	}
	r.counted(t, "mentions", mentions)
	r.wantAtLeast(t, "mention_sends_repeated_after_the_kill", repeated, 1)
	r.wantNone(t, "mentions_not_stored_once", "the listener stores each mention once", wrong)
}

func (r *deliveryRoll) requireEventsInStreamOnce(t *testing.T, js natsgo.JetStreamContext, head uint64, events []rollEvent) {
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
	comments, copies, currentOnly := 0, 0, 0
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
	r.wantAtLeast(t, "comment_events_sent_by_the_current_build_alone", currentOnly, 1)
	r.wantNone(t, "events_unsent", "each event is recorded as sent", unsent)
	r.wantNone(t, "events_not_in_the_stream_once", "the stream holds each comment's event once on its issue's subject with the project, at most once on the one without it and only from the previous build, and once for each session that the load wrote it for", wrong)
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

func (r *deliveryRoll) requireRows(t *testing.T, events []rollEvent, atMigration []rollRow) {
	t.Helper()
	rows := r.rows(t)
	recorded, older := map[string]bool{}, map[string]bool{}
	place := func(event int64, kind, addressee string) string {
		return fmt.Sprintf("event %d, %s %s", event, kind, addressee)
	}
	for _, row := range atMigration {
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
	readers := r.load.readers()
	var unnamed, misjudged, strangers []string
	without := 0
	for _, row := range rows {
		at := place(row.Event, row.Kind, row.Addressee)
		recorded[at] = true
		event, about := comments[row.Event]
		if !about {
			continue
		}
		if row.Kind != model.RecipientKindSession || !slices.Contains(readers[event.Comment], row.Addressee) {
			strangers = append(strangers, fmt.Sprintf("%s, %s of comment %s, want the sessions %v", at, event.Type, event.Comment, readers[event.Comment]))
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
	r.wantNone(t, "rows_of_others", "a comment's event has a row for no one but the sessions that the load wrote it for", strangers)

	var lost []string
	byCurrent, late := 0, 0
	agentsBeforeKill, agentsByCurrent, agentsLate := 0, 0, 0
	for _, event := range events {
		if !event.About {
			continue
		}
		for _, session := range readers[event.Comment] {
			if event.ByCurrent {
				byCurrent++
			}
			byAgent := !event.ByPerson && event.Type == model.CommentCreated.Type()
			if recorded[place(event.ID, model.RecipientKindSession, session)] {
				switch {
				case byAgent && event.BeforeKill:
					agentsBeforeKill++
				case byAgent && event.ByCurrent:
					agentsByCurrent++
				}
				continue
			}
			if event.ByCurrent || r.previousRecords && event.ByPerson && event.Type == model.CommentCreated.Type() {
				lost = append(lost, fmt.Sprintf("event %d, %s of comment %s, sent by the current build %t: session %s", event.ID, event.Type, event.Comment, event.ByCurrent, session))
				continue
			}
			late++
			if byAgent {
				agentsLate++
			}
		}
	}
	r.wantAtLeast(t, "sessions_that_the_current_build_sent_to", byCurrent, 1)
	r.counted(t, "sessions_that_the_previous_build_sent_to_without_a_row", late)
	wantOfPrevious := 0
	if r.previousRecords {
		wantOfPrevious = 1
	}
	r.wantAtLeast(t, "sessions_of_agents_comments_with_a_row_previous", agentsBeforeKill, wantOfPrevious)
	r.wantAtLeast(t, "sessions_of_agents_comments_with_a_row_current", agentsByCurrent, 1)
	r.counted(t, "sessions_of_agents_comments_without_a_row_previous", agentsLate)
	r.wantNone(t, "sessions_without_a_row", "each session that the current build sent to has its row, and each of a person's new comment too where the previous build records recipients", lost)
}

func (r *deliveryRoll) requireStoredRows(t *testing.T) {
	t.Helper()
	var persons, agents, named int
	if err := r.database.Pool.QueryRow(testwait.Context(t), `
		select count(*) filter (where r.person_words), count(*) filter (where not r.person_words),
			count(*) filter (where not r.person_words and r.comment_id::text = e.payload ->> 'id')
		from event_recipients r join events e on e.id = r.event_id where e.issue_key is null and r.addressee like 'seeded-%'`).Scan(&persons, &agents, &named); err != nil {
		t.Fatalf("count the seeded rows: %v", err)
	}
	r.counted(t, "stored_rows_of_persons", persons)
	r.counted(t, "stored_rows_of_agents", agents)
	r.counted(t, "stored_rows_of_agents_with_their_comment_id", named)
	if persons != rollPersonRecipients || agents != rollAgentRecipients || named != rollAgentRecipients {
		t.Errorf("after the last clean-up the table holds %d rows of persons' comments and %d of agents', %d of these with their comment's id; want %d, %d and %d",
			persons, agents, named, rollPersonRecipients, rollAgentRecipients, rollAgentRecipients)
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
	previous := roll.startPreviousAndReadItsKind(t)
	deadlocks, head := rollDeadlocks(t, roll.database), streamHead(t, js)
	roll.load = newRollLoad(t, roll.listener, previous)
	roll.ended(t, "start_previous")

	first := roll.load.start(t, previous, "previous", 2*rollOfEachSort)
	migrating := time.Now()
	roll.migrateLane(t, roll.executable)
	migrated, atMigration := time.Now(), roll.rows(t)
	roll.ended(t, "migrate")
	current := roll.startCurrent(t, roll.listener.quickSweepEnv())
	roll.tellTroublesOnFailure(t, current)
	roll.ended(t, "start_current")
	beside := roll.load.start(t, current, "current", rollOfEachSort)
	beside.finish(t)
	first.finish(t)
	roll.ended(t, "both_write")

	roll.killDuringSend(t, previous, current)
	currentAlone := roll.databaseNow(t)
	roll.ended(t, "kill_previous")
	second := roll.load.start(t, current, "current", rollOfEachSort)
	roll.awaitLine(t, current, outboxHoldTookLine)
	roll.ended(t, "current_takes_the_right")
	second.finish(t)
	roll.ended(t, "current_writes")

	roll.ageAgentsRowsPastTheCleanUp(t)
	previous = roll.startPrevious(t, roll.listener.quickSweepEnv())
	roll.tellTroublesOnFailure(t, previous)
	roll.ended(t, "restart_previous")
	currentStops := roll.databaseNow(t)
	stop(t, current)
	roll.ended(t, "stop_current")
	roll.load.start(t, previous, "previous", rollKinds).finish(t)
	roll.awaitLine(t, previous, outboxHoldTookLine)
	roll.awaitSent(t)
	roll.awaitLine(t, previous, rollMaintenancePassLine)
	roll.ended(t, "back_on_previous")
	stop(t, previous)
	roll.ended(t, "stop_previous")

	roll.requireWrites(t, migrating, migrated)
	roll.requireMentionsStoredOnce(t)
	events := roll.events(t, currentAlone, currentStops)
	roll.requireEventsInStreamOnce(t, js, head, events)
	roll.requireRows(t, events, atMigration)
	roll.requireStoredRows(t)
	ended := rollDeadlocks(t, roll.database)
	roll.counted(t, "deadlocks", int(ended-deadlocks))
	if ended != deadlocks {
		t.Errorf("PostgreSQL ended %d statement(s) on a deadlock, want none", ended-deadlocks)
	}
	roll.ended(t, "checks")
}

// Scratch of INFRA-10517's tester: Stops, answers, deletes and a renewal beside the relay, on two servers.
type stormListener struct {
	url string

	mu     sync.Mutex
	down   map[string]bool
	stored map[string]string
	twice  []string
	sends  int
	asked  map[string]string
	onSend func(post, session string)
}

func (l *stormListener) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	role, named := strings.CutPrefix(r.URL.Path, "/v1/roles/")
	switch {
	case r.Method == http.MethodGet && named:
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": rollHolderOf(role), "holder_state": "live", "title": rollHolderOf(role), "capabilities": []string{"steer", "aside", "btw"}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":%q,"state":"live","roles":[],"capabilities":["steer","aside","btw"]}`, session, session)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if json.NewDecoder(r.Body).Decode(&send) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		l.sends++
		down := l.down[send.TargetSession]
		l.mu.Unlock()
		luck := rand.IntN(100)
		if down || luck < 10 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"storm: down"}`)
			return
		}
		if luck < 13 {
			time.Sleep(time.Duration(11+rand.IntN(5)) * time.Second)
		} else {
			time.Sleep(time.Duration(rand.IntN(40)) * time.Millisecond)
		}
		post, _, _ := strings.Cut(send.IdempotencyKey, ":")
		l.mu.Lock()
		prior, duplicate := l.stored[send.IdempotencyKey]
		if duplicate && prior != send.TargetSession {
			l.twice = append(l.twice, send.IdempotencyKey+" to "+prior+" and "+send.TargetSession)
		}
		l.stored[send.IdempotencyKey] = send.TargetSession
		onSend := l.onSend
		l.mu.Unlock()
		if !duplicate && onSend != nil && luck >= 70 {
			go onSend(post, send.TargetSession)
			time.Sleep(time.Duration(rand.IntN(60)) * time.Millisecond)
		}
		if luck >= 65 && luck < 70 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "env-" + send.IdempotencyKey, "recipient": send.TargetSession, "state": "connected", "duplicate": duplicate})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestTesterStormOnTheHead(t *testing.T) { testerStorm(t, false) }

func TestTesterStormBesideThePrevious(t *testing.T) { testerStorm(t, true) }

func testerStorm(t *testing.T, besidePrevious bool) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	listener := &stormListener{down: map[string]bool{}, stored: map[string]string{}, asked: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(listener.serve))
	t.Cleanup(server.Close)
	env := map[string]string{"ENVOY_URL": server.URL, "DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": intentSweep.String()}
	var servers [2]*dispatchProcess
	if besidePrevious {
		servers[0] = builds.startPrevious(t, env)
	} else {
		servers[0] = builds.launchCurrent(t, builds.databaseURL(t), env)
		waitTwoBuildReady(t, servers[0])
	}
	servers[1] = builds.startCurrent(t, env)

	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	project := uniqueProjectKey(t, "ST")
	servers[0].createProject(t, project, "Stops beside the relay")
	issues := make([]string, 6)
	for n := range issues {
		issues[n], _ = servers[0].createIssueIn(t, project, fmt.Sprintf("Storm %d", n), "")
	}
	sessions := make([]string, 10)
	var mu sync.Mutex
	postsOf, targetOf, deleted := map[string][]string{}, map[string]string{}, map[string]bool{}
	sent, withdrawn := map[string]bool{}, map[string]bool{}
	var faults []string
	var tooks = map[string][]time.Duration{}
	fault := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		faults = append(faults, fmt.Sprintf(format, args...))
	}
	timed := func(what string, process *dispatchProcess, method, path, body string, header http.Header, want ...int) (httpAnswer, bool) {
		began := time.Now()
		answer, err := process.trySend(method, path, body, header)
		mu.Lock()
		tooks[what] = append(tooks[what], time.Since(began))
		mu.Unlock()
		if err != nil {
			fault("%s: %v", what, err)
			return answer, false
		}
		if !slices.Contains(want, answer.status) {
			fault("%s: %s", what, answer)
			return answer, false
		}
		return answer, true
	}
	for n := range sessions {
		sessions[n] = fmt.Sprintf("01a2d50c-3ac8-7468-bb2d-%012d", n+1)
		session := sessions[n]
		if n >= 7 {
			listener.down[session] = true
		}
		if _, err := conn.Subscribe(contracts.AgentStreamControlSubject(session), func(m *natsgo.Msg) {
			if m.Reply == "" {
				return
			}
			mu.Lock()
			ids := slices.Clone(postsOf[session])
			mu.Unlock()
			ids = ids[max(0, len(ids)-40):]
			rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
			answer, _ := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids[:min(len(ids), 12)]})
			_ = m.Respond(answer)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	listener.onSend = func(post, session string) {
		mu.Lock()
		target := targetOf[post]
		gone := deleted[post]
		mu.Unlock()
		if target == "" || gone {
			return
		}
		body, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": session}, "attempt": 1, "target": target, "body": "An answer in the storm"})
		header := agentBearer()
		timed("answer", servers[rand.IntN(2)], http.MethodPost, "/api/v2/comments/"+post+"/replies", string(body), header, http.StatusCreated, http.StatusNotFound, http.StatusConflict, http.StatusGone)
	}
	testerRecordWrites(t, builds)
	before := stormDeadlocks(t, builds)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var work sync.WaitGroup
	for range 5 {
		work.Go(func() {
			for ctx.Err() == nil {
				session := sessions[rand.IntN(len(sessions))]
				target := "session:" + session
				if rand.IntN(6) == 0 {
					target = fmt.Sprintf("role:storm-role-%d", rand.IntN(4))
				}
				body, _ := json.Marshal(map[string]any{"body": "In the storm", "mentions": []map[string]string{{"target": target}}})
				answer, ok := timed("post", servers[rand.IntN(2)], http.MethodPost, "/api/v1/issues/"+issues[rand.IntN(len(issues))]+"/comments", string(body), asUser(dispatchTestLogin), http.StatusCreated)
				var written struct {
					ID string `json:"id"`
				}
				if ok && json.Unmarshal(answer.body, &written) == nil && written.ID != "" {
					mu.Lock()
					sent[written.ID], targetOf[written.ID] = true, target
					if strings.HasPrefix(target, "session:") {
						postsOf[session] = append(postsOf[session], written.ID)
					}
					gone := rand.IntN(20) == 0
					if gone {
						deleted[written.ID] = true
					}
					mu.Unlock()
					if gone {
						timed("delete", servers[rand.IntN(2)], http.MethodDelete, "/api/v1/comments/"+written.ID, "", asUser(dispatchTestLogin), http.StatusOK, http.StatusNoContent)
					}
				}
				time.Sleep(time.Duration(50+rand.IntN(150)) * time.Millisecond)
			}
		})
	}
	for range 3 {
		work.Go(func() {
			for turn := 0; ctx.Err() == nil; turn++ {
				session := sessions[rand.IntN(len(sessions))]
				answer, ok := timed("stop", servers[rand.IntN(2)], http.MethodPost, "/api/v2/agents/"+session+"/interrupts", fmt.Sprintf(`{"turn_id":"turn-%d"}`, turn), asUser(dispatchTestLogin), http.StatusOK)
				var stopped struct {
					Withdrawn []string `json:"withdrawn"`
				}
				if ok && json.Unmarshal(answer.body, &stopped) == nil {
					mu.Lock()
					for _, id := range stopped.Withdrawn {
						withdrawn[id] = true
					}
					mu.Unlock()
				}
				time.Sleep(time.Duration(20+rand.IntN(120)) * time.Millisecond)
			}
		})
	}
	work.Wait()
	after := stormDeadlocks(t, builds)
	listener.mu.Lock()
	clear(listener.down)
	listener.mu.Unlock()
	stopped, still, was := time.Now(), time.Now(), ""
	owed := -1
	for time.Since(stopped) < 200*time.Second && time.Since(still) < 75*time.Second {
		if _, err := builds.database.Pool.Exec(context.Background(), `update delivery_intents set next_attempt_at = null where state = 'pending' and next_attempt_at > now() + interval '1 second'`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		var unlike int
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select count(*) filter (where i.state = 'pending'), count(*) filter (where (i.state = 'pending') <> (d.state = 'pending'))
			from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt`).Scan(&owed, &unlike); err != nil {
			t.Fatal(err)
		}
		if now := fmt.Sprintf("owed %d, unlike %d", owed, unlike); now != was {
			t.Logf("ODD SETTLING %3.0f s after the last Stop: %s", time.Since(stopped).Seconds(), now)
			still, was = time.Now(), now
		}
		if owed == 0 && time.Since(still) > 8*time.Second {
			break
		}
	}
	time.Sleep(2 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	for what, all := range tooks {
		slices.Sort(all)
		t.Logf("storm %s: n=%d p50=%v p95=%v max=%v", what, len(all), all[len(all)/2], all[len(all)*95/100], all[len(all)-1])
	}
	storedOf := map[string]int{}
	listener.mu.Lock()
	for key := range listener.stored {
		post, _, _ := strings.Cut(key, ":")
		storedOf[post]++
	}
	t.Logf("storm sends=%d stored=%d posts=%d deleted=%d withdrawn=%d owed=%d deadlocks=%d faults=%d", listener.sends, len(listener.stored), len(sent), len(deleted), len(withdrawn), owed, after-before, len(faults))
	twice := slices.Clone(listener.twice)
	listener.mu.Unlock()
	var missed, more []string
	for post := range sent {
		switch n := storedOf[post]; {
		case n > 1:
			more = append(more, post)
		case n == 0 && !deleted[post]:
			missed = append(missed, post)
		}
	}
	testerOddRows(t, builds, missed)
	testerHistories(t, builds)
	var unlike, unmarked int
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			where (i.state = 'pending') <> (d.state = 'pending')),
			(select count(*) from unnest($1::uuid[]) id where not exists (select from comment_deliveries d where d.comment_id = id and d.withdrawn_at is not null))`,
		slices.Collect(maps.Keys(withdrawn))).Scan(&unlike, &unmarked); err != nil {
		t.Fatal(err)
	}
	for n, process := range servers {
		bad := process.linesMatching(lineWant{what: "an error", holds: func(line dispatchlog.Line) bool {
			return line.Level == "ERROR" || strings.Contains(line.Raw, "deadlock") || strings.Contains(line.Raw, "40P01")
		}})
		t.Logf("storm server %d logged %d errors, the first of them:\n%s", n, len(bad), rawLines(bad[:min(len(bad), 6)]))
	}
	if after != before {
		t.Errorf("PostgreSQL ended %d statements on a deadlock", after-before)
	}
	if len(faults) != 0 {
		t.Errorf("%d answers were refused, the first: %s", len(faults), strings.Join(faults[:min(len(faults), 6)], "\n"))
	}
	if owed != 0 || unlike != 0 || unmarked != 0 || len(missed) != 0 || len(more) != 0 || len(twice) != 0 {
		t.Errorf("owed %d; rows whose two states differ %d; withdrawals answered and not stored %d; posts never stored %d %v; stored under two keys %d; stored at two sessions %v",
			owed, unlike, unmarked, len(missed), missed[:min(len(missed), 5)], len(more), twice)
	}
}

func stormDeadlocks(t *testing.T, builds *twoBuilds) int {
	t.Helper()
	var ended int
	if err := builds.database.Pool.QueryRow(context.Background(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&ended); err != nil {
		t.Fatalf("read the deadlock count: %v", err)
	}
	return ended
}

func testerOddRows(t *testing.T, builds *twoBuilds, missed []string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `
		select kind || ' n=' || count(*) || ' ' || what from (
			select case when i.state = 'pending' then 'OWED' when (d.state = 'pending') then 'UNLIKE' else 'MISSED' end as kind,
				concat_ws('|', split_part(i.target, ':', 1), 'intent ' || i.state, 'attempt ' || d.state,
					'deleted ' || (c.deleted_at is not null), 'withdrawn ' || (d.withdrawn_at is not null),
					'tried ' || (i.first_tried_at is not null), 'tries ' || i.attempt_count,
					'claim ' || case when i.claimed_at is null then 'none' when i.claimed_at > now() - interval '10 seconds' then 'fresh' else 'old' end,
					'next ' || case when i.next_attempt_at is null then 'none' when i.next_attempt_at > now() then 'later' else 'due' end,
					'missed ' || (i.post_id = any($1::uuid[])), 'intent error ' || coalesce(left(i.last_error, 90), '-'), 'attempt error ' || coalesce(left(d.error, 90), '-')) as what
			from delivery_intents i
			join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			left join comments c on c.id = i.post_id
			where i.state = 'pending' or d.state = 'pending' or i.post_id = any($1::uuid[])
		) odd group by kind, what order by kind, count(*) desc`, missed)
	if err != nil {
		t.Errorf("read the odd rows: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Errorf("read an odd row: %v", err)
			return
		}
		t.Logf("ODD %s", line)
	}
}

func testerRecordWrites(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(context.Background(), `
		create table public.tester_writes (n bigserial primary key, at timestamptz not null default clock_timestamp(), tx bigint not null default txid_current(),
			pid int not null default pg_backend_pid(), half text, post uuid, target text, attempt int, op text, old_state text, new_state text, note text);
		create index on public.tester_writes (post, target, attempt);
		create function public.tester_record() returns trigger language plpgsql security definer set search_path = public as $f$
		declare o jsonb := case when tg_op = 'INSERT' then '{}'::jsonb else to_jsonb(old) end; w jsonb := to_jsonb(new);
		begin
			insert into public.tester_writes (half, post, target, attempt, op, old_state, new_state, note)
			values (case when tg_table_name = 'delivery_intents' then 'intent' else 'attempt' end, coalesce(w ->> 'post_id', w ->> 'comment_id')::uuid,
				w ->> 'target', (w ->> 'attempt')::int, tg_op, o ->> 'state', w ->> 'state',
				(select string_agg(k || '=' || coalesce(left(w ->> k, 60), 'null'), ' ' order by k) from jsonb_object_keys(w) k
				 where tg_op = 'UPDATE' and w -> k is distinct from o -> k and k <> 'state'));
			return null;
		end $f$;
		create trigger tester_record after insert or update on public.delivery_intents for each row execute function public.tester_record();
		create trigger tester_record after insert or update on public.comment_deliveries for each row execute function public.tester_record();
	`); err != nil {
		t.Fatalf("record each write of the two halves: %v", err)
	}
}

func testerHistories(t *testing.T, builds *twoBuilds) {
	t.Helper()
	lines := func(what, query string) {
		rows, err := builds.database.Pool.Query(context.Background(), query)
		if err != nil {
			t.Errorf("read %s: %v", what, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Errorf("read %s: %v", what, err)
				return
			}
			t.Logf("ODD %s %s", what, line)
		}
		if err := rows.Err(); err != nil {
			t.Errorf("read %s: %v", what, err)
		}
	}
	lines("PAIR", `select 'intent ' || i.state || ' attempt ' || d.state || ': ' || count(*) from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt group by i.state, d.state order by 1`)
	lines("HISTORY", `
		with picked as (
			(select i.post_id, i.target, i.attempt, 'unlike' as kind from delivery_intents i
			 join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			 where (i.state = 'pending') <> (d.state = 'pending') order by i.post_id limit 5)
			union all
			(select i.post_id, i.target, i.attempt, 'owed' from delivery_intents i
			 join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
			 where i.state = 'pending' and d.state = 'pending' order by i.post_id limit 4)
		), told as (
			select p.kind, w.*, row_number() over (partition by w.post, w.target, w.attempt order by w.n) as k, count(*) over (partition by w.post, w.target, w.attempt) as of_all
			from picked p join tester_writes w on w.post = p.post_id and w.target = p.target and w.attempt = p.attempt
		)
		select kind || ' ' || left(post::text, 8) || ' ' || target || ' ' || k || '/' || of_all || ' ' || to_char(at, 'HH24:MI:SS.MS') || ' tx ' || tx || ' pid ' || pid || ' '
			|| half || ' ' || op || ' ' || coalesce(old_state, '-') || '>' || new_state || ' ' || coalesce(note, '')
		from told where k <= 6 or k > of_all - 8 order by kind desc, post, target, attempt, n`)
	lines("APART", `
		with ends as (
			select post, target, attempt, max(at) filter (where half = 'intent') as intent_at, max(at) filter (where half = 'attempt') as attempt_at
			from tester_writes where op = 'UPDATE' and old_state = 'pending' and new_state <> 'pending' group by post, target, attempt
		)
		select 'attempt ended first: ' || count(*) filter (where attempt_at < intent_at) || ', slowest gap ' || coalesce(max(intent_at - attempt_at)::text, '-')
			|| '; intent ended first: ' || count(*) filter (where intent_at < attempt_at) || ', slowest gap ' || coalesce(max(attempt_at - intent_at)::text, '-') from ends`)
}
