package raw

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// ReleaseSpan is independent deployment evidence, not a window part. Bounds
// are half-open; an uncovered instant or an unread candidate remains unknown.
type ReleaseSpan struct {
	From     time.Time      `json:"from"`
	To       time.Time      `json:"to"`
	Daemon   string         `json:"daemon"`
	CatchUp  string         `json:"catchUp,omitempty"`
	Builds   []ReleaseBuild `json:"builds"`
	Evidence []string       `json:"evidence"`
}

// ReleaseBuild identifies the source that ran. Tag and image are descriptive;
// only the full source commit selects a transition rule.
type ReleaseBuild struct {
	Commit  string `json:"commit"`
	Release string `json:"release,omitempty"`
	Image   string `json:"image,omitempty"`
}

func readReleaseRecord(path, expected string) ([]ReleaseSpan, []time.Time, error) {
	if path == "" || len(expected) != 64 {
		return nil, nil, fmt.Errorf("--release-record and its 64-hex --release-record-sha256 are required together")
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return nil, nil, fmt.Errorf("invalid release-record SHA-256: %w", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(content)
	if actual := hex.EncodeToString(sum[:]); !strings.EqualFold(actual, expected) {
		return nil, nil, fmt.Errorf("release-record SHA-256 mismatch: got %s, want %s", actual, expected)
	}
	var record struct {
		Spans json.RawMessage `json:"spans"`
		Boots []struct {
			At time.Time `json:"at"`
		} `json:"boots"`
	}
	if err := json.Unmarshal(content, &record); err != nil {
		return nil, nil, fmt.Errorf("decode release record: %w", err)
	}
	if len(record.Spans) == 0 || isNull(record.Spans) {
		return nil, nil, fmt.Errorf("release record has no spans array")
	}
	var spans []ReleaseSpan
	if err := decodeStrict(record.Spans, &spans); err != nil {
		return nil, nil, fmt.Errorf("decode release-record spans: %w", err)
	}
	var boots []time.Time
	for i, boot := range record.Boots {
		if boot.At.IsZero() {
			return nil, nil, fmt.Errorf("release-record boot %d has no at timestamp", i+1)
		}
		boots = append(boots, boot.At.UTC())
	}
	return spans, boots, nil
}

func validateReleaseRecord(spans []ReleaseSpan) error {
	for i, span := range spans {
		if span.From.IsZero() || !span.To.After(span.From) || i > 0 && span.From.Before(spans[i-1].To) {
			return fmt.Errorf("release-record span %d has invalid, out-of-order or overlapping bounds", i+1)
		}
		if len(span.Evidence) == 0 || slices.Contains(span.Evidence, "") {
			return fmt.Errorf("release-record span %d has no evidence citation", i+1)
		}
		// "unknown" is a span no record bounds: no daemon state or catch-up
		// path can be read in it, so every transition there stays incomplete
		// (recordedBuildsAt). Its builds are the image candidates the applies
		// around it can select, kept for its readers; none of them decides.
		switch span.Daemon {
		case "running", "unknown":
			if span.CatchUp != "" {
				return fmt.Errorf("release-record span %d has a catchUp path outside a stopped daemon", i+1)
			}
		case "stopped":
			if span.CatchUp != "replay" && span.CatchUp != "snapshot" && span.CatchUp != "unknown" {
				return fmt.Errorf("release-record span %d has an invalid catchUp path", i+1)
			}
		default:
			return fmt.Errorf("release-record span %d has no running, stopped or unknown daemon state", i+1)
		}
		for _, build := range span.Builds {
			if !IsCommitSHA(build.Commit) {
				return fmt.Errorf("release-record span %d names no full lower-case source commit: %q", i+1, build.Commit)
			}
		}
	}
	return nil
}

// historicalRule is what differs between the read builds. slotLiveness: the
// build's TreeLive reads a held slot or the admission line, not a lifecycle.
// snapshotUnread: its boot listing path (applySummary) was not read, or was
// read and differs in a way the reader does not model, so a snapshot catch-up
// under it stays incomplete; its event path was read. noFormerTree: its
// readmit records no tree the issue left, since its record.Issue has no
// HandedOverFrom, so an orphan it readmits leaves no hand-over mark. started:
// the phases its run stands in only after its start, and opens those its move
// out of admitted starts its run in, planning where none are named (startRule).
// slot: the frozen slot rule that reads its admission code, nil where none is
// established (slotCandidatesAt). phases: the phase list of its code, about
// each of which alone its slot and start rules answer a question
// (slotReading.ask, provesStartAt).
type historicalRule struct {
	slotLiveness   bool
	snapshotUnread bool
	noFormerTree   bool
	// treeRunNumbers separates a tree architect's run from its issue's own run
	// (record.Issue.GenerationOf and TreeRun at 9d1aabcf/4803fa09/fca92741).
	// taskPhases: the phase line can name a task and the issue's own aggregate phase
	// (workflow.Engine.arrive's textNamesTask branch, record.issuePhaseOfTasks).
	// nextChanges: the engine opens a next change of an issue (workflow.StartNextChange).
	// checkRoleConfigurable: config permits production_check=off and open checks
	// keep their stored role, so a claim line needs an observed check opening.
	// severalChecks: one issue can hold several open production checks at once, so a
	// close retires the checking claim only where no other check of that role is open
	// (fca92741 workflow/check.go openCheck:67-117, checkClosed:924-949).
	// postCloseRetro: done leaves may open a retro after close (workflow/retro.go).
	treeRunNumbers        bool
	taskPhases            bool
	nextChanges           bool
	markedNextChange      bool
	lifecycleLiveness     bool
	checkRoleConfigurable bool
	severalChecks         bool
	postCloseRetro        bool
	checkRole             Role
	started               []Phase
	opens                 []Phase
	slot                  *ruleSpec
	phases                []Phase
}

// startRule is what a build's own moves say of its run's start: its run stands in each phase of
// started only after its start, and its move out of admitted into each phase of opens is that
// start.
type startRule struct {
	started, opens []Phase
}

// provesStart says whether a native move from from to to, under the build r reads, proves that its
// run had started by the move's instant: it leaves a phase the run stands in only after its start,
// or it is the build's move out of admitted that starts the run. A move the build has no row of
// proves nothing.
func (r startRule) provesStart(from, to Phase) bool {
	if from == PhaseAdmitted {
		return slices.Contains(r.opens, to)
	}
	return slices.Contains(r.started, from)
}

// startRule is rule's; older profiles default to admitted-to-planning, newer ones name their own first steps.
func (rule historicalRule) startRule() startRule {
	if rule.opens == nil {
		return startRule{started: rule.started, opens: historicalOpens}
	}
	return startRule{started: rule.started, opens: rule.opens}
}

// or is what r or o says: a move proves the start where some build says so.
func (r startRule) or(o startRule) startRule {
	either := func(a, b []Phase) []Phase {
		out := slices.Clone(a)
		for _, p := range b {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	return startRule{started: either(r.started, o.started), opens: either(r.opens, o.opens)}
}

// The v19..v22 and early untagged builds write their phase line in transition alone,
// out of the issue's phase, which a Table or backwardRows row must leave (v20.42.5
// workflow/engine.go:1537-1538,1581,1606, row :1707-1714). Their one admitted row starts
// planning (v19.49.1 workflow/table.go:62, e614c109 :59, a4afc224 :62, 8298fc71 :59,
// v20.42.5 :66, v22.16.2 :60); none names awaiting_children or step. The frozen v26
// start and task/aggregate rules are recorded separately in candidate_profiles.go.
// These older builds differ in the rows they leave:
//   - v20.25.1, v20.42.5, v22.14.1 and v22.16.2 leave phase.Order alone (v20.42.5
//     workflow/table.go:66-86, backwardRows :95-108);
//   - v19.49.1, v19.57.3 and the untagged builds through 8298fc71 but e614c109 leave awaiting_merge
//     too (v19.49.1 table.go:77-78, a4afc224 :77-78, 8298fc71 :74-75);
//   - e614c109 has no accepting, and leaves awaiting_merge and production_check (table.go:72-74,
//     backwardRows :77-87).
var (
	historicalOpens            = []Phase{PhasePlanning}
	startedInOrder             = phaseOrder
	startedWithMergeWait       = append(slices.Clone(phaseOrder), PhaseAwaitingMerge)
	startedWithProductionCheck = []Phase{PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseRetro, PhaseMerging,
		PhaseAwaitingMerge, "production_check"}
)

// The phase list of each read build's code (the const block of phase/phase.go at the commit). A
// build answers no question about a phase its code does not have, neither its frozen slot rule
// (slotReading.ask) nor its start rule (provesStartAt), so a reading of one stays unread: a recorded
// move into or out of such a phase puts the record's build in doubt. The older lists below
// have no awaiting_children or step; the frozen v26 lists are in candidate_profiles.go.
//   - phasesWithMergeWait: admitted, awaiting_person, planning through merging, awaiting_merge, done
//     and held, at e9be5bb3 (:11-30), 9542c6fb (:16-35), 9689e2c5, a4afc224, e54a89b1, 99675809 and
//     d44d3a69 (:11-28), and d9aee5bf, 39b51494, b0cc910f, d86f8de8, 8109a38d, 571f729b and
//     cc5dd886 (:9-26);
//   - phasesWithoutMergeWait: the same but awaiting_merge, at 52b3cf5c, 958173da, bafd3618 and
//     2d3d7333 (:16-34);
//   - phasesWithoutPerson: phasesWithMergeWait but awaiting_person, at 59214edf, 7d025708,
//     3bab1a8a, 356d642d and 8298fc71 (:9-21);
//   - phasesWithProductionCheck: admitted, planning, implementing, testing, reviewing, retro,
//     merging, awaiting_merge, production_check, done and held, at e614c109 (:9-21), which has no
//     awaiting_person and no accepting.
var (
	phasesWithMergeWait = []Phase{PhaseAdmitted, PhaseAwaitingPerson, PhasePlanning, PhaseImplementing, PhaseTesting,
		PhaseReviewing, PhaseAccepting, PhaseRetro, PhaseMerging, PhaseAwaitingMerge, PhaseDone, PhaseHeld}
	phasesWithoutMergeWait    = slices.DeleteFunc(slices.Clone(phasesWithMergeWait), func(p Phase) bool { return p == PhaseAwaitingMerge })
	phasesWithoutPerson       = slices.DeleteFunc(slices.Clone(phasesWithMergeWait), func(p Phase) bool { return p == PhaseAwaitingPerson })
	phasesWithProductionCheck = []Phase{PhaseAdmitted, PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseRetro,
		PhaseMerging, PhaseAwaitingMerge, "production_check", PhaseDone, PhaseHeld}
)

// headStarted is main's: HEAD marks a run started at arrive's move out of admitted
// (workflow/engine.go:4251-4252) into any phase that carries a run (record/record.go:5480), the
// first step of its line among them (workflow/table.go:144), and its run stands in the forward
// line (phase/phase.go:83), a deployment's step (:40) or verifying (:50) after that move. A move
// into awaiting_children goes through no arrive and marks no start (workflow/
// awaiting_children.go:18-26,184-253), from admitted or from held; a root waits in awaiting_person
// before its first step (awaiting_reconcile.go:590-593); and a task stopped before its first step
// stands held from admitted (plan_stop.go:90). Two HEAD paths put an issue into a step with no
// arrive, and neither reaches a run whose start no arrive marked. A task stopped before its first
// step goes back to admitted through waitForFirstStep (engine.go:813-816, plan_given.go:514-517,
// plan_stop.go:500-511), so the restart into a step (startAtFirstStep, plan_stop.go:387-480) takes
// only a task whose work ran. The return out of awaiting_children (awaiting_children.go:1005-1019)
// sends back a start that one of the doors of :18-26 held, each a start of a run under way: the
// transition's guard holds a start only out of planning through accepting (:370-382).
var headStarted = append(slices.Clone(phaseOrder), PhaseStep, "verifying")

// mainRule is HEAD's, the reading of rule `main` at a commit the table does not read: its start
// (headStarted), a production check that starts tester (checkCausedAt), TreeLive reading the
// lifecycle (record/project.go:2067-2079) and readmit recording the tree the issue left
// (admit/admit.go:2096).
var mainRule = historicalRule{taskPhases: true, nextChanges: true, checkRole: "tester", started: headStarted, opens: headStarted}

// anyStart is what some read build, or HEAD, says of a run's start: a move it does not prove
// proves nothing whichever build is in force, so an unread build leaves it undecided only where
// some build would prove it.
var anyStart = func() startRule {
	all := mainRule.startRule()
	for _, rule := range historicalReleases {
		all = all.or(rule.startRule())
	}
	return all
}()

// releaseCommits is the commit each named release was tagged at.
var releaseCommits = map[string]string{
	"legion-v19.49.1": "e9be5bb3107353332a0e10aa504a1638e8be8448",
	"legion-v19.57.3": "9542c6fbbecd184ccee73523ab3defa39d6cf23a",
	"legion-v20.25.1": "52b3cf5c002a2ac004ba7563b5004edba05c846e",
	"legion-v20.42.5": "958173da0ea4cd03290a1964edf9eb92e6685200",
	"legion-v22.14.1": "bafd3618eb58722419c77f34174c1b77525c891b",
	"legion-v22.16.2": "2d3d73331b16e133ba445a8d79097122fce38cec",
}

// historicalReleases is deliberately closed: an unknown release is not main.
// Paths below are under packages/daemon/internal at the named release. The
// functions, not today's admission policy, define the transitions read here.
// A slot rule is set only where the build's own admission code establishes it.
// 9542c6fb (keptToReadyMark) keeps a slot through every wait until awaiting_merge,
// done or a leave (record/project.go:564-566, admit/admit.go:1112-1150, its one
// ReleaseSlot); e9be5bb3's admission
// code is 9542c6fb's (`git diff e9be5bb3 9542c6fb` changes only readmit's gate
// carry and its ClearTreeGeneration call, admit/admit.go:1028-1032,1048 at
// e9be5bb3, and OutOfWorkflow's list form; KeepsSlot is record/project.go:554-556
// at e9be5bb3). 52b3cf5c, 958173da, bafd3618 and 2d3d7333 (keptThroughReview)
// keep a slot in admitted, awaiting_person, planning through reviewing and held
// (PhaseKeepsSlot, record/project.go:791-799 at 52b3cf5c, :792-800 at the
// others) and give it back for an unfinished blocker or an open child
// (releaseSlotsForWaits, admit/admit.go:1560 at 52b3cf5c, :1592 at 958173da,
// :1606 at bafd3618, over blockers/blockers.go:329 waitsOf), a root awaiting a
// person keeping it; PhaseKeepsSlot, KeepsSlot, NeedsSlot, releaseSlots,
// releaseSlotsForWaits and waitsOf are byte-identical across the four. 9689e2c5
// keeps its own (keptUntilDone), and so do the eleven untagged builds a4afc224,
// e54a89b1, 99675809, d44d3a69, d9aee5bf, 39b51494, b0cc910f, d86f8de8,
// 8109a38d, 571f729b and cc5dd886, whose slot code is 9689e2c5's. Apply's first
// statement releases the returned slots (admit/admit.go:104 at a4afc224, :103 at
// d9aee5bf); releaseReturnedSlots, releaseInactiveSlots (releasesSlot or
// record.OutOfWorkflow), releasesSlot (Phase == phase.Done or AwaitingPerson())
// and releaseSlots are admit/admit.go:1006-1008,1010-1014,1016-1018,1030-1049 at
// a4afc224, 99675809 and d44d3a69; :1035-1037,1039-1043,1045-1047,1059-1078 at
// e54a89b1 and 9689e2c5; :955-957,959-963,965-967,979-998 at d9aee5bf,
// 39b51494, b0cc910f and d86f8de8; :953-955,957-961,963-965,977-996 at 8109a38d,
// 571f729b and cc5dd886, with equal bodies at all twelve. AwaitingPerson is a
// root in awaiting_person with an Awaiting record (record/record.go:227 at
// a4afc224, the same body at the others). releaseSlots is the one caller of
// ReleaseSlot (admit/admit.go:1041 at a4afc224), and none of the twelve has
// releaseSlotsForWaits, waitsOf, KeepsSlot, NeedsSlot or PhaseKeepsSlot, so no
// link wait, children wait or ready mark gives a slot back. e614c109, 59214edf,
// 7d025708 and 3bab1a8a keep theirs (keptToDone): Apply's first statement
// releases the done slots (admit/admit.go:86), and releaseDoneSlots (Phase ==
// phase.Done) and releaseInactiveSlots (that or record.OutOfWorkflow) call
// releaseSlots, admit/admit.go:692-694,696-700,705-737 at e614c109, 59214edf and
// 7d025708 and :695-697,699-703,708-740 at 3bab1a8a, equal bodies at all four;
// none of the four names awaiting_person, awaiting_children or a wait release.
// Each rule answers only about the phases of its own build (phases).
var historicalReleases = map[string]historicalRule{
	// dispatchIssue/sessionStatusWrite/ReenterChild: workflow/engine.go:247-272,
	// 287-327,448-482; leave: workflow/linger.go:51-95; applyObservation,
	// readmittable,readmit: admit/admit.go:753-796,897-899,925-975;
	// Adopt: workflow/adopt.go:115-164.
	"e9be5bb3107353332a0e10aa504a1638e8be8448": {checkRole: "tester", started: startedWithMergeWait, slot: &keptToReadyMark, phases: phasesWithMergeWait},
	// Same admission/leave rules; dispatchIssue/sessionStatusWrite/ReenterChild:
	// workflow/engine.go:273-298,313-353,474-508; Adopt: workflow/adopt.go:115-164.
	"9542c6fbbecd184ccee73523ab3defa39d6cf23a": {checkRole: "tester", started: startedWithMergeWait, slot: &keptToReadyMark, phases: phasesWithMergeWait},
	// dispatchIssue/sessionStatusWrite/ReenterChild: workflow/engine.go:404-438,
	// 498-538,678-707; leave: workflow/linger.go:63-105; applyObservation,
	// orphan,readmit: admit/admit.go:1107-1150,1186-1201,1273-1322;
	// Readmittable: record/record.go:2077-2079; moveIntoTree: workflow/adopt.go:254-275.
	"52b3cf5c002a2ac004ba7563b5004edba05c846e": {checkRole: "tester", started: startedInOrder, slot: &keptThroughReview, phases: phasesWithoutMergeWait},
	// dispatchIssue/sessionStatusWrite/ReenterChild: workflow/engine.go:411-445,
	// 505-545,700-734; leave: workflow/linger.go:65-99; applyObservation,
	// orphan,readmit: admit/admit.go:1139-1182,1218-1233,1305-1354;
	// Readmittable: record/record.go:2235-2237; moveIntoTree: workflow/adopt.go:255-276.
	"958173da0ea4cd03290a1964edf9eb92e6685200": {checkRole: "tester", started: startedInOrder, slot: &keptThroughReview, phases: phasesWithoutMergeWait},
	// dispatchIssue/sessionStatusWrite/ReenterChild: workflow/engine.go:433-467,
	// 527-567,722-755; leave: workflow/linger.go:70-107; applyObservation,
	// orphan,readmit: admit/admit.go:1147-1190,1226-1241,1313-1362;
	// Readmittable: record/record.go:2537-2539; moveIntoTree: workflow/adopt.go:255-276.
	"bafd3618eb58722419c77f34174c1b77525c891b": {checkRole: "tester", started: startedInOrder, slot: &keptThroughReview, phases: phasesWithoutMergeWait},
	// dispatchIssue/sessionStatusWrite/ReenterChild: workflow/engine.go:438-472,
	// 532-572,727-760; leave: workflow/linger.go:70-107; applyObservation,
	// orphan,readmit: admit/admit.go:1155-1198,1234-1249,1321-1370;
	// Readmittable: record/record.go:2554-2556; moveIntoTree: workflow/adopt.go:255-276.
	"2d3d73331b16e133ba445a8d79097122fce38cec": {checkRole: "tester", started: startedInOrder, slot: &keptThroughReview, phases: phasesWithoutMergeWait},
	// Untagged a4afc224: dispatchIssue: workflow/engine.go:202-255,
	// applyObservation: admit/admit.go:726-770, readmittable :870-872,
	// recordChild: workflow/engine.go:384-393 and putNewRoot: admit/admit.go:548-593
	// are byte-identical to e9be5bb above. Read separately: sessionStatusWrite
	// :267-294, ReenterChild :427-462, enterChild :477-502; leave:
	// workflow/linger.go:45-124; Adopt: workflow/adopt.go:115-152;
	// orphan/readmit/applySummary: admit/admit.go:805-821,898-1002,605-720;
	// TreeLive: record/project.go:113-128 uses slots, unlike e9be5bb :979-991.
	"a4afc2242b0c126fe578487d9f277bc9fdf4b7cf": {slotLiveness: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// e54a89b1 and 9689e2c5 have the same dispatchIssue, applyObservation,
	// readmittable, recordChild and putNewRoot bodies as e9be5bb. Their own
	// workflow/engine.go sessionStatusWrite:265-292, ReenterChild:425-460,
	// enterChild:475-500; linger.go leave:45-124; admit/admit.go
	// orphan:805-821, readmit:898-1005, applySummary:605-720; record/project.go
	// TreeLive:113-128 were read at each commit. Adopt: workflow/adopt.go:115-166.
	"e54a89b1463084ef27492ced2b7266734d94b5df": {slotLiveness: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"9689e2c547a23abe6d5794ef46c7630a639e5db8": {slotLiveness: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// 99675809 and d44d3a69: dispatchIssue, sessionStatusWrite, ReenterChild,
	// recordChild, recordChildUnderLiveTree, admittedRoot (workflow/engine.go),
	// leave (linger.go), Adopt (adopt.go), applyObservation, readmit, orphan,
	// readmittable, putNewRoot, applySummary (admit/admit.go) and TreeLive
	// (record/project.go) are byte-identical to a4afc224 at each commit.
	"9967580954fccdda71ede037f543f3faf3c32b9f": {slotLiveness: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"d44d3a691f2d19782a20360e38b06b7a5ebdee1e": {slotLiveness: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// d9aee5bf, 39b51494, b0cc910f, d86f8de8: every function above but
	// applySummary is byte-identical to a4afc224 (engine.go dispatchIssue at
	// :190, ReenterChild :415; admit.go applyObservation :675, readmit :847;
	// project.go TreeLive :113). Their applySummary (:564) was not read.
	"d9aee5bf6fcf3cbfebe1addac95b285604203880": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"39b51494224f905493bf1c20e50be8b6f8fc024e": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"b0cc910f5489a58db3ccab7f644fa8572a6fc2d4": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"d86f8de845637d2edaecb730b45210274bacfd8f": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// 8109a38d: as d9aee5bf, except TreeLive (record/project.go:111-131),
	// read here: a slot, LiveRoots' line (:87-105, :144-161), a person wait,
	// never a lingering root; the same rule as a4afc224's :113-128.
	"8109a38d3250996bc4e883c37ddd5a76f421360d": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// 571f729b and cc5dd886: as 8109a38d, except ReenterChild
	// (workflow/engine.go:415-467), read here: the same TreeLive check and
	// next := child.Generation + 1 through enterChild; it adds claim suspends.
	"571f729be5e11f625281fa8a9e076f29adfb855c": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	"cc5dd886504705c6f6fc0d32b515187bd945fecd": {slotLiveness: true, snapshotUnread: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptUntilDone, phases: phasesWithMergeWait},
	// e614c109 (v13.17.0): recordChild, recordChildUnderLiveTree, admittedRoot
	// (workflow/engine.go:308-317,286-303,273-282), orphan and readmittable
	// (admit/admit.go:541-557,595-597) are byte-identical to a4afc224's. Read
	// here: dispatchIssue/sessionStatusWrite/ReenterChild/enterChild:
	// workflow/engine.go:136-186,197-223,327-362,367-383; leave:
	// workflow/linger.go:27-65; putNewRoot/applySummary/applyObservation/readmit:
	// admit/admit.go:334-376,386-464,470-509,617-690; TreeLive:
	// record/project.go:55-71, a slot or Waiting's line (:36-51), no person
	// wait. No LiveRoots, no LeaveUnslotted, no workflow/adopt.go. Its
	// applySummary was read: its boot listing records an unrecorded labelled
	// todo child as a root of its own at generation 1, with no line
	// (:392-401). That path is not modelled, so a snapshot catch-up under it
	// stays incomplete. Its readmit (:617-690) sets Tree to the issue's own key
	// and records no tree it left: record/record.go has no HandedOverFrom, which
	// every later read build's readmit writes (a4afc224 admit/admit.go:926,
	// v20.42.5 :1333, v22.14.1 :1341).
	"e614c109000b3bf0239611d341fa3a0d5175ced7": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, started: startedWithProductionCheck, slot: &keptToDone, phases: phasesWithProductionCheck},
	// 59214edf and 7d025708: dispatchIssue, sessionStatusWrite, recordChild,
	// recordChildUnderLiveTree, admittedRoot, enterChild (workflow/engine.go:
	// 160-210,221-247,332-341,310-327,297-306,413-429), putNewRoot,
	// applySummary, applyObservation, orphan, readmittable, readmit
	// (admit/admit.go:334-376,386-464,470-509,541-557,595-597,617-690) and
	// TreeLive (record/project.go:55-71) are byte-identical to e614c109's, its
	// applySummary note included. Read at each: ReenterChild (engine.go:356-408),
	// 571f729b's :415-467 but for an equal Resolution literal; leave
	// (workflow/linger.go:41-111 at 59214edf; :41-117 at 7d025708, which adds
	// the operator's branch, linger.go:123-133,140-145, and admit.go's
	// releaseUnslotted :885-909, whose LeaveUnslotted, linger.go:153-158,
	// lingers an unslotted root). Their readmit and record/record.go hold no
	// HandedOverFrom, as e614c109's.
	"59214edf47fc9d450657d7247736e856c4c2b0c5": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptToDone, phases: phasesWithoutPerson},
	"7d025708ed70fbd9727c8be898de46878a6e267a": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptToDone, phases: phasesWithoutPerson},
	// 3bab1a8a: as 7d025708 at the same workflow/engine.go and linger.go lines;
	// its admit/admit.go functions are 7d025708's three lines down (putNewRoot
	// :337-379, applySummary :389-467 with the note's branch at :395-404,
	// applyObservation :473-512, orphan :544-560, readmittable :598-600,
	// readmit :620-693, releaseUnslotted :888-912). 356d642d and 8298fc71 have
	// that admit/admit.go (one blob) and project.go, and 3bab1a8a's
	// workflow/engine.go functions at dispatchIssue :166-216,
	// sessionStatusWrite :227-253, recordChild :338-347,
	// recordChildUnderLiveTree :316-333, admittedRoot :303-312, ReenterChild
	// :362-414, enterChild :419-435. leave (workflow/linger.go:44-120) is
	// 7d025708's; 8298fc71's drops IssueSuspend's Release, and a4afc224's
	// :45-124 only adds untellUnresumedChanges before it. Their readmit (:620-693)
	// and record/record.go hold no HandedOverFrom, as e614c109's.
	"3bab1a8a7381af585e5a0a54f2fbe0a9851d564e": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, checkRole: "implementer", started: startedWithMergeWait, slot: &keptToDone, phases: phasesWithoutPerson},
	"356d642dfea1e65c556633e8d7ce95d927739820": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, checkRole: "implementer", started: startedWithMergeWait, phases: phasesWithoutPerson},
	"8298fc7103233dade49e90a1a2ecc1ac920be64f": {slotLiveness: true, snapshotUnread: true, noFormerTree: true, checkRole: "implementer", started: startedWithMergeWait, phases: phasesWithoutPerson},
	// 0101acdf: phase/phase.go:16-48; workflow/engine.go arrive:3161-3215,
	// dispatchIssue:423-579, ReenterChild:940-975; workflow/linger.go:95-269;
	// workflow/retro.go:124-173; admit/admit.go applySummary:1333-1351 (stale/held
	// deferral is unmodelled, so snapshotUnread stays true), applyObservation:1536-1582,
	// orphan:1658-1674, readmit:1767-2004; record/project.go TreeLive:1954-1966;
	// workflow/adopt.go Adopt:265-283, moveIntoTree:310-341; config/stage3.go:364-379.
	"0101acdfdd582af9e4ff787b145b7335effe893a": {snapshotUnread: true, lifecycleLiveness: true, checkRole: "tester", checkRoleConfigurable: true, postCloseRetro: true,
		started: candidateWorkingPhases, opens: candidateWorkingPhases, slot: &candidateEarlySlots, phases: candidatePhases},
	// 9d1aabcf: phase/phase.go:16-59; workflow/engine.go arrive:3823-3927 (its task/issuePhase
	// branch at :3920-3925) and next_change.go StartNextChange:64-141;
	// dispatchIssue:487-671, ReenterChild:1114-1145; workflow/linger.go:107-322;
	// workflow/retro.go:124-176; admit/admit.go applySummary:1507-1525,
	// applyObservation:1710-1756, orphan:1832-1848, readmit:1941-2192;
	// record/project.go TreeLive:2126-2138; record/record.go TreeRun/GenerationOf:455-481;
	// workflow/line.go issuePhaseOfTasks:267-311; workflow/adopt.go:272-290,317-353;
	// config/stage3.go:370-385.
	"9d1aabcf25c5a5a043e67941ccbccdbbfd6d53fb": {snapshotUnread: true, lifecycleLiveness: true, treeRunNumbers: true, taskPhases: true, nextChanges: true,
		checkRole: "tester", checkRoleConfigurable: true, postCloseRetro: true,
		started: candidateStepStarts, opens: candidateStepOpens, slot: &candidateStepSlots, phases: candidateStepPhases},
	// 4803fa09: phase/phase.go:16-59; workflow/engine.go arrive:3934-4060 (its task/issuePhase
	// branch at :4053-4058) and next_change.go StartNextChange:70-150;
	// dispatchIssue:487-671, ReenterChild:1114-1145; workflow/linger.go:107-325;
	// workflow/retro.go:152-201,231-270; admit/admit.go applySummary:1527-1545,
	// applyObservation:1730-1776, orphan:1852-1868, readmit:1961-2221;
	// record/project.go TreeLive:2125-2137; record/record.go TreeRun/GenerationOf:460-486;
	// workflow/adopt.go:272-290,317-353; config/stage3.go:370-385.
	"4803fa099a4d9cf439f8814daa4d8f76bdf4ff65": {snapshotUnread: true, lifecycleLiveness: true, treeRunNumbers: true, taskPhases: true, nextChanges: true,
		checkRole: "tester", checkRoleConfigurable: true, postCloseRetro: true,
		started: candidateStepStarts, opens: candidateStepOpens, slot: &candidateBoundSlots, phases: candidateStepPhases},
	// fca92741: phase/phase.go:16-59; workflow/engine.go arrive:4150-4276 (its task/issuePhase
	// branch at :4269-4274) and next_change.go StartNextChange:70-146;
	// dispatchIssue:502-687, ReenterChild:1159-1197; workflow/linger.go:115-347;
	// workflow/retro.go:166-215,245-284; admit/admit.go applySummary:1624-1642,
	// applyObservation:1829-1875, orphan:1951-1967, readmit:2060-2329;
	// record/project.go TreeLive:2075-2087; record/record.go TreeRun/GenerationOf:484-490,556-561;
	// workflow/adopt.go:272-290,317-353; config/stage3.go:370-385.
	"fca92741bccbcdcfc2028e90bc0b89a4b1fe72bf": {snapshotUnread: true, lifecycleLiveness: true, markedNextChange: true, treeRunNumbers: true, taskPhases: true, nextChanges: true,
		checkRole: "tester", checkRoleConfigurable: true, severalChecks: true, postCloseRetro: true,
		started: candidateStepStarts, opens: candidateStepOpens, slot: &candidateBoundSlots, phases: candidateStepPhases},
}

type historicalEvent struct {
	key string
	seq int64
}

type nativeRunNumber struct {
	generation uint64
	at         time.Time
	error      bool
}

// moveRef names one membership move of an issue by its instant: an issue's entries cover
// separate times, and moves of one instant are one move.
type moveRef struct {
	issue string
	at    int64
}

// leaveRef names one carried leave of an issue by its instant.
type leaveRef struct {
	issue string
	at    int64
}

// nativeActivity is retained evidence at its native time, or standing at the reach.
// A linger's close-down lines and carried reach snapshots refute a Dispatch-only exit,
// but not a linger proved by its close. A done exit can cause its own production check.
// A carried phase has its own lingerExcluded test.
type nativeActivity struct {
	at            time.Time
	refutesLinger bool
	checkCaused   bool
	retroCaused   bool
	turnLike      bool
}

// observedCheckRole is one retained line that bears on a production check's role for an issue:
// an opening or look with its role, merge and the generation it was opened on; a close with its
// merge; a line that starts a new run of the issue; and the opening or end of a retro, which
// runs under the same claim as a check of the implementer (workflow/retro.go retroHoldsRole,
// whose agent is phase.RoleFor(phase.Retro)).
type observedCheckRole struct {
	at         time.Time
	role       Role
	merge      string
	generation uint64
	closed     bool
	newRun     bool
	retroOpen  bool
	retroEnd   bool
	retroRun   uint64
	retroAgent string
}

// reentryHistory holds look-ahead evidence without another copy of the events.
// next fences a Dispatch-only exit at the next status/observation transition.
// Native activity is indexed once, including the carried facts outside log.jsonl;
// carriedPhases keeps the carried physical phases' own times apart (lingerExcluded).
// uncertain prevents counting through a transition whose prerequisites are absent.
// edges says, of each counted or native membership move, whether the history from
// the number before it to the move is continuous (generationMoved, recountMoves).
// scoped is each issue the history carry's scope names that has saved Dispatch events: the
// carry is read for those alone (readHistoryLine), and every other issue reads as without it.
// settled, unsettled and unappliedLeave pair each scoped carried leave with the Dispatch exit of
// its own status (pairCarriedLeaves).
type reentryHistory struct {
	spans          []ReleaseSpan
	parts          []window.Part
	end            time.Time
	start          time.Time
	previous       map[string]DispatchEvent
	next           map[historicalEvent]time.Time
	setBack        map[historicalEvent]bool
	activity       map[string][]nativeActivity
	carriedPhases  map[string][]time.Time
	leaves         map[string][]LeftWorkflow
	closed         map[string]bool
	uncertain      map[string][]time.Time
	numbers        map[entryRef]nativeRunNumber
	edges          map[moveRef]bool
	scoped         map[string]bool
	settled        map[historicalEvent]bool
	unsettled      map[historicalEvent]string
	unappliedLeave map[leaveRef]bool
	// agreed is each reading two or more candidate builds decided by agreeing on its answer (agree).
	agreed map[agreedReading]bool
	// processes is each daemon process of the window's log by its own boundary lines
	// (readProcesses); native is each instant a native line, logged or carried, falls at;
	// started is each completed `legion daemon started` instant (from the window's log and the
	// release record's boots); and partStarted is each window part's matched boot's `started`
	// instant (inForceCheckpoints).
	processes   []process
	native      map[time.Time]bool
	started     map[time.Time]bool
	partStarted []time.Time
	// stopped is, for each native line inside a stopped span of the record that a reading asked a
	// rule at, who may have written it (stoppedBuildsAt): "old", "new" or "running" for one
	// process, "several" for more, "none" where no build can be read. stoppedAnswered is each such
	// instant where a reading answered its question, kept or discarded; stoppedUnread each one
	// where the window keeps an unreadable input carrying a reading's reason there; and
	// stoppedReadings each start or role reading left unread there, until the window's inputs settle.
	stopped         map[time.Time]string
	stoppedAnswered map[time.Time]bool
	stoppedUnread   map[time.Time]bool
	stoppedReadings []stoppedReading
	checkRoles      map[string][]observedCheckRole
	ownWrites       map[string][]NativeRunObservation
}

// stoppedReading is a reading of a run's start, or of whether a line or open turn is the production
// check's (role), left unread at a native line inside a stopped span: its instant, its reason and
// which reading it was.
type stoppedReading struct {
	at     time.Time
	reason string
	role   bool
}

func newReentryHistory(m RawManifest, parts []window.Part, events map[string][]readEvent, lines, carried []LogLine, slots []carriedSlot, phases []PhaseChanged, carry historyCarry, spans []ReleaseSpan, releaseBoots []time.Time) *reentryHistory {
	h := &reentryHistory{spans: spans, parts: parts, end: m.To.Add(time.Duration(m.After)), start: m.From.Add(-time.Duration(m.Before)),
		previous: make(map[string]DispatchEvent),
		next:     make(map[historicalEvent]time.Time), setBack: make(map[historicalEvent]bool),
		activity: make(map[string][]nativeActivity), carriedPhases: make(map[string][]time.Time),
		leaves: make(map[string][]LeftWorkflow), closed: make(map[string]bool), uncertain: make(map[string][]time.Time),
		numbers: make(map[entryRef]nativeRunNumber), edges: make(map[moveRef]bool), scoped: make(map[string]bool),
		settled: make(map[historicalEvent]bool), unsettled: make(map[historicalEvent]string), unappliedLeave: make(map[leaveRef]bool),
		agreed: make(map[agreedReading]bool), processes: readProcesses(lines), native: make(map[time.Time]bool),
		started: make(map[time.Time]bool), partStarted: make([]time.Time, len(parts)),
		stopped: make(map[time.Time]string), stoppedAnswered: make(map[time.Time]bool), stoppedUnread: make(map[time.Time]bool),
		checkRoles: make(map[string][]observedCheckRole), ownWrites: make(map[string][]NativeRunObservation)}
	for _, at := range releaseBoots {
		if !at.IsZero() {
			h.started[at.UTC()] = true
		}
	}
	for _, line := range lines {
		if _, ready := line.(DaemonStarted); ready {
			h.started[line.Head().Time.UTC()] = true
		}
	}
	partBoots := resolvedPartBoots(m, lines)
	for i, part := range parts {
		if idx := slices.IndexFunc(partBoots, func(b partBoot) bool { return b.at.Equal(part.From) }); idx >= 0 {
			h.partStarted[i] = partBoots[idx].ready
		}
	}
	for _, group := range [][]LogLine{lines, carried, carry.lines} {
		for _, line := range group {
			h.native[line.Head().Time] = true
		}
	}
	for _, slot := range slots {
		h.native[slot.at] = true
	}
	for _, phase := range phases {
		h.native[phase.Time] = true
	}
	for key := range carry.scoped {
		if len(events[key]) > 0 {
			h.scoped[key] = true
		}
	}
	for key, reads := range events {
		// The source's sequence fence orders an issue's observations, including
		// writes sharing a timestamp. File order and global IDs are not that fence.
		bySequence := func(a, b readEvent) int { return cmp.Compare(a.event.Seq, b.event.Seq) }
		if !slices.IsSortedFunc(reads, bySequence) {
			slices.SortStableFunc(reads, bySequence)
		}
		lastSnapshot := -1
		for i := range reads {
			h.prepareCatchUp(&reads[i])
			if reads[i].snapshot {
				if lastSnapshot >= 0 && reads[lastSnapshot].applyAt.Equal(reads[i].applyAt) {
					reads[lastSnapshot].ignored = true
				}
				lastSnapshot = i
			}
		}
		var previous *DispatchEvent
		var pending *DispatchEvent
		var kept string
		// An exit is fenced by the first later event that changes the status (a todo among
		// them): a same-status edit in between is no transition (dispatchIssue's keepStatus).
		var exits []int64
		var exitStatus string
		for i := range reads {
			ev := &reads[i].event
			if ev.Issue == nil || reads[i].ignored {
				continue
			}
			if len(exits) > 0 && ev.Issue.Status != exitStatus {
				for _, seq := range exits {
					h.next[historicalEvent{key, seq}] = reads[i].at()
				}
				exits = exits[:0]
			}
			if ev.At.Before(h.start) && OutOfWorkflow(ev.Issue.Status) {
				exits, exitStatus = append(exits, ev.Seq), ev.Issue.Status
			}
			if pending != nil && ev.Issue.Status != pending.Issue.Status {
				if daemonWrote(ev.Actor, key) && ev.Issue.Status == kept {
					h.setBack[historicalEvent{key, pending.Seq}] = true
					h.setBack[historicalEvent{key, ev.Seq}] = true
				}
				pending = nil
			}
			if previous != nil && ev.Actor.Kind == "session" && !daemonWrote(ev.Actor, key) && ev.Issue.Status != previous.Issue.Status {
				pending, kept = ev, previous.Issue.Status
			}
			previous = ev
		}
	}
	everyIssue := func(string) bool { return true }
	recordCheckRole := func(line LogLine, of func(string) bool) {
		key := nativeSubject(line)
		if key == "" || !of(key) {
			return
		}
		seen := observedCheckRole{at: line.Head().Time}
		switch l := line.(type) {
		case NativeRunObservation:
			if l.Write != "" && l.Seq > 0 && l.WriteSeq > 0 {
				h.ownWrites[key] = append(h.ownWrites[key], l)
				return
			}
			switch l.Msg {
			case "workflow: production check opened", "workflow: production check look started":
				seen.role, seen.merge, seen.generation = l.Role, l.MergeCommit, l.CheckGeneration
			case "workflow: the next change of an issue starts":
				seen.newRun = true
			// A retro after the close, or beside the merge, runs under the implementer's
			// claim (workflow/retro.go retroAgentRole, phase.RoleFor(phase.Retro)), which
			// the check's close then leaves alone (retroHoldsRole).
			case "workflow: the retro after the close opened", "workflow: the retro beside the merge opened":
				seen.retroOpen = true
				seen.retroRun, seen.retroAgent = l.Run, l.Agent
			case "workflow: the retro after the close reported", "workflow: the retro beside the merge reported",
				"workflow: the retro after the close ended at its bound with no report",
				"workflow: the retro beside the merge ended at its bound with no report",
				"workflow: a todo ended the open retro after the close",
				"workflow: the issue's new run ended the open retro of the run before it",
				"workflow: the merger's return ended the open retro beside the merge":
				seen.retroEnd = true
				seen.retroRun, seen.retroAgent = l.Run, l.Agent
			default:
				return
			}
		case CheckClosed:
			seen.closed, seen.merge = true, l.MergeCommit
		case PhaseChanged:
			if l.From != PhaseAdmitted {
				return
			}
			seen.newRun = true
		case RootJoined:
			seen.newRun = true
		default:
			return
		}
		h.checkRoles[key] = append(h.checkRoles[key], seen)
	}
	for _, line := range lines {
		recordCheckRole(line, everyIssue)
	}
	for _, line := range carried {
		recordCheckRole(line, everyIssue)
	}
	for _, line := range carry.lines {
		recordCheckRole(line, func(key string) bool { return h.scoped[key] })
	}
	for key, reads := range events {
		var previous string
		for _, read := range reads {
			ev := read.event
			if read.ignored || ev.Issue == nil {
				continue
			}
			if ev.Issue.Status == "todo" && OutOfWorkflow(previous) && !daemonWrote(ev.Actor, key) {
				h.checkRoles[key] = append(h.checkRoles[key], observedCheckRole{at: read.at(), newRun: true})
			}
			previous = ev.Issue.Status
		}
	}
	for key := range h.checkRoles {
		slices.SortStableFunc(h.checkRoles[key], func(a, b observedCheckRole) int { return a.at.Compare(b.at) })
	}
	observe := func(line LogLine, of func(string) bool) {
		if observation, ok := line.(NativeRunObservation); ok && observation.Write != "" &&
			observation.Seq > 0 && observation.WriteSeq > 0 {
			return // Matching a status echo starts no work, even after a leave.
		}
		if leave, ok := line.(LeftWorkflow); ok {
			if of(leave.Issue) {
				h.leaves[leave.Issue] = append(h.leaves[leave.Issue], leave)
			}
			return
		}
		if key := nativeSubject(line); key != "" && of(key) {
			check := h.checkCaused(key, line)
			retro := h.retroAfterCloseCaused(line)
			h.activity[key] = append(h.activity[key], nativeActivity{at: line.Head().Time,
				refutesLinger: !check && !retro && !lingerCaused(line), checkCaused: check, retroCaused: retro,
				turnLike: isTurnLikeLine(line)})
		}
		if pass, ok := line.(PassMovedSlots); ok {
			for _, grant := range pass.Given {
				if of(grant.Issue) {
					h.activity[grant.Issue] = append(h.activity[grant.Issue], nativeActivity{at: pass.Time, refutesLinger: true})
				}
			}
		}
	}
	for _, line := range lines {
		observe(line, everyIssue)
	}
	for _, line := range carried {
		observe(line, everyIssue)
	}
	// A carried history line is retained native activity of its scoped subjects at its own time,
	// and a carried leave is a native leave of the run it ends (pairCarriedLeaves).
	for _, line := range carry.lines {
		observe(line, func(key string) bool { return h.scoped[key] })
	}
	// A carried slot grant with no later pre-reach release, and a carried physical phase, stand
	// at the reach: each is retained native activity of its issue there, as well as at its own
	// moment, so a Dispatch exit before the reach that no transition fences is contrary to it.
	for _, slot := range slots {
		h.activity[slot.issue] = append(h.activity[slot.issue], nativeActivity{at: slot.at, refutesLinger: true}, nativeActivity{at: h.start})
	}
	for _, phase := range phases {
		h.activity[phase.Issue] = append(h.activity[phase.Issue], nativeActivity{at: phase.Time, refutesLinger: true}, nativeActivity{at: h.start})
		h.carriedPhases[phase.Issue] = append(h.carriedPhases[phase.Issue], phase.Time)
	}
	for key := range h.activity {
		slices.SortFunc(h.activity[key], func(a, b nativeActivity) int { return a.at.Compare(b.at) })
	}
	h.pairCarriedLeaves(events)
	return h
}

// pairCarriedLeaves matches each carried leave of a scoped issue to the Dispatch exit of its own
// status in its run. A run's span runs from the in-workflow observation after the previous exit
// (from the first saved observation, for the first run) to the next in-workflow observation after
// its exit; exits with no in-workflow observation between them share one span. The daemon writes
// a leave for every out-of-workflow status that differs from the record's, the issue already out
// or not: dispatchIssue returns early only for an equal status and calls leave otherwise, and
// leave logs before any other step (v19.49.1 workflow/engine.go:247,256,262-269, linger.go:51-52;
// v20.42.5 engine.go:411,419-421,426-433, linger.go:65-66; v22.14.1 engine.go:433,442,448-455,
// linger.go:70-71; v22.16.2 engine.go:438,447,453-460, linger.go:70-71; HEAD engine.go:637,646,
// 660-672, linger.go:107-108). So each exit has at most one leave of its status inside its fence,
// from the observation before it to the next status/observation transition, on either side of the
// exit, since a daemon-authored exit can commit before the Dispatch write shows. The first exit's
// leave ends the run at its own time (readHistoryLine), whatever release, actor or claim the
// Dispatch exit alone would need; a later exit's leave is that exit's re-leave of an issue already
// out, and changes nothing. Two carried leaves inside one exit's fence, a leave of another status,
// and a leave inside the span that matches no exit make that run's end incomplete: none of the
// span's exits or carried leaves is a settled leave, and no order is chosen between them. A
// carried leave in no span, of a run no Dispatch exit before the reach ends (an operator's leave
// writes no status), is the native leave.
func (h *reentryHistory) pairCarriedLeaves(events map[string][]readEvent) {
	type exit struct {
		ref             historicalEvent
		at, from, until time.Time
		status          string
	}
	type span struct {
		lo, hi time.Time
		exits  []exit
	}
	for key := range h.scoped {
		var spans []span
		var previous *DispatchEvent
		var lo time.Time
		open := -1
		for i := range events[key] {
			ev := &events[key][i].event
			if ev.Issue == nil || events[key][i].ignored {
				continue
			}
			if previous == nil {
				lo = ev.At
			}
			ref := historicalEvent{key, ev.Seq}
			switch {
			case previous != nil && ev.Issue.Status != previous.Issue.Status && OutOfWorkflow(ev.Issue.Status) &&
				ev.At.Before(h.start) && !h.setBack[ref]:
				until := h.next[ref]
				if until.IsZero() {
					until = h.end
				}
				if open < 0 {
					spans, open = append(spans, span{lo: lo}), len(spans)
				}
				spans[open].exits = append(spans[open].exits, exit{ref: ref, at: ev.At, from: previous.At, until: until, status: ev.Issue.Status})
			case open >= 0 && !OutOfWorkflow(ev.Issue.Status):
				spans[open].hi, lo, open = ev.At, ev.At, -1
			}
			previous = ev
		}
		for _, run := range spans {
			var leaves []LeftWorkflow
			for _, leave := range h.leaves[key] {
				if leave.Time.Before(h.start) && !leave.Time.Before(run.lo) && (run.hi.IsZero() || leave.Time.Before(run.hi)) {
					leaves = append(leaves, leave)
				}
			}
			if len(leaves) == 0 {
				continue
			}
			// own is the exit each leave is the leave of: -1 where none or more than one matches.
			own := make([]int, len(leaves))
			taken := make([]int, len(run.exits))
			matched := true
			for i, leave := range leaves {
				own[i] = -1
				for j, e := range run.exits {
					if leave.Status != e.status || leave.Time.Before(e.from) || leave.Time.After(e.until) {
						continue
					}
					if own[i] >= 0 {
						own[i] = -1
						break
					}
					own[i] = j
				}
				if own[i] < 0 {
					matched = false
					continue
				}
				if taken[own[i]]++; taken[own[i]] > 1 {
					matched = false
				}
			}
			if matched {
				for i, leave := range leaves {
					h.settled[run.exits[own[i]].ref] = true
					if own[i] > 0 {
						h.unappliedLeave[leaveRef{key, leave.Time.UnixNano()}] = true
					}
				}
				continue
			}
			held := make([]string, len(leaves))
			for i, leave := range leaves {
				held[i] = fmt.Sprintf("carried leave at %s (%s)", leave.Time.Format(time.RFC3339Nano), leave.Status)
				h.unappliedLeave[leaveRef{key, leave.Time.UnixNano()}] = true
			}
			for _, e := range run.exits {
				h.unsettled[e.ref] = fmt.Sprintf("%s and Dispatch exit at %s (%s) cannot be matched to one run transition",
					strings.Join(held, ", "), e.at.Format(time.RFC3339Nano), e.status)
			}
		}
	}
}

func (h *reentryHistory) spanAt(at time.Time) int {
	i := sort.Search(len(h.spans), func(i int) bool { return h.spans[i].To.After(at) })
	if i < len(h.spans) && !at.Before(h.spans[i].From) {
		return i
	}
	return -1
}

func (h *reentryHistory) recordedBuildsAt(at time.Time) ([]ReleaseBuild, string) {
	i := h.spanAt(at)
	if i < 0 || h.spans[i].Daemon != "running" || len(h.spans[i].Builds) == 0 {
		return nil, "missing release in force at " + at.Format(time.RFC3339Nano)
	}
	builds := h.spans[i].Builds
	for _, build := range builds {
		if _, read := historicalReleases[build.Commit]; !read {
			return nil, "unread candidate build " + build.Commit + "; release in force cannot be decided"
		}
	}
	return builds, ""
}

// process is one daemon process of the window's log by its own boundary lines: its first line (a
// ProcessStart or the prompts BootStage, the boundary resolveParts reads; zero for the process the
// log opens with), and its `legion daemon started`, `legion daemon stopping` and `legion daemon
// stopped` lines, each zero where the log holds none.
type process struct {
	first, started, stopping, stopped time.Time
}

// readProcesses reads each daemon process of lines in time order, by the boundary readBoot keeps. A
// started line is the newest process's. A stop line names no process any more than another line
// does, so it is credited only where exactly one process can have written it: one whose first line
// is at or before it, that has not stopped before it, and that has no line of that kind yet.
// Where several can, it is credited to none of them, and each stays a possible writer of later
// lines (stoppedBuildsAt).
func readProcesses(lines []LogLine) []process {
	ordered := slices.Clone(lines)
	slices.SortStableFunc(ordered, func(a, b LogLine) int { return a.Head().Time.Compare(b.Head().Time) })
	reader := traceBuilder{t: &traceResult{}}
	var out []process
	for _, line := range ordered {
		reader.readBoot(line)
		for len(out) < len(reader.t.boots) {
			out = append(out, process{first: reader.t.boots[len(out)].At})
		}
		if len(out) == 0 {
			continue
		}
		at := line.Head().Time
		switch l := line.(type) {
		case DaemonStarted:
			if p := &out[len(out)-1]; p.started.IsZero() {
				p.started = at
			}
		case ProcessStop:
			mark := func(p *process) *time.Time {
				if l.Msg == "legion daemon stopped" {
					return &p.stopped
				}
				return &p.stopping
			}
			var only *time.Time
			candidates := 0
			for i := range out {
				p := &out[i]
				if p.first.After(at) || !p.stopped.IsZero() && p.stopped.Before(at) || !mark(p).IsZero() {
					continue
				}
				candidates, only = candidates+1, mark(p)
			}
			if candidates == 1 {
				*only = at
			}
		}
	}
	return out
}

// nativeAt says whether a native line, logged or carried, falls at at: only such an instant inside
// a stopped span of the record is read by the processes that may have written it (stoppedBuildsAt).
// A Dispatch event's instant never is.
func (h *reentryHistory) nativeAt(at time.Time) bool {
	return h.native[at]
}

// stoppedBuildsAt is the builds of every daemon process that may have written the native line at at,
// inside a stopped span of the record, and why none can be read, "" where they can. A process may
// have written it where its first line is at or before at and its own `stopped` line, if any, is
// not before at: a process with no `stopped` line may run on after its pod is gone, and a line
// inside a new process's startup interval is not that process's for that reason alone. Each one's
// builds are the record's for the running span it ran in: an old process, whose `stopping` line is
// at or before at, the one before that line, unless its started line names it; any other the one
// that holds its started line, which for a new process, whose started line comes after at, is the
// one that line opens. A span's candidate builds are all the process's. Each build's name says which
// process it is, so a disagreement names the instant, the writers and the builds. A carried line
// before the reach has no process boundaries in the window's log, so it stays unread. It records who
// may have written the line (stopped), "none" where no build can be read; the reading that keeps
// the line unread marks it so (unreadStopped).
func (h *reentryHistory) stoppedBuildsAt(at time.Time) ([]buildInForce, string) {
	stamp := at.Format(time.RFC3339Nano)
	unread := func(reason string) ([]buildInForce, string) {
		h.stopped[at] = "none"
		return nil, reason
	}
	if at.Before(h.start) {
		return unread("the carried line at " + stamp + " inside a stopped span has no process boundaries in the window's log")
	}
	var builds []buildInForce
	var kinds []string
	for _, p := range h.processes {
		if p.first.After(at) || !p.stopped.IsZero() && p.stopped.Before(at) {
			continue
		}
		kind, ranIn := "running", p.started
		switch {
		case !p.stopping.IsZero() && !p.stopping.After(at):
			kind = "old"
			if ranIn.IsZero() {
				ranIn = p.stopping.Add(-time.Nanosecond)
			}
		case p.started.After(at):
			kind = "new"
		}
		writer := "the process the log opens with"
		if !p.first.IsZero() {
			writer = "the process that began at " + p.first.Format(time.RFC3339Nano)
		}
		i := -1
		if !ranIn.IsZero() {
			i = h.spanAt(ranIn)
		}
		if i < 0 || h.spans[i].Daemon != "running" || len(h.spans[i].Builds) == 0 {
			return unread("no recorded build of " + writer + ", which may have written the line at " + stamp)
		}
		for _, build := range h.spans[i].Builds {
			if _, read := historicalReleases[build.Commit]; !read {
				return unread("unread build " + build.Commit + " of " + writer + ", which may have written the line at " + stamp)
			}
			builds = append(builds, buildInForce{name: build.Commit + " (" + kind + ", " + writer + ")", commit: build.Commit,
				rule: historicalReleases[build.Commit]})
		}
		kinds = append(kinds, kind)
	}
	switch len(kinds) {
	case 0:
		return unread("no daemon process of the window's log may have written the line at " + stamp)
	case 1:
		h.stopped[at] = kinds[0]
	default:
		h.stopped[at] = "several"
	}
	return builds, ""
}

// stoppedAt says whether a reading asked a rule at a native line inside a stopped span at at.
func (h *reentryHistory) stoppedAt(at time.Time) bool {
	_, asked := h.stopped[at]
	return asked
}

// answerStopped records a native line inside a stopped span at which a reading answered its question,
// whether or not the window keeps that reading.
func (h *reentryHistory) answerStopped(at time.Time) {
	if h.stoppedAt(at) {
		h.stoppedAnswered[at] = true
	}
}

// unreadStopped records a native line inside a stopped span where the window keeps an unreadable
// input carrying a reading's reason there.
func (h *reentryHistory) unreadStopped(at time.Time) {
	if h.stoppedAt(at) {
		h.stoppedUnread[at] = true
	}
}

// leaveStopped keeps a start or role reading left unread at a native line inside a stopped span
// until the window's inputs settle: the instant counts as unread only where a kept input carries
// the reason (traceBuilder.unreadStoppedReadings, keepStartUnread, keepRoleUnread).
func (h *reentryHistory) leaveStopped(at time.Time, reason string, role bool) {
	if h.stoppedAt(at) {
		h.stoppedReadings = append(h.stoppedReadings, stoppedReading{at: at, reason: reason, role: role})
	}
}

// keepStartUnread marks unread each native line inside a stopped span whose run-start reading was
// left unread for reason, where a kept workflow-start input rests on it (traceBuilder.segments).
func (h *reentryHistory) keepStartUnread(reason string) {
	for _, read := range h.stoppedReadings {
		if !read.role && read.reason == reason {
			h.unreadStopped(read.at)
		}
	}
}

// keepRoleUnread marks unread a native line inside a stopped span where whether it was the
// production check's was left unread (checkCausedAt), where an exit's contrary-native-activity input
// rests on that reading, and returns its reason, "" where none was left unread there.
func (h *reentryHistory) keepRoleUnread(at time.Time) string {
	i := slices.IndexFunc(h.stoppedReadings, func(r stoppedReading) bool { return r.role && r.at.Equal(at) })
	if i < 0 {
		return ""
	}
	h.unreadStopped(at)
	return h.stoppedReadings[i].reason
}

// stoppedLines counts the instants of native lines inside the record's stopped spans that readings
// asked a rule at (window.StoppedSpanLines): unread where the window keeps an unreadable input
// carrying a reading's reason there; else in its writers' bucket where a reading answered there,
// kept or discarded; else nowhere.
func (h *reentryHistory) stoppedLines() window.StoppedSpanLines {
	var counts window.StoppedSpanLines
	for at, kind := range h.stopped {
		switch {
		case h.stoppedUnread[at]:
			counts.Unread++
		case !h.stoppedAnswered[at]:
		case kind == "old":
			counts.Old++
		case kind == "new":
			counts.New++
		case kind == "running":
			counts.Running++
		case kind == "several":
			counts.Several++
		}
	}
	return counts
}

// prepareCatchUp changes application time, not saved Dispatch history. The
// applySummary paths at a4/e54/968 admit/admit.go:605-720, v19:626-747,
// v20.42.5:1011-1132 and v22.16.2:1035-1148 act on one boot observation.
// Event replay instead uses dispatchIssue/applyObservation, cited in the table.
func (h *reentryHistory) prepareCatchUp(read *readEvent) {
	if read.event.Issue == nil || !read.event.At.Before(h.start) {
		return
	}
	i := h.spanAt(read.event.At)
	if i < 0 || h.spans[i].Daemon != "stopped" {
		return
	}
	read.historical = true
	stopped := h.spans[i]
	j := i + 1
	for j < len(h.spans) && h.spans[j].Daemon == "stopped" && h.spans[j].From.Equal(h.spans[j-1].To) {
		j++
	}
	if stopped.CatchUp == "unknown" || j >= len(h.spans) || h.spans[j].Daemon != "running" ||
		!h.spans[j].From.Equal(h.spans[j-1].To) {
		read.ignored = true
		read.incomplete = "missing recorded catch-up path or restart after the stopped daemon"
		return
	}
	read.applyAt = h.spans[j].From
	read.snapshot = stopped.CatchUp == "snapshot"
	if read.snapshot {
		for _, build := range h.spans[j].Builds {
			if rule, held := historicalReleases[build.Commit]; !held || rule.snapshotUnread {
				read.ignored = true
				read.incomplete = "unread boot-listing catch-up path of build " + build.Commit
				return
			}
		}
	}
}

func buildNames(builds []ReleaseBuild) string {
	names := make([]string, len(builds))
	for i, build := range builds {
		names[i] = build.Commit
	}
	return strings.Join(names, ", ")
}

func (b *traceBuilder) unreadReentry(iss *issueTrace, at time.Time, reason string) {
	b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{Kind: "reentry-history", Subject: iss.key,
		Reason: reason, Detail: "transition at " + at.Format(time.RFC3339Nano)})
	b.history.uncertain[iss.key] = append(b.history.uncertain[iss.key], at)
}

// exitRun applies a leave of iss before the reach, at at with status, as the leave of the run it
// ends (left), and closes the history of a root its leave ends; the caller names the leave's
// source on the leave it returns.
func (b *traceBuilder) exitRun(iss *issueTrace, at time.Time, status string) *window.Leave {
	b.left(iss, at, status)
	if entry := iss.entry(); entry != nil && entry.TreeAt(at) == iss.key {
		b.history.closed[iss.key] = true
	}
	return &iss.leaves[len(iss.leaves)-1]
}

// beforeReach applies dispatchIssue, then applyObservation, in each event's own
// transaction. The release-specific sites for all branches are cited above.
// It returns false only for a first observation, whose original entry reader is
// also used inside the reach. Native lines remain authoritative inside it.
func (b *traceBuilder) beforeReach(iss *issueTrace, ev DispatchEvent, read readEvent) bool {
	if b.history == nil || iss.project != b.t.project {
		return false
	}
	if read.ignored {
		if read.incomplete != "" {
			b.unreadObservation(iss, ev, read.incomplete)
		}
		return true
	}
	prev, seen := b.history.previous[iss.key]
	if !read.historical && !ev.At.Before(b.t.start) {
		b.history.previous[iss.key] = ev
		return false
	}
	if b.history.setBack[historicalEvent{iss.key, ev.Seq}] {
		// sessionStatusWrite records the observation with the status kept (keepStatus), and its
		// daemon echo writes that status back; Dispatch shows each write, so each is the baseline
		// the next event's status is compared with.
		b.history.previous[iss.key] = ev
		return true
	}
	defer func() { b.history.previous[iss.key] = ev }()
	if !seen {
		if ev.Issue.Status == "todo" {
			if ev.Issue.LabelsMissing {
				b.unreadReentry(iss, ev.At, "missing label at the observation")
			}
		}
		return false
	}
	changed := prev.Issue.Status != ev.Issue.Status
	if !changed && ev.Issue.Status != "todo" {
		return true
	}
	if changed && OutOfWorkflow(ev.Issue.Status) {
		// A carried leave of this exit's own status decides it (pairCarriedLeaves): the first exit's
		// applies it at the leave's own time, a later exit's is a re-leave that changes nothing, and
		// leaves that cannot be the exits' transitions leave the run's end open.
		if reason := b.history.unsettled[historicalEvent{iss.key, ev.Seq}]; reason != "" {
			b.unreadReentry(iss, ev.At, reason)
			return true
		}
		if b.history.settled[historicalEvent{iss.key, ev.Seq}] {
			return true
		}
	}
	builds, reason := b.history.recordedBuildsAt(ev.At)
	if reason != "" {
		b.unreadObservation(iss, ev, reason)
		return true
	}
	// Under a read build no release opens or ends a run on these, whatever their actor: a move
	// to an active status other than todo (dispatchIssue at each release reacts only to an exit
	// or a todo), and a todo on a root that neither lingers nor stands done (Readmittable at each
	// release, whose complement releaseHeldRoot reads at v20.42.5 workflow/engine.go:441-442; v19
	// records the todo only), as rootRunsOn shows it.
	if activeStatus(ev.Issue.Status) || ev.Issue.Status == "todo" && b.rootRunsOn(iss, prev, ev.At) {
		return true
	}
	if ev.Actor.Kind == "" || ev.Actor.ID == "" {
		b.unreadObservation(iss, ev, "missing actor of the status or observation")
		return true
	}
	if changed && ev.Actor.Kind == "session" && !daemonWrote(ev.Actor, iss.key) {
		b.unreadObservation(iss, ev, "missing whether the actor's session held a claim in the tree, or the tree was running")
		return true
	}
	if changed && OutOfWorkflow(ev.Issue.Status) {
		until := b.history.next[historicalEvent{iss.key, ev.Seq}]
		if until.IsZero() {
			until = b.history.end
		}
		for _, leave := range b.history.leaves[iss.key] {
			if !leave.Time.Before(ev.At) && !leave.Time.After(until) && leave.Status == ev.Issue.Status {
				// leave's logOnCommit time is the native application's time,
				// not the earlier Dispatch write (leave citations above).
				return true
			}
		}
		activity := b.history.activity[iss.key]
		i := sort.Search(len(activity), func(i int) bool { return activity[i].at.After(ev.At) })
		for ; i < len(activity) && activity[i].at.Before(until); i++ {
			// The root's done leave opens its production check, which runs while the tree
			// lingers (v22.14.1 workflow/linger.go:91-100; a4afc224 :60-66). Its own work
			// cannot refute that exit. Other statuses and carried snapshots get no exception.
			excusable := false
			if ev.Issue.Status == "done" {
				entry := iss.entry()
				excusable = entry != nil && entry.TreeAt(ev.At) == iss.key
			}
			if activity[i].checkCaused && excusable || ev.Issue.Status == "done" && activity[i].retroCaused {
				continue
			}
			b.unreadReentry(iss, ev.At, "contrary native activity after the Dispatch exit; the run stays open")
			// Only there could the line be excused as the check's, so only there does the input rest
			// on a reading of that left unread at it.
			if excusable {
				if reason := b.history.keepRoleUnread(activity[i].at); reason != "" {
					input := &b.t.unplaced[len(b.t.unplaced)-1]
					input.Detail += "; the line at " + activity[i].at.Format(time.RFC3339Nano) +
						" may be the production check's, which cannot be read: " + reason
				}
			}
			if ev.Issue.Status == "done" && activity[i].turnLike && b.history.mayOpenPostCloseRetro(activity[i].at) {
				input := &b.t.unplaced[len(b.t.unplaced)-1]
				input.Detail += "; the turn at " + activity[i].at.Format(time.RFC3339Nano) +
					" may belong to a post-close retro under the build in force"
			}
			return true
		}
		leave := b.exitRun(iss, ev.At, ev.Issue.Status)
		leave.Source, leave.Rule, leave.EventSeq = "dispatch", buildNames(builds), ev.Seq
		return true
	}
	if ev.Issue.Status != "todo" {
		return true // in_progress and other active statuses never open a generation.
	}
	entry := iss.entry()
	if entry == nil {
		return false
	}
	tree := entry.TreeAt(ev.At)
	if daemonWrote(ev.Actor, iss.key) {
		// applyObservation's daemon todo can consume a persisted hand-over
		// (admit.go:762-779 in v19; :1148-1165 in v20.42.5;
		// :1156-1173 / :1164-1181 in v22). Its identity is not in Dispatch.
		b.unreadObservation(iss, ev, "missing daemon-authored todo path: hand-over fence or status-write identity")
		return true
	}
	// Even builds with no HandedOverFrom decide orphan on stored.Tree, not the entry's
	// Dispatch-inferred tree (e614c109 admit/admit.go:541-557; readmit :617-690). Resolve it
	// before liveness: it may be live when the inferred tree is closed, or the reverse. Every
	// candidate answers whether its readmit records no former tree (noFormerTreeAt). Candidates
	// that differ there (split) decide on the stored tree and the entry's tree, so the re-entry is
	// read only where the stored tree is the entry's tree; only the hand-over mark then differs.
	noFormer, split := false, false
	if tree != iss.key && !read.snapshot && !ev.Issue.LabelsMissing && !prev.Issue.LabelsMissing &&
		hasLegionLabel(ev.Issue.Labels) && (changed || !hasLegionLabel(prev.Issue.Labels)) {
		if noFormer, split, reason = b.noFormerTreeAt(iss.key, ev.At); reason != "" && !split {
			b.unreadReentry(iss, ev.At, "orphan former tree incomplete: "+reason)
			return true
		}
		if noFormer || split {
			stored, why := b.storedTree(iss, ev.At, nil)
			switch {
			case split && why != "":
				why = reason + ", and the stored tree is unproved: " + why
			case split && stored != tree:
				why = reason + ", and the stored tree " + stored + " is not the entry's tree " + tree
			}
			if why != "" {
				b.unreadReentry(iss, ev.At, "orphan former tree incomplete: "+why)
				return true
			}
			tree = stored
		}
	}
	if tree != iss.key {
		live, known := b.historicalTreeLive(tree, ev.At, historicalReleases[builds[0].Commit])
		for _, build := range builds[1:] {
			other, otherKnown := b.historicalTreeLive(tree, ev.At, historicalReleases[build.Commit])
			if known && otherKnown && live != other {
				b.unreadReentry(iss, ev.At, "candidate builds disagree on tree liveness and the child's transition: "+buildNames(builds))
				return true
			}
			known = known && otherKnown
		}
		if !known {
			b.unreadReentry(iss, ev.At, "missing tree liveness for the child's recorded tree "+tree)
			return true
		}
		b.history.agree(iss.key, ev.At, "whether tree "+tree+" is live", len(builds))
		if live {
			if changed {
				b.openHistoricalRun(iss, ev, tree)
			}
			return true
		}
		// No read applySummary calls orphan (a4afc224 and e54a89b1, 9689e2c5, 99675809, d44d3a69
		// admit/admit.go:605-720; e9be5bb3 and 9542c6fb :626-747; 52b3cf5c :979-1101; 958173da
		// :1011-1133; bafd3618 :1019-1141; 2d3d7333 :1027-1149): a boot listing's todo of a
		// recorded child under a tree that is not live is only recorded (recordObservation).
		if read.snapshot {
			return true
		}
		if ev.Issue.LabelsMissing || prev.Issue.LabelsMissing {
			b.unreadReentry(iss, ev.At, "missing label at the orphan observation")
			return true
		}
		if hasLegionLabel(ev.Issue.Labels) && (changed || !hasLegionLabel(prev.Issue.Labels)) {
			// readmit records the tree the orphan left, except under a build whose record has no
			// such field (noFormerTree), as every candidate answered above; candidates that differ
			// there open the same run but leave the mark undecided.
			if split {
				b.openHistoricalRun(iss, ev, iss.key)
				b.unreadReentry(iss, ev.At, "candidate builds disagree on the hand-over mark: "+buildNames(builds))
				return true
			}
			if !noFormer {
				// The tree it records is the one the release stored for the child (storedTree),
				// never the entry's tree as Dispatch parents gave it. orphan reads that
				// stored tree's root (v22.14.1 admit/admit.go:1226-1242, :1318, :1340-1342), so a
				// stored tree other than the one whose liveness decided here, or none proved,
				// leaves the transition undecided.
				stored, reason := b.storedTree(iss, ev.At, nil)
				if reason == "" && stored != tree {
					reason = "the stored tree " + stored + " is not " + tree + ", whose liveness decided the orphan"
				}
				if reason != "" {
					b.unreadReentry(iss, ev.At, "orphan former tree incomplete: "+reason)
					return true
				}
				source := "stored-tree"
				if slices.ContainsFunc(iss.named, func(n window.TreeAt) bool { return !n.At.After(ev.At) }) {
					source = "native-line"
				}
				b.openHistoricalRun(iss, ev, iss.key)
				iss.handovers = append(iss.handovers, window.RootHandover{At: ev.At, From: stored, Source: source})
				return true
			}
			b.openHistoricalRun(iss, ev, iss.key)
		}
		return true
	}
	// readmittable / Readmittable requires linger or phase done. A held root
	// follows releaseHeldRoot in v20+, or records todo in v19: neither increments.
	readmittable := b.history.closed[iss.key] || iss.openVisit() == nil
	if n := len(iss.lingers); n > 0 && iss.lingers[n-1].Closed.IsZero() {
		readmittable = true
	}
	if !readmittable {
		// After an active status the root may linger with no Dispatch status of it
		// (LeaveUnslotted, v19.57.3 workflow/linger.go:184-196): without a carried phase of
		// its run standing here, whether this todo, or a label added to it later, re-admits
		// the root is unknown. After an undecided transition since its entry the root may have
		// left: whether this todo re-admitted it is unknown too.
		if activeStatus(prev.Issue.Status) && !b.lingerExcluded(iss, ev.At) {
			b.unreadObservation(iss, ev, "missing linger/done state of the root")
		} else if slices.ContainsFunc(b.history.uncertain[iss.key], func(t time.Time) bool { return !t.Before(entry.At) }) {
			b.strandedAtUndecided(iss, ev)
		}
		return true
	}
	if ev.Issue.LabelsMissing {
		b.unreadObservation(iss, ev, "missing label at the root readmission observation")
		return true
	}
	if hasLegionLabel(ev.Issue.Labels) {
		b.openHistoricalRun(iss, ev, iss.key)
		b.strandedAtReadmission(iss, ev.At)
	}
	return true
}

// rootRunsOn says whether a todo on iss, a root, after prev can be no readmission under a read
// build: its current run neither lingers nor stands done by the reader's evidence, and no
// undecided transition since its entry could have ended it. After an active status the root may
// linger with no Dispatch status of it, so a carried physical phase of the run must stand at the
// todo too (lingerExcluded).
func (b *traceBuilder) rootRunsOn(iss *issueTrace, prev DispatchEvent, at time.Time) bool {
	entry := iss.entry()
	if entry == nil || entry.TreeAt(entry.At) != iss.key || len(entry.Trees) > 0 || b.history.closed[iss.key] || iss.openVisit() == nil {
		return false
	}
	if n := len(iss.lingers); n > 0 && iss.lingers[n-1].Closed.IsZero() {
		return false
	}
	if slices.ContainsFunc(b.history.uncertain[iss.key], func(t time.Time) bool { return !t.Before(entry.At) }) {
		return false
	}
	return !activeStatus(prev.Issue.Status) || b.lingerExcluded(iss, at)
}

// activeStatus is a status of the workflow at which an issue works: neither todo nor out of it.
func activeStatus(status string) bool {
	return status != "" && status != "todo" && !OutOfWorkflow(status)
}

// lingerExcluded says whether a carried physical phase of iss's current run, moved into at or
// after its entry and no later than at, stands at at, the evidence that the root neither lingers
// nor stands done there. A carried phase stands at the reach: the collector fences it at each
// later exit line of the issue or its tree (collect/phasecarry.go:33-47, carryPhase). A linger
// starts only in leave (beginLinger's one caller), whose first statement writes `workflow:
// issue left the workflow` (v19.49.1 and v19.57.3 workflow/linger.go:52, v20.25.1 :64, v20.42.5
// :66, v22.14.1 and v22.16.2 :71), so a linger after the phase fences it. That holds for
// LeaveUnslotted too (v19.57.3 workflow/linger.go:184-196), which starts a linger through leave
// and writes no Dispatch status, its released-root line falling before the reach. A root's move
// to done writes its phase line to done, which fences the carry as well. A held root's retry has
// no such evidence of its own: retryPhase writes `workflow: a held phase is released` (v20.42.5
// workflow/engine.go:1394), and no authorized file holds that line, so the retry stays incomplete.
func (b *traceBuilder) lingerExcluded(iss *issueTrace, at time.Time) bool {
	entry := iss.entry()
	return entry != nil && slices.ContainsFunc(b.history.carriedPhases[iss.key], func(t time.Time) bool {
		return !t.Before(entry.At) && !t.After(at)
	})
}

// lingeredFrom is where the linger began that a `workflow: linger closed the tree` line of root at
// at closes, where no `workflow: tree lingers` line of it stands: that line falls before the
// reach. Only leave begins a linger, at the root's exit (beginLinger's one caller, v22.14.1
// workflow/linger.go:70-100, LeaveUnslotted through it at :212-216), and the close writes its line
// only while the generation it names still lingers (lingerExpired, :449-480), which readmit ends
// (admit/admit.go:1358-1361). So the run it closes is the root's own entry that stands both at the
// reach and at at, which the close numbers (generationIs). The linger stood from that run's exit
// the record applied before the reach, else from the reach at the latest; an undecided transition
// of the root after that exit and before the reach may have opened a run whose own exit began the
// linger, so then it stands from the reach. beginLinger sets the root's phase to done and suspends
// every claim of its tree, root included (:313-327, workflow/engine.go:2390-2391), so any native
// line of the root inside the reach before the close refutes the linger, but for its close-down
// (lingerCaused) and production check (checkCaused), as does a carried phase of the run
// (lingerExcluded); the close then stays unplaced.
func (b *traceBuilder) lingeredFrom(root *issueTrace, at time.Time) (time.Time, bool) {
	start := b.t.start
	entry := root.entryAt(at)
	if at.Before(start) || entry == nil || entry.At.After(start) || entry.TreeAt(at) != root.key ||
		entry.GenerationState == "error" || b.lingerExcluded(root, start) ||
		slices.ContainsFunc(b.history.activity[root.key], func(a nativeActivity) bool { return a.refutesLinger && !a.at.Before(start) && a.at.Before(at) }) {
		return time.Time{}, false
	}
	from := start
	for _, leave := range root.leaves {
		if !leave.At.Before(entry.At) && leave.At.Before(from) {
			from = leave.At
		}
	}
	if slices.ContainsFunc(b.history.uncertain[root.key], func(t time.Time) bool { return !t.Before(from) && t.Before(start) }) {
		from = start
	}
	return from, true
}

// lingerCaused recognizes a lingering tree's close-down lines: a pass giving its slots back,
// outbox releasing its idle pods, a pod going, and supervise suspending its claims and ending
// their processes (beginLinger's suspends, v22.14.1 workflow/linger.go:318-327).
func lingerCaused(line LogLine) bool {
	switch line.(type) {
	case SlotReleased, PodReleased, PodGone, Suspended, ProcessEnded:
		return true
	}
	return false
}

// checkCaused recognizes a merged root's production check, which its done leave opens in the
// linger and the close waits for (v22.14.1 workflow/linger.go:91-100, :449-462;
// workflow/check.go:60-123; a4afc224 linger.go:60-66, :317-330, check.go:60-115). A check
// line saying its issue runs again is not linger activity. An unread or check-free build
// supplies no role, so its claim lines and check lines cannot establish either bound.
func (h *reentryHistory) checkCaused(issue string, line LogLine) bool {
	var role Role
	switch l := line.(type) {
	case CheckClosed:
	case NativeRunObservation:
		if !strings.HasPrefix(l.Msg, "workflow: ") || !strings.Contains(l.Msg, "production check") || strings.Contains(l.Msg, "runs again") {
			return false
		}
	case TurnStarted:
		role = l.Claim.Role
	case TurnEnded:
		role = l.Claim.Role
	case Launched:
		role = l.Claim.Role
	case PodStarted:
		role = l.Claim.Role
	case ClaimFailed:
		role = l.Claim.Role
	case StartFailure:
		role = l.Claim.Role
	default:
		return false
	}
	caused, _ := h.checkCausedAt(issue, line.Head().Time, role)
	return caused
}

func isTurnLikeLine(line LogLine) bool {
	switch line.(type) {
	case TurnStarted, TurnEnded, Launched, PodStarted, ClaimFailed, StartFailure:
		return true
	}
	return false
}

func (h *reentryHistory) retroAfterCloseCaused(line LogLine) bool {
	obs, ok := line.(NativeRunObservation)
	if !ok || obs.Msg != "workflow: the retro after the close opened" {
		return false
	}
	builds, _, reason := h.inForceAt(obs.Time, h.nativeAt(obs.Time))
	if reason != "" || len(builds) == 0 {
		return false
	}
	for _, build := range builds {
		if !build.rule.postCloseRetro {
			return false
		}
	}
	return true
}

func (h *reentryHistory) mayOpenPostCloseRetro(at time.Time) bool {
	builds, _, reason := h.inForceAt(at, h.nativeAt(at))
	if reason != "" {
		return false
	}
	for _, build := range builds {
		if build.rule.postCloseRetro {
			return true
		}
	}
	return false
}

// observedCheckRoleState reports whether an active check opening or look proves role for issue
// between from and at (matched), or whether a check of merge explicitly opened with another role
// (provedDifferent). A close (other than the close itself when atClose is true), a new run, or
// a differently numbered check opening fences earlier openings.
func (h *reentryHistory) observedCheckRoleState(issue string, from, at time.Time, role Role, merge string, atClose bool) (matched, provedDifferent bool) {
	seen := h.checkRoles[issue]
	for i, opening := range seen {
		if opening.role == "" || opening.merge == "" || opening.at.After(from) ||
			merge != "" && opening.merge != merge {
			continue
		}
		valid := true
		for _, edge := range seen[i+1:] {
			if edge.at.After(at) {
				break
			}
			if edge.newRun || edge.closed && (edge.merge == "" || edge.merge == opening.merge) &&
				(!atClose || !edge.at.Equal(at)) ||
				edge.generation != 0 && opening.generation != 0 && edge.generation != opening.generation {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		if opening.role == role {
			matched = true
		} else if merge != "" && opening.merge == merge {
			provedDifferent = true
		}
	}
	return matched, provedDifferent
}

// checkClaimHeld is why the close of the check of merge retires no turn of role, "" where it
// does: at a build whose close spares a claim an open retro holds, a retained retro of the
// issue that no retained end closed stands at the close, and the check's role is the retro's
// agent (workflow/retro.go retroHoldsRole, whose claim is the implementer's); or, at a build
// where an issue can hold several checks at once, another retained opening of the same role,
// of another merge, that no retained close ended (fca92741 workflow/check.go:924-949,
// roleStillChecks). Both read the retained lines alone: a build that keeps one check per issue
// and a role no retro runs under retire as they did.
func (h *reentryHistory) checkClaimHeld(issue string, at time.Time, role Role, merge string) string {
	builds, _, reason := h.inForceAt(at, h.nativeAt(at))
	if reason != "" {
		return ""
	}
	retro, others := false, false
	for _, build := range builds {
		if build.rule.postCloseRetro && role == phaseRole(PhaseRetro) {
			retro = true
		}
		if build.rule.severalChecks {
			others = true
		}
	}
	if !retro && !others {
		return ""
	}
	type retroIdentity struct {
		run   uint64
		agent string
	}
	retros, otherOpen := map[retroIdentity]bool{}, map[string]bool{}
	for _, seen := range h.checkRoles[issue] {
		if seen.at.After(at) {
			break
		}
		switch {
		case seen.newRun:
			clear(retros)
			clear(otherOpen)
		case seen.retroOpen:
			agent, err := claimRefOf(seen.retroAgent)
			if err == nil && (agent.Issue != issue || agent.Role != role) {
				continue
			}
			retros[retroIdentity{seen.retroRun, seen.retroAgent}] = true
		case seen.retroEnd:
			// An ending without both fields identifies no opening. An older
			// run's end cannot close another run's retro under the same claim.
			if seen.retroRun != 0 && seen.retroAgent != "" {
				delete(retros, retroIdentity{seen.retroRun, seen.retroAgent})
			}
		case seen.role == role && seen.merge != "" && seen.merge != merge:
			otherOpen[seen.merge] = true
		case seen.closed && seen.merge != "":
			delete(otherOpen, seen.merge)
		}
	}
	switch {
	case retro && len(retros) > 0:
		return "a retained retro of " + issue + " stands open at the close, and a check of the " +
			string(role) + " runs under the retro's own claim"
	case others && len(otherOpen) > 0:
		return "another retained production check of the " + string(role) + " of " + issue +
			" is open at the close, so the close retires no claim"
	}
	return ""
}

// checkCausedAt says whether a line of role at at is the production check's, and why that cannot be
// read, "" where it can. It poses that question to every build in force there (inForceAt): each
// answers whether it starts a check and starts it as role, or, for the check's own lines (role ""),
// whether it starts one. The answer is read where all give the same one, whatever roles they start
// the check as, so a planner's turn under a tester-check build and an implementer-check build is
// read as no check's. Where they answer differently the line is read as no check's activity, and
// the reading is left unread (leaveStopped). A check's close asks it of each open turn's role, the
// question of whether the close retires that turn (traceBuilder.checkClosed).
// v19.49.1/v19.57.3/v20.25.1/v20.42.5 start check.Role (workflow/check.go:111); v22.14.1/v22.16.2
// do at :114. Config permits only tester or off (config/stage3.go: v19:280-292, v20.25.1:254-266,
// v20.42.5:256-268, v22:252-264). HEAD does the same (mainRule): lookStart starts check.Role
// (workflow/check.go:371) from openCheck's checkRole (:50, :75), the project's production_check
// (daemon/workflow.go:1620), which config permits only as tester or off (config/stage3.go:370-385).
// Candidate builds 0101acdf..fca92741 also allow production_check=off and keep an open check's
// stored role (config/stage3.go:364-379, :370-385), so an observed check opening/look proves either
// tester or a persisted non-default role while an unproved configured-default role stays unread.
// Earlier builds hard-code implementer: a4afc224/e54a89b1/9689e2c5/99675809/d44d3a69/
// d9aee5bf/39b51494/b0cc910f/d86f8de8 workflow/check.go:107; 8109a38d/571f729b/cc5dd886
// :109; 59214edf/7d025708/3bab1a8a :102; 356d642d/8298fc71 :107. e614c109 has no check.go.
func (h *reentryHistory) checkCausedAt(issue string, at time.Time, role Role) (bool, string) {
	return h.checkCausedBetween(issue, at, at, role, "", false)
}

func (h *reentryHistory) checkCausedAtClose(issue string, from, at time.Time, role Role, merge string) (bool, string) {
	return h.checkCausedBetween(issue, from, at, role, merge, true)
}

func (h *reentryHistory) checkCausedBetween(issue string, from, at time.Time, role Role, merge string, atClose bool) (bool, string) {
	builds, _, reason := h.inForceAt(at, h.nativeAt(at))
	what := "whether a line of the " + string(role) + " is the production check's"
	if role == "" {
		what = "whether a production check wrote its line"
	}
	answer := func(build buildInForce) (bool, string) {
		if build.rule.checkRole == "" {
			return false, ""
		}
		if role == "" {
			return true, ""
		}
		if build.rule.checkRoleConfigurable {
			if issue != "" {
				matched, provedDifferent := h.observedCheckRoleState(issue, from, at, role, merge, atClose)
				if matched {
					return true, ""
				}
				if provedDifferent {
					return false, ""
				}
			}
			if role != build.rule.checkRole {
				return false, ""
			}
			return false, "build " + build.name + " allows production_check=off and persists open check roles; no current check opening proves " + string(role)
		}
		return role == build.rule.checkRole, ""
	}
	var first bool
	if reason == "" {
		first, reason = answer(builds[0])
		if reason == "" {
			for _, build := range builds[1:] {
				got, why := answer(build)
				if why != "" {
					reason = why
					break
				}
				if got != first {
					reason = "candidate builds in force at " + at.Format(time.RFC3339Nano) + " disagree on " + what + ": " + inForceNames(builds)
					break
				}
			}
		}
	}
	if reason != "" {
		h.leaveStopped(at, reason, true)
		return false, reason
	}
	h.answerStopped(at)
	h.agree("", at, what, distinctBuilds(builds))
	return first, ""
}

// buildInForce is one build in force at an instant: its name, its commit or `main` for HEAD, and its
// rule. commit is set where the name says more, as the process that may have written a line inside
// a stopped span (stoppedBuildsAt).
type buildInForce struct {
	name, commit string
	rule         historicalRule
}

// distinctBuilds is how many different commits builds name: two processes that ran one commit give
// one answer, so they decide no reading by agreement (agree).
func distinctBuilds(builds []buildInForce) int {
	commits := make(map[string]bool, len(builds))
	for _, build := range builds {
		commits[cmp.Or(build.commit, build.name)] = true
	}
	return len(commits)
}

// inForceAt is each build in force at at, the part in force, nil before the window's first part,
// and why no build can be read, "" where one can. An instant before the first part, before the
// reach or inside it, is read from the release record's candidate builds (recordedBuildsAt): the
// first part is never extended back. Where the record's daemon is stopped there and native says a
// native line falls at at (nativeAt), the builds are those of every process that may have written
// it (stoppedBuildsAt); a Dispatch event's instant there stays unread. From the first part on, the
// part in force names the build: its commit where the table reads it, else its release's tag
// (releaseCommits), else HEAD (mainRule) where its rule is `main`, with or without `+` parameters.
// checkCausedAt, provesStartAt, storedTreeLiveAt, noFormerTreeAt and slotCandidatesAt all read the
// build in force here, each posing its own question to every candidate build.
func (h *reentryHistory) inForceAt(at time.Time, native bool) ([]buildInForce, *window.Part, string) {
	if at.Before(h.parts[0].From) {
		if i := h.spanAt(at); native && i >= 0 && h.spans[i].Daemon == "stopped" {
			builds, reason := h.stoppedBuildsAt(at)
			return builds, nil, reason
		}
		builds, reason := h.recordedBuildsAt(at)
		if reason != "" {
			return nil, nil, reason
		}
		read := make([]buildInForce, len(builds))
		for i, build := range builds {
			read[i] = buildInForce{name: build.Commit, rule: historicalReleases[build.Commit]}
		}
		return read, nil, ""
	}
	part := &h.parts[0]
	for i := range h.parts {
		if !h.parts[i].From.After(at) {
			part = &h.parts[i]
		}
	}
	if rule, read := historicalReleases[part.Commit]; read {
		return []buildInForce{{name: part.Commit, rule: rule}}, part, ""
	}
	if commit, named := releaseCommits[part.Release]; named {
		return []buildInForce{{name: commit, rule: historicalReleases[commit]}}, part, ""
	}
	if name, _, _ := strings.Cut(part.Rule, "+"); name == "main" {
		return []buildInForce{{name: "main", rule: mainRule}}, part, ""
	}
	return nil, part, "unread build " + part.Commit + " (release " + part.Release + ", rule " + part.Rule + ") in force at " +
		at.Format(time.RFC3339Nano)
}

// inForceCheckpoints is each instant in (after, through] where a standing slot must be rechecked
// against the build in force (inForceAt):
//   - before the window's first part, the start of a release-record running span where that instant
//     is a `legion daemon started` line (h.started) and the project is not paused there, never an
//     apply start or a reach split where no boot reconcile completed;
//   - before the window's first part, the start of an `unknown` daemon span or an uncovered gap
//     after a span, so crossing an unknown stretch still records its unread reason unless a later
//     unambiguous give-back ends the slot before the window's start;
//   - each window part's matched boot's `legion daemon started` instant (h.partStarted, never its
//     earlier first-line part.From), where the project is not paused there.
//
// Each release whose boot reconcile releases standing slots runs that reconcile before logging
// `legion daemon started` (and pauses skip promoteHolds in the builds that support project pause):
//   - e9be5bb3: daemon/daemon.go:420,444,493, admit/admit.go:484,528,1106-1133,1182,1204,
//     record/project.go:554-581 (releases done, out-of-workflow, awaiting_merge ready mark);
//   - 9542c6fb: daemon/daemon.go:431,455,504, admit/admit.go:484,528,1127-1154,1203,1225,
//     record/project.go:564-591 (same);
//   - 52b3cf5c: daemon/daemon.go:485,521,573, admit/admit.go:809,853,1502,1560,1628,1650,1685,
//     record/project.go:834-836 (releases past-review phases and waits);
//   - 958173da: daemon/daemon.go:493,529,581, admit/admit.go:837,881,1534,1592-1610,1660,1682,1717,
//     record/project.go:835-837, blockers/blockers.go:342-347 (releases past-review phases and
//     link/children waits);
//   - bafd3618: daemon/daemon.go:550,586,643, admit/admit.go:845,889,1548,1606,1675,1682-1685,1707,1742,
//     record/project.go:836-838 (same; early return at :1682-1685 when paused);
//   - 2d3d7333: daemon/daemon.go:550,586,643, admit/admit.go:852,897,1556,1614,1683,1690-1693,1715,1750,
//     record/project.go:836-838 (same; early return at :1690-1693 when paused);
//   - HEAD: daemon/daemon.go:977,1057, admit/admit.go:1426,1483,2534,2595,3054,3063-3068,3118,3159,
//     record/project.go:1409-1411 (same; early return at :3063-3068 when paused);
//   - 9689e2c5: daemon/daemon.go:396,420,469, admit/admit.go:460,503,507,1037-1047 (releases done,
//     out-of-workflow and awaiting_person; does not release already-held member slots);
//   - e614c109..3bab1a8a: admit/admit.go:277,319,696-700 (3bab1a8a :280,322; releases only done
//     and out-of-workflow).
func (h *reentryHistory) inForceCheckpoints(after, through time.Time, paused func(time.Time) bool) []time.Time {
	var checkpoints []time.Time
	within := func(at time.Time) bool { return at.After(after) && !at.After(through) }
	for i, span := range h.spans {
		if span.From.Before(h.parts[0].From) && within(span.From) {
			switch span.Daemon {
			case "running":
				if h.started[span.From.UTC()] && (paused == nil || !paused(span.From)) {
					checkpoints = append(checkpoints, span.From)
				}
			case "unknown":
				checkpoints = append(checkpoints, span.From)
			}
		}
		if within(span.To) && span.To.Before(h.parts[0].From) && (i+1 == len(h.spans) || !h.spans[i+1].From.Equal(span.To)) {
			checkpoints = append(checkpoints, span.To)
		}
	}
	for _, ready := range h.partStarted {
		if !ready.IsZero() && within(ready) && (paused == nil || !paused(ready)) {
			checkpoints = append(checkpoints, ready)
		}
	}
	slices.SortFunc(checkpoints, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(checkpoints, time.Time.Equal)
}

func inForceNames(builds []buildInForce) string {
	names := make([]string, len(builds))
	for i, build := range builds {
		names[i] = build.name
	}
	return strings.Join(names, ", ")
}

// provesStartAt says whether a native move from from to to at at proves that its run had started,
// under every build in force there (inForceAt), and why that cannot be read, "" where it can: no
// release recorded in force, an unread build, or the builds' own answers (startAnswer). An answer
// two or more builds agreed on is a reading decided by agreement. Its instant is a native line's
// where a native move, logged or carried, falls at it (nativeAt): not where a visit stands from the
// reach or opens at a Dispatch event.
func (h *reentryHistory) provesStartAt(at time.Time, from, to Phase) (bool, string) {
	builds, part, reason := h.inForceAt(at, h.nativeAt(at))
	if reason != "" {
		h.leaveStopped(at, reason, false)
		return false, reason
	}
	proves, what, reason := startAnswer(builds, part == nil, at, from, to)
	if reason == "" {
		h.answerStopped(at)
		h.agree("", at, what, distinctBuilds(builds))
	} else {
		h.leaveStopped(at, reason, false)
	}
	return proves, reason
}

// startAnswer is what builds, in force at at, answer to whether a move from from to to proves its
// run had started (startRule.provesStart), the question asked, and why the answer cannot be read, ""
// where it can: before the first part (candidates), a build whose code has no phase the question
// asks about (historicalRule.phases: to for a move out of admitted that names it, else from), or
// builds whose start rules give different answers to that question. Their whole start rules need not
// agree. A part's boot line names its build, as for a slot reading (slotCandidatesAt), so its phase
// list is not asked.
func startAnswer(builds []buildInForce, candidates bool, at time.Time, from, to Phase) (bool, string, string) {
	what, asked := "whether leaving "+string(from)+" shows its run started", from
	if from == PhaseAdmitted && to != "" {
		what, asked = "whether a move from admitted to "+string(to)+" starts its run", to
	}
	for _, build := range builds {
		if candidates && !slices.Contains(build.rule.phases, asked) {
			return false, what, "build " + build.name + " in force at " + at.Format(time.RFC3339Nano) + " has no " + string(asked) + " phase to answer " + what
		}
	}
	proves := builds[0].rule.startRule().provesStart(from, to)
	for _, build := range builds[1:] {
		if build.rule.startRule().provesStart(from, to) != proves {
			return false, what, "candidate builds in force at " + at.Format(time.RFC3339Nano) + " disagree on " + what + ": " + inForceNames(builds)
		}
	}
	return proves, what, ""
}

// agreedReading is one reading two or more candidate builds decided by agreeing on its answer: the
// issue it reads, "" for one of no issue, its instant, and what it asks.
type agreedReading struct {
	issue string
	at    time.Time
	what  string
}

// agree records a reading of issue at at that asks what, where candidates builds, two or more,
// gave it the same answer (window.Window.AgreedReadings counts each once).
func (h *reentryHistory) agree(issue string, at time.Time, what string, candidates int) {
	if candidates > 1 {
		h.agreed[agreedReading{issue: issue, at: at, what: what}] = true
	}
}

func (b *traceBuilder) historicalTreeLive(key string, at time.Time, rule historicalRule) (bool, bool) {
	if rule.lifecycleLiveness {
		return b.frozenTreeLive(key, at)
	}
	if b.history.closed[key] {
		return false, true
	}
	root := b.t.issues[key]
	if root == nil || root.entryAt(at) == nil {
		return false, false
	}
	if slices.ContainsFunc(b.history.uncertain[key], func(t time.Time) bool { return !t.After(at) }) {
		return false, false
	}
	if n := len(root.lingers); n > 0 && root.lingers[n-1].Closed.IsZero() {
		return false, true
	}
	if rule.slotLiveness {
		// Early TreeLive used a held slot or a root in the admission line
		// (a4/e54/968 record/project.go:113-128), not an open lifecycle.
		if visit := root.openVisit(); visit != nil && visit.phase == PhaseAdmitted {
			return true, true
		}
		var last *slotMove
		for _, course := range [][]slotMove{b.t.slots, b.buffered} {
			for i := range course {
				m := &course[i]
				if m.issue == key && !m.at.After(at) && (last == nil || !m.at.Before(last.at)) {
					last = m
				}
			}
		}
		if last == nil {
			return false, false
		}
		return last.given, true
	}
	// TreeLive includes a newly admitted root waiting for promotion, not only
	// a running lifecycle (v20.42.5 record/project.go:1380-1404).
	return root.openVisit() != nil, true
}

func (b *traceBuilder) openHistoricalRun(iss *issueTrace, ev DispatchEvent, tree string) {
	b.openRun(iss, ev.At, tree, "dispatch", ev.Seq)
}

// openRun opens iss's next run at at in tree; source names what opened it, and seq the Dispatch
// event's sequence where one did.
func (b *traceBuilder) openRun(iss *issueTrace, at time.Time, tree, source string, seq int64) {
	if v := iss.openVisit(); v != nil {
		v.exit = at
	}
	iss.entries = append(iss.entries, window.Entry{At: at, Tree: tree, Generation: iss.generation() + 1,
		Reopen: true, Source: source, EventSeq: seq})
	iss.visits = append(iss.visits, visit{phase: PhaseAdmitted, enter: at})
	iss.endLinger(at)
	delete(b.history.closed, iss.key)
}

// promoted applies root's promotion: reenterStrandedChildren re-enters each stranded member of
// its tree through ReenterChild at generation + 1, with no Dispatch event (v20.42.5
// admit/admit.go:2016 and :3388-3401, workflow/engine.go:700-734; at every read build, as at
// e614c109 admit/admit.go:831 and :1026-1043 and a4afc224 :1246 and :1622-1635). Inside the reach
// the promotion writes `admission: slot taken` for the root once it commits (v20.42.5 :1896,
// logSlot :1612-1616); a slot given back to returning work or after an ended wait writes its own
// line first (:1906, :1914), which the trace reads as the grant's kind and passes over here. The
// line times the promotion only where the root's run began after the reach opened and the line
// is that run's first grant: else a grant no line shows may have come first, and this one's reason
// (an answered root's resume among them, :1916-1943) is undecided. A run standing at the reach,
// whose placeholder entry and carried or first-moved visit the reader puts at its start
// (trace.go:1316-1322, phasecarry.go:86-105), did not begin there; every visit marked before
// enters exactly at the reach's start, so no such visit belongs to a run that began after it.
// A promotion also comes before every phase move of its run, so a grant after one is no
// promotion; this covers an entry the reader opens inside the reach for a root already running
// (trace.go:1316-1328, on an unplaced line). A root's first move, admitted to planning, is
// gateOpened's (workflow/table.go:59 at e614c109, :62 at a4afc224, :66 at v20.42.5): at e614c109
// only through advanceAdmittedTree (workflow/engine.go:788-804, 811-816) on an open design gate
// (gate.go:18-48, 126), registered by the architect promoteHolds starts as it opens the lifecycle
// (admit/admit.go:795, 825); at a4afc224 the same (engine.go:973-999, 1110-1115; gate.go:169,
// 772; admit/admit.go:1183, 1240; StartUnblockedChildren and enterChild move children only, and
// awaiting_reconcile.go:426 a root already promoted); at v20.42.5 only through
// StartFirstPhase (workflow/engine.go:1761-1801) from the line's LineFirstPhase (admit/admit.go:
// 2021), which holds back a queued root and needs its tree running and its gate open
// (record/project.go:1187, 1198), after the promotion opened the lifecycle and started the
// architect (admit/admit.go:1844, 2010); a re-admission clears the gate (project.go:1348). A
// carried phase moves only through a worker, which the promotion starts. A member whose standing
// is known re-enters there; every other stranded member's state is unknown from the line.
func (b *traceBuilder) promoted(key string, at time.Time) {
	root := b.t.issues[key]
	if b.history == nil || root == nil {
		return
	}
	entry := root.entryAt(at)
	if entry == nil || entry.TreeAt(at) != key {
		return
	}
	timed := entry.At.After(b.t.start) && !b.grantedSince(key, entry.At, at) &&
		!slices.ContainsFunc(root.visits, func(v visit) bool { return v.out != nil && !v.out.at.Before(entry.At) && v.out.at.Before(at) })
	for _, member := range b.strandedMembers(key, at) {
		if timed && b.strandedExactly(member, at) {
			b.openRun(member, at, key, "promotion", 0)
			continue
		}
		b.unreadReentry(member, at, "missing whether the root's promotion re-entered this stranded member (reenterStrandedChildren)")
	}
}

// strandedAtReadmission marks each stranded member of root's tree as root re-enters before the
// reach: the promotion that re-enters them follows at a time no saved line shows.
func (b *traceBuilder) strandedAtReadmission(root *issueTrace, at time.Time) {
	b.markStranded(root.key, at, "missing the time of the root's promotion, which re-enters this stranded member "+
		"(reenterStrandedChildren); no saved line shows it before the reach")
}

// unreadObservation marks iss's observation ev incomplete. Where ev is a todo of a root, whether
// it re-admitted the root is unknown, and so is whether the root's promotion then re-entered each
// stranded member of its tree (reenterStrandedChildren): each is marked at ev too.
func (b *traceBuilder) unreadObservation(iss *issueTrace, ev DispatchEvent, reason string) {
	b.unreadReentry(iss, ev.At, reason)
	b.strandedAtUndecided(iss, ev)
}

// strandedAtUndecided marks the stranded members of iss's tree where ev is a todo of iss as a
// root whose readmission the reader cannot decide.
func (b *traceBuilder) strandedAtUndecided(iss *issueTrace, ev DispatchEvent) {
	if entry := iss.entry(); ev.Issue == nil || ev.Issue.Status != "todo" || entry == nil || entry.TreeAt(ev.At) != iss.key {
		return
	}
	b.markStranded(iss.key, ev.At, "missing whether the root's todo re-admitted it, and its promotion then re-entered this "+
		"stranded member (reenterStrandedChildren)")
}

func (b *traceBuilder) markStranded(root string, at time.Time, reason string) {
	for _, member := range b.strandedMembers(root, at) {
		b.unreadReentry(member, at, reason)
	}
}

// strandedMembers is each issue whose record can stand todo at phase done under root's tree at
// at, the members reenterStrandedChildren re-enters (same tree, status todo, phase done): one
// recorded in root's tree, out of its run, and last observed todo.
func (b *traceBuilder) strandedMembers(root string, at time.Time) []*issueTrace {
	var members []*issueTrace
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		entry := iss.entry()
		if key == root || entry == nil || iss.openVisit() != nil || entry.TreeAt(at) != root {
			continue
		}
		if ev := observedAt(iss, at); ev != nil && ev.Issue.Status == "todo" {
			members = append(members, iss)
		}
	}
	return members
}

// strandedExactly says whether member's standing at at is known: no undecided transition of it
// since its entry, its run ended at a recorded leave or move to done, and its todo followed.
func (b *traceBuilder) strandedExactly(member *issueTrace, at time.Time) bool {
	entry := member.entry()
	if slices.ContainsFunc(b.history.uncertain[member.key], func(t time.Time) bool { return !t.Before(entry.At) }) {
		return false
	}
	var ended time.Time
	within := func(t time.Time) bool { return !t.Before(entry.At) && !t.After(at) }
	for _, leave := range member.leaves {
		if within(leave.At) {
			ended = maxTime(ended, leave.At)
		}
	}
	for _, v := range member.visits {
		if v.out != nil && v.out.to == PhaseDone && within(v.out.at) {
			ended = maxTime(ended, v.out.at)
		}
	}
	return !ended.IsZero() && !observedAt(member, at).At.Before(ended)
}

// grantedSince says whether key took a slot from from up to, but not at, at.
func (b *traceBuilder) grantedSince(key string, from, at time.Time) bool {
	for _, course := range [][]slotMove{b.t.slots, b.buffered} {
		if slices.ContainsFunc(course, func(m slotMove) bool { return m.issue == key && m.given && !m.at.Before(from) && m.at.Before(at) }) {
			return true
		}
	}
	return false
}

// observedAt is iss's last Dispatch observation of its issue at or before at, or nil.
func observedAt(iss *issueTrace, at time.Time) *DispatchEvent {
	for i := len(iss.dispatch) - 1; i >= 0; i-- {
		if ev := &iss.dispatch[i]; ev.Issue != nil && !ev.At.After(at) {
			return ev
		}
	}
	return nil
}

// nativeSubject is the issue field, never a line's tree field. Claim-only lines
// still witness activity of that issue but their generation is never a run number.
func nativeSubject(line LogLine) string {
	switch l := line.(type) {
	case PhaseChanged:
		return l.Issue
	case SlotTaken:
		return l.Issue
	case SlotReleased:
		return l.Issue
	case SlotBackWorkReturned:
		return l.Issue
	case SlotBackWaitEnded:
		return l.Issue
	case WaitsOnIssues:
		return l.Issue
	case WaitsForChildren:
		return l.Issue
	case WaitsOnPerson:
		return l.Issue
	case RootHandedOver:
		return l.Issue
	case QueuedDecision:
		return l.Issue
	case GateRegistered:
		return l.Issue
	case GateOpened:
		return l.Issue
	case GateClosed:
		return l.Issue
	case HoldReleased:
		return l.Issue
	case RootJoined:
		return l.Issue
	case PodReleased:
		return l.Issue
	case PodGone:
		return l.Issue
	case MergeStateRead:
		return l.Issue
	case MergedCloseWaits:
		return l.Issue
	case MergeForwardAsked:
		return l.Issue
	case MergeForwardLanded:
		return l.Issue
	case QueueLeftNothingRead:
		return l.Issue
	case QueueLeftReadOnce:
		return l.Issue
	case CheckClosed:
		return l.Issue
	case GuardKill:
		return l.Issue
	case TurnStarted:
		return l.Claim.Issue
	case TurnEnded:
		return l.Claim.Issue
	case Launched:
		return l.Claim.Issue
	case PodStarted:
		return l.Claim.Issue
	case Suspended:
		return l.Claim.Issue
	case ProcessEnded:
		return l.Claim.Issue
	case ClaimFailed:
		return l.Claim.Issue
	case StartFailure:
		return l.Claim.Issue
	case NativeRunObservation:
		return l.Issue
	}
	return ""
}

// numberRun accepts a native number only for the run at the line's own instant.
// A second, different native number in that run is an error, not a last-write win.
func (b *traceBuilder) numberRun(iss *issueTrace, generation uint64, at time.Time) {
	if generation == 0 || iss.entryAt(at) == nil {
		return
	}
	i := len(iss.entries) - 1
	for i > 0 && iss.entries[i].At.After(at) {
		i--
	}
	e := &iss.entries[i]
	// A native adoption numbers the membership from its move onward, not
	// the generation at the original entry. A move no native line numbers yet
	// was counted for now (generationMoved): the native number replaces it.
	for j := len(e.Trees) - 1; j >= 0; j-- {
		moved := &e.Trees[j]
		if !moved.At.After(at) && (moved.Generation > 0 || moved.GenerationState != "") {
			switch {
			case moved.GenerationState == "error":
			case moved.NativeLines > 0 && moved.Generation != generation:
				b.unreadReentry(iss, at, "native generations disagree after adoption")
				moved.Generation, moved.GenerationState = 0, "error"
			default:
				moved.Generation, moved.GenerationState = generation, ""
				moved.NativeLines++
			}
			return
		}
	}
	ref := entryRef{issue: iss.key, index: i}
	prior := b.history.numbers[ref]
	if prior.generation > 0 && prior.generation != generation {
		prior.error = true
		b.unreadReentry(iss, at, "native generations disagree in the same run")
		e.Generation, e.GenerationState = 0, "error"
	} else if !prior.error {
		e.Generation = generation
		prior.generation, prior.at = generation, at
	}
	b.history.numbers[ref] = prior
	b.named[ref] = true
	if e.Source != "" {
		e.NativeLines++
	}
}

// continuousRuns requires native log coverage as well as the saved Dispatch
// sequence: adoption and hand-over can change a generation without any status
// event. An event-only history before the reach cannot exclude either path.
func (b *traceBuilder) continuousRuns(iss *issueTrace, from, to time.Time) bool {
	if from.Before(b.t.start) || to.Before(from) {
		return false
	}
	for _, at := range b.history.uncertain[iss.key] {
		if !at.Before(from) && !at.After(to) {
			return false
		}
	}
	// A change of tree after a run's first native sighting of one may be an adoption no collected
	// log shows: AdoptMember raises the generation (v20.42.5 workflow/adopt.go:264) and writes
	// `workflow: a closed tree's member joined a live tree` (:341), which no collection keeps.
	// Only a run's first native sighting, which corrects the tree inferred from Dispatch, is
	// known to change no generation. A native leave naming another tree than its run stands in,
	// after an earlier native sighting of that run, also breaks continuity, though its tree is
	// kept apart from the run's trees (leftTrees).
	sighted := func(e *window.Entry, at time.Time) bool {
		return slices.ContainsFunc(iss.named, func(n window.TreeAt) bool { return !n.At.Before(e.At) && n.At.Before(at) })
	}
	for i := range iss.entries {
		e := &iss.entries[i]
		for _, moved := range e.Trees {
			if moved.Generation == 0 && moved.GenerationState == "" && !moved.At.Before(from) && !moved.At.After(to) && sighted(e, moved.At) {
				return false
			}
		}
	}
	for _, left := range iss.leftTrees {
		e := iss.entryAt(left.At)
		if e != nil && !left.At.Before(from) && !left.At.After(to) && e.TreeAt(left.At) != left.Tree && sighted(e, left.At) {
			return false
		}
	}
	var seq int64
	for _, ev := range iss.dispatch {
		if ev.At.Before(from) {
			seq = ev.Seq
			continue
		}
		if ev.At.After(to) {
			break
		}
		if seq > 0 && ev.Seq != seq+1 {
			return false
		}
		seq = ev.Seq
		if ev.Issue == nil {
			continue
		}
		// Continuity is claimed only from the reach on, where native lines are authoritative, so a
		// session's status write needs no claim test here (sessionStatusWrite): a missing label or
		// actor alone leaves an observation unread.
		if ev.Issue.LabelsMissing || ev.Actor.Kind == "" || ev.Actor.ID == "" {
			return false
		}
	}
	return true
}

func (b *traceBuilder) reconcileRunNumbers() {
	done := make(map[string]bool, len(b.t.issues))
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		b.reconcileIssueRuns(key, done)
	}
}

// reconcileIssueRuns settles key's run numbers once. A child created under a root's run takes
// the number that run ends with, so the root's runs are settled first, whatever the keys' order.
func (b *traceBuilder) reconcileIssueRuns(key string, done map[string]bool) {
	if _, seen := done[key]; seen {
		return
	}
	done[key] = false // in progress: a cycle reads the root as unsettled
	defer func() { done[key] = true }()
	iss := b.t.issues[key]
	// Sequence one supplies the complete saved origin. putNewRoot starts at one (v22.16.2
	// admit/admit.go:966-992); recordChild starts at its root's generation then
	// (workflow/engine.go:668-681), which counts only where that root run ends anchored.
	created := len(iss.dispatch) > 0 && iss.dispatch[0].Seq == 1
	continuous := make([]bool, len(iss.entries))
	for i := range iss.entries {
		e := &iss.entries[i]
		native := b.history.numbers[entryRef{issue: key, index: i}]
		if !native.error && native.generation == 0 && (i != 0 || !created) {
			e.Generation = 0
		}
		if i == 0 && created && native.generation == 0 && !native.error {
			if tree := e.TreeAt(e.At); tree != key {
				e.Generation = 0
				if root := b.t.issues[tree]; root != nil {
					b.reconcileIssueRuns(tree, done)
					if entry := root.entryAt(e.At); entry != nil && done[tree] {
						e.Generation = entry.GenerationAt(e.At)
					}
				}
			}
		}
		if i == 0 {
			continue
		}
		previous := &iss.entries[i-1]
		from := previous.At
		if native := b.history.numbers[entryRef{issue: key, index: i - 1}]; !native.at.IsZero() {
			from = native.at
		}
		for _, moved := range previous.Trees {
			if moved.Generation > 0 && moved.NativeLines > 0 && moved.At.After(from) {
				from = moved.At
			}
		}
		continuous[i] = b.continuousRuns(iss, from, e.At) &&
			!slices.ContainsFunc(previous.Trees, func(m window.TreeAt) bool { return !m.At.Before(from) && m.GenerationState != "" })
	}
	for i := range iss.entries {
		e := &iss.entries[i]
		if i > 0 {
			previousNumber := iss.entries[i-1].GenerationAt(e.At)
			if continuous[i] && previousNumber > 0 && e.GenerationState != "error" {
				if counted := previousNumber + 1; e.Generation > 0 && e.Generation != counted {
					b.unreadReentry(iss, e.At, fmt.Sprintf("native generation %d and counted generation %d disagree", e.Generation, counted))
					e.Generation, e.GenerationState = 0, "error"
				} else {
					e.Generation = counted
				}
			}
		}
		b.recountMoves(iss, e)
	}
	// The nearest anchor may follow the unnumbered run. Count backward only through the same
	// proved edges, never through a pre-reach gap or a move whose number is not known.
	for i := len(iss.entries) - 2; i >= 0; i-- {
		e, next := &iss.entries[i], &iss.entries[i+1]
		if !continuous[i+1] || e.Generation > 0 || e.GenerationState == "error" || next.Generation == 0 ||
			!b.continuousRuns(iss, e.At, next.At) || slices.ContainsFunc(e.Trees, func(m window.TreeAt) bool {
			return m.Generation > 0 || m.GenerationState != ""
		}) {
			continue
		}
		if next.Generation <= 1 {
			e.GenerationState = "error"
			b.unreadReentry(iss, e.At, "native generation and backward-counted transitions disagree")
		} else {
			e.Generation = next.Generation - 1
		}
	}
	for i := range iss.entries {
		e := &iss.entries[i]
		if e.Generation == 0 && e.GenerationState != "error" {
			e.GenerationState = "unanchored"
			b.unreadReentry(iss, e.At, "unanchored generation: saved history does not cover every status, observation, hand-over, orphan and adoption path")
		}
		for _, moved := range e.Trees {
			if moved.GenerationState == "unanchored" {
				b.unreadReentry(iss, moved.At, "unanchored membership generation: missing continuous issue-subject history")
			}
		}
	}
}

// recountMoves settles each counted membership move of e (a hand-over's or an adopted member's)
// from the number it follows: e's own, or the counted or native move before it. A move with no
// native line takes that number plus one where its edge was continuous (generationMoved stored
// it), and is unanchored otherwise. A native move keeps its number, but where it follows a number
// across a continuous edge and is not that number plus one, the two disagree and it is an error.
// A plain tree move, which a phase or wait line names and which changes no generation, keeps none.
func (b *traceBuilder) recountMoves(iss *issueTrace, e *window.Entry) {
	number := e.Generation
	for j := range e.Trees {
		moved := &e.Trees[j]
		continuous := b.history.edges[moveRef{issue: iss.key, at: moved.At.UnixNano()}]
		switch {
		case moved.GenerationState == "error" || moved.Generation == 0 && moved.GenerationState == "":
		case moved.NativeLines > 0:
			if continuous && number > 0 && moved.Generation != number+1 {
				b.unreadReentry(iss, moved.At, fmt.Sprintf("native membership generation %d and counted generation %d disagree",
					moved.Generation, number+1))
				moved.Generation, moved.GenerationState = 0, "error"
			}
		case continuous && number > 0:
			moved.Generation, moved.GenerationState = number+1, ""
		default:
			moved.Generation, moved.GenerationState = 0, "unanchored"
		}
		if moved.Generation > 0 || moved.GenerationState != "" {
			number = moved.Generation
		}
	}
}

// unreadRunInterval makes the missing transition/generation state reach the
// existing incomplete-input judgements, not only the census's unreadable list.
// A later entry or authoritative exit bounds a span; no work record is removed.
// A leave ends the span of the run's undecided history before it, not what
// follows: each uncertain mark after that leave, such as an undecided re-entry,
// starts a span of its own, which a later leave bounds in turn.
func (b *traceBuilder) unreadRunInterval(iss *issueTrace) {
	marks := slices.Clone(b.history.uncertain[iss.key])
	slices.SortFunc(marks, time.Time.Compare)
	for i, entry := range iss.entries {
		var end time.Time
		if i+1 < len(iss.entries) {
			end = iss.entries[i+1].At
		}
		inRun := func(at time.Time) bool {
			return (i == 0 || !at.Before(entry.At)) && (end.IsZero() || at.Before(end))
		}
		var from time.Time
		if entry.GenerationState != "" {
			from = entry.At
		}
		for _, moved := range entry.Trees {
			if moved.GenerationState != "" && (from.IsZero() || moved.At.Before(from)) {
				from = moved.At
			}
		}
		if j := slices.IndexFunc(marks, inRun); j >= 0 && (from.IsZero() || marks[j].Before(from)) {
			from = marks[j]
		}
		for !from.IsZero() {
			until := end
			bound := func(at time.Time) {
				if !at.Before(from) && (until.IsZero() || at.Before(until)) {
					until = at
				}
			}
			for _, leave := range iss.leaves {
				bound(leave.At)
			}
			for _, linger := range iss.lingers {
				bound(linger.At)
			}
			for _, visit := range iss.visits {
				if visit.out != nil && visit.out.to == PhaseDone {
					bound(visit.out.at)
				}
			}
			// A run hides every other unknown span once a record shows the issue out: a leave,
			// a linger, a move to done, or an unreversed Dispatch exit (sim's leftByRecord). Only
			// a re-entry span stays read there (workflowUnknownAt), so only one covers this span.
			if (until.IsZero() || until.After(from)) && !slices.ContainsFunc(iss.workflow, func(span window.WorkflowSpan) bool {
				return span.State == window.WorkflowUnknown && span.Field == window.WorkflowReentryField &&
					!span.From.After(from) && (span.To.IsZero() || !until.IsZero() && !span.To.Before(until))
			}) {
				iss.workflow = append(iss.workflow, window.WorkflowSpan{From: from, To: until, Generation: entry.Generation,
					State: window.WorkflowUnknown, Field: window.WorkflowReentryField})
			}
			if until.Equal(end) {
				break
			}
			cut, previous := until, from
			from = time.Time{}
			if j := slices.IndexFunc(marks, func(at time.Time) bool { return inRun(at) && at.After(previous) && !at.Before(cut) }); j >= 0 {
				from = marks[j]
			}
		}
	}
	slices.SortStableFunc(iss.workflow, func(a, b window.WorkflowSpan) int { return a.From.Compare(b.From) })
}

// adopted records the generation fact without moving any work, slot, turn or
// pod. Adopt moves every member of the queued root's tree, whereas AdoptMember
// moves only its subject. The subject's number says nothing of another member.
// A carried line moves only the history carry's scoped members, since an issue
// outside the scope reads as without the carry.
// v19.49.1/v19.57.3 workflow/adopt.go:115-164; v20.25.1 :215-274;
// v20.42.5/v22.14.1/v22.16.2 :215-276,331-342.
func (b *traceBuilder) adopted(line RootJoined, at time.Time, carried bool) {
	if line.Msg == "workflow: a queued root joined a live tree" {
		for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
			iss := b.t.issues[key]
			if key != line.Issue && (!carried || b.history.scoped[key]) {
				if entry := iss.entryAt(at); entry != nil && entry.TreeAt(at) == line.Issue {
					b.generationMoved(iss, line.Tree, at, 0, false)
				}
			}
		}
	}
	b.generationMoved(b.issue(line.Issue), line.Tree, at, line.Generation, true)
}

// generationMoved is shared by native adoption and hand-over. readmit changes
// Tree and increments Generation too: v19 admit/admit.go:948-971;
// v20.25.1:1296-1318; v20.42.5:1328-1350; v22.14.1:1336-1358;
// v22.16.2:1344-1366. A number inferred through a gap is never published.
func (b *traceBuilder) generationMoved(iss *issueTrace, tree string, at time.Time, generation uint64, numbered bool) {
	entry := iss.entryAt(at)
	if entry == nil {
		iss.noteTree(tree, at)
		b.parked[iss.key] = generation
		b.unreadReentry(iss, at, fmt.Sprintf("native membership generation %d has no earlier workflow entry", generation))
		return
	}
	index := len(iss.entries) - 1
	for index > 0 && iss.entries[index].At.After(at) {
		index--
	}
	anchor := b.history.numbers[entryRef{issue: iss.key, index: index}]
	from := entry.At
	if !anchor.at.IsZero() {
		from = anchor.at
	}
	// A move after a continuous history is counted from the number before it for now: the
	// entry's, or the move's before it, which are settled only at reconciliation. recountMoves
	// then renumbers the move from the settled number across this edge, marks it unanchored
	// where that number is none or the edge is not continuous, and holds a native move's number
	// to the count it follows on a continuous edge. The edge runs from the latest number before
	// the move: a counted or native move, else the entry's own anchor, else its entry.
	for _, moved := range entry.Trees {
		if (moved.Generation > 0 || moved.GenerationState != "") && moved.At.Before(at) && moved.At.After(from) {
			from = moved.At
		}
	}
	continuous := b.continuousRuns(iss, from, at)
	b.history.edges[moveRef{issue: iss.key, at: at.UnixNano()}] = continuous
	previous := iss.generation()
	state := ""
	if !numbered {
		if continuous && previous > 0 {
			generation = previous + 1
		} else {
			state = "unanchored"
		}
	}
	iss.movedInto(tree, at)
	if len(entry.Trees) == 0 || !entry.Trees[len(entry.Trees)-1].At.Equal(at) {
		entry.Trees = append(entry.Trees, window.TreeAt{At: at, Tree: tree})
	}
	moved := &entry.Trees[len(entry.Trees)-1]
	moved.Generation, moved.GenerationState = generation, state
	if numbered {
		moved.NativeLines = 1
	}
}

// storedTree derives the record's tree at until, not the Dispatch parent then. Native membership
// restarts the proof at its own instant; it resolves earlier possible readmissions and adoptions.
// With no native membership, start at the first recorded todo and derive its parent's stored tree
// by the same rule. A gap or an unresolved event that could change membership ends the proof.
//
// Child-record sources (workflow/engine.go: recordChildUnderLiveTree, recordChild, enterChild):
// v19.49.1 383-414,505-518; v19.57.3 409-440,531-544; v20.25.1 604-644,734-748;
// v20.42.5 611-654,760-774; v22.14.1 633-676,782-796; v22.16.2 638-681,787-801.
// Each reads parent.Tree, checks that root's TreeLive, then stores Tree: root.Tree.
// Older builds: a4afc224 362-393,477-502; e54a89b1/9689e2c5 360-391,475-500;
// 99675809/d44d3a69 351-382,466-491; d9aee5bf/39b51494/b0cc910f/d86f8de8
// 350-381,465-490; 8109a38d 348-379,463-488; 571f729b/cc5dd886 349-380,482-507;
// e614c109 286-317,367-383; 59214edf/7d025708/3bab1a8a 310-341,413-429;
// 356d642d/8298fc71 316-347,419-435.
//
// Only readmit and adoption replace Tree; ReenterChild reads child.Tree. The table above cites
// readmit and adoption at each build. v19 writes inside Adopt (adopt.go:115-145), not moveIntoTree.
// recordObservation does not replace Tree (admit.go: v19 871-893; v20.25.1 1225-1247;
// v20.42.5 1257-1279; v22.14.1 1262-1287; v22.16.2 1273-1295; a4/e54/968/996/d44
// 844-866; d9/39/b0/d86 793-815; 810/571/cc5 791-813; e614/592/7d 575-591;
// 3bab/356/829 578-594). Hand-over and orphan carry use that same readmit (v22.14.1
// admit.go:1172,1188,1215,1336); a reparent is only an opportunity for a later adoption.
func (b *traceBuilder) storedTree(iss *issueTrace, until time.Time, path []string) (string, string) {
	if iss == nil {
		return "", "missing issue record for stored-tree derivation"
	}
	if slices.Contains(path, iss.key) {
		return "", "cyclic stored-tree ancestry at " + iss.key
	}
	path = append(path, iss.key)
	var from time.Time
	tree := ""
	for _, named := range iss.named {
		if !named.At.After(until) {
			from, tree = named.At, named.Tree
		}
	}
	if tree == "" {
		if len(iss.entries) == 0 || iss.entries[0].At.After(until) || len(iss.dispatch) == 0 || iss.dispatch[0].Seq != 1 {
			return "", "missing original child record of " + iss.key
		}
		from = iss.entries[0].At
		if reason := unrecordedBefore(iss, from); reason != "" {
			return "", reason
		}
		ev := observedAt(iss, from)
		if ev == nil || !ev.At.Equal(from) || ev.Issue.Status != "todo" {
			return "", "missing recording observation of " + iss.key
		}
		if _, _, reason := b.history.inForceAt(from, false); reason != "" {
			return "", reason
		}
		if ev.Issue.Parent != "" {
			parentTree, reason := b.storedTree(b.t.issues[ev.Issue.Parent], from, path)
			if reason != "" {
				return "", reason
			}
			live, reason := b.storedTreeLiveAt(iss.key, parentTree, from)
			if reason != "" {
				return "", reason
			}
			if live {
				tree = parentTree
			}
		}
		if tree == "" {
			if ev.Issue.LabelsMissing || !hasLegionLabel(ev.Issue.Labels) {
				return "", "missing root admission at the original record of " + iss.key
			}
			tree = iss.key
		}
	}
	return b.storedTreeSince(iss, tree, from, until, path)
}

// unrecordedBefore says why iss's first entry, at from, is not known to be the daemon's first
// record of it: a gap in the saved sequence up to from, or an earlier todo the daemon may have
// recorded as a child under a live tree (v22.14.1 workflow/engine.go:633-650) with no reader entry
// for it. "" where the saved prefix proves no earlier record.
func unrecordedBefore(iss *issueTrace, from time.Time) string {
	var seq int64
	for _, prior := range iss.dispatch {
		if prior.At.After(from) {
			break
		}
		if prior.Seq != seq+1 {
			return "missing observation sequence before the original record of " + iss.key
		}
		seq = prior.Seq
		if prior.At.Before(from) && prior.Issue != nil && prior.Issue.Status == "todo" {
			return "unestablished earlier child recording of " + iss.key
		}
	}
	return ""
}

// storedTreeSince checks only events after the recording or native observation. A root's
// queued-tree adoption takes its members too; a non-root Dispatch ancestor's reparent does not.
// Missing root history cannot invalidate a native membership observation, but any saved
// adoption candidate of that root after the observation still needs resolution.
func (b *traceBuilder) storedTreeSince(iss *issueTrace, tree string, from, until time.Time, path []string) (string, string) {
	if root := b.t.issues[tree]; root != nil && root != iss {
		if slices.Contains(path, root.key) {
			return "", "cyclic stored-tree ancestry at " + root.key
		}
		rootFrom, rootTree := from, tree
		for _, named := range root.named {
			if named.At.After(from) && !named.At.After(until) {
				rootFrom, rootTree = named.At, named.Tree
			}
		}
		resolved, reason := b.storedTreeSince(root, rootTree, rootFrom, until, append(path, root.key))
		if reason != "" {
			return "", reason
		}
		tree = resolved
	}
	var previous *DispatchEvent
	var seq int64
	for i := range iss.dispatch {
		ev := &iss.dispatch[i]
		if ev.At.After(until) {
			break
		}
		if ev.At.After(from) && seq > 0 && ev.Seq != seq+1 {
			return "", "missing observation sequence in stored-tree history of " + iss.key
		}
		// The orphan resolves the observation at until, but its sequence still fences
		// the preceding history. Do not hide a gap immediately before that observation.
		if ev.At.Equal(until) && ev.At.After(from) {
			break
		}
		seq = ev.Seq
		if ev.Issue == nil {
			continue
		}
		if ev.At.After(from) {
			// A labelled return can readmit an orphan to its own tree, including a daemon
			// hand-over. The native orphan being resolved lies at until and is excluded.
			if tree != iss.key && ev.Issue.Status == "todo" &&
				(ev.Issue.LabelsMissing || hasLegionLabel(ev.Issue.Labels) &&
					(previous == nil || previous.Issue.Status != "todo" || previous.Issue.LabelsMissing ||
						!hasLegionLabel(previous.Issue.Labels) || daemonWrote(ev.Actor, iss.key))) {
				return "", "unresolved re-admission candidate in stored-tree history of " + iss.key
			}
			if ev.Issue.Parent != "" && (previous == nil || previous.Issue.Parent != ev.Issue.Parent ||
				tree == iss.key && ev.Issue.Status == "todo") {
				none, split, disagreement := b.noFormerTreeAt(iss.key, ev.At)
				if disagreement != "" && !split {
					return "", disagreement
				}
				// The six noFormerTree builds also predate adoption (no workflow/adopt.go). Where
				// candidates differ there (split), the stored tree stays tree under both only where
				// an adopting build would leave it too: the new parent's stored tree is tree.
				if !none {
					parentTree, reason := b.storedTree(b.t.issues[ev.Issue.Parent], ev.At, path)
					if reason != "" || parentTree != tree {
						unresolved := "unresolved adoption candidate in stored-tree history of " + iss.key
						if split {
							unresolved += ": " + disagreement
						}
						return "", unresolved
					}
				}
			}
		}
		previous = ev
	}
	for _, mark := range b.history.uncertain[iss.key] {
		if mark.After(from) && mark.Before(until) {
			return "", "unresolved transition in stored-tree history of " + iss.key
		}
	}
	return tree, ""
}

// storedTreeLive reads liveness at the recording instant, not the trace's current closed map.
// These are the same TreeLive distinctions as historicalTreeLive, at the sources in the table.
func (b *traceBuilder) storedTreeLive(tree string, at time.Time, rule historicalRule) (bool, bool) {
	if rule.lifecycleLiveness {
		return b.frozenTreeLive(tree, at)
	}
	root := b.t.issues[tree]
	if root == nil || root.entryAt(at) == nil {
		return false, false
	}
	entry := root.entryAt(at)
	for _, mark := range b.history.uncertain[tree] {
		if !mark.Before(entry.At) && !mark.After(at) {
			return false, false
		}
	}
	if root.visitAt(at) == nil {
		return false, true
	}
	for _, linger := range root.lingers {
		if !linger.At.Before(entry.At) && !linger.At.After(at) {
			return false, true
		}
	}
	if !rule.slotLiveness || root.visitAt(at).phase == PhaseAdmitted {
		return true, true
	}
	var last *slotMove
	for _, moves := range [][]slotMove{b.t.slots, b.buffered} {
		for i := range moves {
			m := &moves[i]
			if m.issue == tree && !m.at.After(at) && (last == nil || !m.at.Before(last.at)) {
				last = m
			}
		}
	}
	if last == nil {
		return false, false
	}
	return last.given, true
}

// storedTreeLiveAt asks every build in force at at (inForceAt) whether tree was live there when the
// daemon recorded issue under it, each under its own TreeLive (storedTreeLive), and says why the
// answer cannot be read, "" where it can: no build read, a liveness some build cannot know, or
// builds whose answers differ. Their whole rules need not agree. Its instant is a Dispatch
// observation's, the child's record, never a native line's.
func (b *traceBuilder) storedTreeLiveAt(issue, tree string, at time.Time) (bool, string) {
	builds, _, reason := b.history.inForceAt(at, false)
	if reason != "" {
		return false, reason
	}
	what := "whether tree " + tree + " is live at the child record"
	live, known := b.storedTreeLive(tree, at, builds[0].rule)
	for _, build := range builds[1:] {
		other, otherKnown := b.storedTreeLive(tree, at, build.rule)
		if known && otherKnown && other != live {
			return false, "candidate builds disagree on " + what + " of " + issue + ": " + inForceNames(builds)
		}
		known = known && otherKnown
	}
	if !known {
		return false, "missing tree liveness at the child record of " + issue
	}
	b.history.agree(issue, at, what, distinctBuilds(builds))
	return live, ""
}

// noFormerTreeAt asks every build in force at at (inForceAt) whether its record keeps no tree an
// issue left (historicalRule.noFormerTree; those builds also predate adoption), and says why the
// answer cannot be read, "" where it can: no build read, or builds whose answers differ, which
// split also reports. Their whole rules need not agree. Its instant is a Dispatch observation's, a
// re-entry's or a reparent's, never a native line's.
func (b *traceBuilder) noFormerTreeAt(issue string, at time.Time) (none, split bool, reason string) {
	builds, _, reason := b.history.inForceAt(at, false)
	if reason != "" {
		return false, false, reason
	}
	none = builds[0].rule.noFormerTree
	for _, build := range builds[1:] {
		if build.rule.noFormerTree != none {
			return false, true, "candidate builds disagree on whether readmit records no former tree of " + issue + ": " +
				inForceNames(builds)
		}
	}
	b.history.agree(issue, at, "whether readmit records no former tree", distinctBuilds(builds))
	return none, false, ""
}
