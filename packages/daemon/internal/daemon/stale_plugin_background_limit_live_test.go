//go:build e2e

// The limit case of stale_plugin_background_live_test.go's main run, its last five checks: a
// stale-plugin refresh the replacement hold defers past `worker_background_hours` tells the owner
// of the held role's issue once for the hold, once more for a task that comes to wait after that
// telling and waits past the limit, and the hold goes on, the held role's work with it.
//
// The run's legion.yaml makes the limit short (staleLimit). Worker L is held at the fixed boot
// with its child L0 running and a task of the operator's queued right after that boot, which
// waits, since a stale claim's task is held for its replacement; beacon B is held with no task
// until its first telling, and then given one. No architect is seeded: each telling goes to the
// role topic of its issue's root architect, which no claim holds, and the driver reads it from
// the noticeListener's publishes there.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The limit case's bounds.
const (
	// staleLimit is the run's `worker_background_hours`, 0.3 hours, and staleLimitSentence how a
	// telling names it. It is set from the measured run: the fixed daemon booted 8m24s after the
	// old one, and the last hold of another role ended 10m18s after that boot (H's relaunch), so
	// 18 minutes leaves every role but L and B untold.
	staleLimit         = 18 * time.Minute
	staleLimitSentence = "The limit is 18m0s."
	// staleSilence is the run's `worker_silence_minutes`, at its floor: the loader holds
	// `worker_background_hours` above it.
	staleSilence = 16 * time.Minute
	// staleLimitMargin is how long past the fixed boot plus the limit limit-child-alive watches L:
	// a replacement in place of the telling waits for the sweep that first finds the hold past the
	// limit, for one more sweep where B's replacement takes the refresh gate's one credit first,
	// and for its relaunch.
	staleLimitMargin = 2*staleSweepWithin + staleRelaunchWithin
	// staleTellingWithin bounds a telling from the moment it is due: the decision or sweep that
	// finds it due, then the outbox's publish of the notice it queued.
	staleTellingWithin = staleSweepWithin + time.Minute
)

// staleLimitActions is each act a telling of a held phase worker names, in its order. It is
// written here and not read from the daemon, so a telling whose acts drift fails limit-told.
var staleLimitActions = []string{
	"let the work end in the session of the role",
	"ask the controller to stop the role (in a turn, the stop ends the turn)",
	"ask the controller to suspend the role and then resume it (in a turn, the suspend occurs at the end of the turn or at the stop timeout)",
	"ask the controller to start a fresh session of the role (only when the role is not in a turn)",
	"move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move occurs at the end of the turn)",
}

// staleTelling is one refresh-held notice the listener took, as followTellings first read it:
// the topic it was published on, the worker whose owner that topic is ("" for any other), the
// notice, when the driver first read it, and that worker's row at that read, whose report the
// telling names.
type staleTelling struct {
	Topic  string        `json:"topic"`
	Worker string        `json:"worker"`
	Seen   time.Time     `json:"seen"`
	Notice record.Notice `json:"notice"`
	row    staleRow
}

// pinLimitChild pins child L0 before the fixed daemon boots, while it runs with no marker, and
// starts the limit case's clock: limit-child-alive's witness names that process alone, and
// limitFrom is no later than any hold the fixed daemon starts.
func (r *staleBackgroundLive) pinLimitChild() {
	l := r.byName["L"]
	original, err := captureChildIdentity(l.child.pidFile, l.child.markerFile, os.ReadFile)
	if err != nil {
		r.t.Fatalf("pin child L0 before the fixed daemon's boot: %v", err)
	}
	r.limitOriginal = original
	r.limitFrom = time.Now()
}

// queueLimitTask gives L a task of the operator's right after the fixed daemon's boot. L is
// stale, so the task waits for L's replacement, and L's telling names it.
func (r *staleBackgroundLive) queueLimitTask() {
	l := r.byName["L"]
	marker := "STALE-L-TASK-" + randomSuffix(r.t)
	r.deliver(l.token, "Run the limit check of this issue. "+marker)
	task, err := r.waitingTask(l, marker)
	if err != nil {
		r.t.Fatal(err)
	}
	r.limitTask = task
	r.note("L's task %s waits, queued at %s", task.ID, task.QueuedAt.Format(time.RFC3339Nano))
}

// queueLaterTask gives B a task of the operator's once B's first telling is read. That telling
// wrote its told mark before it was published, so the task is queued after it and is a wait of
// its own.
func (r *staleBackgroundLive) queueLaterTask() {
	b := r.byName["B"]
	marker := "STALE-B-LATER-" + randomSuffix(r.t)
	r.deliver(b.token, "Run the later background check. "+marker)
	task, err := r.waitingTask(b, marker)
	if err != nil {
		r.fail("%v", err)
	}
	r.laterTask = task
	r.note("B's later task %s waits, queued at %s", task.ID, task.QueuedAt.Format(time.RFC3339Nano))
}

// waitingTask is w's pending task as the operator's listing shows it, once that is the task
// carrying marker and no turn has taken it.
func (r *staleBackgroundLive) waitingTask(w *staleWorker, marker string) (*api.DeliveryView, error) {
	pending := r.claim(w.token).Pending
	if pending == nil || !strings.Contains(pending.Task, marker) || pending.ConfirmedAt != nil {
		return nil, fmt.Errorf("%s's pending task is %+v, not the waiting task carrying %s", w.token, pending, marker)
	}
	return pending, nil
}

// ownerTopic is the role topic of the root architect of w's issue, which owns w's tellings.
func (r *staleBackgroundLive) ownerTopic(w *staleWorker) string {
	architect, err := claim.NewToken(r.project, w.issue, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	return notify.RoleTopicPrefix + string(architect)
}

// followTellings reads the publishes the listener took since its last read and keeps each
// refresh-held notice among them, with when it was first read, in tellings.jsonl too. At the read
// that first finds B's telling it queues B's later task (queueLaterTask). Each limit check calls it
// at every poll of its wait, so a telling is first read within a poll of its publish.
func (r *staleBackgroundLive) followTellings() {
	for _, published := range r.notices.acceptedSince(r.tellingsRead) {
		r.tellingsRead++
		var kind struct {
			Kind record.NoticeKind `json:"kind"`
		}
		if err := json.Unmarshal([]byte(published.Payload), &kind); err != nil {
			r.fail("the listener took a payload on %s that is no JSON object: %v", published.Topic, err)
		}
		if kind.Kind != record.RefreshHeldNotice {
			continue
		}
		told := staleTelling{Topic: published.Topic, Seen: time.Now()}
		if err := json.Unmarshal([]byte(published.Payload), &told.Notice); err != nil {
			r.fail("decode the refresh-held notice on %s: %v", published.Topic, err)
		}
		for _, name := range []string{"L", "B"} {
			if w := r.byName[name]; published.Topic == r.ownerTopic(w) {
				told.Worker, told.row = name, r.row(w.token)
			}
		}
		r.tellings = append(r.tellings, told)
		r.appendEvidence("tellings.jsonl", told)
	}
	if r.laterTask == nil && len(r.tellingsOf("B")) > 0 {
		r.queueLaterTask()
	}
}

// tellingsOf is every telling read on the owner topic of the worker name, oldest first.
func (r *staleBackgroundLive) tellingsOf(name string) []staleTelling {
	var of []staleTelling
	for _, told := range r.tellings {
		if told.Worker == name {
			of = append(of, told)
		}
	}
	return of
}

// awaitTellings polls, following the tellings, until done holds or until has passed, and answers
// whether done held. A deadline already passed polls once.
func (r *staleBackgroundLive) awaitTellings(until time.Time, done func() bool) bool {
	for {
		r.followTellings()
		if done() {
			return true
		}
		if time.Now().After(until) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// noOtherTellings fails the check where a refresh-held telling went anywhere but L's or B's owner:
// W, R, D, H, I and M are relaunched before the limit, and the controller is never held.
func (r *staleBackgroundLive) noOtherTellings() {
	for _, told := range r.tellings {
		if told.Worker == "" {
			r.fail("a refresh-held telling went to %s, which owns neither L nor B: %q", told.Topic, told.Notice.Reason)
		}
	}
}

// heldSince is the start of the hold of w's launch at the fixed boot, as the store keeps it.
func (r *staleBackgroundLive) heldSince(w *staleWorker) time.Time {
	var since time.Time
	err := r.st.Pool().QueryRow(context.Background(), `select held_since from stale_refresh_holds
		where claim_token = $1 and generation = $2`, string(w.token), int64(r.before[w.token].Generation)).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		r.fail("the store keeps no hold's start for %s at generation %d", w.token, r.before[w.token].Generation)
	}
	if err != nil {
		r.t.Fatalf("read the hold's start of %s: %v", w.token, err)
	}
	return since
}

// boundToBoot holds that w's hold began at the fixed boot: at or after the driver started the
// fixed daemon, and no later than w's hold line with trigger=boot, which the daemon writes after
// it has told the hold's decision. The log's time holds milliseconds, hence the millisecond of
// slack.
func (r *staleBackgroundLive) boundToBoot(w *staleWorker, since time.Time) {
	line := r.daemon.firstAfter(0, holdLine(w.token, "", "boot"))
	if line == nil {
		r.fail("%s has no hold line with trigger=boot, so its hold did not begin at the fixed boot", w.token)
	}
	if since.Before(r.limitFrom.Truncate(time.Millisecond)) || since.After(line.at.Add(time.Millisecond)) {
		r.fail("%s's hold began at %s; the fixed daemon started at %s and wrote %s's boot hold line at %s",
			w.token, since.Format(time.RFC3339Nano), r.limitFrom.Format(time.RFC3339Nano), w.token, line.at.Format(time.RFC3339Nano))
	}
}

// tellingWords is the driver's own reading of what a telling of w's held refresh says, sentence by
// sentence: the held role and its issue, the hold's start since, the limit, the class background,
// the report row holds, the waiting task (nil: none) and a phase worker's acts.
func tellingWords(w *staleWorker, since time.Time, row staleRow, task *api.DeliveryView) []string {
	waits := "No task waits for the refresh."
	switch {
	case task != nil && task.Phase == "":
		waits = fmt.Sprintf("Task %s waits for the refresh.", task.ID)
	case task != nil:
		waits = fmt.Sprintf("Task %s (%s) waits for the refresh.", task.ID, task.Phase)
	}
	return []string{
		fmt.Sprintf("The plugin refresh of %s on %s is held since %s.", claim.RoleImplementer, w.issue, since.UTC().Format(time.RFC3339)),
		staleLimitSentence,
		"Reason: the process reported that its background work runs.",
		fmt.Sprintf("Last report: %s, background work runs (%s).", row.ActivityAt.UTC().Format(time.RFC3339),
			strings.Join(strings.Split(row.ActivityKinds, ","), ", ")),
		waits,
		"The hold continues and the work continues.",
		"To end the hold, do one of these: " + strings.Join(staleLimitActions, "; ") + ".",
		"Read the state of the role before you do an action, because the hold can end before you get this notice.",
	}
}

// tellingMismatch is why told is not the telling of w's hold that began at since with task
// waiting, "" where it is: its role, its hold's start, its phase (the task's), and its reason
// against tellingWords, naming the first sentence that differs.
func tellingMismatch(w *staleWorker, told staleTelling, since time.Time, task *api.DeliveryView) string {
	notice := told.Notice
	phase := ""
	if task != nil {
		phase = string(task.Phase)
	}
	switch {
	case notice.Role != claim.RoleImplementer:
		return fmt.Sprintf("names the role %q, not %s", notice.Role, claim.RoleImplementer)
	case notice.HeldSince == nil || !notice.HeldSince.Equal(since):
		return fmt.Sprintf("names the hold's start %v, and the store keeps %s", notice.HeldSince, since.Format(time.RFC3339Nano))
	case string(notice.Phase) != phase:
		return fmt.Sprintf("names the phase %q, and its task's is %q", notice.Phase, phase)
	case !told.row.ActivityBackground || told.row.ActivityAt == nil || told.row.ActivityKinds == "":
		return fmt.Sprintf("was first read while %s's row reads %s, which names no running work", w.token, told.row.describe())
	}
	rest := notice.Reason
	for _, sentence := range tellingWords(w, since, told.row, task) {
		if !strings.HasPrefix(rest, sentence) {
			return fmt.Sprintf("says %q where %q is due", rest, sentence)
		}
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, sentence), " ")
	}
	if rest != "" {
		return fmt.Sprintf("says %q after its last sentence", rest)
	}
	return ""
}

// writeLimitWitness writes limit-interrupted-work.jsonl, the witness that L was replaced in place
// of its telling with its original child L0 unfinished: only for an observed end of the child
// pinned before the fixed boot, its marker absent, no read error and L's generation moved. It
// writes nothing otherwise, which the limit controls read as no witness. Call it before fail,
// whose Fatalf starts teardown.
func (r *staleBackgroundLive) writeLimitWitness(from, to uint64, seen staleChildEnd) {
	if seen.PID <= 0 || seen.StartTicks == 0 || from == 0 || to <= from || seen.ObservedAt.IsZero() ||
		!seen.ChildEnded || !seen.MarkerAbsent || seen.ReadError != "" {
		return
	}
	r.appendEvidence("limit-interrupted-work.jsonl", struct {
		Check string `json:"check"`
		Child string `json:"child"`
		staleChildEnd
		FromGeneration uint64 `json:"fromGeneration"`
		ToGeneration   uint64 `json:"toGeneration"`
	}{Check: "limit-child-alive", Child: "L0", staleChildEnd: seen, FromGeneration: from, ToGeneration: to})
}

// awaitPassesInTime is awaitPasses for a check before the limit case. In a run at the measured
// pace each such wait ends before the fixed boot plus the limit, so every hold those checks read
// ends before any is due a telling; a wait that ends later is a run too slow to tell such a hold
// from one told late, and voids the run. Each end goes to pass-waits.jsonl. The limit case's own
// waits, and the failed-read run's, are awaitPasses alone.
func (r *staleBackgroundLive) awaitPassesInTime(from, n int) {
	r.awaitPasses(from, n)
	if r.limitFrom.IsZero() || r.limitChecks {
		return
	}
	ended, bound := time.Now(), r.limitFrom.Add(staleLimit)
	r.appendEvidence("pass-waits.jsonl", map[string]any{"check": r.current, "passLines": n, "ended": ended, "bound": bound})
	if !ended.Before(bound) {
		r.void("the wait for %d pass lines ended at %s, past the fixed boot plus the limit, %s: a hold this check reads may have stood past the limit",
			n, ended.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	}
}

// ---- the limit case's checks -------------------------------------------------------------------

// limitChildAlive is limit-child-alive: until the fixed boot plus the limit and staleLimitMargin,
// L keeps its generation and its original child L0 runs. Where L's generation moves, the driver
// observes the pinned L0 until it is seen ended or marked, or staleRelaunchWithin passes, keeps
// what it saw in limit-child-observations.jsonl, and writes the witness before the failure.
func (r *staleBackgroundLive) limitChildAlive() {
	r.limitChecks = true
	l := r.byName["L"]
	gen := r.before[l.token].Generation
	until := r.limitFrom.Add(staleLimit + staleLimitMargin)
	var now staleRow
	r.awaitTellings(until, func() bool {
		now = r.row(l.token)
		if now.Generation == gen && !r.childRunning(l.child) {
			r.fail("child L0 ended while L kept generation %d, before its flag", gen)
		}
		return now.Generation != gen
	})
	if now.Generation != gen {
		var seen staleChildEnd
		observed := testwait.Holds(staleRelaunchWithin, 50*time.Millisecond, func() bool {
			seen = observeChildEnd(r.limitOriginal, l.child.markerFile, os.ReadFile)
			return seen.ReadError == "" && (seen.ChildEnded || !seen.MarkerAbsent)
		})
		r.appendEvidence("limit-child-observations.jsonl", seen)
		r.writeLimitWitness(gen, now.Generation, seen)
		r.fail("L was relaunched %s after the fixed boot: generation %d, was %d; original child L0 %d/%d ended=%t markerAbsent=%t observed=%t readError=%q",
			time.Since(r.limitFrom).Round(time.Second), now.Generation, gen, seen.PID, seen.StartTicks, seen.ChildEnded, seen.MarkerAbsent, observed, seen.ReadError)
	}
	r.pass("through %s, the fixed boot plus the limit %s and %s, L kept generation %d and child L0 runs",
		until.Format(time.RFC3339Nano), staleLimit, staleLimitMargin, gen)
}

// limitTold is limit-told: L's first telling reached L's owner, past its hold's start plus the
// limit, with every field of the telling's words, its task named; B's first telling reached B's,
// naming no task; and no other owner was told. Each hold began at the fixed boot, and each
// telling names the start the store keeps.
func (r *staleBackgroundLive) limitTold() {
	if !r.awaitTellings(r.limitFrom.Add(staleLimit+staleTellingWithin), func() bool {
		return len(r.tellingsOf("L")) > 0 && len(r.tellingsOf("B")) > 0
	}) {
		r.fail("by the fixed boot plus the limit and %s, L's owner topic took %d refresh-held tellings and B's %d; each is due one",
			staleTellingWithin, len(r.tellingsOf("L")), len(r.tellingsOf("B")))
	}
	r.noOtherTellings()
	var read []string
	for _, held := range []struct {
		name string
		task *api.DeliveryView
	}{{"L", r.limitTask}, {"B", nil}} {
		w := r.byName[held.name]
		since := r.heldSince(w)
		r.boundToBoot(w, since)
		first := r.tellingsOf(held.name)[0]
		if !first.Seen.After(since.Add(staleLimit)) {
			r.fail("%s's telling was first read at %s, before its hold's start %s plus the limit", held.name,
				first.Seen.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
		}
		if why := tellingMismatch(w, first, since, held.task); why != "" {
			r.fail("%s's telling on %s %s", held.name, first.Topic, why)
		}
		read = append(read, fmt.Sprintf("%s's at %s (held since %s)", held.name, first.Seen.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano)))
	}
	r.pass("%s, each with every field; L's names its task %s, B's none; no other owner told", strings.Join(read, ", "), r.limitTask.ID)
}

// limitToldOnce is limit-told-once: over the next two pass lines, L's owner and B's owner are each
// told nothing more of their holds, and no other owner is told.
func (r *staleBackgroundLive) limitToldOnce() {
	from := r.daemon.count()
	if !r.awaitTellings(time.Now().Add(2*staleSweepWithin), func() bool { return r.daemon.countFrom(from, passLine) >= 2 }) {
		r.fail("the stale-plugin lane wrote %d pass lines within %s", r.daemon.countFrom(from, passLine), 2*staleSweepWithin)
	}
	r.noOtherTellings()
	if told := r.tellingsOf("L"); len(told) != 1 {
		r.fail("L's owner was told %d times: %s; L's hold is due one telling", len(told), seenTimes(told))
	}
	if told := r.holdTellingsOfB(); len(told) != 1 {
		r.fail("B's owner was told of B's hold %d times: %s; it is due one telling", len(told), seenTimes(told))
	}
	r.pass("over two pass lines past them, L and B each have their one telling of their holds")
}

// limitLaterTask is limit-later-task: B's later task, queued once B's first telling was read,
// waits past the limit, and B's owner is told once more, naming that task, with every other field
// of B's hold as before; L is still told once, and no other owner at all.
func (r *staleBackgroundLive) limitLaterTask() {
	b := r.byName["B"]
	due := r.laterTask.QueuedAt.Add(staleLimit)
	var later *staleTelling
	if !r.awaitTellings(due.Add(staleTellingWithin), func() bool {
		later = r.laterTelling()
		return later != nil
	}) {
		r.fail("B's later task %s, queued at %s, waited past the limit at %s, and no telling named it within %s",
			r.laterTask.ID, r.laterTask.QueuedAt.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano), staleTellingWithin)
	}
	if !later.Seen.After(due) {
		r.fail("the telling of B's later task was first read at %s, before the task, queued at %s, had waited the limit",
			later.Seen.Format(time.RFC3339Nano), r.laterTask.QueuedAt.Format(time.RFC3339Nano))
	}
	if why := tellingMismatch(b, *later, r.heldSince(b), r.laterTask); why != "" {
		r.fail("the telling of B's later task on %s %s", later.Topic, why)
	}
	r.noOtherTellings()
	if told := r.tellingsOf("L"); len(told) != 1 {
		r.fail("L's owner was told %d times: %s; L's hold is due one telling", len(told), seenTimes(told))
	}
	if told := r.tellingsOf("B"); len(told) != 2 {
		r.fail("B's owner was told %d times: %s; it is due one telling of its hold and one of its later task", len(told), seenTimes(told))
	}
	r.pass("B's later task %s, queued at %s, was named in a second telling first read at %s; L told once, B twice, no other owner",
		r.laterTask.ID, r.laterTask.QueuedAt.Format(time.RFC3339Nano), later.Seen.Format(time.RFC3339Nano))
}

// laterTelling is the first telling of B that names B's later task, nil before one is read.
func (r *staleBackgroundLive) laterTelling() *staleTelling {
	for _, told := range r.tellingsOf("B") {
		if r.namesLaterTask(told) {
			return &told
		}
	}
	return nil
}

// holdTellingsOfB is every telling of B that names no later task: the tellings of B's hold.
func (r *staleBackgroundLive) holdTellingsOfB() []staleTelling {
	var hold []staleTelling
	for _, told := range r.tellingsOf("B") {
		if !r.namesLaterTask(told) {
			hold = append(hold, told)
		}
	}
	return hold
}

func (r *staleBackgroundLive) namesLaterTask(told staleTelling) bool {
	return r.laterTask != nil && strings.Contains(told.Notice.Reason, "Task "+r.laterTask.ID+" ")
}

// seenTimes names when each telling was first read, for a fail line.
func seenTimes(tellings []staleTelling) string {
	seen := make([]string, 0, len(tellings))
	for _, told := range tellings {
		seen = append(seen, told.Seen.Format(time.RFC3339Nano))
	}
	return "first read at [" + strings.Join(seen, ", ") + "]"
}
