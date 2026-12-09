// Package windowjudge observes recorded queue entries with the merge window's own rules.
// It uses the public mergewindowreplay bridge, queueCap 0 (no cap), and review mode.
// GitHubRule alone changes the queue; missing observations remain unread.
package windowjudge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
)

// Rule observes all subjects immediately before each recorded stay enters the run's queue.
// Queue heads come from actual run entries. Other pull facts are read at each pull's Reached
// moment, and repository facts at the entry moment. BuildSnapshot derives delivery rank.
// Captured clones are read only by canonical local executors in owned scratch.
// It keeps the entering pull request's own verdict and counts every other verdict by kind.
// A non-nil repos observes only those repositories; the queue of every repository still runs.
type Rule struct {
	github        *queue.GitHubRule
	repos         []string
	feeds         map[string]*windowfeed.Feed
	gaps          map[string]*gaps
	created       map[string]map[int]time.Time
	seen          map[string]map[int]enteredHead
	from          time.Time
	reachStart    time.Time
	reachEnd      time.Time
	verdicts      []sim.EntryVerdict
	others        map[string]int
	err           error
	readers       map[string]*gitReader
	scratchParent string
}

type projectedPull struct {
	headSHA, recordedBase string
	open                  *bool
	merged                *time.Time
	issueKey              string
	issueFacts            *bridge.IssueFacts
	missing               []windowfeed.Missing
}

type gitReader struct {
	executor  *bridge.LocalExecutor
	carry     map[bridge.CarryQuestion]bridge.ForwardMergeAnswer
	conflicts bridge.Answers
}

type enteredHead struct {
	head string
	at   time.Time
}

var (
	_ sim.WindowObserver  = (*Rule)(nil)
	_ sim.GitDirsObserver = (*Rule)(nil)
	_ sim.EntryObserver   = (*Rule)(nil)
	_ sim.GroupsBuilt     = (*Rule)(nil)
	_ io.Closer           = (*Rule)(nil)
)

// ObserveWindow reads the run-safe window once before any queue step: a feed of each observed
// repository and what that repository's read gaps leave unknown (classifyGaps). It refuses a
// repos name that is no repository the window records.
func (r *Rule) ObserveWindow(w *window.Window) error {
	repos := r.repos
	if repos == nil {
		repos = slices.Sorted(maps.Keys(w.Repositories))
	}
	for _, repo := range repos {
		if w.Repositories[repo] == nil {
			return fmt.Errorf("recorded-window repos: %s is no repository the window records; it records %s",
				repo, strings.Join(slices.Sorted(maps.Keys(w.Repositories)), ", "))
		}
	}
	r.from = w.From
	r.reachStart = w.From.Add(-time.Duration(w.Before)).UTC()
	r.reachEnd = w.End().UTC()
	r.feeds = make(map[string]*windowfeed.Feed, len(repos))
	r.gaps = make(map[string]*gaps, len(repos))
	r.created = make(map[string]map[int]time.Time, len(repos))
	for _, repo := range repos {
		feed, err := windowfeed.New(w, []string{repo})
		if err != nil {
			return err
		}
		// A read gap has no observation time, so one view holds the repository's gaps at every moment.
		view, err := feed.Select(repo, w.From, nil, nil)
		if err != nil {
			return err
		}
		r.feeds[repo], r.gaps[repo] = feed, classifyGaps(repo, view.Unreadable)
		pulls := w.Repositories[repo].PullRequests
		created := make(map[int]time.Time, len(pulls))
		for i := range pulls {
			if p := &pulls[i]; !p.Created.IsZero() {
				created[p.Number] = p.Created.UTC()
			}
		}
		r.created[repo] = created
	}
	r.seen = make(map[string]map[int]enteredHead)
	r.others = make(map[string]int)
	return nil
}

// ConfigureGitDirs opens one canonical executor per captured repository.
// A partial failure closes every executor already opened and removes the owned parent.
func (r *Rule) ConfigureGitDirs(dirs map[string]string) error {
	if len(dirs) == 0 {
		return nil
	}
	parent, err := os.MkdirTemp("", "windowjudge-*")
	if err != nil {
		return fmt.Errorf("create recorded-window scratch: %w", err)
	}
	r.scratchParent = parent
	r.readers = make(map[string]*gitReader, len(dirs))
	for _, repo := range slices.Sorted(maps.Keys(dirs)) {
		executor, err := bridge.NewLocalExecutor(context.Background(), dirs[repo], repo, parent, 0)
		if err != nil {
			return errors.Join(fmt.Errorf("open captured clone of %s: %w", repo, err), r.Close())
		}
		r.readers[repo] = &gitReader{
			executor: executor, carry: make(map[bridge.CarryQuestion]bridge.ForwardMergeAnswer),
			conflicts: make(bridge.Answers),
		}
	}
	return nil
}

// Close removes only owned executors and their scratch parent. Repeated calls are harmless.
func (r *Rule) Close() error {
	var err error
	for _, repo := range slices.Sorted(maps.Keys(r.readers)) {
		err = errors.Join(err, r.readers[repo].executor.Close())
	}
	r.readers = nil
	r.created = nil
	if r.scratchParent != "" {
		err = errors.Join(err, os.RemoveAll(r.scratchParent))
		r.scratchParent = ""
	}
	return err
}

// EntryVerdicts returns the observations the simulator copies before closing the rule.
func (r *Rule) EntryVerdicts() []sim.EntryVerdict { return r.verdicts }

// OtherVerdictCounts returns the count by kind of every verdict no row keeps.
func (r *Rule) OtherVerdictCounts() map[string]int { return r.others }

// ObservationErr returns the first fatal observation error, including a retained-row refusal.
func (r *Rule) ObservationErr() error { return r.err }

// RebuiltGroups delegates the queue's rebuild accounting unchanged.
func (r *Rule) RebuiltGroups(repo string) []time.Time { return r.github.RebuiltGroups(repo) }

// Step observes only entry moments of observed repositories, without filtering entries or
// scheduling extra passes.
func (r *Rule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	if r.feeds == nil || !r.observes(q.Repo) {
		return r.github.Step(q, at)
	}
	if r.err != nil {
		return sim.MergeStep{}
	}
	seen := r.seen[q.Repo]
	if seen == nil {
		seen = make(map[int]enteredHead)
		r.seen[q.Repo] = seen
	}
	var pulls []sim.QueuePull
	if len(q.Waiting) > 0 {
		pulls = q.Pulls()
		in, missing := r.snapshot(q, pulls, seen, at)
		evaluation := r.judge(in, at)
		if r.err == nil {
			r.record(q, pulls, evaluation, missing, at)
		}
		if r.err != nil {
			return sim.MergeStep{}
		}
	}
	step := r.github.Step(q, at)
	for _, number := range step.Enters {
		waiting := slices.IndexFunc(q.Waiting, func(e sim.QueueEntry) bool { return e.PullRequest == number })
		if waiting < 0 || q.Waiting[waiting].RecordedEntered.Before(r.from) {
			// A stay already standing before the run has no observed entry head.
			continue
		}
		for _, p := range pulls {
			if p.Number == number && p.Head != "" {
				seen[number] = enteredHead{head: p.Head, at: at}
				break
			}
		}
	}
	return step
}

// observes reports whether the rule observes repo's entries: every repository without repos.
func (r *Rule) observes(repo string) bool {
	if r.repos == nil {
		return true
	}
	_, found := slices.BinarySearch(r.repos, repo)
	return found
}

// noVerdict is the kind of the row of an entering pull request the evaluation gave no verdict.
const noVerdict = "no-verdict"

// record keeps one row for each waiting entry: the entering pull request's own verdict, or a
// no-verdict row where the evaluation holds none. Every other verdict only adds to its kind's
// count; no other row or nested slice is retained. A row past sim.MaxEntryVerdicts sets r.err,
// which stops the run rather than dropping or truncating rows.
func (r *Rule) record(q sim.Queue, pulls []sim.QueuePull, evaluation bridge.Evaluation, missing map[int][]string, at time.Time) {
	atText := at.UTC().Format(time.RFC3339Nano)
	for _, entry := range q.Waiting {
		if len(r.verdicts) >= sim.MaxEntryVerdicts {
			r.err = fmt.Errorf("entry verdict rows reached their bound of %d at %s %s: a run keeps no more rows and drops none",
				sim.MaxEntryVerdicts, q.Repo, atText)
			return
		}
		row := sim.EntryVerdict{
			Repo: q.Repo, At: atText, Entry: entry.PullRequest, PullRequest: entry.PullRequest,
			Kind: noVerdict, Missing: slices.Clone(missing[entry.PullRequest]),
			Line: "the entering pull request is in no verdict of the snapshot", QueueCap: 0, ApprovalMode: "review",
		}
		own := false
		for _, head := range evaluation.Heads {
			for _, v := range head.PullRequests {
				if own || v.Number != entry.PullRequest {
					r.others[bridge.Name(v.Kind)]++
					continue
				}
				own = true
				row.Head, row.Kind, row.Unread, row.Line = head.Head, bridge.Name(v.Kind), slices.Clone(v.Unread), v.Line
			}
		}
		if !own {
			if !slices.Contains(row.Missing, readTimes.Field) {
				row.Missing = append(row.Missing, readTimes.Field)
			}
			for _, p := range pulls {
				if p.Number == entry.PullRequest {
					row.Head = p.Head
					break
				}
			}
		}
		r.verdicts = append(r.verdicts, row)
	}
}

// judge prepares once so carry proof, conflict planning and evaluation share one snapshot.
// Answers the repository's Git gaps cover are never asked and stay unanswered.
func (r *Rule) judge(in bridge.SnapshotInput, at time.Time) bridge.Evaluation {
	if r.err != nil {
		return bridge.Evaluation{}
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		r.err = fmt.Errorf("prepare %s at %s: %w", in.Repo, at.Format(time.RFC3339Nano), err)
		return bridge.Evaluation{}
	}
	reader := r.readers[in.Repo]
	var unknown unknownAnswers
	if reader != nil {
		unknown = r.gaps[in.Repo].answers(in.PullRequests)
	}
	lookups := bridge.CarryLookups{}
	carryQuestions := prepared.CarryQuestions()
	if reader != nil && len(carryQuestions) > 0 {
		memo := reader.carry
		var byBase map[string][]bridge.ForwardMergePair
		for _, q := range carryQuestions {
			if _, held := memo[q]; !held && !unknown.carry(q.Pair) {
				if byBase == nil {
					byBase = make(map[string][]bridge.ForwardMergePair)
				}
				byBase[q.Base] = append(byBase[q.Base], q.Pair)
			}
		}
		for _, base := range slices.Sorted(maps.Keys(byBase)) {
			for batch := range slices.Chunk(byBase[base], bridge.MaxBatchSize) {
				response, err := reader.executor.ForwardMerges(context.Background(), base, batch)
				if err != nil {
					r.err = fmt.Errorf("forward merges of %s at %s: %w", in.Repo, base, err)
					return bridge.Evaluation{}
				}
				for _, answer := range response.Answers {
					memo[bridge.CarryQuestion{Base: base, Pair: answer.Pair}] = answer
				}
			}
		}
		lookups.Answer = func(base string, pair bridge.ForwardMergePair) (bridge.ForwardMergeAnswer, bool) {
			if unknown.carry(pair) {
				return bridge.ForwardMergeAnswer{}, false
			}
			answer, ok := memo[bridge.CarryQuestion{Base: base, Pair: pair}]
			return answer, ok
		}
	}
	// Account stays nil: Git email addresses are not recorded GitHub identities.
	preparedWindow := prepared.ProveCarry(lookups)
	var answers bridge.Answers
	if reader != nil && in.ReadAt != nil && in.BaseSHA != "" {
		questions := preparedWindow.Questions()
		answers = reader.conflicts
		var pending []bridge.Question
		withheld := false
		for _, q := range questions {
			key := bridge.ConflictKeyOf(in.BaseSHA, q)
			if unknown.conflict(q) {
				if _, held := answers[key]; held {
					withheld = true
				}
				continue
			}
			if _, held := answers[key]; !held {
				pending = append(pending, q)
			}
		}
		for batch := range slices.Chunk(pending, bridge.MaxBatchSize) {
			response, err := reader.executor.Conflicts(context.Background(), in.BaseSHA, batch)
			if err != nil {
				r.err = fmt.Errorf("conflicts of %s at %s: %w", in.Repo, in.BaseSHA, err)
				return bridge.Evaluation{}
			}
			for _, answer := range response.Answers {
				answers[bridge.ConflictKeyOf(in.BaseSHA, answer.Question)] = answer
			}
		}
		if withheld {
			// The memo may hold a covered question another snapshot asked under other pull
			// requests' heads; the judge reads only this snapshot's answered, uncovered questions.
			known := make(bridge.Answers, len(questions))
			for _, q := range questions {
				key := bridge.ConflictKeyOf(in.BaseSHA, q)
				if answer, held := answers[key]; held && !unknown.conflict(q) {
					known[key] = answer
				}
			}
			answers = known
		}
	}
	return preparedWindow.Judge(answers)
}

// gaps classifies one repository view's untimed unreadable entries once.
type gaps struct {
	unread  bool
	missing []windowfeed.Missing
	pulls   map[int]pullGap
	commits map[string]bool
	pairs   map[[2]int]bool
}

// pullGap distinguishes a missing whole pull read from missing timeline facts.
type pullGap struct{ read, timeline bool }

func classifyGaps(repo string, unreadable []window.UnreadableInput) *gaps {
	g := &gaps{}
	for _, gap := range unreadable {
		subject, owned := strings.CutPrefix(gap.Subject, repo)
		switch gap.Kind {
		case "pull-request", "timeline":
			if number, ok := pullOf(subject); owned && ok {
				if g.pulls == nil {
					g.pulls = make(map[int]pullGap)
				}
				p := g.pulls[number]
				if gap.Kind == "pull-request" {
					p.read = true
				} else {
					p.timeline = true
				}
				g.pulls[number] = p
			}
		case "git":
			pull, head, hasHead := strings.Cut(subject, "@")
			if _, ok := pullOf(pull); owned && ok && hasHead && head != "" {
				if g.commits == nil {
					g.commits = make(map[string]bool)
				}
				g.commits[head] = true
			}
			// A bare repository names a recorded base-commit path read; this consumer
			// reads no recorded paths, so that gap covers no Git question.
		case "git-pair":
			first, second, _ := strings.Cut(subject, "+")
			n, okN := pullOf(first)
			m, okM := pullOf(second)
			if owned && okN && okM {
				if g.pairs == nil {
					g.pairs = make(map[[2]int]bool)
				}
				g.pairs[[2]int{min(n, m), max(n, m)}] = true
			}
		case "repository":
			if gap.Reason != "renamed" && gap.Subject == repo {
				g.unread = true
			}
		case "commits", "commit-pulls":
			// The feed's base_sha missing field describes the base course.
		case "branch-rules", "ruleset", "ruleset-history":
			// No queue cap or writer permission comes from settings. The feed names
			// queue_settings_history and reviewer_permission missing independently.
		case "base-branch":
			// The feed's base_branch missing field already makes pull bases unknown.
		case "ancestor":
			// The feed carries inherited-priority provenance in issue missing fields.
		case "gate-history":
			// No merge-window input.
		default:
			if strings.HasPrefix(gap.Kind, "unplaced-") {
				continue
			}
			g.unread = true
			field := "unreadable_kind:" + gap.Kind
			if !slices.ContainsFunc(g.missing, func(m windowfeed.Missing) bool { return m.Field == field }) {
				g.missing = append(g.missing, windowfeed.Missing{
					Field: field, Reason: "the observer has no input mapping for this unreadable kind",
				})
			}
		}
	}
	return g
}

// pullOf reads "#N" as pull request N.
func pullOf(text string) (int, bool) {
	digits, ok := strings.CutPrefix(text, "#")
	if !ok {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	return number, err == nil && number > 0
}

func (g *gaps) pull(number int) pullGap {
	if g == nil {
		return pullGap{}
	}
	return g.pulls[number]
}

// unknownAnswers resolves commit gaps and pull-pair gaps against this snapshot's current heads.
type unknownAnswers struct {
	commits map[string]bool
	pairs   map[[2]string]bool
}

func (g *gaps) answers(pulls []bridge.SnapshotPullRequest) unknownAnswers {
	if g == nil {
		return unknownAnswers{}
	}
	u := unknownAnswers{commits: g.commits}
	if len(g.pairs) == 0 {
		return u
	}
	heads := make(map[int]string, len(pulls))
	for _, p := range pulls {
		heads[p.Number] = p.Head
	}
	for pair := range g.pairs {
		if a, b := heads[pair[0]], heads[pair[1]]; a != "" && b != "" {
			if u.pairs == nil {
				u.pairs = make(map[[2]string]bool, len(g.pairs))
			}
			u.pairs[commitPair(a, b)] = true
		}
	}
	return u
}

func (u unknownAnswers) conflict(q bridge.Question) bool {
	return u.commits[q.Below] || u.commits[q.Head] || u.commits[q.Protected] ||
		u.pairs[commitPair(q.Below, q.Head)]
}

func (u unknownAnswers) carry(pair bridge.ForwardMergePair) bool {
	return u.commits[pair.From] || u.commits[pair.To]
}

// commitPair gives either order of two commits the same key.
func commitPair(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}
	return [2]string{a, b}
}

// effect is the bridge input a missing field prevents us from asserting. Zero means
// the evaluator reads no such input here, not that the missing observation became known.
type effect uint16

const (
	state effect = 1 << iota
	stack
	reviews
	checks
	approvalCheck
	baseRef
	factsHead
	issueRank
	attribution
	queueHead
	baseSHA
)

// missingFields maps feed fields and named observer unknowns to their evaluator-input effects.
// Unknown fields fail closed. Run queue state replaces recorded stays and groups.
var missingFields = map[string]effect{
	"draft_head_ref_base_ref_stack_course":  state | stack,
	"reviewer_permission":                   reviews,
	"merger_write_permission":               0, // not an evaluator input
	"forward_merge_carry":                   reviews,
	"required_check_contexts_course":        checks | approvalCheck,
	"required_check_context_results":        checks | approvalCheck,
	"directional_base_below_conflicts":      0, // only canonical local Git may answer these
	"issue_attribution_and_rank":            attribution,
	"other_project_attribution_rank":        attribution,
	"project":                               issueRank,
	"resolved_priority":                     issueRank,
	"board_rank":                            issueRank,
	"head_sha":                              factsHead | baseRef | state,
	"base_branch":                           factsHead | baseRef | state,
	"open":                                  factsHead | baseRef | state,
	"queue_head_sha":                        queueHead,
	"base_sha":                              baseSHA,
	"review_observations":                   reviews,
	"workflow_observations":                 checks | approvalCheck,
	"workflow_status_course":                checks | approvalCheck,
	"unreadable_inputs":                     0, // each gap's kind decides its effect (classifyGaps)
	"repository_read_times":                 0, // the snapshot reads the repository at the entry moment
	"own_priority":                          0, // BuildSnapshot reads resolved priority
	"created":                               0, // open is independently nullable
	"merge_commit":                          0,
	"queue_membership":                      0, // membership is the run's
	"queue_entry":                           0,
	"queue_exit_cause":                      0,
	"queue_merge_commit":                    0,
	"end":                                   0, // recorded groups are not the run's groups
	"conclusion":                            0,
	"head_branch":                           0,
	"merge_after_completion_coverage_peers": 0, // no such bridge input
	"queue_cap_read_gaps":                   0, // queueCap 0; queue reads come from the run
	"queue_settings_history":                0, // no evaluator cap is inferred
	"observation_coverage":                  0, // individual missing facts remain unread
}

// readTimes names what no window records: when a complete read of the repository's queue and
// approvals was made. The snapshot reads the repository at the entry moment instead, so the
// live window's give-way after 15 minutes with no such read stays unknown, by this name.
var readTimes = windowfeed.Missing{
	Field:  "repository_read_times",
	Reason: "the record holds no complete-read times of the repository's queue and approvals, so R8's give-way and its 15-minute bound are unknown here",
}

// applyMissing applies repository fields to all pulls, and pull/issue fields to their pull.
func applyMissing(in *bridge.SnapshotInput, p *bridge.SnapshotPullRequest, fields []windowfeed.Missing, headSeen bool) {
	for _, missing := range fields {
		e, known := missingFields[missing.Field]
		if !known {
			in.ReadAt = nil
		}
		if e&baseSHA != 0 {
			in.BaseSHA = ""
		}
		if p == nil {
			if e&baseRef != 0 {
				in.DefaultBranch = ""
			}
			continue
		}
		add := func(field string) {
			if !slices.Contains(p.Unread, field) {
				p.Unread = append(p.Unread, field)
			}
		}
		if e&state != 0 {
			add(bridge.UnreadState)
		}
		if e&stack != 0 {
			add(bridge.UnreadStack)
			p.HeadRef = ""
		}
		if e&reviews != 0 {
			add(bridge.UnreadReviews)
		}
		if e&checks != 0 {
			add(bridge.UnreadChecks)
		}
		if e&approvalCheck != 0 {
			add(bridge.UnreadApprovalCheck)
		}
		if e&baseRef != 0 {
			p.BaseRef = ""
			add(bridge.UnreadState)
		}
		if e&factsHead != 0 {
			p.FactsHead = ""
		}
		if e&issueRank != 0 {
			delete(in.Issues, p.IssueKey)
			p.IssueKey, p.CheckedAt = "", nil
		}
		if e&attribution != 0 && p.IssueKey == "" {
			p.CheckedAt = nil
		}
		if e&queueHead != 0 && p.Queued && !headSeen {
			add(bridge.UnreadQueue)
		}
	}
}

// projectPulls keeps the first projected entry per pull number with its derived issue facts.
func projectPulls(pulls []windowfeed.PullRequest) map[int]projectedPull {
	if len(pulls) == 0 {
		return nil
	}
	out := make(map[int]projectedPull, len(pulls))
	for i := range pulls {
		p := &pulls[i]
		if _, held := out[p.Number]; held {
			continue
		}
		projected := projectedPull{
			headSHA: p.HeadSHA, recordedBase: p.RecordedBase,
			open: p.Open, merged: p.Merged, missing: p.Missing,
		}
		if p.Issue != nil {
			facts, missing := issueFacts(p.Issue)
			projected.issueKey, projected.issueFacts = p.Issue.Key, &facts
			if len(missing) > 0 {
				projected.missing = slices.Concat(projected.missing, missing)
			}
		}
		out[p.Number] = projected
	}
	return out
}

// snapshot reads repository facts at entry and each pull's facts at its reached moment. The
// repository stays read at the entry moment unless a read gap leaves it unread (classifyGaps),
// and every pull names repository_read_times missing (readTimes).
func (r *Rule) snapshot(q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time) (bridge.SnapshotInput, map[int][]string) {
	type candidate struct {
		pull    sim.QueuePull
		reached time.Time
		queued  int
		waiting bool
	}
	entryAt := at.UTC().Round(0)
	kept := make([]candidate, 0, len(pulls))
	var atNumbers []int
	var otherNumbers map[time.Time][]int
	for _, pull := range pulls {
		reached := pull.Reached(at).UTC().Round(0)
		queued := slices.IndexFunc(q.Entries, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		waiting := slices.ContainsFunc(q.Waiting, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		if queued < 0 && !waiting {
			if pull.Merged {
				continue
			}
			// Outside input reach, missing observations must remain unknown.
			if created := r.created[q.Repo][pull.Number]; !created.IsZero() && created.After(reached) && !reached.IsZero() &&
				!reached.Before(r.reachStart) && !reached.After(r.reachEnd) {
				continue
			}
		}
		kept = append(kept, candidate{pull: pull, reached: reached, queued: queued, waiting: waiting})
		if reached == entryAt {
			atNumbers = append(atNumbers, pull.Number)
		} else {
			if otherNumbers == nil {
				otherNumbers = make(map[time.Time][]int)
			}
			otherNumbers[reached] = append(otherNumbers[reached], pull.Number)
		}
	}
	in := bridge.SnapshotInput{Repo: q.Repo, ReadAt: &at, QueueReadAt: &at, Issues: map[string]bridge.IssueFacts{}}
	repoMissing := []windowfeed.Missing{readTimes}
	lacks := r.gaps[q.Repo]
	if lacks != nil {
		repoMissing = append(repoMissing, lacks.missing...)
		if lacks.unread {
			in.ReadAt = nil
		}
	}
	byMoment := make(map[time.Time]map[int]projectedPull, 1+len(otherNumbers))
	feed := r.feeds[q.Repo]
	if feed == nil {
		in.ReadAt = nil
		repoMissing = append(repoMissing, windowfeed.Missing{Field: "observation_coverage"})
	} else {
		if view, err := feed.Select(q.Repo, at, atNumbers, nil); err != nil {
			in.ReadAt = nil
			repoMissing = append(repoMissing, windowfeed.Missing{Field: "observation_coverage"})
		} else {
			in.DefaultBranch, in.BaseSHA = view.BaseBranch, view.BaseSHA
			repoMissing = append(repoMissing, view.Missing...)
			applyMissing(&in, nil, repoMissing, false)
			byMoment[entryAt] = projectPulls(view.PullRequests)
		}
		for m, numbers := range otherNumbers {
			if view, err := feed.Select(q.Repo, m, numbers, nil); err != nil {
				in.ReadAt = nil
			} else {
				byMoment[m] = projectPulls(view.PullRequests)
			}
		}
	}
	missing := make(map[int][]string)
	for _, c := range kept {
		observed, held := byMoment[c.reached][c.pull.Number]
		gap := lacks.pull(c.pull.Number)
		if gap.read {
			// No read of the pull request was made, so the record holds none of its facts.
			held = false
		}
		// A run's merge wins over the recorded merge. Only an observed non-merge
		// close removes a pull outside the run's queue and waiting entries.
		if c.queued < 0 && !c.waiting && held && !gap.timeline && observed.open != nil && !*observed.open && observed.merged == nil {
			continue
		}
		p := bridge.SnapshotPullRequest{PullRequest: bridge.PullRequest{
			Number: c.pull.Number, Head: c.pull.Head, Unread: []string{bridge.UnreadReviews}, Queued: c.queued >= 0,
		}}
		fields := slices.Clone(repoMissing)
		if !held {
			fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "base_branch"},
				windowfeed.Missing{Field: "open"}, windowfeed.Missing{Field: "issue_attribution_and_rank"}, windowfeed.Missing{Field: "queue_head_sha"})
		} else {
			p.FactsHead, p.BaseRef = observed.headSHA, observed.recordedBase
			fields = append(fields, observed.missing...)
			if gap.timeline {
				// The timeline holds the pull request's heads, merge and queue entries.
				fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "open"},
					windowfeed.Missing{Field: "queue_head_sha"})
			}
			if observed.issueFacts != nil {
				p.IssueKey, p.CheckedAt = observed.issueKey, &at
				in.Issues[observed.issueKey] = *observed.issueFacts
			}
		}
		headSeen := false
		if c.queued >= 0 {
			if entry, held := seen[p.Number]; held && entry.at.Equal(q.Entries[c.queued].Entered) {
				p.QueueHead, headSeen = entry.head, entry.head == c.pull.Head
			}
			in.Queue = append(in.Queue, bridge.QueueEntry{Number: p.Number, Head: p.QueueHead, Position: c.queued + 1})
		}
		applyMissing(&in, &p, fields, headSeen)
		in.PullRequests = append(in.PullRequests, p)
		for _, field := range fields {
			missing[p.Number] = append(missing[p.Number], field.Field)
		}
		slices.Sort(missing[p.Number])
		missing[p.Number] = slices.Compact(missing[p.Number])
	}
	// Pulls follows record order, not queue order. Keep the run's queue front first.
	slices.SortFunc(in.Queue, func(a, b bridge.QueueEntry) int { return a.Position - b.Position })
	return in, missing
}

// issueFacts reads the issue's latest rank and priority without guessing missing values.
func issueFacts(issue *windowfeed.Issue) (bridge.IssueFacts, []windowfeed.Missing) {
	facts := bridge.IssueFacts{Project: issue.Project}
	var rankAt, priorityAt time.Time
	for _, value := range issue.BoardRank {
		if !value.At.Before(rankAt) {
			facts.Rank, rankAt = value.Rank, value.At
		}
	}
	var missing []windowfeed.Missing
	for _, value := range issue.ResolvedPriority {
		if value.At.Before(priorityAt) {
			continue
		}
		priorityAt, facts.Priority = value.At, nil
		if value.Priority == "" {
			continue
		}
		number, err := strconv.Atoi(strings.TrimPrefix(value.Priority, "P"))
		if err != nil {
			missing = append(missing, windowfeed.Missing{Field: "resolved_priority"})
			continue
		}
		facts.Priority = &number
	}
	if len(missing) == 0 {
		return facts, issue.Missing
	}
	return facts, append(missing, issue.Missing...)
}

// reposNamed reads the repos parameter: owner/name repositories separated by commas, each named
// once, sorted. ObserveWindow refuses a name that is no repository the window records.
func reposNamed(text string) ([]string, error) {
	var repos []string
	for name := range strings.SplitSeq(text, ",") {
		switch {
		case name == "":
			return nil, fmt.Errorf("repos %q names an empty repository", text)
		case slices.Contains(repos, name):
			return nil, fmt.Errorf("repos %q names %s twice", text, name)
		}
		repos = append(repos, name)
	}
	slices.Sort(repos)
	return repos, nil
}

func init() {
	var params []sim.Param
	for _, description := range sim.Rules.Describe(sim.Merge) {
		if description.Name == "github-queue" {
			params = slices.Clip(description.Params)
			break
		}
	}
	params = append(params, sim.Param{
		Name: "repos",
		Doc:  "the recorded repositories whose entries are observed, as owner/name separated by commas; every queue still runs",
	})
	if err := sim.Register(sim.Rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "recorded-window", Doc: "observe canonical merge-window verdicts at recorded entries without gating GitHub's queue; queueCap 0, review mode",
		Params: params,
		New: func(given sim.Params) (sim.MergeRule, error) {
			name := "github-queue"
			for _, key := range slices.Sorted(maps.Keys(given)) {
				if key != "repos" {
					name += "+" + key + "=" + given[key]
				}
			}
			built, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, name)
			if err != nil {
				return nil, err
			}
			rule := &Rule{github: built.(*queue.GitHubRule)}
			if text, held := given["repos"]; held {
				if rule.repos, err = reposNamed(text); err != nil {
					return nil, err
				}
			}
			return rule, nil
		},
	}); err != nil {
		panic(err)
	}
}
