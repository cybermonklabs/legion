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

// Each server models a separate process; restoring only the rows preserves that process's
// served-revision memory, as a database restore under a running server would.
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

// AA sorts before PRIV, so its held owner lock prevents B's start pass from reaching PRIV.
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

// The first project's overflowing revision makes every pass fail before reaching PRIV.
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

// No access read or routed write may set the floor on behalf of the membership answer.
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

func setVisibilityRevision(t *testing.T, database *store.Store, key string, revision int64) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update project_visibility_states set visibility_revision = $2 where project_key = $1`, key, revision)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set %s's visibility_revision to %d: %d rows (%v), want its one state row", key, revision, tag.RowsAffected(), err)
	}
}

type visibilityFieldsFixture struct {
	accessFixture
	issuer   *serviceTokenIssuer
	registry *metrics.Registry
	account  string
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

func visibilityFieldsOptions(t *testing.T, issuer *serviceTokenIssuer, registry *metrics.Registry) testServerOptions {
	t.Helper()
	return testServerOptions{
		admins: []string{accessAdmin}, oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}, metrics: registry,
	}
}

func (f visibilityFieldsFixture) startServerB(t *testing.T, floorUnwaited bool) http.Handler {
	t.Helper()
	options := visibilityFieldsOptions(t, f.issuer, metrics.New())
	options.store = f.database
	options.floorUnwaited = floorUnwaited
	handler, _, _, _ := newRegisteredTestServer(t, options)
	return handler
}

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

func (f visibilityFieldsFixture) accountRequest(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+f.account)
	return request
}

type visibilityFieldsAnswer struct {
	what       string
	membership bool

	Visibility         string `json:"visibility"`
	Closing            bool   `json:"closing"`
	VisibilityRevision int64  `json:"visibility_revision"`
}

// Decode keys before values so a missing field cannot pass as its zero value.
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

func noteHighest(highest map[string]int64, key string, answers ...visibilityFieldsAnswer) {
	for _, answer := range answers {
		highest[key] = max(highest[key], answer.VisibilityRevision)
	}
}

func wantAbove(t *testing.T, step string, answers []visibilityFieldsAnswer, floor int64, floorIs string) {
	t.Helper()
	for _, answer := range answers {
		if answer.VisibilityRevision <= floor {
			t.Errorf("%s: %s answered revision %d, want it above %d, %s", step, answer.what, answer.VisibilityRevision, floor, floorIs)
		}
	}
}

func wantVisibility(t *testing.T, step string, answers []visibilityFieldsAnswer, visibility string) {
	t.Helper()
	for _, answer := range answers {
		if answer.Visibility != visibility {
			t.Errorf("%s: %s answered visibility %q, want %q", step, answer.what, answer.Visibility, visibility)
		}
	}
}

func wantClosing(t *testing.T, step string, answers []visibilityFieldsAnswer, closing bool) {
	t.Helper()
	for _, answer := range answers {
		if answer.Closing != closing {
			t.Errorf("%s: %s answered closing %t, want %t", step, answer.what, answer.Closing, closing)
		}
	}
}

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

func markClosing(t *testing.T, database *store.Store, key string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `update project_visibility_states set closing = true where project_key = $1`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("mark %s closing: %d rows (%v), want its one state row", key, tag.RowsAffected(), err)
	}
}

func clockMicros(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var micros int64
	if err := database.Pool.QueryRow(context.Background(), `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&micros); err != nil {
		t.Errorf("read the database clock: %v", err)
	}
	return micros
}

type projectRowsSnapshot []projectRowSnapshot

type projectRowSnapshot struct {
	key        string
	visibility string
	state      storedVisibilityState
}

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
