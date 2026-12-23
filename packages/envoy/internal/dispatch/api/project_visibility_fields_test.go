package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every answer that states a project's visibility, the access record's reads and writes and the
// secrets broker's membership answer at both versions, also states the project's closing mark and
// its visibility revision, both as the project's state row in project_visibility_states holds
// them. The revision rises at every visibility write, whoever makes it, and stays above every
// revision a process answered for the project, across a restore of the database's rows too: a
// running process raises the row before it would answer below what it answered, and a starting
// process raises every project before it answers any. /metrics counts the closing projects and
// reads the age of the oldest. Each subtest runs on a database and a server, A, of its own; a
// second server, B, on the same database is a second process starting over the same rows. A
// restore puts back every project's visibility and state row as a snapshot held them, with no
// trigger firing, as the load of a dump does, and each step of a subtest asserts whatever an
// earlier step found, since each restore goes back to its subtest's one snapshot.
func TestProjectVisibilityFields(t *testing.T) {
	t.Parallel()
	for _, subtest := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"answers_carry_the_revision_and_the_stored_closing_mark", answersCarryTheRevisionAndTheStoredClosingMark},
		{"every_visibility_write_raises_the_revision", everyVisibilityWriteRaisesTheRevision},
		{"a_write_of_public_ends_the_closing", aWriteOfPublicEndsTheClosing},
		{"restore_before_a_write_of_public", restoreBeforeAWriteOfPublic},
		{"restore_before_a_write_of_private", restoreBeforeAWriteOfPrivate},
		{"restore_of_a_closing_project", restoreOfAClosingProject},
		{"metrics_count_the_closing_projects", metricsCountTheClosingProjects},
		{"a_starting_server_answers_after_its_start_raise", aStartingServerAnswersAfterItsStartRaise},
		{"a_refused_or_rolled_back_visibility_write_changes_nothing", aRefusedOrRolledBackVisibilityWriteChangesNothing},
		{"restore_after_an_unread_write", restoreAfterAnUnreadWrite},
		{"a_failed_start_raise_holds_every_answer", aFailedStartRaiseHoldsEveryAnswer},
		{"restore_after_a_membership_answer_alone", restoreAfterAMembershipAnswerAlone},
	} {
		t.Run(subtest.name, func(t *testing.T) {
			t.Parallel()
			subtest.run(t)
		})
	}
}

// Every answer of PUB (public), PRIV (private) and CLOSE (public, marked closing) holds both
// fields as the project's state row holds them, the writes of a person on the list and off it
// included; CLOSE alone answers closing, and its membership answer reads public.
func answersCarryTheRevisionAndTheStoredClosingMark(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	for _, key := range []string{"PUB", "PRIV", "CLOSE"} {
		f.project(t, key)
	}
	f.makePrivate(t, "PRIV")
	markClosing(t, f.database, "CLOSE")
	for _, project := range []struct {
		key     string
		closing bool
	}{{"PUB", false}, {"PRIV", false}, {"CLOSE", true}} {
		reads := f.answersOf(t, f.handler, project.key)
		wantStored(t, project.key+"'s reads", f.database, project.key, reads)
		wantClosing(t, project.key+"'s reads", reads, project.closing)
		if project.closing {
			for _, read := range reads {
				if read.membership && read.Visibility != model.ProjectPublic {
					t.Errorf("%s answered visibility %q, want public: a closing project stays public", read.what, read.Visibility)
				}
			}
		}
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			target := "/api/v2/projects/" + project.key + "/access/persons/" + accessFull
			written, ok := visibilityAnswerOf(t, method+" "+target+" as the owner", f.send(t, method, target, nil, accessOwner))
			if !ok {
				continue
			}
			wantStored(t, project.key+"'s write answer", f.database, project.key, []visibilityFieldsAnswer{written})
			wantClosing(t, project.key+"'s write answer", []visibilityFieldsAnswer{written}, project.closing)
		}
	}
}

// Each visibility write raises PUB's revision above the database clock read before it and above
// every revision PUB answered before it: a write of private at the store, the route's write of
// public, the same write on a project already public, a raw statement's write of private, and a
// closing mark; a project created answers a revision above the clock read before its create.
func everyVisibilityWriteRaisesTheRevision(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PUB")
	highest := map[string]int64{}
	noteHighest(highest, "PUB", f.answersOf(t, f.handler, "PUB")...)
	writePublic := func(step string) {
		wantAccess(t, step+": the owner's write of public on PUB", f.send(t, http.MethodPut, "/api/v2/projects/PUB/access",
			map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	}
	for _, write := range []struct {
		name  string
		key   string
		write func(step string) (clock int64)
	}{
		{"(a) PUB made private through access.SetVisibility", "PUB", func(string) int64 {
			clock := clockMicros(t, f.database)
			f.makePrivate(t, "PUB")
			return clock
		}},
		{"(b) the owner's write of public on PUB", "PUB", func(step string) int64 {
			clock := clockMicros(t, f.database)
			writePublic(step)
			return clock
		}},
		{"(c) the same write on PUB, public already", "PUB", func(step string) int64 {
			clock := clockMicros(t, f.database)
			writePublic(step)
			return clock
		}},
		{"(d) a raw statement's write of private on PUB", "PUB", func(step string) int64 {
			clock := clockMicros(t, f.database)
			if _, err := f.database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
				t.Errorf("%s: %v", step, err)
			}
			return clock
		}},
		{"(e) PUB, public again, marked closing", "PUB", func(step string) int64 {
			writePublic(step)
			clock := clockMicros(t, f.database)
			markClosing(t, f.database, "PUB")
			return clock
		}},
		{"(f) NEW created by POST /api/v1/projects", "NEW", func(string) int64 {
			clock := clockMicros(t, f.database)
			f.project(t, "NEW")
			return clock
		}},
	} {
		before := highest[write.key]
		clock := write.write(write.name)
		answers := f.answersOf(t, f.handler, write.key)
		wantAbove(t, write.name, answers, clock, "the database clock read before the write")
		wantAbove(t, write.name, answers, before, "the highest revision "+write.key+" answered before the write")
		noteHighest(highest, write.key, answers...)
	}
}

// The owner's write of public on CLOSE, which is closing, ends the closing: every answer then
// reads public and not closing, at a revision above every one CLOSE answered before, and the state
// row's closing_since is null.
func aWriteOfPublicEndsTheClosing(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")
	markClosing(t, f.database, "CLOSE")
	highest := map[string]int64{}
	noteHighest(highest, "CLOSE", f.answersOf(t, f.handler, "CLOSE")...)
	before := highest["CLOSE"]
	wantAccess(t, "the owner's write of public on CLOSE", f.send(t, http.MethodPut, "/api/v2/projects/CLOSE/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	answers := f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "after the write of public", answers, false)
	wantVisibility(t, "after the write of public", answers, model.ProjectPublic)
	wantAbove(t, "after the write of public", answers, before, "the highest revision CLOSE answered before the write")
	if state, ok := storedVisibilityStateOf(t, f.database, "CLOSE"); ok && state.closingSince != nil {
		t.Errorf("CLOSE's state row after the write of public holds %s, want closing_since null", state)
	}
}

// PRIV, private, is written public, then the rows are restored to the snapshot taken while it was
// private. A's write answer as the first act after the restore, A's next reads with no write
// between, A's next reads after another project's write, and B's first reads after B starts each
// read private, at a revision above every one PRIV answered before that restore.
func restoreBeforeAWriteOfPublic(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PRIV")
	f.project(t, "QQ")
	f.makePrivate(t, "PRIV")
	highest := map[string]int64{}

	answers := f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 1", answers, model.ProjectPrivate)
	noteHighest(highest, "PRIV", answers...)
	snapshot := snapshotProjectRows(t, f.database)

	wantAccess(t, "step 2: the owner's write of public on PRIV", f.send(t, http.MethodPut, "/api/v2/projects/PRIV/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	answers = f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 2", answers, model.ProjectPublic)
	noteHighest(highest, "PRIV", answers...)

	before := highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)

	target := "/api/v2/projects/PRIV/access/persons/" + accessFull
	if written, ok := visibilityAnswerOf(t, "step 4: PUT "+target+" as the owner", f.send(t, http.MethodPut, target, nil, accessOwner)); ok {
		wantVisibility(t, "step 4", []visibilityFieldsAnswer{written}, model.ProjectPrivate)
		wantAbove(t, "step 4", []visibilityFieldsAnswer{written}, before, "the highest revision A answered for PRIV before the restore")
		noteHighest(highest, "PRIV", written)
	}

	before = highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 5", answers, model.ProjectPrivate)
	wantAbove(t, "step 5", answers, before, "the highest revision A answered for PRIV before the restore")
	noteHighest(highest, "PRIV", answers...)

	before = highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)
	f.makePrivate(t, "QQ")
	answers = f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 6", answers, model.ProjectPrivate)
	wantAbove(t, "step 6", answers, before, "the highest revision A answered for PRIV before the restore")
	noteHighest(highest, "PRIV", answers...)

	before = highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.startServerB(t, false), "PRIV")
	wantVisibility(t, "step 7", answers, model.ProjectPrivate)
	wantAbove(t, "step 7", answers, before, "the highest revision A answered for PRIV before the restore")
}

// The mirror on PUB: public, made private at the store, then the rows are restored to the snapshot
// taken while it was public. Four membership reads sent to A at once, A's next reads after another
// project's write, and B's first reads after B starts each read public, at a revision above every
// one PUB answered before that restore.
func restoreBeforeAWriteOfPrivate(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PUB")
	f.project(t, "QQ")
	highest := map[string]int64{}

	answers := f.answersOf(t, f.handler, "PUB")
	wantVisibility(t, "step 1", answers, model.ProjectPublic)
	noteHighest(highest, "PUB", answers...)
	snapshot := snapshotProjectRows(t, f.database)

	f.makePrivate(t, "PUB")
	answers = f.answersOf(t, f.handler, "PUB")
	wantVisibility(t, "step 2", answers, model.ProjectPrivate)
	noteHighest(highest, "PUB", answers...)

	before := highest["PUB"]
	restoreProjectRows(t, f.database, snapshot)

	start := make(chan struct{})
	type pending struct {
		what     string
		answered <-chan *httptest.ResponseRecorder
	}
	var reads []pending
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, query := range []string{"?person=" + accessFull, ""} {
			target := version + "/projects/PUB/membership" + query
			reads = append(reads, pending{"step 4: GET " + target, serveConcurrently(f.handler, start, f.accountRequest(target))})
		}
	}
	close(start)
	answers = nil
	for _, read := range reads {
		if answer, ok := visibilityAnswerOf(t, read.what, awaitResponse(t, read.answered)); ok {
			answers = append(answers, answer)
		}
	}
	wantVisibility(t, "step 4", answers, model.ProjectPublic)
	wantAbove(t, "step 4", answers, before, "the highest revision A answered for PUB before the restore")
	noteHighest(highest, "PUB", answers...)

	before = highest["PUB"]
	restoreProjectRows(t, f.database, snapshot)
	f.makePrivate(t, "QQ")
	answers = f.answersOf(t, f.handler, "PUB")
	wantVisibility(t, "step 5", answers, model.ProjectPublic)
	wantAbove(t, "step 5", answers, before, "the highest revision A answered for PUB before the restore")
	noteHighest(highest, "PUB", answers...)

	before = highest["PUB"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.startServerB(t, false), "PUB")
	wantVisibility(t, "step 6", answers, model.ProjectPublic)
	wantAbove(t, "step 6", answers, before, "the highest revision A answered for PUB before the restore")
}

// CLOSE, closing, is written public, then the rows are restored to the snapshot taken while it was
// closing: A's next reads and B's first reads after B starts read closing again, A's public too, at
// a revision above every one CLOSE answered before that restore.
func restoreOfAClosingProject(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")
	highest := map[string]int64{}

	markClosing(t, f.database, "CLOSE")
	answers := f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "step 1", answers, true)
	noteHighest(highest, "CLOSE", answers...)
	snapshot := snapshotProjectRows(t, f.database)

	wantAccess(t, "step 2: the owner's write of public on CLOSE", f.send(t, http.MethodPut, "/api/v2/projects/CLOSE/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	answers = f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "step 2", answers, false)
	noteHighest(highest, "CLOSE", answers...)

	before := highest["CLOSE"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "step 3", answers, true)
	wantVisibility(t, "step 3", answers, model.ProjectPublic)
	wantAbove(t, "step 3", answers, before, "the highest revision A answered for CLOSE before the restore")
	noteHighest(highest, "CLOSE", answers...)

	before = highest["CLOSE"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.startServerB(t, false), "CLOSE")
	wantClosing(t, "step 4", answers, true)
	wantAbove(t, "step 4", answers, before, "the highest revision A answered for CLOSE before the restore")
}

// /metrics counts the closing projects and reads how long the oldest has been closing: 0 and 0
// with none, then as CLOSE and PUB are marked; CLOSE's closing_since is moved 90 seconds back,
// which no trigger sees, and the owner's write of public on CLOSE leaves PUB, marked moments ago,
// the oldest.
func metricsCountTheClosingProjects(t *testing.T) {
	const (
		count  = "envoy_dispatch_projects_closing"
		oldest = "envoy_dispatch_projects_closing_oldest_seconds"
	)
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")
	f.project(t, "PUB")
	read := func(step string) (closing, age float64, ok bool) {
		t.Helper()
		gauges := closingGauges(t, f.registry)
		closing, countRead := gauges[count]
		age, ageRead := gauges[oldest]
		if !countRead || !ageRead {
			t.Errorf("%s: /metrics holds a sample of %s: %t, of %s: %t; want both (%v)", step, count, countRead, oldest, ageRead, gauges)
		}
		return closing, age, countRead && ageRead
	}

	if closing, age, ok := read("no project closes"); ok && (closing != 0 || age != 0) {
		t.Errorf("no project closes: %s %v, %s %v; want 0 and 0", count, closing, oldest, age)
	}

	markClosing(t, f.database, "CLOSE")
	if tag, err := f.database.Pool.Exec(context.Background(), `
		update project_visibility_states set closing_since = clock_timestamp() - interval '90 seconds' where project_key = 'CLOSE'
	`); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("move CLOSE's closing_since 90 seconds back: %d rows (%v), want its one state row", tag.RowsAffected(), err)
	}
	if closing, age, ok := read("CLOSE closing for 90 seconds"); ok && (closing != 1 || age < 90 || age >= 150) {
		t.Errorf("CLOSE closing for 90 seconds: %s %v, %s %v; want 1, and at least 90 and below 150", count, closing, oldest, age)
	}

	markClosing(t, f.database, "PUB")
	if closing, age, ok := read("PUB closing too"); ok && (closing != 2 || age < 90) {
		t.Errorf("PUB closing too: %s %v, %s %v; want 2, and at least 90", count, closing, oldest, age)
	}

	wantAccess(t, "the owner's write of public on CLOSE", f.send(t, http.MethodPut, "/api/v2/projects/CLOSE/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	if closing, age, ok := read("CLOSE written public"); ok && (closing != 1 || age >= 60) {
		t.Errorf("CLOSE written public: %s %v, %s %v; want 1, and below 60", count, closing, oldest, age)
	}
}

// B, starting over rows restored below what A answered, answers neither a read nor a write of PRIV
// until its start raise has raised every project: the test holds AA's owner lock, which the raise
// meets before PRIV's (it takes the keys in order), and both of B's answers wait until the test
// lets it go, then answer above every revision PRIV answered before the restore. An answer that
// comes while the raise waits ends the subtest, since step 4 would wait for an answer already
// taken.
func aStartingServerAnswersAfterItsStartRaise(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "AA")
	f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	highest := map[string]int64{}
	ctx := context.Background()

	noteHighest(highest, "PRIV", f.answersOf(t, f.handler, "PRIV")...)
	snapshot := snapshotProjectRows(t, f.database)
	wantAccess(t, "step 1: the owner's write of public on PRIV", f.send(t, http.MethodPut, "/api/v2/projects/PRIV/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	answers := f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 1", answers, model.ProjectPublic)
	noteHighest(highest, "PRIV", answers...)
	before := highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)

	holder, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("step 2: begin the transaction that holds AA's owner lock: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("AA")); err != nil {
		t.Fatalf("step 2: take AA's owner lock: %v", err)
	}

	b := f.startServerB(t, true)
	now := make(chan struct{})
	close(now)
	readTarget := "/api/v2/projects/PRIV/membership?person=" + accessFull
	read := serveConcurrently(b, now, f.accountRequest(readTarget))
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "B's start raise", read); answered {
		t.Fatalf("step 3: B answered GET %s (%d %.400s) before its start raise waited on AA's owner lock, which this test holds",
			readTarget, early.Code, early.Body.String())
	}
	writeTarget := "/api/v2/projects/PRIV/access/persons/" + accessFull
	written := serveConcurrently(b, now, newDispatchRequest(t, http.MethodPut, writeTarget, nil, accessOwner))
	testwait.Span(t, time.Second, "B holds both answers inside its own process until its start raise, waiting on AA's owner lock, "+
		"ends: the test reads no state of that hold, every later action of the test that would show it ends the hold, and "+
		"synctest does not reach B's database connections; the span gives an answer that does not wait for the raise "+
		"the time to come")
	select {
	case early := <-read:
		t.Fatalf("step 3: B answered GET %s (%d %.400s) while its start raise waited on AA's owner lock", readTarget, early.Code, early.Body.String())
	case early := <-written:
		t.Fatalf("step 3: B answered PUT %s (%d %.400s) while its start raise waited on AA's owner lock", writeTarget, early.Code, early.Body.String())
	default:
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Errorf("step 4: end the transaction that holds AA's owner lock: %v", err)
	}
	for _, request := range []struct {
		what     string
		answered <-chan *httptest.ResponseRecorder
	}{{"step 4: B's GET " + readTarget, read}, {"step 4: B's PUT " + writeTarget + " as the owner", written}} {
		if answer, ok := visibilityAnswerOf(t, request.what, awaitResponse(t, request.answered)); ok {
			wantAbove(t, "step 4", []visibilityFieldsAnswer{answer}, before, "the highest revision A answered for PRIV before the restore")
		}
	}
}

// A visibility write that is refused, or rolled back, leaves CLOSE's state row and every answer as
// they were: a write of private on CLOSE, which is closing, through access.SetVisibility, refused
// by the database; a write of public through it in a transaction the test rolls back; and the
// owner's write of private through the route, which refuses it before it writes.
func aRefusedOrRolledBackVisibilityWriteChangesNothing(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")
	markClosing(t, f.database, "CLOSE")
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: accessOwner}
	for _, step := range []struct {
		name string
		act  func(step string)
	}{
		{"step 1: a write of private on CLOSE, closing, through access.SetVisibility", func(step string) {
			tx, err := f.database.Pool.Begin(ctx)
			if err != nil {
				t.Errorf("%s: begin: %v", step, err)
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, _, err = access.SetVisibility(ctx, tx, f.deps.Events, "CLOSE", model.ProjectPrivate, by)
			if state := store.ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) ||
				state.PgError().ConstraintName != "project_visibility_states_closing_public" {
				t.Errorf("%s: %v, want SQLSTATE %s naming project_visibility_states_closing_public", step, err, pgerrcode.CheckViolation)
			}
		}},
		{"step 2: a write of public on CLOSE through access.SetVisibility, rolled back", func(step string) {
			tx, err := f.database.Pool.Begin(ctx)
			if err != nil {
				t.Errorf("%s: begin: %v", step, err)
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, _, err := access.SetVisibility(ctx, tx, f.deps.Events, "CLOSE", model.ProjectPublic, by); err != nil {
				t.Errorf("%s: %v", step, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("%s: roll back: %v", step, err)
			}
		}},
		{"step 3: the owner's write of private on CLOSE", func(step string) {
			wantAccess(t, step, f.send(t, http.MethodPut, "/api/v2/projects/CLOSE/access",
				map[string]any{"visibility": model.ProjectPrivate}, accessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
		}},
	} {
		stateBefore, stateRead := storedVisibilityStateOf(t, f.database, "CLOSE")
		answersBefore := map[string]visibilityFieldsAnswer{}
		for _, answer := range f.answersOf(t, f.handler, "CLOSE") {
			answersBefore[answer.what] = answer
		}
		step.act(step.name)
		if stateAfter, ok := storedVisibilityStateOf(t, f.database, "CLOSE"); ok && stateRead && !stateAfter.equal(stateBefore) {
			t.Errorf("%s: CLOSE's state row holds %s, want it as it was: %s", step.name, stateAfter, stateBefore)
		}
		for _, answer := range f.answersOf(t, f.handler, "CLOSE") {
			if was, ok := answersBefore[answer.what]; ok && (answer.Closing != was.Closing || answer.VisibilityRevision != was.VisibilityRevision) {
				t.Errorf("%s: %s answered closing %t, revision %d; before the step closing %t, revision %d", step.name, answer.what,
					answer.Closing, answer.VisibilityRevision, was.Closing, was.VisibilityRevision)
			}
		}
	}
}

// A write's answer is a revision the process served, though nothing reads the project after it:
// PRIV, private, is written public with no read after the write, then the rows are restored to the
// snapshot taken while it was private, at the highest revision A's reads answered; A's next answers
// read private, above the write's answer.
func restoreAfterAnUnreadWrite(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	highest := map[string]int64{}

	answers := f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 1", answers, model.ProjectPrivate)
	noteHighest(highest, "PRIV", answers...)
	snapshot := snapshotProjectRows(t, f.database)

	before := highest["PRIV"]
	target := "/api/v2/projects/PRIV/access"
	if written, ok := visibilityAnswerOf(t, "step 2: PUT "+target+" of public as the owner",
		f.send(t, http.MethodPut, target, map[string]any{"visibility": model.ProjectPublic}, accessOwner)); ok {
		wantAbove(t, "step 2", []visibilityFieldsAnswer{written}, before, "the highest revision A answered for PRIV before the write")
		noteHighest(highest, "PRIV", written)
	}

	before = highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)
	answers = f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 3", answers, model.ProjectPrivate)
	wantAbove(t, "step 3", answers, before, "A's write answer, the highest revision A answered for PRIV before the restore")
}

// B, starting over rows restored below what A answered, answers no read of PRIV while each pass of
// its start raise fails: AA, whose key sorts before PRIV's, holds a revision no raise can go above,
// so each pass fails on AA before it reaches PRIV. Once AA's row is repaired, a pass succeeds, and
// B's read answers PRIV above every revision A answered for it before the restore.
func aFailedStartRaiseHoldsEveryAnswer(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "AA")
	f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	highest := map[string]int64{}

	noteHighest(highest, "PRIV", f.answersOf(t, f.handler, "PRIV")...)
	snapshot := snapshotProjectRows(t, f.database)
	wantAccess(t, "step 1: the owner's write of public on PRIV", f.send(t, http.MethodPut, "/api/v2/projects/PRIV/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
	answers := f.answersOf(t, f.handler, "PRIV")
	wantVisibility(t, "step 1", answers, model.ProjectPublic)
	noteHighest(highest, "PRIV", answers...)
	before := highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)

	// next_visibility_revision cannot go above the bigint ceiling, so every raise of AA fails
	// until its row is repaired.
	setVisibilityRevision(t, f.database, "AA", math.MaxInt64)
	b := f.startServerB(t, true)
	now := make(chan struct{})
	close(now)
	readTarget := "/api/v2/projects/PRIV/membership?person=" + accessFull
	read := serveConcurrently(b, now, f.accountRequest(readTarget))
	testwait.Span(t, 2*time.Second, "B holds its read inside its own process while each pass of its start raise fails on AA: "+
		"the test reads no state of that hold, and the span covers two of the raise's one-second retries")
	select {
	case early := <-read:
		t.Fatalf("step 2: B answered GET %s (%d %.400s) while each pass of its start raise failed on AA", readTarget, early.Code, early.Body.String())
	default:
	}

	setVisibilityRevision(t, f.database, "AA", 1)
	if answer, ok := visibilityAnswerOf(t, "step 3: B's GET "+readTarget, awaitResponse(t, read)); ok {
		wantVisibility(t, "step 3", []visibilityFieldsAnswer{answer}, model.ProjectPrivate)
		wantAbove(t, "step 3", []visibilityFieldsAnswer{answer}, before, "the highest revision A answered for PRIV before the restore")
	}
}

// A membership answer is a revision the process served, though the process answered the project
// through no other route: A reads PRIV only through the membership answers, another writer makes it
// public with a plain statement, as an older build or another process writes it, and the rows are
// restored to the snapshot taken while it was private; A's next membership answers read private,
// above every one A gave before the restore.
func restoreAfterAMembershipAnswerAlone(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	highest := map[string]int64{}
	membership := func() []visibilityFieldsAnswer {
		return append(f.membershipAnswersOf(t, f.handler, "/api/v1", "PRIV"), f.membershipAnswersOf(t, f.handler, "/api/v2", "PRIV")...)
	}

	answers := membership()
	wantVisibility(t, "step 1", answers, model.ProjectPrivate)
	noteHighest(highest, "PRIV", answers...)
	snapshot := snapshotProjectRows(t, f.database)

	if _, err := f.database.Pool.Exec(context.Background(), `update projects set visibility = 'public' where key = 'PRIV'`); err != nil {
		t.Errorf("step 2: a raw statement's write of public on PRIV: %v", err)
	}
	answers = membership()
	wantVisibility(t, "step 2", answers, model.ProjectPublic)
	noteHighest(highest, "PRIV", answers...)

	before := highest["PRIV"]
	restoreProjectRows(t, f.database, snapshot)
	answers = membership()
	wantVisibility(t, "step 3", answers, model.ProjectPrivate)
	wantAbove(t, "step 3", answers, before, "the highest revision A's membership answers gave for PRIV before the restore")
}

// setVisibilityRevision writes key's visibility_revision alone, which fires no trigger.
func setVisibilityRevision(t *testing.T, database *store.Store, key string, revision int64) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update project_visibility_states set visibility_revision = $2 where project_key = $1`, key, revision)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set %s's visibility_revision to %d: %d rows (%v), want its one state row", key, revision, tag.RowsAffected(), err)
	}
}

// visibilityFieldsFixture is the access fixture whose server, A, also admits the access account's
// token to the membership answers and adds its gauges to registry.
type visibilityFieldsFixture struct {
	accessFixture
	issuer   *serviceTokenIssuer
	registry *metrics.Registry
	// account is the access account's token, which the membership answers admit.
	account string
}

func newVisibilityFieldsFixture(t *testing.T) visibilityFieldsFixture {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	registry := metrics.New()
	return visibilityFieldsFixture{
		accessFixture: newAccessFixture(t, visibilityFieldsOptions(t, issuer, registry)),
		issuer:        issuer,
		registry:      registry,
		account:       issuer.mint(t, serviceTokenAudience),
	}
}

// visibilityFieldsOptions are the settings of the fixture's servers: the access account issuer's
// tokens verified and admitted, and the server's gauges on registry.
func visibilityFieldsOptions(t *testing.T, issuer *serviceTokenIssuer, registry *metrics.Registry) testServerOptions {
	t.Helper()
	return testServerOptions{
		admins: []string{accessAdmin}, oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}, metrics: registry,
	}
}

// startServerB starts server B on the fixture's database with A's settings and a registry of its
// own, as a second process starts over the same rows. floorUnwaited answers B before its start
// raise ends.
func (f visibilityFieldsFixture) startServerB(t *testing.T, floorUnwaited bool) http.Handler {
	t.Helper()
	options := visibilityFieldsOptions(t, f.issuer, metrics.New())
	options.store = f.database
	options.floorUnwaited = floorUnwaited
	handler, _, _, _ := newRegisteredTestServer(t, options)
	return handler
}

// answersOf is every answer of handler that states key's visibility and reads nothing else: GET
// /projects/{key}/access as the owner, and GET /projects/{key}/membership for a full member and
// for no person with the access account's token, at /api/v1 and /api/v2. An answer that is no 200,
// or lacks one of the three fields, fails t and is left out.
func (f visibilityFieldsFixture) answersOf(t *testing.T, handler http.Handler, key string) []visibilityFieldsAnswer {
	t.Helper()
	var answers []visibilityFieldsAnswer
	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/projects/" + key + "/access"
		if answer, ok := visibilityAnswerOf(t, "GET "+target+" as the owner", dispatchRequest(t, handler, http.MethodGet, target, nil, accessOwner)); ok {
			answers = append(answers, answer)
		}
		answers = append(answers, f.membershipAnswersOf(t, handler, version, key)...)
	}
	return answers
}

// membershipAnswersOf is handler's GET {version}/projects/{key}/membership for a full member and for
// no person, with the access account's token: the answers the secrets broker reads.
func (f visibilityFieldsFixture) membershipAnswersOf(t *testing.T, handler http.Handler, version, key string) []visibilityFieldsAnswer {
	t.Helper()
	var answers []visibilityFieldsAnswer
	for _, query := range []string{"?person=" + accessFull, ""} {
		target := version + "/projects/" + key + "/membership" + query
		if answer, ok := visibilityAnswerOf(t, "GET "+target, agentRequest(t, handler, http.MethodGet, target, nil, f.account)); ok {
			answer.membership = true
			answers = append(answers, answer)
		}
	}
	return answers
}

// accountRequest is a GET of target with the access account's token.
func (f visibilityFieldsFixture) accountRequest(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+f.account)
	return request
}

// visibilityFieldsAnswer is what one answer says of a project's visibility, and what asked it.
type visibilityFieldsAnswer struct {
	what       string
	membership bool

	Visibility         string `json:"visibility"`
	Closing            bool   `json:"closing"`
	VisibilityRevision int64  `json:"visibility_revision"`
}

// visibilityAnswerOf reads the visibility, the closing mark and the revision of response, which
// what asked for. A response that is no 200, or that holds no value for one of the three, fails t
// and answers false, so a field missing never reads as its zero.
func visibilityAnswerOf(t *testing.T, what string, response *httptest.ResponseRecorder) (visibilityFieldsAnswer, bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Errorf("%s: %d %.400s, want 200", what, response.Code, response.Body.String())
		return visibilityFieldsAnswer{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Errorf("%s: decode %.400s: %v", what, response.Body.String(), err)
		return visibilityFieldsAnswer{}, false
	}
	var missing []string
	for _, name := range []string{"visibility", "closing", "visibility_revision"} {
		if raw, held := fields[name]; !held || string(raw) == "null" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%s: the answer holds no %s: %.400s", what, strings.Join(missing, " and no "), response.Body.String())
		return visibilityFieldsAnswer{}, false
	}
	answer := visibilityFieldsAnswer{what: what}
	if err := errors.Join(json.Unmarshal(fields["visibility"], &answer.Visibility), json.Unmarshal(fields["closing"], &answer.Closing),
		json.Unmarshal(fields["visibility_revision"], &answer.VisibilityRevision)); err != nil {
		t.Errorf("%s: decode the fields of %.400s: %v", what, response.Body.String(), err)
		return visibilityFieldsAnswer{}, false
	}
	return answer, true
}

// noteHighest raises highest[key] to the highest revision of answers.
func noteHighest(highest map[string]int64, key string, answers ...visibilityFieldsAnswer) {
	for _, answer := range answers {
		highest[key] = max(highest[key], answer.VisibilityRevision)
	}
}

// wantAbove fails t for each of answers whose revision is not above floor, which floorIs names.
func wantAbove(t *testing.T, step string, answers []visibilityFieldsAnswer, floor int64, floorIs string) {
	t.Helper()
	for _, answer := range answers {
		if answer.VisibilityRevision <= floor {
			t.Errorf("%s: %s answered revision %d, want it above %d, %s", step, answer.what, answer.VisibilityRevision, floor, floorIs)
		}
	}
}

// wantVisibility fails t for each of answers that does not read visibility.
func wantVisibility(t *testing.T, step string, answers []visibilityFieldsAnswer, visibility string) {
	t.Helper()
	for _, answer := range answers {
		if answer.Visibility != visibility {
			t.Errorf("%s: %s answered visibility %q, want %q", step, answer.what, answer.Visibility, visibility)
		}
	}
}

// wantClosing fails t for each of answers whose closing mark is not closing.
func wantClosing(t *testing.T, step string, answers []visibilityFieldsAnswer, closing bool) {
	t.Helper()
	for _, answer := range answers {
		if answer.Closing != closing {
			t.Errorf("%s: %s answered closing %t, want %t", step, answer.what, answer.Closing, closing)
		}
	}
}

// wantStored fails t for each of answers whose closing mark or revision is not the one key's state
// row holds.
func wantStored(t *testing.T, step string, database *store.Store, key string, answers []visibilityFieldsAnswer) {
	t.Helper()
	state, ok := storedVisibilityStateOf(t, database, key)
	if !ok {
		return
	}
	for _, answer := range answers {
		if answer.Closing != state.closing || answer.VisibilityRevision != state.visibilityRevision {
			t.Errorf("%s: %s answered closing %t, revision %d; %s's state row holds %s", step, answer.what,
				answer.Closing, answer.VisibilityRevision, key, state)
		}
	}
}

// storedVisibilityState is a project's row of project_visibility_states.
type storedVisibilityState struct {
	closing            bool
	closingSince       *time.Time
	visibilityRevision int64
}

func (s storedVisibilityState) equal(other storedVisibilityState) bool {
	return s.closing == other.closing && s.visibilityRevision == other.visibilityRevision &&
		(s.closingSince == nil) == (other.closingSince == nil) && (s.closingSince == nil || s.closingSince.Equal(*other.closingSince))
}

func (s storedVisibilityState) String() string {
	since := "null"
	if s.closingSince != nil {
		since = s.closingSince.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("closing %t, closing_since %s, revision %d", s.closing, since, s.visibilityRevision)
}

// storedVisibilityStateOf reads key's state row, failing t and answering false where it cannot.
func storedVisibilityStateOf(t *testing.T, database *store.Store, key string) (storedVisibilityState, bool) {
	t.Helper()
	var state storedVisibilityState
	if err := database.Pool.QueryRow(context.Background(), `
		select closing, closing_since, visibility_revision from project_visibility_states where project_key = $1
	`, key).Scan(&state.closing, &state.closingSince, &state.visibilityRevision); err != nil {
		t.Errorf("read %s's state row: %v", key, err)
		return storedVisibilityState{}, false
	}
	return state, true
}

// markClosing marks key closing, as a switch to private that has begun does.
func markClosing(t *testing.T, database *store.Store, key string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `update project_visibility_states set closing = true where project_key = $1`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("mark %s closing: %d rows (%v), want its one state row", key, tag.RowsAffected(), err)
	}
}

// clockMicros is the database's clock, clock_timestamp(), in microseconds, the unit of a revision.
func clockMicros(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var micros int64
	if err := database.Pool.QueryRow(context.Background(), `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&micros); err != nil {
		t.Errorf("read the database clock: %v", err)
	}
	return micros
}

// projectRowsSnapshot is every project's visibility and state row, as a dump of the database holds
// them; these and the database's clock are all the revision rule reads besides each process's
// memory.
type projectRowsSnapshot []projectRowSnapshot

type projectRowSnapshot struct {
	key        string
	visibility string
	state      storedVisibilityState
}

// snapshotProjectRows takes every project's row, failing t for a project with no state row and
// answering nil where it cannot read them.
func snapshotProjectRows(t *testing.T, database *store.Store) projectRowsSnapshot {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select p.key, p.visibility, s.project_key is not null, coalesce(s.closing, false), s.closing_since, coalesce(s.visibility_revision, 0)
		from projects p left join project_visibility_states s on s.project_key = p.key
		order by p.key
	`)
	if err != nil {
		t.Errorf("snapshot the project rows: %v", err)
		return nil
	}
	defer rows.Close()
	var snapshot projectRowsSnapshot
	for rows.Next() {
		var row projectRowSnapshot
		var stated bool
		if err := rows.Scan(&row.key, &row.visibility, &stated, &row.state.closing, &row.state.closingSince, &row.state.visibilityRevision); err != nil {
			t.Errorf("snapshot the project rows: %v", err)
			return nil
		}
		if !stated {
			t.Errorf("snapshot the project rows: project %s has no state row", row.key)
			continue
		}
		snapshot = append(snapshot, row)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("snapshot the project rows: %v", err)
		return nil
	}
	return snapshot
}

// restoreProjectRows writes snapshot back in one transaction under session_replication_role
// replica, so no trigger fires, as a restore loads its rows.
func restoreProjectRows(t *testing.T, database *store.Store, snapshot projectRowsSnapshot) {
	t.Helper()
	if len(snapshot) == 0 {
		t.Errorf("restore the project rows: the snapshot holds none")
		return
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Errorf("restore the project rows: begin: %v", err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Errorf("restore the project rows: %v", err)
		return
	}
	for _, row := range snapshot {
		if _, err := tx.Exec(ctx, `update projects set visibility = $2 where key = $1`, row.key, row.visibility); err != nil {
			t.Errorf("restore %s's visibility: %v", row.key, err)
			return
		}
		if _, err := tx.Exec(ctx, `
			update project_visibility_states set closing = $2, closing_since = $3, visibility_revision = $4 where project_key = $1
		`, row.key, row.state.closing, row.state.closingSince, row.state.visibilityRevision); err != nil {
			t.Errorf("restore %s's state row: %v", row.key, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("restore the project rows: commit: %v", err)
	}
}

// closingGauges reads the closing gauges' samples from registry's text answer, by metric name; a
// gauge the answer holds no sample of is absent from the map.
func closingGauges(t *testing.T, registry *metrics.Registry) map[string]float64 {
	t.Helper()
	gauges := map[string]float64{}
	for line := range strings.Lines(scrape(t, registry)) {
		name, value, sample := strings.Cut(strings.TrimSpace(line), " ")
		if !sample || !strings.HasPrefix(name, "envoy_dispatch_projects_closing") {
			continue
		}
		read, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Errorf("/metrics: the sample %q holds no number: %v", line, err)
			continue
		}
		gauges[name] = read
	}
	return gauges
}

// serveConcurrently serves request on handler on a goroutine of its own once start is closed, and
// answers the channel its response comes on.
func serveConcurrently(handler http.Handler, start <-chan struct{}, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		<-start
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}
