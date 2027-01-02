//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const missedReplayPlan = ":::plan_task{#work role=\"implementer\" merges=\"true\" workspace=\"worktree\"}\nImplement the change.\n:::\n"

type missedReplayRows struct {
	mu   sync.Mutex
	seen []record.OutboxRow
}

func (r *missedReplayRows) holds(row record.OutboxRow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, row)
	return false
}

func (r *missedReplayRows) endSessionOf(token claim.Token) (record.OutboxRow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.seen {
		var payload record.SuperviseRequest
		if row.Kind == record.OutboxKindSupervise && json.Unmarshal(row.Payload, &payload) == nil &&
			payload.Op == "end_session" && payload.Claim == token {
			return row, true
		}
	}
	return record.OutboxRow{}, false
}

func missedReplayEnds(m *missedStopWriterRig, loc runtime.Locator, since time.Time) []missedStopCall {
	var ends []missedStopCall
	for _, method := range []string{"Stop", "Release"} {
		for _, call := range m.procs.callsOf(method, loc) {
			if !call.at.Before(since) {
				ends = append(ends, call)
			}
		}
	}
	slices.SortFunc(ends, func(a, b missedStopCall) int { return a.at.Compare(b.at) })
	return ends
}

func missedReplayCallsOfClaim(m *missedStopWriterRig, token claim.Token) []string {
	m.procs.mu.Lock()
	defer m.procs.mu.Unlock()
	var methods []string
	for _, call := range m.procs.calls {
		if call.claim == token {
			methods = append(methods, call.method)
		}
	}
	return methods
}

func missedReplayDeliver(t *testing.T, m *missedStopWriterRig, notice missedStopNotice) uint64 {
	t.Helper()
	ack, err := m.js.Publish(t.Context(), notice.subject, notice.data)
	if err != nil {
		t.Fatalf("deliver the %s notification of %s again on %s: %v", notice.status, m.key, notice.subject, err)
	}
	return ack.Sequence
}

func missedReplayDispatchConsumer(t *testing.T, m *missedStopWriterRig) (*jetstream.ConsumerInfo, error) {
	consumer, err := m.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", consumernames.DaemonConsumerName(m.cfg.Project, consumernames.DaemonDispatch))
	if err != nil {
		return nil, err
	}
	return consumer.Info(t.Context())
}

func missedReplaySettled(t *testing.T, m *missedStopWriterRig) string {
	t.Helper()
	state := "unread"
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		info, err := missedReplayDispatchConsumer(t, m)
		if err != nil {
			state = err.Error()
			return false
		}
		state = fmt.Sprintf("delivered through %d, acknowledged through %d, %d unacknowledged, %d undelivered",
			info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumPending)
		return info.NumAckPending == 0 && info.NumPending == 0
	}) {
		t.Fatalf("the daemon's Dispatch consumer of %s still had notices in hand after 10s: %s", m.key, state)
	}
	return state
}

func missedReplayDrop(t *testing.T, m *missedStopWriterRig) []string {
	t.Helper()
	info, err := m.bus.stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream before the reconnect: %v", err)
	}
	m.bus.mu.Lock()
	from := m.bus.from
	m.bus.mu.Unlock()
	var dropped []string
	for seq := from + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := m.bus.stream.GetMsg(t.Context(), seq)
		if err != nil || !strings.HasPrefix(msg.Subject, "notifications.dispatch.") || !slices.Contains(strings.Split(msg.Subject, "."), m.cfg.Project) {
			continue
		}
		if err := m.bus.stream.DeleteMsg(t.Context(), seq); err != nil {
			t.Fatalf("drop the notification %d of %s before the reconnect: %v", seq, m.key, err)
		}
		dropped = append(dropped, fmt.Sprintf("%d %s", seq, msg.Subject))
	}
	return dropped
}

func missedReplayConsumed(t *testing.T, m *missedStopWriterRig, seq uint64) (bool, string) {
	t.Helper()
	durable := consumernames.DaemonConsumerName(m.cfg.Project, consumernames.DaemonDispatch)
	state := "unread"
	consumed := testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		consumer, err := m.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", durable)
		if err != nil {
			state = err.Error()
			return false
		}
		info, err := consumer.Info(t.Context())
		if err != nil {
			state = err.Error()
			return false
		}
		state = fmt.Sprintf("%s delivered through %d, acknowledged through %d, %d waiting for an acknowledgement", durable,
			info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending)
		return info.AckFloor.Stream >= seq
	})
	return consumed, state
}

func missedReplayInsertRow(t *testing.T, m *missedStopWriterRig, id int64, payload json.RawMessage) int64 {
	t.Helper()
	if id != 0 {
		if _, err := m.st.Pool().Exec(t.Context(), `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'supervise', $2, $3::jsonb, 0, now(), '')`, id, m.key, string(payload)); err != nil {
			t.Fatalf("store the end_session row %d of %s again: %v", id, m.key, err)
		}
		return id
	}
	if err := m.st.Pool().QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2::jsonb, 0, now(), '') returning id`, m.key, string(payload)).Scan(&id); err != nil {
		t.Fatalf("store an end_session row of %s: %v", m.key, err)
	}
	return id
}

func missedReplayFreeIDBelow(t *testing.T, m *missedStopWriterRig, below int64) int64 {
	t.Helper()
	var id int64
	if err := m.st.Pool().QueryRow(t.Context(), `select max(candidate) from generate_series(1, $1 - 1) as candidate
		where not exists (select from outbox where id = candidate)`, below).Scan(&id); err != nil {
		t.Fatalf("find a free outbox id below %d: %v", below, err)
	}
	return id
}

func missedReplayRowStored(t *testing.T, m *missedStopWriterRig, id int64) bool {
	t.Helper()
	var stored bool
	if err := m.st.Pool().QueryRow(t.Context(), `select exists (select from outbox where id = $1)`, id).Scan(&stored); err != nil {
		t.Fatalf("read the outbox row %d: %v", id, err)
	}
	return stored
}

func missedReplayIssueOf(path string) (string, bool) {
	for _, prefix := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			key, _, _ := strings.Cut(rest, "/")
			return key, true
		}
	}
	return "", false
}

func missedReplayStartsBetween(lines []missedStopTraceLine, from, to time.Time) []missedStopTraceLine {
	var found []missedStopTraceLine
	for _, line := range lines {
		if line.word == "start" && line.at.After(from) && (to.IsZero() || line.at.Before(to)) {
			found = append(found, line)
		}
	}
	return found
}

// TestACutOffDaemonEndsTheRunABacklogMoveStoppedAndRestartsItOnceAfterItsWriterExits cuts the daemon's links to
// Dispatch and NATS while a person moves the issue of a running task to backlog and back to todo. Every notice of the
// project sent during the cut is deleted from the stream, so only what the daemon reads from Dispatch after the reconnect
// shows the moves. A local agent and a writer it started (one timestamped line per second) keep going. The daemon
// must end the agent's launch through the launcher once a Dispatch answer holds the Backlog move, with no write starting
// after that answer; start task work again once, only after the agent and the writer exited; and keep that second run
// when the Backlog notice, the first run's end_session row and an end_session row for a claim it never ran come again.
func TestACutOffDaemonEndsTheRunABacklogMoveStoppedAndRestartsItOnceAfterItsWriterExits(t *testing.T) {
	t.Parallel()
	began := time.Now()
	rows := &missedReplayRows{}
	m := newMissedStopWriterRig(t, claim.RoleImplementer, func(o *overrides) { o.holdOutbox = rows.holds })
	ctx := t.Context()
	m.givePlan(missedReplayPlan)
	work := m.takeTask("work", claim.RoleImplementer)
	work.agent.startTurn(work.prompt)
	token := work.agent.token
	runs := m.procs.runsOf(token)
	if len(runs) != 1 || !runs[0].agent.alive() {
		t.Fatalf("the launch of task work of %s runs %d agent processes, want one live agent", m.key, len(runs))
	}
	original := runs[0]
	launch := *work.prompt.TaskLaunch
	stored, found, err := m.st.LatestTaskLaunch(ctx, launch.Issue, launch.Task, launch.Attempt)
	if err != nil || !found || stored.Launch != launch.Launch || stored.ProcessLocator == nil ||
		stored.ProcessLocator.Incarnation != original.loc.Incarnation || stored.EndedAt != nil {
		t.Fatalf("the stored launch of task %s attempt %s = %+v (found %t, error %v), want launch %d of incarnation %s, not ended",
			launch.Task, launch.Attempt, stored, found, err, launch.Launch, original.loc.Incarnation)
	}
	writer := m.procs.startWriter(original)
	writer.awaitWord(t, "start", time.Now())
	cursor := recordOf(t, m.st.Pool(), record.NewStore(), m.key)
	t.Logf("original agent pid %d, writer pid %d, claim %s incarnation %s generation %d; task %s attempt %s launch %d; record cursor %d; set up in %s",
		original.agent.cmd.Process.Pid, writer.cmd.Process.Pid, token, original.loc.Incarnation, original.spec.Generation,
		launch.Task, launch.Attempt, launch.Launch, cursor.LastDispatchSeq, time.Since(began))

	var revealMu sync.Mutex
	var revealHeld time.Time
	revealed := false
	m.link.holdAnswers(func(exchange missedStopExchange) {
		if !exchange.revealsStop(m.key) {
			return
		}
		revealMu.Lock()
		if revealed {
			revealMu.Unlock()
			return
		}
		if revealHeld.IsZero() {
			revealHeld = time.Now()
		}
		from := revealHeld
		revealMu.Unlock()
		testwait.Holds(2*time.Second, 5*time.Millisecond, func() bool { return len(missedReplayStartsBetween(writer.lines(), from, time.Time{})) > 0 })
		revealMu.Lock()
		revealed = true
		revealMu.Unlock()
	})

	settled := missedReplaySettled(t, m)
	cutAt := m.disconnect()
	m.move("backlog")
	backlog := m.bus.hold("backlog")
	m.move("todo")
	todo := m.bus.hold("todo")
	lastBefore := writer.awaitWord(t, "start", time.Now())
	if ends := missedReplayEnds(m, original.loc, cutAt); len(ends) != 0 {
		t.Errorf("while the daemon was cut off the launcher ended the first launch %d times, want 0", len(ends))
	}
	if held := recordOf(t, m.st.Pool(), record.NewStore(), m.key); held.StoppedBy != "" || held.LastDispatchSeq != cursor.LastDispatchSeq {
		t.Errorf("the daemon took the Backlog move while its notices were held and its link was cut: stopped by %q, cursor %d, want %d",
			held.StoppedBy, held.LastDispatchSeq, cursor.LastDispatchSeq)
	}
	dropped := missedReplayDrop(t, m)
	restored := m.reconnect()
	t.Logf("before the cut the daemon's Dispatch consumer was %s; before the reconnect the stream lost %v", settled, dropped)
	if gap := restored.Sub(lastBefore.at); gap < 0 || gap > 1100*time.Millisecond || !writer.alive() {
		t.Errorf("the writer's last write start came %s before the reconnect (writer alive %t), want one within 1.1s of it",
			gap, writer.alive())
	}

	var ends []missedStopCall
	testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool {
		ends = missedReplayEnds(m, original.loc, restored)
		return len(ends) > 0
	})
	exchanges := m.link.exchanges()
	rosterRead := slices.ContainsFunc(exchanges, func(e missedStopExchange) bool {
		query, _ := url.ParseQuery(e.query)
		return !e.down && e.status == 200 && e.at.After(restored) && e.path == "/api/v2/issues" && query.Get("project") == m.cfg.Project
	})
	if !rosterRead {
		t.Errorf("after the reconnect at %s the daemon listed no issues of project %s from Dispatch", restored.Format(time.RFC3339Nano), m.cfg.Project)
	}
	if len(ends) == 0 {
		agentExit, agentGone := original.agent.exitedAt()
		t.Fatalf("the launcher ended the first launch of %s incarnation %s 0 times in 15s after the reconnect; its agent gone %t (%s), its writer alive %t",
			token, original.loc.Incarnation, agentGone, agentExit.Format(time.RFC3339Nano), writer.alive())
	}
	agentTerm := original.agent.awaitWord(t, "term", restored)
	writer.awaitWord(t, "idle", restored)
	if reveal, ok := m.link.firstRevealing(restored); !ok {
		t.Errorf("no Dispatch answer after the reconnect held the Backlog move of %s", m.key)
	} else {
		t.Logf("reconnected %s after the cut; first answer with the Backlog move %s %s?%s at +%s; launcher %s at +%s",
			restored.Sub(cutAt), reveal.method, reveal.path, reveal.query, reveal.at.Sub(restored), ends[0].method, ends[0].at.Sub(restored))
		if ends[0].at.Before(reveal.at) || agentTerm.at.Before(reveal.at) {
			t.Errorf("the launcher ended the first launch at %s and its agent took the end at %s, before the Dispatch answer with the Backlog move at %s",
				ends[0].at.Format(time.RFC3339Nano), agentTerm.at.Format(time.RFC3339Nano), reveal.at.Format(time.RFC3339Nano))
		}
		lines := writer.lines()
		if late := missedReplayStartsBetween(lines, reveal.at, time.Time{}); len(late) != 0 {
			t.Errorf("the first writer started write %d at %s, %s after the Dispatch answer with the Backlog move (%s %s at %s)",
				late[0].n, late[0].at.Format(time.RFC3339Nano), late[0].at.Sub(reveal.at), reveal.method, reveal.path, reveal.at.Format(time.RFC3339Nano))
		}
		if before := missedReplayStartsBetween(lines, reveal.at.Add(-1100*time.Millisecond), reveal.at); len(before) == 0 {
			t.Errorf("the first writer started no write in the 1.1s before the Dispatch answer with the Backlog move at %s", reveal.at.Format(time.RFC3339Nano))
		}
	}

	replays, blockers := 0, 0
	for _, e := range exchanges {
		if e.down || e.at.Before(restored) || e.at.After(ends[0].at) || e.method != "GET" {
			continue
		}
		query, _ := url.ParseQuery(e.query)
		key, ofIssue := missedReplayIssueOf(e.path)
		switch {
		case ofIssue && key != m.key, query.Get("parent") != "" && query.Get("parent") != m.key, strings.Contains(e.path, "blocker"):
			blockers++
		case ofIssue && strings.HasSuffix(e.path, "/events") && query.Has("after"):
			if after, err := strconv.ParseInt(query.Get("after"), 10, 64); err != nil || after < cursor.LastDispatchSeq {
				replays++
			}
		}
	}
	if replays != 0 || blockers != 0 {
		t.Errorf("after the reconnect the daemon read %d event pages from before the record's cursor %d and %d other issues, want none of either",
			replays, cursor.LastDispatchSeq, blockers)
	}

	stale := missedReplayDeliver(t, m, backlog)
	valid := missedReplayDeliver(t, m, todo)
	deliveredAt := time.Now()
	if testwait.Holds(9*time.Second, 20*time.Millisecond, func() bool { return len(m.procs.runsOf(token)) > 1 }) {
		next := m.procs.runsOf(token)[1]
		t.Errorf("a second run %s of task work started at %s while the first writer ran (alive %t), %s after the held notices came",
			next.loc.Incarnation, next.at.Format(time.RFC3339Nano), writer.alive(), next.at.Sub(deliveredAt))
	}
	if held, err := m.st.ReadTaskLaunch(ctx, launch, stored.TeamRun); err != nil || held.EndedAt != nil {
		t.Errorf("the held notices ended the first launch in the store while its writer ran: stored end %v, error %v", held.EndedAt, err)
	}
	writer.release()
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return !writer.alive() }) {
		t.Fatalf("the first writer did not exit after it was let go")
	}
	writerExit, _ := writer.exitedAt()
	agentExit, agentGone := original.agent.exitedAt()
	if !agentGone {
		t.Fatalf("the first agent of %s still runs after the launcher ended its launch", token)
	}
	again := missedReplayDeliver(t, m, todo)
	var replacement *missedStopRun
	if !testwait.Holds(25*time.Second, 20*time.Millisecond, func() bool {
		if next := m.procs.runsOf(token); len(next) > 1 {
			replacement = next[1]
			return true
		}
		return false
	}) {
		t.Fatalf("task work did not start again in 25s after the first writer exited at %s", writerExit.Format(time.RFC3339Nano))
	}
	t.Logf("held notices at stream %d and %d, todo again at %d; writer exit +%s, agent exit +%s, second run %s %s generation %d at +%s",
		stale, valid, again, writerExit.Sub(restored), agentExit.Sub(restored), replacement.method, replacement.loc.Incarnation,
		replacement.spec.Generation, replacement.at.Sub(restored))
	if !replacement.at.After(writerExit) || !replacement.at.After(agentExit) {
		t.Errorf("the second run of task work started at %s, before the first agent exited (%s) or its writer exited (%s)",
			replacement.at.Format(time.RFC3339Nano), agentExit.Format(time.RFC3339Nano), writerExit.Format(time.RFC3339Nano))
	}
	if held, err := m.st.ReadTaskLaunch(ctx, launch, stored.TeamRun); err != nil || held.EndedAt == nil ||
		held.EndedAt.Before(writerExit.Truncate(time.Microsecond)) || held.EndedAt.After(replacement.at) {
		t.Errorf("the first launch's stored end is %v (error %v), want it between the writer's exit %s and the second run's start %s",
			held.EndedAt, err, writerExit.Format(time.RFC3339Nano), replacement.at.Format(time.RFC3339Nano))
	}

	obsolete, found := rows.endSessionOf(token)
	if !found {
		t.Fatalf("the daemon queued no end_session row for the first claim %s", token)
	}
	prefix, _, _ := strings.Cut(string(token), "-task-")
	unverified := claim.Token(prefix + "-task-000000000000000000000000")
	now := recordOf(t, m.st.Pool(), record.NewStore(), m.key)
	noTarget, err := json.Marshal(record.SuperviseRequest{Op: "end_session", Tree: m.key, Role: claim.RoleImplementer, Claim: unverified,
		Generation: now.Generation, Reason: "a stop of a worker the daemon never ran", Release: true, CutsTurn: true})
	if err != nil {
		t.Fatal(err)
	}
	var current record.SuperviseRequest
	if err := json.Unmarshal(obsolete.Payload, &current); err != nil {
		t.Fatalf("decode the end_session row %d: %v", obsolete.ID, err)
	}
	current.Generation = now.Generation
	queuedEarlier, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	replayAt := time.Now()
	replayed := missedReplayDeliver(t, m, backlog)
	missedReplayInsertRow(t, m, obsolete.ID, obsolete.Payload)
	earlierRow := missedReplayInsertRow(t, m, missedReplayFreeIDBelow(t, m, obsolete.ID), queuedEarlier)
	unverifiedRow := missedReplayInsertRow(t, m, 0, noTarget)
	cleared := testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool {
		return !missedReplayRowStored(t, m, obsolete.ID) && !missedReplayRowStored(t, m, earlierRow) && !missedReplayRowStored(t, m, unverifiedRow)
	})
	consumed, consumer := missedReplayConsumed(t, m, replayed)
	if !cleared || !consumed {
		t.Errorf("15s after the replay the outbox still holds row %d (%t), row %d (%t) or row %d (%t), or the daemon has not acknowledged the Backlog notice sent again at stream %d (%s)",
			obsolete.ID, missedReplayRowStored(t, m, obsolete.ID), earlierRow, missedReplayRowStored(t, m, earlierRow), unverifiedRow,
			missedReplayRowStored(t, m, unverifiedRow), replayed, consumer)
	}
	if calls := missedReplayCallsOfClaim(m, unverified); len(calls) != 0 {
		t.Errorf("the end_session row %d for a claim the daemon never ran called the launcher: %v, want no call", unverifiedRow, calls)
	}
	if acted := missedReplayEnds(m, replacement.loc, replayAt); len(acted) != 0 || !replacement.agent.alive() {
		methods := make([]string, 0, len(acted))
		for _, call := range acted {
			methods = append(methods, call.method)
		}
		t.Errorf("the replayed end_session row %d or %d of the first run reached the running second run %s: launcher calls %v, agent alive %t",
			obsolete.ID, earlierRow, replacement.loc.Incarnation, methods, replacement.agent.alive())
	}
	if ended := missedReplayEnds(m, replacement.loc, replacement.at); len(ended) != 0 {
		t.Errorf("the Backlog notices sent again ended the second run %s: launcher %s at %s", replacement.loc.Incarnation, ended[0].method,
			ended[0].at.Format(time.RFC3339Nano))
	}
	if final := m.procs.runsOf(token); len(final) != 2 {
		t.Errorf("task work started %d times after the resume, want 1", len(final)-1)
	}
	t.Logf("replay cleared in %s; whole case %s", time.Since(replayAt), time.Since(began))
}

func missedReplayCopies(t *testing.T, stream jetstream.Stream, from uint64, eventID string) int {
	t.Helper()
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	copies := 0
	for seq := from + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := stream.GetMsg(t.Context(), seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d of the notification stream: %v", seq, err)
		}
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(msg.Data, &envelope) == nil && envelope.EventID == eventID {
			copies++
		}
	}
	return copies
}

func missedReplayQueued(t *testing.T, board *scratchDispatch, event int64) bool {
	t.Helper()
	db, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	var queued bool
	if err := db.QueryRow(t.Context(), `select exists (select from event_delivery_queue where id = $1)`, event).Scan(&queued); err != nil {
		t.Fatalf("read the delivery queue of event %d: %v", event, err)
	}
	return queued
}

func missedReplayCrash(t *testing.T, board *scratchDispatch) {
	t.Helper()
	if err := board.command.Process.Kill(); err != nil {
		t.Fatalf("kill scratch Dispatch: %v", err)
	}
	select {
	case <-board.exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("scratch Dispatch did not exit after its kill")
	}
	board.command = nil
}

func missedReplayStarts(r *personHandoverRig, token claim.Token) int {
	starts := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			starts++
		}
	}
	return starts
}

// TestATodoMoveScratchDispatchKeptUnsentAcrossItsKillReachesTheStreamOnceAndStartsTheArchitect cuts scratch
// Dispatch from NATS, lets a person move a Legion issue to todo, and kills Dispatch while that event is stored but unsent.
// Once NATS and Dispatch are back, the event must reach the stream once and the daemon must start the architect once.
func TestATodoMoveScratchDispatchKeptUnsentAcrossItsKillReachesTheStreamOnceAndStartsTheArchitect(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	upstream, err := url.Parse(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewCutProxy(t, upstream.Host)
	through := *upstream
	through.Host = proxy.Addr
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: through.String(), natsSetupURL: natsURL, env: slices.Clone(createsStaged)})
	r := newProjectRigOn(t, board, natsURL, "P"+randomSuffix(t)[:9], "acme/widgets", 1)
	r.boot()
	root := r.create(asSession, "Nightly ledger export", map[string]any{"labels": []string{"legion"}})
	architect := r.architectToken(root.Key)
	stream, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := stream.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	labelled := r.newestEvent(root.Key, "issue.created", nil)
	if !testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool { return missedReplayCopies(t, notifications, 0, labelled.factID()) == 1 }) {
		t.Fatalf("scratch Dispatch did not send the creation %s of %s before the cut", labelled.factID(), root.Key)
	}
	info, err := notifications.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	from := info.State.LastSeq
	proxy.Cut()
	moved := r.patch(root.Key, asPerson, map[string]any{"status": "todo"})
	if moved.Status != "todo" {
		t.Fatalf("scratch Dispatch answered the person's todo move of %s with %s", root.Key, moved.Status)
	}
	fact := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "todo" })
	if !missedReplayQueued(t, board, fact.ID) || missedReplayCopies(t, notifications, from, fact.factID()) != 0 {
		t.Fatalf("the todo event %s of %s is not stored and unsent: queued %t, copies on the stream %d",
			fact.factID(), root.Key, missedReplayQueued(t, board, fact.ID), missedReplayCopies(t, notifications, from, fact.factID()))
	}
	missedReplayCrash(t, board)
	crashed := time.Now()
	if starts := missedReplayStarts(r, architect); starts != 0 {
		t.Errorf("the daemon started the architect of %s %d times before the todo event was sent, want 0", root.Key, starts)
	}
	proxy.Restore()
	board.start()
	t.Logf("scratch Dispatch was killed with %s unsent and answered again in %s", fact.factID(), time.Since(crashed))
	testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		return missedReplayCopies(t, notifications, from, fact.factID()) > 0 && missedReplayStarts(r, architect) > 0
	})
	testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return false })
	if copies := missedReplayCopies(t, notifications, from, fact.factID()); copies != 1 {
		t.Errorf("scratch Dispatch put the todo event %s of %s on the stream %d times after its restart, want 1", fact.factID(), root.Key, copies)
	}
	if starts := missedReplayStarts(r, architect); starts != 1 {
		t.Errorf("after the restart the daemon started the architect of %s %d times, want 1", root.Key, starts)
	}
	if queued := missedReplayQueued(t, board, fact.ID); queued {
		t.Errorf("the todo event %s of %s is still queued after the restart", fact.factID(), root.Key)
	}
}
