package sim

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the assumptions of the spec's R3 as data: what the simulator assumes about a
// recorded window under a rule other than the one that made it. Each run names by number the
// assumptions its measures rest on (Report.Assumptions), and the simulator's page gives each one
// with its evidence, its direction for each measure and the reading that would test it, so that
// a reader of a result can weigh what it rests on.

// EveryMeasure is the measure of a direction that moves every measure of R4 alike
// (Direction.Measure).
const EveryMeasure = "every measure"

// Direction is the way an assumption moves one measure of R4 if it is wrong: the measure, by
// the name of its group (MeasureGroups) or EveryMeasure, and what it does to it.
type Direction struct {
	Measure string `json:"measure"`
	Moves   string `json:"moves"`
}

// Assumption is one assumption the simulator makes about a window under another rule.
type Assumption struct {
	// Number is the assumption's number: 1 to 18 are the list of the spec's Design, in its
	// order, and 19 onward the ones the simulator adds of its own.
	Number int `json:"number"`
	// Text is what the simulator assumes.
	Text string `json:"text"`
	// Evidence is what a recorded window shows for it.
	Evidence string `json:"evidence"`
	// Directions is the way it moves each measure of R4 if it is wrong.
	Directions []Direction `json:"directions"`
	// Reading is the reading of a window that would test it.
	Reading string `json:"reading"`
	// applies answers whether a run of w rests on the assumption; nil is an assumption every
	// run of every window rests on. drawn says only a run that draws its outcomes from the
	// models rests on it (Options.Lengths), load only a run given fitted load rates
	// (Options.Load), binds only a run whose rule binds a slot past the review to the approval
	// of the issue's head (slotRule.bindsPastReview) or a run of a window recorded under such a
	// rule, which rests on it even where applies answers false, forward only a run whose
	// rule can keep a conflicting head in its phase (AssumptionContext.MovesBack), and exits only
	// a run that keeps the record's own outcomes under the recorded merge rule
	// (AssumptionContext.RecordedMerge): a run that draws its stays from the models gives each
	// stay a drawn length from its entry in the run instead of its recorded exit (run.drawStay).
	applies func(w window.Window) bool
	drawn   bool
	load    bool
	binds   bool
	forward bool
	exits   bool
}

// Assumptions is every assumption the simulator makes, by number, in order: the eighteen of
// the spec's Design in its order, then the ones the simulator adds of its own. A run names
// the ones its own window and rules rest on (AssumptionsOf).
var Assumptions = []Assumption{
	{
		Number:   1,
		Text:     "A work segment takes the length that the record or its model gives, at any number in flight, times the slowdown factor of R3.",
		Evidence: "In the recorded windows the cap moved too little to fit a slowdown on the window itself, so the factor comes from outside it and stands at 1 by default. The factor applies to worker pieces only; external awaiting_person waits keep their recorded or modeled response timing.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "If load slows work, a rule with more issues in flight is favoured, because its work is charged no more than the record's."},
			{Measure: "slotHours", Moves: "Slot-hours and the issues in flight are understated under a rule that starts more work at once."},
			{Measure: "done", Moves: "The issues done are overstated under that rule."},
		},
		Reading: "Read the length of the same phase's segments in each range of 20 issues in flight over a window whose cap moved, and fit the factor on it.",
	},
	{
		Number:   2,
		Text:     "A stretch past the review keeps its recorded or modelled length and outcome.",
		Evidence: "The record holds the length of each stretch in accepting, retro and merging as its own segments; no window shows an architect or a merger slowing as more work waits past the review.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "If architects and mergers are slower with more issues past review, a rule that keeps slots past review is favoured."},
			{Measure: "pastReview", Moves: "The issues past their review are understated under such a rule, holding a slot or not."},
		},
		Reading: "Read the length of the stretches past the review against the number of issues standing past it, over a window whose work past the review piled up.",
	},
	{
		Number:   3,
		Text:     "Send-backs keep their recorded count and cause, or those of their model.",
		Evidence: "Each send-back of a recorded window is a backward phase move with its cause in the daemon's own log line, which the reader keeps. Only a conflict is decided again where a rule moves the wait of its head (R2). A Built read at a checks_red move with the cause red_checks_or_conflict is inferred, not observed. Git's verdict can prove the read's original head clean at its recorded branch and base. In that case, the move remains ordinary rework under that cause, in runtime and in fitting. Otherwise the existing conflict fallback remains. The fallback also applies when git cannot answer the original question. The fallback is not proof of a conflict. Logged mergeability remains authoritative at an unchanged base (R2).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A send-back a rule would have caused and the record does not hold favours that rule. If an unresolved ambiguous send-back was ordinary rework, the conflict fallback favours a rule whose clean answer at a moved base removes that rework."},
			{Measure: "loops", Moves: "The rounds and hours of the loops are the record's under every rule but for the conflicts the run decides again. If an unresolved ambiguous send-back was ordinary rework, the run can remove that rework when the answer at a moved base is clean."},
		},
		Reading: "Read the send-backs of two windows whose work in flight differs, by cause and by the phase they left. Compare git's evidence at the original base for their built ambiguous endpoints. Identify the original questions that git could not answer.",
	},
	{
		Number:   4,
		Text:     "A link removal, a child moved out, a gate closing and an outside blocker's close happen at their recorded time, or at their recorded offset from the wait's start.",
		Evidence: "Dispatch's events give each link, each child and each gate its own moments, which the reader keeps as the lifetime of the link (window.BlockLink, window.GateEvent).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Doubtful, and the direction is unknown: a person who takes a link off sooner under another rule would shorten every wait on it."},
			{Measure: "waits", Moves: "The count and hours of the waits on another issue are the record's, whatever the rule does to the work they hold."},
		},
		Reading: "Read the offset of each link removal from the start of the wait it ended, over two windows whose work ran at different speeds.",
	},
	{
		Number:   5,
		Text:     "A person answers at the recorded time, or at the recorded offset.",
		Evidence: "Replay keeps each explicit awaiting_person piece's recorded length and offset when its start moves. A modeled run samples one absolute answer per ask at its recorded opening plus the fitted response duration; a bound person piece and the approvals signal share that moment. Binding uses the recorded wait start and exact ask ID, or one eligible approval of the exact artifact opened by that start; ask records hold no version, and ambiguous or missing identity retains the Segment model. Standing asks alone hold no worker start.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Doubtful, and the direction is unknown: an answer that came sooner under another rule would start the work waiting on it sooner."},
			{Measure: "waits", Moves: "Person waits are not waits on another issue; answer timing can instead move completions, line waits and slot-hours."},
		},
		Reading: "Compare the recorded person waits and modeled answer moments with the hours of the day each answer came at and the number of asks open; check the waits whose identity is missing or ambiguous separately.",
	},
	{
		Number:   6,
		Text:     "The issues in flight at the window's start enter in their recorded state.",
		Evidence: "A window's first facts are the slots, phases and turns the record shows at its start, which the collection reads from before the window's own span (window.Window.Before). The collection carries the latest authoritative pre-reach physical phase within its generation, fenced by later lifecycle exits and readmission. Both readers seed this initial state at the reach without replaying historical work. A role turn alone supplies no workflow start. The run starts there and runs nothing before it: each issue in flight enters at the piece of its work the start falls in, with the part the record ran before the start and the slot the record shows it holding, and each issue in the line keeps its recorded arrival (run.enter). A piece whose length a model gives runs that length less the part the record ran.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Sound for one window and not for a steady state: the start state carries the recorded rule's choices into every rule's first day, which favours the recorded rule."},
			{Measure: "firstDay", Moves: "The first day is read apart for this reason, so that a reader can weigh the rest of the window without it."},
		},
		Reading: "Read the same measures over the window's first day and over the rest of it, under each rule, and compare the two.",
	},
	{
		Number:   7,
		Text:     "An issue may start once its todo, its links, its gate, its ancestors and its tree allow it, at the times recorded.",
		Evidence: "Built-in rules preserve an issue's own recorded holds but propagate no ancestor worker hold. Only an issue still at admitted, including after its architect has run, waits for an accepted ancestor inside its recorded tree (run.waitingOn). Later starts and a tree root's external Dispatch parent are exempt. Accepted phases are retro and merging, including a hold from either. The reader folds the recorded awaiting_merge phase into merging. Under main a parent held before retro for its children is not accepted. Simulated ancestors use the run's state, and unworked generations use phaseCourse and HoldSpan.From. Saved input has no NextChange identity, so the run cannot apply main's OnNextChange exemption and may hold an admitted next change that native main would start. Opaque caller rules keep their recorded ancestor-hold behavior.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A hold the window misses starts an issue early, which favours a rule that starts more issues. Under main, the unavailable next-change exemption can lengthen first-start waits and understate completions."},
			{Measure: "lineWait", Moves: "The waits in the admission line are shortened by each hold the window does not hold. Under main, the unavailable next-change exemption can lengthen first-start waits."},
		},
		Reading: "Compare own holds, accepted-ancestor waits and recorded tree boundaries with the daemon's admission lines and later worker handoffs (R9). Check the modern next-change identity separately. The saved window cannot establish it.",
	},
	{
		Number:   8,
		Text:     "The work of an issue that never started in the window is unknown.",
		Evidence: "A window holds no work segment of an issue the daemon never started in it, and the run counts those issues apart (Scorecard.NeverStarted).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A scenario that gives such an issue work that finishes favours a rule that starts more issues, and the scenario that gives it none disfavours that rule."},
			{Measure: "done", Moves: "The issues done move with the scenario, which the output names and never calls a bound."},
		},
		Reading: "Run the window under each scenario and read how far the measures move between them.",
	},
	{
		Number:   9,
		Text:     "A link or a child has the lifetime that its events give it.",
		Evidence: "Dispatch's events give each blocked_by link and each parent link a start and an end, which the reader keeps as the link's own span.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A lifetime merged over the window lengthens each wait on it, which favours a rule under which a wait gives its slot back."},
			{Measure: "waits", Moves: "The waits on another issue are as long as the links the window holds."},
		},
		Reading: "Read each link's events against the daemon's own wait lines of the same span.",
	},
	{
		Number:   10,
		Text:     "A slot that comes free is given out in the same pass.",
		Evidence: "In the record the time from a slot coming free to the next start was a median of 18 microseconds and at most 88 seconds.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Sound: a slower hand-out would lengthen every rule's waits for a slot alike."},
			{Measure: "lineWait", Moves: "The waits in the admission line are shorter by the time a hand-out takes, under every rule."},
		},
		Reading: "Read the time from each slot release to the next start in the daemon's admission lines (R9).",
	},
	{
		Number:   11,
		Text:     "A waiting issue costs no pod after the idle release.",
		Evidence: "On one recorded day 43 of 110 waiting issues with a pod had had no role turn for more than 10 minutes.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Doubtful: a rule that leaves more work waiting costs more pods than the run charges it."},
			{Measure: "waitingPods", Moves: "Understated: a run takes a waiting issue's pod away ten minutes after its last role turn, the idle period every recorded release sets by default, and models none of the daemon's other holds of an idle pod, a delivery waiting, a pause hold whether or not a role owned it, a bundle that failed to save or restore, a session's background work, the image, the plugin contract, an update round and a turn in progress among them, so it charges fewer pod-hours than the daemon spent where such a hold kept a pod; the pod-hours of waiting issues are given apart from the slots for this reason."},
		},
		Reading: "Read the pod of each waiting issue against its last role turn, over a day of the record.",
	},
	{
		Number:   12,
		Text:     "An issue that stops working at the window's end would not have finished.",
		Evidence: "A window's last facts are its own; the record shows no outcome of the work still under way at its end.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Reading the end of the window as a stop disfavours a rule that leaves more work under way at the end."},
			{Measure: "done", Moves: "The work left at the end is given apart from the issues done for this reason."},
		},
		Reading: "Read the window against the one after it, and see which of the issues left in flight finished there.",
	},
	{
		Number:   13,
		Text:     "An issue that reopens keeps its later work.",
		Evidence: "The record shows each reopen as an entry of its own, and the work after it as that entry's segments, which the reader keeps as a stage of the issue's work (stagesOf).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Dropping the later work understates the issues finished and the slots held under every rule."},
			{Measure: "slotHours", Moves: "The slot-hours of a reopened issue are the hours of both of its runs."},
		},
		Reading: "Read the work of each reopened issue of a window before and after its reopen.",
	},
	{
		Number:   14,
		Text:     "A child's filing moves with its parent's start.",
		Evidence: "A planner files its children inside its own work segment, which the reader holds as a mark of that segment (mark.child), so a rule that moves the parent's start moves the filing.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Children filed at their recorded times instead would favour a rule that starts parents later."},
			{Measure: "done", Moves: "The issues done move with each child's own arrival in the line."},
		},
		Reading: "Read the offset of each child's filing from its parent's start, over a window with many trees.",
	},
	{
		Number:   15,
		Text:     "Arrivals, priorities and ranks are the same under every rule.",
		Evidence: "A window's arrivals, priorities and ranks are Dispatch's own events, which no rule of the daemon writes.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Doubtful: agents asked for more P0 once P0 skipped the cap, so a rule that changes what P0 does may change the arrivals."},
			{Measure: "urgent", Moves: "The wait of urgent work is read over the issues the record made urgent, and over no other."},
		},
		Reading: "Read how many issues were filed at each priority before and after the release that let P0 start outside the cap.",
	},
	{
		Number:   16,
		Text:     "The tokens and the kills move with the work in flight at the rates fitted on the other windows. Modelled tokens follow the fitted rate per issue-minute, and kills arrive as a seeded Poisson process at the fitted rate per issue-hour.",
		Evidence: "On two recorded windows no model that read only the work in flight met a daily test of the tokens and the kills.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A signal modelled too low lets a rule that admits by signals start work the deployment could not have run."},
			{Measure: "done", Moves: "The issues done are overstated under a signal rule whose signal is modelled too low."},
		},
		Reading: "Read each signal's rate in each range of 20 issues in flight, over two windows whose work in flight differs.",
		load:    true,
	},
	{
		Number:   17,
		Text:     "The merge queue's entries of other projects arrive as recorded, and its settings are those in force in the window.",
		Evidence: "The window holds each stay of another project's pull request in the queue at its recorded moments, and the queue's settings with the moment each came into force.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Another project's entries holding their recorded places charges every rule the same queue, so a rule that brings more of its own work to the queue is charged too little."},
			{Measure: "queue", Moves: "The queue's waits are as long as the entries of other projects make them in the record."},
		},
		Reading: "Read the share of each queue's entries that belong to other projects, over the window's own span.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   18,
		Text:     "The base takes its recorded merges at their recorded times under every rule, and a head holds what the record shows it held.",
		Evidence: "The window holds each first-parent commit of the base branch with the moment GitHub merged it and each head of a pull request with the moment it was pushed, and the run reads each at the moment the work it stands for has reached (window.Repository.BaseAt, window.PullRequest.HeadAt).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Doubtful, and the direction is unknown: a rule that moves many merges of the project's own pull requests changes what the base holds at each moment, and the run does not."},
			{Measure: "loops", Moves: "The rounds of the conflict loops are the ones the recorded base and the recorded heads make: a read is decided on the head it names, and two pull requests a rule puts in one queue or one merge window on the heads their work has reached (R2)."},
			{Measure: "queue", Moves: "The queue's waits hold the base's merges at their recorded moments, whichever of its own pull requests a rule brings to the queue."},
		},
		Reading: "Read the moment each of a window's own merges entered the base against the moment the run's rule brings that pull request to the queue, over a window whose rules move many merges.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   19,
		Text:     "The daemon's down spans happen at their recorded times, and no pass runs inside one or while a process of the daemon initializes, from its start to its first decision.",
		Evidence: "The log of a recorded window gives each boot and each stop of the daemon, and the reader holds the span between two of them as a down span (window.Window.DownSpans). A process decides nothing before its boot's reconcile, whose line that it holds roots for the Dispatch consumer the reader keeps (window.Boot.Holding): on each of the 38 boots of w1 and w3 that line came 124 to 381 seconds after the process started, and the first slot moved after it. A boot that lacks the line holds to its readiness line (window.Boot.Started), which the daemon writes once its boot steps are done, and a boot that lacks both holds nothing.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Sound for the record: work that arrives while the daemon is down or initializes waits for its first decision under every rule, so a run that passed then would start issues earlier than any daemon could."},
			{Measure: "lineWait", Moves: "The waits in the admission line hold the down spans and the initializations of the record under every rule; where a boot lacks its holding line, the readiness line bounds the decision only from above, so those waits can be overstated."},
			{Measure: "slotHours", Moves: "The slot of an issue that is done or leaves the workflow inside a down span or an initialization counts until the first pass after it, as the daemon held it."},
		},
		Reading: "Read the daemon's boots and stops, and the first decision of each boot, against the first start and the first slot moved after each of them.",
		applies: func(w window.Window) bool { return len(w.DownSpans) > 0 || slices.ContainsFunc(w.Boots, initializes) },
	},
	{
		Number:   20,
		Text:     "A phase a wait stopped starts again from where it stopped, with what is left of its work.",
		Evidence: "The daemon's own rule stops the phase of an issue that waits on its children and brings it back at the step its return takes; the record holds the work before and after the wait as one segment with the wait inside it.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "If the work started again from the beginning, a rule that stops a phase for a wait would be charged the work twice, which disfavours it."},
			{Measure: "loops", Moves: "A stopped phase counts no round of a send-back loop, since no move takes the work back."},
		},
		Reading: "Read the work segments that hold a wait on children, before and after the wait, over a window recorded under a rule that stops the phase.",
	},
	{
		Number:   21,
		Text:     "An issue with no priority of its own takes the priority Dispatch resolves for it, rebuilt from its ancestors' recorded events where Dispatch recorded none.",
		Evidence: "Dispatch began to record a resolved priority part way through the recorded windows; before that the reader walks each issue's parent chain, as Dispatch's own rule does (window.ResolvedAt.Recorded).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "An issue counted at a priority it did not have starts outside the cap under a rule with the new P0 start, which favours that rule."},
			{Measure: "urgent", Moves: "The wait of urgent work counts each such issue at the priority the walk gave it."},
			{Measure: "priorityTaken", Moves: "The banded order of the line reads each such issue at that priority too."},
		},
		Reading: "Read the resolved priorities Dispatch recorded against the ones the walk rebuilds, over a window recorded after Dispatch served them.",
		applies: hasRebuiltPriority,
	},
	{
		Number:   22,
		Text:     "A queue removal's cause is the one the reader's classifier gives from GitHub's REST facts, where GitHub's own reason is not in the window.",
		Evidence: "GitHub serves a removal's reason only over GraphQL, which is a read sent as a POST; the reader classifies each removal from the pull request's timeline and the window's merge group runs (raw.ClassifyRemoval).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A removal classified wrongly moves the cost of the queue between the causes, and none of it to or from any other measure."},
			{Measure: "queue", Moves: "The removals by cause are the classifier's, and the output counts how many of them it named."},
		},
		Reading: "Read the classifier's cause for each removal against GitHub's own reason, read once outside the collection.",
		applies: hasClassifiedRemoval,
	},
	{
		Number:   23,
		Text:     "A merge queue's settings are the ones its ruleset history gives, or those read at the collection where the history is refused.",
		Evidence: "GitHub refuses a ruleset's history to the review App's token, so a window whose history could not be read names its settings as taken, with the largest number of the queue's group runs in progress at once beside them.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Settings read later than the window move the queue's group size and build limit, which moves the queue's waits under every rule alike."},
			{Measure: "queue", Moves: "The queue's waits and rebuilt groups rest on the settings the window names."},
		},
		Reading: "Read the ruleset history of the window's span against the settings read at the collection.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   24,
		Text:     "Two heads whose path sets share no path merge clean.",
		Evidence: "The collection reads the paths each head changes, and git's own merge of two heads that change no path in common has nothing to conflict over.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A conflict between two heads that share no path would be missed, which favours a rule that brings more heads to one queue at once."},
			{Measure: "loops", Moves: "The rounds of the conflict loops are understated by each such conflict."},
		},
		Reading: "Read git's merge of each pair of heads of one queue that share no path, over a window's own pairs.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   25,
		Text:     "A pull request's checks are its Actions runs, and no check outside Actions holds its merge.",
		Evidence: "The collection reads each pull request's checks from the repository's Actions runs of its head, and the recorded windows' repositories run their required checks there.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A required check outside Actions would hold a merge that the run lets through, which favours every rule alike."},
			{Measure: "queue", Moves: "The queue's waits hold only the Actions runs of each group."},
		},
		Reading: "Read the required checks of the base branch's rules against the Actions runs the window holds.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   26,
		Text:     "A base commit enters the base branch at GitHub's merge time, which is the moment a head read after it meets it.",
		Evidence: "The collection reads each first-parent commit of the base branch with the moment GitHub merged it, which is the only moment the record gives for a commit entering the base.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A commit read into the base late makes a conflict with it late, which moves the conflict loops of every rule alike."},
			{Measure: "loops", Moves: "The rounds of the conflict loops move with the moment each base commit lands."},
		},
		Reading: "Read each base commit's merge time against the first read of a head that meets it.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   27,
		Text:     "A work segment the window's edge cuts is unfinished there, and its length is the part of it the window holds.",
		Evidence: "A window's collection ends at its own reach, so a segment that runs past the end has no end in the record (window.WorkSegment.End).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A cut segment is shorter than the work was, which understates the work of every rule alike at the window's edges."},
			{Measure: "done", Moves: "An issue whose last segment the edge cuts is counted as work left and not as done."},
		},
		Reading: "Read the length of the segments cut at a window's edge against the same work in the window beside it.",
	},
	{
		Number:   28,
		Text:     "A base commit whose paths share none of a head's merges clean with it.",
		Evidence: "The collection merges a head with each commit of its chain that changes a path the head changes and reads the paths of the rest, and git's own merge of two sides that change no path in common has nothing to conflict over; git conflicts all the same where the base commit adds p/x and the head adds the file p, which share no path.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A conflict of a path one side adds as a file and the other as a directory is one no run answers, so git's answers can only understate the conflicts, which favours a rule that lets a head wait longer for its base."},
			{Measure: "loops", Moves: "The rounds of the conflict loops are understated by each such conflict."},
		},
		Reading: "Read git's merge of each head with the commits of its chain that share none of its paths, over a window's own heads.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
	},
	{
		Number:   29,
		Text:     "A worker is in a turn of a work segment where the segment's own turns put it: the part of a turn outside every segment of its issue runs in none, a segment the slowdown factor stretches keeps each turn at the same share of its length, and a segment of a conflict loop a decision adds is in a turn from its start to its end.",
		Evidence: "Of the slot-hours a recorded window shows with a worker in a turn, 0.5 of 10,279 in w1, 34 of 7,348 in w2 and none in w3 fall outside every work segment of their issue, and 684 of the 98,080 turns of w1 cross a segment's edge; a conflict loop holds the lengths of its segments and not their turns (ConflictLoop).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A turn the run leaves out, or one it adds in a loop's segment, moves the time in a turn of every rule alike, and the time in flight of none."},
			{Measure: "slotHours", Moves: "slotHours.inTurn is understated, and slotHours.noTurn overstated, by the slot-hours of the turns outside a segment, and overstated by the time no worker is in a turn of a conflict loop's segments."},
		},
		Reading: "Read the slot-hours in a turn of each issue inside and outside its work segments, and the hours in a turn of the segments of the record's own conflict loops, over a window.",
	},
	{
		Number:   30,
		Text:     "A send-back a run draws from the models moves the work back to a phase the fitted moves of its cause give, and the issue then works each phase of its own forward work from there up to the phase it left, each segment drawing its own length, turns and send-back, for at most 32 rounds a stretch of work.",
		Evidence: "In w1, 751 of the 761 rounds of a failed test were one segment of implementing before testing again, and 587 of the 855 rounds of a review that asked for changes were implementing and testing before reviewing again; most of the rest walk the same phases with a further send-back inside them, and the most send-backs one issue took in one window's span, a conflict's left out, is 29, in w2.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "A round of another shape moves the rework each send-back adds alike under every rule, which only a forecast's error shows."},
			{Measure: "loops", Moves: "The rounds and hours of the send-back loops are the drawn rounds': a walk shorter than the record's understates their hours, and the bound understates the rounds of models whose chance of a send-back is near one."},
		},
		Reading: "Read the phases each send-back round of a window walks, by its cause and the phase it left, against the issue's own forward work, and the most rounds one stretch of work took.",
		drawn:   true,
	},
	{
		Number:   31,
		Text:     "Another project's entry in a merge queue holds one of the queue's build slots while a group of its pull request that the record shows runs, and for its whole stay where the record shows no group of it; in a forecast, it holds one from its entry for the run of one group the models give.",
		Evidence: "GitHub's queue holds a build slot for an entry while its group builds, not while it waits, and its build limit counts every group it builds, whatever project the entry is of. Of the 1,253 stays of other projects' pull requests that entered a merge queue in w1's span, 1,202 hold a group of their pull request that the record shows building in the stay, and the 51 that hold none stood 97 hours in their queues (window.Repository.MergeGroups).",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "Where the record holds no group, the slot is held longer than GitHub held it, which holds back this project's groups under every rule and disfavours most a rule that brings more of its own work to the queue at once."},
			{Measure: "queue", Moves: "This project's queue waits run long, to its merges and to its removals, by the time such a stay holds a slot GitHub did not hold."},
			{Measure: "done", Moves: "An issue whose merge waits on such a slot is done later, so the issues done are understated."},
		},
		Reading: "Read GitHub's own group runs for each stay of another project's pull request that the window holds no group of, against the time that stay stood in the queue.",
		applies: hasOtherProjectStay,
	},
	{
		Number:   32,
		Text:     "A pause of the project holds every pass at its recorded time under every rule, with each start and each slot release the pass would make, the resume runs one pass of its own, and a piece of work under way keeps its recorded length through the pause.",
		Evidence: "The log of a recorded window gives each pause of the project and its resume (window.Window.Pauses); while one stands, the daemon's pass promotes nothing and gives back no slot, and each worker is stopped once its turn under way ends. A recorded work segment runs by the wall clock from one phase move to the next, so the part of a pause that falls inside it is already in its length.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "The run models neither the stop of each worker at a pause nor the pacing of the launches at its resume, so work a rule moves into a pause is too short, by the part of the pause it would have waited, and work a rule moves out of one is too long, by the part of the pause its recorded length holds."},
			{Measure: "lineWait", Moves: "The waits in the admission line hold the pauses of the record under every rule."},
			{Measure: "slotHours", Moves: "The slot of an issue that is done or leaves the workflow inside a pause counts until the first pass after the resume, as the daemon held it."},
			{Measure: "done", Moves: "An issue whose work a rule moves into a pause is done too early, and one whose work it moves out of a pause too late."},
		},
		Reading: "Read the work segments that hold a pause against the same phase's segments that hold none, and the first start after each resume, over a window with pauses.",
		applies: func(w window.Window) bool { return len(w.Pauses) > 0 },
	},
	{
		Number:   33,
		Text:     "Under a rule that binds a slot past the review, the binding of an issue's slot to the approval of its head ends only at a fact the window records: the merge, a leave, a pull request of another number and a new generation; and a parent is held before its merge and its retro only for a child of it that stood open when its last step passed.",
		Evidence: "The daemon also ends the binding at a plan version that changes or removes the bound task and at a stop of that task (workflow's plan_given.go and plan_stop.go), and holds a parent for a root of another tree resting on its approval (workflow's acceptanceHeld). A window records none of the three. A window recorded under a binding rule also holds no binding or owed-start state: its slotless waiting work past review is conservatively counted as waiting for a slot, not assumed unbound. This conservative binding reading applies only where no other recorded fact, such as a stopped tree, proves an exemption.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "An issue whose binding the daemon would have ended, or whose hold the run does not see, keeps its slot past its review in the run, which holds back the work behind it and disfavours a rule that keeps a slot past the review."},
			{Measure: "pastReview", Moves: "The issues past their review that hold a slot are overstated, and those that hold none understated, by each such issue."},
			{Measure: "slotHours", Moves: "Slot-hours are overstated by the time each such issue keeps its slot past its review."},
			{Measure: "priorityTaken", Moves: "Unknown recorded binding state can overstate slot demand and priority-taken pairs by counting work that needed no slot."},
			{Measure: "waitingPods", Moves: "Unknown recorded binding state can overstate waiting-pod hours; r3.unknownBindingIssueHours gives the affected issue-hours over the scorecard's span, with its first day apart. This exposure is zero for w1, w2 and w3 because their rules bind no slot to an approval, not because they all release at review."},
		},
		Reading: "Read the daemon's own lines of each binding it ended and each parent it held before its retro, over a window collected while the daemon binds a slot past the review, against the facts the window records at those moments.",
		applies: hasApproval,
		binds:   true,
	},
	{
		Number:   34,
		Text:     "An opaque caller's admission rule, or an unknown recorded rule, leaves every slotless waiting issue conservatively counted as waiting for a slot.",
		Evidence: "A caller's AdmissionRule exposes its decisions but not the phase, binding and ready-mark conditions that prove a slot exemption; an unregistered recorded rule exposes none of them.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "This changes no work or slot ownership; it changes only the reading of demand where the rule cannot prove an exemption."},
			{Measure: "priorityTaken", Moves: "Slot demand and priority-taken pairs can run high by including work whose rule requires no slot."},
			{Measure: "waitingPods", Moves: "Waiting-pod hours can run high by including the pods of such work."},
		},
		Reading: "Compare each slotless waiting stint with the caller's own slot requirement, including its phase, binding and ready state.",
	},
	{
		Number:   35,
		Text:     "A merge-forward conflict adds rework in the same phase and opens no backward send-back round.",
		Evidence: "w3 records eight conflict returns, four on its first day. Each is an explicit backward move from merging to implementing, with trigger backward and cause conflict. These returns are not the forward-merge operation itself.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "If a failed forward merge causes an explicit backward return, modeling only same-phase rework favours a merge-forward rule."},
			{Measure: "loops", Moves: "Conflict rounds and loop-hours are understated by each explicit backward return the same-phase model omits, even when it charges rework."},
			{Measure: "done", Moves: "Completions can be overstated if an omitted return adds work beyond the same-phase rework."},
		},
		Reading: "Read every explicit backward conflict return separately from forward-merge attempts. Compare conflict rounds, loop-hours and completions under the recorded rule and held-out forecasts.",
		applies: func(w window.Window) bool { return len(w.Repositories) > 0 },
		forward: true,
	},
	{
		Number:   36,
		Text:     "Under the recorded merge rule, the project's own pull requests keep their recorded queue exits and outcomes. If an entry occurs after its recorded exit, it leaves at entry instead. A stay without a recorded exit never leaves.",
		Evidence: "For an ended recorded stay, recordedMergeRule.Step uses max(RecordedExited, Entered). The entry keeps its recorded merge or removal outcome and cause. For the project's own stays, run.readQueues moves entries placed by issue work with that work. Entries already standing at the window's start keep their recorded entry times. Other projects' entries also keep their recorded times. With Options.Lengths, run.drawStay replaces the recorded exit with a sampled duration anchored to the run's entry. That route does not use fixed calendar exits. The record supplies entry and exit times and outcomes (window.QueueStay). It does not show what the exit would be after moving an entry.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "For stays with recorded exits, compare fixed calendar exits with preserving each stay's recorded duration. Earlier entry lengthens the queue wait. Later entry shortens it, to zero when entry reaches or passes the recorded exit. Effects on other measures depend on which work and slot releases wait for the queue exit."},
			{Measure: "queue", Moves: "Compare each stay with preserving its recorded duration. For stays with recorded exits, earlier entry overstates the wait by the entry's shift. Later entry understates it by that shift, capped at the recorded duration."},
			{Measure: "pastReview", Moves: "If a queue exit holds work past review, earlier entry can extend that period relative to preserving the recorded duration. Later entry can shorten it. The affected issue can hold a slot or have none. Other work can outlast the queue stay, so aggregate counts need not move."},
			{Measure: "slotHours", Moves: "If a queue exit holds completion, earlier entry can add in-flight hours relative to preserving the recorded duration. Later entry can remove them. Slot-hours change only where the issue holds a slot during the affected period. Other work can outlast the queue stay, so aggregate totals need not move."},
			{Measure: "done", Moves: "If completion waits for a queue exit, fixed calendar exits can change which issues finish within the window. Later entry can count a completion whose recorded duration would have extended beyond the window. Earlier entry cannot finish that stay before its recorded exit. Other work can still prevent completion."},
		},
		Reading: "For each moved own entry, compare the fixed calendar exit with entry plus the recorded duration. Read that pull request's merge-group and check timings. Check whether those events would move with entry or still wait on another entry. Separate queue-limited completions from issues held by later work. Compare their past-review, in-flight and queue hours under both exit conventions.",
		applies: hasOwnStay,
		exits:   true,
	},
	{
		Number:   37,
		Text:     "Observed pre-workflow design activity keeps its recorded times and source costs, without becoming executable work or a workflow start. A filing moves only with the first evidenced start of its own generation and lifecycle; otherwise it remains an independent recorded arrival where that projection is established. Recorded-length replay keeps each later piece's start offset from its stage's first work start.",
		Evidence: "Native queued-decision log lines establish queued state; admission, lifecycle, phase, slot and initial-state evidence determine whether a workflow run has started. A gate-opening event can change native ran without establishing a work stage or lifecycle.OpenUnderWorkflow. Filings in a generation with no work stage remain independent recorded arrivals and cannot borrow a closed generation's stage. A recorded closed gate or open children can independently exclude slot-only waiting at each instant. Per-window classifications and measured directions require a source audit and comparison runs; they are not inferred from an arbitrary turn. stagesOf derives each piece's due offset from WorkSegment.Start, and nextPiece retains it from the simulated stage start, no earlier than the preceding work's end. A recorded segment can start at a later slot acquisition within a phase visit, so that start is not independent recorded eligibility evidence.",
		Directions: []Direction{
			{Measure: EveryMeasure, Moves: "This projection predicts no arbitrary future design response to another admission rule. Independent arrivals can favour a rule that starts parents later; retained run offsets can postpone a filing when that run moves later and advance it when the run moves earlier. Gates keep absolute times. Unknown history withholds only dependent numeric readings, and a run that actually needs missing lifecycle state is incomplete."},
			{Measure: "waitOnlyForSlot", Moves: "Compared with starting following work as soon as preceding work and blockers allow, retained offsets can delay it even with free capacity. Shortening earlier work can leave in-flight gaps before the next due time. Those gaps are not capacity-only waiting. At due time, runnable work counts immediately while capacity is unavailable; running slotless continuations remain eligible between turns. Recorded eligibility uses the current visit's native phase entry, carried physical state or work under way, never a future worker or slot start. Missing readiness withholds only overlapping capacity-only average, maximum and hours, with the first day clipped separately."},
			{Measure: "slotHours", Moves: "Removing an unsupported work stage removes its fabricated flight, not observed turn or pod costs. Off-slot design time contributes no held-slot hour. Reference and recorded-length output retain attributable source spans; forecasts copy no held-out observed length."},
		},
		Reading: "For each window, publish the affected issue, generation, entry, exit, queued-state observations, first evidenced run start or missing field, and filing anchors. Publish each affected piece's retained due time, actual start and independent recorded readiness witness or missing interval. Compare counterfactual gaps and measured directions at the repaired head without changing R2 timing, R4 definitions or thresholds; incomplete readings close no row. The disclosure neither replaces the classifier repair nor fixes a failed comparison. No total-runtime KPI is added.",
	},
}

// hasApproval says whether a work segment of w is a review that ends in the approval of its
// head, which binds a slot under a rule that binds one past the review (assumption 33).
func hasApproval(w window.Window) bool {
	for _, in := range w.Issues {
		if slices.ContainsFunc(in.Timeline.Segments, approves) {
			return true
		}
	}
	return false
}

// approves says whether a review ends in approval of its head, which binds its issue's slot.
func approves(segment window.WorkSegment) bool {
	return segment.Phase == string(phase.Reviewing) && segment.Outcome == string(raw.TriggerReviewApproved)
}

// hasRebuiltPriority says whether any issue of w takes a resolved priority the reader rebuilt
// from its ancestors rather than one Dispatch recorded.
func hasRebuiltPriority(w window.Window) bool {
	for _, in := range w.Issues {
		if slices.ContainsFunc(in.ResolvedPriority, func(r window.ResolvedAt) bool { return !r.Recorded }) {
			return true
		}
	}
	return false
}

// hasClassifiedRemoval says whether any stay in a merge queue of w ended at a cause the
// reader's classifier gave rather than GitHub's own reason.
func hasClassifiedRemoval(w window.Window) bool {
	return ClassifiedRemovals(w) > 0
}

// hasOtherProjectStay says whether a merge queue of w holds a stay of another project's pull
// request, whose build slot assumption 31 reads.
func hasOtherProjectStay(w window.Window) bool {
	for _, repo := range w.Repositories {
		for _, pull := range repo.PullRequests {
			if pull.OtherProject && len(pull.QueueStays) > 0 {
				return true
			}
		}
	}
	return false
}

// hasOwnStay says whether a merge queue of w holds a stay of the project's own pull request
// that the run's queue holds, whose exit the recorded merge rule takes from the record
// (assumption 36): one whose recorded exit falls after the window's start, or that the record
// never ends. A stay that stood in the queue at the start is one: the run keeps its recorded
// entry, and it still leaves at its recorded exit. A stay that ended at or before the start is
// the record's past, as run.readQueues reads it, and another project's stay is outside the
// assumption, which is about the project's own pull requests.
func hasOwnStay(w window.Window) bool {
	inRun := func(stay window.QueueStay) bool { return stay.Exited.IsZero() || stay.Exited.After(w.From) }
	for _, repo := range w.Repositories {
		for _, pull := range repo.PullRequests {
			if !pull.OtherProject && slices.ContainsFunc(pull.QueueStays, inRun) {
				return true
			}
		}
	}
	return false
}

// ClassifiedRemovals is how many stays in the merge queues of w ended at a cause the reader's
// classifier gave from GitHub's REST facts rather than at GitHub's own reason, which a run's
// output names beside the removals by cause (assumption 22).
func ClassifiedRemovals(w window.Window) int {
	classified := 0
	for _, repo := range w.Repositories {
		for _, pull := range repo.PullRequests {
			for _, stay := range pull.QueueStays {
				if stay.ExitCauseSource == window.ExitCauseClassifier {
					classified++
				}
			}
		}
	}
	return classified
}

// AssumptionContext is what a run brings to the assumptions it rests on, beside its window
// (AssumptionsOf). The zero value is a run that keeps the record's own outcomes and signals,
// under a rule that binds no slot past the review and whose conflict path is unknown, and
// under a merge rule other than the simulator's recorded one.
type AssumptionContext struct {
	// Drawn says the run draws its outcomes from the models (Options.Lengths).
	Drawn bool
	// Load says the run takes fitted load rates (Options.Load).
	Load bool
	// Binds says the run's rule binds a slot past the review to the approval of the issue's
	// head (slotRule.bindsPastReview).
	Binds bool
	// MovesBack says the run's rule is one of the simulator's own and moves a head that
	// conflicts with its base back to implementing (conflictMovesBack, conflictChecksRed).
	// A rule that keeps such a head in its phase leaves it false, and so does a caller's own
	// rule, whose conflict path is unknown: a run then rests on the assumptions of that path.
	MovesBack bool
	// RecordedMerge says the run's merge rule is the simulator's recorded rule
	// (recordedMergeRule), which leaves each entry at the later of its recorded exit and its
	// entry in the run. The rule a name builds decides, not the name: a caller's own rule leaves
	// it false under whatever name a registry gives it, and the recorded rule sets it under any.
	RecordedMerge bool
}

// AssumptionsOf is the number of each assumption a run of w rests on, in order: every
// assumption but those whose window holds nothing for them to bear on, those of a run that draws
// its outcomes for a run that keeps the record's own, those of modeled load for a run without
// it, those of a binding rule where neither the run's rule nor the window's recorded rule binds
// a slot past the review, those of a conflicting head kept in its phase for a run whose rule
// moves it back, and those of the recorded merge rule's exits for a run under another merge rule
// or one that draws its stays from the models.
func AssumptionsOf(w window.Window, given AssumptionContext) []int {
	numbers := make([]int, 0, len(Assumptions))
	recordedBinds := false
	for _, rule := range recordedRules(w, Rules) {
		recordedBinds = recordedBinds || rule.bindsPastReview
	}
	for _, assumption := range Assumptions {
		if (assumption.applies != nil && !assumption.applies(w) && !(assumption.binds && recordedBinds)) ||
			(assumption.drawn && !given.Drawn) || (assumption.load && !given.Load) ||
			(assumption.binds && !given.Binds && !recordedBinds) || (assumption.forward && given.MovesBack) ||
			(assumption.exits && (!given.RecordedMerge || given.Drawn)) {
			continue
		}
		numbers = append(numbers, assumption.Number)
	}
	return numbers
}
