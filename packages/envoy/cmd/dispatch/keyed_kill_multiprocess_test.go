//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func setKeyLeaseAge(t *testing.T, database *store.Store, key string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update request_keys set leased_at = clock_timestamp() - make_interval(secs => $2)
		where idempotency_key = $1 and status is null and leased_at is not null
	`, key, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the age of the %s lease: %v, %d affected rows; want one held key", key, err, tag.RowsAffected())
	}
}

const leaseMargin = 10 * time.Second

func TestAKeyedWriteAProcessDiedRunningIsTakenOverOnceItsLeaseLapses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "KIL")
	pair.a.createProject(t, project, "Killed mid-write")
	issue, _ := pair.a.createIssueIn(t, project, "A write a process died running", "spec")
	path := "/api/v1/issues/" + issue + "/comments"
	const body = `{"body":"Made once, whoever makes it."}`
	pair.a.call(t, http.MethodPost, "/api/v1/writes/_test/slow",
		`{"method":"POST","path":"`+path+`","delay_ms":600000}`, http.StatusOK)

	first := make(chan error, 1)
	go func() {
		_, err := pair.a.trySend(http.MethodPost, path, body, asKeyed(dispatchTestLogin, "killed-press"))
		first <- err
	}()
	testwait.Eventually(t, "process A to acquire the unfinished key lease", func() bool {
		var leased bool
		if err := pair.database.Pool.QueryRow(t.Context(), `
			select exists (select from request_keys where idempotency_key = 'killed-press' and status is null and leased_at is not null)
		`).Scan(&leased); err != nil {
			t.Fatal(err)
		}
		return leased
	})
	if err := pair.a.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill process A: %v", err)
	}
	testwait.Receive(t, "the holder process exit", pair.a.Exited)
	if err := testwait.Receive(t, "the interrupted client's result", first); err == nil {
		t.Fatal("the held write's client saw no failure when its process died")
	}

	repeat := func() httpAnswer {
		t.Helper()
		return pair.b.send(t, http.MethodPost, path, body, asKeyed(dispatchTestLogin, "killed-press"))
	}
	answer := repeat()
	if answer.status != http.StatusConflict || !json.Valid(answer.body) || answer.header.Get("Retry-After") != "1" {
		t.Fatalf("a repeat inside the dead run's lease: %v, want 409 %s with Retry-After: 1", answer, contracts.IdempotencyKeyInFlight)
	}
	if answer.code() != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat inside the dead run's lease: code %s, want %s", answer.code(), contracts.IdempotencyKeyInFlight)
	}
	setKeyLeaseAge(t, pair.database, "killed-press", contracts.IdempotencyLease-leaseMargin)
	if answer = repeat(); answer.status != http.StatusConflict || answer.code() != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat %v before the dead run's lease ends: %v, want 409 %s: the key is still the dead run's "+
			"until its %v lease is out", leaseMargin, answer, contracts.IdempotencyKeyInFlight, contracts.IdempotencyLease)
	}
	setKeyLeaseAge(t, pair.database, "killed-press", contracts.IdempotencyLease+time.Second)
	answer = repeat()
	if answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the repeat once the lease lapsed: %v replayed=%q, want the write made by process B", answer,
			answer.header.Get(contracts.IdempotencyReplayedHeader))
	}
	if answer = repeat(); answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("a repeat after the takeover: %v, want the takeover's answer replayed", answer)
	}
	var comments int
	if err := pair.database.Pool.QueryRow(t.Context(),
		`select count(*) from comments where issue_key = $1 and body = 'Made once, whoever makes it.'`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d comments, want the one process B made", comments)
	}
}

func TestARevokeAProcessDiedAfterSendingIsNamedWithNoStatus(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const grant = "33333333-3333-4333-8333-333333333333"
	var revokes atomic.Int64
	revoked := make(chan struct{})
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/grants/"+grant+"/revoke-by-approver" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		if revokes.Add(1) == 1 {
			close(revoked)
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"state":"revoked"}`)
	}))
	t.Cleanup(broker.Close)
	pair := startPair(t, map[string]string{
		"DISPATCH_SERVER_URL":                       multiprocessServerURL,
		"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", "the account's token"),
	})
	const invocation, step = "killed-revoke-invocation", "killed-revoke"
	path := "/api/v2/credential-grants/" + grant
	header := func(key string) http.Header {
		named := asKeyed(dispatchTestLogin, key)
		named.Set(contracts.DispatchInvocationIDHeader, invocation)
		named.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("7", 64))
		return named
	}
	refusals := 0
	requireStep := func(when, state string, status *int) {
		t.Helper()
		refusals++
		refused := pair.b.send(t, http.MethodDelete, "/api/v2/comments/44444444-4444-4444-8444-444444444444", "",
			header(fmt.Sprintf("refused-%d", refusals)))
		if refused.status != http.StatusNotFound {
			t.Fatalf("%s: the later step: %v, want 404", when, refused)
		}
		read := pair.b.send(t, http.MethodGet, "/api/v2/me/invocations/"+invocation, "", asUser(dispatchTestLogin))
		if read.status != http.StatusOK {
			t.Fatalf("%s: the invocation's read: %v, want 200", when, read)
		}
		for where, answer := range map[string]httpAnswer{"a later refusal": refused, "the invocation's read": read} {
			type namedStep struct {
				Key    string `json:"key"`
				State  string `json:"state"`
				Status *int   `json:"status"`
			}
			var body struct {
				Steps   []namedStep `json:"steps"`
				Refused []namedStep `json:"invocation_steps"`
			}
			if err := json.Unmarshal(answer.body, &body); err != nil {
				t.Fatalf("%s: decode %s: %v: %s", when, where, err, answer.body)
			}
			steps := body.Steps
			if apirefusal.IsProblem(answer.header) {
				steps = body.Refused
			}
			steps = slices.DeleteFunc(steps, func(named namedStep) bool { return named.Key != step })
			if want := []namedStep{{Key: step, State: state, Status: status}}; !reflect.DeepEqual(steps, want) {
				t.Errorf("%s: %s does not name the revoke once as %s with the status it has: %s", when, where, state, answer.body)
			}
		}
	}

	first := make(chan error, 1)
	go func() {
		_, err := pair.a.trySend(http.MethodDelete, path, "", header(step))
		first <- err
	}()
	testwait.Receive(t, "the broker to revoke the grant and hold its answer", revoked)
	pair.a.kill(t)
	if err := testwait.Receive(t, "the interrupted client's result", first); err == nil {
		t.Fatal("the held revoke's client saw no failure when its process died")
	}
	requireStep("inside the dead process's lease", "in_flight", nil)

	var physical string
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `
		select physical_key from request_invocation_steps where step_key = $1
	`, step).Scan(&physical); err != nil {
		t.Fatalf("read the revoke's stored key: %v", err)
	}
	setKeyLeaseAge(t, pair.database, physical, contracts.IdempotencyLease+time.Second)
	requireStep("after the dead process's lease", "recovered", nil)

	if answer := pair.b.send(t, http.MethodDelete, path, "", header(step)); answer.status != http.StatusNoContent {
		t.Fatalf("B's repeat of the revoke: %v, want 204", answer)
	}
	if got := revokes.Load(); got != 2 {
		t.Fatalf("the broker took %d revokes, want the dead process's and B's", got)
	}
	status := http.StatusNoContent
	requireStep("after B's repeat", "answered", &status)
}

func TestIssueStateReasonSurvivesAProcessKilledBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"plain", "invocation"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			pair := startPair(t, nil)
			project := uniqueProjectKey(t, "KSR")
			pair.a.createProject(t, project, "A committed reason survives its writer")
			issue, _ := pair.a.createIssueIn(t, project, "Recover the original close answer", "No pending decisions.")
			beforeSeq := latestSeq(t, pair, issue)
			path := "/api/v2/issues/" + issue + "/state"
			const key = "killed-state-reason"
			const reason = "The work and its verification are complete."
			const body = `{"state":"done","reason":"The work and its verification are complete."}`
			header := asKeyed(dispatchTestLogin, key)
			const invocationID = "killed-state-invocation"
			const invocationDigest = "7352735273527352735273527352735273527352735273527352735273527352"
			if mode == "invocation" {
				header.Set("Dispatch-Invocation-Id", invocationID)
				header.Set("Dispatch-Invocation-Digest", invocationDigest)
			}

			ctx := testwait.Context(t)
			if _, err := pair.database.Pool.Exec(ctx, `
				create function hold_issue_state_answer() returns trigger language plpgsql as $$
				begin
					perform pg_advisory_xact_lock(7352, 1);
					return new;
				end $$;
				create trigger hold_issue_state_answer before update of status on request_keys
				for each row when (old.status is null and new.status is not null and new.path = '`+path+`')
				execute function hold_issue_state_answer();
			`); err != nil {
				t.Fatalf("install the answer-settlement gate: %v", err)
			}
			gate, err := pair.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the answer-settlement gate: %v", err)
			}
			t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(7352, 1)`); err != nil {
				t.Fatalf("hold the answer-settlement gate: %v", err)
			}
			var gatePID int32
			if err := gate.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
				t.Fatal(err)
			}

			type result struct {
				answer httpAnswer
				err    error
			}
			first := make(chan result, 1)
			go func() {
				answer, err := pair.a.trySend(http.MethodPut, path, body, header)
				first <- result{answer: answer, err: err}
			}()
			waiting := testwait.Until(t, "A's answer settlement to wait on the advisory gate", func() ([]int32, bool) {
				select {
				case early := <-first:
					t.Fatalf("PUT %s returned before answer settlement reached the gate: %v, error %v; want a committed state and reason awaiting its answer",
						path, early.answer, early.err)
				default:
				}
				var pids []int32
				if err := pair.database.Pool.QueryRow(ctx, `
					select array(
						select a.pid from pg_stat_activity a join pg_locks l on l.pid = a.pid
						where a.datname = current_database() and l.locktype = 'advisory'
						  and not l.granted and l.classid = 7352 and l.objid = 1 and l.objsubid = 2
						  and $1 = any(pg_blocking_pids(a.pid))
						order by a.pid
					)
				`, gatePID).Scan(&pids); err != nil {
					t.Fatalf("identify the answer-settlement backend: %v", err)
				}
				return pids, len(pids) > 0
			})
			if len(waiting) != 1 {
				t.Fatalf("backends waiting on the answer-settlement gate = %v, want exactly A's statement", waiting)
			}

			committed := readKilledIssueState(t, pair, path, issue, beforeSeq)
			if !committed.unanswered || !committed.marked || committed.attempt != 1 {
				t.Fatalf("before the kill: unanswered=%t committed=%t attempt=%d; want the first business commit with no stored status, headers or response",
					committed.unanswered, committed.marked, committed.attempt)
			}
			original := requireKilledIssueStateCommit(t, committed, issue, beforeSeq, reason)
			if mode == "plain" {
				if committed.key != key {
					t.Fatalf("plain key stored as %q, want %q", committed.key, key)
				}
			} else {
				var generation, physical string
				if err := pair.database.Pool.QueryRow(ctx, `
					select i.generation::text, s.physical_key
					from request_invocations i join request_invocation_steps s
					  on (s.login, s.generation) = (i.login, i.generation)
					where i.invocation_id = $1 and i.digest = $2 and s.step_key = $3
				`, invocationID, invocationDigest, key).Scan(&generation, &physical); err != nil {
					t.Fatalf("read the committed invocation step: %v", err)
				}
				if physical != committed.key || physical != "/"+generation+"/"+key {
					t.Fatalf("invocation step stored as %q, committed key %q, generation %q; want its generation-scoped address",
						physical, committed.key, generation)
				}
			}

			pair.a.kill(t)
			terminateBackend(t, pair, waiting[0])
			if interrupted := testwait.Receive(t, "the killed request's client failure", first); interrupted.err == nil {
				t.Fatalf("the killed request received an answer: %v", interrupted.answer)
			}
			afterKill := readKilledIssueState(t, pair, path, issue, beforeSeq)
			if !afterKill.unanswered || !reflect.DeepEqual(afterKill, committed) {
				t.Fatalf("terminating A and its orphaned statement changed the durable state:\nbefore %+v\nafter %+v", committed, afterKill)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatalf("release the gate after the orphaned statement is gone: %v", err)
			}
			setKeyLeaseAge(t, pair.database, committed.key, contracts.IdempotencyLease+time.Second)

			for range 2 {
				answer := pair.b.send(t, http.MethodPut, path, body, header)
				if answer.status != http.StatusOK || answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" ||
					answer.header.Get(contracts.IdempotencyKeyHeader) != key {
					t.Fatalf("B's repeat = %v, replayed %q, key %q; want recovered 200 with the original public key", answer,
						answer.header.Get(contracts.IdempotencyReplayedHeader), answer.header.Get(contracts.IdempotencyKeyHeader))
				}
				var got, want map[string]any
				if err := json.Unmarshal(answer.body, &got); err != nil {
					t.Fatalf("decode B's completed answer: %v: %s", err, answer.body)
				}
				if err := json.Unmarshal(original, &want); err != nil {
					t.Fatalf("decode the pre-kill completed answer: %v: %s", err, original)
				}
				delete(got, "write_recipients")
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("B's canonical answer = %s, want the original completed answer %s", answer.body, original)
				}
			}
			afterReplay := readKilledIssueState(t, pair, path, issue, beforeSeq)
			requireKilledIssueStateCommit(t, afterReplay, issue, beforeSeq, reason)
			if afterReplay.sequence != committed.sequence || !afterReplay.closedAt.Equal(committed.closedAt) ||
				!bytes.Equal(afterReplay.notes, committed.notes) || !bytes.Equal(afterReplay.events, committed.events) ||
				!bytes.Equal(afterReplay.recovery, committed.recovery) || afterReplay.attempt != committed.attempt {
				t.Fatalf("B's recovery repeated business work:\nbefore %+v\nafter %+v", committed, afterReplay)
			}

			history := pair.b.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=200", "", http.StatusOK)
			var events []json.RawMessage
			if err := json.Unmarshal(history, &events); err != nil {
				t.Fatalf("decode the real issue-event response: %v: %s", err, history)
			}
			var captured []json.RawMessage
			for _, raw := range events {
				var event struct {
					Seq  int    `json:"seq"`
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				if event.Seq > beforeSeq && (event.Type == "issue.closed" || event.Type == "issue.updated") {
					captured = append(captured, raw)
				}
			}
			pairJSON, err := json.Marshal(captured)
			if err != nil || len(captured) != 2 {
				t.Fatalf("capture the real close event pair: %v, %d events: %s", err, len(captured), history)
			}
			t.Logf("ISSUE_STATE_REASON_EVENT_PAIR %s %s", mode, pairJSON)
			if directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); directory != "" {
				output := filepath.Join(directory, "issue-state-reason-"+mode+".json")
				if err := os.WriteFile(output, pairJSON, 0o600); err != nil {
					t.Fatalf("write the captured event pair: %v", err)
				}
				t.Logf("captured event pair: %s", output)
			}
		})
	}
}

type killedIssueState struct {
	key                     string
	attempt, sequence       int
	unanswered, marked      bool
	status                  string
	closedAt                time.Time
	recovery, notes, events json.RawMessage
}

func readKilledIssueState(t *testing.T, pair *dispatchPair, path, issue string, beforeSeq int) killedIssueState {
	t.Helper()
	var state killedIssueState
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `
		select k.idempotency_key, k.attempt,
		       k.status is null and k.headers is null and k.response is null,
		       k.committed_at is not null, k.recovery, i.status, i.last_seq, i.closed_at,
		       coalesce((select jsonb_agg(jsonb_build_object(
		           'id', m.id, 'body', m.body, 'author', m.author, 'target', m.target, 'in_reply_to', m.in_reply_to)
		           order by m.id) from messages m where m.issue_key = i.key), '[]'::jsonb),
		       coalesce((select jsonb_agg(jsonb_build_object(
		           'id', e.id, 'seq', e.seq, 'type', e.type, 'payload', e.payload)
		           order by e.seq) from events e where e.issue_key = i.key and e.seq > $3
		           and e.type in ('issue.closed', 'issue.updated')), '[]'::jsonb)
		from request_keys k join issues i on i.key = $2 where k.path = $1
	`, path, issue, beforeSeq).Scan(&state.key, &state.attempt, &state.unanswered, &state.marked, &state.recovery,
		&state.status, &state.sequence, &state.closedAt, &state.notes, &state.events); err != nil {
		t.Fatalf("read the committed state, reason and recovery: %v", err)
	}
	return state
}

func requireKilledIssueStateCommit(t *testing.T, state killedIssueState, issue string, beforeSeq int, reason string) json.RawMessage {
	t.Helper()
	var point struct {
		Finished bool            `json:"finished"`
		Answer   json.RawMessage `json:"answer"`
		Sweeps   []struct {
			Issue string      `json:"issue"`
			Actor model.Actor `json:"actor"`
		} `json:"sweeps"`
	}
	if err := json.Unmarshal(state.recovery, &point); err != nil || !point.Finished || len(point.Answer) == 0 ||
		len(point.Sweeps) != 1 || point.Sweeps[0].Issue != issue || point.Sweeps[0].Actor.Kind != "user" ||
		point.Sweeps[0].Actor.ID != dispatchTestLogin {
		t.Fatalf("completed state recovery = %s (%v), want the original answer and this caller's close-sweep metadata", state.recovery, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(state.recovery, &fields); err != nil {
		t.Fatal(err)
	}
	if _, messageRecovery := fields["message_id"]; messageRecovery {
		t.Fatalf("the reason bound a separate message recovery: %s", state.recovery)
	}
	var answer struct {
		Issue   model.Issue `json:"issue"`
		Changed []struct {
			Key             string       `json:"key"`
			Status          string       `json:"status"`
			PreviousLastSeq int          `json:"previous_last_seq"`
			Issue           *model.Issue `json:"issue"`
		} `json:"changed"`
	}
	if err := json.Unmarshal(point.Answer, &answer); err != nil {
		t.Fatalf("decode the completed answer: %v: %s", err, point.Answer)
	}
	if state.status != "done" || answer.Issue.Key != issue || answer.Issue.Status != "done" ||
		answer.Issue.LastSeq != state.sequence || answer.Issue.ClosedAt == nil || !answer.Issue.ClosedAt.Equal(state.closedAt) ||
		len(answer.Changed) != 1 {
		t.Fatalf("durable issue and completed answer disagree: state=%+v answer=%s", state, point.Answer)
	}
	change := answer.Changed[0]
	if change.Key != issue || change.Status != "done" || change.PreviousLastSeq != beforeSeq ||
		change.Issue == nil || !reflect.DeepEqual(*change.Issue, answer.Issue) {
		t.Fatalf("completed change = %+v, want the original move and the final issue snapshot", change)
	}
	var notes []struct {
		Body      string          `json:"body"`
		Author    model.Actor     `json:"author"`
		Target    json.RawMessage `json:"target"`
		InReplyTo json.RawMessage `json:"in_reply_to"`
	}
	if err := json.Unmarshal(state.notes, &notes); err != nil || len(notes) != 1 || notes[0].Body != reason ||
		notes[0].Author.Kind != "user" || notes[0].Author.ID != dispatchTestLogin ||
		string(notes[0].Target) != "null" || string(notes[0].InReplyTo) != "null" {
		t.Fatalf("durable reason messages = %s (%v), want one ordinary untargeted caller-authored reason", state.notes, err)
	}
	var events []struct {
		ID      int64                      `json:"id"`
		Seq     int                        `json:"seq"`
		Type    string                     `json:"type"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(state.events, &events); err != nil || len(events) != 2 {
		t.Fatalf("durable state events = %s (%v), want one close and its supplemental update", state.events, err)
	}
	for index, event := range events {
		wantType := "issue.closed"
		if index == 1 {
			wantType = "issue.updated"
		}
		var snapshot model.Issue
		var gotReason string
		payload, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &snapshot); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(event.Payload["reason"], &gotReason); err != nil {
			t.Fatalf("read %s's reason: %v", event.Type, err)
		}
		if event.Type != wantType || event.Seq <= beforeSeq || event.Seq > state.sequence ||
			snapshot.Key != issue || snapshot.Status != "done" || snapshot.LastSeq != event.Seq ||
			snapshot.ClosedAt == nil || !snapshot.ClosedAt.Equal(state.closedAt) || gotReason != reason {
			t.Fatalf("state event %d = %s, want %s with its own sequence, reason and final closed_at", index, payload, wantType)
		}
		if index == 1 {
			if event.ID == events[0].ID || event.Seq <= events[0].Seq || string(event.Payload["changed"]) != "[]" {
				t.Fatalf("supplemental event = %+v, want a distinct event with explicit changed:[]", event)
			}
			if _, marked := event.Payload["write_id"]; marked {
				t.Fatal("the supplemental update carries a second marked-write identity")
			}
		}
	}
	return point.Answer
}
