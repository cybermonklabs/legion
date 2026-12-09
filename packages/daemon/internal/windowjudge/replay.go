package windowjudge

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file wires the rule judge (CheckRules) into the recorded-history replay: the caps the
// replay prepares each snapshot with, the moments it judges, the facts only the record holds at
// each of them (recordFacts), the one rule that reads two moments (judgedAgainOnRecovery), the
// cap's one tail trim at a repository's first judged moment (initialTailTrim), and the account of
// what the judge found (RuleJudgement).

// defaultCaps is the window's configured queue cap of each repository (R26, the deployment's
// DISPATCH_MERGE_WINDOW_QUEUE_CAPS): the replay applies today's window over past facts (R24), so
// these are settings of the replay from its first moment, never recorded history. A repository
// it does not name has no cap. It is read and never written.
var defaultCaps = map[string]uint{"cybermonklabs/legion": 6, "theorem-labs/agent-infra": 10}

// capsNamed reads the caps parameter: none for no cap at all, or owner/name:n entries separated
// by commas, each repository named once with a whole number of at least 1. ObserveWindow refuses
// a name that is no repository the window records.
func capsNamed(text string) (map[string]uint, error) {
	caps := map[string]uint{}
	if text == "none" {
		return caps, nil
	}
	for entry := range strings.SplitSeq(text, ",") {
		repo, value, ok := strings.Cut(entry, ":")
		owner, name, slash := strings.Cut(repo, "/")
		n, err := strconv.ParseUint(value, 10, 32)
		_, twice := caps[repo]
		switch {
		case !ok || !slash || owner == "" || name == "" || strings.Contains(name, "/"):
			return nil, fmt.Errorf("caps %q: %q is no owner/name:n entry", text, entry)
		case err != nil || n == 0:
			return nil, fmt.Errorf("caps %q: the cap %q of %s is no whole number of at least 1", text, value, repo)
		case twice:
			return nil, fmt.Errorf("caps %q names %s twice", text, repo)
		}
		caps[repo] = uint(n)
	}
	return caps, nil
}

// breakBound is sim.MaxRuleBreaks, which a test lowers.
var breakBound = sim.MaxRuleBreaks

// judgement is the rule judge's account of a run: the moments judged (sim.RuleJudgement's
// Moments, Between and Judgements), each predicate's checks and gaps, the known failures by cause
// and the breaks; and, of each repository, the instant judged last and whether each pull request
// gave way there (GaveWay), which the next moment reads (judgedAgainOnRecovery).
type judgement struct {
	moments, between, judgements int
	checked                      map[string]int
	unjudged                     map[Unjudged]int
	known                        map[Cause]int
	breaks                       []sim.RuleBreak
	last                         map[string]time.Time
	gave                         map[string]map[int]bool
}

func newJudgement() *judgement {
	return &judgement{
		checked: map[string]int{}, unjudged: map[Unjudged]int{}, known: map[Cause]int{},
		breaks: []sim.RuleBreak{}, last: map[string]time.Time{}, gave: map[string]map[int]bool{},
	}
}

// catchUp judges each moment of q's repository that fell after its last judged moment and before
// at, the step's own moment (between). Only a step changes the run's queue, so the queue stood
// over those moments as q holds it, and no pull request waited to enter: those waiting at at ask
// at at. Each pull request is read at the record moment its work reached at each moment
// (pullsAt). No row is kept of such a moment: rows are the entry steps'.
func (r *Rule) catchUp(q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time) {
	moments, err := r.between(q.Repo, at)
	if err != nil {
		r.err = err
		return
	}
	if len(moments) == 0 {
		return
	}
	stood := sim.Queue{Repo: q.Repo, Entries: q.Entries, Settings: q.Settings, Record: q.Record}
	for _, m := range moments {
		then, err := pullsAt(q.Record, pulls, m)
		if err != nil {
			r.err = fmt.Errorf("judge %s at %s: %w", q.Repo, m.UTC().Format(time.RFC3339Nano), err)
			return
		}
		in, _ := r.snapshot(stood, then, seen, m)
		evaluation, answers := r.evaluate(in, m)
		if r.err == nil {
			r.judgeRules(in, evaluation, answers, m, true, true)
		}
		if r.err != nil {
			return
		}
	}
}

// between is the recorded moments of repo after its last judged moment and before at, in time
// order: where the repository has no judged moment yet, the replay's first moment (the window's
// start) and those after it; each merge boundary and complete read the feed records
// (windowfeed's Transitions); and each moment R8's give-way begins after a complete read
// (giveWayStarts). None lies past the feed's reach. Each moment is judged once, so their number
// is bounded by the record's base commits, merges, closes and twice its reads, and one.
func (r *Rule) between(repo string, at time.Time) ([]time.Time, error) {
	end := at
	if end.After(r.reachEnd) {
		end = r.reachEnd
	}
	start, judged := r.judged.last[repo]
	var moments []time.Time
	if !judged {
		start = r.from
		if r.from.Before(at) {
			moments = append(moments, r.from.UTC())
		}
	}
	if !end.After(start) {
		return moments, nil
	}
	recorded, err := r.feeds[repo].Transitions(repo, start, end)
	if err != nil {
		return nil, err
	}
	moments = append(moments, recorded...)
	moments = append(moments, giveWayStarts(r.reads[repo], start, end)...)
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.CompactFunc(moments, time.Time.Equal)
	return slices.DeleteFunc(moments, func(m time.Time) bool { return !m.Before(at) }), nil
}

// giveWayStarts is each moment in (start, end] at which R8's give-way begins after a complete
// read of reads: the first instant past readGap after a read that no later read comes by, as the
// evaluator itself reaches it (its giveWayAt).
func giveWayStarts(reads []time.Time, start, end time.Time) []time.Time {
	var starts []time.Time
	for i, read := range reads {
		begins := read.Add(readGap + time.Nanosecond)
		if i+1 < len(reads) && !reads[i+1].After(begins) {
			continue
		}
		if begins.After(start) && !begins.After(end) {
			starts = append(starts, begins.UTC())
		}
	}
	return starts
}

// pullsAt is pulls, the pull requests of record as the run reads them at a step, as they stood at
// an earlier moment m between the run's last step and that one: each at the head the record shows
// at the record moment its work reached at m (QueuePull.Reached), as the run reads a head, and
// with its rank, merge and predecessors as they stood, since only a step changes them. A pull
// request's work that the run moved between m and the step reads by its clock after the move.
// Queue.Pulls answers the record's pull requests in the record's order.
func pullsAt(record *window.Repository, pulls []sim.QueuePull, m time.Time) ([]sim.QueuePull, error) {
	var recorded []window.PullRequest
	if record != nil {
		recorded = record.PullRequests
	}
	if len(pulls) != len(recorded) {
		return nil, fmt.Errorf("the run reads %d pull requests and the record holds %d, so their heads at a moment between two steps cannot be read",
			len(pulls), len(recorded))
	}
	then := slices.Clone(pulls)
	for i := range then {
		then[i].Head = recorded[i].HeadAt(then[i].Reached(m))
	}
	return then, nil
}

// evaluate is judge's evaluation of in at at, as a faulty evaluator a test planted returns it
// (plant), and the directional answers it read.
func (r *Rule) evaluate(in bridge.SnapshotInput, at time.Time) (bridge.Evaluation, bridge.Answers) {
	evaluation, answers := r.judge(in, at)
	if r.err == nil && r.plant != nil {
		evaluation = r.plant(in, at, evaluation)
	}
	return evaluation, answers
}

// judgeRules judges e, the evaluation of in at at, against the merge window's rules (CheckRules)
// and against the give-way of the repository's last judged moment (judgedAgainOnRecovery), with
// the facts only the record holds at at (recordFacts), the repository's cap and the evaluator's
// rank as the probe found it; at the repository's first judged moment it judges the cap's tail
// trim too (initialTailTrim). fresh says at is an instant of the repository not judged before,
// and between that it fell between two steps.
func (r *Rule) judgeRules(in bridge.SnapshotInput, e bridge.Evaluation, answers bridge.Answers, at time.Time, fresh, between bool) {
	j := r.judged
	_, judgedBefore := j.last[in.Repo]
	j.judgements++
	if fresh {
		j.moments++
		j.last[in.Repo] = at
	}
	if between {
		j.between++
	}
	record, blocked := r.recordFacts(in, at)
	judged := in
	if len(blocked) > 0 {
		judged.Issues = maps.Clone(in.Issues)
		maps.Copy(judged.Issues, blocked)
	}
	input := RuleInput{
		Snapshot: judged, Evaluation: e, Answers: answers, Now: at, QueueCap: r.caps[in.Repo], Record: record, Base: r.base,
	}
	if !judgedBefore {
		r.count(initialTailTrim(input))
	}
	r.count(CheckRules(input))
	if r.err == nil {
		r.count(judgedAgainOnRecovery(j.gave[in.Repo], input))
	}
	j.gave[in.Repo] = GaveWay(input)
}

// initialTailTrim (R26): the cap's one removal of the queue's tail, which the replay applies once,
// at its first moment, where a cap first applies to a queue that holds more entries than it. in is
// a repository's first judged moment. A repository with no cap has no trim. An observer changes no
// entry of the run's queue, and only a step of the run admits one, so at that moment the run's
// queue holds no entry and the trim has nothing to remove: checked. A queue that holds entries then
// was trimmed by nobody, so whether its tail is the one the cap leaves is not shown (gapTailTrim).
func initialTailTrim(in RuleInput) RuleReport {
	const rule, predicate = "R26", "initialTailTrim"
	report := RuleReport{Checked: map[string]int{}, Unjudged: map[Unjudged]int{}}
	switch {
	case in.QueueCap == 0:
	case len(in.Snapshot.Queue) == 0:
		report.Checked[rule+" "+predicate]++
	default:
		report.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: gapTailTrim}]++
	}
	return report
}

// count adds one moment's report to the account. Each break is kept whole; one past breakBound
// sets r.err, which stops the run rather than dropping a break.
func (r *Rule) count(report RuleReport) {
	j := r.judged
	for key, n := range report.Checked {
		j.checked[key] += n
	}
	for gap, n := range report.Unjudged {
		j.unjudged[gap] += n
	}
	for cause, known := range report.Known {
		j.known[cause] += len(known)
	}
	for _, b := range report.Breaks {
		at := b.At.UTC().Format(time.RFC3339Nano)
		if len(j.breaks) >= breakBound {
			r.err = fmt.Errorf("rule breaks reached their bound of %d at %s %s: a run keeps no more breaks and drops none",
				breakBound, b.Repo, at)
			return
		}
		j.breaks = append(j.breaks, sim.RuleBreak{
			Rule: b.Rule, Predicate: b.Predicate, Repo: b.Repo, At: at, Head: b.Head, PullRequest: b.Pull, Holder: b.Holder, Line: b.Line,
		})
	}
}

// RuleJudgement is the rule judge's account of the run, nil before ObserveWindow: the probe's
// rank and whether it proves full conformance, each observed repository's cap, the moments
// judged, each predicate's checks and gaps in the order of their rules, each known cause the
// evaluator's rank has with its count, and every break.
func (r *Rule) RuleJudgement() *sim.RuleJudgement {
	j := r.judged
	if j == nil {
		return nil
	}
	out := &sim.RuleJudgement{
		Base: sim.RankBase{
			CrossProject: r.base.CrossProject, BoardFirst: r.base.BoardFirst, TieBreak: r.base.TieBreak, BlockedBy: r.base.BlockedBy,
		},
		OneRank: r.base.OneRank(), FullConformance: r.base.OneRank(),
		Caps:    []sim.QueueCapSetting{},
		Moments: j.moments, Between: j.between, Judgements: j.judgements,
		Checked: []sim.RuleCheck{}, Unjudged: []sim.RuleGap{}, Known: []sim.KnownCause{},
		Breaks: slices.Clone(j.breaks), BreakBound: breakBound,
	}
	for _, repo := range slices.Sorted(maps.Keys(r.feeds)) {
		out.Caps = append(out.Caps, sim.QueueCapSetting{Repo: repo, Cap: r.caps[repo]})
	}
	for key, n := range j.checked {
		rule, predicate, _ := strings.Cut(key, " ")
		out.Checked = append(out.Checked, sim.RuleCheck{Rule: rule, Predicate: predicate, Count: n})
	}
	slices.SortFunc(out.Checked, func(a, b sim.RuleCheck) int {
		return cmp.Or(ruleOrder(a.Rule, b.Rule), cmp.Compare(a.Predicate, b.Predicate))
	})
	for gap, n := range j.unjudged {
		out.Unjudged = append(out.Unjudged, sim.RuleGap{Rule: gap.Rule, Predicate: gap.Predicate, Reason: gap.Reason, Count: n})
	}
	slices.SortFunc(out.Unjudged, func(a, b sim.RuleGap) int {
		return cmp.Or(ruleOrder(a.Rule, b.Rule), cmp.Compare(a.Predicate, b.Predicate), cmp.Compare(a.Reason, b.Reason))
	})
	for _, cause := range r.base.Lacks() {
		out.Known = append(out.Known, sim.KnownCause{Cause: string(cause), Count: j.known[cause]})
	}
	return out
}

// ruleOrder orders two rules of the spec by their numbers, R3 before R25.
func ruleOrder(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
}

// judgedAgainOnRecovery (R8): "When its reads come back, it judges every head again." At a moment
// whose repository's last complete read, a read the record holds, is within readGap, each pull
// request of the snapshot that gave way at the repository's last judged moment (gave, GaveWay's
// answer there) has a verdict of its own again, and does not give way. A pull request that left
// the snapshot has no head to judge. The rule reads two moments, which CheckRules, of one moment,
// cannot.
func judgedAgainOnRecovery(gave map[int]bool, in RuleInput) RuleReport {
	const rule, predicate = "R8", "judgedAgainOnRecovery"
	report := RuleReport{Checked: map[string]int{}}
	read := in.Snapshot.ReadAt
	if len(gave) == 0 || !in.Record.ReadTimesRecorded || read == nil || in.Now.Sub(*read) > readGap {
		return report
	}
	heads := make(map[int]string, len(in.Snapshot.PullRequests))
	for _, p := range in.Snapshot.PullRequests {
		if _, held := heads[p.Number]; !held {
			heads[p.Number] = p.Head
		}
	}
	verdicts := map[int]bridge.PullRequestVerdict{}
	for _, h := range in.Evaluation.Heads {
		for _, v := range h.PullRequests {
			if _, held := verdicts[v.Number]; !held && v.Kind != bridge.MergeGroup {
				verdicts[v.Number], heads[v.Number] = v, h.Head
			}
		}
	}
	readText := read.UTC().Format(time.RFC3339)
	for _, n := range slices.Sorted(maps.Keys(gave)) {
		head, inSnapshot := heads[n]
		if !gave[n] || !inSnapshot {
			continue
		}
		report.Checked[rule+" "+predicate]++
		v, held := verdicts[n]
		var line string
		switch {
		case !held:
			line = fmt.Sprintf("#%d gave way, and the repository was read in full again at %s, yet the evaluation gives #%d no verdict", n, readText, n)
		case v.Kind == bridge.GivesWay:
			line = fmt.Sprintf("#%d at %s still gives way, though the repository was read in full again at %s, within 15 minutes", n, short(head), readText)
		default:
			continue
		}
		report.Breaks = append(report.Breaks, RuleBreak{Rule: rule, Predicate: predicate, Repo: in.Snapshot.Repo, At: in.Now, Head: head, Pull: n, Line: line})
	}
	return report
}

// blockLink is one recorded blocked_by link from its blocker's side: the issue whose start waits
// on the blocker, over the span [from, to) it stands, where a zero to stands to the end of the
// window's reach (window.BlockLink).
type blockLink struct {
	waiter   string
	from, to time.Time
}

// blockingOf is the blocked_by links of issues, each from its blocker's side, by the blocker's key.
func blockingOf(issues map[string]*window.Issue) map[string][]blockLink {
	blocking := map[string][]blockLink{}
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		if issue := issues[key]; issue != nil {
			for _, link := range issue.BlockedBy {
				blocking[link.Blocker] = append(blocking[link.Blocker], blockLink{waiter: key, from: link.From, to: link.To})
			}
		}
	}
	return blocking
}

// recordFacts is what only the record holds of in's moment at (RecordFacts), read beside the feed
// at that same moment, and the facts at at of each issue an issue of in blocks that in does not
// hold, whose rank R19's raise reads. The record's blocked_by links are the links of the issues
// the window holds (window.Issue.BlockedBy), each standing over [From, To). From the issues of in
// it follows each link standing at at from its blocker to the issue it blocks, and on from that
// issue: a blocker is an unfinished start prerequisite where its latest Dispatch status at or
// before at is not done, as the simulator reads a blocker it runs no work of. BlockedByRead is
// true unless a blocker it reaches, with a link standing at at, is no issue of the window or has
// no status recorded by at: then whether it is unfinished is not read. An issue it blocks whose
// project, board rank and resolved priority the record does not hold by at stays out of the
// facts, which leaves its raise a gap of the judge's. ReadTimesRecorded is whether the record
// holds complete reads of in's repository, from which the snapshot read its read clock.
func (r *Rule) recordFacts(in bridge.SnapshotInput, at time.Time) (RecordFacts, map[string]bridge.IssueFacts) {
	facts := RecordFacts{BlockedByRead: true, ReadTimesRecorded: len(r.reads[in.Repo]) > 0}
	var blocked map[string]bridge.IssueFacts
	next := slices.Sorted(maps.Keys(in.Issues))
	reached := make(map[string]bool, len(next))
	for _, key := range next {
		reached[key] = true
	}
	for len(next) > 0 {
		blocker := next[0]
		next = next[1:]
		var waiters []string
		for _, link := range r.blocking[blocker] {
			if !link.from.After(at) && (link.to.IsZero() || at.Before(link.to)) {
				waiters = append(waiters, link.waiter)
			}
		}
		if len(waiters) == 0 {
			continue
		}
		done, known := r.doneAt(blocker, at)
		if !known {
			facts.BlockedByRead = false
			continue
		}
		if done {
			continue
		}
		for _, waiter := range waiters {
			if facts.BlockedBy == nil {
				facts.BlockedBy = map[string][]string{}
			}
			facts.BlockedBy[waiter] = append(facts.BlockedBy[waiter], blocker)
			if reached[waiter] {
				continue
			}
			reached[waiter] = true
			next = append(next, waiter)
			if issue, held := issueFactsAt(r.issues[waiter], at); held {
				if blocked == nil {
					blocked = map[string]bridge.IssueFacts{}
				}
				blocked[waiter] = issue
			}
		}
	}
	return facts, blocked
}

// doneAt is whether the record shows the issue key done at at, by its latest Dispatch status at
// or before at, and whether it shows a status of it by then at all.
func (r *Rule) doneAt(key string, at time.Time) (done, known bool) {
	issue := r.issues[key]
	if issue == nil {
		return false, false
	}
	var since time.Time
	status := ""
	for _, s := range issue.Status {
		if !s.At.After(at) && (!known || !s.At.Before(since)) {
			since, status, known = s.At, s.Status, true
		}
	}
	return status == "done", known
}

// issueFactsAt is what the record holds of issue at at as a snapshot reads an issue's facts
// (issueFacts): its project, its latest board rank and its latest resolved priority by then, and
// false where one of the three is not recorded by then or a priority is no P<n>.
func issueFactsAt(issue *window.Issue, at time.Time) (bridge.IssueFacts, bool) {
	if issue == nil || issue.Project == "" {
		return bridge.IssueFacts{}, false
	}
	facts := bridge.IssueFacts{Project: issue.Project}
	var rankAt, priorityAt time.Time
	ranked, resolved, priority := false, false, ""
	for _, value := range issue.Rank {
		if !value.At.After(at) && (!ranked || !value.At.Before(rankAt)) {
			facts.Rank, rankAt, ranked = value.Rank, value.At, true
		}
	}
	for _, value := range issue.ResolvedPriority {
		if !value.At.After(at) && (!resolved || !value.At.Before(priorityAt)) {
			priority, priorityAt, resolved = value.Priority, value.At, true
		}
	}
	if !ranked || !resolved {
		return bridge.IssueFacts{}, false
	}
	if priority != "" {
		number, err := strconv.Atoi(strings.TrimPrefix(priority, "P"))
		if err != nil {
			return bridge.IssueFacts{}, false
		}
		facts.Priority = &number
	}
	return facts, true
}
