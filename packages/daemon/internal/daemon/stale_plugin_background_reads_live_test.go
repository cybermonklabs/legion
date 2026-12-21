//go:build e2e

// What stale_plugin_background_live_test.go's checks drive and read: how a check prints its line
// and fails, the waits each check makes on a fact, the race's Envoy message, the lifecycle watch
// that binds a relaunch to a child's marker, the claim row read through SQL, and what a failed run
// leaves for its reader (keepDiagnostics).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ---- how a check runs and fails ----------------------------------------------------------------------

// step runs one check. Its line is `check <name>: pass <detail>` (pass) or `... fail <detail>`
// (fail); a wait or read inside it that fails the test prints the fail line here, naming the
// test log, so every failed run names the check it stopped at.
func (r *staleBackgroundLive) step(name string, body func()) {
	r.current, r.printed = name, false
	defer func() {
		if r.t.Failed() && !r.printed {
			r.line("fail", "a wait or read inside the check failed; the test log above names it")
		}
	}()
	body()
	if !r.printed {
		r.t.Fatalf("check %s printed no line", name)
	}
}

func (r *staleBackgroundLive) pass(format string, args ...any) {
	r.line("pass", fmt.Sprintf(format, args...))
}

// fail ends the run at the check in progress.
func (r *staleBackgroundLive) fail(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("fail", detail)
	r.t.Fatalf("check %s: %s", r.current, detail)
}

// void ends the run at the check in progress as a race the pacing did not give, which the script
// answers with exit 2 rather than a failure.
func (r *staleBackgroundLive) void(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("void", detail)
	r.t.Fatalf("check %s: void: %s", r.current, detail)
}

// line prints one check line, to stdout and to checks.txt in the evidence directory.
func (r *staleBackgroundLive) line(verdict, detail string) {
	text := fmt.Sprintf("check %s: %s %s", r.current, verdict, detail)
	fmt.Println(text)
	r.printed = true
	if file, err := os.OpenFile(filepath.Join(r.evidence, "checks.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintln(file, text)
		_ = file.Close()
	}
}

// ---- what the steps drive -----------------------------------------------------------------------------

func (r *staleBackgroundLive) tokens() []claim.Token {
	tokens := make([]claim.Token, 0, len(r.order))
	for _, w := range r.order {
		tokens = append(tokens, w.token)
	}
	return tokens
}

// flag creates the child's flag, which lets it end.
func (r *staleBackgroundLive) flag(child *staleChild) {
	writeProofFile(r.t, child.flagFile, "end\n")
	r.note("created %s's flag at %s", child.name, time.Now().Format(time.RFC3339Nano))
}

// awaitMarker waits for the child's marker and answers the finish time it holds.
func (r *staleBackgroundLive) awaitMarker(child *staleChild) time.Time {
	r.t.Helper()
	var at time.Time
	r.await("child "+child.name+"'s marker", time.Minute, func() bool {
		data, err := os.ReadFile(child.markerFile)
		if err != nil {
			return false
		}
		at, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
		if err != nil {
			r.t.Fatalf("child %s's marker %q is no time: %v", child.name, data, err)
		}
		return true
	})
	r.note("child %s's marker says %s", child.name, at.Format(time.RFC3339Nano))
	return at
}

// awaitChildRunning waits for the child to write its pid and answers once that process runs.
func (r *staleBackgroundLive) awaitChildRunning(child *staleChild, within time.Duration) {
	r.t.Helper()
	r.await("child "+child.name+" to run", within, func() bool { return r.childRunning(child) })
}

// childRunning is whether the child's process runs and has not written its marker.
func (r *staleBackgroundLive) childRunning(child *staleChild) bool {
	if _, err := os.Stat(child.markerFile); err == nil {
		return false
	}
	_, alive := childProcess(child)
	return alive
}

// childProcess is the pid the child wrote, 0 before it wrote one, and whether that process runs
// and is no zombie.
func childProcess(child *staleChild) (int, bool) {
	data, err := os.ReadFile(child.pidFile)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false
	}
	state, _, ok := procStat(pid)
	return pid, ok && state != "Z"
}

// awaitReport waits until the claim's row holds a report at its current generation, at or after
// since and at or after its last turn start, naming kind among its running kinds, as
// busy_relaunch_live_test.go's awaitReported reads one, and answers that row.
func (r *staleBackgroundLive) awaitReport(w *staleWorker, kind string, since time.Time, within time.Duration) staleRow {
	r.t.Helper()
	var row staleRow
	r.await(fmt.Sprintf("%s's report to name %s running", w.token, kind), within, func() bool {
		row = r.row(w.token)
		return reportNames(row, kind, since)
	})
	r.note("%s's row: %s", w.token, row.describe())
	return row
}

// reportNames is whether the row holds a report naming kind among its running kinds,
// at or after since's millisecond and at or after its last turn start.
func reportNames(row staleRow, kind string, since time.Time) bool {
	if !row.ActivityBackground || row.ActivityAt == nil || !slices.Contains(strings.Split(row.ActivityKinds, ","), kind) {
		return false
	}
	if row.LastTurnStart != nil && row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond)) {
		return false
	}
	return reportedSince(row.ActivityAt, since)
}

// awaitChildReported is underTheOldDaemon's wait on a worker with a child: its report names an
// async job running (awaitReport's reading). A start turn that ended with the child never started
// fails at once rather than at staleOldBootWithin: once the row reads idle on a report settled at
// or after its last turn start, and the child has written no pid for staleNoChildWithin since, the
// stand-in's `bash` call started nothing, and model-requests.jsonl, sessions/ and panes/
// (keepDiagnostics) say what the pane did with it.
func (r *staleBackgroundLive) awaitChildReported(w *staleWorker) {
	r.t.Helper()
	var row staleRow
	var ended time.Time
	r.await(fmt.Sprintf("%s's report to name async-job running", w.token), staleOldBootWithin, func() bool {
		row = r.row(w.token)
		if reportNames(row, "async-job", time.Time{}) {
			return true
		}
		settled := row.State == string(supervise.StateIdle) && row.LastTurnStart != nil && row.ActivityAt != nil &&
			!row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond))
		if pid, _ := childProcess(w.child); !settled || pid != 0 {
			ended = time.Time{}
			return false
		}
		if ended.IsZero() {
			ended = time.Now()
		}
		if time.Since(ended) > staleNoChildWithin {
			r.t.Fatalf("%s's start turn ended on a settled report naming no job, and child %s wrote no pid within %s of it: "+
				"the stand-in's `bash` call started nothing; model-requests.jsonl, sessions/ and panes/ in %s show what the pane did with it (row: %s)",
				w.token, w.child.name, staleNoChildWithin, r.evidence, row.describe())
		}
		return false
	})
	r.note("%s's row: %s", w.token, row.describe())
}

// awaitIdle waits until the claim reads ready or idle with no task, steadily for liveSettle (an
// implementer's turn can run on once past its prompt's result), and answers when it first read so.
func (r *staleBackgroundLive) awaitIdle(token claim.Token, within time.Duration) time.Time {
	r.t.Helper()
	var since time.Time
	r.await(string(token)+" to read idle", within, func() bool {
		held := r.claim(token)
		if held.Pending != nil || (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)) {
			since = time.Time{}
			return false
		}
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) >= liveSettle
	})
	return since
}

// awaitRegistered waits until the claim's process at generation gen has registered at the fixed
// contract, and answers its row. A claim that moves past gen fails the check, naming the daemon's
// last launch failure of the claim, which is what a second launch of one relaunch follows.
func (r *staleBackgroundLive) awaitRegistered(token claim.Token, gen uint64) staleRow {
	r.t.Helper()
	var row staleRow
	r.await(fmt.Sprintf("%s's generation %d to register at contract %d", token, gen, r.fixedContract), paneReady, func() bool {
		row = r.row(token)
		if row.Generation > gen {
			failure := "none"
			if line := r.lastLog(func(rec loggedRecord) bool {
				return rec.Message == staleLaunchFailedLine && rec.Attrs["claim"] == string(token)
			}); line != nil {
				failure = fmt.Sprintf("generation %v: %v", line.Attrs["generation"], line.Attrs["error"])
			}
			r.fail("%s moved past generation %d to %d, with launch_failures %d; the daemon's last launch failure of it: %s",
				token, gen, row.Generation, row.LaunchFailures, failure)
		}
		return row.Generation == gen && row.PluginContract == r.fixedContract && supervise.SaidReady(supervise.ClaimState(row.State))
	})
	return row
}

// awaitPasses waits for n pass lines of the stale-plugin lane from the mark from on.
func (r *staleBackgroundLive) awaitPasses(from, n int) {
	r.t.Helper()
	r.await(fmt.Sprintf("%d pass lines of the stale-plugin lane", n), time.Duration(n)*staleSweepWithin, func() bool {
		return r.daemon.countFrom(from, passLine) >= n
	})
}

// turnHolding takes a role request whose conversation holds marker: a request of the turn a
// prompt carrying marker began, or of a later one. busy_relaunch_live_test.go's promptCarrying
// reads the request's last message and turnContinuing whether that message is a tool's result,
// but pi-envoy's context hook appends a message after the last one when it reads people's answers
// from Dispatch and the read changed or failed (withSessionAnswers, pi-envoy/extensions/
// envoy.ts), and this rig's pane Dispatch answers that read 404 (staleDispatchFront), so each
// request of a pane's turn ends in that line rather than in its prompt or its tool's result. A
// rule takes the first request it matches and no other, rules are tried in the order a step
// registers them, and no request holds the marker before the one its prompt began: a step's call
// rule takes the turn's first request, and a hold registered after it the turn's next.
func turnHolding(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return !seen.side && !seen.subagent && (strings.Contains(seen.last, marker) || strings.Contains(seen.conversation, marker))
	}
}

// publishMessage publishes one Envoy message to the session as its listener relays one: a frame of
// its durable consumer on the session's relay subject, the subject paneListenerHandler answered
// its registration with, and waits for the session's `done`, which says the message was written.
func (r *staleBackgroundLive) publishMessage(session, text string) {
	t := r.t
	conn := testnats.Connect(t, r.cfg.NatsURLs[0])
	id := "stale-race-" + randomSuffix(t)
	data, err := json.Marshal(map[string]any{
		"event_id": id, "source": "agent", "source_event_id": "agent.stale-plugin-driver." + id,
		"topic": idleRigAgentSubjectPrefix + session, "dedupe_key": "agent." + session + "." + id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": text, "trace_id": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	msg := nats.NewMsg(idleRigDeliverSubjectPrefix + session)
	msg.Data = data
	msg.Header.Set("Envoy-Subject", idleRigAgentSubjectPrefix+session)
	msg.Header.Set(idleRigStreamSeqHeader, "1")
	msg.Header.Set("Envoy-Stream-Id", "standin-stream")
	msg.Header.Set("Envoy-Delivered", "1")
	msg.Header.Set("Envoy-Stored-At", time.Now().UTC().Format(time.RFC3339Nano))
	msg.Reply = nats.NewInbox()
	replies, err := conn.SubscribeSync(msg.Reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish the race's message to %s: %v", session, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		reply, err := replies.NextMsg(time.Until(deadline))
		if err != nil {
			t.Fatalf("session %s did not answer the race's message done: %v", session, err)
		}
		if string(reply.Data) == idleRigRelayDone {
			r.note("published the race's message to session %s; it answered done", session)
			return
		}
	}
}

// replacement is what watchLifecycle read of one claim: the generation and the Oh My Pi process it
// watched, and the first read that found that process gone and the first read of the row at the
// next generation.
type replacement struct {
	oldGeneration uint64
	pid           int
	firstGone     time.Time
	firstNew      time.Time
	ahead         uint64
	moved         chan struct{}
	mu            sync.Mutex
}

// lifecycleRead is one line of lifecycle.jsonl: one read of a claim's row and of the processes a
// check binds to its children.
type lifecycleRead struct {
	At                     time.Time        `json:"at"`
	Claim                  claim.Token      `json:"claim"`
	Role                   claim.Role       `json:"role"`
	Worker                 string           `json:"worker"`
	Generation             uint64           `json:"generation"`
	State                  string           `json:"state"`
	PanePID                int              `json:"panePid"`
	OmpPID                 int              `json:"ompPid"`
	OmpAlive               bool             `json:"ompAlive"`
	Children               []lifecycleChild `json:"children"`
	ActivityAt             *time.Time       `json:"activityAt"`
	ActivityBackground     bool             `json:"activityBackground"`
	ActivityKinds          string           `json:"activityKinds"`
	ActivityNextReminderAt *time.Time       `json:"activityNextReminderAt"`
	ReadError              string           `json:"readError,omitempty"`
}

// lifecycleChild is one child as a lifecycle read finds it: its pid, whether that process runs,
// and whether it has written its marker.
type lifecycleChild struct {
	Name   string `json:"name"`
	PID    int    `json:"pid"`
	Alive  bool   `json:"alive"`
	Marked bool   `json:"marked"`
}

// watchLifecycle starts, before the driver creates a child's flag, the reads that bind that child
// to its claim's process: every 200 ms it reads the claim's row and the processes (/proc/<pid>) of
// the claim's current Oh My Pi, found under the pane's recorded pid, and of each child, and appends
// each read to lifecycle.jsonl. It keeps the first read that found that Oh My Pi gone and the first
// read of the row at its next generation, so each comes within 200 ms of the change it reads, and
// stops once it holds both (or the test ends); a marker whose time comes before both is a child
// that ended before the replacement.
func (r *staleBackgroundLive) watchLifecycle(w *staleWorker, children ...*staleChild) *replacement {
	row := r.row(w.token)
	pid, ticks := ompUnder(r.omp, row.panePID)
	if pid == 0 {
		pid, ticks = row.panePID, row.paneTicks
	}
	if !procRunning(pid, ticks) {
		r.t.Fatalf("%s's Oh My Pi process %d is not running when its lifecycle is to be watched", w.token, pid)
	}
	seen := &replacement{oldGeneration: row.Generation, pid: pid, moved: make(chan struct{})}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			now := time.Now()
			read := lifecycleRead{At: now, Claim: w.token, Role: claim.RoleImplementer, Worker: w.name, PanePID: row.panePID,
				OmpPID: pid, OmpAlive: procRunning(pid, ticks)}
			current, err := r.queryRow(w.token)
			if err != nil {
				read.ReadError = err.Error()
			} else {
				read.Generation, read.State = current.Generation, current.State
				read.ActivityAt, read.ActivityBackground = current.ActivityAt, current.ActivityBackground
				read.ActivityKinds, read.ActivityNextReminderAt = current.ActivityKinds, current.ActivityNextReminderAt
			}
			for _, child := range children {
				pid, alive := childProcess(child)
				_, marked := os.Stat(child.markerFile)
				read.Children = append(read.Children, lifecycleChild{Name: child.name, PID: pid, Alive: alive, Marked: marked == nil})
			}
			r.appendEvidence("lifecycle.jsonl", read)
			seen.mu.Lock()
			if seen.firstGone.IsZero() && !read.OmpAlive {
				seen.firstGone = now
			}
			if err == nil && seen.firstNew.IsZero() && current.Generation > seen.oldGeneration {
				seen.firstNew, seen.ahead = now, current.Generation-seen.oldGeneration
			}
			if !seen.firstGone.IsZero() && !seen.firstNew.IsZero() {
				close(seen.moved)
				seen.mu.Unlock()
				return
			}
			seen.mu.Unlock()
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	r.t.Cleanup(func() {
		close(stop)
		<-done
	})
	return seen
}

// await waits until the watch has read both the old process gone and the row at the next
// generation, and answers what it read.
func (w *replacement) await(r *staleBackgroundLive, within time.Duration) *replacement {
	r.t.Helper()
	select {
	case <-w.moved:
	case <-time.After(within):
		w.mu.Lock()
		gone, moved := w.firstGone, w.firstNew
		w.mu.Unlock()
		r.fail("no relaunch within %s from generation %d: Oh My Pi %d first read gone %v, next generation first read %v", within, w.oldGeneration, w.pid, gone, moved)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ahead != 1 {
		r.fail("the row moved from generation %d by %d, not by one relaunch", w.oldGeneration, w.ahead)
	}
	return w
}

// boundToMarker holds that the child's marker came before the replacement: the first read that
// found the old Oh My Pi process gone and the first read of the row at its next generation both
// come after the marker's time.
func (r *staleBackgroundLive) boundToMarker(token claim.Token, seen *replacement, marked time.Time) {
	r.t.Helper()
	if !seen.firstGone.After(marked) {
		r.fail("%s's old Oh My Pi %d was first read gone at %s, and the marker says %s", token, seen.pid, seen.firstGone.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
	if !seen.firstNew.After(marked) {
		r.fail("%s's row was first read at generation %d at %s, and the marker says %s", token, seen.oldGeneration+1, seen.firstNew.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
}

// ---- the claim row --------------------------------------------------------------------------------

// staleRow is one claim's row as the checks read it, through SQL: the columns the hold rule reads
// and the ones a relaunch moves.
type staleRow struct {
	Token                  string     `json:"token"`
	Generation             uint64     `json:"generation"`
	State                  string     `json:"state"`
	PluginContract         int        `json:"pluginContract"`
	LaunchFailures         int        `json:"launchFailures"`
	Session                string     `json:"session"`
	ActivityAt             *time.Time `json:"activityAt"`
	ActivityBackground     bool       `json:"activityBackground"`
	ActivityKinds          string     `json:"activityKinds"`
	ActivityNextReminderAt *time.Time `json:"activityNextReminderAt"`
	LastTurnStart          *time.Time `json:"lastTurnStart"`
	Locator                string     `json:"locator"`
	panePID                int
	paneTicks              uint64
}

func (s staleRow) describe() string {
	at, turn := "none", "none"
	if s.ActivityAt != nil {
		at = s.ActivityAt.Format(time.RFC3339Nano)
	}
	if s.LastTurnStart != nil {
		turn = s.LastTurnStart.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("generation %d %s contract %d, report at %s running %t kinds %q, last turn start %s",
		s.Generation, s.State, s.PluginContract, at, s.ActivityBackground, s.ActivityKinds, turn)
}

// row reads the claim's row and appends it to rows.jsonl in the evidence directory when it differs
// from that claim's last row there: a wait reads a row every poll, and a row that stood still for
// fifteen minutes would otherwise fill the file with copies.
func (r *staleBackgroundLive) row(token claim.Token) staleRow {
	r.t.Helper()
	row, err := r.queryRow(token)
	if err != nil {
		r.t.Fatalf("read %s's row: %v", token, err)
	}
	read, _ := json.Marshal(row)
	r.evidenceMu.Lock()
	if r.rowsWritten == nil {
		r.rowsWritten = map[claim.Token]string{}
	}
	changed := r.rowsWritten[token] != string(read)
	r.rowsWritten[token] = string(read)
	r.evidenceMu.Unlock()
	if changed {
		r.appendEvidence("rows.jsonl", struct {
			At time.Time `json:"at"`
			staleRow
		}{time.Now(), row})
	}
	return row
}

// queryRow is the claim's row, read through SQL; lifecycle reads take it from a goroutine of their
// own, which may not end the test.
func (r *staleBackgroundLive) queryRow(token claim.Token) (staleRow, error) {
	var row staleRow
	var generation, contract, failures int64
	var session, locator *string
	if err := r.st.Pool().QueryRow(context.Background(), `select generation, state, plugin_contract, launch_failures, session,
		activity_at, activity_background, activity_kinds, activity_next_reminder_at, last_turn_start, locator::text
		from claims where token = $1`, string(token)).Scan(
		&generation, &row.State, &contract, &failures, &session, &row.ActivityAt, &row.ActivityBackground, &row.ActivityKinds,
		&row.ActivityNextReminderAt, &row.LastTurnStart, &locator); err != nil {
		return staleRow{}, err
	}
	row.Token, row.Generation, row.PluginContract, row.LaunchFailures = string(token), uint64(generation), int(contract), int(failures)
	if session != nil {
		row.Session = *session
	}
	if locator != nil {
		row.Locator = *locator
		var loc struct {
			Incarnation string `json:"incarnation"`
		}
		if json.Unmarshal([]byte(*locator), &loc) == nil {
			if pid, ticks, err := parseLocalIncarnation(loc.Incarnation); err == nil {
				row.panePID, row.paneTicks = pid, ticks
			}
		}
	}
	return row, nil
}

// appendEvidence appends value, as one JSON line, to the file name in the run's evidence
// directory. Reads from several goroutines append through one lock, so no line is cut by another.
func (r *staleBackgroundLive) appendEvidence(name string, value any) {
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	appendEvidence(r.evidence, name, value)
}

// observeInterruption observes child's original process, pinned as original, once its claim's
// generation has moved from from to to: until it is seen ended or marked, or staleRelaunchWithin
// passes, since a generation write precedes the runtime's stop. The daemon is left running and the
// child's flag is never created, and no fatal read, lifecycle await or cleanup may interrupt the
// observation, so call it before fail, whose Fatalf starts teardown. It keeps the last observation
// in child-observations.jsonl, writes the interruption witness of the check in progress and child
// where that observation is an end with no marker, and answers it and whether the wait settled.
func (r *staleBackgroundLive) observeInterruption(child *staleChild, original staleChildIdentity, from, to uint64) (staleChildEnd, bool) {
	var seen staleChildEnd
	observed := testwait.Holds(staleRelaunchWithin, 50*time.Millisecond, func() bool {
		seen = observeChildEnd(original, child.markerFile, os.ReadFile)
		return seen.ReadError == "" && (seen.ChildEnded || !seen.MarkerAbsent)
	})
	r.appendEvidence("child-observations.jsonl", seen)
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	writeInterruptionWitness(r.evidence, r.current, child.name, from, to, seen)
	return seen, observed
}

// reportedSince compares a plugin report with since at the client's precision.
// The plugin dates reports with Date.toISOString, which retains only milliseconds.
// A report made after since within the same millisecond is dated before since,
// so the bound is since's millisecond; reports from earlier milliseconds stay older.
func reportedSince(at *time.Time, since time.Time) bool {
	return at != nil && !at.Before(since.Truncate(time.Millisecond))
}

// reportsRunning is whether the row holds a running async job's report at or after
// since's millisecond.
func reportsRunning(row staleRow, since time.Time) bool {
	return row.ActivityBackground && reportedSince(row.ActivityAt, since) &&
		slices.Contains(strings.Split(row.ActivityKinds, ","), "async-job")
}

func TestStalePluginRunningReportAcceptsClientMillisecondPrecision(t *testing.T) {
	t.Parallel()
	sent := time.Date(2030, time.January, 1, 0, 0, 0, 123456789, time.UTC)
	// The client samples after the command but Date.toISOString retains only milliseconds.
	reported := sent.Add(time.Nanosecond).Truncate(time.Millisecond)
	previous := reported.Add(-time.Millisecond)
	next := reported.Add(time.Millisecond)
	for _, tc := range []struct {
		name string
		row  staleRow
		want bool
	}{
		{"reported-after-command-within-millisecond", staleRow{ActivityAt: &reported, ActivityBackground: true, ActivityKinds: "async-job"}, true},
		{"reported-next-millisecond", staleRow{ActivityAt: &next, ActivityBackground: true, ActivityKinds: "async-job"}, true},
		{"previous-millisecond-remains-stale", staleRow{ActivityAt: &previous, ActivityBackground: true, ActivityKinds: "async-job"}, false},
		{"missing-report", staleRow{ActivityBackground: true, ActivityKinds: "async-job"}, false},
		{"settled-report", staleRow{ActivityAt: &next, ActivityKinds: "async-job"}, false},
		{"other-kind", staleRow{ActivityAt: &next, ActivityBackground: true, ActivityKinds: "subagent"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reportsRunning(tc.row, sent); got != tc.want {
				t.Fatalf("reportsRunning(%s, %s) = %t, want %t",
					tc.row.describe(), sent.Format(time.RFC3339Nano), got, tc.want)
			}
		})
	}
}

// wakeOf is the first wake the daemon's state lists for token, of kind where kind is not "", and
// whether there is one.
func (r *staleBackgroundLive) wakeOf(token claim.Token, kind supervise.WakeKind) (api.WakeWaiting, bool) {
	for _, wake := range r.d.state().WakesWaiting {
		if wake.Claim == token && (kind == "" || wake.Kind == kind) {
			return wake, true
		}
	}
	return api.WakeWaiting{}, false
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// sameNumber is whether a decoded log attribute (a float64, decodeAttr's rule) is n.
func sameNumber(attr any, n uint64) bool {
	number, ok := attr.(float64)
	return ok && number == float64(n)
}

// holdLine matches the fixed daemon's hold line of token, with hold and trigger where each is not "".
func holdLine(token claim.Token, hold, trigger string) func(loggedRecord) bool {
	return func(rec loggedRecord) bool {
		return rec.Message == replacementHeldLine && rec.Attrs["claim"] == string(token) &&
			(hold == "" || rec.Attrs["hold"] == hold) && (trigger == "" || rec.Attrs["trigger"] == trigger)
	}
}

// passLine matches the stale-plugin lane's pass line.
func passLine(rec loggedRecord) bool { return rec.Message == stalePassLine }

// ---- what a failed run leaves -----------------------------------------------------------------------

// keepDiagnostics writes, before takeDown ends the panes and removes the Oh My Pi home, what a
// reader of a failed run needs beside the checks and the daemons' logs: model-requests.jsonl, every
// request each model stand-in took, in order (when, which stand-in, whether it was a turn's prompt,
// the plugin's side question or a subagent's own, and its last message's text, a tool's result
// included, cut at staleDiagnosticText bytes); model-rules.jsonl, each scripted answer and whether
// a request took it; sessions/ (keepSessionFiles); and panes/ (keepPaneScreens).
func (r *staleBackgroundLive) keepDiagnostics() {
	for _, s := range []*scriptedStandin{r.workers, r.controller} {
		if s == nil {
			continue
		}
		s.mu.Lock()
		seen := slices.Clone(s.seen)
		rules := make([]map[string]any, 0, len(s.rules))
		for i, rule := range s.rules {
			entry := map[string]any{"standin": s.name, "rule": i, "spent": rule.spent, "kind": "hold"}
			if rule.call != nil {
				entry["kind"], entry["input"] = "call "+rule.call.name, rule.call.input
			}
			rules = append(rules, entry)
		}
		s.mu.Unlock()
		for _, request := range seen {
			last := request.last
			if len(last) > staleDiagnosticText {
				last = last[:staleDiagnosticText]
			}
			r.appendEvidence("model-requests.jsonl", map[string]any{"at": request.at, "standin": s.name,
				"prompt": request.prompt, "side": request.side, "subagent": request.subagent, "last": last})
		}
		for _, rule := range rules {
			r.appendEvidence("model-rules.jsonl", rule)
		}
	}
	r.keepSessionFiles()
	r.keepPaneScreens()
}

// keepSessionFiles copies every Oh My Pi session file of the run into sessions/: each `.jsonl`
// under a `sessions` directory of the run's home (a profile's agent directory) or of the daemon's
// state directory (a pane's XDG data home), at its path below that directory. A session file is a
// pane's transcript: each prompt, model answer, tool call and tool result.
func (r *staleBackgroundLive) keepSessionFiles() {
	below := string(os.PathSeparator) + "sessions" + string(os.PathSeparator)
	for _, root := range []string{r.home, r.cfg.StateDir} {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			_, rest, ok := strings.Cut(path, below)
			if !ok {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			target := filepath.Join(r.evidence, "sessions", rest)
			if os.MkdirAll(filepath.Dir(target), 0o700) == nil {
				_ = os.WriteFile(target, data, 0o600)
			}
			return nil
		})
	}
}

// keepPaneScreens writes each pane of the daemon's tmux server, its whole history, to
// panes/<window>-<pane>.txt: what the shim and Oh My Pi printed outside the RPC stream.
func (r *staleBackgroundLive) keepPaneScreens() {
	out, err := r.tmux("list-panes", "-a", "-F", "#{pane_id} #{window_name}").Output()
	if err != nil {
		return
	}
	dir := filepath.Join(r.evidence, "panes")
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pane, window, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		screen, err := r.tmux("capture-pane", "-p", "-J", "-S", "-", "-t", pane).Output()
		if err != nil || os.MkdirAll(dir, 0o700) != nil {
			continue
		}
		name := strings.ReplaceAll(window, string(os.PathSeparator), "_") + "-" + strings.TrimPrefix(pane, "%") + ".txt"
		_ = os.WriteFile(filepath.Join(dir, name), screen, 0o600)
	}
}

// tmux is a command on the daemon's private tmux server: its socket, legion-<project>, under the
// run's TMUX_TMPDIR.
func (r *staleBackgroundLive) tmux(args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-L", "legion-" + strings.ToLower(r.cfg.Project)}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+r.tmuxDir, "TMUX=")
	return cmd
}
