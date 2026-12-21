//go:build e2e

// The checks of stale_plugin_background_live_test.go's two runs, each a method its test calls
// through step, in the order the tests call them: the main run's Oh My Pi and tmux part and its
// host part, and the failed-read run's four. The main run's limit case is
// stale_plugin_background_limit_live_test.go's, and every main-run check before it waits on pass
// lines through awaitPassesInTime.
package daemon

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ---- the main run's Oh My Pi and tmux part ---------------------------------------------------------

// bootHold is boot-hold: the fixed daemon's boot pass holds W, R, D and H as background and M as
// unreported, relaunching none of them, parking no wake for any, and ending no child, and B and L,
// held there for the sweep's beacon and the limit case, keep their generations and children. Every
// fail line names the claims that have no hold line with trigger=boot yet, the fact a build before
// the fix (no hold line at all) or one whose boot pass reads no hold (no line with trigger=boot)
// shows. B and L are read too because a build before the fix spends the boot's one free credit on
// the first claim in token order, B, and the first sweep's on L. A claim with a child relaunched at
// the boot fails once the child pinned before the boot is observed (observeInterruption).
func (r *staleBackgroundLive) bootHold() {
	background, unreported := string(supervise.HoldBackground), string(supervise.HoldUnreported)
	want := map[string]string{"W": background, "R": background, "D": background, "H": background, "M": unreported}
	names := []string{"W", "R", "D", "H", "M"}
	unheld := func() []string {
		var missing []string
		for _, name := range names {
			if r.daemon.firstAfter(0, holdLine(r.byName[name].token, want[name], "boot")) == nil {
				missing = append(missing, name)
			}
		}
		return missing
	}
	deadline := time.Now().Add(staleSweepWithin)
	for {
		for _, name := range []string{"B", "L", "W", "R", "D", "H", "M"} {
			w := r.byName[name]
			was := r.before[w.token].Generation
			now := r.row(w.token)
			ended := w.child != nil && !r.childRunning(w.child)
			if ended && now.Generation == was {
				// A relaunch writes the generation before the runtime stops the child.
				now = r.row(w.token)
			}
			if now.Generation != was {
				r.relaunchedAtBoot(w, was, now.Generation, unheld())
			}
			if ended {
				r.fail("no hold line with trigger=boot for %v; child %s ended before its marker", unheld(), w.child.name)
			}
		}
		missing := unheld()
		if len(missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			r.fail("no hold line with trigger=boot for %v within %s of the fixed daemon's boot", missing, staleSweepWithin)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, name := range names {
		if wake, waiting := r.wakeOf(r.byName[name].token, ""); waiting {
			r.fail("%s waits on a %s wake due %s; a hold parks none", wake.Claim, wake.Kind, wake.DueAt.Format(time.RFC3339Nano))
		}
	}
	for _, name := range names {
		w := r.byName[name]
		line := r.daemon.firstAfter(0, holdLine(w.token, want[name], "boot"))
		if !sameNumber(line.Attrs["generation"], r.before[w.token].Generation) {
			r.fail("%s's hold line names generation %v, and its row %d", w.token, line.Attrs["generation"], r.before[w.token].Generation)
		}
	}
	r.holdMark = r.daemon.count()
	r.pass("W, R, D and H held background and M unreported at the boot, at their generations, no wake waiting; B and L kept their generations; children B0, L0, W, R0, D0 and H1 running")
}

// relaunchedAtBoot fails boot-hold for w, relaunched from generation from to to while boot-hold
// waited for the boot's hold lines, by the boot or by a sweep; a claim with a child fails only
// after the observation of that child, pinned before the boot.
func (r *staleBackgroundLive) relaunchedAtBoot(w *staleWorker, from, to uint64, unheld []string) {
	relaunched := fmt.Sprintf("no hold line with trigger=boot for %v; %s was relaunched while boot-hold waited for the boot's hold lines: generation %d, was %d", unheld, w.token, to, from)
	if w.child == nil {
		r.fail("%s", relaunched)
	}
	seen, observed := r.observeInterruption(w.child, w.original, from, to)
	r.fail("%s; original child %s %d/%d ended=%t markerAbsent=%t observed=%t readError=%q",
		relaunched, w.child.name, seen.PID, seen.StartTicks, seen.ChildEnded, seen.MarkerAbsent, observed, seen.ReadError)
}

// controllerRelaunch is controller-relaunch: the controller, stale and in its turn, is relaunched
// at once, outside the pacing, and its new process registers at the fixed contract.
func (r *staleBackgroundLive) controllerRelaunch() {
	was := r.before[r.controllerToken]
	var now staleRow
	r.await("the controller's relaunch onto the fixed contract", paneReady, func() bool {
		if wake, waiting := r.wakeOf(r.controllerToken, ""); waiting {
			r.fail("the controller's relaunch waits on a %s wake due %s; it is outside the pacing", wake.Kind, wake.DueAt.Format(time.RFC3339Nano))
		}
		now = r.row(r.controllerToken)
		return now.Generation == was.Generation+1 && now.PluginContract == r.fixedContract && supervise.SaidReady(supervise.ClaimState(now.State))
	})
	if lines := r.daemon.matching(holdLine(r.controllerToken, "", "")); len(lines) != 0 {
		r.fail("the controller was held: %v", recordAttrs(lines))
	}
	r.pass("relaunched in its turn from generation %d to %d, registered at contract %d, with no wake and no hold", was.Generation, now.Generation, now.PluginContract)
}

// missingReport is missing-report: over two pass lines after boot-hold M stays held unreported, at
// its generation.
func (r *staleBackgroundLive) missingReport() {
	m := r.byName["M"]
	r.awaitPassesInTime(r.holdMark, 2)
	if now := r.row(m.token); now.Generation != r.before[m.token].Generation {
		r.fail("M was relaunched with no report: generation %d, was %d", now.Generation, r.before[m.token].Generation)
	}
	r.pass("M kept generation %d over %d pass lines after boot-hold, held unreported", r.before[m.token].Generation, r.daemon.countFrom(r.holdMark, passLine))
}

// pacedTake is paced-take: D0 ends; the turn its result starts ends on a settled report; D's
// refresh takes the credit and runs at once; D is relaunched once, after D0's marker.
func (r *staleBackgroundLive) pacedTake() {
	d := r.byName["D"]
	watch := r.watchLifecycle(d, d.child)
	r.flag(d.child)
	marked := r.awaitMarker(d.child)
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(d.token, seen, marked)
	r.pass("D0 ended at %s; D's old Oh My Pi was first read gone at %s and its row at generation %d at %s",
		marked.Format(time.RFC3339Nano), seen.firstGone.Format(time.RFC3339Nano), seen.oldGeneration+1, seen.firstNew.Format(time.RFC3339Nano))
}

// pacedPark is paced-park: once D's new process has registered at the fixed contract, R0 ends and
// R's refresh parks its wake behind D's, waiting with a due time. Its lifecycle watch of R, which
// binds child R too, is the one r-refresh-once awaits (r.rWatch).
func (r *staleBackgroundLive) pacedPark() {
	d, rw := r.byName["D"], r.byName["R"]
	r.awaitRegistered(d.token, r.before[d.token].Generation+1)
	r.raceChild = r.newChild("R")
	r.rWatch = r.watchLifecycle(rw, rw.child, r.raceChild)
	r.flag(rw.child)
	r.awaitMarker(rw.child)
	var parked api.WakeWaiting
	r.await("R's plugin-refresh wake to park", staleSweepWithin, func() bool {
		if now := r.row(rw.token); now.Generation != r.before[rw.token].Generation {
			r.fail("R was relaunched rather than parked: generation %d", now.Generation)
		}
		var waiting bool
		parked, waiting = r.wakeOf(rw.token, supervise.WakePluginRefresh)
		return waiting
	})
	r.rDueAt = parked.DueAt
	r.pass("R's %s wake waits, due %s (%s from now)", parked.Kind, parked.DueAt.Format(time.RFC3339Nano), time.Until(parked.DueAt).Round(time.Second))
}

// race is race: one Envoy message carrying a new marker on R's session's consumer subject starts a
// turn whose `async` bash call starts child R, and the turn's next model request is held, so R
// stays in its turn.
func (r *staleBackgroundLive) race() {
	rw := r.byName["R"]
	marker := "STALE-RACE-" + randomSuffix(r.t)
	r.workers.callTool(turnHolding(marker), "bash", r.raceChild.bashCall())
	r.raceHeld = r.workers.hold(turnHolding(marker))
	r.publishMessage(r.claim(rw.token).Session, "Run the race check in the background. "+marker)
	r.raceHeld.await(&r.liveAgentProof, "the race turn's request after its bash call", time.Minute)
	r.awaitChildRunning(r.raceChild, time.Minute)
	original, err := captureChildIdentity(r.raceChild.pidFile, r.raceChild.markerFile, os.ReadFile)
	if err != nil {
		r.fail("pin original child R before its wake: %v", err)
	}
	r.raceOriginal = original
	if _, waiting := r.wakeOf(rw.token, supervise.WakePluginRefresh); !waiting {
		r.void("R's wake went before the race turn started child R (due %s, now %s)", r.rDueAt.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano))
	}
	r.pass("the message's turn started child R and is held at its next request; R's wake still waits, due in %s", time.Until(r.rDueAt).Round(time.Second))
}

// raceReport is race-report, before the wake's turn: the report naming child R running is
// recorded on R's row at its generation, at or after its last turn start; then the held request
// goes, the turn ends with child R running, and R reads idle. Both before R's dueAt, or the run
// is void.
func (r *staleBackgroundLive) raceReport() {
	rw := r.byName["R"]
	turn := r.row(rw.token).LastTurnStart
	since := time.Time{}
	if turn != nil {
		since = *turn
	}
	report := r.awaitReport(rw, "async-job", since, staleReportWithin)
	reported := time.Now()
	r.raceHeld.let()
	idle := r.awaitIdle(rw.token, time.Minute)
	if !reported.Before(r.rDueAt) || !idle.Before(r.rDueAt) {
		r.void("the report was recorded by %s and R read idle at %s, and R's wake was due at %s",
			reported.Format(time.RFC3339Nano), idle.Format(time.RFC3339Nano), r.rDueAt.Format(time.RFC3339Nano))
	}
	if !r.childRunning(r.raceChild) {
		r.fail("child R ended before the turn did")
	}
	r.pass("the report at %s (kinds %q) was recorded at generation %d; R read idle at %s; both before R's dueAt %s",
		report.ActivityAt.Format(time.RFC3339Nano), report.ActivityKinds, report.Generation, idle.Format(time.RFC3339Nano), r.rDueAt.Format(time.RFC3339Nano))
}

// raceChildAlive is race-child-alive, the wake's turn: child R still runs, R is not relaunched, and
// R's hold line says trigger wake, hold background.
func (r *staleBackgroundLive) raceChildAlive() {
	rw := r.byName["R"]
	from := r.daemon.count()
	gen := r.before[rw.token].Generation
	var line *loggedRecord
	var now staleRow
	r.await("R's wake's turn", time.Until(r.rDueAt)+staleSweepWithin, func() bool {
		line = r.daemon.firstAfter(from, holdLine(rw.token, "", "wake"))
		now = r.row(rw.token)
		return line != nil || now.Generation != gen
	})
	childAlive := r.childRunning(r.raceChild)
	if now.Generation == gen {
		now = r.row(rw.token)
	}
	if now.Generation != gen {
		seen, observed := r.observeInterruption(r.raceChild, r.raceOriginal, gen, now.Generation)
		r.fail("R was relaunched at its wake's turn: generation %d, was %d; original child %d/%d ended=%t markerAbsent=%t observed=%t readError=%q",
			now.Generation, gen, seen.PID, seen.StartTicks, seen.ChildEnded, seen.MarkerAbsent, observed, seen.ReadError)
	}
	if !childAlive {
		r.fail("child R ended at R's wake's turn, before its marker")
	}
	if line == nil || line.Attrs["hold"] != string(supervise.HoldBackground) {
		r.fail("R's hold line at its wake's turn reads %v; it is to say hold background", line)
	}
	r.pass("child R runs, R kept generation %d, and its hold line says trigger wake, hold background", gen)
}

// sweepHold is sweep-hold: over two pass lines after boot-hold, W keeps its generation, is not
// relaunched, and has no second hold line.
func (r *staleBackgroundLive) sweepHold() {
	w := r.byName["W"]
	r.awaitPassesInTime(r.holdMark, 2)
	if now := r.row(w.token); now.Generation != r.before[w.token].Generation {
		r.fail("W was relaunched: generation %d, was %d", now.Generation, r.before[w.token].Generation)
	}
	if lines := r.daemon.matching(holdLine(w.token, "", "")); len(lines) != 1 {
		r.fail("W has %d hold lines, want the boot's alone: %v", len(lines), recordAttrs(lines))
	}
	r.pass("W kept generation %d and one hold line over %d pass lines", r.before[w.token].Generation, r.daemon.countFrom(r.holdMark, passLine))
}

// refreshOnce is w-refresh-once (W, child W, a watch started here), r-refresh-once (R, child R,
// paced-park's watch) and limit-marker (L, child L0, a watch started there): the driver ends the
// child, and exactly one relaunch follows, bound to the marker through watch; the same session
// resumes; the new process registers at the fixed contract; launch_failures stays; no relaunch
// follows over two more pass lines. It reads no ended_work: a settled, idle replacement records
// none (supervise's recordEnd).
func (r *staleBackgroundLive) refreshOnce(w *staleWorker, child *staleChild, watch *replacement) {
	was := r.row(w.token)
	r.flag(child)
	marked := r.awaitMarker(child)
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(w.token, seen, marked)
	now := r.awaitRegistered(w.token, was.Generation+1)
	if now.Session != was.Session {
		r.fail("%s resumed session %q, not its own %q", w.token, now.Session, was.Session)
	}
	if now.LaunchFailures != was.LaunchFailures {
		r.fail("%s's launch_failures moved from %d to %d", w.token, was.LaunchFailures, now.LaunchFailures)
	}
	r.awaitPassesInTime(r.daemon.count(), 2)
	if after := r.row(w.token); after.Generation != was.Generation+1 {
		r.fail("%s was relaunched again: generation %d", w.token, after.Generation)
	}
	r.pass("child %s ended at %s; the old Oh My Pi was first read gone at %s and generation %d first read at %s; it registered at contract %d in session %s; launch_failures %d; no further relaunch over two pass lines",
		child.name, marked.Format(time.RFC3339Nano), seen.firstGone.Format(time.RFC3339Nano), now.Generation, seen.firstNew.Format(time.RFC3339Nano),
		now.PluginContract, now.Session, now.LaunchFailures)
}

// initialRegistration is initial-registration: I's held start goes, and its first registration,
// from the old plugin, is refused and relaunched uncharged; its replacement registers at the fixed
// contract.
func (r *staleBackgroundLive) initialRegistration() {
	i := r.byName["I"]
	was := r.row(i.token)
	from := r.daemon.count()
	sawStale := false
	writeProofFile(r.t, r.iFlag, "go\n")
	r.await("I's relaunch after its stale first registration", staleRelaunchWithin, func() bool {
		now := r.row(i.token)
		if now.Generation == was.Generation && now.PluginContract == r.oldContract {
			sawStale = true
		}
		return now.Generation == was.Generation+1
	})
	for _, line := range r.daemon.matchingFrom(from, func(rec loggedRecord) bool { return rec.Attrs["claim"] == string(i.token) }) {
		sawStale = sawStale || sameNumber(line.Attrs["pluginContract"], uint64(r.oldContract))
	}
	if !sawStale {
		r.fail("no read of I's row and no line of the daemon shows its first registration at the old contract %d", r.oldContract)
	}
	now := r.awaitRegistered(i.token, was.Generation+1)
	if now.LaunchFailures != was.LaunchFailures {
		r.fail("I's relaunch was charged: launch_failures %d, was %d", now.LaunchFailures, was.LaunchFailures)
	}
	r.pass("I registered at contract %d at generation %d, was relaunched uncharged, and generation %d registered at contract %d",
		r.oldContract, was.Generation, now.Generation, now.PluginContract)
}

// ---- the main run's host part ----------------------------------------------------------------------

// hostRegister is host-register: the old bundles under the stand-in host re-register H's live
// claim with its session, and their boot ready is served; the host still runs 10 s later.
func (r *staleBackgroundLive) hostRegister() {
	h := r.byName["H"]
	was := r.row(h.token)
	env, workspace := r.paneEnvironment(h, was)
	r.host = r.startHost(env, workspace, r.claim(h.token))
	answer := r.host.call(r, map[string]any{"op": "start"})
	register, ready := statusOf(answer, "register"), statusOf(answer, "ready")
	if register != http.StatusOK || ready != http.StatusNoContent {
		r.fail("the bundles' register was answered %d and their ready %d; want 200 and 204", register, ready)
	}
	select {
	case <-r.host.exited:
		r.fail("the host exited after its ready: %v", r.host.err)
	case <-time.After(staleHostAliveFor):
	}
	if alive := r.host.call(r, map[string]any{"op": "alive"}); alive["alive"] != true {
		r.fail("the host answered alive %v", alive["alive"])
	}
	if now := r.row(h.token); now.Generation != was.Generation {
		r.fail("H was relaunched by the re-registration: generation %d, was %d", now.Generation, was.Generation)
	}
	r.pass("register 200, ready 204, the host still runs %s later, H kept generation %d", staleHostAliveFor, was.Generation)
}

// hostActivity is host-activity: the bundle's own report names child H2, is answered 204, and H's
// row reads running.
func (r *staleBackgroundLive) hostActivity() {
	h := r.byName["H"]
	h2 := r.newChild("H2")
	r.host.h2 = h2
	r.host.call(r, map[string]any{"op": "child", "name": h2.name, "pidFile": h2.pidFile, "flagFile": h2.flagFile, "markerFile": h2.markerFile})
	r.awaitChildRunning(h2, time.Minute)
	sent := time.Now()
	answer := r.host.call(r, map[string]any{"op": "report"})
	if status := statusOf(answer, ""); status != http.StatusNoContent {
		r.fail("the bundle's report naming H2 was answered %d %v; want 204", status, answer["code"])
	}
	row := r.row(h.token)
	if !reportsRunning(row, sent) {
		r.fail("H's row reads %s after the report", row.describe())
	}
	r.pass("the bundle's report naming H2 was answered 204 and H's row reads %s", row.describe())
}

// hostFences is host-fences: a report with a wrong secret, another session or a malformed body is
// refused, and H's row still reads running.
func (r *staleBackgroundLive) hostFences() {
	h := r.byName["H"]
	before := r.row(h.token)
	for _, fence := range []struct {
		variant string
		status  int
	}{{"wrong-secret", http.StatusForbidden}, {"other-session", http.StatusForbidden}, {"malformed", http.StatusBadRequest}} {
		answer := r.host.call(r, map[string]any{"op": "raw-activity", "variant": fence.variant})
		if status := statusOf(answer, ""); status != fence.status {
			r.fail("a report with %s was answered %d %v; want %d", fence.variant, status, answer["code"], fence.status)
		}
	}
	after := r.row(h.token)
	if !after.ActivityBackground || !sameTime(after.ActivityAt, before.ActivityAt) || after.Generation != before.Generation {
		r.fail("H's row moved under the refused reports: was %s, now %s", before.describe(), after.describe())
	}
	r.pass("wrong secret 403, other session 403, malformed 400; H's row still reads %s", after.describe())
}

// hostReadRecord is host-read-record: the bundle's `legion` tool's read_record, which requests no
// grant, is answered with H's issue record, as the record route answers the claim's credential
// the bundle sends (stateReader).
func (r *staleBackgroundLive) hostReadRecord() {
	read := r.host.call(r, map[string]any{"op": "tool", "name": "legion", "args": map[string]any{"op": "read_record"}})
	if statusOf(read, "") != http.StatusOK || read["isError"] != false {
		r.fail("read_record was answered %v %v (isError %v) at %v; want 200", read["status"], read["code"], read["isError"], read["route"])
	}
	if text, _ := read["text"].(string); !strings.Contains(text, r.byName["H"].issue) {
		r.fail("read_record's text does not name H's issue %s: %q", r.byName["H"].issue, text)
	}
	r.pass("read_record at %v answered 200 with H's issue record", read["route"])
}

// hostGrantRefused is host-grant-refused: the bundle's `legion` tool's request_backward_move, with
// valid inputs, mints its grant first, which is refused 409 STALE_PLUGIN_CONTRACT, and it sends no
// request to the backward-move route.
func (r *staleBackgroundLive) hostGrantRefused() {
	logged := r.hostRequests()
	move := r.host.call(r, map[string]any{"op": "tool", "name": "legion", "args": map[string]any{
		"op": "request_backward_move", "to": "planning", "reason": "the stale plugin proof asks a move back to planning",
	}})
	requests := r.hostRequests()[len(logged):]
	grants := 0
	for _, request := range requests {
		route := fmt.Sprint(request["route"])
		switch {
		case route == staleGrantRoute && request["method"] == http.MethodPost:
			grants++
			if statusOf(request, "") != http.StatusConflict || request["code"] != staleRefusalCode {
				r.fail("POST %s was answered %v %v; want 409 %s", staleGrantRoute, request["status"], request["code"], staleRefusalCode)
			}
		case strings.Contains(route, "backward"):
			r.fail("the tool sent %v %s after its grant was refused", request["method"], route)
		}
	}
	if grants != 1 || move["isError"] != true {
		r.fail("the host's log holds %d grant requests for request_backward_move (isError %v): %v", grants, move["isError"], requests)
	}
	r.pass("POST %s answered 409 %s and no backward-move request: %v", staleGrantRoute, staleRefusalCode, requests)
}

// hostRefreshOnce is host-refresh-once: H1 ends; once the turn its result starts in H's pane has
// started and ended (last_turn_start past H1's marker, and H idle), the pane's own report from
// that turn, made with the secret the host's re-registration replaced, has changed nothing, and
// the driver ends H2, so the host's settled report is dated after H's last turn start. That report
// gives exactly one relaunch of H, bound to both markers.
func (r *staleBackgroundLive) hostRefreshOnce() {
	h := r.byName["H"]
	was := r.row(h.token)
	watch := r.watchLifecycle(h, h.child, r.host.h2)
	r.flag(h.child)
	h1 := r.awaitMarker(h.child)
	r.await("the turn H1's result starts in H's pane to start", staleReportWithin, func() bool {
		now := r.row(h.token)
		return now.LastTurnStart != nil && now.LastTurnStart.After(h1)
	})
	r.awaitIdle(h.token, staleReportWithin)
	if now := r.row(h.token); !now.ActivityBackground || !sameTime(now.ActivityAt, was.ActivityAt) || now.Generation != was.Generation {
		r.fail("the pane's report after H1, made with its replaced secret, reached H's row: was %s, now %s", was.describe(), now.describe())
	}
	r.flag(r.host.h2)
	h2 := r.awaitMarker(r.host.h2)
	if status := statusOf(r.host.call(r, map[string]any{"op": "report"}), ""); status != http.StatusNoContent {
		r.fail("the host's settled report was answered %d; want 204", status)
	}
	seen := watch.await(r, staleRelaunchWithin)
	r.boundToMarker(h.token, seen, h1)
	r.boundToMarker(h.token, seen, h2)
	now := r.awaitRegistered(h.token, was.Generation+1)
	r.awaitPassesInTime(r.daemon.count(), 1)
	if after := r.row(h.token); after.Generation != was.Generation+1 {
		r.fail("H was relaunched again: generation %d", after.Generation)
	}
	r.pass("the pane's report after H1 changed nothing; H2 ended at %s; one relaunch to generation %d at contract %d, H's old Oh My Pi first read gone at %s and its next generation at %s, after both markers",
		h2.Format(time.RFC3339Nano), now.Generation, now.PluginContract, seen.firstGone.Format(time.RFC3339Nano), seen.firstNew.Format(time.RFC3339Nano))
}

// hostOldGeneration is host-old-generation: the driver delivers H's new process one task, whose
// prompt the stand-in answers with an `async` bash call that starts child H3, and H's row reads
// running at its new generation. The host then emits one turn, whose session_stop makes the old
// bundle send its turn-end report naming no job, with the secret of H's old generation: 403, and
// the row still reads running, its activity_at unchanged. The route answers 204 for a report it
// drops as for one it writes, so the row is read after any answer, and a fail at another answer
// names that read (rowAfterOldReport).
func (r *staleBackgroundLive) hostOldGeneration() {
	h := r.byName["H"]
	gen := r.row(h.token).Generation
	h3 := r.newChild("H3")
	marker := "STALE-H3-" + randomSuffix(r.t)
	r.workers.callTool(turnHolding(marker), "bash", h3.bashCall())
	r.awaitIdle(h.token, staleReportWithin)
	sent := time.Now()
	r.deliver(h.token, "Run the second background check. "+marker)
	r.awaitChildRunning(h3, time.Minute)
	running := r.awaitReport(h, "async-job", sent, staleReportWithin)
	if running.Generation != gen {
		r.fail("H's running report is at generation %d, not its new %d", running.Generation, gen)
	}
	answer := r.host.call(r, map[string]any{"op": "turn"})
	status := statusOf(answer, "")
	after := r.row(h.token)
	if status != http.StatusForbidden {
		r.fail("the old generation's turn-end report was answered %d %v; want 403; %s", status, answer["code"], rowAfterOldReport(status, gen, after))
	}
	if after.Generation != gen || !reportsRunning(after, sent) || !sameTime(after.ActivityAt, running.ActivityAt) {
		r.fail("H's row at generation %d moved under the old generation's report: was %s, now %s", gen, running.describe(), after.describe())
	}
	r.watchLifecycle(h, h3)
	r.flag(h3)
	r.pass("the old generation's zero-work turn-end report was answered 403; generation %d's row still reads %s", gen, after.describe())
}

// rowAfterOldReport is H's row as host-old-generation reads it after the old generation's report,
// beside that report's answer and the generation H's new process runs at, in the field form
// stale-plugin-background-controls.sh's judgement of d-generation matches rather than prose.
func rowAfterOldReport(answered int, current uint64, row staleRow) string {
	at := "none"
	if row.ActivityAt != nil {
		at = row.ActivityAt.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("row-after-old-report answered=%d current=%d generation=%d state=%s running=%t reportAt=%s kinds=%q",
		answered, current, row.Generation, row.State, row.ActivityBackground, at, row.ActivityKinds)
}

// noRefusal is no-refusal: from the fixed daemon's boot to now, it refused no ready and no activity
// report of W, R, D or H as a call on another plugin contract.
func (r *staleBackgroundLive) noRefusal() {
	tokens := map[string]bool{}
	for _, name := range []string{"W", "R", "D", "H"} {
		tokens[string(r.byName[name].token)] = true
	}
	refused := r.daemon.matching(func(rec loggedRecord) bool {
		route := fmt.Sprint(rec.Attrs["route"])
		return rec.Message == noInstallStaleRefused && tokens[fmt.Sprint(rec.Attrs["claim"])] &&
			(route == noInstallReadyRoute || route == noInstallActivityRoute)
	})
	if len(refused) != 0 {
		r.fail("%d refusals of a drained route: %v", len(refused), recordAttrs(refused))
	}
	r.pass("no refusal of claims/ready or claims/activity for W, R, D or H in the fixed daemon's %d lines", r.daemon.count())
}

// ---- the failed-read run ---------------------------------------------------------------------------

// faultBootHold is fault-boot-hold: under the old daemon F's task started child F1 and F's row read
// running (underTheOldDaemon); the faulted fixed daemon's boot holds F as background.
func (r *staleBackgroundLive) faultBootHold() {
	f := r.byName["F"]
	line := r.awaitLogFrom("F's boot hold line", 0, staleSweepWithin, holdLine(f.token, string(supervise.HoldBackground), "boot"))
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched after its boot hold line: generation %d, was %d", now.Generation, r.before[f.token].Generation)
	}
	if !r.childRunning(f.child) {
		r.fail("child F1 ended at the boot")
	}
	r.holdMark = r.daemon.count()
	r.pass("F's row read %s under the old daemon; the faulted daemon's boot held it: %v", r.before[f.token].describe(), line.Attrs)
}

// readFailedHold is read-failed-hold: once the fault file exists, F's hold line names read-failed
// and the overlay's error within two pass lines, which show the sweep still read the claims; F
// keeps its generation and child F1 runs.
func (r *staleBackgroundLive) readFailedHold() {
	f := r.byName["F"]
	r.faultMark = r.daemon.count()
	writeProofFile(r.t, r.faultFile, "the failed-read run's fault\n")
	var line *loggedRecord
	r.await("F's hold line naming read-failed", 2*staleSweepWithin, func() bool {
		line = r.daemon.firstAfter(r.faultMark, holdLine(f.token, string(supervise.HoldReadFailed), ""))
		if line == nil && r.daemon.countFrom(r.faultMark, passLine) >= 2 {
			r.fail("two pass lines went by after the fault file and F wrote no read-failed hold line")
		}
		return line != nil
	})
	if !strings.Contains(fmt.Sprint(line.Attrs["error"]), staleFaultFile) {
		r.fail("F's read-failed hold line names the error %v, not the overlay's", line.Attrs["error"])
	}
	if r.daemon.countFrom(r.faultMark, passLine) == 0 {
		r.await("a pass line after the fault file", staleSweepWithin, func() bool { return r.daemon.countFrom(r.faultMark, passLine) > 0 })
	}
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched while its activity read failed: generation %d", now.Generation)
	}
	if !r.childRunning(f.child) {
		r.fail("child F1 ended while F's read failed")
	}
	r.pass("F's hold line says read-failed with %q; F kept generation %d; child F1 runs; the sweep still posts its pass line", line.Attrs["error"], r.before[f.token].Generation)
}

// readFailedMarker is read-failed-marker: F1 ends and the turn its result starts records a settled
// report on F's row; over two pass lines after that turn's end F keeps its generation, and every
// hold line of F since the fault file names read-failed.
func (r *staleBackgroundLive) readFailedMarker() {
	f := r.byName["F"]
	r.f1Watch = r.watchLifecycle(f, f.child)
	r.flag(f.child)
	r.f1Marked = r.awaitMarker(f.child)
	var settled staleRow
	r.await("F's settled report after F1", staleReportWithin, func() bool {
		settled = r.row(f.token)
		return !settled.ActivityBackground && reportedSince(settled.ActivityAt, r.f1Marked) && settled.Generation == r.before[f.token].Generation
	})
	r.awaitIdle(f.token, staleReportWithin)
	r.awaitPasses(r.daemon.count(), 2)
	if now := r.row(f.token); now.Generation != r.before[f.token].Generation {
		r.fail("F was relaunched while its activity read failed: generation %d", now.Generation)
	}
	for _, line := range r.daemon.matchingFrom(r.faultMark, holdLine(f.token, "", "")) {
		if line.Attrs["hold"] != string(supervise.HoldReadFailed) {
			r.fail("F's hold line after the fault file says %v: %v", line.Attrs["hold"], line.Attrs)
		}
	}
	r.pass("F1 ended at %s; F's row reads %s; over two pass lines F kept generation %d, every hold line read-failed",
		r.f1Marked.Format(time.RFC3339Nano), settled.describe(), r.before[f.token].Generation)
}

// readRecovered is read-recovered: once the fault file goes, exactly one relaunch of F follows,
// bound to F1's marker through the lifecycle watch started at F1's flag, and F's new process
// registers at the fixed contract.
func (r *staleBackgroundLive) readRecovered() {
	f := r.byName["F"]
	was := r.row(f.token)
	if err := os.Remove(r.faultFile); err != nil {
		r.t.Fatal(err)
	}
	seen := r.f1Watch.await(r, staleRelaunchWithin)
	r.boundToMarker(f.token, seen, r.f1Marked)
	now := r.awaitRegistered(f.token, was.Generation+1)
	r.awaitPasses(r.daemon.count(), 1)
	if after := r.row(f.token); after.Generation != was.Generation+1 {
		r.fail("F was relaunched again: generation %d", after.Generation)
	}
	r.pass("one relaunch to generation %d at contract %d; F's old Oh My Pi first read gone at %s, after F1's marker %s",
		now.Generation, now.PluginContract, seen.firstGone.Format(time.RFC3339Nano), r.f1Marked.Format(time.RFC3339Nano))
}
