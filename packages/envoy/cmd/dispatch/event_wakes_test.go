//go:build eventwakes && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const eventWakesSetupEnv = "DISPATCH_TEST_EVENT_WAKES_SETUP"

const (
	wakesWithin  = time.Second
	searchWithin = 2 * time.Second
	settleSoon   = 200 * time.Millisecond
)

// wakesDaemonOrigin is the Dispatch origin (DISPATCH_SERVER_URL) the daemon's proofs name: the
// verifier takes a proof only for that origin, so a fixed one serves whatever port each process holds.
const wakesDaemonOrigin = "http://127.0.0.1:6902"

type wakesRig struct {
	*dispatchPair
	project, issue, document, marker string
	legion                           legiontest.Fixture
	broker                           *ciphertokentest.StubBroker
}

func newWakesRig(t *testing.T, trees int) *wakesRig {
	t.Helper()
	return newWakesRigOf(t, trees, "all", "all")
}

func newWakesRigOf(t *testing.T, trees int, rolesOfA, rolesOfB string) *wakesRig {
	t.Helper()
	database := storetest.Open(t)
	if file := os.Getenv(eventWakesSetupEnv); file != "" {
		setup, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read the setup step: %v", err)
		}
		if _, err := database.Pool.Exec(t.Context(), string(setup)); err != nil {
			t.Fatalf("run the setup step %s: %v", file, err)
		}
	}
	putDeliverySettings(t, database)
	server, url := testnats.LargeFileStoreLimit.StartOnMemoryFilesystem(t)
	provisionNATS(t, url)
	rig := &wakesRig{dispatchPair: pairOver(database, server, url), broker: ciphertokentest.NewStubBroker(t)}
	rig.binary = stampedDispatchFixture(t)
	rig.legion = legiontest.Seed(t, database.Pool, legiontest.Spec{Trees: trees})
	account := writeFile(t, "event-wakes-account", "fixture-account")
	settings := func(roles string) map[string]string {
		return map[string]string{
			"DISPATCH_ROLES":                            roles,
			"DISPATCH_AGENT_SECRETS_URL":                rig.broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": account,
			"DISPATCH_SERVER_URL":                       wakesDaemonOrigin,
		}
	}
	dispatchSlots.reserve(t, 2)
	rig.a = rig.startProcessSettling(t, settings(rolesOfA), settleSoon)
	rig.b = rig.startProcessSettling(t, settings(rolesOfB), settleSoon)
	rig.a.waitHealthy(t)
	rig.b.waitHealthy(t)
	rig.project = uniqueProjectKey(t, "WK")
	rig.a.createProject(t, rig.project, "Wakes")
	rig.issue, rig.document = rig.a.createIssueIn(t, rig.project, "Every write", "before")
	rig.marker, _ = rig.a.createIssueIn(t, rig.project, "The marker", "one paragraph")
	return rig
}

func (r *wakesRig) mark(t *testing.T, body string) {
	t.Helper()
	r.a.call(t, http.MethodPost, "/api/v1/issues/"+r.marker+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
}

func (r *wakesRig) count(t *testing.T, query string, args ...any) (n int64) {
	t.Helper()
	if err := r.database.Pool.QueryRow(testwait.Context(t), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

type wakesWrite struct {
	name      string
	try       func() error
	later     bool
	eventless bool
}

func (r *wakesRig) writes(t *testing.T) []wakesWrite {
	t.Helper()
	const owner = "olga@example.com"
	if _, err := r.database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, owner); err != nil {
		t.Fatalf("write a full member: %v", err)
	}
	call := func(method, path, body string, status int) func() error {
		return func() error {
			_, err := r.a.tryCall(method, path, body, status)
			return err
		}
	}
	editor := r.a.openEditor(t, r.document, "before\n")
	session := ciphertoken.LegionDaemonSessionPrefix + r.project
	daemon := map[string]string{"kind": "session", "id": session}
	// record writes as the project's daemon, which proves its session with a broker token bound to
	// its own key: each write takes a new key and token, so no proof is spent twice.
	record := func(path string, body map[string]any) func() error {
		return func() error {
			encoded, err := json.Marshal(body)
			if err != nil {
				return err
			}
			route := "/api/v1/issues/" + r.issue + path
			caller := ciphertokentest.NewCaller(t)
			token := "event-wakes-daemon-" + caller.JKT()
			r.broker.Says(token, ciphertoken.Introspection{
				Active: true, ClientID: ciphertoken.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
				Person: dispatchTestLogin, Session: session, Scope: ciphertoken.ScopeLegionStatus,
				ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{r.project}, Thumbprint: caller.JKT(),
			})
			answer, err := r.a.trySend(http.MethodPut, route, string(encoded), caller.Signed(t, http.MethodPut, wakesDaemonOrigin+route, token).Header)
			if err == nil && answer.status != http.StatusOK {
				err = fmt.Errorf("PUT %s: %s", path, answer)
			}
			return err
		}
	}
	return []wakesWrite{
		{name: "an issue write", try: call(http.MethodPost, "/api/v1/issues",
			fmt.Sprintf(`{"project":%q,"title":"Another issue","spec":"one paragraph","force":true}`, r.project), http.StatusCreated)},
		{name: "a comment", try: call(http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", `{"body":"A comment"}`, http.StatusCreated)},
		{name: "a document's settlement", later: true, try: func() error {
			replaceText(t, editor, "before", "after")
			return nil
		}},
		{name: "a status change", try: call(http.MethodPatch, "/api/v1/issues/"+r.issue, `{"status":"in_progress"}`, http.StatusOK)},
		{name: "an access change", try: func() error {
			return r.commit(t.Context(), func(tx pgx.Tx) error {
				_, _, err := access.SetOwner(t.Context(), tx, events.NewBroker(), r.project, owner, model.Actor{Kind: "user", ID: dispatchTestLogin})
				return err
			})
		}},
		{name: "a search item with no event", eventless: true, try: func() error {
			_, err := r.database.Pool.Exec(t.Context(), `insert into search_items_queue (kind, item_id) values ('issue', $1)`, r.issue)
			return err
		}},
		{name: "workflowstore's PutPlan", try: record("/plans/"+uuid.NewString(), map[string]any{
			"actor": daemon, "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}},
		})},
		{name: "workflowstore's putStep", try: record("/steps/"+uuid.NewString(), map[string]any{
			"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
			"agent": "legion-implementer", "started_at": time.Now().UTC().Truncate(time.Second),
		})},
		{name: "the issue's close", try: call(http.MethodPatch, "/api/v1/issues/"+r.issue, `{"status":"done"}`, http.StatusOK)},
	}
}

func (r *wakesRig) commit(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *wakesRig) make(t *testing.T, write wakesWrite) {
	t.Helper()
	const versions = `select count(*) from events where issue_key = $1 and type = 'artifact.version'`
	before := r.count(t, versions, r.issue)
	if err := write.try(); err != nil {
		t.Fatalf("%s: %v", write.name, err)
	}
	if write.later {
		testwait.Until(t, write.name+" to commit", func() (int64, bool) {
			now := r.count(t, versions, r.issue)
			return now, now > before
		})
	}
}

// TestNoWriteNotifiesTheEventLogInItsTransaction makes each write on one of two processes while a
// connection listens on the event log's channel. The server wakes its readers with no notification
// of its own, so one that arrives was sent inside a write's transaction, by a trigger. The tests of
// this file take no trigger out of the schema themselves: the SQL file that
// DISPATCH_TEST_EVENT_WAKES_SETUP names does, so without it this test fails and names each write
// for which a trigger is left.
func TestNoWriteNotifiesTheEventLogInItsTransaction(t *testing.T) {
	t.Parallel()
	rig := newWakesRig(t, 1)
	writes := rig.writes(t)
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, rig.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the listening connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	const marker = "event_wakes_marker"
	if _, err := conn.Exec(ctx, `listen `+events.EventsChannel+`; listen `+marker); err != nil {
		t.Fatalf("listen: %v", err)
	}
	for _, write := range writes {
		rig.make(t, write)
		if _, err := rig.database.Pool.Exec(ctx, `select pg_notify($1, $2)`, marker, write.name); err != nil {
			t.Fatalf("mark the end of %s: %v", write.name, err)
		}
		notified := 0
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("wait for the marker of %s: %v", write.name, err)
			}
			if notification.Channel == marker {
				break
			}
			notified++
		}
		if notified > 0 {
			t.Errorf("%s sent %d notifications on %s inside its transaction, want none", write.name, notified, events.EventsChannel)
		}
	}
}

// TestEachWriteReachesTheOtherProcessWithinASecond makes each write on one process and reads its
// events on the other's live feed, and when the outbox published them, each within a second of the
// commit of its write. The search items' worker takes what the write queued within two seconds, since
// it rests for one after a pass.
//
// The test sees no commit itself, so it looks at the log all through the write (committing) and
// times each event from the last look that did not see it. A look takes both of its clocks before its
// snapshot: this process's before it is sent, and the database's now(), at which its transaction
// began. So no event is timed from a moment after its commit, which would hide a slow wake.
func TestEachWriteReachesTheOtherProcessWithinASecond(t *testing.T) {
	t.Parallel()
	rig := newWakesRig(t, 1)
	live := rig.b.openLiveFrames(t)
	live.subscribe(t, "events", map[string]any{"kind": "events"})
	live.await(t, "the start of the feed", func(frame liveFrame) bool { return frame.sub == "events" })
	waitForEveryEventPublished(t, rig.database)
	for _, write := range rig.writes(t) {
		written := rig.committing(t, func() { rig.make(t, write) })
		if !write.eventless {
			rig.requireActedWithinASecond(t, live, written, write.name)
		}
		queued := time.Now()
		testwait.Until(t, "the search items' worker to take what "+write.name+" queued", func() (int64, bool) {
			left := rig.count(t, `select count(*) from search_items_queue`)
			return left, left == 0
		})
		if took := time.Since(queued); took > searchWithin {
			t.Errorf("the search items that %s queued were taken after %v, want at most %v", write.name, took, searchWithin)
		}
	}
}

// TestAWriteInAnAPIProcessReachesAWorkerProcessWithinASecond runs one process with the api and rooms
// roles beside one with worker, and comments in the first. The first process's own live feed shows
// each comment's event, and the second process publishes it and stores the comment's search item,
// each within a second of the comment's commit. The comments are four seconds apart, so the search
// items' worker, which rests for a second after a pass, is at rest when one commits.
func TestAWriteInAnAPIProcessReachesAWorkerProcessWithinASecond(t *testing.T) {
	t.Parallel()
	rig := newWakesRigOf(t, 1, "api,rooms", "worker")
	live := rig.a.openLiveFrames(t)
	live.subscribe(t, "events", map[string]any{"kind": "events"})
	live.await(t, "the start of the feed", func(frame liveFrame) bool { return frame.sub == "events" })
	waitForEveryEventPublished(t, rig.database)
	next := time.NewTicker(4 * time.Second)
	defer next.Stop()
	for _, body := range []string{"The ibex", "The okapi", "The quokka"} {
		<-next.C
		written := rig.committing(t, func() {
			rig.a.call(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
		})
		if len(written) == 0 {
			t.Fatalf("the comment %q put no event in the log", body)
		}
		testwait.Until(t, "the worker process to store the search item of the comment "+body, func() (int64, bool) {
			stored := rig.count(t, `select count(*) from search_items where kind = 'comment' and strpos(text, $1) > 0`, body)
			return stored, stored == 1
		})
		if took := time.Since(written[0].uncommitted.here); took > wakesWithin {
			t.Errorf("the search item of the comment %q was stored after %v, want at most %v", body, took, wakesWithin)
		}
		rig.requireActedWithinASecond(t, live, written, "the comment "+body)
	}
}

func (r *wakesRig) requireActedWithinASecond(t *testing.T, live *liveFrames, written []wakesEvent, write string) {
	t.Helper()
	if len(written) == 0 {
		t.Errorf("%s put no event in the log", write)
	}
	for _, event := range written {
		frame := live.await(t, fmt.Sprintf("event %d (%s) of %s on the feed", event.id, event.kind, write), func(frame liveFrame) bool {
			return frame.event.ID == event.id
		})
		if took := frame.at.Sub(event.uncommitted.here); took > wakesWithin {
			t.Errorf("event %d (%s) of %s reached the feed %v after its commit, want at most %v", event.id, event.kind, write, took, wakesWithin)
		}
		if took := r.published(t, event.id).Sub(event.uncommitted.database); took > wakesWithin {
			t.Errorf("event %d (%s) of %s was published %v after its commit, want at most %v", event.id, event.kind, write, took, wakesWithin)
		}
	}
}

// TestALockedSearchQueueHoldsNoEventBackFromTheOutbox locks the search queue in a session of its own, as a
// vacuum full of it does, and commits events that queue no search item, each while the reads of the
// queue of both processes wait for that lock. The outbox publishes each within a second of its commit.
func TestALockedSearchQueueHoldsNoEventBackFromTheOutbox(t *testing.T) {
	t.Parallel()
	rig := newWakesRig(t, 1)
	waitForEveryEventPublished(t, rig.database)
	ctx := testwait.Context(t)
	if err := rig.commit(ctx, func(lock pgx.Tx) error {
		if _, err := lock.Exec(ctx, `lock table search_items_queue in access exclusive mode`); err != nil {
			return err
		}
		for n := range 5 {
			awaitQueueReadsAtALock(t, rig.database, 2)
			written := rig.committing(t, func() {
				if err := rig.commit(ctx, func(tx pgx.Tx) error {
					_, err := appendTitleEvent(ctx, tx, rig.issue, "Title "+strconv.Itoa(n))
					return err
				}); err != nil {
					t.Fatalf("write event %d: %v", n, err)
				}
			})
			if len(written) != 1 {
				t.Fatalf("write %d put %d events in the log, want 1", n, len(written))
			}
			if took := rig.published(t, written[0].id).Sub(written[0].uncommitted.database); took > wakesWithin {
				t.Errorf("event %d was published %v after its commit, want at most %v", n, took, wakesWithin)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("lock the search queue: %v", err)
	}
}

// TestAHundredEventsReachEachActingReaderWithinASecond commits a hundred events, spaced so that the
// timer of the processes' reads is met at every phase and no view changes twice in two seconds. Each
// moves the live feed, the outbox, a delivery view and the Legion facts within a second at the 99th
// percentile. All four times start right before the write, so none is too short: the feed's and the
// view's by this test's clock, and the other two, which the readers' own records give, by the
// database's.
//
// Where /dev/shm has room, the NATS server's store is in memory in each test of this file, and so is
// Postgres's data under Bazel (bazel/postgres/defs.bzl), since a stall of the machine's
// disk holds back a write and with it every reader that waits for it. So a pass proves nothing about a
// second on a disk that stalls. This run, from packages/envoy, measures that for Postgres, where
// DISPATCH_TEST_DATABASE_URL names a server whose data is on a disk; NATS's store stays in memory
// there too:
//
//	DISPATCH_TEST_EVENT_WAKES_SETUP=testdata/event-wakes/setup.sql go test -tags eventwakes,testhooks -count=25 -timeout 30m \
//		-run '^TestAHundredEventsReachEachActingReaderWithinASecond$' -v ./cmd/dispatch
func TestAHundredEventsReachEachActingReaderWithinASecond(t *testing.T) {
	t.Parallel()
	const perView, spacing = 5, 105 * time.Millisecond
	rig := newWakesRig(t, 20)
	issues := rig.legion.Open
	if len(issues) != 20 {
		t.Fatalf("the seed holds %d open issues, want 20", len(issues))
	}
	now := time.Now().UTC().Truncate(time.Second)
	views := make([]map[string]any, len(issues))
	for n, issue := range issues {
		day := now.Add(-time.Duration(n+2) * 24 * time.Hour)
		rig.shipIn(t, n+1, day, issue)
		views[n] = timelineOf(day, day.Add(4*time.Hour))
	}
	live := rig.b.openLiveFrames(t)
	live.subscribe(t, "events", map[string]any{"kind": "events"})
	live.await(t, "the start of the feed", func(frame liveFrame) bool { return frame.sub == "events" })
	subscribeViews(t, live, views)
	waitForEveryEventPublished(t, rig.database)
	rig.factsSettled(t)

	type timed struct {
		issue, title string
		id           int64
		at, stored   time.Time
	}
	writes := make([]timed, 0, perView*len(issues))
	next := time.NewTicker(spacing)
	defer next.Stop()
	for n := range cap(writes) {
		<-next.C
		write := timed{issue: issues[n%len(issues)], title: "Title " + strconv.Itoa(n)}
		if err := rig.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&write.stored); err != nil {
			t.Fatalf("read the database's clock before write %d: %v", n, err)
		}
		write.at = time.Now()
		if err := rig.commit(t.Context(), func(tx pgx.Tx) (err error) {
			write.id, err = appendLegionTitle(t.Context(), tx, write.issue, write.title)
			return err
		}); err != nil {
			t.Fatalf("write %d: %v", n, err)
		}
		writes = append(writes, write)
	}
	took := map[string][]time.Duration{}
	for _, write := range writes {
		feed := live.await(t, fmt.Sprintf("event %d on the feed", write.id), func(frame liveFrame) bool { return frame.event.ID == write.id })
		view := live.await(t, fmt.Sprintf("the title %q on a view", write.title), func(frame liveFrame) bool {
			return frame.kind == "delta" && frame.titles[write.issue] == write.title
		})
		took["the live relay"] = append(took["the live relay"], feed.at.Sub(write.at))
		took["the delivery hub"] = append(took["the delivery hub"], view.at.Sub(write.at))
		took["the outbox"] = append(took["the outbox"], rig.published(t, write.id).Sub(write.stored))
		took["the facts worker"] = append(took["the facts worker"], rig.factsMoved(t, write.id, write.issue).Sub(write.stored))
	}
	for reader, all := range took {
		slices.Sort(all)
		p99 := all[len(all)-1-len(all)/100]
		t.Logf("%s acted on %d events: median %v, p99 %v, slowest %v", reader, len(all),
			all[len(all)/2].Round(time.Millisecond), p99.Round(time.Millisecond), all[len(all)-1].Round(time.Millisecond))
		if p99 > wakesWithin {
			t.Errorf("%s acted on an event within %v at the 99th percentile, want %v", reader, p99, wakesWithin)
		}
	}
}

// TestARolledBackWriteGivesNoReaderWork has Postgres refuse each write's commit, and then commits a
// comment on another issue. The other process's feed and views, the notification stream and the
// Legion facts show nothing but that comment. The two processes run one build, as in production: a
// process of another build would write each row of the Legion facts again. Each process also publishes
// its GitHub rate report at every full minute, whatever is written, so the stream may show that too.
func TestARolledBackWriteGivesNoReaderWork(t *testing.T) {
	t.Parallel()
	rig := newWakesRig(t, 1)
	writes := rig.writes(t)
	titled := rig.legion.Open[0]
	day := time.Now().UTC().Truncate(time.Second).Add(-48 * time.Hour)
	rig.shipIn(t, 1, day, titled)
	writes = append(writes, wakesWrite{name: "a Legion session's title change", try: func() error {
		return rig.commit(t.Context(), func(tx pgx.Tx) error {
			_, err := appendLegionTitle(t.Context(), tx, titled, "Never committed")
			return err
		})
	}})
	live := rig.b.openLiveFrames(t)
	live.subscribe(t, "events", map[string]any{"kind": "events"})
	live.await(t, "the start of the feed", func(frame liveFrame) bool { return frame.sub == "events" })
	subscribeViews(t, live, []map[string]any{timelineOf(day, day.Add(4*time.Hour))})
	waitForEveryEventPublished(t, rig.database)
	published, err := envoybustest.ConnectFixture(t, rig.nats).SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("subscribe to the notification stream: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create sequence refused_commits;
		create function refuse_commit() returns trigger language plpgsql as $$
		begin
			perform nextval('refused_commits');
			raise exception 'this commit is refused';
		end $$;
		create constraint trigger refuse_events after insert on events deferrable initially deferred
			for each row when (new.issue_key is distinct from '`+rig.marker+`') execute function refuse_commit();
		create constraint trigger refuse_search_items after insert on search_items_queue deferrable initially deferred
			for each row when (new.item_id = '`+rig.issue+`') execute function refuse_commit();
	`); err != nil {
		t.Fatalf("refuse every commit but the marker's: %v", err)
	}
	rateReport := contracts.GithubRateSubject(contracts.GithubRateScopeNone, githubrateevents.ProgramDispatch, "")
	const refusals = `select case when is_called then last_value else 0 end from refused_commits`
	facts := rig.factsSettled(t)
	for n, write := range writes {
		seen, refused := len(live.from(0)), rig.count(t, refusals)
		if err := write.try(); (err == nil) != write.later {
			t.Fatalf("%s, whose commit Postgres refuses, answered %v", write.name, err)
		}
		testwait.Until(t, "Postgres to refuse the commit of "+write.name, func() (int64, bool) {
			now := rig.count(t, refusals)
			return now, now > refused
		})
		marker := fmt.Sprintf("After %d", n)
		before := rig.count(t, `select max(id) from events`)
		rig.mark(t, marker)
		last := rig.count(t, `select max(id) from events where issue_key = $1`, rig.marker)
		live.await(t, "the marker after "+write.name, func(frame liveFrame) bool { return frame.event.ID == last })
		for _, frame := range live.from(seen) {
			if frame.kind == "delta" || frame.event.ID != 0 && (frame.event.IssueKey != rig.marker || frame.event.ID <= before) {
				t.Errorf("%s was rolled back, and the other process sent %s %+v %v", write.name, frame.kind, frame.event, frame.titles)
			}
		}
		for {
			message, err := published.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatalf("read the marker after %s from the notification stream: %v", write.name, err)
			}
			if message.Subject == rateReport {
				t.Logf("passed over the GitHub rate report that came after %s", write.name)
				continue
			}
			if !strings.Contains(string(message.Data), rig.marker) {
				t.Errorf("%s was rolled back, and the outbox published on %s: %s", write.name, message.Subject, message.Data)
				continue
			}
			if strings.Contains(string(message.Data), marker) {
				break
			}
		}
	}
	if now := rig.factsSettled(t); now != facts {
		t.Errorf("the rolled-back writes moved %d rows of the Legion facts, want none", now-facts)
	}
}

type wakesMoment struct{ here, database time.Time }

type wakesEvent struct {
	id          int64
	kind        string
	uncommitted wakesMoment
}

func (r *wakesRig) committing(t *testing.T, write func()) []wakesEvent {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, r.databaseURL(t))
	if err != nil {
		t.Fatalf("connect to watch the event log: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	watch := &commitWatch{conn: conn, seen: map[int64]struct{}{}}
	if err := watch.start(ctx); err != nil {
		t.Fatalf("read where the event log stands: %v", err)
	}
	ended, watched := make(chan struct{}), make(chan error, 1)
	go func() { watched <- watch.until(ctx, ended) }()
	end := sync.OnceValue(func() error { close(ended); return <-watched })
	defer func() { _ = end() }()
	write()
	if err := end(); err != nil {
		t.Fatalf("watch the event log: %v", err)
	}
	return watch.committed
}

type commitWatch struct {
	conn      *pgx.Conn
	above     int64
	last      wakesMoment
	seen      map[int64]struct{}
	committed []wakesEvent
}

const commitLookEvery = 2 * time.Millisecond

func (w *commitWatch) start(ctx context.Context) error {
	w.last.here = time.Now()
	return w.conn.QueryRow(ctx, `select now(), coalesce(max(id), 0) from events`).Scan(&w.last.database, &w.above)
}

func (w *commitWatch) until(ctx context.Context, ended <-chan struct{}) error {
	for over := false; !over; {
		select {
		case <-ended:
			over = true
		case <-time.After(commitLookEvery):
		}
		if err := w.look(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (w *commitWatch) look(ctx context.Context) error {
	at := wakesMoment{here: time.Now()}
	var ids []int64
	var kinds []string
	if err := w.conn.QueryRow(ctx, `
		select now(), coalesce(array_agg(id order by id), '{}'), coalesce(array_agg(type order by id), '{}') from events where id > $1
	`, w.above).Scan(&at.database, &ids, &kinds); err != nil {
		return err
	}
	for n, id := range ids {
		if _, seen := w.seen[id]; !seen {
			w.seen[id] = struct{}{}
			w.committed = append(w.committed, wakesEvent{id: id, kind: kinds[n], uncommitted: w.last})
		}
	}
	w.last = at
	return nil
}

func (r *wakesRig) published(t *testing.T, id int64) time.Time {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the outbox to publish event %d", id), func() (time.Time, bool) {
		var at *time.Time
		if err := r.database.Pool.QueryRow(testwait.Context(t), `select published_at from events where id = $1`, id).Scan(&at); err != nil {
			t.Fatalf("read when event %d was published: %v", id, err)
		}
		if at == nil {
			return time.Time{}, false
		}
		return *at, true
	})
}

func (r *wakesRig) factsSettled(t *testing.T) (moved int64) {
	t.Helper()
	return testwait.Until(t, "the Legion facts worker to read every event and change and to log each row it moved", func() (int64, bool) {
		var settled bool
		if err := r.database.Pool.QueryRow(testwait.Context(t), `
			select exists (select from issue_facts_computed where project_key = $1)
			       and not exists (select from delivery_changes_pending)
			       and exists (select from issue_facts_cursor where name = 'events'
			                   and position >= (select coalesce(max(id), 0) from events))
			       and exists (select from issue_facts_cursor where name = 'legion_observations'
			                   and position >= (select coalesce(max(id), 0) from legion_observations))
			       and exists (select from issue_facts_cursor where name = 'delivery_changes'
			                   and position >= (select coalesce(max(seq), 0) from delivery_changes)),
			       (select count(*) from delivery_changes where kind = 'issue_facts')
		`, r.legion.Project).Scan(&settled, &moved); err != nil {
			t.Fatalf("read how far the Legion facts worker has come: %v", err)
		}
		return moved, settled
	})
}

func (r *wakesRig) factsMoved(t *testing.T, id int64, issue string) time.Time {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the facts of %s to move for event %d", issue, id), func() (time.Time, bool) {
		var at time.Time
		err := r.database.Pool.QueryRow(testwait.Context(t), `
			select change.at
			from events event join delivery_changes change on change.kind = 'issue_facts' and change.ref = $2 and change.at > event.created_at
			where event.id = $1 order by change.at limit 1`, id, issue).Scan(&at)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read when the facts of %s moved: %v", issue, err)
		}
		return at, err == nil
	})
}

func (r *wakesRig) shipIn(t *testing.T, number int, day time.Time, issue string) {
	t.Helper()
	opened, merged := day.Add(-time.Hour), day.Add(time.Hour)
	if err := delivery.UpsertPullRequest(t.Context(), r.database.Pool, delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: number, Title: "feat: change " + strconv.Itoa(number), Author: "octocat", IssueKey: &issue,
		URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), CreatedAt: &opened, MergedAt: &merged,
	}); err != nil {
		t.Fatalf("write the pull request of %s: %v", issue, err)
	}
	if _, err := r.database.Pool.Exec(t.Context(), `
		with shipping as (
			insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
			values ('acme/widgets', 'delivery', $2, $3, 'route', '{"kind":"user","id":"alice"}') returning id
		)
		insert into pull_request_deploys (repo, number, merge_sha, deploy_id) select 'acme/widgets', $1, $2, id from shipping`,
		number, fmt.Sprintf("%040x", number), day.Add(3*time.Hour)); err != nil {
		t.Fatalf("ship the pull request of %s on its day: %v", issue, err)
	}
}

func appendLegionTitle(ctx context.Context, tx pgx.Tx, issue, title string) (int64, error) {
	id, err := appendTitleEvent(ctx, tx, issue, title)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `update issues set title = $2 where key = $1`, issue, title)
	return id, err
}

func appendTitleEvent(ctx context.Context, tx pgx.Tx, issue, title string) (int64, error) {
	appended, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &issue, Type: "issue.updated",
		Actor:   model.Actor{Kind: "session", ID: "ses_wakes_" + issue, Origin: &model.ActorOrigin{SessionTitle: "Legion implementer · " + issue}},
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue, Title: title, Status: "in_progress"}},
	})
	return appended.ID, err
}
