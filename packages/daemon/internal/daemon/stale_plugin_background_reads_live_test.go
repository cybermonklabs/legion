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

func (r *staleBackgroundLive) fail(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("fail", detail)
	r.t.Fatalf("check %s: %s", r.current, detail)
}

func (r *staleBackgroundLive) void(format string, args ...any) {
	r.t.Helper()
	detail := fmt.Sprintf(format, args...)
	r.line("void", detail)
	r.t.Fatalf("check %s: void: %s", r.current, detail)
}

func (r *staleBackgroundLive) line(verdict, detail string) {
	text := fmt.Sprintf("check %s: %s %s", r.current, verdict, detail)
	fmt.Println(text)
	r.printed = true
	if file, err := os.OpenFile(filepath.Join(r.evidence, "checks.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_, _ = fmt.Fprintln(file, text)
		_ = file.Close()
	}
}

func (r *staleBackgroundLive) tokens() []claim.Token {
	tokens := make([]claim.Token, 0, len(r.order))
	for _, w := range r.order {
		tokens = append(tokens, w.token)
	}
	return tokens
}

func (r *staleBackgroundLive) flag(child *staleChild) {
	writeProofFile(r.t, child.flagFile, "end\n")
	r.note("created %s's flag at %s", child.name, time.Now().Format(time.RFC3339Nano))
}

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

func (r *staleBackgroundLive) awaitChildRunning(child *staleChild, within time.Duration) {
	r.t.Helper()
	r.await("child "+child.name+" to run", within, func() bool { return r.childRunning(child) })
}

func (r *staleBackgroundLive) childRunning(child *staleChild) bool {
	if _, err := os.Stat(child.markerFile); err == nil {
		return false
	}
	_, alive := childProcess(child)
	return alive
}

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

func reportNames(row staleRow, kind string, since time.Time) bool {
	if !row.ActivityBackground || row.ActivityAt == nil || !slices.Contains(strings.Split(row.ActivityKinds, ","), kind) {
		return false
	}
	if row.LastTurnStart != nil && row.ActivityAt.Before(row.LastTurnStart.Truncate(time.Microsecond)) {
		return false
	}
	return reportedSince(row.ActivityAt, since)
}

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

func (r *staleBackgroundLive) awaitIdle(token claim.Token, within time.Duration) time.Time {
	r.t.Helper()
	var since time.Time
	r.await(string(token)+" to read idle", within, func() bool {
		held := r.claim(token)
		if held.Pending != nil || (!twoTreeClaimHeldIn(held, supervise.StateReady) && !twoTreeClaimHeldIn(held, supervise.StateIdle)) {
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

func (r *staleBackgroundLive) awaitPasses(from, n int) {
	r.t.Helper()
	r.await(fmt.Sprintf("%d pass lines of the stale-plugin lane", n), time.Duration(n)*staleSweepWithin, func() bool {
		return r.daemon.countFrom(from, passLine) >= n
	})
}

func turnHolding(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return !seen.side && !seen.subagent && (strings.Contains(seen.last, marker) || strings.Contains(seen.conversation, marker))
	}
}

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

type replacement struct {
	oldGeneration uint64
	pid           int
	firstGone     time.Time
	firstNew      time.Time
	ahead         uint64
	moved         chan struct{}
	mu            sync.Mutex
}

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

type lifecycleChild struct {
	Name   string `json:"name"`
	PID    int    `json:"pid"`
	Alive  bool   `json:"alive"`
	Marked bool   `json:"marked"`
}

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

func (r *staleBackgroundLive) boundToMarker(token claim.Token, seen *replacement, marked time.Time) {
	r.t.Helper()
	if !seen.firstGone.After(marked) {
		r.fail("%s's old Oh My Pi %d was first read gone at %s, and the marker says %s", token, seen.pid, seen.firstGone.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
	if !seen.firstNew.After(marked) {
		r.fail("%s's row was first read at generation %d at %s, and the marker says %s", token, seen.oldGeneration+1, seen.firstNew.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
}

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

func (r *staleBackgroundLive) appendEvidence(name string, value any) {
	r.evidenceMu.Lock()
	defer r.evidenceMu.Unlock()
	appendEvidence(r.evidence, name, value)
}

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

func reportedSince(at *time.Time, since time.Time) bool {
	return at != nil && !at.Before(since.Truncate(time.Millisecond))
}

func reportsRunning(row staleRow, since time.Time) bool {
	return row.ActivityBackground && reportedSince(row.ActivityAt, since) &&
		slices.Contains(strings.Split(row.ActivityKinds, ","), "async-job")
}

func TestStalePluginRunningReportAcceptsClientMillisecondPrecision(t *testing.T) {
	t.Parallel()
	sent := time.Date(2030, time.January, 1, 0, 0, 0, 123456789, time.UTC)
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

func sameNumber(attr any, n uint64) bool {
	number, ok := attr.(float64)
	return ok && number == float64(n)
}

func holdLine(token claim.Token, hold, trigger string) func(loggedRecord) bool {
	return func(rec loggedRecord) bool {
		return rec.Message == replacementHeldLine && rec.Attrs["claim"] == string(token) &&
			(hold == "" || rec.Attrs["hold"] == hold) && (trigger == "" || rec.Attrs["trigger"] == trigger)
	}
}

func passLine(rec loggedRecord) bool { return rec.Message == stalePassLine }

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

func (r *staleBackgroundLive) tmux(args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-L", "legion-" + strings.ToLower(r.cfg.Project)}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+r.tmuxDir, "TMUX=")
	return cmd
}
