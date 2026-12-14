package daemon_test

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	deliverycopy "github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// The fixed seeds of the routed comparison; each walks routedLength events of the delivery core's
// own generator.
var routedSeeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

const routedLength = 300

// routedSequence is the limits, the start and the events of seed: the delivery events of
// deliverycopy.Generate(routedLength, seed), and before each of them the events a runner adds to the
// composed step, chosen from the routed state the events before made: a point event for each point
// the table asked for (ask_point) whose time came, sometimes early (before its point), sometimes late
// (after a later delivery event), sometimes twice; the delivery core's answers to the render,
// prepare and prompt of a task and to the publish of a notice, and the report that a turn carried a
// notice, each naming the effect the routed state waits for (Generate's own answers name the effects
// of its own state, whose identities part from the routed state's at the first work point or
// telling); restarts; and now and then a point event that is no point or an event no rule names.
// Every third seed starts from a table that holds a declared wait, an obligation of another core, so
// its work point passes out. Odd seeds use short table limits, so the controller and outage points
// come within the sequence; even seeds the defaults. Runner time never goes back.
func routedSequence(seed uint64) (daemon.DeliveryLimits, daemon.DeliveryState, []daemon.DeliveryEvent) {
	r := rand.New(rand.NewPCG(seed, seed^0x6533))
	g := &routedGen{r: r, l: routedLimitsOf(r, seed)}
	if seed%3 == 0 {
		g.waitAtStart()
	}
	start := g.s
	for _, e := range deliverycopy.Generate(routedLength, seed) {
		g.before(e.At)
		g.add(daemon.NewDeliveryCoreEvent(e))
	}
	g.flush()
	return g.l, start, g.out
}

// routedLimitsOf is the delivery core's defaults, under which deliverycopy.Generate draws its events,
// and the table's defaults (even seeds) or short limits (odd seeds).
func routedLimitsOf(r *rand.Rand, seed uint64) daemon.DeliveryLimits {
	l := daemon.DeliveryLimits{Delivery: delivery.Defaults(), Table: daemon.DefaultLimits()}
	if seed%2 == 1 {
		work := func() core.Time { return 12_000 + core.Time(r.Int64N(18_001)) }
		l.Table = daemon.Limits{Runner: 1_000, Turn: 6_000, Start: 60_000, WorkStart: work(), WorkDeliver: work(),
			WorkNotice: work()}
	}
	return l
}

type routedGen struct {
	r    *rand.Rand
	l    daemon.DeliveryLimits
	s    daemon.DeliveryState
	at   core.Time
	asks []daemon.TableEffect
	out  []daemon.DeliveryEvent
}

// add applies e to the routed state and keeps each point the table asks for.
func (g *routedGen) add(e daemon.DeliveryEvent) {
	g.out = append(g.out, e)
	g.at = max(g.at, e.Delivery.At, e.Point.At)
	var effects []daemon.DeliveryEffect
	g.s, effects = daemon.StepDelivery(g.l, g.s, e)
	for _, f := range effects {
		if f.Core == "table" && f.Table.Kind == daemon.AskPoint {
			g.asks = append(g.asks, f.Table)
		}
	}
}

// between is a runner time from the last event's to next.
func (g *routedGen) between(next core.Time) core.Time {
	if next <= g.at {
		return g.at
	}
	return g.at + core.Time(g.r.Int64N(int64(next-g.at)+1))
}

// waitAtStart starts from a table that holds a declared wait of the worker, which another core opened.
func (g *routedGen) waitAtStart() {
	g.at = 500
	o := core.Open{Kind: "wait", Subject: "w1", Episode: 1, Owner: "worker-a", Until: 500 + 20_000 + core.Time(g.r.Int64N(100_000))}
	t, effects := daemon.StepTable(g.l.Table, daemon.Table{}, daemon.OpenEvent(g.at, o))
	g.s.Table = t
	g.asks = append(g.asks, effects...)
}

func (g *routedGen) before(next core.Time) {
	g.points(next)
	g.answers(next)
	switch g.r.IntN(60) {
	case 0, 1:
		g.add(daemon.NewDeliveryCoreEvent(delivery.NewRestart(g.between(next))))
	case 2:
		g.add(daemon.DeliveryEvent{Kind: daemon.DeliveryPointEvent, Point: daemon.OwnerCheckEvent(g.between(next), g.someRef())})
	case 3:
		g.add(daemon.DeliveryEvent{Kind: "an event no rule names", Point: daemon.PointEvent(g.between(next), g.someRef(), daemon.PointWork)})
	}
}

// someRef is an entry of the table, or an obligation it never held.
func (g *routedGen) someRef() daemon.ID {
	if es := g.s.Table.Entries; len(es) > 0 && g.r.IntN(4) != 0 {
		return es[g.r.IntN(len(es))].ID
	}
	return daemon.ID{Kind: delivery.KindDeliver, Subject: "T9", Episode: 1}
}

// points gives the table each point it asked for whose time came by next, in time order.
func (g *routedGen) points(next core.Time) {
	asks := g.asks
	g.asks = nil
	slices.SortStableFunc(asks, func(a, b daemon.TableEffect) int { return cmp.Compare(a.At, b.At) })
	var kept []daemon.TableEffect
	for _, a := range asks {
		switch {
		case a.At > next:
			if g.r.IntN(10) == 0 {
				g.add(daemon.NewDeliveryPointEvent(g.between(next), a.Ref, a.Point))
			}
			kept = append(kept, a)
		case g.r.IntN(5) == 0:
			kept = append(kept, a)
		default:
			at := max(g.at, a.At)
			if g.r.IntN(3) == 0 {
				at = max(at, g.between(next))
			}
			g.add(daemon.NewDeliveryPointEvent(at, a.Ref, a.Point))
			if g.r.IntN(6) == 0 {
				g.add(daemon.NewDeliveryPointEvent(g.between(next), a.Ref, a.Point))
			}
		}
	}
	g.asks = append(kept, g.asks...)
}

// answers answers, each now and then, the render, prepare or prompt of each task and the publish of
// each notice that the routed state waits for, and reports the turn that carried a notice its
// recipient accepted.
func (g *routedGen) answers(next core.Time) {
	var tasks, notices []string
	for _, u := range g.s.Delivery.Tasks {
		tasks = append(tasks, u.ID)
	}
	for _, n := range g.s.Delivery.Notices {
		notices = append(notices, n.ID)
	}
	for _, id := range tasks {
		i := slices.IndexFunc(g.s.Delivery.Tasks, func(u delivery.Task) bool { return u.ID == id })
		if i < 0 || g.r.IntN(2) == 0 {
			continue
		}
		switch u := g.s.Delivery.Tasks[i]; u.Phase {
		case delivery.TaskRendering:
			g.add(daemon.NewDeliveryCoreEvent(delivery.NewRendered(g.between(next), delivery.Rendered{Effect: u.Effect, Digest: "d"})))
		case delivery.TaskPreparing:
			g.add(daemon.NewDeliveryCoreEvent(delivery.NewPrepared(g.between(next), delivery.Prepared{Effect: u.Effect,
				Outcome: delivery.PrepareOK})))
		case delivery.TaskPrompting:
			g.add(daemon.NewDeliveryCoreEvent(delivery.NewPromptAnswer(g.between(next), delivery.PromptAnswer{Effect: u.Effect,
				Outcome: delivery.AnswerAccepted})))
		}
	}
	for _, id := range notices {
		i := slices.IndexFunc(g.s.Delivery.Notices, func(n delivery.Notice) bool { return n.ID == id })
		if i < 0 || g.r.IntN(2) == 0 {
			continue
		}
		switch n := g.s.Delivery.Notices[i]; n.Phase {
		case delivery.NoticePublishing:
			outcome := delivery.PublishAccepted
			if g.r.IntN(4) == 0 {
				outcome = delivery.PublishFailed
			}
			g.add(daemon.NewDeliveryCoreEvent(delivery.NewPublished(g.between(next), n.Attempt.Effect, outcome)))
		case delivery.NoticeAccepted:
			g.add(daemon.NewDeliveryCoreEvent(delivery.NewNoticeShown(g.between(next), delivery.NoticeShown{
				Agent: n.Attempt.Recipient, Launch: n.Attempt.Launch, Notice: n.ID, Attempt: n.Attempt.N})))
		}
	}
}

// flush gives the table the points still asked for after the last delivery event, and answers the
// notices they make.
func (g *routedGen) flush() {
	for range 6 {
		if len(g.asks) == 0 {
			return
		}
		last := slices.MaxFunc(g.asks, func(a, b daemon.TableEffect) int { return cmp.Compare(a.At, b.At) }).At
		next := max(last, g.at) + 60_000
		g.points(next)
		g.answers(next)
	}
}

// The fixed routed sequences reach every branch of the routing; a generator that stopped drawing one
// fails here, before the comparison could pass without it. The table answers refuse_open and
// refuse_end to no routed event: the delivery core opens only the three named bounds, each episode
// above every one before it, and ends only episodes it opened.
func TestRoutedSeedsReachEveryBranch(t *testing.T) {
	t.Parallel()
	seqs := fixedRoutedSequences()
	missing, counts := missingBranches(seqs)
	for _, b := range missing {
		t.Errorf("no fixed routed sequence reaches %q", b)
	}
	events := 0
	for _, run := range seqs {
		events += len(run.events)
	}
	t.Logf("%d sequences, %d events", len(seqs), events)
	for _, b := range everyRoutedBranch {
		t.Logf("%6d %s", counts[b], b)
	}
	// The control: the same sequences with every point event taken out reach no work point, and the
	// witness says so.
	var pointless []routedRun
	for _, run := range seqs {
		run.events = slices.DeleteFunc(slices.Clone(run.events), func(e daemon.DeliveryEvent) bool {
			return e.Kind == daemon.DeliveryPointEvent
		})
		pointless = append(pointless, run)
	}
	if missing, _ := missingBranches(pointless); !slices.Contains(missing, "work point to the delivery core") {
		t.Error("the witness sees a work point in sequences that hold no point event")
	}
}

type routedRun struct {
	seed   uint64
	limits daemon.DeliveryLimits
	start  daemon.DeliveryState
	events []daemon.DeliveryEvent
}

func fixedRoutedSequences() []routedRun {
	var runs []routedRun
	for _, seed := range routedSeeds {
		l, start, evs := routedSequence(seed)
		runs = append(runs, routedRun{seed: seed, limits: l, start: start, events: evs})
	}
	// Keep an ordinary notice carriage in the comparison even if generated seeds change.
	var s daemon.DeliveryState
	var events []daemon.DeliveryEvent
	steps := slices.Concat(world(), []routedEvent{ordinaryReady, ordinaryPublished, ordinaryWrongShown, ordinaryShown})
	for _, makeEvent := range steps {
		e := makeEvent(s)
		events = append(events, e)
		s, _ = daemon.StepDelivery(routedDefaults, s, e)
	}
	runs = append(runs, routedRun{limits: routedDefaults, events: events})
	for _, owed := range [][]delivery.Owed{
		{
			{Kind: delivery.KindDeliver, Subject: ordinaryNotice, Episode: 5},
			{Kind: delivery.KindNotice, Subject: ordinaryNotice, Episode: 7},
			{Kind: delivery.KindNotice, Subject: ordinaryNotice, Episode: 8},
		},
		nil,
	} {
		start, event := ordinaryCarriageFixture(owed)
		runs = append(runs, routedRun{limits: routedDefaults, start: start, events: []daemon.DeliveryEvent{event}})
	}
	dual, shown := dualCarriageFixture()
	wrong := shown
	wrong.Delivery.NoticeShown.Attempt++
	runs = append(runs, routedRun{limits: routedDefaults, start: dual, events: []daemon.DeliveryEvent{wrong, shown}})
	return runs
}

var everyRoutedBranch = []string{
	"open to the table", "close to the table", "moot to the table", "moot ends an entry",
	"telling carried to the table", "telling carried ends an entry", "notice carried of no telling",
	"delivery effect passes out", "restart to both", "point event that is no point", "event of no kind",
	"point the table ignores", "work point to the delivery core", "work point resends a task",
	"work point of another core passes out", "owner notice telling", "controller notice telling",
	"table effect ask_point passes out", "table effect work_point passes out",
	"table effect outage_join passes out", "table effect outage_end passes out",
}

// missingBranches are the branches of everyRoutedBranch that no event of runs takes, and how many
// times each branch is taken. The routing's copy, which TestFaultedCopyIsTheStepWithoutItsFault pins
// to StepDelivery, names each branch it takes.
func missingBranches(runs []routedRun) ([]string, map[string]int) {
	counts := map[string]int{}
	step := routedCopy("", func(b string) { counts[b]++ })
	for _, run := range runs {
		s := run.start
		for _, e := range run.events {
			s, _ = step(run.limits, s, e)
		}
	}
	var missing []string
	for _, b := range everyRoutedBranch {
		if counts[b] == 0 {
			missing = append(missing, b)
		}
	}
	return missing, counts
}

// Every Moot of the delivery core that names an entry of the table ends it, and the table refuses
// none: a Moot whose By the table does not read as a withdrawal leaves its obligation open, and it
// reaches its points and tells its owner for work its producer withdrew.
func TestEveryDeliveryMootEndsItsEntry(t *testing.T) {
	t.Parallel()
	_, counts := missingBranches(fixedRoutedSequences())
	moots, ended := counts["moot to the table"], counts["moot ends an entry"]
	open, refused := counts["moot leaves its entry open"], counts["table effect refuse_moot passes out"]
	t.Logf("%d delivery moots: %d ended an entry, %d left their entry open, %d refused", moots, ended, open, refused)
	if moots == 0 || ended == 0 {
		t.Fatal("the fixed sequences ended no entry by a delivery moot, so this check read nothing")
	}
	if open > 0 || refused > 0 {
		t.Errorf("%d delivery moots left their entry open and the table refused %d", open, refused)
	}
}
