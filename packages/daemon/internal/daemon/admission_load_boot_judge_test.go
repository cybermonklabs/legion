package daemon

// c-boot-intake's report and judge: what TestAdmissionPassLoadBootIntake
// (admission_load_boot_live_test.go) writes of each restart scenario of the admission-pass load
// rig, and the rules TestAdmissionPassLoadJudge holds a report to, at full size and, apart from
// them, at smoke size (scripts/e2e/docs/admission-pass-load.md, "c-boot-intake"). They carry no
// build tag, so the package's ordinary test run holds the rules to hand-built reports.

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// The seed at LOAD_SCALE 1, INFRA's at its first boot of legion-v27.8.0, and the rule's bounds.
const (
	loadBootFullIssues     = 3600
	loadBootFullLine       = 300
	loadBootFullClaims     = 18724
	loadBootFullNotRetired = 3147
	loadBootFullLaunchRows = 76000
	// loadBootTerminalFacts is the claims stored ready or failed with no terminal mark, at every
	// scale: failed phase-worker claims, and in the held run the held target stored ready.
	loadBootTerminalFacts = 10
	loadBootFullHold      = 900 * time.Second
	loadBootSmokeHold     = 60 * time.Second
	loadBootReplayDelay   = 15 * time.Millisecond
	loadBootWakeBound     = 600 * time.Second
	loadBootSourceBound   = 900 * time.Second
	// loadBootReplaysLast is how long after the stop the loaded run's replays must still be
	// running, so its lag readings cover the whole of both bounds.
	loadBootReplaysLast = 900 * time.Second
	// loadBootLoadedCadence is how often the loaded run reads each consumer; a gap of more than
	// twice it leaves part of its window unread.
	loadBootLoadedCadence = 10 * time.Second
)

// The streams of the daemon's three durable consumers, as the report names them.
const (
	loadBootDispatch = "dispatch"
	loadBootGitHub   = "github"
	loadBootWake     = "wake"
)

// loadBootStreamOf is the stream an envelope of the rig publisher's kind is consumed from.
func loadBootStreamOf(kind string) string {
	if kind == "project" {
		return loadBootDispatch
	}
	return kind
}

// The events the held run publishes while its settle is held.
const (
	loadBootDispatchNamed = "dispatch-named"
	loadBootWakeNamed     = "wake-named"
	loadBootGitHubFirst   = "github"
	loadBootDispatchNext  = "dispatch-following"
	loadBootWakeNext      = "wake-following"
	loadBootGitHubNext    = "github-following"
)

// loadBootHeldEvents is each event of the held run, in its order, with its stream and how long
// after the restart's `outbox` boot stage line it is published.
var loadBootHeldEvents = []struct {
	name, stream string
	after        time.Duration
}{
	{loadBootDispatchNamed, loadBootDispatch, 5 * time.Second},
	{loadBootWakeNamed, loadBootWake, 5 * time.Second},
	{loadBootGitHubFirst, loadBootGitHub, 5 * time.Second},
	{loadBootDispatchNext, loadBootDispatch, 10 * time.Second},
	{loadBootWakeNext, loadBootWake, 10 * time.Second},
	{loadBootGitHubNext, loadBootGitHub, 10 * time.Second},
}

// loadBootSmokeHeldEvents is the events the held smoke's proof names: the named wake and Dispatch
// event, and the following event on each stream.
var loadBootSmokeHeldEvents = []string{loadBootDispatchNamed, loadBootWakeNamed, loadBootDispatchNext, loadBootWakeNext, loadBootGitHubNext}

func loadBootScaled(n int, scale float64) int {
	return int(math.Round(float64(n) * scale))
}

// loadBootReport is what one restart scenario of c-boot-intake read: the run's model and patches,
// the seed it planned and the counts the database held before the restart, the held target, the
// claims whose terminal facts the restart replays, the stop, the restart and its boot lines, each
// envelope it published, each reading of the consumers' acknowledged floors, and the counts at the
// end.
type loadBootReport struct {
	Scenario        string        `json:"scenario"`
	Arm             string        `json:"arm"`
	Legion          string        `json:"legion"`
	Commit          string        `json:"commit"`
	DelayMs         int64         `json:"delayMs"`
	LiveIssuesSleep float64       `json:"liveIssuesSleepSeconds"`
	PassReadSleep   float64       `json:"passReadSleepSeconds"`
	SleepPatch      string        `json:"sleepPatch"`
	TurnPatch       string        `json:"turnPatch"`
	RankPatch       string        `json:"rankPatch"`
	HoldPatch       string        `json:"holdPatch"`
	Scale           float64       `json:"scale"`
	Hold            time.Duration `json:"holdNs"`
	ReplayDelay     time.Duration `json:"replayDelayNs"`
	// Planned is the seed the driver set out to write and Seed what the database held: the issues
	// and the line as the rig recorded them before the first boot, the claims and the unmarked
	// launch rows and terminal facts just before the restart.
	Planned loadBootSeed `json:"planned"`
	Seed    loadBootSeed `json:"seed"`
	// Target is the held run's claim, launched at the first boot and released before the restart.
	Target *loadBootTarget `json:"target,omitempty"`
	// Terminal is each claim whose terminal fact the restart replays, with its marks at the end.
	Terminal []loadBootTerminal `json:"terminal"`
	// PublishedFrom is when the loaded run's publishers started, 60 s before the stop.
	PublishedFrom time.Time `json:"publishedFrom,omitzero"`
	// Stopped is the stop: the driver's clock once the first daemon's stop returned.
	Stopped time.Time `json:"stopped"`
	// HoldUntil is the held restart's LEGION_RIG_SETTLE_HOLD_UNTIL.
	HoldUntil time.Time `json:"holdUntil,omitzero"`
	// Restarted is when the restart's `legion start` was started.
	Restarted time.Time `json:"restarted"`
	// The restart's own lines: the `outbox` and `consumers` boot stages and
	// `legion daemon started`, zero where it wrote none within Bound of the restart.
	OutboxLine    time.Time     `json:"outboxLine,omitzero"`
	ConsumersLine time.Time     `json:"consumersLine,omitzero"`
	StartedLine   time.Time     `json:"startedLine,omitzero"`
	Bound         time.Duration `json:"boundNs"`
	// Events is the held run's events (loadBootHeldEvents).
	Events []loadBootEvent `json:"events,omitempty"`
	// Sent is every envelope the run published.
	Sent     []loadBootSent    `json:"sent"`
	Readings []loadBootReading `json:"readings"`
	// LaunchMarks is how many of the seeded launch rows held their launch-started mark at the end.
	LaunchMarks   int            `json:"launchMarks"`
	Rates         []loadBootRate `json:"rates,omitempty"`
	RankFallbacks int            `json:"rankFallbacks"`
	NotStored     int            `json:"notStored"`
}

// loadBootSeed is a seed's counts: the issues the daemon records live and those waiting in the
// line; the claims, those not retired, and of those the suspended, the failed and the ready, with
// the retired; the launch rows, those with no launch-started mark, and the claims stored ready or
// failed whose terminal fact has no mark.
type loadBootSeed struct {
	Issues             int `json:"issues"`
	Line               int `json:"line"`
	Claims             int `json:"claims"`
	NotRetired         int `json:"notRetired"`
	Suspended          int `json:"suspended"`
	Failed             int `json:"failed"`
	Ready              int `json:"ready"`
	Retired            int `json:"retired"`
	LaunchRows         int `json:"launchRows"`
	UnmarkedLaunchRows int `json:"unmarkedLaunchRows"`
	TerminalFacts      int `json:"terminalFacts"`
}

// loadBootTarget is the held run's target: its issue and claim, the generation the first boot
// launched it at, the session and locator that launch recorded, the stand-in's pid and whether
// that process still ran once the first daemon stopped, and when its release was marked.
type loadBootTarget struct {
	Issue      string    `json:"issue"`
	Claim      string    `json:"claim"`
	Generation uint64    `json:"generation"`
	Session    string    `json:"session"`
	Locator    string    `json:"locator"`
	Pid        int       `json:"pid"`
	KeptAlive  bool      `json:"keptAlive"`
	Released   time.Time `json:"released"`
}

// loadBootTerminal is a claim the restart replays the terminal fact of: its state and generation,
// the fact's event id, and how many marks of that id processed_events held once the restart served.
type loadBootTerminal struct {
	Claim      string `json:"claim"`
	State      string `json:"state"`
	Generation uint64 `json:"generation"`
	EventID    string `json:"eventId"`
	Marks      int    `json:"marks"`
}

// loadBootEvent is one event of the held run: its name, stream, event id and stream sequence, and
// when it was published.
type loadBootEvent struct {
	Name      string    `json:"name"`
	Stream    string    `json:"stream"`
	EventID   string    `json:"eventId"`
	Seq       uint64    `json:"seq"`
	Published time.Time `json:"published"`
}

// loadBootSent is one envelope the run published: the publisher's kind, the stream that consumes
// it, its subject and event id, the stream sequence JetStream gave it, and when it was published.
type loadBootSent struct {
	Kind    string    `json:"kind"`
	Stream  string    `json:"stream"`
	Subject string    `json:"subject"`
	EventID string    `json:"eventId"`
	Seq     uint64    `json:"seq"`
	At      time.Time `json:"at"`
}

// loadBootReading is one reading: each consumer's acknowledged floor, then, read after the floors,
// the committed launch-started marks, and in the held run whether the target's launch row is
// marked, whether the named wake's source mark is committed, and how many listener_wake_apply rows
// the outbox holds.
type loadBootReading struct {
	At           time.Time       `json:"at"`
	Floors       []loadBootFloor `json:"floors"`
	Marks        int             `json:"marks"`
	TargetMarked bool            `json:"targetMarked"`
	WakeMarked   bool            `json:"wakeMarked"`
	Accepted     int             `json:"accepted"`
	Error        string          `json:"error,omitempty"`
}

// loadBootFloor is one consumer's state as JetStream's consumer info gave it: the stream sequence
// of its acknowledged floor, of the last message it delivered, and its pending count.
type loadBootFloor struct {
	Stream    string    `json:"stream"`
	Consumer  string    `json:"consumer"`
	At        time.Time `json:"at"`
	Floor     uint64    `json:"floor"`
	Delivered uint64    `json:"delivered"`
	Pending   uint64    `json:"pending"`
	Error     string    `json:"error,omitempty"`
}

// loadBootRate is one publisher's rate over the loaded run's publishing.
type loadBootRate struct {
	Kind    string  `json:"kind"`
	Sent    int     `json:"sent"`
	Window  float64 `json:"windowSeconds"`
	Stated  float64 `json:"stated"`
	Reached float64 `json:"reached"`
	Met     bool    `json:"met"`
}

// loadBootVerdict is one scenario's judgement: whether it is a smoke's, its outcome and reason,
// and the BOOT lines that name each acknowledgement or lag it read.
type loadBootVerdict struct {
	Scenario string
	Smoke    bool
	Outcome  string
	Reason   string
	Lines    []string
}

// bootWantSeed is the seed a report must hold: INFRA's at full size, and at smoke size the plan
// the driver made, where that plan scales INFRA's claims and launch rows; otherwise why not.
func bootWantSeed(rep loadBootReport) (loadBootSeed, string) {
	failed, ready := loadBootTerminalFacts, 0
	if rep.Scenario == "held" {
		failed, ready = loadBootTerminalFacts-1, 1
	}
	if rep.Scale >= 1 {
		return loadBootSeed{Issues: loadBootFullIssues, Line: loadBootFullLine, Claims: loadBootFullClaims, NotRetired: loadBootFullNotRetired,
			Suspended: loadBootFullNotRetired - loadBootTerminalFacts, Failed: failed, Ready: ready, Retired: loadBootFullClaims - loadBootFullNotRetired,
			LaunchRows: loadBootFullLaunchRows, UnmarkedLaunchRows: loadBootFullLaunchRows, TerminalFacts: loadBootTerminalFacts}, ""
	}
	p := rep.Planned
	want := p
	want.Claims, want.NotRetired = loadBootScaled(loadBootFullClaims, rep.Scale), loadBootScaled(loadBootFullNotRetired, rep.Scale)
	want.Suspended, want.Failed, want.Ready = want.NotRetired-loadBootTerminalFacts, failed, ready
	want.Retired = want.Claims - want.NotRetired
	want.LaunchRows = loadBootScaled(loadBootFullLaunchRows, rep.Scale)
	want.UnmarkedLaunchRows, want.TerminalFacts = want.LaunchRows, loadBootTerminalFacts
	if p != want {
		return want, fmt.Sprintf("the smoke planned the seed %+v, want %+v at scale %g", p, want, rep.Scale)
	}
	return want, ""
}

// bootSeedText names a seed with the split of its claims not retired.
func bootSeedText(rep loadBootReport) string {
	s := rep.Seed
	split := fmt.Sprintf("%d suspended, %d failed", s.Suspended, s.Failed)
	if rep.Scenario == "held" {
		split += fmt.Sprintf(", and the held target stored ready (%d), one of the %d terminal facts", s.Ready, s.TerminalFacts)
	}
	launches := fmt.Sprintf("%d unmarked launch rows of %d", s.UnmarkedLaunchRows, s.LaunchRows)
	if rep.Scenario == "held" {
		launches += " (the target's own launch among them)"
	}
	return fmt.Sprintf("%d issues (%d in the line), %d claims, %d not retired (%s), %d retired, %s, %d unmarked terminal facts",
		s.Issues, s.Line, s.Claims, s.NotRetired, split, s.Retired, launches, s.TerminalFacts)
}

func (rep loadBootReport) at(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return fmt.Sprintf("+%.1fs", t.Sub(rep.Stopped).Seconds())
}

func floorOf(reading loadBootReading, stream string) (loadBootFloor, bool) {
	for _, f := range reading.Floors {
		if f.Stream == stream && f.Error == "" {
			return f, true
		}
	}
	return loadBootFloor{}, false
}

// bootAck is the reading that first showed ev acknowledged (a floor of its stream at or past its
// sequence), the moment that floor was read, which is the latest the acknowledgement can have
// come, and the moment of the reading of that stream before it; ok is false where none showed it.
func bootAck(ev loadBootEvent, readings []loadBootReading) (reading loadBootReading, at, after time.Time, ok bool) {
	after = ev.Published
	for _, r := range readings {
		f, read := floorOf(r, ev.Stream)
		if !read {
			continue
		}
		if ev.Seq > 0 && f.Floor >= ev.Seq {
			return r, f.At, after, true
		}
		after = f.At
	}
	return loadBootReading{}, time.Time{}, time.Time{}, false
}

// bootLag is a consumer's lag at its floor f: the age at f's reading of the oldest envelope sent
// on its stream by then that the floor does not cover, 0 where it covers each.
func bootLag(f loadBootFloor, sent []loadBootSent) time.Duration {
	var oldest time.Time
	for _, s := range sent {
		if s.Stream != f.Stream || s.Seq <= f.Floor || s.At.After(f.At) {
			continue
		}
		if oldest.IsZero() || s.At.Before(oldest) {
			oldest = s.At
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return f.At.Sub(oldest)
}

// judgeBootReport holds one scenario's report to its rule: the full rule at LOAD_SCALE 1 and the
// smoke's own rule below it, which a smoke's caller never records as the check's result.
func judgeBootReport(rep loadBootReport) loadBootVerdict {
	v := loadBootVerdict{Scenario: rep.Scenario, Smoke: rep.Scale < 1}
	var failed []string
	notRun := ""
	refuse := func(why string) {
		if notRun == "" {
			notRun = why
		}
	}
	if rep.Arm != "head" {
		refuse(fmt.Sprintf("c-boot-intake runs at the head alone, not at the %s arm", rep.Arm))
	}
	if rep.DelayMs != 1 || rep.LiveIssuesSleep != 0.158 || rep.PassReadSleep != 1.5 {
		refuse(fmt.Sprintf("c-boot-intake runs at the rig's model, delay 1ms, Y 0.158s and X 1.5s, not delay %dms, Y %gs and X %gs",
			rep.DelayMs, rep.LiveIssuesSleep, rep.PassReadSleep))
	}
	want, planned := bootWantSeed(rep)
	if planned != "" {
		refuse(planned)
	} else if rep.Seed != want {
		refuse(fmt.Sprintf("the seed held %+v, want %+v", rep.Seed, want))
	}
	for _, rate := range rep.Rates {
		if !rate.Met {
			refuse(fmt.Sprintf("the %s publisher reached %.3f/s of its stated %.1f/s, under 95%%", rate.Kind, rate.Reached, rate.Stated))
		}
	}
	if rep.RankFallbacks > 0 {
		refuse("the daemon took the rank fallback: Dispatch served no delivery-rank route")
	}
	if rep.StartedLine.IsZero() {
		failed = append(failed, fmt.Sprintf("the restart wrote no `legion daemon started` line within the driver's bound of %s", rep.Bound))
	}
	if len(rep.Terminal) != loadBootTerminalFacts {
		failed = append(failed, fmt.Sprintf("the restart replayed %d terminal facts, want %d", len(rep.Terminal), loadBootTerminalFacts))
	}
	for _, term := range rep.Terminal {
		if term.Marks != 1 {
			failed = append(failed, fmt.Sprintf("%s's terminal fact %s holds %d marks once the restart served, want exactly one", term.Claim, term.EventID, term.Marks))
		}
	}
	if rep.LaunchMarks != want.LaunchRows {
		failed = append(failed, fmt.Sprintf("the restart wrote %d launch-started marks of the seeded rows, want %d", rep.LaunchMarks, want.LaunchRows))
	}
	var detail string
	switch rep.Scenario {
	case "held":
		var why []string
		why, detail, v.Lines = judgeBootHeld(rep, v.Smoke)
		failed = append(failed, why...)
		hold := loadBootFullHold
		if v.Smoke {
			hold = loadBootSmokeHold
		}
		if rep.Hold != hold {
			refuse(fmt.Sprintf("the held run held its settle %s after the stop, want %s", rep.Hold, hold))
		}
		if t := rep.Target; t == nil || t.Session == "" || t.Locator == "" || !t.KeptAlive || t.Released.IsZero() {
			refuse(fmt.Sprintf("the held target is %+v, want a claim over a process the stop kept, with its session, its locator and a marked release", t))
		}
	case "loaded":
		var why []string
		var short string
		why, short, detail, v.Lines = judgeBootLoaded(rep, want.LaunchRows, v.Smoke)
		failed = append(failed, why...)
		if short != "" {
			refuse(short)
		}
		if rep.ReplayDelay != loadBootReplayDelay {
			refuse(fmt.Sprintf("the loaded restart slept %s in each replayed fact, want %s", rep.ReplayDelay, loadBootReplayDelay))
		}
	default:
		refuse(fmt.Sprintf("the report names the scenario %q, want held or loaded", rep.Scenario))
	}
	summary := fmt.Sprintf("%s run: seed %s; stop %s, restart %s, consumers line %s, legion daemon started %s; boot hold patch %s; model: delay %dms, Y %gs, X %gs (sleep patch %s), turn patch %s, rank patch %s",
		rep.Scenario, bootSeedText(rep), rep.Stopped.UTC().Format(time.RFC3339Nano), rep.at(rep.Restarted), rep.at(rep.ConsumersLine), rep.at(rep.StartedLine),
		rep.HoldPatch, rep.DelayMs, rep.LiveIssuesSleep, rep.PassReadSleep, rep.SleepPatch, rep.TurnPatch, rep.RankPatch)
	switch {
	case notRun != "":
		v.Outcome, v.Reason = "not-run", notRun+"; "+summary
	case len(failed) > 0:
		v.Outcome, v.Reason = "fail", strings.Join(failed, "; ")+"; "+summary
	default:
		v.Outcome, v.Reason = "pass", detail+"; "+summary
	}
	v.Outcome, v.Reason = notStoredResult(v.Outcome, v.Reason, rep.NotStored)
	return v
}

// judgeBootHeld is what of the held rule rep breaks, what it held, and a BOOT line for each event.
// Each event it requires is acknowledged, by the first reading whose floor of its stream covers
// it, before the restart wrote `legion daemon started` and while the target's launch row was still
// unmarked; at full size the wake's within loadBootWakeBound of the stop and the others' within
// loadBootSourceBound. At the named wake's acknowledgement its source mark and a
// listener_wake_apply row are committed, and that row stands in every reading after it until the
// restart served, so its effect waits for the settle.
func judgeBootHeld(rep loadBootReport, smoke bool) ([]string, string, []string) {
	var failed, lines, held []string
	required := map[string]bool{}
	for _, e := range loadBootHeldEvents {
		required[e.name] = !smoke
	}
	if smoke {
		for _, name := range loadBootSmokeHeldEvents {
			required[name] = true
		}
	}
	for _, e := range loadBootHeldEvents {
		var ev loadBootEvent
		found := false
		for _, candidate := range rep.Events {
			if candidate.Name == e.name {
				ev, found = candidate, true
			}
		}
		must := required[e.name]
		if !found || ev.Seq == 0 {
			if must {
				failed = append(failed, fmt.Sprintf("the held run published no %s event", e.name))
			}
			continue
		}
		reading, ackAt, after, ok := bootAck(ev, rep.Readings)
		if !ok {
			lines = append(lines, fmt.Sprintf("BOOT held %s %s seq %d published %s, never acknowledged", ev.Name, ev.Stream, ev.Seq, rep.at(ev.Published)))
			if must {
				failed = append(failed, fmt.Sprintf("the %s event (%s) was never acknowledged", ev.Name, ev.EventID))
			}
			continue
		}
		target := "unmarked"
		if reading.TargetMarked {
			target = "marked"
		}
		lines = append(lines, fmt.Sprintf("BOOT held %s %s seq %d published %s acknowledged %s (after %s), replay marks %d, target launch %s, accepted wakes %d",
			ev.Name, ev.Stream, ev.Seq, rep.at(ev.Published), rep.at(ackAt), rep.at(after), reading.Marks, target, reading.Accepted))
		if !must {
			continue
		}
		bound := loadBootSourceBound
		if ev.Stream == loadBootWake {
			bound = loadBootWakeBound
		}
		switch {
		case reading.Error != "":
			failed = append(failed, fmt.Sprintf("the marks at the %s event's acknowledgement (%s) could not be read: %s", ev.Name, rep.at(ackAt), reading.Error))
		case !rep.StartedLine.IsZero() && !ackAt.Before(rep.StartedLine):
			failed = append(failed, fmt.Sprintf("the %s event was acknowledged by %s, not before legion daemon started at %s", ev.Name, rep.at(ackAt), rep.at(rep.StartedLine)))
		case reading.TargetMarked:
			failed = append(failed, fmt.Sprintf("the %s event was acknowledged by %s, once the target's launch row was marked", ev.Name, rep.at(ackAt)))
		case !smoke && ackAt.Sub(rep.Stopped) > bound:
			failed = append(failed, fmt.Sprintf("the %s event was acknowledged by %s, later than %s after the stop", ev.Name, rep.at(ackAt), bound))
		default:
			held = append(held, fmt.Sprintf("%s by %s", ev.Name, rep.at(ackAt)))
		}
		if ev.Name != loadBootWakeNamed {
			continue
		}
		if !reading.WakeMarked || reading.Accepted == 0 {
			failed = append(failed, fmt.Sprintf("at the named wake's acknowledgement (%s) its source mark is committed %t and the outbox holds %d listener_wake_apply rows, want the mark and the row",
				rep.at(ackAt), reading.WakeMarked, reading.Accepted))
			continue
		}
		for _, r := range rep.Readings {
			if r.Error != "" || r.At.Before(ackAt) || (!rep.StartedLine.IsZero() && !r.At.Before(rep.StartedLine)) {
				continue
			}
			if r.Accepted == 0 {
				failed = append(failed, fmt.Sprintf("the accepted wake's listener_wake_apply row was gone at %s, before legion daemon started at %s", rep.at(r.At), rep.at(rep.StartedLine)))
				break
			}
		}
	}
	return failed, "acknowledged while the settle was held: " + strings.Join(held, ", "), lines
}

// judgeBootLoaded is what of the loaded rule rep breaks, why its readings cannot be judged where
// they cannot, what it held, and its BOOT lines. At full size each consumer's lag, at every
// reading from the stop until the restart wrote `legion daemon started`, is within its bound (the
// wake's loadBootWakeBound, Dispatch's and GitHub's loadBootSourceBound), the readings leave no
// gap longer than twice their cadence, and the replays end more than loadBootReplaysLast after
// the stop. At smoke size each consumer acknowledges an envelope published after the restart began
// in a reading whose committed replay marks, read after its floors, are still below rows.
func judgeBootLoaded(rep loadBootReport, rows int, smoke bool) ([]string, string, string, []string) {
	var failed, lines []string
	short := ""
	end := rep.StartedLine
	if end.IsZero() && len(rep.Readings) > 0 {
		end = rep.Readings[len(rep.Readings)-1].At
	}
	worst := map[string]time.Duration{}
	worstAt := map[string]time.Time{}
	last, gap := rep.Stopped, time.Duration(0)
	read := 0
	for _, r := range rep.Readings {
		if r.At.Before(rep.Stopped) || r.At.After(end) {
			continue
		}
		read++
		if r.Error != "" {
			failed = append(failed, fmt.Sprintf("the marks could not be read at %s: %s", rep.at(r.At), r.Error))
		}
		gap, last = max(gap, r.At.Sub(last)), r.At
		for _, f := range r.Floors {
			if f.Error != "" {
				failed = append(failed, fmt.Sprintf("the %s consumer could not be read at %s: %s", f.Stream, rep.at(f.At), f.Error))
				continue
			}
			if lag := bootLag(f, rep.Sent); lag > worst[f.Stream] {
				worst[f.Stream], worstAt[f.Stream] = lag, f.At
			}
		}
	}
	gap = max(gap, end.Sub(last))
	for _, stream := range []string{loadBootDispatch, loadBootGitHub, loadBootWake} {
		lines = append(lines, fmt.Sprintf("BOOT loaded %s lag at most %.1fs (at %s) over %d readings from the stop to %s",
			stream, worst[stream].Seconds(), rep.at(worstAt[stream]), read, rep.at(end)))
	}
	lines = append(lines, fmt.Sprintf("BOOT loaded replay marks %d of %d once the restart served", rep.LaunchMarks, rows))
	if !smoke {
		for _, stream := range []string{loadBootDispatch, loadBootGitHub, loadBootWake} {
			bound := loadBootSourceBound
			if stream == loadBootWake {
				bound = loadBootWakeBound
			}
			if worst[stream] > bound {
				failed = append(failed, fmt.Sprintf("the %s consumer's lag reached %.1fs at %s, over %s", stream, worst[stream].Seconds(), rep.at(worstAt[stream]), bound))
			}
		}
		if gap > 2*loadBootLoadedCadence {
			short = fmt.Sprintf("the readings left %s unread between the stop and legion daemon started", gap.Round(time.Second))
		}
		if !rep.StartedLine.IsZero() && rep.StartedLine.Sub(rep.Stopped) <= loadBootReplaysLast {
			short = fmt.Sprintf("the replays ended %s after the stop, not more than %s, so the run cannot read both bounds", rep.StartedLine.Sub(rep.Stopped).Round(time.Second), loadBootReplaysLast)
		}
		return failed, short, fmt.Sprintf("lag at most dispatch %.1fs, github %.1fs, wake %.1fs until the replays ended %s after the stop",
			worst[loadBootDispatch].Seconds(), worst[loadBootGitHub].Seconds(), worst[loadBootWake].Seconds(), rep.at(rep.StartedLine)), lines
	}
	var proved []string
	for _, stream := range []string{loadBootDispatch, loadBootGitHub, loadBootWake} {
		proof := ""
		for _, r := range rep.Readings {
			f, ok := floorOf(r, stream)
			if !ok || r.Error != "" || r.Marks >= rows {
				continue
			}
			for _, s := range rep.Sent {
				if s.Stream == stream && !s.At.Before(rep.Restarted) && s.Seq <= f.Floor {
					proof = fmt.Sprintf("%s acknowledged %s by %s with %d of %d replay marks", stream, s.EventID, rep.at(f.At), r.Marks, rows)
					break
				}
			}
			if proof != "" {
				break
			}
		}
		if proof == "" {
			failed = append(failed, fmt.Sprintf("the %s consumer acknowledged no envelope published after the restart while the replay marks were below %d", stream, rows))
			continue
		}
		proved = append(proved, proof)
		lines = append(lines, "BOOT loaded "+proof)
	}
	return failed, short, strings.Join(proved, ", "), lines
}

// The judge holds the held run to its acknowledgements: each event before `legion daemon started`
// with the target's launch unmarked, the wake within 600 s of the stop and the others within
// 900 s at full size, and the named wake's acceptance committed and standing until the restart
// served; and the loaded run to its lag bounds, the length of its replays and their marks. The
// smoke's own proofs read the same reports, and a smoke's verdict stands apart from the check's.
func TestTheBootIntakeJudgeHoldsEachRunToItsRule(t *testing.T) {
	t.Parallel()
	stop := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	after := func(seconds float64) time.Time { return stop.Add(time.Duration(seconds * float64(time.Second))) }
	terminal := func() []loadBootTerminal {
		var facts []loadBootTerminal
		for n := range loadBootTerminalFacts {
			facts = append(facts, loadBootTerminal{Claim: fmt.Sprintf("legion-acme-acme-%d-implementer", n+1), State: "failed", Generation: 1,
				EventID: fmt.Sprintf("supervise:legion-acme-acme-%d-implementer:1:failed", n+1), Marks: 1})
		}
		return facts
	}
	base := func(scenario string, scale float64) loadBootReport {
		rep := loadBootReport{Scenario: scenario, Arm: "head", Scale: scale, Stopped: stop, Restarted: after(5), Terminal: terminal(), HoldPatch: "abc",
			DelayMs: 1, LiveIssuesSleep: 0.158, PassReadSleep: 1.5}
		rep.Seed, _ = bootWantSeed(rep)
		if scale < 1 {
			rep.Planned = loadBootSeed{Issues: 180, Line: 15, Claims: 936, NotRetired: 157, Suspended: 147, Failed: 10, Retired: 779, LaunchRows: 3800,
				UnmarkedLaunchRows: 3800, TerminalFacts: 10}
			if scenario == "held" {
				rep.Planned.Failed, rep.Planned.Ready = 9, 1
			}
			rep.Seed = rep.Planned
		}
		rep.LaunchMarks = rep.Seed.LaunchRows
		return rep
	}
	reading := func(at float64, marks int, floors map[string]uint64) loadBootReading {
		r := loadBootReading{At: after(at), Marks: marks, WakeMarked: true, Accepted: 1}
		for _, stream := range []string{loadBootDispatch, loadBootGitHub, loadBootWake} {
			r.Floors = append(r.Floors, loadBootFloor{Stream: stream, At: after(at), Floor: floors[stream]})
		}
		return r
	}
	held := func(scale float64, ackAt, startedAt float64) loadBootReport {
		rep := base("held", scale)
		rep.Hold, rep.StartedLine = loadBootFullHold, after(startedAt)
		rep.Target = &loadBootTarget{Issue: "ACME-300", Claim: "legion-acme-acme-300-implementer", Generation: 2, Session: "ses-target",
			Locator: `{"runtime":"tmux"}`, KeptAlive: true, Released: after(1)}
		if scale < 1 {
			rep.Hold = loadBootSmokeHold
		}
		for n, e := range loadBootHeldEvents {
			rep.Events = append(rep.Events, loadBootEvent{Name: e.name, Stream: e.stream, EventID: e.name, Seq: uint64(10 + n), Published: after(30)})
		}
		rep.Readings = []loadBootReading{
			reading(29, 0, map[string]uint64{loadBootDispatch: 1, loadBootGitHub: 2, loadBootWake: 3}),
			reading(ackAt, 0, map[string]uint64{loadBootDispatch: 20, loadBootGitHub: 20, loadBootWake: 20}),
			reading(startedAt-1, rep.Seed.LaunchRows, map[string]uint64{loadBootDispatch: 20, loadBootGitHub: 20, loadBootWake: 20}),
		}
		return rep
	}
	loaded := func(scale float64, lags map[string]float64, startedAt float64) loadBootReport {
		rep := base("loaded", scale)
		rep.ReplayDelay, rep.StartedLine = loadBootReplayDelay, after(startedAt)
		seq := uint64(0)
		for at := -60.0; at < startedAt; at += 10 {
			marks := 0
			if at >= startedAt-10 {
				marks = rep.Seed.LaunchRows
			}
			r := loadBootReading{At: after(at), Marks: marks}
			for _, stream := range []string{loadBootDispatch, loadBootGitHub, loadBootWake} {
				seq++
				rep.Sent = append(rep.Sent, loadBootSent{Kind: stream, Stream: stream, EventID: fmt.Sprintf("%s-%d", stream, seq), Seq: seq, At: after(at)})
				covered := uint64(0)
				for _, s := range rep.Sent {
					if s.Stream == stream && !s.At.After(after(at-lags[stream])) {
						covered = s.Seq
					}
				}
				r.Floors = append(r.Floors, loadBootFloor{Stream: stream, At: after(at), Floor: covered})
			}
			rep.Readings = append(rep.Readings, r)
		}
		return rep
	}
	for _, row := range []struct {
		name    string
		rep     loadBootReport
		outcome string
		reason  string
	}{
		{"a held run acknowledged within its bounds passes", held(1, 400, 1700), "pass", "acknowledged while the settle was held"},
		{"a held run whose events are acknowledged 601 s after the stop fails on the wake", held(1, 601, 1700), "fail",
			"the wake-named event was acknowledged by +601.0s, later than 10m0s after the stop"},
		{"a held run acknowledged only after legion daemon started fails", held(1, 1701, 1700), "fail", "not before legion daemon started at +1700.0s"},
		{"a held run whose wake's acceptance row is missing fails", func() loadBootReport {
			rep := held(1, 400, 1700)
			rep.Readings[1].Accepted = 0
			return rep
		}(), "fail", "listener_wake_apply rows, want the mark and the row"},
		{"a held run whose target launch was marked at the acknowledgement fails", func() loadBootReport {
			rep := held(1, 400, 1700)
			rep.Readings[1].TargetMarked = true
			return rep
		}(), "fail", "once the target's launch row was marked"},
		{"a held run with a terminal fact marked twice fails", func() loadBootReport {
			rep := held(1, 400, 1700)
			rep.Terminal[3].Marks = 2
			return rep
		}(), "fail", "holds 2 marks once the restart served, want exactly one"},
		{"a held run with another seed is not run", func() loadBootReport {
			rep := held(1, 400, 1700)
			rep.Seed.NotRetired--
			return rep
		}(), "not-run", "the seed held"},
		{"a held run with a 60 s hold at full size is not run", func() loadBootReport {
			rep := held(1, 400, 1700)
			rep.Hold = loadBootSmokeHold
			return rep
		}(), "not-run", "want 15m0s"},
		{"a loaded run inside its bounds passes", loaded(1, map[string]float64{loadBootDispatch: 30, loadBootGitHub: 30, loadBootWake: 20}, 1300), "pass", "lag at most"},
		{"a loaded run whose wake lags 610 s fails", loaded(1, map[string]float64{loadBootDispatch: 30, loadBootGitHub: 30, loadBootWake: 620}, 1300), "fail",
			"the wake consumer's lag reached 610.0s"},
		{"a loaded run whose replays end 900 s after the stop is not run", loaded(1, map[string]float64{}, 900), "not-run", "not more than 15m0s"},
		{"a loaded run that marked one row less fails", func() loadBootReport {
			rep := loaded(1, map[string]float64{}, 1300)
			rep.LaunchMarks--
			return rep
		}(), "fail", "launch-started marks of the seeded rows, want 76000"},
		{"a loaded smoke whose consumers took a turn during the replays passes its smoke rule", loaded(0.05, map[string]float64{}, 200), "pass", "with 0 of 3800 replay marks"},
		{"a loaded smoke whose consumers took no turn until the replays committed fails its smoke rule", loaded(0.05, map[string]float64{loadBootDispatch: 1000, loadBootGitHub: 1000, loadBootWake: 1000}, 200), "fail",
			"acknowledged no envelope published after the restart while the replay marks were below 3800"},
		{"a held smoke acknowledged before serving passes its smoke rule", held(0.05, 40, 120), "pass", "acknowledged while the settle was held"},
		{"a held smoke acknowledged only after serving fails its smoke rule", held(0.05, 121, 120), "fail", "not before legion daemon started at +120.0s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v := judgeBootReport(row.rep)
			if v.Outcome != row.outcome || !strings.Contains(v.Reason, row.reason) {
				t.Errorf("verdict = %s %q, want %s holding %q", v.Outcome, v.Reason, row.outcome, row.reason)
			}
			if v.Smoke != (row.rep.Scale < 1) {
				t.Errorf("smoke = %t at scale %g", v.Smoke, row.rep.Scale)
			}
		})
	}
}

// The seed's text names the split of the claims not retired, and in the held run that its ready
// target is one of the ten terminal facts.
func TestTheBootIntakeResultNamesTheSeedsSplit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		scenario, want string
	}{
		{"loaded", "3600 issues (300 in the line), 18724 claims, 3147 not retired (3137 suspended, 10 failed), 15577 retired, 76000 unmarked launch rows of 76000, 10 unmarked terminal facts"},
		{"held", "3147 not retired (3137 suspended, 9 failed, and the held target stored ready (1), one of the 10 terminal facts), 15577 retired, 76000 unmarked launch rows of 76000 (the target's own launch among them)"},
	} {
		t.Run(row.scenario, func(t *testing.T) {
			t.Parallel()
			rep := loadBootReport{Scenario: row.scenario, Scale: 1}
			rep.Seed, _ = bootWantSeed(rep)
			if got := bootSeedText(rep); !strings.Contains(got, row.want) {
				t.Errorf("bootSeedText = %q, want it to hold %q", got, row.want)
			}
		})
	}
}
