package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTurnOutcomeReplaysStoredCountAfterDaemonRestart(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{holdAPIPort: true}, nil, "outcome-replay")
	issue := rig.issues[0]
	observer := outcomeObserver(t, rig)
	first := outcomeRequestOf(t, rig, issue, observer)
	first.Outcome = claim.TurnRefused
	first.HTTPStatus = http.StatusTooManyRequests
	wantOutcomeAnswer(t, testwait.Receive(t, "the first turn outcome", postOutcome(t, rig, first)), 1, false)
	assertOutcomeReplayAfterRestart(t, rig, observer, first)
}

func assertOutcomeReplayAfterRestart(t *testing.T, rig *idleWakeRig, observer *pgx.Conn, first claim.TurnOutcomeRequest) {
	t.Helper()
	clean := claim.TurnOutcomeRequest{
		AgentCaller: first.AgentCaller, Generation: first.Generation, Sequence: first.Sequence + 1, Outcome: claim.TurnClean,
	}
	wantOutcomeAnswer(t, testwait.Receive(t, "the later clean turn to reset the refusal count", postOutcome(t, rig, clean)), 0, false)

	rig.restart()
	assertOutcomeCallerStillCurrent(t, observer, first)
	wantOutcomeAnswer(t, testwait.Receive(t, "the first turn's replay after restart", postOutcome(t, rig, first)), 1, false)
	wantOutcomeReceipt(t, observer, first, 1, false)
	wantOutcomeReceipt(t, observer, clean, 0, false)
}

func TestTurnOutcomeRollsBackStagedReofferAndRetries(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{holdAPIPort: true}, nil, "outcome-reoffer")
	issue := rig.issues[0]
	observer := outcomeObserver(t, rig)
	report := outcomeRequestOf(t, rig, issue, observer)
	report.Outcome, report.Unprompted, report.HTTPStatus = claim.TurnRefused, true, http.StatusTooManyRequests
	type completion struct {
		Session                          string
		IssueGeneration, Entry, Revision int64
		Phase, Assignment                string
		Pending, Queued                  bool
	}
	var done completion
	testwait.WithinPolling(t, 20*time.Second, 25*time.Millisecond, "the worker to finish its phase assignment and the start row to leave the outbox", func() bool {
		var c completion
		err := observer.QueryRow(t.Context(), `select completed_phase_session, completed_phase_generation,
			completed_phase_name, completed_phase_entry, completed_phase_revision, work_revision_op,
			exists (select from pending_task_deliveries where claim_token = c.token),
			exists (select from outbox where issue = c.issue and kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = c.role)
			from claims c where token = $1`, string(report.ClaimToken)).Scan(&c.Session, &c.IssueGeneration,
			&c.Phase, &c.Entry, &c.Revision, &c.Assignment, &c.Pending, &c.Queued)
		if err != nil {
			t.Fatal(err)
		}
		done = c
		return c.Session == report.SessionID && c.Revision > 0 && c.IssueGeneration > 0 && c.Phase != "" && !c.Pending && !c.Queued
	})
	var ok bool
	report.Carried, ok = strings.CutPrefix(done.Assignment, fmt.Sprintf("assignment:%d:", done.IssueGeneration))
	prompts := rig.agents.prompts(issue.key, string(issue.role))
	if !ok || report.Carried == "" || !slices.ContainsFunc(prompts, func(p idleRigMessage) bool {
		return p.Delivery == report.Carried && p.Session == report.SessionID && p.ID != ""
	}) {
		t.Fatalf("completed work revision %d has operation %q, want the delivered phase assignment for this session", done.Revision, done.Assignment)
	}

	rig.restart()
	assertOutcomeCallerStillCurrent(t, observer, report)
	recordOutboxWrites(t, rig.pool)
	predicate := reofferPredicate("", issue, done.Phase, done.IssueGeneration, done.Entry)
	staged := func() {
		t.Helper()
		if receipts := readOutcomeReceipts(t, observer, report); len(receipts) != 0 {
			t.Fatalf("independent connection sees %d receipts before the re-offer commits", len(receipts))
		}
		if rows := reofferWrites(t, observer, predicate); len(rows) != 0 {
			t.Fatalf("independent connection sees outbox writes %v before the re-offer commits", rows)
		}
	}
	staged()

	const lock = int32(77102)
	if _, err := observer.Exec(t.Context(), `create table test_reoffer_failure (aborting bool not null);
		insert into test_reoffer_failure values (true)`); err != nil {
		t.Fatal(err)
	}
	function := fmt.Sprintf(`create function test_reoffer_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(%d, 1);
			if (select aborting from test_reoffer_failure) then
				raise exception 'test rolled back the staged re-offer' using errcode = '23514';
			end if;
			if not exists (select from claims cross join lateral jsonb_array_elements(turn_outcomes) as outcomes(receipt)
				where token = %s and (receipt->>'generation')::bigint = %d and (receipt->>'sequence')::bigint = %d
				  and receipt->>'carried' = %s and receipt @> '{"refusedRun":1,"failed":false}') then
				raise exception 'the re-offer transaction did not write its outcome receipt' using errcode = '23514';
			end if;
			return null;
		end;
		$$`, lock, outcomeLiteral(string(report.ClaimToken)), report.Generation, report.Sequence, outcomeLiteral(report.Carried))
	if _, err := observer.Exec(t.Context(), function); err != nil {
		t.Fatal(err)
	}
	trigger := `create constraint trigger reoffer_commit after insert on outbox deferrable initially deferred
		for each row when (` + reofferPredicate("new.", issue, done.Phase, done.IssueGeneration, done.Entry) + `)
		execute function test_reoffer_commit()`
	if _, err := observer.Exec(t.Context(), trigger); err != nil {
		t.Fatal(err)
	}

	unlock := lockOutcomeCommit(t, observer, lock)
	defer unlock()
	first := postOutcome(t, rig, report)
	waitForReofferCommit(t, observer, lock, first)
	staged()
	unlock()
	assertRetryableOutcome(t, testwait.Receive(t, "the rejected commit's HTTP response", first))
	staged()

	if _, err := observer.Exec(t.Context(), `update test_reoffer_failure set aborting = false`); err != nil {
		t.Fatal(err)
	}
	unlockRetry := lockOutcomeCommit(t, observer, lock)
	defer unlockRetry()
	retry := postOutcome(t, rig, report)
	waitForReofferCommit(t, observer, lock, retry)
	staged()
	unlockRetry()
	wantOutcomeAnswer(t, testwait.Receive(t, "the same host report after a committed retry", retry), 1, false)
	wantOutcomeReceipt(t, observer, report, 1, false)
	written := reofferWrites(t, observer, predicate)
	if len(written) != 1 {
		t.Fatalf("the retry committed re-offer outbox rows %v, want one", written)
	}
	wantOutcomeAnswer(t, testwait.Receive(t, "the committed host report's replay", postOutcome(t, rig, report)), 1, false)
	wantOutcomeReceipt(t, observer, report, 1, false)
	if rows := reofferWrites(t, observer, predicate); !slices.Equal(rows, written) {
		t.Fatalf("the replay left re-offer outbox writes %v, want the original row %v", rows, written)
	}
}

func outcomeRequestOf(t *testing.T, rig *idleWakeRig, issue idleRigIssue, observer *pgx.Conn) claim.TurnOutcomeRequest {
	t.Helper()
	token := rig.token(issue)
	agent := rig.agents.role(issue.key, string(issue.role))
	var generation uint64
	if err := observer.QueryRow(t.Context(), `select generation from claims where token = $1 and session = $2`,
		string(token), agent.Session).Scan(&generation); err != nil || generation == 0 || agent.Secret == "" {
		t.Fatalf("read the registered caller for %s: generation=%d error=%v", token, generation, err)
	}
	return claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: agent.Session, Secret: agent.Secret},
		Generation:  generation, Sequence: 1,
	}
}

func assertOutcomeCallerStillCurrent(t *testing.T, observer *pgx.Conn, report claim.TurnOutcomeRequest) {
	t.Helper()
	var session string
	var generation uint64
	if err := observer.QueryRow(t.Context(), `select session, generation from claims where token = $1`,
		string(report.ClaimToken)).Scan(&session, &generation); err != nil || session != report.SessionID || generation != report.Generation {
		t.Fatalf("restarted claim %s holds session %q generation %d (error %v); want session %q generation %d",
			report.ClaimToken, session, generation, err, report.SessionID, report.Generation)
	}
}

func reofferPredicate(prefix string, issue idleRigIssue, phaseName string, generation, entry int64) string {
	return fmt.Sprintf(`%[1]skind = 'supervise' and %[1]sissue = %[2]s and %[1]spayload @> jsonb_build_object(
		'op', 'start', 'role', %[3]s::text, 'phase', %[4]s::text, 'generation', %[5]d,
		'resumeTask', true, 'resendEntry', true) and coalesce((%[1]spayload->>'entry')::bigint, 0) = %[6]d`,
		prefix, outcomeLiteral(issue.key), outcomeLiteral(string(issue.role)),
		outcomeLiteral(phaseName), generation, entry)
}

func waitForReofferCommit(t *testing.T, observer *pgx.Conn, lock int32, answer <-chan outcomeHTTPAnswer) {
	t.Helper()
	var pid int32
	testwait.WithinPolling(t, 20*time.Second, 25*time.Millisecond, "the staged re-offer to reach its deferred trigger", func() bool {
		select {
		case got := <-answer:
			t.Fatalf("turn-outcome returned HTTP %d %s (error %v) before the staged re-offer reached its deferred trigger",
				got.status, got.body, got.err)
		default:
		}
		err := observer.QueryRow(t.Context(), `select coalesce(min(pid), 0) from pg_locks
			where locktype = 'advisory' and classid = $1::integer::oid and objid = 1 and objsubid = 2
			  and not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`, lock).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid != 0
	})
	t.Logf("PostgreSQL backend %d reached the deferred re-offer trigger and is waiting on advisory lock (%d, 1)", pid, lock)
}

func reofferWrites(t *testing.T, observer *pgx.Conn, predicate string) []int64 {
	t.Helper()
	rows, err := observer.Query(t.Context(), "select id from outbox_written where "+predicate+" order by id")
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func assertRetryableOutcome(t *testing.T, answer outcomeHTTPAnswer) {
	t.Helper()
	var refusal map[string]any
	definitive := false
	if json.Unmarshal(answer.body, &refusal) == nil {
		message, _ := refusal["error"].(string)
		rawCode, hasCode := refusal["code"]
		code, _ := rawCode.(string)
		definitive = message != "" && (!hasCode || code != "")
	}
	outage := answer.status >= 500 || answer.status == http.StatusRequestTimeout || answer.status == http.StatusTooManyRequests
	if answer.err != nil || !outage || definitive {
		t.Errorf("turn-outcome answered HTTP %d %s (error %v) after rollback; want an outage without the host's definitive refusal shape",
			answer.status, answer.body, answer.err)
	}
}
