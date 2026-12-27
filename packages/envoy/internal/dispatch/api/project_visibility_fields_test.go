package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
		{"a_write_of_public_restores_a_missing_state_row", aWriteOfPublicRestoresAMissingStateRow},
		{"a_plain_visibility_write_restores_a_missing_state_row", aPlainVisibilityWriteRestoresAMissingStateRow},
		{"restore_before_a_write_of_public", restoreBeforeAWriteOfPublic},
		{"restore_before_a_write_of_private", restoreBeforeAWriteOfPrivate},
		{"restore_of_a_closing_project", restoreOfAClosingProject},
		{"metrics_count_the_closing_projects", metricsCountTheClosingProjects},
		{"a_refused_or_rolled_back_visibility_write_changes_nothing", aRefusedOrRolledBackVisibilityWriteChangesNothing},
		{"a_failed_raise_refuses_its_project_alone", aFailedRaiseRefusesItsProjectAlone},
		{"every_answer_path_keeps_its_rules_alone", everyAnswerPathKeepsItsRulesAlone},
		{"a_raised_write_answer_reads_its_project_again", aRaisedWriteAnswerReadsItsProjectAgain},
		{"a_held_read_answers_the_sight_after_its_wait", aHeldReadAnswersTheSightAfterItsWait},
		{"a_held_write_answers_the_authority_after_its_wait", aHeldWriteAnswersTheAuthorityAfterItsWait},
		{"a_new_process_raises_a_project_before_its_first_read", aNewProcessRaisesAProjectBeforeItsFirstRead},
		{"a_held_project_holds_up_no_other_project", aHeldProjectHoldsUpNoOtherProject},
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
		f.listWithNoAnswer(t, key, accessRestricted)
	}
	f.makePrivate(t, "PRIV")
	markClosing(t, f.database, "CLOSE")
	for _, project := range []struct {
		key     string
		closing bool
	}{{"PUB", false}, {"PRIV", false}, {"CLOSE", true}} {
		reads := f.answersOf(t, f.handler, project.key)
		for _, path := range visibilityAnswerPaths {
			if answer, ok := f.answerAlone(t, path.name, f.handler, path, project.key); ok {
				reads = append(reads, answer)
			}
		}
		wantStored(t, project.key+"'s answers", f.database, project.key, reads)
		wantClosing(t, project.key+"'s answers", reads, project.closing)
		if project.closing {
			for _, read := range reads {
				if read.membership && read.Visibility != model.ProjectPublic {
					t.Errorf("%s answered visibility %q, want public: a closing project stays public", read.what, read.Visibility)
				}
			}
		}
		target := "/api/v2/projects/" + project.key + "/access/persons/" + accessFull
		if written, ok := visibilityAnswerOf(t, "DELETE "+target+" as the owner", f.send(t, http.MethodDelete, target, nil, accessOwner)); ok {
			wantStored(t, project.key+"'s removal answer", f.database, project.key, []visibilityFieldsAnswer{written})
			wantClosing(t, project.key+"'s removal answer", []visibilityFieldsAnswer{written}, project.closing)
		}
	}
}

func everyVisibilityWriteRaisesTheRevision(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PUB")
	setVisibilityRevision(t, f.database, "PUB", storetest.ClockMicros(t, f.database)+60_000_000)
	highest := map[string]int64{"PUB": highestOf(0, f.answersOf(t, f.handler, "PUB")...)}
	for _, write := range []struct {
		name  string
		key   string
		write func(step string) (clock int64)
	}{
		{"(a) PUB made private through access.SetVisibility", "PUB", func(string) int64 {
			clock := storetest.ClockMicros(t, f.database)
			f.makePrivate(t, "PUB")
			return clock
		}},
		{"(b) the owner's write of public on PUB", "PUB", func(step string) int64 {
			clock := storetest.ClockMicros(t, f.database)
			f.writePublic(t, step, "PUB")
			return clock
		}},
		{"(c) the same write on PUB, public already", "PUB", func(step string) int64 {
			clock := storetest.ClockMicros(t, f.database)
			f.writePublic(t, step, "PUB")
			return clock
		}},
		{"(d) a raw statement's write of private on PUB", "PUB", func(step string) int64 {
			clock := storetest.ClockMicros(t, f.database)
			if _, err := f.database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'PUB'`); err != nil {
				t.Errorf("%s: %v", step, err)
			}
			return clock
		}},
		{"(e) PUB, public again, marked closing", "PUB", func(step string) int64 {
			f.writePublic(t, step, "PUB")
			clock := storetest.ClockMicros(t, f.database)
			markClosing(t, f.database, "PUB")
			return clock
		}},
		{"(f) NEW created by POST /api/v1/projects", "NEW", func(string) int64 {
			clock := storetest.ClockMicros(t, f.database)
			f.project(t, "NEW")
			return clock
		}},
	} {
		before := highest[write.key]
		clock := write.write(write.name)
		if state := storetest.VisibilityStateOf(t, f.database, write.key); state.Revision <= max(clock, before) {
			t.Errorf("%s: the stored revision is %d, want above the prior revision %d and database clock %d",
				write.name, state.Revision, before, clock)
		}
		answers := f.answersOf(t, f.handler, write.key)
		wantAbove(t, write.name, answers, clock, "the database clock read before the write")
		wantAbove(t, write.name, answers, before, "the highest revision "+write.key+" answered before the write")
		highest[write.key] = highestOf(before, answers...)
	}
}

func aWriteOfPublicEndsTheClosing(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")
	markClosing(t, f.database, "CLOSE")
	before := highestOf(0, f.answersOf(t, f.handler, "CLOSE")...)
	f.writePublic(t, "the owner's write of public on CLOSE", "CLOSE")
	answers := f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "after the write of public", answers, false)
	wantVisibility(t, "after the write of public", answers, model.ProjectPublic)
	wantAbove(t, "after the write of public", answers, before, "the highest revision CLOSE answered before the write")
	if state := storetest.VisibilityStateOf(t, f.database, "CLOSE"); state.ClosingSince != nil {
		t.Errorf("CLOSE's state row after the write of public holds %s, want closing_since null", state)
	}
}

func aWriteOfPublicRestoresAMissingStateRow(t *testing.T) {
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(strings.TrimPrefix(version, "/api/"), func(t *testing.T) {
			f := newPathFixture(t)
			setVisibilityRevision(t, f.database, "PRIV", storetest.ClockMicros(t, f.database)+60_000_000)
			floor := highestOf(0, f.answersOf(t, f.handler, "PRIV")...)
			f.dropStateRow(t, "PRIV")
			before := f.accessRowsAndChanges(t, "PRIV")
			target := version + "/projects/PRIV/access"
			requests := []*http.Request{
				newDispatchRequest(t, http.MethodGet, target, nil, accessOwner),
				newDispatchRequest(t, http.MethodPut, target+"/persons/"+accessFull, nil, accessOwner),
				newDispatchRequest(t, http.MethodDelete, target+"/persons/"+accessRestricted, nil, accessOwner),
				newDispatchRequest(t, http.MethodPut, target, map[string]any{"owner": accessFull}, accessOwner),
			}
			for _, query := range []string{"?person=" + accessFull, ""} {
				requests = append(requests, f.accountRequest(version+"/projects/PRIV/membership"+query))
			}
			for _, request := range requests {
				response := httptest.NewRecorder()
				f.handler.ServeHTTP(response, request)
				wantAccess(t, request.Method+" "+request.URL.String()+" with no state row", response,
					http.StatusServiceUnavailable, apicode.VisibilityNotReady)
			}
			if after := f.accessRowsAndChanges(t, "PRIV"); after != before {
				t.Errorf("the refused requests left %s, want %s", after, before)
			}
			if after := f.served.revisions.Floor("PRIV"); after != floor {
				t.Errorf("the refused requests left the served floor at %d, want %d", after, floor)
			}
			var owner string
			var stated bool
			if err := f.database.Pool.QueryRow(context.Background(), `
				select coalesce(owner, ''), exists (select 1 from project_visibility_states where project_key = $1)
				from projects where key = $1
			`, "PRIV").Scan(&owner, &stated); err != nil {
				t.Fatalf("read PRIV after the refused requests: %v", err)
			}
			if owner != accessOwner || stated {
				t.Fatalf("the refused requests left owner %q and state row present %t, want owner %q and no state row",
					owner, stated, accessOwner)
			}

			answer, ok := visibilityAnswerOf(t, "PUT "+target+" public with no state row",
				f.send(t, http.MethodPut, target, map[string]any{"visibility": model.ProjectPublic}, accessOwner))
			if !ok {
				return
			}
			answers := []visibilityFieldsAnswer{answer}
			wantAbove(t, "the write of public", answers, floor, "the revision served before the state row was deleted")
			wantVisibility(t, "the write of public", answers, model.ProjectPublic)
			wantClosing(t, "the write of public", answers, false)
			state := storetest.VisibilityStateOf(t, f.database, "PRIV")
			if state.Closing || state.ClosingSince != nil || state.Revision != answer.VisibilityRevision {
				t.Errorf("the restored state row holds %s, want not closing, closing_since null and the answered revision %d",
					state, answer.VisibilityRevision)
			}
		})
	}
}

func aPlainVisibilityWriteRestoresAMissingStateRow(t *testing.T) {
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run(visibility, func(t *testing.T) {
			f := newVisibilityFieldsFixture(t)
			f.project(t, "PUB")
			markClosing(t, f.database, "PUB")
			f.dropStateRow(t, "PUB")
			clock := storetest.ClockMicros(t, f.database)
			tag, err := f.database.Pool.Exec(context.Background(), `update projects set visibility = $2 where key = $1`, "PUB", visibility)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("write %s with plain SQL and no state row: %d rows (%v), want one", visibility, tag.RowsAffected(), err)
			}
			state := storetest.VisibilityStateOf(t, f.database, "PUB")
			if state.Closing || state.ClosingSince != nil || state.Revision <= clock {
				t.Errorf("the restored state row holds %s, want not closing, closing_since null and revision above %d",
					state, clock)
			}
			answers := f.answersOf(t, f.handler, "PUB")
			wantStored(t, "after the plain SQL write", f.database, "PUB", answers)
			wantVisibility(t, "after the plain SQL write", answers, visibility)
			wantClosing(t, "after the plain SQL write", answers, false)
		})
	}
}

func restoreBeforeAWriteOfPublic(t *testing.T) {
	f := newPathFixture(t, "QQ")
	highest, snapshot := f.servedPublicThenRestored(t, "PRIV")
	target := "/api/v2/projects/PRIV/access/persons/" + accessFull
	if written, ok := visibilityAnswerOf(t, "step 4: PUT "+target+" as the owner", f.send(t, http.MethodPut, target, nil, accessOwner)); ok {
		wantVisibility(t, "step 4", []visibilityFieldsAnswer{written}, model.ProjectPrivate)
		wantAbove(t, "step 4", []visibilityFieldsAnswer{written}, highest, "the highest revision A answered for PRIV before the restore")
		highest = highestOf(highest, written)
	}

	restoreProjectRows(t, f.database, snapshot)
	highest = highestOf(highest, f.restoredAnswers(t, "step 5", f.handler, "PRIV", model.ProjectPrivate, highest)...)

	restoreProjectRows(t, f.database, snapshot)
	f.makePrivate(t, "QQ")
	highest = highestOf(highest, f.restoredAnswers(t, "step 6", f.handler, "PRIV", model.ProjectPrivate, highest)...)

	restoreProjectRows(t, f.database, snapshot)
	f.restoredAnswers(t, "step 7", f.startServerB(t, false), "PRIV", model.ProjectPrivate, highest)
}

func restoreBeforeAWriteOfPrivate(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "PUB")
	f.project(t, "QQ")

	answers := f.answersOf(t, f.handler, "PUB")
	wantVisibility(t, "step 1", answers, model.ProjectPublic)
	highest := highestOf(0, answers...)
	snapshot := snapshotProjectRows(t, f.database)

	f.makePrivate(t, "PUB")
	answers = f.answersOf(t, f.handler, "PUB")
	wantVisibility(t, "step 2", answers, model.ProjectPrivate)
	highest = highestOf(highest, answers...)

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
	wantAbove(t, "step 4", answers, highest, "the highest revision A answered for PUB before the restore")
	highest = highestOf(highest, answers...)

	restoreProjectRows(t, f.database, snapshot)
	f.makePrivate(t, "QQ")
	highest = highestOf(highest, f.restoredAnswers(t, "step 5", f.handler, "PUB", model.ProjectPublic, highest)...)

	restoreProjectRows(t, f.database, snapshot)
	f.restoredAnswers(t, "step 6", f.startServerB(t, false), "PUB", model.ProjectPublic, highest)
}

func restoreOfAClosingProject(t *testing.T) {
	f := newVisibilityFieldsFixture(t)
	f.project(t, "CLOSE")

	markClosing(t, f.database, "CLOSE")
	answers := f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "step 1", answers, true)
	highest := highestOf(0, answers...)
	snapshot := snapshotProjectRows(t, f.database)

	f.writePublic(t, "step 2: the owner's write of public on CLOSE", "CLOSE")
	answers = f.answersOf(t, f.handler, "CLOSE")
	wantClosing(t, "step 2", answers, false)
	highest = highestOf(highest, answers...)

	restoreProjectRows(t, f.database, snapshot)
	answers = f.restoredAnswers(t, "step 3", f.handler, "CLOSE", model.ProjectPublic, highest)
	wantClosing(t, "step 3", answers, true)
	highest = highestOf(highest, answers...)

	restoreProjectRows(t, f.database, snapshot)
	wantClosing(t, "step 4", f.restoredAnswers(t, "step 4", f.startServerB(t, false), "CLOSE", model.ProjectPublic, highest), true)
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
		f.served.readClosingGauges(context.Background())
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

	f.writePublic(t, "the owner's write of public on CLOSE", "CLOSE")
	if closing, age, ok := read("CLOSE written public"); ok && (closing != 1 || age >= 60) {
		t.Errorf("CLOSE written public: %s %v, %s %v; want 1, and below 60", count, closing, oldest, age)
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
		answersBefore := map[string]visibilityFieldsAnswer{}
		for _, answer := range f.answersOf(t, f.handler, "CLOSE") {
			answersBefore[answer.what] = answer
		}
		stateBefore := storetest.VisibilityStateOf(t, f.database, "CLOSE")
		changesBefore := f.accessRowsAndChanges(t, "CLOSE")
		floorBefore := f.served.revisions.Floor("CLOSE")
		step.act(step.name)
		if stateAfter := storetest.VisibilityStateOf(t, f.database, "CLOSE"); !stateAfter.Equal(stateBefore) {
			t.Errorf("%s: CLOSE's state row holds %s, want it as it was: %s", step.name, stateAfter, stateBefore)
		}
		if after := f.accessRowsAndChanges(t, "CLOSE"); after != changesBefore {
			t.Errorf("%s: CLOSE's list and access changes are %s, want %s", step.name, after, changesBefore)
		}
		if after := f.served.revisions.Floor("CLOSE"); after != floorBefore {
			t.Errorf("%s: CLOSE's served floor is %d, want %d", step.name, after, floorBefore)
		}
		for _, answer := range f.answersOf(t, f.handler, "CLOSE") {
			if was, ok := answersBefore[answer.what]; ok && (answer.Closing != was.Closing || answer.VisibilityRevision != was.VisibilityRevision) {
				t.Errorf("%s: %s answered closing %t, revision %d; before the step closing %t, revision %d", step.name, answer.what,
					answer.Closing, answer.VisibilityRevision, was.Closing, was.VisibilityRevision)
			}
		}
	}
}

func aFailedRaiseRefusesItsProjectAlone(t *testing.T) {
	f := newPathFixture(t, "AA")
	before, _ := f.servedPublicThenRestored(t, "PRIV")
	failedBefore := highestOf(0, f.answersOf(t, f.handler, "AA")...)

	setVisibilityRevision(t, f.database, "AA", math.MaxInt64)
	b, _ := f.startServerBWith(t, func(options *testServerOptions) {
		options.floorUnwaited = true
		options.deploymentVisibilityReadWait = true
	})
	membership := visibilityAnswerPathNamed(t, "membership")
	send := func(key string) (string, *httptest.ResponseRecorder) {
		request := membership.request(t, f, key)
		return "B's " + request.Method + " " + request.URL.String(), awaitResponse(t, startResultRequest(b, request))
	}

	failing, response := send("AA")
	wantAccess(t, "step 2: "+failing+", whose raise would pass the bigint ceiling", response, http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if retry := response.Header().Get("Retry-After"); retry != strconv.Itoa(startRaiseRetryAfter) {
		t.Errorf("step 2: %s answered Retry-After %q, want %d", failing, retry, startRaiseRetryAfter)
	}
	what, response := send("PRIV")
	if answer, ok := visibilityAnswerOf(t, "step 2: "+what+", while AA's raise fails", response); ok {
		answers := []visibilityFieldsAnswer{answer}
		wantVisibility(t, "step 2", answers, model.ProjectPrivate)
		wantAbove(t, "step 2", answers, before, "the highest revision A answered for PRIV before the restore")
	}

	setVisibilityRevision(t, f.database, "AA", 1)
	again := testwait.Until(t, "step 3: "+failing+", sent again as its Retry-After asks, once AA's revision can rise", func() (*httptest.ResponseRecorder, bool) {
		_, response := send("AA")
		return response, response.Code != http.StatusServiceUnavailable
	})
	if answer, ok := visibilityAnswerOf(t, "step 3: "+failing+", sent again once AA's revision can rise", again); ok {
		answers := []visibilityFieldsAnswer{answer}
		wantVisibility(t, "step 3", answers, model.ProjectPublic)
		wantAbove(t, "step 3", answers, failedBefore, "the highest revision A answered for AA before its raise failed")
	}
}

func aRaisedWriteAnswerReadsItsProjectAgain(t *testing.T) {
	f := newPathFixture(t, "PUB")
	closed := f.writeBehindAStateWrite(t, "step 1", "PUB",
		newDispatchRequest(t, http.MethodPut, "/api/v2/projects/PUB/access/persons/"+accessFull, nil, accessOwner),
		`update project_visibility_states set closing = true where project_key = $1`)
	wantClosing(t, "step 1", closed, true)
	published := f.writeBehindAStateWrite(t, "step 2", "PRIV",
		newDispatchRequest(t, http.MethodPut, "/api/v2/projects/PRIV/access", map[string]any{"owner": accessOwner}, accessOwner),
		`update projects set visibility = 'public' where key = $1`)
	wantVisibility(t, "step 2", published, model.ProjectPublic)
}

func aHeldReadAnswersTheSightAfterItsWait(t *testing.T) {
	const narrowed, group = "narrowed@example.com", "ab-readers"
	ctx := context.Background()
	f := newPathFixture(t, "AB")
	seedMember(t, f.database, f.deps, narrowed, "full", "")
	f.listWithNoAnswer(t, "PRIV", accessFull)
	f.listWithNoAnswer(t, "PRIV", narrowed)
	f.listWithNoAnswer(t, "AB", accessAdmin)
	f.listWithNoAnswer(t, "AB", accessFull)
	by := model.Actor{Kind: "user", ID: accessOwner}
	accessWrite(t, f.database, "list the group "+group+" on AB", func(tx pgx.Tx) error {
		if _, _, err := access.PutGroup(ctx, tx, f.deps.Events, group, accessOwner, []string{accessFull}, by); err != nil {
			return err
		}
		_, _, err := access.AddPrincipal(ctx, tx, f.deps.Events, "AB", access.PrincipalGroup, group, by)
		return err
	})
	reads := []struct {
		login, target, change string
		refused               bool
	}{
		{accessFull, "/api/v2/projects/PRIV/access", "taken off PRIV's list", true},
		{narrowed, "/api/v2/projects/PRIV/access", "narrowed to restricted", false},
		{accessAdmin, "/api/v2/projects/PRIV/access", "an administrator PRIV does not list, narrowed to restricted", true},
		{accessAdmin, "/api/v2/projects/AB/access", "an administrator AB lists beside another person and a group, narrowed to restricted", false},
	}
	requests := make([]*http.Request, len(reads))
	for i, read := range reads {
		requests[i] = newDispatchRequest(t, http.MethodGet, read.target, nil, read.login)
	}
	answers, release := f.holdReads(t, "step 1: the four reads", requests...)

	for _, change := range []struct{ what, statement, login string }{
		{"take " + accessFull + " off PRIV's list", `delete from project_access where project_key = 'PRIV' and principal_kind = 'person' and principal = $1`, accessFull},
		{"narrow " + narrowed + " to a restricted member", `update people set member_kind = 'restricted' where email = $1`, narrowed},
		{"narrow the administrator " + accessAdmin + " to a restricted member", `update people set member_kind = 'restricted' where email = $1`, accessAdmin},
	} {
		if tag, err := f.database.Pool.Exec(ctx, change.statement, change.login); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("step 2: %s: %d rows (%v), want one", change.what, tag.RowsAffected(), err)
		}
	}
	release()

	for i, read := range reads {
		what := "step 3: B's GET " + read.target + " as " + read.login + ", " + read.change + " while the read waited"
		response := awaitResponse(t, answers[i])
		if read.refused {
			wantAccess(t, what, response, http.StatusNotFound, apicode.ProjectNotFound)
			continue
		}
		if _, ok := visibilityAnswerOf(t, what, response); ok {
			record := decodeBody[model.ProjectAccess](t, response)
			if !slices.Equal(record.People, []string{read.login}) || len(record.Groups) != 0 {
				t.Errorf("%s: answered people %v and groups %v; want the limited record, people [%s] and no group",
					what, record.People, record.Groups, read.login)
			}
		}
	}
}

func aHeldWriteAnswersTheAuthorityAfterItsWait(t *testing.T) {
	const added = "added@example.com"
	ctx := context.Background()
	f := newPathFixture(t, "AA", "AB", "AC", "AD")
	accessWrite(t, f.database, "give AB to "+accessFull, func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(ctx, tx, f.deps.Events, "AB", accessFull, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	f.listWithNoAnswer(t, "AC", accessAdmin)
	minted := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the owner's token for AA", "projects": []string{"AA"}, "scopes": []string{model.ScopePerson, model.ScopeApprove}}, accessOwner)
	wantAccess(t, "step 1: the owner mints a token that lists AA alone", minted, http.StatusCreated, apicode.Code{})
	token := decodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	tokenWrite := httptest.NewRequest(http.MethodPut, "/api/v2/projects/AD/access/persons/"+added, nil)
	tokenWrite.Header.Set("Authorization", "Bearer "+token)
	before := f.accessRowsAndChanges(t, "AB", "AC", "AD")

	writes := []struct {
		what            string
		status          int
		code            apicode.Code
		request         *http.Request
		change, changed string
	}{
		{"AB's owner adds " + added + " to AB", http.StatusForbidden, apicode.ProjectOwnerRequired,
			newDispatchRequest(t, http.MethodPut, "/api/v2/projects/AB/access/persons/"+added, nil, accessFull),
			`update people set member_kind = 'restricted' where email = $1`, accessFull},
		{"the administrator adds " + added + " to AC, which lists them", http.StatusForbidden, apicode.ProjectOwnerRequired,
			newDispatchRequest(t, http.MethodPut, "/api/v2/projects/AC/access/persons/"+added, nil, accessAdmin),
			`update people set member_kind = 'restricted' where email = $1`, accessAdmin},
		{"the owner's token that lists AA alone adds " + added + " to the public AD", http.StatusNotFound, apicode.ProjectNotFound,
			tokenWrite,
			`update projects set visibility = 'private' where key = $1`, "AD"},
	}
	requests := make([]*http.Request, len(writes))
	for i, write := range writes {
		requests[i] = write.request
	}
	answers, release := f.holdWrites(t, "step 2: the three writes", requests...)

	for _, write := range writes {
		if tag, err := f.database.Pool.Exec(ctx, write.change, write.changed); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("step 3: %s for %s: %d rows (%v), want one", write.change, write.what, tag.RowsAffected(), err)
		}
	}
	release()

	for i, write := range writes {
		wantAccess(t, "step 4: "+write.what+", after "+write.change+" ("+write.changed+") while the write waited",
			awaitResponse(t, answers[i]), write.status, write.code)
	}
	if after := f.accessRowsAndChanges(t, "AB", "AC", "AD"); after != before {
		t.Errorf("step 4: AB, AC and AD's lists and access changes are %s, want %s as before the writes: each refused write changes nothing", after, before)
	}
}

func aNewProcessRaisesAProjectBeforeItsFirstRead(t *testing.T) {
	for _, path := range visibilityAnswerPaths {
		if path.write {
			continue
		}
		t.Run(path.name, func(t *testing.T) {
			f := newPathFixture(t, "AA")
			before, _ := f.servedPublicThenRestored(t, "PRIV")
			b, _ := f.serverBStuckOnAA(t, "step 2", before)
			times := &visibilityReadTimes{}
			request := path.request(t, f, "PRIV")
			request = request.WithContext(context.WithValue(request.Context(), visibilityReadTimesKey{}, times))
			sent := testwait.Now()
			if !f.wantRaisedAnswer(t, "step 2", b, request, before) {
				return
			}
			callerRead, readBy := times.seen()
			if callerRead.IsZero() || readBy.IsZero() {
				t.Fatalf("step 2: B read its caller by %v and read PRIV after its raise under the deadline %v; want both", callerRead, readBy)
			}
			if began := readBy.Add(-deploymentRaiseWait); began.Before(sent) || !began.Before(callerRead) {
				t.Errorf("step 2: the %s window of B's first read of PRIV began %s after the request was sent, and the read of its caller ended %s after; "+
					"want the window to begin once the request is sent and before that read ends", deploymentRaiseWait, began.Sub(sent), callerRead.Sub(sent))
			}
		})
	}
}

func aHeldProjectHoldsUpNoOtherProject(t *testing.T) {
	f := newPathFixture(t, "AA")
	before, snapshot := f.servedPublicThenRestored(t, "PRIV")
	f.writePublic(t, "step 1: the owner's write of public on AA", "AA")
	heldBefore := highestOf(0, f.answersOf(t, f.handler, "AA")...)
	restoreProjectRows(t, f.database, snapshot)

	b, hold := f.serverBStuckOnAA(t, "step 2", before)
	write, read := visibilityAnswerPathNamed(t, "write"), visibilityAnswerPathNamed(t, "access")
	f.wantRaisedAnswer(t, "step 2", b, write.request(t, f, "PRIV"), before)
	f.wantRaisedAnswer(t, "step 2", b, read.request(t, f, "PRIV"), before)
	rows := f.accessRowsAndChanges(t, "PRIV")

	watched := &watchedWrite{}
	heldWrite := write.request(t, f, "AA")
	heldWrite = heldWrite.WithContext(context.WithValue(heldWrite.Context(), watchedWriteKey{}, watched))
	writeName := "B's " + heldWrite.Method + " " + heldWrite.URL.String()
	written := startResultRequest(b, heldWrite)
	backend := awaitQueuedWrite(t, hold, "step 2: "+writeName, watched, written)

	heldRead := read.request(t, f, "AA")
	readName := "B's " + heldRead.Method + " " + heldRead.URL.String()
	sent := testwait.Now()
	f.wantRefusedPastTheWait(t, startResultRequest(b, heldRead), sent, deploymentRaiseWait, readName, "the test holds AA's owner lock", rows)
	if early, ended := storetest.WaitForQueuedBehind(t, hold.Tx, backend, written); ended {
		t.Fatalf("step 2: %s answered %d (%.400s) while the test holds AA's owner lock, want it to outwait the refused read of AA",
			writeName, early.Code, early.Body.String())
	}

	hold.Release()
	if answer, ok := visibilityAnswerOf(t, "step 3: "+writeName+", once AA's owner lock is free", awaitResponse(t, written)); ok {
		answers := []visibilityFieldsAnswer{answer}
		wantVisibility(t, "step 3", answers, model.ProjectPublic)
		wantAbove(t, "step 3", answers, heldBefore, "the highest revision A answered for AA before the restore")
	}
}

func (f visibilityFieldsFixture) accessRowsAndChanges(t *testing.T, keys ...string) string {
	t.Helper()
	var rows, changes string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select
			coalesce((select string_agg(project_key || ':' || principal_kind || ':' || principal, ',' order by project_key, principal_kind, principal)
				from project_access where project_key = any($1)), ''),
			coalesce((select string_agg(id::text, ',' order by id) from events
				where type = 'project.access_changed' and project_key = any($1)), '')
	`, keys).Scan(&rows, &changes); err != nil {
		t.Fatalf("read the lists and access changes of %v: %v", keys, err)
	}
	return "lists [" + rows + "], changes [" + changes + "]"
}

type heldProjects map[string]*lockstep.Hold

func (h heldProjects) release() {
	for _, hold := range h {
		hold.Release()
	}
}

func (f visibilityFieldsFixture) holdProjects(t *testing.T, keys ...string) heldProjects {
	t.Helper()
	holds := heldProjects{}
	for _, key := range keys {
		if holds[key] == nil {
			holds[key] = lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: key + "'s owner lock"}, store.ProjectOwner(key))
		}
	}
	return holds
}

func projectNamedBy(request *http.Request) string {
	return strings.Split(request.URL.Path, "/")[4]
}

func projectsNamedBy(requests []*http.Request) []string {
	keys := make([]string, len(requests))
	for i, request := range requests {
		keys[i] = projectNamedBy(request)
	}
	return keys
}

func (f visibilityFieldsFixture) heldServerB(t *testing.T, what string, keys []string, set func(*testServerOptions)) (http.Handler, heldProjects) {
	t.Helper()
	holds := f.holdProjects(t, keys...)
	b, _ := f.startServerBWith(t, func(options *testServerOptions) {
		options.floorUnwaited = true
		options.lifetime = context.WithValue(t.Context(), startRaiseKey{}, true)
		set(options)
	})
	testcleanup.Add(t, holds.release)
	if _, ok, _ := storetest.AwaitOwnerLockWaiter(t, f.database, what+": B's start raise", (<-chan struct{})(nil)); ok {
		t.Fatalf("%s: B's start raise ended without waiting on an owner lock of %v, which the test holds", what, keys)
	}
	return b, holds
}

func (f visibilityFieldsFixture) serverBStuckOnAA(t *testing.T, step string, before int64) (http.Handler, *lockstep.Hold) {
	t.Helper()
	b, holds := f.heldServerB(t, step, []string{"AA"}, func(options *testServerOptions) {
		options.deploymentVisibilityReadWait = true
		options.tracer = multitracer.New(unboundedStartRaise{}, visibilityReadTrace{})
		options.oidc = visibilityReadTokens{options.oidc}
	})
	if held := storetest.VisibilityStateOf(t, f.database, "PRIV").Revision; held >= before {
		t.Fatalf("%s: PRIV's row holds revision %d while B's start raise waits on AA's owner lock, want the restored one, below %d: "+
			"a start raise that reached PRIV first would hide a missing raise at B's first answer", step, held, before)
	}
	return b, holds["AA"]
}

func (f visibilityFieldsFixture) wantRaisedAnswer(t *testing.T, step string, b http.Handler, request *http.Request, before int64) bool {
	t.Helper()
	what := step + ": B's " + request.Method + " " + request.URL.String() + ", while its start raise waits on AA's owner lock"
	answer, ok := visibilityAnswerOf(t, what, awaitResponse(t, startResultRequest(b, request)))
	if !ok {
		return false
	}
	answers := []visibilityFieldsAnswer{answer}
	wantVisibility(t, step, answers, model.ProjectPrivate)
	wantAbove(t, step, answers, before, "the highest revision A answered for PRIV before the restore")
	wantStored(t, step, f.database, "PRIV", answers)
	return true
}

func (f visibilityFieldsFixture) holdWrites(t *testing.T, what string, requests ...*http.Request) ([]<-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	b, _ := f.startServerBWith(t, func(options *testServerOptions) { options.tracer = connectionWatch{} })
	holds := f.holdProjects(t, projectsNamedBy(requests)...)
	answers := make([]<-chan *httptest.ResponseRecorder, len(requests))
	for i, request := range requests {
		watched := &watchedWrite{}
		answers[i] = startResultRequest(b, request.WithContext(context.WithValue(request.Context(), watchedWriteKey{}, watched)))
		awaitQueuedWrite(t, holds[projectNamedBy(request)], what+": B's "+request.Method+" "+request.URL.String(), watched, answers[i])
	}
	return answers, holds.release
}

func awaitQueuedWrite(t *testing.T, hold *lockstep.Hold, what string, watched *watchedWrite, answered <-chan *httptest.ResponseRecorder) uint32 {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, "its transaction to wait on "+hold.Name+", as any access write does", what, answered, func() (uint32, bool) {
		for _, statement := range watched.all() {
			if statement.sql != "begin" {
				continue
			}
			queued, err := storetest.QueuedBehind(context.Background(), hold.Tx, statement.pid)
			if err != nil {
				t.Fatalf("%s: read what its transaction waits on: %v", what, err)
			}
			if queued {
				return statement.pid, true
			}
		}
		return 0, false
	})
}

func (f visibilityFieldsFixture) holdReads(t *testing.T, what string, requests ...*http.Request) ([]<-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	b, holds := f.heldServerB(t, what, projectsNamedBy(requests), func(options *testServerOptions) {
		options.tracer = multitracer.New(unboundedStartRaise{}, heldCallerReads{})
	})
	resolved := make([]*atomic.Bool, len(requests))
	answers := make([]<-chan *httptest.ResponseRecorder, len(requests))
	for i, request := range requests {
		resolved[i] = &atomic.Bool{}
		answers[i] = startResultRequest(b, request.WithContext(context.WithValue(request.Context(), heldCallerKey{}, resolved[i])))
	}
	for i, request := range requests {
		hold := holds[projectNamedBy(request)]
		read := what + ": B's " + request.Method + " " + request.URL.String()
		testwait.UntilBeforeAnswer(t, "its caller to resolve at authentication and its project's raise to wait on "+hold.Name, read, answers[i], func() (int, bool) {
			raises, err := storetest.LockWaiters(context.Background(), hold.Tx)
			if err != nil {
				t.Fatalf("%s: count the raises that wait on %s: %v", read, hold.Name, err)
			}
			return raises, resolved[i].Load() && raises > 0
		})
	}
	return answers, holds.release
}

type heldCallerKey struct{}

type heldCallerReadKey struct{}

type heldCallerReads struct{}

func (heldCallerReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if resolved, ok := ctx.Value(heldCallerKey{}).(*atomic.Bool); ok && isViewerResolve(data.SQL) {
		return context.WithValue(ctx, heldCallerReadKey{}, resolved)
	}
	return ctx
}

func (heldCallerReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if resolved, ok := ctx.Value(heldCallerReadKey{}).(*atomic.Bool); ok && data.Err == nil {
		resolved.Store(true)
	}
}

type startRaiseKey struct{}

type startRaiseBoundKey struct{}

type unboundedStartRaise struct{ connectionWatch }

func (u unboundedStartRaise) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = u.connectionWatch.TraceQueryStart(ctx, conn, data)
	if ctx.Value(startRaiseKey{}) != nil && strings.Contains(data.SQL, "lock_timeout") {
		return context.WithValue(ctx, startRaiseBoundKey{}, true)
	}
	return ctx
}

func (unboundedStartRaise) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(startRaiseBoundKey{}) != nil && data.Err == nil {
		_ = conn.PgConn().Exec(ctx, `set local lock_timeout = 0`).Close()
	}
}

func (f visibilityFieldsFixture) writeBehindAStateWrite(t *testing.T, step, key string, write *http.Request, change string) []visibilityFieldsAnswer {
	t.Helper()
	ctx := context.Background()
	hold := lockstep.HoldRow(t, f.database, &lockstep.Hold{Name: key + "'s state row"},
		`select 1 from project_visibility_states where project_key = $1 for update`, key)
	floor := f.floorAboveTheClock(t, f.served, key)
	what := write.Method + " " + write.URL.Path + " as the owner"
	answered := startResultRequest(f.handler, write)
	storetest.WaitForLockWaiters(t, hold.Tx, 1)
	if _, err := hold.Tx.Exec(ctx, change, key); err != nil {
		t.Fatalf("%s: the test's write while %s waits on %s's state row (%s): %v", step, what, key, change, err)
	}
	if err := hold.Tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit the test's write: %v", step, err)
	}
	answer, ok := visibilityAnswerOf(t, what+", raised past A's floor behind the test's "+change, awaitResponse(t, answered))
	if !ok {
		return nil
	}
	answers := []visibilityFieldsAnswer{answer}
	wantAbove(t, step, answers, floor, "the floor A holds for "+key+", a minute past the database clock and so above the revision the test's write took")
	wantStored(t, step, f.database, key, answers)
	return answers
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
	handler, _ := f.startServerBWith(t, func(options *testServerOptions) { options.floorUnwaited = floorUnwaited })
	return handler
}

func (f visibilityFieldsFixture) startServerBWith(t *testing.T, set func(*testServerOptions)) (http.Handler, *server) {
	t.Helper()
	options := visibilityFieldsOptions(t, f.issuer, metrics.New())
	options.store = f.database
	set(&options)
	handler, _, _, served := newRegisteredTestServer(t, options)
	return handler, served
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

func (f visibilityFieldsFixture) writePublic(t *testing.T, step, key string) {
	t.Helper()
	wantAccess(t, step, f.send(t, http.MethodPut, "/api/v2/projects/"+key+"/access",
		map[string]any{"visibility": model.ProjectPublic}, accessOwner), http.StatusOK, apicode.Code{})
}

func (f visibilityFieldsFixture) servedPublicThenRestored(t *testing.T, key string) (int64, projectRowsSnapshot) {
	t.Helper()
	answers := f.answersOf(t, f.handler, key)
	wantVisibility(t, "step 1: A's answers before the write", answers, model.ProjectPrivate)
	highest := highestOf(0, answers...)
	snapshot := snapshotProjectRows(t, f.database)
	f.writePublic(t, "step 1: the owner's write of public on "+key, key)
	answers = f.answersOf(t, f.handler, key)
	wantVisibility(t, "step 1: A's answers after the write", answers, model.ProjectPublic)
	highest = highestOf(highest, answers...)
	restoreProjectRows(t, f.database, snapshot)
	return highest, snapshot
}

func (f visibilityFieldsFixture) restoredAnswers(t *testing.T, step string, handler http.Handler, key, visibility string, highest int64) []visibilityFieldsAnswer {
	t.Helper()
	answers := f.answersOf(t, handler, key)
	wantVisibility(t, step, answers, visibility)
	wantAbove(t, step, answers, highest, "the highest revision A answered for "+key+" before the restore")
	return answers
}

type visibilityFieldsAnswer struct {
	what       string
	membership bool

	Visibility         string `json:"visibility"`
	Closing            bool   `json:"closing"`
	VisibilityRevision int64  `json:"visibility_revision"`
}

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
	for _, name := range []string{"visibility", "visibility_revision"} {
		if raw, held := fields[name]; !held || string(raw) == "null" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%s: the answer holds no %s: %.400s", what, strings.Join(missing, " and no "), response.Body.String())
		return visibilityFieldsAnswer{}, false
	}
	answer := visibilityFieldsAnswer{what: what}
	closing, sent := fields["closing"]
	if !sent {
		closing = json.RawMessage("false")
	}
	if err := errors.Join(json.Unmarshal(fields["visibility"], &answer.Visibility), json.Unmarshal(closing, &answer.Closing),
		json.Unmarshal(fields["visibility_revision"], &answer.VisibilityRevision)); err != nil {
		t.Errorf("%s: decode the fields of %.400s: %v", what, response.Body.String(), err)
		return visibilityFieldsAnswer{}, false
	}
	return answer, true
}

func highestOf(highest int64, answers ...visibilityFieldsAnswer) int64 {
	for _, answer := range answers {
		highest = max(highest, answer.VisibilityRevision)
	}
	return highest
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
	state := storetest.VisibilityStateOf(t, database, key)
	for _, answer := range answers {
		if answer.Closing != state.Closing || answer.VisibilityRevision != state.Revision {
			t.Errorf("%s: %s answered closing %t, revision %d; %s's state row holds %s", step, answer.what,
				answer.Closing, answer.VisibilityRevision, key, state)
		}
	}
}

func (f visibilityFieldsFixture) dropStateRow(t *testing.T, key string) {
	t.Helper()
	ctx := context.Background()
	var deleted int64
	err := pgx.BeginFunc(ctx, f.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from project_visibility_states where project_key = $1`, key)
		deleted = tag.RowsAffected()
		return err
	})
	if err != nil || deleted != 1 {
		t.Fatalf("delete %s's state row: %d rows (%v), want one", key, deleted, err)
	}
}

func markClosing(t *testing.T, database *store.Store, key string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `update project_visibility_states set closing = true where project_key = $1`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("mark %s closing: %d rows (%v), want its one state row", key, tag.RowsAffected(), err)
	}
}

type projectRowsSnapshot []projectRowSnapshot

type projectRowSnapshot struct {
	key        string
	visibility string
	state      storetest.VisibilityState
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
		if err := rows.Scan(&row.key, &row.visibility, &stated, &row.state.Closing, &row.state.ClosingSince, &row.state.Revision); err != nil {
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
		`, row.key, row.state.Closing, row.state.ClosingSince, row.state.Revision); err != nil {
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
