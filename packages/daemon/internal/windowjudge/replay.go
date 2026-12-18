package windowjudge

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file wires the rule judge (CheckRules) into the recorded-history replay: the caps the
// replay prepares each snapshot with, the moments it judges, at the steps of the queue and once
// the run has ended (ObserveEnd), the facts only the record holds at each of them (recordFacts),
// the one rule that reads two moments (judgedAgainOnRecovery), the cap's one tail trim at
// first known enforcement (initialTailTrim), and the account of what the judge found
// (RuleJudgement).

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
// Moments, Between, AfterSteps and Judgements), each predicate's checks and gaps, the known
// failures by cause and the breaks; and, of each repository, the instant judged last, whether
// each pull request gave way there (GaveWay), which the next moment reads
// (judgedAgainOnRecovery), and each pull request's work clock as the last step that read the pull
// requests left it (clocks), which the moments after that step read (pullsAt).
type judgement struct {
	moments, between, after, judgements int

	checked  map[string]int
	unjudged map[Unjudged]int
	known    map[Cause]int
	breaks   []sim.RuleBreak
	last     map[string]time.Time
	gave     map[string]map[int]bool
	clocks   map[string][]workClock
	enforced map[string]bool // the cap's first known enforcement has been judged
}

func newJudgement() *judgement {
	return &judgement{
		checked: map[string]int{}, unjudged: map[Unjudged]int{}, known: map[Cause]int{},
		breaks: []sim.RuleBreak{}, last: map[string]time.Time{}, gave: map[string]map[int]bool{},
		clocks:   map[string][]workClock{},
		enforced: map[string]bool{},
	}
}

// momentPlace is where a judged moment stands among its repository's queue steps: at a step
// (atStep), a recorded moment judged before a step (betweenSteps), or a recorded moment judged
// once the run's loop had ended (afterSteps).
type momentPlace uint8

const (
	atStep momentPlace = iota
	betweenSteps
	afterSteps
)

// ObserveEnd judges, once the run's loop has ended, the moments of each observed repository after
// its last judged moment up to end, the end of the window's reach, end itself included
// (catchUp): the recorded moments after its last step, and, of a repository whose queue never
// stepped, every moment from the replay's first, its queue empty. The queue stood as the run left
// it, and each pull request is read by its work clock now where that clock places it, else by
// the clock the repository's last step left it, else not at all (pullsAt).
func (r *Rule) ObserveEnd(queues []sim.Queue, end time.Time) {
	if r.feeds == nil || r.err != nil {
		return
	}
	for _, q := range queues {
		if !r.observes(q.Repo) || r.feeds[q.Repo] == nil {
			continue
		}
		var pulls []sim.QueuePull
		if q.Pulls != nil {
			pulls = q.Pulls()
		}
		r.catchUp(q, pulls, r.seen[q.Repo], end, afterSteps)
		if r.err != nil {
			return
		}
	}
}

// catchUp judges the recorded moments of q's repository after its last judged moment (between):
// at a step (place betweenSteps), those before at, the step's own moment; once the run's loop has
// ended (place afterSteps, ObserveEnd), those up to at, the end of the window's reach, at itself
// included. Only a step changes the run's queue, so the queue stood over those moments as q holds
// it, and no pull request waited to enter: those waiting at a step ask at the step. Each pull
// request is read at the record moment its work reached at each moment, by the work clock it has
// now or the one the repository's last step left it, and not at all where neither places it
// (pullsAt). No row is kept of such a moment: rows are the entry steps'.
func (r *Rule) catchUp(q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time, place momentPlace) {
	moments, err := r.between(q.Repo, at, place == afterSteps)
	if err != nil {
		r.err = err
		return
	}
	if len(moments) == 0 {
		return
	}
	prev := r.judged.clocks[q.Repo]
	stood := sim.Queue{Repo: q.Repo, Entries: q.Entries, Settings: q.Settings, Record: q.Record}
	for _, m := range moments {
		then, unread, err := pullsAt(q.Record, pulls, prev, m)
		if err != nil {
			r.err = fmt.Errorf("judge %s at %s: %w", q.Repo, m.UTC().Format(time.RFC3339Nano), err)
			return
		}
		in, _ := r.snapshot(stood, then, seen, m, unread)
		evaluation, answers := r.evaluate(in, m, place)
		if r.err == nil {
			r.judgeRules(in, evaluation, answers, m, true, place)
		}
		if r.err != nil {
			return
		}
	}
}

// between is the recorded moments of repo after its last judged moment and before at, or up to at
// and at itself where through is set, in time order: where the repository has no judged moment
// yet, the replay's first moment (the window's start) and those after it; each merge boundary and
// complete read the feed records (windowfeed's Transitions); and each moment R8's give-way begins
// after a complete read (giveWayStarts). None lies past the feed's reach. Each moment is judged
// once, so over a run their number is bounded, for each repository, by the record's base commits,
// merges and closes, twice its complete reads (each read and the give-way start after it), the
// replay's first moment and the end of the window's reach.
func (r *Rule) between(repo string, at time.Time, through bool) ([]time.Time, error) {
	end := at
	if end.After(r.reachEnd) {
		end = r.reachEnd
	}
	start, judged := r.judged.last[repo]
	var moments []time.Time
	if !judged {
		start = r.from
		if r.from.Before(at) || through && r.from.Equal(at) {
			moments = append(moments, r.from.UTC())
		}
	}
	if through && at.After(start) && !at.After(r.reachEnd) {
		moments = append(moments, at.UTC())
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
	return slices.DeleteFunc(moments, func(m time.Time) bool { return m.After(at) || !through && m.Equal(at) }), nil
}

// giveWayStarts is each moment in (start, end] at which R8's give-way begins after a complete
// read of reads, which stand in time order: the first instant past readGap after a read that no
// later read comes by, as the evaluator itself reaches it (its giveWayAt). A read before start
// less readGap begins its give-way at or before start, so the walk starts at the first read at or
// after it (sort.Search) and stops at the first whose give-way would begin past end.
func giveWayStarts(reads []time.Time, start, end time.Time) []time.Time {
	var starts []time.Time
	first := sort.Search(len(reads), func(i int) bool { return !reads[i].Before(start.Add(-readGap)) })
	for i := first; i < len(reads); i++ {
		begins := reads[i].Add(readGap + time.Nanosecond)
		if begins.After(end) {
			break
		}
		if i+1 < len(reads) && !reads[i+1].After(begins) {
			continue
		}
		if begins.After(start) {
			starts = append(starts, begins.UTC())
		}
	}
	return starts
}

// workClock is a pull request's work clock as the run read it at a step: sim.QueuePull's WorkAt,
// WorkSince and WorkStops, its WorkStill being a zero WorkSince.
type workClock struct{ at, since, stops time.Time }

// clockOf is p's work clock.
func clockOf(p sim.QueuePull) workClock {
	return workClock{at: p.WorkAt, since: p.WorkSince, stops: p.WorkStops}
}

// equal is whether c and d are one clock.
func (c workClock) equal(d workClock) bool {
	return c.at.Equal(d.at) && c.since.Equal(d.since) && c.stops.Equal(d.stops)
}

// reached is the record moment work on clock c has reached at the run's moment m
// (sim.QueuePull.Reached).
func (c workClock) reached(m time.Time) time.Time {
	return sim.QueuePull{WorkAt: c.at, WorkSince: c.since, WorkStops: c.stops}.Reached(m)
}

// clocksOf is the work clock of each of pulls, in their order, kept in keep's array.
func clocksOf(keep []workClock, pulls []sim.QueuePull) []workClock {
	keep = keep[:0]
	for _, p := range pulls {
		keep = append(keep, clockOf(p))
	}
	return keep
}

// pullsAt is pulls, the pull requests of record as the run reads them at a later moment (a step,
// or the run's end), as they stood at an earlier moment m after the last step that read them;
// prev is each one's work clock as that step left it, nil where no step read them. Each stands
// at the head the record shows at the record moment its work reached at m, as the run reads a
// head, and with its rank, merge and predecessors as they stood, since only a step changes them.
// A pull request whose facts stand at the run's own moment (WorkAt zero) reads m itself. Another's
// work clock may have changed since prev. Its clock now reads m where it equals prev's, and where
// m is at or after the moment the clock now took effect from (a non-zero WorkSince). Before that
// moment prev's clock reads m where it brings the work, at that moment, to where the clock now
// starts from: one change, at that moment. Otherwise the moment of the change is not known, and
// unread names the pull request, whose head at m is then not read, and never taken as current.
// Queue.Pulls answers the record's pull requests in the record's order.
func pullsAt(record *window.Repository, pulls []sim.QueuePull, prev []workClock, m time.Time) ([]sim.QueuePull, map[int]bool, error) {
	var recorded []window.PullRequest
	if record != nil {
		recorded = record.PullRequests
	}
	if len(pulls) != len(recorded) {
		return nil, nil, fmt.Errorf("the run reads %d pull requests and the record holds %d, so their heads at a moment between two steps cannot be read",
			len(pulls), len(recorded))
	}
	if len(prev) != len(pulls) {
		prev = nil
	}
	then := slices.Clone(pulls)
	var unread map[int]bool
	for i := range then {
		p := &then[i]
		switch {
		case p.WorkAt.IsZero(), prev != nil && prev[i].equal(clockOf(*p)), !p.WorkSince.IsZero() && !m.Before(p.WorkSince):
		case prev != nil && !p.WorkSince.IsZero() && prev[i].reached(p.WorkSince).Equal(p.WorkAt):
			p.WorkAt, p.WorkSince, p.WorkStill, p.WorkStops = prev[i].at, prev[i].since, prev[i].since.IsZero(), prev[i].stops
		default:
			if unread == nil {
				unread = map[int]bool{}
			}
			unread[p.Number] = true
		}
		p.Head = recorded[i].HeadAt(p.Reached(m))
	}
	return then, unread, nil
}

// evaluate is judge's evaluation of in at at, a moment at place, as a faulty evaluator a test
// planted returns it (plant), and the directional answers it read.
func (r *Rule) evaluate(in bridge.SnapshotInput, at time.Time, place momentPlace) (bridge.Evaluation, bridge.Answers) {
	evaluation, answers := r.judge(in, at, place != atStep)
	if r.err == nil && r.plant != nil {
		evaluation = r.plant(in, at, evaluation)
	}
	return evaluation, answers
}

// judgeRules judges e, the evaluation of in at at, against the merge window's rules (CheckRules)
// and against the give-way of the repository's last judged moment (judgedAgainOnRecovery), with
// the facts only the record holds at at (recordFacts), the repository's cap and the evaluator's
// rank as the probe found it; at first known cap enforcement it judges the one tail
// trim too (initialTailTrim). fresh says at is an instant of the repository not judged before,
// and place where it stands among the repository's steps. It answers the scene of the moment as it
// judged it, which the merge lister reads at an entry step (list).
func (r *Rule) judgeRules(in bridge.SnapshotInput, e bridge.Evaluation, answers bridge.Answers, at time.Time, fresh bool, place momentPlace) *scene {
	j := r.judged
	j.judgements++
	if fresh {
		j.moments++
		j.last[in.Repo] = at
	}
	switch place {
	case betweenSteps:
		j.between++
	case afterSteps:
		j.after++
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
	s := newScene(input)
	if !j.enforced[in.Repo] && input.QueueCap > 0 {
		r.count(initialTailTrim(input))
		if capRequirement(in) == yes {
			j.enforced[in.Repo] = true
		}
	}
	r.count(checkScene(s))
	if r.err == nil {
		r.count(judgedAgainOnRecovery(j.gave[in.Repo], input))
	}
	j.gave[in.Repo] = GaveWay(input)
	return s
}

// initialTailTrim judges R26's one trim at first known enforcement, not replay start.
// An observer removes no entry: an empty queue proves nothing needed removal, while a
// nonempty queue leaves the trim unjudged. Unknown required checks do not start enforcement.
func initialTailTrim(in RuleInput) RuleReport {
	const rule, predicate = "R26", "initialTailTrim"
	report := RuleReport{Checked: map[string]int{}, Unjudged: map[Unjudged]int{}}
	switch {
	case in.QueueCap == 0:
	case capRequirement(in.Snapshot) == maybe:
		report.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: gapRequiredChecks}]++
	case capRequirement(in.Snapshot) == no:
	case len(in.Snapshot.Queue) == 0:
		report.Checked[rule+" "+predicate]++
	default:
		report.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: gapTailTrim}]++
	}
	return report
}

// count adds one moment's report to the account. Each break is kept whole; one past breakBound
// sets r.err, which refuses the run, naming the bound, rather than drop a break.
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
			r.err = fmt.Errorf("rule breaks reached their bound of %d at %s %s: the run is refused rather than keep more or drop one",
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
		Base:    sim.RankBase(r.base),
		OneRank: r.base.OneRank(), FullConformance: r.base.OneRank(),
		Caps:    []sim.QueueCapSetting{},
		Moments: j.moments, Between: j.between, AfterSteps: j.after, Judgements: j.judgements,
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
// cannot. Where the record holds no complete-read times, when the reads come back is not known:
// a gap at every moment, never a pass.
func judgedAgainOnRecovery(gave map[int]bool, in RuleInput) RuleReport {
	const rule, predicate = "R8", "judgedAgainOnRecovery"
	report := RuleReport{Checked: map[string]int{}, Unjudged: map[Unjudged]int{}}
	if !in.Record.ReadTimesRecorded {
		report.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: gapReadTimes}]++
		return report
	}
	read := in.Snapshot.ReadAt
	if len(gave) == 0 || read == nil || in.Now.Sub(*read) > readGap {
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
// before at is not done, as the simulator reads a blocker it runs no work of. A blocker it
// reaches, with a link standing at at, that is no issue of the window or has no status recorded
// by at is in UnreadBlockers: whether it is unfinished is not read, and the walk goes no further
// from it. BlockedByRead is true: the replay reads the record's links. Missing issue metadata
// remains in a raw issue record so the judge can name the uncertainty. ReadTimesRecorded says
// whether the repository's complete-read clock is recorded.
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
			if facts.UnreadBlockers == nil {
				facts.UnreadBlockers = map[string]bool{}
			}
			facts.UnreadBlockers[blocker] = true
			continue
		}
		if done {
			continue
		}
		for _, waiter := range waiters {
			if done, known := r.doneAt(waiter, at); known && done {
				continue
			}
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
	return status == "done", known && status != ""
}

// issueFactsAt reads raw Dispatch facts at at. Missing fields retain an issue record rather
// than turning it into a nonexistent issue. Creation is the immutable detail fact only.
func issueFactsAt(issue *window.Issue, at time.Time) (bridge.IssueFacts, bool) {
	if issue == nil {
		return bridge.IssueFacts{}, false
	}
	facts := bridge.IssueFacts{Project: issue.Project, CreatedAt: issue.Created}
	// Legacy hand-written windows use a nonnil link slice for a known set.
	// A recorded course overrides that convention, including before its first step.
	linksRead := issue.BlockedBy != nil
	if len(issue.BlockedByReads) > 0 {
		linksRead = false
		var readAt time.Time
		for _, step := range issue.BlockedByReads {
			if !step.From.After(at) && !step.From.Before(readAt) {
				linksRead, readAt = step.Read, step.From
			}
		}
	}
	if linksRead {
		facts.BlockedBy = []string{}
		for _, link := range issue.BlockedBy {
			if !link.From.After(at) && (link.To.IsZero() || at.Before(link.To)) {
				facts.BlockedBy = append(facts.BlockedBy, link.Blocker)
			}
		}
		slices.Sort(facts.BlockedBy)
		facts.BlockedBy = slices.Compact(facts.BlockedBy)
	}
	var rankAt, priorityAt, statusAt time.Time
	for _, value := range issue.Rank {
		if !value.At.After(at) && !value.At.Before(rankAt) {
			facts.Rank, rankAt = value.Rank, value.At
		}
	}
	for _, value := range issue.Status {
		if !value.At.After(at) && !value.At.Before(statusAt) {
			facts.Status, statusAt = value.Status, value.At
		}
	}
	for _, value := range issue.ResolvedPriority {
		if value.At.After(at) || value.At.Before(priorityAt) {
			continue
		}
		priorityAt, facts.Priority = value.At, nil
		if value.Priority != "" {
			number, err := strconv.Atoi(strings.TrimPrefix(value.Priority, "P"))
			if err == nil {
				facts.Priority = &number
			}
		}
	}
	return facts, true
}
