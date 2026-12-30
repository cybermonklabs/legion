package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func calledFrame(t *testing.T, label string) goingrun.Frame {
	t.Helper()
	return goingrun.Frame{Name: "call", Data: commandJSON(t, map[string]string{"label": label})}
}

func replyFrame(t *testing.T, words string) goingrun.Frame {
	t.Helper()
	return goingrun.Frame{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}
}

func (w commandWitness) tell(t *testing.T, path string, frames ...goingrun.Frame) {
	t.Helper()
	run := strings.TrimPrefix(path, commandBarRuns+"/")
	for _, frame := range frames {
		seedExec(t, w.db, "give the run an event", `insert into going_run_events (run_id, sequence, name, data, created_at)
			select $1::uuid, coalesce(max(sequence), 0) + 1, $2, $3::jsonb, now() from going_run_events where run_id = $1::uuid`,
			run, frame.Name, string(frame.Data))
	}
	w.server.goingRunEvents.Notify(run)
}

func (w commandWitness) stop(t *testing.T, path string) {
	t.Helper()
	requireCommandStatus(t, "stop the run", dispatchRequest(t, w.alice, http.MethodPut, path+"/state",
		map[string]string{"state": "stopped"}, ""), http.StatusOK)
}

func eachToldEvent(body io.Reader, tell func(string)) {
	var name string
	for lines := bufio.NewScanner(body); lines.Scan(); {
		if value, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			name = value
		} else if value, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			tell(name + " " + value)
		}
	}
}

func replayEvents(t *testing.T, handler http.Handler, path, token, cursor string) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path+"/events", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Last-Event-ID", cursor)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	requireCommandStatus(t, "replay the run's events", res, http.StatusOK)
	told := []string{}
	eachToldEvent(res.Body, func(event string) { told = append(told, event) })
	return told
}

func (w commandWitness) openEvents(t *testing.T, path, token string) <-chan string {
	t.Helper()
	handler := w.alice
	if token != "" {
		handler = w.handler
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+path+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("open the run's events: HTTP %d", res.StatusCode)
	}
	told := make(chan string, 64)
	go func() {
		defer close(told)
		eachToldEvent(res.Body, func(event string) { told <- event })
	}()
	return told
}

func TestAReplayOfARunNamesNoIssueOrProjectThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	token := w.ferryToken(t)
	path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
	w.tell(t, path, calledFrame(t, "Read "+issue), calledFrame(t, "Read "+private), calledFrame(t, "Checked 2 issues in VAULT"),
		calledFrame(t, "Read the sub-issues of "+issue), replyFrame(t, "I found nothing to change on "+private+". What should be different?"))
	w.stop(t, path)

	whole := replayEvents(t, w.alice, path, "", "")
	if len(whole) != 6 || !strings.HasPrefix(whole[5], "end ") {
		t.Fatalf("control: alice reads the events %q, want the five that were stored and the end", whole)
	}
	seen := []string{whole[0], whole[3], whole[5]}
	check := func(reader string, handler http.Handler, token string) {
		t.Helper()
		for cursor, want := range map[string][]string{"": seen, "1": seen[1:], "2": seen[1:], "4": seen[2:]} {
			if told := replayEvents(t, handler, path, token, cursor); !slices.Equal(told, want) {
				t.Errorf("%s replays after event %q\n%q\nwant\n%q", reader, cursor, told, want)
			}
		}
	}
	check("a token for "+commandWitnessProject+" alone", w.handler, token)
	w.leaveVault(t, private)
	check("alice, who lost VAULT,", w.alice, "")
}

func TestAnOpenStreamNamesNoIssueOfAProjectThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
	told := w.openEvents(t, path, "")
	next := func(want string) {
		t.Helper()
		if event := testwait.Receive(t, "the next event of the open stream", told); !strings.Contains(event, want) {
			t.Errorf("the open stream tells %q, want the event with %q", event, want)
		}
	}
	w.tell(t, path, calledFrame(t, "Read "+private))
	next("Read " + private)
	w.leaveVault(t, private)
	w.tell(t, path, replyFrame(t, "I found nothing to change on "+private+". What should be different?"), calledFrame(t, "Read "+issue))
	next("Read " + issue)
}

func TestAnOpenStreamEndsWhenItsReadersCredentialEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token bool
	}{{"a revoked token", true}, {"an ended sign-in", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "reader"}, "")
			requireCommandStatus(t, "mint a token", res, http.StatusCreated)
			minted := decodeBody[agentTokenResponse](t, res)
			path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
			token := ""
			if tc.token {
				token = minted.Token
			}
			told := w.openEvents(t, path, token)
			w.tell(t, path, calledFrame(t, "Read "+issue))
			if event := testwait.Receive(t, "the event before the credential ended", told); !strings.Contains(event, issue) {
				t.Fatalf("control: the open stream tells %q, want the event that names %s", event, issue)
			}
			if tc.token {
				requireCommandStatus(t, "revoke the token", dispatchRequest(t, w.alice, http.MethodDelete,
					"/api/v1/me/agent-tokens/"+minted.ID, nil, ""), http.StatusNoContent)
			} else {
				seedExec(t, w.db, "end alice's sign-in", `update user_sessions set generation = generation + 1 where login = $1`, commandWitnessAlice)
				requireCommandStatus(t, "control: alice is signed out", dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""), http.StatusUnauthorized)
			}
			w.tell(t, path, calledFrame(t, "Read the sub-issues of "+issue))
			if event := testwait.Receive(t, "the stream to close", told); event != "" {
				t.Fatalf("after its reader's credential ended the stream tells %q, want it closed", event)
			}
		})
	}
}

func TestAReplayJudgesABatchOfEventsInTheSameStatementsHoweverManyItHolds(t *testing.T) {
	t.Parallel()
	statements := &requestStatements{}
	db := storetest.Open(t)
	db.Pool = storetest.Traced(t, db.Pool, statements, nil)
	w := newCookieCommandWitness(t, db, false)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	sent := func() int {
		statements.mu.Lock()
		defer statements.mu.Unlock()
		return len(statements.sent)
	}
	cost := func(events int) int {
		t.Helper()
		path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
		var frames []goingrun.Frame
		for n := range events {
			frames = append(frames, calledFrame(t, "Read "+commandWitnessProject+"-"+strconv.Itoa(n+1)))
		}
		w.tell(t, path, frames...)
		w.stop(t, path)
		before := sent()
		if told := replayEvents(t, w.alice, path, "", ""); len(told) != events+1 {
			t.Fatalf("control: the replay tells %d events, want %d", len(told), events+1)
		}
		return sent() - before
	}
	if one, many := cost(1), cost(200); one == 0 || many != one {
		t.Fatalf("a replay of 1 event takes %d statements and a replay of 200 takes %d, want the same", one, many)
	}
}

func TestAKeyThatThePersonTypedReleasesNoOtherWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	token := w.ferryToken(t)
	unfound := "I cannot find " + private + ". Which issue do you mean?"
	paths := map[string]string{}
	for _, reply := range []string{
		"[" + private + " — Vault work](dispatch://" + private + ") is the issue.",
		"[Vault work](dispatch://" + private + "/spec) is the spec.",
		private + " is done already.",
		"I found no issue in VAULT that fits. Which issues do you mean?",
		unfound + " It was Vault work.",
		unfound,
	} {
		path := w.ask(t, goingRunInput{Words: "read " + strings.ToLower(private) + " in VAULT", Line: "do"})
		w.tell(t, path, replyFrame(t, reply))
		w.stop(t, path)
		paths[reply] = path
	}
	check := func(reader string, handler http.Handler, token string, released func(string) bool) {
		t.Helper()
		for reply, path := range paths {
			want := ""
			if released(reply) {
				want = reply
			}
			var res *httptest.ResponseRecorder
			if token == "" {
				res = dispatchRequest(t, handler, http.MethodGet, path, nil, "")
			} else {
				res = agentRequest(t, handler, http.MethodGet, path, nil, token)
			}
			requireCommandStatus(t, "read the run", res, http.StatusOK)
			if got := decodeBody[goingRunWithPlan](t, res).Reply; got != want {
				t.Errorf("%s reads the reply %q, want %q", reader, got, want)
			}
			told := replayEvents(t, handler, path, token, "")
			if got := slices.ContainsFunc(told, func(event string) bool { return strings.HasPrefix(event, "reply ") }); got != released(reply) {
				t.Errorf("%s replays %q for the reply %q, want the reply in it: %t", reader, told, reply, released(reply))
			}
		}
	}
	check("control: alice", w.alice, "", func(string) bool { return true })
	onlyUnfound := func(reply string) bool { return reply == unfound }
	check("a token for "+commandWitnessProject+" alone", w.handler, token, onlyUnfound)
	w.leaveVault(t, private)
	check("alice, who lost VAULT,", w.alice, "", onlyUnfound)
}

func TestTheEventOfARefusedUndoNamesNoIssue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	requireCommandStatus(t, "move it to testing", dispatchRequest(t, w.alice, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"status": "testing"}, ""), http.StatusOK)
	requireCommandStatus(t, "give it to Legion", dispatchRequest(t, w.alice, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"labels_add": []string{"legion"}}, ""), http.StatusOK)
	path := w.carryOutAll(t, "move it back to todo", agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: commandJSON(t, map[string]any{"issue": issue, "status": "todo"})})
	line := undoLineOf(t, w.undo(t, path, http.StatusOK), 0)
	if len(line.Fields) != 1 || !strings.Contains(line.Fields[0].Message, issue+" stays todo") {
		t.Fatalf("control: the Undo answers %+v, want the refusal that names %s", line, issue)
	}
	told := w.rowsAndEnd(t, path)
	if want := (streamedRun{Name: "row", Plan: 1, State: "kept", Reason: "kept; Dispatch refused to reverse it"}); told[len(told)-1] != want {
		t.Errorf("the Undo's event is %+v, want %+v", told[len(told)-1], want)
	}
	seedExec(t, w.db, "make FERRY private to Bob", `update projects set owner = $1, visibility = 'private' where key = $2`,
		commandWitnessBob, commandWitnessProject)
	seedExec(t, w.db, "take FERRY from alice", `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
		commandWitnessProject, commandWitnessAlice)
	requireCommandStatus(t, "control: alice no longer reads "+issue,
		dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+issue, nil, ""), http.StatusNotFound)
	if events := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n"); !strings.Contains(events, `"kept"`) || strings.Contains(events, commandWitnessProject) {
		t.Errorf("after alice lost %s the run's events are\n%s\nwant the kept change without the project's key", commandWitnessProject, events)
	}
}

func TestRefusedUndosOfOneRunTakeTurnsAtItsEvents(t *testing.T) {
	t.Parallel()
	ctx, w := testwait.Context(t), newCommandWitness(t)
	issues := []string{createTestIssue(t, w.alice, commandWitnessProject, "One"), w.fileIssue(t, "Two"), w.fileIssue(t, "Three"), w.fileIssue(t, "Four")}
	var renames []agentwire.PlanChange
	for _, issue := range issues {
		renames = append(renames, e4Rename(t, issue, "Renamed "+issue))
	}
	path := w.carryOutAll(t, "rename all four", renames...)
	run := strings.TrimPrefix(path, commandBarRuns+"/")
	landings, err := goingplan.Landings(ctx, w.db.Pool, run)
	if err != nil || len(landings) != 4 {
		t.Fatalf("the run holds %d landings (%v), want 4", len(landings), err)
	}
	keep := func(l goingplan.Landing) error {
		return w.server.keepRefusedGoingUndo(ctx, run, commandWitnessAlice, l, goingplan.UndoLine{Plan: l.Plan, Row: l.Row,
			Fields: []goingplan.UndoField{{Field: "title", Message: "kept; the write was refused"}}}, "kept; the write was refused")
	}
	for _, landing := range landings[:2] {
		if err := keep(landing); err != nil {
			t.Fatalf("control: one refused Undo after the other: %v", err)
		}
	}
	seedExec(t, w.db, "make the function that holds each event of a kept change", `create function hold_kept_event() returns trigger
		language plpgsql as $$ begin perform pg_advisory_xact_lock(158809); return new; end $$`)
	seedExec(t, w.db, "hold each event of a kept change", `create trigger hold_kept_event before insert on going_run_events for each row
		when (new.name = 'row' and new.data->>'state' = 'kept') execute function hold_kept_event()`)
	holder, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(158809)`); err != nil {
		t.Fatal(err)
	}
	kept := make(chan error, 2)
	for _, landing := range landings[2:] {
		go func() { kept <- keep(landing) }()
	}
	testwait.Eventually(t, "both refused Undos to wait", func() bool {
		var waiting int
		if err := w.db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a refused Undo to be kept", kept); err != nil {
			t.Errorf("a refused Undo beside another was not kept: %v", err)
		}
	}
	var rows []int
	for _, event := range w.rowsAndEnd(t, path) {
		if event.State == "kept" {
			rows = append(rows, event.Row)
		}
	}
	if slices.Sort(rows); !slices.Equal(rows, []int{0, 1, 2, 3}) {
		t.Errorf("the events tell that the changes %v were kept, want all four", rows)
	}
}

func TestTheEndOfARunKeepsItsStateWithoutAReasonThatNamesAHiddenIssue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	token := w.ferryToken(t)
	hidden, open := "CALL_FAILED: could not read "+private, "CALL_FAILED: could not read "+issue
	paths := map[string]string{hidden: w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})}
	client, lease := e4Lease(t, w.server, strings.TrimPrefix(paths[hidden], commandBarRuns+"/"))
	end := func(run, lease, reason string) {
		t.Helper()
		if err := client.End(t.Context(), agentwire.EndRequest{Run: run, LeaseToken: lease,
			State: agentwire.StateFailed, Reason: agentwire.CodeCallFailed}); err != nil {
			t.Fatalf("end the run: %v", err)
		}
		seedExec(t, w.db, "let the stored reason name the issue",
			`update going_runs set stop_reason = $2 where id = $1::uuid`, run, reason)
		seedExec(t, w.db, "let the stored end event name the issue",
			`update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
			where run_id = $1::uuid and name = 'end'`, run, reason)
	}
	end(lease.Run, lease.LeaseToken, hidden)
	paths[open] = w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
	if err != nil || claim.Run == nil {
		t.Fatalf("claim the second run: %+v, %v", claim, err)
	}
	end(claim.Run.ID, claim.Run.LeaseToken, open)

	check := func(reader string, handler http.Handler, token, reason string) {
		t.Helper()
		var res *httptest.ResponseRecorder
		if token == "" {
			res = dispatchRequest(t, handler, http.MethodGet, paths[reason], nil, "")
		} else {
			res = agentRequest(t, handler, http.MethodGet, paths[reason], nil, token)
		}
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		if run.State != "failed" || run.StopReason == nil || *run.StopReason != unknownEndWords || strings.Contains(res.Body.String(), reason) {
			t.Errorf("%s reads a run that ended with %q as %s, want failed with the reason %q", reader, reason, res.Body, unknownEndWords)
		}
		want := map[string]any{"state": "failed", "offers": []any{}, "reason": unknownEndWords}
		events := replayEvents(t, handler, paths[reason], token, "")
		var last map[string]any
		if data, ok := strings.CutPrefix(events[len(events)-1], "end "); !ok || json.Unmarshal([]byte(data), &last) != nil ||
			!goingplan.SameValue(commandJSON(t, last), commandJSON(t, want)) {
			t.Errorf("%s replays the end of a run that ended with %q as %q, want %v", reader, reason, events, want)
		}
	}
	for _, reason := range []string{hidden, open} {
		check("alice", w.alice, "", reason)
		check("a token for "+commandWitnessProject+" alone", w.handler, token, reason)
	}
	w.leaveVault(t, private)
	for _, reason := range []string{hidden, open} {
		check("alice, who lost VAULT,", w.alice, "", reason)
	}
}

func TestASavedUndoRefusalNamesNoIssueThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	w.server.deps.ParentStatusRule = ParentStatusRule{projects: []string{commandWitnessProject}}
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	requireCommandStatus(t, "close the ferry work", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "done"}, ""), http.StatusOK)
	path := w.carryOutAll(t, "reopen the ferry work", agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: commandJSON(t, map[string]any{"issue": issue, "status": "todo"})})
	requireCommandStatus(t, "put the open vault work under the ferry work", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+private, map[string]any{"parent": issue}, ""), http.StatusOK)
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		if key != "" {
			req.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		res := httptest.NewRecorder()
		w.alice.ServeHTTP(res, req)
		return res
	}
	told := func(res *httptest.ResponseRecorder) string {
		t.Helper()
		requireCommandStatus(t, "undo the run", res, http.StatusOK)
		line := undoLineOf(t, decodeBody[goingplan.Undo](t, res), 0)
		if len(line.Fields) != 1 || line.Fields[0].OK {
			t.Fatalf("the Undo answers %+v, want one change that was kept", line)
		}
		return line.Fields[0].Message
	}
	const fixed = "kept; Dispatch refused to reverse it"
	whole := told(send("before"))
	if !strings.HasPrefix(whole, fixed+": ") || !strings.Contains(whole, private) {
		t.Fatalf("control: the Undo says %q, want the refusal that names %s", whole, private)
	}
	if again := send("before"); !replayed(again) || told(again) != whole {
		t.Fatalf("control: the same key answers %s, want the first answer", again.Body)
	}

	w.leaveVault(t, private)
	if got := told(send("")); got != fixed {
		t.Errorf("after alice lost VAULT a repeat Undo says %q, want %q", got, fixed)
	}
	if res := send("before"); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the first key answers HTTP %d %s, want 404", res.Code, res.Body)
	}
	if got := told(send("after")); got != fixed {
		t.Errorf("after alice lost VAULT an Undo under a new key says %q, want %q", got, fixed)
	}
	if again := send("after"); !replayed(again) || told(again) != fixed {
		t.Errorf("the new key answers %s again, want its first answer", again.Body)
	}

	seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
	if got := told(send("")); got != whole {
		t.Errorf("once alice reads VAULT again a repeat Undo says %q, want %q", got, whole)
	}
	if again := send("after"); !replayed(again) || told(again) != fixed {
		t.Errorf("once alice reads VAULT again the new key answers %s, want its first answer", again.Body)
	}
}

func TestThePlanInTheReadOfARunHoldsNoWordsThatNameAHiddenIssueOrProject(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	token := w.ferryToken(t)
	path := w.carryOutAll(t, "rename it", e4Rename(t, issue, "Renamed ferry work"))
	run := strings.TrimPrefix(path, commandBarRuns+"/")
	summary, refusal := "Rename "+issue+" as "+private+" asks", "VAULT takes no change today."
	seedExec(t, w.db, "let the summary name the vault issue", `update going_plans set summary = $2 where run_id = $1::uuid`, run, summary)
	seedExec(t, w.db, "let the change be refused", `update going_plan_rows set state = 'failed' where run_id = $1::uuid`, run)
	seedExec(t, w.db, "let the refusal name the vault project", `update going_plan_landings set effect = null,
		answer = jsonb_set(answer, '{body}', $2::jsonb) where run_id = $1::uuid`, run, string(commandJSON(t, []byte(commandJSON(t, map[string]string{"message": refusal})))))
	check := func(reader string, res *httptest.ResponseRecorder, wantSummary, wantReason string) {
		t.Helper()
		requireCommandStatus(t, "read the plan", res, http.StatusOK)
		plan := decodeBody[goingplan.Plan](t, res)
		if plan.Summary != wantSummary || len(plan.Rows) != 1 || plan.Rows[0].Reason != wantReason {
			t.Errorf("%s reads the plan %s, want the summary %q and the reason %q", reader, res.Body, wantSummary, wantReason)
		}
	}
	check("control: alice", dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, ""), summary, refusal)
	check("a token for "+commandWitnessProject+" alone", agentRequest(t, w.handler, http.MethodGet, path+"/plan", nil, token),
		"Changes to issues", "Dispatch refused this change.")
	w.leaveVault(t, private)
	check("alice, who lost VAULT,", dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, ""),
		"Changes to issues", "Dispatch refused this change.")
}

func TestAKeptPlanReviewIsNotReplayedOnceItsSummaryNamesAHiddenIssue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	path, _ := w.propose(t, "rename it", e4Rename(t, issue, "Renamed ferry work"))
	summary := "Rename " + issue + " as " + private + " asks"
	seedExec(t, w.db, "let the summary name the vault issue", `update going_plans set summary = $2 where run_id = $1::uuid`,
		strings.TrimPrefix(path, commandBarRuns+"/"), summary)
	plan := w.readPlan(t, path)
	first := w.approveUnderKey(t, path, plan, "approve")
	requireCommandStatus(t, "approve the plan", first, http.StatusOK)
	again := w.approveUnderKey(t, path, plan, "approve")
	requireCommandStatus(t, "approve the plan again", again, http.StatusOK)
	if got := decodeBody[goingplan.Plan](t, again).Summary; !replayed(again) || got != summary {
		t.Fatalf("control: the same key answers the summary %q (replayed %t), want %q", got, replayed(again), summary)
	}
	w.leaveVault(t, private)
	if res := w.approveUnderKey(t, path, plan, "approve"); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the same key answers HTTP %d %s, want 404", res.Code, res.Body)
	}
}

func TestThePlanOfARunNamesNoIssueInItsOwnRowsThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	title := "Rename for " + private
	path, _ := w.propose(t, "rename it", e4Rename(t, issue, title))
	control := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read the plan", control, http.StatusOK)
	if !strings.Contains(control.Body.String(), title) {
		t.Fatalf("control: alice reads the plan %s, want the new title %q in it", control.Body, title)
	}
	w.leaveVault(t, private)
	if plan := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, ""); plan.Code != http.StatusNotFound ||
		strings.Contains(plan.Body.String(), private) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404 that names no issue", plan.Code, plan.Body)
	}
	res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
	requireCommandStatus(t, "read the run", res, http.StatusOK)
	body := res.Body.String()
	if run := decodeBody[goingRunWithPlan](t, res); run.Plan != nil || strings.Contains(body, private) {
		t.Errorf("after alice lost VAULT the run reads %s, want it without the plan", body)
	}
}

func TestThePlanOfARunNamesNoIssueInTheOldValuesOfItsRowsThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	private := w.vaultIssue(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Prior title for "+private)
	path, client := w.propose(t, "rename it", e4Rename(t, issue, "Plain replacement"))
	plan := w.readPlan(t, path)
	const key = "old-values"
	first := w.approveUnderKey(t, path, plan, key)
	requireCommandStatus(t, "approve the rename", first, http.StatusOK)
	if !strings.Contains(first.Body.String(), private) {
		t.Fatalf("control: the review answers %s, want the old title that names %s in it", first.Body, private)
	}
	applyCommandRows(t, client, plan.Run, []int{0})
	w.leaveVault(t, private)
	if res := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, ""); res.Code != http.StatusNotFound ||
		strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404 that names no issue", res.Code, res.Body)
	}
	if res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""); strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the run reads HTTP %d %s, want it without the old title", res.Code, res.Body)
	}
	if res := w.approveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), private) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, replayed(res))
	}
	for range 2 {
		undo := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		undo.Header.Set(contracts.IdempotencyKeyHeader, key+"-undo")
		res := httptest.NewRecorder()
		w.alice.ServeHTTP(res, undo)
		if strings.Contains(res.Body.String(), private) {
			t.Errorf("after alice lost VAULT the undo answers HTTP %d %s (replayed %t), want no old title", res.Code, res.Body, replayed(res))
		}
	}
}

func TestAKeptPlanReviewIsNotReplayedOnceItsTitlesNameAnIssueItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	path, _ := w.propose(t, "rename it", e4Rename(t, issue, "Renamed ferry work"))
	plan := w.readPlan(t, path)
	const key = "kept-titles"
	requireCommandStatus(t, "approve the plan", w.approveUnderKey(t, path, plan, key), http.StatusOK)
	var kept struct {
		Body   map[string]json.RawMessage
		Titles map[string]string
	}
	if err := json.Unmarshal([]byte(storedText(t, w.db, "the kept review", `select convert_from(response, 'UTF8') from request_keys where idempotency_key = $1`, key)), &kept.Body); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(kept.Body["titles"], &kept.Titles); err != nil || kept.Titles[issue] == "" {
		t.Fatalf("control: the kept review holds the titles %s (%v), want %s's in them", kept.Body["titles"], err, issue)
	}
	title := storedText(t, w.db, "the vault issue's title", titleOfIssue, private)
	kept.Titles[private] = title
	kept.Body["titles"] = commandJSON(t, kept.Titles)
	seedExec(t, w.db, "keep a title of the vault issue in the review", `update request_keys set response = $2 where idempotency_key = $1`,
		key, []byte(commandJSON(t, kept.Body)))
	if res := w.approveUnderKey(t, path, plan, key); res.Code != http.StatusOK || !replayed(res) || !strings.Contains(res.Body.String(), title) {
		t.Fatalf("control: the kept review answers HTTP %d %s (replayed %t), want the vault issue's title in it", res.Code, res.Body, replayed(res))
	}
	w.leaveVault(t, private)
	if res := w.approveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, replayed(res))
	}
}

const unknownEndWords = "The agent ended this run for a reason that Dispatch does not know."

func TestTheEndOfARunTellsItsReaderOnlyWordsDispatchWrote(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	const told = "upstream transport failure: diagnostic-marker-419"
	for _, row := range []struct{ reason, want string }{
		{told, unknownEndWords},
		{agentwire.CodeCallFailed, "CALL_FAILED: the agent could not finish this run"},
	} {
		path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			State: agentwire.StateFailed, Reason: row.reason}); err != nil {
			t.Fatalf("the worker ended the run with the reason %q, and Dispatch answered %v", row.reason, err)
		}
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the ended run", res, http.StatusOK)
		body := res.Body.String()
		run := decodeBody[goingRunWithPlan](t, res)
		events := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
		if run.State != "failed" || run.StopReason == nil || *run.StopReason != row.want || !strings.Contains(events, "end ") {
			t.Errorf("after an end with the reason %q the run reads %s and replays %q, want it failed with the reason %q",
				row.reason, body, events, row.want)
		}
		if strings.Contains(body, told) || strings.Contains(events, told) {
			t.Errorf("the worker's own words reached the reader: the run reads %s and replays %q", body, events)
		}
	}
}

func TestTheEndOfARunTakesNoReasonThatNamesAProjectInTheWorkersWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	private := w.vaultIssue(t)
	path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
	client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
	const told = "CALL_FAILED: could not read vault"
	if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		State: agentwire.StateFailed, Reason: told}); err != nil {
		t.Fatalf("the worker ended the run with words that name a project in lower case, and Dispatch answered %v", err)
	}
	w.leaveVault(t, private)
	res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
	requireCommandStatus(t, "read the ended run", res, http.StatusOK)
	body := res.Body.String()
	run := decodeBody[goingRunWithPlan](t, res)
	events := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
	if run.State != "failed" || run.StopReason == nil || *run.StopReason != unknownEndWords {
		t.Errorf("the run reads %s, want it failed with the reason %q", body, unknownEndWords)
	}
	if strings.Contains(body, told) || strings.Contains(events, told) {
		t.Errorf("the words of the worker reached a reader who lost VAULT: the run reads %s and replays %q", body, events)
	}
}

func TestAnEventOfARunCarriesOnlyANameDispatchKnows(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	private := w.vaultIssue(t)
	path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	client, lease := e4Lease(t, w.server, id)
	working := commandJSON(t, map[string]string{"state": "working"})
	var refusal *agentwire.Error
	if _, err := client.Frames(t.Context(), agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		Frames: []agentwire.Frame{{Name: private, Data: working}}}); !errors.As(err, &refusal) {
		t.Errorf("a worker's frame named %s was taken: %v", private, err)
	}
	var stored int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Errorf("the run holds %d events after the worker's frame, want none", stored)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	w.tell(t, path, goingrun.Frame{Name: private, Data: working}, calledFrame(t, "Read the login bugs"))
	told := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
	if !strings.Contains(told, "Read the login bugs") {
		t.Fatalf("control: the replay tells %q, want the event whose name Dispatch knows in it", told)
	}
	if strings.Contains(told, private) {
		t.Errorf("the replay tells %q, want no event named %s", told, private)
	}
}

func (w commandWitness) readThrough(t *testing.T, path, result string) {
	t.Helper()
	seedExec(t, w.db, "keep a tool result of the run", `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 90, $2, jsonb_build_object('result', $3::text), 'Read an issue')`,
		strings.TrimPrefix(path, commandBarRuns+"/"), agentwire.StepTool, result)
}

func TestTheWordsOfARunReachOnlyAReaderWhoStillSeesWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	seedExec(t, w.db, "name the private project", `update projects set name = 'Quiet observatory' where key = 'VAULT'`)
	seedExec(t, w.db, "title the private issue", `update issues set title = 'Unannounced moon launch' where key = $1`, private)
	read := func(key string) string {
		res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
		requireCommandStatus(t, "alice reads "+key, res, http.StatusOK)
		return res.Body.String()
	}
	hidden, visible := read(private), read(issue)
	replied := func(result, reply string) string {
		path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		w.readThrough(t, path, result)
		if _, err := client.Frames(t.Context(), agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			Frames: []agentwire.Frame{{Name: "call", Data: commandJSON(t, map[string]string{"label": "Read the issue"})},
				{Name: "reply", Data: commandJSON(t, map[string]string{"text": reply})}}}); err != nil {
			t.Fatal(err)
		}
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	told := func(path string) (run, events string) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		return res.Body.String(), strings.Join(append(replayEvents(t, w.alice, path, "", ""), replayEvents(t, w.alice, path, "", "1")...), "\n")
	}
	paths := map[string]string{}
	for _, reply := range []string{"Read vault", "Read VaUlT", "Read Quiet observatory", "Read Unannounced moon launch"} {
		paths[reply] = replied(hidden, reply)
	}
	const kept = "Read the ferry work"
	paths[kept] = replied(visible, kept)
	for reply, path := range paths {
		if run, events := told(path); !strings.Contains(run, reply) || !strings.Contains(events, reply) {
			t.Fatalf("control: the run reads %s and replays %q, want %q in both", run, events, reply)
		}
	}
	w.leaveVault(t, private)
	for reply, path := range paths {
		run, events := told(path)
		if shown := strings.Contains(run, reply) || strings.Contains(events, reply); shown != (reply == kept) {
			t.Errorf("after alice lost VAULT the run reads %s and replays %q; want %q in them only where the run read nothing of VAULT", run, events, reply)
		}
	}
}

func TestThePlanOfARunIsWithheldFromAReaderWhoLostWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	seedExec(t, w.db, "title the private issue", `update issues set title = 'Unannounced moon launch' where key = $1`, private)
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+private, nil, "")
	requireCommandStatus(t, "alice reads "+private, res, http.StatusOK)
	const title = "Ferry work after the Unannounced moon launch"
	path, _ := w.propose(t, "rename it", e4Rename(t, issue, title))
	w.readThrough(t, path, res.Body.String())
	plan := w.readPlan(t, path)
	const key = "read-plan"
	if first := w.approveUnderKey(t, path, plan, key); first.Code != http.StatusOK || !strings.Contains(first.Body.String(), title) {
		t.Fatalf("control: the review answers HTTP %d %s, want the plan with %q", first.Code, first.Body, title)
	}
	w.leaveVault(t, private)
	if res := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, ""); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the plan answers HTTP %d %s, want 404", res.Code, res.Body)
	}
	if res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""); strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the run reads HTTP %d %s, want it without the plan", res.Code, res.Body)
	}
	if res := w.approveUnderKey(t, path, plan, key); res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), title) {
		t.Errorf("after alice lost VAULT the kept review answers HTTP %d %s (replayed %t), want 404", res.Code, res.Body, replayed(res))
	}
}

func TestARepeatedStopOfARunNamesNoIssueThatItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	path, _ := w.propose(t, "rename it", e4Rename(t, issue, "Rename for "+private))
	stop := func() *httptest.ResponseRecorder {
		return keyedRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "", "stop-answer")
	}
	first := stop()
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), private) {
		t.Fatalf("control: the stop answers HTTP %d %s, want the plan that names %s", first.Code, first.Body, private)
	}
	recipients := func(res *httptest.ResponseRecorder) string {
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatalf("read the stop's answer %s: %v", res.Body, err)
		}
		return string(answer["write_recipients"])
	}
	kept := recipients(first)
	if kept == "" {
		t.Fatalf("control: the stop answers %s, want its write_recipients", first.Body)
	}
	w.leaveVault(t, private)
	again := stop()
	if again.Code != http.StatusOK || !replayed(again) || strings.Contains(again.Body.String(), private) {
		t.Errorf("after alice lost VAULT the same stop answers HTTP %d (replayed %t) %s, want the run as she reads it now", again.Code, replayed(again), again.Body)
	}
	if now := recipients(again); now != kept {
		t.Errorf("after alice lost VAULT the same stop answers write_recipients %s, want %s as the first answer had them", now, kept)
	}
	if run := decodeBody[goingRunWithPlan](t, again); run.State != "stopped" || run.Plan != nil {
		t.Errorf("after alice lost VAULT the same stop answers %s, want the stopped run without its plan", again.Body)
	}
}

func TestAStopReasonThatDispatchDidNotWriteReachesNoReader(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	for _, row := range []struct{ stored, want string }{
		{"outside transport diagnostic 731", unknownEndWords},
		{"CALL_FAILED: could not read the ferry list", unknownEndWords},
		{"CALL_FAILED: approved changes 1, 2 and 3 were not made", "CALL_FAILED: approved changes 1, 2 and 3 were not made"},
		{"STOPPED: its person stopped it", "STOPPED: its person stopped it"},
	} {
		path := w.ask(t, goingRunInput{Words: "close the login bugs", Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed}); err != nil {
			t.Fatal(err)
		}
		seedExec(t, w.db, "keep a reason an earlier build wrote", `update going_runs set stop_reason = $2 where id = $1::uuid`, lease.Run, row.stored)
		seedExec(t, w.db, "keep the end event an earlier build wrote", `update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
			where run_id = $1::uuid and name = 'end'`, lease.Run, row.stored)
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the ended run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		events := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
		if run.StopReason == nil || *run.StopReason != row.want || !strings.Contains(events, strconv.Quote(row.want)) {
			t.Errorf("with the stored reason %q the run reads %s and replays %q, want the reason %q in both", row.stored, res.Body, events, row.want)
		}
		if row.want != row.stored && (strings.Contains(res.Body.String(), row.stored) || strings.Contains(events, row.stored)) {
			t.Errorf("the stored reason %q reached the reader: the run reads %s and replays %q", row.stored, res.Body, events)
		}
	}
}

func TestAFailedRunsReasonCarriesNoWordsFromWhatTheRunRead(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	private := w.vaultIssue(t)
	seedExec(t, w.db, "title the private issue", `update issues set title = 'Harbour code 4242' where key = $1`, private)
	source := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+private, nil, "")
	requireCommandStatus(t, "alice reads "+private, source, http.StatusOK)
	const secret, reason = "4242", "MODEL_FAILED: the harbour code is 4242."
	if !strings.Contains(source.Body.String(), secret) {
		t.Fatalf("control: alice reads %s as %s, want %q in it", private, source.Body, secret)
	}
	paths := map[string]string{}
	for _, kept := range []string{"the agent's end", "an earlier build's stored reason"} {
		path := w.ask(t, goingRunInput{Words: "why did the planner fail", Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		w.readThrough(t, path, source.Body.String())
		if err := client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed, Reason: reason}); err != nil {
			t.Fatal(err)
		}
		if kept != "the agent's end" {
			seedExec(t, w.db, "keep a reason an earlier build wrote", `update going_runs set stop_reason = $2 where id = $1::uuid`, lease.Run, reason)
			seedExec(t, w.db, "keep the end event an earlier build wrote", `update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text))
				where run_id = $1::uuid and name = 'end'`, lease.Run, reason)
		}
		paths[kept] = path
	}
	check := func(when string) {
		for kept, path := range paths {
			res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
			requireCommandStatus(t, "read the failed run", res, http.StatusOK)
			run := decodeBody[goingRunWithPlan](t, res)
			events := strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
			if run.State != agentwire.StateFailed || run.StopReason == nil || *run.StopReason != unknownEndWords || !strings.Contains(events, unknownEndWords) {
				t.Errorf("%s, with %s, the run reads %s and replays %q, want it failed with %q in both", when, kept, res.Body, events, unknownEndWords)
			}
			if strings.Contains(res.Body.String(), secret) || strings.Contains(events, secret) {
				t.Errorf("%s, with %s, %q reached the reader: the run reads %s and replays %q", when, kept, secret, res.Body, events)
			}
		}
	}
	check("while alice reads VAULT")
	w.leaveVault(t, private)
	check("after alice lost VAULT")
}

func TestWhatThePlannerWroteFromAReadReachesOnlyAReaderWhoStillSeesIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.vaultIssue(t)
	const title = "Unannounced moon launch"
	seedExec(t, w.db, "title the private issue", `update issues set title = $2 where key = $1`, private, title)
	planner := w.server.changePlanner(ctx)
	readsVault := func(says string) (string, *changeWork) {
		path := w.ask(t, goingRunInput{Words: says, Line: "do"})
		claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "planner-reads"})
		if refusal != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != path {
			t.Fatalf("claim %s: %+v, %v", path, claim, refusal)
		}
		work := &changeWork{a: planner, run: *claim.Run}
		if read, found, err := work.Issue(ctx, private); err != nil || !found || read.Title != title {
			t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want the title %q", private, read, found, err, title)
		}
		return path, work
	}
	replied, replier := readsVault("what is the vault work")
	if err := replier.reply(ctx, "Read "+title); err != nil {
		t.Fatal(err)
	}
	if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: replier.run.ID, LeaseToken: replier.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
	proposed, proposer := readsVault("rename the ferry work")
	request := proposer.request(agentwire.KindPlan)
	request.Proposal = &agentwire.PlanProposal{Summary: "rename it", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Ferry work after the "+title)}}
	if _, refusal := proposer.retried(ctx, request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: proposer.run.ID, LeaseToken: proposer.run.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	told := func(path string, ended bool) (code int, said string) {
		run := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", run, http.StatusOK)
		plan := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
		said = run.Body.String() + "\n" + plan.Body.String()
		if ended {
			said += "\n" + strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
		}
		return plan.Code, said
	}
	if _, said := told(replied, true); !strings.Contains(said, "Read "+title) {
		t.Fatalf("control: the replying run tells %s, want its reply", said)
	}
	if code, said := told(proposed, false); code != http.StatusOK || !strings.Contains(said, title) {
		t.Fatalf("control: the plan answers HTTP %d and the run tells %s, want the plan with %q", code, said, title)
	}
	w.leaveVault(t, private)
	if _, said := told(replied, true); strings.Contains(said, title) {
		t.Errorf("after alice lost VAULT the run whose planner read %s and replied tells %s", private, said)
	}
	if code, said := told(proposed, false); code != http.StatusNotFound || strings.Contains(said, title) {
		t.Errorf("after alice lost VAULT the plan made from a read of %s answers HTTP %d and the run tells %s, want 404 and no %q", private, code, said, title)
	}
}
