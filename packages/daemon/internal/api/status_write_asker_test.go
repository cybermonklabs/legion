package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// askerRows is each asker own_write_askers holds of issue, by its reading, as its reading, status,
// requester and person (a row's text).
func askerRows(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person)::text`)
}

// askerRowsWhole is askerRows with each row's operation, the key its write is sent under.
func askerRowsWhole(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person, operation)::text`)
}

func askerRowsOf(t *testing.T, h *harness, issue, selected string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select `+selected+` from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	return held
}

// standingAsker records asker as its writer records it before its write (setDispatchStatus, or the
// outbox's ownWrite for the daemon's own write), as a write that has not settled left it.
func standingAsker(t *testing.T, h *harness, asker record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker)
		if err == nil && !recorded {
			err = fmt.Errorf("an asker of %s already stands at sequence %d", asker.Issue, asker.ReadingSeq)
		}
		return err
	}); err != nil {
		t.Fatalf("record the asker of another route's write: %v", err)
	}
}

// applyEcho applies echo, the Dispatch event of a status write, as the Dispatch consumer delivers
// it once the route has answered, through the same fact path, and answers the issue fact the
// handlers were given in its place.
func applyEcho(t *testing.T, h *harness, id string, echo intake.DispatchIssue) intake.DispatchIssue {
	t.Helper()
	seen := &factRecorder{}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", id, echo, seen); err != nil {
		t.Fatalf("apply the echo %s of %s: %v", id, echo.Key, err)
	}
	facts := seen.recorded()
	if len(facts) != 1 {
		t.Fatalf("the handlers saw %d facts for the echo %s, want one", len(facts), id)
	}
	return facts[0].(intake.DispatchIssue)
}

// setStatusOfChild is set_status of statusChild to status at sequence under grant.
func setStatusOfChild(h *harness, grant, status string, sequence int64) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
		"grantId": grant, "issue": statusChild, "status": status, "expectedSequence": sequence,
	}, nil)
}

// Each route that writes an issue's status for its caller records who asked in own_write_askers
// before its write goes to Dispatch, at the reading the write is fenced on: the controller for a
// controller session's grant, a person named operator for the operator's grant, and an architect
// for release_children and rerun_child. The fact the route applies once the write landed, at the
// write's sequence, is the issue's first fact past that reading, and takes the row.
func TestARoutesOwnStatusWriteRecordsWhoAskedBeforeItsWrite(t *testing.T) {
	asked := map[string]string{
		"set_status under a controller session's grant": `controller,""`,
		"set_status under the operator's grant":         "person,operator",
		"release_children":                              `architect,""`,
		"rerun_child":                                   `architect,""`,
	}
	for _, row := range statusRoutes {
		t.Run(row.name, func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			during := map[string][]string{}
			statuses.before = map[string]func(){}
			for _, key := range []string{statusChild, firstReleased} {
				statuses.before[key] = func() { during[key] = askerRows(t, h, key) }
			}
			call := row.call(t, h, handlers, statuses)
			if call.answer.Code != http.StatusOK {
				t.Fatalf("%s = %d %s, want 200", call.route, call.answer.Code, call.answer.Body)
			}
			if want := []string{fmt.Sprintf("(%d,%s,%s)", call.sequence, call.status, asked[row.name])}; !slices.Equal(during[call.issue], want) {
				t.Fatalf("the askers of %s while its write went to Dispatch = %q, want %q: the route records who asked before it writes",
					call.issue, during[call.issue], want)
			}
			if left := askerRows(t, h, call.issue); len(left) != 0 {
				t.Fatalf("the askers of %s after the route answered = %q, want none: the route's own fact took the row", call.issue, left)
			}
		})
	}
}

// A status write Dispatch refuses deletes the asker its route recorded before it: ISSUE_CHANGED,
// for a person's move between the caller's reading and the write, and any other refusal. The route
// answers as it did before it recorded anything, and no event of the write comes, so the issue's
// next fact past the reading, a todo the daemon's own session wrote, takes no asker from the
// refused write: it asks as a person that names nobody (workflow.RequestOf).
func TestARefusedOwnStatusWriteLeavesNoAsker(t *testing.T) {
	reading := dispatch.Issue{Key: statusChild, LastSeq: 4}
	for _, tc := range []struct {
		name   string
		refuse func(statuses *statusRecorder)
		status int
		code   string
		cause  string
	}{
		{name: "ISSUE_CHANGED", refuse: func(statuses *statusRecorder) { statuses.moved(statusChild, "backlog") },
			status: http.StatusConflict, code: "ISSUE_CHANGED", cause: setStatusRoute.changed(reading)},
		{name: "NOT_FOUND", refuse: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
		}, status: http.StatusBadGateway, code: "NOT_FOUND", cause: "Dispatch refused the status write of " + statusChild + " to todo: issue not found"},
	} {
		t.Run("Dispatch refuses the write "+tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			grant := h.controllerSession()
			var during []string
			statuses.before = map[string]func(){statusChild: func() {
				during = askerRows(t, h, statusChild)
				tc.refuse(statuses)
			}}
			if cause := refused(t, setStatusOfChild(h, grant, "todo", 4), tc.status, tc.code); cause != tc.cause {
				t.Fatalf("the refused write's answer says %q, want %q", cause, tc.cause)
			}
			if want := []string{`(4,todo,controller,"")`}; !slices.Equal(during, want) {
				t.Fatalf("the askers of %s while its write went to Dispatch = %q, want %q", statusChild, during, want)
			}
			if left := askerRows(t, h, statusChild); len(left) != 0 {
				t.Fatalf("the askers of %s after Dispatch refused the write = %q, want none", statusChild, left)
			}
			todo := applyEcho(t, h, "todo-after-refusal", statusEcho(6, "todo"))
			request := workflow.RequestOf(todo)
			if todo.Requester != "" || todo.PersonActor != "" || request.Requester != record.RequesterPerson || request.Person != "" {
				t.Fatalf("the todo past the reading reached the handlers as %+v, its request %+v; want no asker of its own, a person's request that names nobody",
					todo, request)
			}
		})
	}
}

func TestSetStatusAnswersAChecksRefusalWith409(t *testing.T) {
	const message = "Check c-tests has not passed."
	h, _, statuses := statusHarness(t)
	statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHECKS_NOT_PASSING", Message: message}

	// The route only accepts todo, backlog and icebox. Exercise its shared writer
	// directly to pin the answer for a refused done without widening that allowlist.
	s := &server{pool: h.store.Pool(), records: record.NewStore(), dispatch: statuses,
		log: slog.New(slog.NewTextHandler(h.serverLog, nil))}
	answer := httptest.NewRecorder()
	reading := dispatch.Issue{Key: statusChild, LastSeq: 4}
	if _, ok := s.setDispatchStatus(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/issues/status", nil),
		setStatusRoute, callerOf(credential.Grant{Controller: true, Session: controllerSession}), reading, "done", claim.RoleController, ""); ok {
		t.Fatal("the shared writer reported that the close landed")
	}
	refusedSaying(t, answer, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING",
		"Dispatch refused the status write of "+statusChild+" to done: "+message)
	if left := askerRows(t, h, statusChild); len(left) != 0 {
		t.Fatalf("the askers of %s after Dispatch refused the close = %q, want none", statusChild, left)
	}
}

// A route at a reading where another write's row stands reads that row, and never writes over it,
// whatever its age: that write may have landed with its answer lost, and its event may still be on
// its way. The route answers 409 ISSUE_CHANGED, leaves its one line in the log, sends no status
// request and leaves the standing row as it was, for another asker of the same status as for
// another status. Its fence message is not a status request: it ends the finished writer's chance
// to land later. The standing write's event, delivered late, still takes its own asker. The
// daemon's own write, which no caller asked for, holds its reading the same way, and its event
// takes no asker.
func TestAnAskerStandingAtTheReadingHoldsASecondRoutesWrite(t *testing.T) {
	standing := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "icebox", Requester: claim.RoleArchitect,
		Operation: "legion:rerun_child:" + statusChild + ":standing"}

	t.Run("another write's asker at the reading refuses the write", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		grant := h.controllerSession()
		standingAsker(t, h, standing)
		before := askerRowsWhole(t, h, statusChild)
		refused(t, setStatusOfChild(h, grant, "backlog", 4), http.StatusConflict, "ISSUE_CHANGED")
		if len(statuses.writes) != 0 || len(statuses.statusKeys) != 0 {
			t.Fatalf("Dispatch was sent %v and took the writes %+v, want no status request", statuses.statusKeys, statuses.writes)
		}
		if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
			t.Fatalf("the askers of %s after the refused write = %q, want the standing one as it was, %q", statusChild, after, before)
		}
		if line := oneStatusLine(t, h, statusNotWrittenLine); line["code"] != "ISSUE_CHANGED" || line["route"] != "set_status" || line["sequence"] != "4" {
			t.Fatalf("the line of the refused write = %v, want set_status's ISSUE_CHANGED at sequence 4", line)
		}
		if want := []string{"PostMessage " + statusChild}; !slices.Equal(statuses.taken, want) {
			t.Fatalf("Dispatch's other writes = %q, want only the standing write's fence message, %q", statuses.taken, want)
		}
	})

	t.Run("an asker is never written over, and its write's late event keeps it", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		standingAsker(t, h, standing)
		before := askerRowsWhole(t, h, statusChild)
		refused(t, setStatusOfChild(h, h.controllerSession(), "backlog", 4), http.StatusConflict, "ISSUE_CHANGED")
		refused(t, setStatusOfChild(h, controllerGrant(t, h).GrantID, "icebox", 4), http.StatusConflict, "ISSUE_CHANGED")
		if len(statuses.writes) != 0 || len(statuses.statusKeys) != 0 {
			t.Fatalf("Dispatch was sent %v and took %+v, want nothing: no write may land over a standing one's asker", statuses.statusKeys, statuses.writes)
		}
		if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
			t.Fatalf("the askers of %s after the two refused writes = %q, want the standing one as it was, %q", statusChild, after, before)
		}
		echo := applyEcho(t, h, "standing-echo", statusEcho(5, "icebox"))
		if echo.Requester != claim.RoleArchitect || echo.PersonActor != "" || echo.StatusMoveSeq != echo.Seq {
			t.Fatalf("the standing write's late event reached the handlers as %+v, want the architect's request and its move", echo)
		}
		if left := askerRows(t, h, statusChild); len(left) != 0 {
			t.Fatalf("the askers of %s after the event = %q, want none", statusChild, left)
		}
	})

	t.Run("the daemon's own write holds its reading, and its event takes no asker", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		standingAsker(t, h, record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "backlog", Operation: "legion:outbox:9"})
		refused(t, setStatusOfChild(h, h.controllerSession(), "backlog", 4), http.StatusConflict, "ISSUE_CHANGED")
		if len(statuses.writes) != 0 || len(statuses.statusKeys) != 0 {
			t.Fatalf("Dispatch was sent %v and took %+v, want nothing", statuses.statusKeys, statuses.writes)
		}
		if echo := applyEcho(t, h, "outbox-echo", statusEcho(5, "backlog")); echo.Requester != "" || echo.StatusMoveSeq != 0 {
			t.Fatalf("the daemon's own write's event reached the handlers as %+v, want no asker", echo)
		}
		if left := askerRows(t, h, statusChild); len(left) != 0 {
			t.Fatalf("the askers of %s after the event = %q, want none", statusChild, left)
		}
	})
}

// A write whose answer was lost after Dispatch took it keeps its asker. The route answers 502
// DISPATCH_FAILED and keeps the row: a lost answer proves nothing of the write. A second request
// at the same, now stale, reading — another asker's, and the same asker's — reads Dispatch past
// that reading, is refused 409 ISSUE_CHANGED with no write and touches nothing of the row. The
// write's event, delivered late, takes the controller's request and its move.
func TestADelayedEchoAfterALostAnswerKeepsItsAsker(t *testing.T) {
	h, _, statuses := statusHarness(t)
	controller := h.controllerSession()
	statuses.lostStatusAnswer = errors.New("read the answer of PATCH /api/v1/issues/" + statusChild + ": unexpected EOF")
	refused(t, setStatusOfChild(h, controller, "todo", 4), http.StatusBadGateway, "DISPATCH_FAILED")
	if want := []statusWrite{{issue: statusChild, status: "todo", seq: 4}}; !slices.Equal(statuses.writes, want) {
		t.Fatalf("Dispatch took the writes %+v, want the one todo at sequence 4 whose answer was lost", statuses.writes)
	}
	before := askerRowsWhole(t, h, statusChild)
	if got := askerRows(t, h, statusChild); !slices.Equal(got, []string{`(4,todo,controller,"")`}) {
		t.Fatalf("the askers of %s after the lost answer = %q, want the controller's kept", statusChild, got)
	}
	statuses.lostStatusAnswer = nil
	refused(t, setStatusOfChild(h, controllerGrant(t, h).GrantID, "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	refused(t, setStatusOfChild(h, controller, "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	if len(statuses.writes) != 1 {
		t.Fatalf("Dispatch took the writes %+v, want only the first", statuses.writes)
	}
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
		t.Fatalf("the askers of %s after the stale requests = %q, want the controller's as it stood, %q", statusChild, after, before)
	}
	echo := applyEcho(t, h, "late-echo", statusEcho(5, "todo"))
	if echo.Requester != claim.RoleController || echo.PersonActor != "" || echo.StatusMoveSeq != echo.Seq {
		t.Fatalf("the late event reached the handlers as %+v, want the controller's request and its move", echo)
	}
	if left := askerRows(t, h, statusChild); len(left) != 0 {
		t.Fatalf("the askers of %s after the event = %q, want none", statusChild, left)
	}
}

// A write Dispatch did not settle — a 5xx, then a refused connection — keeps its row and its
// asker, and the same asker asking again for the same status at the same reading sends the write
// again under the row's own key, the same request, which Dispatch then runs and the route's own
// fact takes. Meanwhile another asker of the same status at that reading is refused 409
// ISSUE_CHANGED, and no status request of its own reaches Dispatch. Its fence of the held write is
// tried in the same outage and fails, so the reading stays where the same-key retries find it and
// the held row stands; a fence that landed would move the reading and refuse those retries.
func TestAnUnsettledWriteIsSentAgainUnderItsOwnKey(t *testing.T) {
	remote := &retryingWriteFence{}
	h, _, statuses := statusHarnessOver(t, func(fake *statusRecorder) dispatch.Client {
		remote.Client = fake
		return remote
	})
	controller := h.controllerSession()
	statuses.err = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	remote.err = statuses.err
	refused(t, setStatusOfChild(h, controller, "todo", 4), http.StatusBadGateway, "UNAVAILABLE")
	if len(statuses.statusKeys) != 1 || len(statuses.writes) != 0 {
		t.Fatalf("Dispatch was sent %v and took %+v, want one request and no write", statuses.statusKeys, statuses.writes)
	}
	key := statuses.statusKeys[0]
	held := askerRowsWhole(t, h, statusChild)
	if want := []string{fmt.Sprintf(`(4,todo,controller,"",%s)`, key)}; !slices.Equal(held, want) {
		t.Fatalf("the askers of %s after the 5xx = %q, want the controller's under its key, %q", statusChild, held, want)
	}

	refused(t, setStatusOfChild(h, controllerGrant(t, h).GrantID, "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	if len(statuses.statusKeys) != 1 {
		t.Fatalf("Dispatch was sent %v, want nothing of the competing request", statuses.statusKeys)
	}
	fence := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "todo", Requester: claim.RoleController, Operation: key}.Fence()
	if want := []string{fence}; !slices.Equal(remote.fences, want) || len(statuses.taken) != 0 {
		t.Fatalf("the competing request tried the fences %q and Dispatch took %q, want the held write's fence tried once and failed, %q",
			remote.fences, statuses.taken, want)
	}
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, held) {
		t.Fatalf("the askers of %s after the competing request's failed fence = %q, want %q", statusChild, after, held)
	}
	statuses.err = errors.New("dial tcp 127.0.0.1:8080: connect: connection refused")
	remote.err = statuses.err
	refused(t, setStatusOfChild(h, controller, "todo", 4), http.StatusBadGateway, "DISPATCH_FAILED")
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, held) {
		t.Fatalf("the askers of %s after the competing request and the refused connection = %q, want %q", statusChild, after, held)
	}
	statuses.err, remote.err = nil, nil
	if answer := setStatusOfChild(h, controller, "todo", 4); answer.Code != http.StatusOK {
		t.Fatalf("set_status asked again = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{key, key, key}; !slices.Equal(statuses.statusKeys, want) {
		t.Fatalf("Dispatch was sent the keys %v, want the first write's key each time, %v", statuses.statusKeys, want)
	}
	if want := []statusWrite{{issue: statusChild, status: "todo", seq: 4}}; !slices.Equal(statuses.writes, want) {
		t.Fatalf("Dispatch took the writes %+v, want the one todo at sequence 4", statuses.writes)
	}
	if left := askerRows(t, h, statusChild); len(left) != 0 {
		t.Fatalf("the askers of %s after the write landed = %q, want none: the route's own fact took the row", statusChild, left)
	}
	if len(remote.fences) != 1 || len(statuses.taken) != 0 {
		t.Fatalf("the fences tried = %q and Dispatch took %q, want only the competing request's failed fence: the same write's retries post none",
			remote.fences, statuses.taken)
	}
}

// Two set_status calls of one write at one reading are one write, however their rows meet in
// PostgreSQL: the second call takes the first's row (record.OwnWriteAsker.SameWrite), sends the
// write under the first's key and answers 200, where the first's row committed before the second
// call began and where it committed while the second call's insert waited on it
// (record.Store.RecordOwnWriteAsker). An insert that waits on another transaction's row yields to it
// once that row commits, after the statement's own read of the reading began, so a store that
// answers what that one statement read answers no row, and the route refuses the second call 409
// ISSUE_CHANGED and sends nothing.
func TestASameWriteWhoseRowCommitsWhileTheRoutesInsertWaitsIsSentUnderItsKey(t *testing.T) {
	for _, tc := range []struct {
		name  string
		waits bool
	}{
		{"the first call's row committed before the second call", false},
		{"the first call's row committed while the second call's insert waits on it", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			controller := h.controllerSession()
			first := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "todo", Requester: claim.RoleController,
				Operation: "legion:set_status:" + statusChild + ":first"}
			ctx := testwait.Context(t)
			tx, err := h.store.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin the first call's record of its row: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var holder int32
			if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&holder); err != nil {
				t.Fatalf("read the first call's backend: %v", err)
			}
			if _, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, first); err != nil || !recorded {
				t.Fatalf("record the first call's row = %t, %v; want it recorded", recorded, err)
			}
			commit := func() {
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the first call's row: %v", err)
				}
			}
			if !tc.waits {
				commit()
			}
			// The call runs the route alone (requestUnsettled): the harness's work after a request
			// may stop the test, which in this goroutine would end it with no answer sent.
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- h.requestUnsettled(http.MethodPost, "/legion/v1/issues/status", map[string]any{
					"grantId": controller, "issue": statusChild, "status": "todo", "expectedSequence": 4,
				}, nil)
			}()
			if tc.waits {
				testwait.Eventually(t, "the second call's insert to wait on the first call's uncommitted row", func() bool {
					var waiting bool
					err := h.store.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
						holder).Scan(&waiting)
					return err == nil && waiting
				})
				commit()
			}
			if answer := testwait.Receive(t, "the second call's answer", answered); answer.Code != http.StatusOK {
				t.Fatalf("the second set_status = %d %s, want 200: the row at its reading is the first call's, of the same write", answer.Code, answer.Body)
			}
			if want := []string{first.Operation}; !slices.Equal(statuses.statusKeys, want) {
				t.Fatalf("Dispatch was sent the keys %v, want the first call's key alone, %v", statuses.statusKeys, want)
			}
			if want := []statusWrite{{issue: statusChild, status: "todo", seq: 4}}; !slices.Equal(statuses.writes, want) {
				t.Fatalf("Dispatch took the writes %+v, want the one todo at sequence 4", statuses.writes)
			}
			if left := askerRows(t, h, statusChild); len(left) != 0 {
				t.Fatalf("the askers of %s after the write landed = %q, want none: the route's own fact took the row", statusChild, left)
			}
		})
	}
}

// Only a refusal that settles the row's write as never landing drops its row, and it drops that
// row alone: Dispatch's refusal of the request that recorded it, or a refusal its key's stored
// answer replays. A fresh refusal of a write asked for again proves nothing of its first request,
// whose key Dispatch may no longer hold (a key past Dispatch's window answers a repeat as a new
// request), and KEY_REUSED proves nothing of the key's own request: both keep the row and its
// asker.
func TestOnlyARefusalThatSettlesTheWriteDropsItsRow(t *testing.T) {
	earlier := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "todo", Requester: claim.RoleController,
		Operation: "legion:set_status:" + statusChild + ":earlier"}

	t.Run("Dispatch's refusal of the request that recorded the row drops that row alone", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		standingAsker(t, h, record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 2, Status: "todo", Requester: claim.RoleController,
			Operation: "legion:set_status:" + statusChild + ":old"})
		standingAsker(t, h, record.OwnWriteAsker{Issue: statusRoot, ReadingSeq: 3, Status: "backlog", Operation: "legion:outbox:5"})
		statuses.err = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
		refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), http.StatusBadGateway, "NOT_FOUND")
		if got, want := askerRowsWhole(t, h, statusChild), []string{`(2,todo,controller,"",legion:set_status:LEGION-209:old)`}; !slices.Equal(got, want) {
			t.Fatalf("the askers of %s after the refusal = %q, want only the other operation's, %q", statusChild, got, want)
		}
		if got, want := askerRowsWhole(t, h, statusRoot), []string{`(3,backlog,"","",legion:outbox:5)`}; !slices.Equal(got, want) {
			t.Fatalf("the askers of %s after the refusal = %q, want them untouched, %q", statusRoot, got, want)
		}
	})

	for _, tc := range []struct {
		name   string
		stored *dispatch.Error
		err    error
		status int
		code   string
		kept   bool
	}{
		{name: "a fresh refusal of a write asked for again keeps its row", err: &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ParentStatusConflict,
			Message: "the parent's status forbids it"}, status: http.StatusBadGateway, code: dispatch.ParentStatusConflict, kept: true},
		{name: "a refusal its key's stored answer replays drops the row", stored: &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED",
			Message: "the issue changed since the sequence you read", Echoed: true}, status: http.StatusConflict, code: "ISSUE_CHANGED"},
		{name: "KEY_REUSED keeps the row", stored: &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: dispatch.IdempotencyKeyReused,
			Message: "the key names another request", Echoed: true}, status: http.StatusBadGateway, code: dispatch.IdempotencyKeyReused, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			standingAsker(t, h, earlier)
			if tc.stored != nil {
				statuses.keys = map[string]keyedAnswer{earlier.Operation: {err: tc.stored}}
			}
			statuses.err = tc.err
			before := askerRowsWhole(t, h, statusChild)
			refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), tc.status, tc.code)
			if want := []string{earlier.Operation}; !slices.Equal(statuses.statusKeys, want) {
				t.Fatalf("Dispatch was sent the keys %v, want the standing write's own, %v", statuses.statusKeys, want)
			}
			after := askerRowsWhole(t, h, statusChild)
			if tc.kept && !slices.Equal(after, before) {
				t.Fatalf("the askers of %s after %s = %q, want the standing one kept, %q", statusChild, tc.code, after, before)
			}
			if !tc.kept && len(after) != 0 {
				t.Fatalf("the askers of %s after the replayed refusal = %q, want none", statusChild, after)
			}
		})
	}
}

// An acceptance's request is one of the daemon's fenced status writes: its row, with no asker and
// under the request's own key, stands before the request goes, so the acceptance's event takes no
// route's asker and takes the row. Dispatch's refusal of the request drops its row.
func TestAnAcceptanceRecordsItsRequestWithNoAsker(t *testing.T) {
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	var during []string
	var sent string
	statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, _ int) (dispatch.Issue, bool, error) {
		during, sent = askerRowsWhole(t, h, "LEGION-208"), write.Key
		return dispatch.Issue{}, false, nil
	}
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{fmt.Sprintf(`(7,retro,"","",%s)`, sent)}; !slices.Equal(during, want) {
		t.Fatalf("the rows of LEGION-208 while the acceptance went = %q, want its own under its key, %q", during, want)
	}
	if echo := applyEcho(t, h, "acceptance-echo",
		intake.DispatchIssue{Key: "LEGION-208", Seq: 8, Type: "issue.updated", Status: "retro", DaemonActor: true}); echo.Requester != "" {
		t.Fatalf("the acceptance's event reached the handlers as %+v, want it with no asker", echo)
	}
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after its event = %q, want none", left)
	}

	h, _, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if left := askerRowsOf(t, h, "LEGION-208", `row(reading_seq)::text`); len(left) != 0 {
		t.Fatalf("the rows of LEGION-208 after Dispatch refused the acceptance = %q, want none", left)
	}
}

// Refusing a second route must not fence a caller's write that still waits on Dispatch's answer.
// Its registration protects its asker until the writer has kept that answer, even though no
// landed sequence is known yet. The refused call sends no status request, posts no message and
// records no new intent or request.
func TestARefusedRouteLeavesAnInFlightWriteUnfenced(t *testing.T) {
	h, _, statuses := statusHarness(t)
	standing := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "icebox", Requester: claim.RoleArchitect,
		Operation: "legion:rerun_child:" + statusChild}
	done := h.store.Pool().InFlight().Begin(standing.Operation)
	t.Cleanup(done)
	standingAsker(t, h, standing)
	before := askerRowsWhole(t, h, statusChild)
	refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	if len(statuses.statusKeys) != 0 || len(statuses.writes) != 0 || len(statuses.taken) != 0 {
		t.Fatalf("the refused call sent status keys %q, wrote %+v and posted %q, want none while the first writer is in flight",
			statuses.statusKeys, statuses.writes, statuses.taken)
	}
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
		t.Fatalf("the in-flight write's row after the refusal = %q, want it unchanged, %q", after, before)
	}
	var requests int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from defects where issue = $1 and kind = 'request'`, statusChild).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("the refused call recorded %d requests, want none", requests)
	}
}

// retryingWriteFence keeps the messages a route tries to post and can fail those posts without
// changing the status fake's behavior. A successful post goes to the fake as usual.
type retryingWriteFence struct {
	dispatch.Client
	err    error
	fences []string
}

func (d *retryingWriteFence) PostMessage(ctx context.Context, key, body, idempotencyKey string) error {
	d.fences = append(d.fences, body)
	if d.err != nil {
		return d.err
	}
	return d.Client.PostMessage(ctx, key, body, idempotencyKey)
}

// A failed fence leaves the first writer's asker and operation intact and still answers the
// competing route 409 ISSUE_CHANGED, without sending its status request or recording an intent.
// The failure is logged. Another call at that reading tries the same held write's fence again;
// neither call discards or reassigns the earlier asker.
func TestARefusedRouteRetriesAFailedFenceWithoutLosingTheHeldAsker(t *testing.T) {
	remote := &retryingWriteFence{err: errors.New("the fence message failed")}
	h, _, statuses := statusHarnessOver(t, func(fake *statusRecorder) dispatch.Client {
		remote.Client = fake
		return remote
	})
	standing := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "icebox", Requester: claim.RoleArchitect,
		Operation: "legion:rerun_child:" + statusChild}
	standingAsker(t, h, standing)
	before := askerRowsWhole(t, h, statusChild)
	grant := h.controllerSession()
	refused(t, setStatusOfChild(h, grant, "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
		t.Fatalf("the held write's row after its fence failed = %q, want it unchanged, %q", after, before)
	}
	if len(statuses.statusKeys) != 0 || len(statuses.writes) != 0 || len(statuses.taken) != 0 {
		t.Fatalf("the refused call sent status keys %q, wrote %+v and posted %q, want none after the failed fence",
			statuses.statusKeys, statuses.writes, statuses.taken)
	}
	lines := statusLines(t, h, "api: could not post the fence of a status write that holds a refused route's reading; the next call at that reading posts it again")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || !strings.Contains(lines[0]["error"], remote.err.Error()) {
		t.Fatalf("the failed fence's log lines = %v, want one warning with the post's error", lines)
	}
	remote.err = nil
	refused(t, setStatusOfChild(h, grant, "todo", 4), http.StatusConflict, "ISSUE_CHANGED")
	if want := []string{standing.Fence(), standing.Fence()}; !slices.Equal(remote.fences, want) {
		t.Fatalf("the attempted fences = %q, want the held write's fence twice, %q", remote.fences, want)
	}
	if len(statuses.statusKeys) != 0 || len(statuses.writes) != 0 || !slices.Equal(statuses.taken, []string{"PostMessage " + statusChild}) {
		t.Fatalf("the refused calls sent status keys %q, wrote %+v and posted %q, want only the retried fence message",
			statuses.statusKeys, statuses.writes, statuses.taken)
	}
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
		t.Fatalf("the held write's row after the retried fence = %q, want it unchanged, %q", after, before)
	}
	var requests int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from defects where issue = $1 and kind = 'request'`, statusChild).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("the refused calls recorded %d requests, want none", requests)
	}
	if echo := applyEcho(t, h, "held-echo-after-retried-fence", statusEcho(5, "icebox")); echo.Requester != claim.RoleArchitect || echo.StatusMoveSeq != echo.Seq {
		t.Fatalf("the held write's late event = %+v, want the original architect's asker and move", echo)
	}
}

// A write sent again under its row's key that Dispatch answers KEY_COMMITTED learns only that an
// earlier request under that key committed, which does not show whether the status was written.
// The route answers 502 KEY_COMMITTED in words that claim neither that Dispatch refused the write
// nor that it wrote the status, and tell the caller, as every answer of a write that may have
// landed does, to read the issue again before deciding again. It keeps the row and its asker, for
// the write's event or the issue's event log to settle.
func TestKeyCommittedClaimsNeitherARefusalNorAWrite(t *testing.T) {
	h, _, statuses := statusHarness(t)
	earlier := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "todo", Requester: claim.RoleController,
		Operation: "legion:set_status:" + statusChild + ":earlier"}
	standingAsker(t, h, earlier)
	before := askerRowsWhole(t, h, statusChild)
	statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Message: "the request under this key already ran"}
	want := "Dispatch answered the status write of " + statusChild + " to todo KEY_COMMITTED: an earlier request under its key committed, " +
		"which alone does not show whether the status was written: the request under this key already ran. " +
		"Read " + statusChild + " again before you decide again; the same set_status call at the same reading, where Dispatch still shows that reading, sends the same write again under its key."
	refusedSaying(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), http.StatusBadGateway, dispatch.IdempotencyKeyCommitted, want)
	if sent := []string{earlier.Operation}; !slices.Equal(statuses.statusKeys, sent) {
		t.Fatalf("Dispatch was sent the keys %v, want the standing write's own, %v", statuses.statusKeys, sent)
	}
	if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
		t.Fatalf("the askers of %s after KEY_COMMITTED = %q, want the standing one kept, %q", statusChild, after, before)
	}
}

// A status write that landed but whose record the daemon could not prepare is answered 502
// DISPATCH_FAILED, saying that Dispatch shows the status, whichever read of the preparation failed:
// the read of the issue's repository, or the catch-up that applies first, from the issue's Dispatch
// event log, the events of an earlier write a caller asked for. A preparation that asks to be
// retried later (intake.RetryLater) is answered 409 STATUS_APPLY_BACKOFF. Either way the route
// applies no fact, so the write's row stays for its event to take.
func TestALandedWriteWhoseRecordCannotBePreparedIsADispatchFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "an event log the catch-up cannot read", err: errors.New("read the events of " + statusChild +
			" after 4 to apply a status write it asked for before a later fact: UNAVAILABLE: Dispatch is starting"),
			status: http.StatusBadGateway, code: "DISPATCH_FAILED"},
		{name: "a repository read that failed", err: errors.New("read the repository Dispatch resolves for " + statusChild + ": GitHub answered 502"),
			status: http.StatusBadGateway, code: "DISPATCH_FAILED"},
		{name: "a preparation to retry later", err: &intake.RetryLater{After: time.Second, Waiting: true, Err: errors.New("an earlier write's event is not applied yet")},
			status: http.StatusConflict, code: "STATUS_APPLY_BACKOFF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t, func(opts *Options) {
				opts.PrepareRepository = func(context.Context, intake.DispatchIssue) (intake.DispatchIssue, error) {
					return intake.DispatchIssue{}, tc.err
				}
			})
			cause := refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), tc.status, tc.code)
			if want := fmt.Sprintf("Dispatch shows %s todo, but the daemon could not prepare its record: %v; retry", statusChild, tc.err); tc.code == "DISPATCH_FAILED" && cause != want {
				t.Fatalf("the answer says %q, want %q", cause, want)
			}
			if want := []statusWrite{{issue: statusChild, status: "todo", seq: 4}}; !slices.Equal(statuses.writes, want) {
				t.Fatalf("Dispatch took the writes %+v, want the one todo at sequence 4", statuses.writes)
			}
			if got, want := askerRows(t, h, statusChild), []string{`(4,todo,controller,"")`}; !slices.Equal(got, want) {
				t.Fatalf("the askers of %s after the failed preparation = %q, want the write's own kept, %q", statusChild, got, want)
			}
		})
	}
}
