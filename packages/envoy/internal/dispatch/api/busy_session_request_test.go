package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	busySession     = "00000000-0000-4000-8000-000000001000"
	busyIdleSession = "00000000-0000-4000-8000-000000001001"
	// busySessionTuples is past the number that gets a session its mark, and takes five steps to follow it.
	busySessionTuples   = 1_000
	busySessionStepRows = 200
	busySeedBatch       = 200
	busySourceProject   = "OTHER"
	busySealedProject   = "SEALED"
	busySource          = "OTHER-1"
	busyPublicNotes     = "OTHER-2"
	busyPlacedNotes     = "BRK-1"
	busyNote            = "A note that the busy session writes after its change."
	busyOpenKeys        = "OTHER OTHER OTHER {}"
	busyPlacedKeys      = "OTHER OTHER OTHER {BRK}"
)

var errBusySessionStepStopped = &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}

type busySessionTrace struct {
	mu        sync.Mutex
	records   int
	recording *pgx.Conn
	atCommit  func()
}

func (s *busySessionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	var atCommit func()
	switch {
	case strings.Contains(data.SQL, "insert into public.agent_sessions") && len(data.Args) > 0 && data.Args[0] == busySession:
		s.records++
		s.recording = conn
	case conn == s.recording && data.SQL == "commit":
		atCommit, s.atCommit, s.recording = s.atCommit, nil, nil
	}
	s.mu.Unlock()
	if atCommit != nil {
		atCommit()
	}
	return ctx
}

func (s *busySessionTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *busySessionTrace) recorded() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records
}

func (s *busySessionTrace) beforeNextCommit(do func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.atCommit = do
}

type busySessionRig struct {
	*liveSocketRig
	caller *brokerCaller
}

func newBusySessionRig(t *testing.T, filled storetest.Filled, options testServerOptions) *busySessionRig {
	t.Helper()
	options.store = storetest.OpenFilled(t, filled)
	broker, caller := ciphertokentest.NewStubBroker(t), newBrokerCaller(t)
	options.brokerTokens = stubBrokerTokens(t, broker)
	options.clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	options.liveSocketPingClock, options.liveSocketClock = clocktest.Held(), clocktest.Held()
	unplaced, placed, idle := personScopedTokenAnswer(caller.jkt), liveNamedToken(caller.jkt), liveNamedToken(caller.jkt)
	unplaced.Session, placed.Session, idle.Session = busySession, busySession, busyIdleSession
	broker.Says("unplaced", unplaced)
	broker.Says("placed", placed)
	broker.Says("idle", idle)
	return &busySessionRig{liveSocketRig: newLiveSocketRig(t, options, nil), caller: caller}
}

func busySessionFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "api session that 1,000 comments name (busySessionFilled)",
		Fill: func(ctx context.Context, database *store.Store) error {
			if err := database.FillKeys(ctx, testServerLogger(t)); err != nil {
				return err
			}
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
			defer stop()
			seedSessionProjects(t, database, brokerTestProject, busySourceProject, busySealedProject)
			for _, issue := range []struct{ project, key, title string }{
				{busySourceProject, busySource, "Generated comments"},
				{busySourceProject, busyPublicNotes, "Open remarks"},
				{brokerTestProject, busyPlacedNotes, "Placed remarks"},
			} {
				if key := createProjectIssue(t, handler, issue.project, issue.title, ""); key != issue.key {
					return fmt.Errorf("the fixture's issue is %s, want %s", key, issue.key)
				}
			}
			return writeBusySessionTuples(ctx, t, database)
		},
	}
}

func usedBusySessionFilled(t *testing.T) storetest.Filled {
	t.Helper()
	unused := busySessionFilled(t)
	return storetest.Filled{
		Key:  unused.Key + ", used once with no project (usedBusySessionFilled)",
		From: &unused,
		Fill: func(ctx context.Context, database *store.Store) error {
			if settled, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{
				Session: busySession, Person: brokerTestPerson, Broker: true,
			}); err != nil || !settled {
				return fmt.Errorf("record the busy session's first use: settled=%t error=%v", settled, err)
			}
			// A pass leaves a session whose step ran out of time to the next pass.
			for marked := true; marked; {
				drainBusySession(t, database, goOnStepping)
				if err := database.Pool.QueryRow(ctx, `select `+store.SessionTuplesMarkedSQL(`$1::text`), busySession).Scan(&marked); err != nil {
					return fmt.Errorf("read whether the busy session still has its mark: %w", err)
				}
			}
			if keys := busyTupleKeys(t, database); !maps.Equal(keys, map[string]int{busyOpenKeys: busySessionTuples}) {
				return fmt.Errorf("after a use with no project the fixture holds the keys %v, want %d of %s", keys, busySessionTuples, busyOpenKeys)
			}
			return nil
		},
	}
}

func writeBusySessionTuples(ctx context.Context, t *testing.T, database *store.Store) error {
	t.Helper()
	for first := 1; first <= busySessionTuples; first += busySeedBatch {
		var ids []string
		if err := database.Pool.QueryRow(ctx, `
			with written as (
				insert into comments (id, issue_key, author, body, created_at)
				select md5($2::text || '-' || n)::uuid, $1::text, jsonb_build_object('kind', 'session', 'id', $2::text),
					'A generated comment.', '2026-01-01'::timestamptz + n * interval '1 second'
				from generate_series($3::int, $4::int) n
				returning id
			)
			select array_agg(id::text order by id) from written`,
			busySource, busySession, first, first+busySeedBatch-1).Scan(&ids); err != nil {
			return fmt.Errorf("write the session's comments from %d: %w", first, err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
				return err
			}
			write, err := refs.CommentsNamingNoNode(ctx, tx, ids, slices.Repeat([]int64{graphstore.NoEvent}, len(ids)))
			if err != nil {
				return err
			}
			if write.Comments() != len(ids) {
				return fmt.Errorf("the graph write names %d of %d comments", write.Comments(), len(ids))
			}
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				write.Queue(b)
				return nil
			})
		}); err != nil {
			return fmt.Errorf("write the graph rows of the session's comments from %d: %w", first, err)
		}
	}
	for _, table := range []string{"comments", "graph_nodes", "graph_tuples"} {
		seedExec(t, database, "statistics of "+table, `analyze public.`+table)
	}
	var sessions, nodes, tuples int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from agent_sessions),
		(select count(*) from graph_nodes where kind = 'session' and id = $1),
		(select count(*) from graph_tuples where to_kind = 'session' and to_id = $1 or from_kind = 'session' and from_id = $1 and to_kind <> 'value')`,
		busySession).Scan(&sessions, &nodes, &tuples); err != nil {
		return fmt.Errorf("count the rows that name the busy session: %w", err)
	}
	if sessions != 0 || nodes != 1 || tuples != busySessionTuples {
		return fmt.Errorf("the fixture holds %d used sessions, %d nodes of the busy session and %d tuples that name it, want 0, 1 and %d",
			sessions, nodes, tuples, busySessionTuples)
	}
	if keys := busyTupleKeys(t, database); !maps.Equal(keys, map[string]int{busyOpenKeys: busySessionTuples}) {
		return fmt.Errorf("the fixture's comments, nodes and tuples hold the keys %v, want %d of %s", keys, busySessionTuples, busyOpenKeys)
	}
	return nil
}

func busyTupleKeys(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' ', source.project_key, node.subject_project, fact.project_key, fact.target_project_keys::text), count(*)
		from comments source
		join graph_nodes node on node.kind = 'comment' and node.id = source.id::text
		join graph_tuples fact on fact.from_kind = 'comment' and fact.from_id = source.id::text and fact.kind = 'authored_by'
			and fact.to_kind = 'session' and fact.to_id = $2
		where source.issue_key = $1
		group by 1`, busySource, busySession)
	if err != nil {
		t.Fatalf("read the keys of the busy session's tuples: %v", err)
	}
	held := map[string]int{}
	var keys string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&keys, &count}, func() error {
		held[keys] = count
		return nil
	}); err != nil {
		t.Fatalf("read the keys of the busy session's tuples: %v", err)
	}
	return held
}

func goOnStepping(store.SessionTuplesState) error { return nil }

func withBusySessionSteps(ctx context.Context, observe func(store.SessionTuplesState) error) context.Context {
	return store.WithSessionStepObserverForTest(store.WithSessionStepRowsForTest(ctx, busySessionStepRows), observe)
}

func (r *busySessionRig) whoami(t *testing.T, token string) *http.Request {
	t.Helper()
	return r.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
}

func (r *busySessionRig) note(t *testing.T, token, issue string) *http.Request {
	t.Helper()
	return r.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", token, map[string]any{"body": busyNote})
}

func (r *busySessionRig) send(request *http.Request, observe func(store.SessionTuplesState) error) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request.WithContext(withBusySessionSteps(request.Context(), observe)))
	return response
}

func (r *busySessionRig) sendUntilApplied(request func() *http.Request, observe func(store.SessionTuplesState) error) *httptest.ResponseRecorder {
	for {
		steps := 0
		response := r.send(request(), func(state store.SessionTuplesState) error {
			steps++
			return observe(state)
		})
		if steps == 0 || response.Code != http.StatusServiceUnavailable || gateRefusalOf(response).Code != "TRANSACTION_TIMEOUT" {
			return response
		}
	}
}

func drainBusySession(t *testing.T, database *store.Store, observe func(store.SessionTuplesState) error) int {
	t.Helper()
	updated := 0
	ctx := withBusySessionSteps(testwait.Context(t), func(state store.SessionTuplesState) error {
		updated += state.Updated
		return observe(state)
	})
	atOnce := func(time.Duration, int64) time.Duration { return 0 }
	if err := database.DrainSessionTuplesInBackground(ctx, testServerLogger(t), clock.Real(), atOnce); err != nil {
		t.Fatalf("drain the busy session's mark after %d tuples: %v", updated, err)
	}
	return updated
}

func (r *busySessionRig) wantMarked(t *testing.T, session string, want bool, when string) {
	t.Helper()
	var marked bool
	if err := r.database.Pool.QueryRow(t.Context(), `select `+store.SessionTuplesMarkedSQL(`$1::text`), session).Scan(&marked); err != nil {
		t.Fatalf("read whether the session %s has a mark: %v", session, err)
	}
	if marked != want {
		t.Fatalf("%s the session %s has a mark: %t, want %t", when, session, marked, want)
	}
}

func (r *busySessionRig) wantTupleKeys(t *testing.T, when string, want map[string]int) {
	t.Helper()
	if keys := busyTupleKeys(t, r.database); !maps.Equal(keys, want) {
		t.Fatalf("%s the comments, nodes and tuples of the busy session hold the keys %v, want %v", when, keys, want)
	}
}

func (r *busySessionRig) makePrivate(t *testing.T, projects ...string) {
	t.Helper()
	seedExec(t, r.database, "make projects private", `update projects set visibility = 'private', owner = 'alice' where key = any($1::text[])`, projects)
}

func (r *busySessionRig) notesOn(t *testing.T, issue string) int64 {
	t.Helper()
	return countRows(t, r.database, `select count(*) from comments where issue_key = $1`, issue)
}

func (r *busySessionRig) showsNote(t *testing.T, login string) bool {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/issues/"+busyPublicNotes+"/comments", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's read of the comments of %s answered %d %s, want 200", login, busyPublicNotes, response.Code, response.Body.String())
	}
	return strings.Contains(response.Body.String(), busyNote)
}

func (r *busySessionRig) tuplesRead(t *testing.T, login string) int64 {
	t.Helper()
	ctx := r.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login)))
	var read int64
	if err := r.served.deps.Store.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples where from_kind = 'comment' and kind = 'authored_by' and to_kind = 'session' and to_id = $2
			and from_id in (select id::text from comments where issue_key = $1)`, busySource, busySession).Scan(&read); err != nil {
		t.Fatalf("read the busy session's tuples as %s: %v", login, err)
	}
	return read
}

func (r *busySessionRig) storedVersions(t *testing.T) string {
	t.Helper()
	var versions string
	if err := r.database.Pool.QueryRow(t.Context(), `select
		(select xmin::text from agent_sessions where id = $1) || ' ' ||
		(select md5(string_agg(xmin::text, ',' order by seq)) from graph_tuples where to_kind = 'session' and to_id = $1)`,
		busySession).Scan(&versions); err != nil {
		t.Fatalf("read the row versions of the busy session and its tuples: %v", err)
	}
	return versions
}

func (r *busySessionRig) keyFillsDone(t *testing.T) bool {
	t.Helper()
	done, err := r.database.KeyFillsDone(t.Context())
	if err != nil {
		t.Fatalf("read whether the key fills are done: %v", err)
	}
	return done
}

func (r *busySessionRig) prepareAtNextCommit(t *testing.T, trace *busySessionTrace) *bool {
	t.Helper()
	prepared := new(bool)
	trace.beforeNextCommit(func() {
		seedExec(t, r.database, "a project prepares to turn private while the session's change is open",
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, 1, 'preparing', 'alice', now())`,
			busySealedProject)
		*prepared = true
	})
	return prepared
}

func publicBusySessionIsFollowed(t *testing.T, filled storetest.Filled, tuplesFilled bool) {
	t.Helper()
	trace := &busySessionTrace{}
	rig := newBusySessionRig(t, filled, testServerOptions{tracer: trace})
	if !tuplesFilled {
		seedExec(t, rig.database, "the fill of graph_tuples has not started", `delete from key_fills where table_name = 'graph_tuples'`)
	}
	answers := func(when string) {
		t.Helper()
		steps := 0
		response := rig.send(rig.whoami(t, "placed"), func(store.SessionTuplesState) error {
			steps++
			return nil
		})
		if response.Code != http.StatusOK || steps != 0 {
			t.Fatalf("%s the public session's request answered %d %s after %d steps, want 200 and no step",
				when, response.Code, response.Body.String(), steps)
		}
	}
	if response := rig.send(rig.whoami(t, "idle"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("the session that no tuple names answered %d %s, want 200", response.Code, response.Body.String())
	}
	wantSessionUse(t, rig.database, busyIdleSession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	rig.wantMarked(t, busyIdleSession, false, "with no tuple to change")
	rig.wantMarked(t, busySession, false, "before the change")

	answers("with every tuple to change")
	if sent := trace.recorded(); sent != 1 {
		t.Fatalf("the change was sent %d times, want once", sent)
	}
	wantSessionUse(t, rig.database, busySession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	rig.wantMarked(t, busySession, true, "after the change")
	rig.wantTupleKeys(t, "after the change", map[string]int{busyOpenKeys: busySessionTuples})

	first := 0
	updated := drainBusySession(t, rig.database, func(state store.SessionTuplesState) error {
		if first != 0 {
			return nil
		}
		first = state.Updated
		if !state.Marked || first <= 0 || first >= busySessionTuples || state.Done != int64(first) {
			t.Fatalf("the job's first step answers %+v, want an open mark and some of the %d tuples done", state, busySessionTuples)
		}
		answers("between two steps of the job")
		rig.wantMarked(t, busySession, true, "after a request between two steps")
		rig.wantTupleKeys(t, "between two steps", map[string]int{busyPlacedKeys: first, busyOpenKeys: busySessionTuples - first})
		return nil
	})
	if updated != busySessionTuples {
		t.Errorf("the job updated %d tuples, want each of the %d once", updated, busySessionTuples)
	}
	rig.wantMarked(t, busySession, false, "after the job")
	rig.wantTupleKeys(t, "after the job", map[string]int{busyPlacedKeys: busySessionTuples})

	versions := rig.storedVersions(t)
	answers("after the job")
	if sent := trace.recorded(); sent != 1 {
		t.Errorf("the change was sent %d times after two more requests, want once", sent)
	}
	rig.wantMarked(t, busySession, false, "after a later request")
	if after := rig.storedVersions(t); after != versions {
		t.Errorf("a later request wrote the session or its tuples again: row versions %s, want %s", after, versions)
	}
}

func TestAPublicBusySessionsFirstUseIsFollowedBeforeTheTupleFill(t *testing.T) {
	t.Parallel()
	publicBusySessionIsFollowed(t, busySessionFilled(t), false)
}

func TestAPublicBusySessionsFirstUseIsFollowedAfterTheTupleFill(t *testing.T) {
	t.Parallel()
	publicBusySessionIsFollowed(t, busySessionFilled(t), true)
}

func TestAPublicBusySessionsFirstProjectIsFollowedBeforeTheTupleFill(t *testing.T) {
	t.Parallel()
	publicBusySessionIsFollowed(t, usedBusySessionFilled(t), false)
}

func TestAPublicBusySessionsFirstProjectIsFollowedAfterTheTupleFill(t *testing.T) {
	t.Parallel()
	publicBusySessionIsFollowed(t, usedBusySessionFilled(t), true)
}

func TestABusySessionRequestStoppedBetweenStepsIsResumed(t *testing.T) {
	t.Parallel()
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
	rig.makePrivate(t, busySealedProject)

	var stopped store.SessionTuplesState
	refused := rig.send(rig.note(t, "placed", busyPlacedNotes), func(state store.SessionTuplesState) error {
		stopped = state
		return errBusySessionStepStopped
	})
	if refused.Code != http.StatusServiceUnavailable || gateRefusalOf(refused).Code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the request stopped after a step answered %d %s, want retryable 503 TRANSACTION_TIMEOUT", refused.Code, refused.Body.String())
	}
	done := int(stopped.Done)
	if !stopped.Marked || done <= 0 || done >= busySessionTuples {
		t.Fatalf("the request stopped at %+v, want an open mark and some of the %d tuples done", stopped, busySessionTuples)
	}
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
		t.Fatalf("the refused request wrote %d notes, want none", notes)
	}
	wantSessionUse(t, rig.database, busySession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	rig.wantMarked(t, busySession, true, "after the refused request")
	rig.wantTupleKeys(t, "after the refused request", map[string]int{busyPlacedKeys: done, busyOpenKeys: busySessionTuples - done})

	resumed := false
	response := rig.sendUntilApplied(func() *http.Request { return rig.note(t, "placed", busyPlacedNotes) }, func(state store.SessionTuplesState) error {
		if resumed {
			return nil
		}
		resumed = true
		if state.Updated <= 0 || state.Done != stopped.Done+int64(state.Updated) {
			t.Fatalf("the next request's first step answers %+v after %+v, want it to go on from there", state, stopped)
		}
		rig.wantTupleKeys(t, "after the next request's first step",
			map[string]int{busyPlacedKeys: done + state.Updated, busyOpenKeys: busySessionTuples - done - state.Updated})
		if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
			t.Errorf("the next request wrote %d notes before its last step, want none", notes)
		}
		return nil
	})
	if response.Code != http.StatusCreated || !resumed {
		t.Fatalf("the next request answered %d %s, having taken a step: %t, want 201 after the rest of the walk",
			response.Code, response.Body.String(), resumed)
	}
	rig.wantMarked(t, busySession, false, "after the next request")
	rig.wantTupleKeys(t, "after the next request", map[string]int{busyPlacedKeys: busySessionTuples})
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 1 {
		t.Errorf("the two requests wrote %d notes, want 1", notes)
	}
}

func TestKeyFillsAreNotDoneWhileABusySessionIsMarked(t *testing.T) {
	t.Parallel()
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{})
	if !rig.keyFillsDone(t) {
		t.Fatal("the key fills are not done before the session's change, so a mark would not be what holds them")
	}
	if response := rig.send(rig.whoami(t, "placed"), goOnStepping); response.Code != http.StatusOK {
		t.Fatalf("the session's first use answered %d %s, want 200", response.Code, response.Body.String())
	}
	rig.wantMarked(t, busySession, true, "after the change")
	if rig.keyFillsDone(t) {
		t.Error("the key fills are done while none of the marked session's tuples has its new keys")
	}
	open := 0
	drainBusySession(t, rig.database, func(state store.SessionTuplesState) error {
		if state.Marked {
			open++
			if rig.keyFillsDone(t) {
				t.Fatalf("the key fills are done after the step %+v, which leaves the mark open", state)
			}
		}
		return nil
	})
	if open == 0 {
		t.Error("no step left the mark open, so no answer was read between two steps")
	}
	rig.wantMarked(t, busySession, false, "after the job")
	if !rig.keyFillsDone(t) {
		t.Error("the key fills are not done after the last mark is gone")
	}
}

func TestABusySessionChangeOpenOverAPreparationIsSteppedAfterItsCommit(t *testing.T) {
	t.Parallel()
	trace := &busySessionTrace{}
	rig := newBusySessionRig(t, busySessionFilled(t), testServerOptions{tracer: trace})
	prepared := rig.prepareAtNextCommit(t, trace)

	steps := 0
	response := rig.sendUntilApplied(func() *http.Request { return rig.note(t, "placed", busyPlacedNotes) }, func(store.SessionTuplesState) error {
		steps++
		if notes := rig.notesOn(t, busyPlacedNotes); notes != 0 {
			t.Errorf("the request wrote %d notes by its step %d, want none before the last", notes, steps)
		}
		return nil
	})
	if !*prepared {
		t.Fatal("no project began to prepare between the session's change and its commit")
	}
	if response.Code != http.StatusCreated || steps == 0 {
		t.Fatalf("the request whose change was open over the preparation answered %d %s after %d steps, want 201 after the walk",
			response.Code, response.Body.String(), steps)
	}
	wantSessionUse(t, rig.database, busySession, brokerTestProject, "broker", brokerTestPerson, brokerTestProject)
	rig.wantMarked(t, busySession, false, "after the request")
	rig.wantTupleKeys(t, "after the request", map[string]int{busyPlacedKeys: busySessionTuples})
	if notes := rig.notesOn(t, busyPlacedNotes); notes != 1 {
		t.Errorf("the request wrote %d notes, want 1", notes)
	}
}
