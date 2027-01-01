package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

// One transaction can write a row in two steps on the one side and in one on the other. That is no
// difference where the row, the events and the answer end the same, and one wherever something else at the
// request differs, the number of writes with it.
func TestARowWrittenAnotherNumberOfTimesIsNoDifferenceWhereEverythingEndsTheSame(t *testing.T) {
	t.Parallel()
	const id, other = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	shapes := map[string]comparison.Table{
		"asks":   {Name: "asks", Key: []string{"id"}},
		"events": {Name: "events", Key: []string{"id"}, Serial: map[string]string{"id": "events.id"}},
	}
	ask := func(id, question, asked, xact string, was ...string) comparison.Change {
		return comparison.Change{Table: "asks", Op: "UPDATE", Xact: xact, Old: row("id", id, "question", was[0], "asked", was[1]), New: row("id", id, "question", question, "asked", asked)}
	}
	event := func(seq string) comparison.Change {
		return comparison.Change{Table: "events", Op: "INSERT", Xact: "7", New: map[string]any{"id": json.Number(seq), "issue_key": "A-1", "seq": json.Number(seq), "type": "ask.edited", "payload": map[string]any{}}}
	}
	twice := []comparison.Change{ask(id, "Again?", "1", "7", "First?", "1"), ask(id, "Again?", "2", "7", "Again?", "1"), event("1")}
	once := func(changes ...comparison.Change) []comparison.Change {
		return append([]comparison.Change{ask(other, "Again?", "2", "7", "First?", "1")}, changes...)
	}
	for _, tc := range []struct {
		name       string
		base, head []comparison.Change
		answers    [2]string
		rewritten  bool
		passing    bool
	}{
		{"written once instead of twice", twice, once(event("1")), [2]string{`{"ok":1}`, `{"ok":1}`}, true, false},
		{"written twice instead of once", once(event("1")), twice, [2]string{`{"ok":1}`, `{"ok":1}`}, true, false},
		{"in the other order, so that the row ends with another value", []comparison.Change{ask(id, "Again?", "1", "7", "First?", "1"), ask(id, "Really?", "1", "7", "Again?", "1"), event("1")},
			[]comparison.Change{ask(other, "Really?", "1", "7", "First?", "1"), ask(other, "Again?", "1", "7", "Really?", "1"), event("1")}, [2]string{`{"ok":1}`, `{"ok":1}`}, false, false},
		{"with another value at the end", twice, []comparison.Change{ask(other, "Again?", "1", "7", "First?", "1"), event("1")}, [2]string{`{"ok":1}`, `{"ok":1}`}, false, false},
		{"with one event more", twice, once(event("1"), event("2")), [2]string{`{"ok":1}`, `{"ok":1}`}, false, true},
		{"with one byte more in the answer", twice, once(event("1")), [2]string{`{"ok":1}`, `{"ok":11}`}, false, true},
		{"in two transactions, so that a reader can see the first", []comparison.Change{twice[0], ask(id, "Again?", "2", "8", "Again?", "1"), event("1")}, once(event("1")), [2]string{`{"ok":1}`, `{"ok":1}`}, false, false},
		{"with the row left as it was", twice, []comparison.Change{event("1")}, [2]string{`{"ok":1}`, `{"ok":1}`}, false, false},
	} {
		r := &runner{cmp: onePlainRequest(), shapes: shapes, log: newRunLog(nil)}
		request := sidebyside.Request{Mount: "POST /asks/{id}/again", Method: http.MethodPost, Target: "/asks/1/again", Writes: true}
		if err := r.compare(0, request, [2]served{{answer: jsonAnswer(201, tc.answers[0]), changes: tc.base}, {answer: jsonAnswer(201, tc.answers[1]), changes: tc.head}}); err != nil {
			t.Fatal(err)
		}
		if !tc.rewritten {
			if len(r.log.Rewritten) != 0 || !slices.ContainsFunc(r.log.Differences, func(found comparison.Difference) bool { return strings.HasPrefix(found.Where, "table asks") }) {
				t.Errorf("%s: %+v let pass, differences %+v; want none let pass and the row's writes among the differences", tc.name, r.log.Rewritten, r.log.Differences)
			}
			for _, found := range r.log.Differences {
				if want := tc.passing && strings.HasPrefix(found.Where, "table asks"); found.Passing != want {
					t.Errorf("%s: %+v, want it marked as replaced later in its transaction: %t", tc.name, found, want)
				}
			}
			r.log.Requests = []sidebyside.Request{request}
			if exit, why := newReport(nil, nil, r.log, scope{}).verdict(); exit != 1 {
				t.Errorf("%s: exit %d (%s), want 1", tc.name, exit, why)
			}
			if summary := newReport(nil, nil, r.log, scope{}).markdown(); strings.Contains(summary, ", "+replacedLater+": base") != tc.passing {
				t.Errorf("%s: the report says that a write was %s: %t, want %t:\n%s", tc.name, replacedLater, !tc.passing, tc.passing, summary)
			}
			continue
		}
		if len(r.log.Differences) != 0 || len(r.log.Rewritten) != 1 {
			t.Errorf("%s: differences %+v, let pass %+v; want one row let pass and no difference", tc.name, r.log.Differences, r.log.Rewritten)
			continue
		}
		r.log.Requests = []sidebyside.Request{request}
		found := newReport(nil, nil, r.log, scope{})
		counts := map[bool]string{true: "the base wrote a row 2 times and the head 1", false: "the base wrote a row 1 times and the head 2"}[len(tc.base) == 3]
		if exit, why := found.verdict(); exit != 0 || !strings.Contains(why, "1 rows written another number of times") {
			t.Errorf("%s: exit %d (%s), want 0 and the row named", tc.name, exit, why)
		}
		if summary := found.markdown(); !strings.Contains(summary, "asks: "+counts+", at 1 requests, the first request 0") {
			t.Errorf("%s: the report does not say %q:\n%s", tc.name, counts, summary)
		}
	}
}

// A side whose work never ends after a request is a difference: the report names what it still writes, and
// the world ends there, since later requests would start from two states.
func TestASideThatNeverSettlesIsADifferenceAndEndsItsWorld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		settling func(t *testing.T, s *stub)
		does     []string
	}{
		{"its settle never ends", func(t *testing.T, s *stub) {
			for t.Context().Err() == nil {
				_, _ = s.pool.Exec(t.Context(), `insert into versions values (1)`)
			}
		}, []string{"had not settled after 300ms", "rows of versions", "still owed: settlements_pending"}},
		{"it writes after each settle", func(t *testing.T, s *stub) { s.exec(t, `insert into versions values (1)`) },
			[]string{"still wrote after each of 8 settles, the last time 1 rows of versions", "still owed: settlements_pending"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const schema = `create table versions (n int); create table settlements_pending (id int)`
			left, right := newStub(t, schema), newStub(t, schema)
			for _, s := range []*stub{left, right} {
				s.mux.HandleFunc("POST /reopen", func(w http.ResponseWriter, r *http.Request) {
					s.answers(w, r, http.StatusOK, `with owed as (insert into settlements_pending values (1)) select '{}'::bytea`)
				})
			}
			left.settling = func(context.Context) { left.exec(t, `delete from settlements_pending`) }
			right.settling = func(context.Context) { tc.settling(t, right) }
			reopen := sidebyside.Request{World: "writes", Mount: "POST /reopen", Method: http.MethodPost, Target: "/reopen", Writes: true, Answer: &sidebyside.Answer{Status: http.StatusOK}}
			requests := []sidebyside.Request{reopen, reopen, reopen}
			right.which = comparison.Head
			shapes, err := tableShapes(t.Context(), left.pool)
			if err != nil {
				t.Fatal(err)
			}
			log := newRunLog(nil)
			log.Requests = requests
			var kept bytes.Buffer
			r := &runner{cmp: newComparer(), client: newClient(), sides: [2]*sideServers{left.sideServers, right.sideServers}, shapes: shapes, log: log,
				settleBound: 300 * time.Millisecond, restlessFor: 2 * time.Second, evidence: json.NewEncoder(&kept)}
			if err := r.sendAll(t.Context(), requests); err != nil {
				t.Fatalf("send: %v, want the run to go on without the world", err)
			}
			if len(log.Differences) != 1 || log.Differences[0].Where != "settle" || log.Differences[0].Base != "settled" ||
				slices.ContainsFunc(tc.does, func(does string) bool { return !strings.Contains(log.Differences[0].Head, does) }) {
				t.Errorf("differences %+v, want the head's settle alone, which says %q", log.Differences, tc.does)
			}
			if log.Sent != [2]int{1, 1} || log.Stopped == nil || log.Stopped.Request != 0 {
				t.Errorf("sent %v, stopped %+v; want the world stopped at its first request", log.Sent, log.Stopped)
			}
			if len(log.Answered) != len(log.Requests) || log.Answered[0].Status != http.StatusOK {
				t.Errorf("%d answers of the base beside %d requests: %+v, want the 200 beside the one, or every later world's answers move to other requests", len(log.Answered), len(log.Requests), log.Answered)
			}
			var shown evidence
			if err := json.Unmarshal(kept.Bytes(), &shown); err != nil || shown.Head.Unsettled == "" || shown.Base.Unsettled != "" ||
				shown.Head.Answer == nil || shown.Head.Answer.Status != http.StatusOK {
				t.Errorf("the evidence of the request is %+v (%v), want what the head still did beside both sides' answers", shown, err)
			}
			whole := joinRuns([]worldRun{{name: "reads", log: newRunLog(nil)}, {name: "writes", log: log}})
			found := newReport(nil, nil, whole.log, scope{})
			if exit, why := found.verdict(); exit != 1 || !strings.Contains(why, "1 worlds stopped where a side never settled") {
				t.Errorf("exit %d (%s), want 1 and the world named", exit, why)
			}
			if summary := found.markdown(); !strings.Contains(summary, "The world writes stopped at request 0, after which the head never settled: 2 of its 3 lines were not sent.") {
				t.Errorf("the report does not say where the world stopped:\n%s", summary)
			}
		})
	}
}
