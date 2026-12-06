package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// askerRows is each asker own_write_askers holds of issue, by its reading, as its reading, status,
// requester and person (a row's text).
func askerRows(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person)::text`)
}

// askerRowsWhole is askerRows with the moment each row was recorded.
func askerRowsWhole(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person, recorded_at)::text`)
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

// standingAsker records asker as a route records it before its write (setDispatchStatus), as
// another route whose write is in flight left it.
func standingAsker(t *testing.T, h *harness, asker record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker, ownWriteFinished)
		if err == nil && !recorded {
			err = fmt.Errorf("an asker of %s already stands at sequence %d", asker.Issue, asker.ReadingSeq)
		}
		return err
	}); err != nil {
		t.Fatalf("record the asker of another route's write: %v", err)
	}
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
			seen := &factRecorder{}
			if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", "todo-after-refusal", statusEcho(6, "todo"), seen); err != nil {
				t.Fatalf("apply the daemon's own todo of %s past the reading: %v", statusChild, err)
			}
			facts := seen.recorded()
			if len(facts) != 1 {
				t.Fatalf("the handlers saw %d facts, want the one todo", len(facts))
			}
			todo, ok := facts[0].(intake.DispatchIssue)
			request := workflow.RequestOf(todo)
			if !ok || todo.Requester != "" || todo.PersonActor != "" || request.Requester != record.RequesterPerson || request.Person != "" {
				t.Fatalf("the todo past the reading reached the handlers as %+v, its request %+v; want no asker of its own, a person's request that names nobody",
					facts[0], request)
			}
		})
	}
}

// A route at a reading where another route's asker stands reads that row. One recorded within the
// Dispatch client's bound on a request (ownWriteFinished) is a write still in flight: the route
// answers 409 ISSUE_CHANGED with its own text, leaves its one line in the log, writes nothing to
// Dispatch and leaves the standing row as it was. One recorded longer ago is a write whose route
// has finished with it, and which did not land, since the caller read the same sequence: the
// route writes its own asker over it and goes on to write.
func TestAnAskerStandingAtTheReadingHoldsASecondRoutesWrite(t *testing.T) {
	standing := record.OwnWriteAsker{Issue: statusChild, ReadingSeq: 4, Status: "icebox", Requester: claim.RoleArchitect}

	t.Run("an asker recorded within the bound refuses the write", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		grant := h.controllerSession()
		standingAsker(t, h, standing)
		before := askerRowsWhole(t, h, statusChild)
		if cause := refused(t, setStatusOfChild(h, grant, "backlog", 4), http.StatusConflict, "ISSUE_CHANGED"); cause != setStatusRoute.changed(dispatch.Issue{Key: statusChild, LastSeq: 4}) {
			t.Fatalf("the refusal says %q, want set_status's own ISSUE_CHANGED text", cause)
		}
		if len(statuses.writes) != 0 {
			t.Fatalf("Dispatch took the writes %+v, want none", statuses.writes)
		}
		if after := askerRowsWhole(t, h, statusChild); !slices.Equal(after, before) {
			t.Fatalf("the askers of %s after the refused write = %q, want the standing one as it was, %q", statusChild, after, before)
		}
		if line := oneStatusLine(t, h, statusNotWrittenLine); line["code"] != "ISSUE_CHANGED" || line["route"] != "set_status" || line["sequence"] != "4" {
			t.Fatalf("the line of the refused write = %v, want set_status's ISSUE_CHANGED at sequence 4", line)
		}
	})

	t.Run("an asker recorded longer ago than the bound is written over", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		grant := h.controllerSession()
		standingAsker(t, h, standing)
		if _, err := h.store.Pool().Exec(context.Background(), `update own_write_askers set recorded_at = now() - make_interval(secs => $2)
			where issue = $1`, statusChild, (ownWriteFinished + 5*time.Second).Seconds()); err != nil {
			t.Fatalf("age the standing asker past the bound: %v", err)
		}
		var during []string
		statuses.before = map[string]func(){statusChild: func() { during = askerRows(t, h, statusChild) }}
		if answer := setStatusOfChild(h, grant, "backlog", 4); answer.Code != http.StatusOK {
			t.Fatalf("set_status over a finished write's asker = %d %s, want 200", answer.Code, answer.Body)
		}
		if len(statuses.writes) != 1 || statuses.writes[0] != (statusWrite{issue: statusChild, status: "backlog", seq: 4}) {
			t.Fatalf("Dispatch took the writes %+v, want the one backlog at sequence 4", statuses.writes)
		}
		if want := []string{`(4,backlog,controller,"")`}; !slices.Equal(during, want) {
			t.Fatalf("the askers of %s while its write went to Dispatch = %q, want the route's own, %q", statusChild, during, want)
		}
		if left := askerRows(t, h, statusChild); len(left) != 0 {
			t.Fatalf("the askers of %s after the route answered = %q, want none: the route's own fact took the row", statusChild, left)
		}
	})
}
