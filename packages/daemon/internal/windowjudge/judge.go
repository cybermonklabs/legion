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
type Rule struct {
	github        *queue.GitHubRule
	feeds         map[string]*windowfeed.Feed
	views         map[string]*viewCache
	created       map[string]map[int]time.Time
	seen          map[string]map[int]enteredHead
	from          time.Time
	reachStart    time.Time
	reachEnd      time.Time
	verdicts      []sim.EntryVerdict
	err           error
	readers       map[string]*gitReader
	scratchParent string
}

const maxCachedViews = 32

// cachedView keeps only snapshot inputs, not the feed's full observation histories.
type cachedView struct {
	baseBranch, baseSHA string
	missing             []windowfeed.Missing
	pulls               map[int]cachedPull
}

type cachedPull struct {
	headSHA, recordedBase string
	open                  *bool
	merged                *time.Time
	issueKey              string
	issueFacts            *bridge.IssueFacts
	missing               []windowfeed.Missing
}

type viewCache struct {
	entries map[time.Time]*cachedView
	order   []time.Time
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

// ObserveWindow reads the run-safe window once before any queue step.
func (r *Rule) ObserveWindow(w *window.Window) error {
	r.from = w.From
	r.reachStart = w.From.Add(-time.Duration(w.Before)).UTC()
	r.reachEnd = w.End().UTC()
	r.feeds = make(map[string]*windowfeed.Feed, len(w.Repositories))
	r.views = make(map[string]*viewCache, len(w.Repositories))
	r.created = make(map[string]map[int]time.Time, len(w.Repositories))
	for _, repo := range slices.Sorted(maps.Keys(w.Repositories)) {
		feed, err := windowfeed.New(w, []string{repo})
		if err != nil {
			return err
		}
		r.feeds[repo] = feed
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
	r.views = nil
	r.created = nil
	if r.scratchParent != "" {
		err = errors.Join(err, os.RemoveAll(r.scratchParent))
		r.scratchParent = ""
	}
	return err
}

// EntryVerdicts returns the observations the simulator copies before closing the rule.
func (r *Rule) EntryVerdicts() []sim.EntryVerdict { return r.verdicts }

// ObservationErr returns the first fatal preparation or executor error, if any.
func (r *Rule) ObservationErr() error { return r.err }

// RebuiltGroups delegates the queue's rebuild accounting unchanged.
func (r *Rule) RebuiltGroups(repo string) []time.Time { return r.github.RebuiltGroups(repo) }

// Step observes only entry moments, without filtering entries or scheduling extra passes.
func (r *Rule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	if r.feeds == nil {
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
		if r.err != nil {
			return sim.MergeStep{}
		}
		atText := at.UTC().Format(time.RFC3339Nano)
		for _, entry := range q.Waiting {
			for _, head := range evaluation.Heads {
				for _, v := range head.PullRequests {
					r.verdicts = append(r.verdicts, sim.EntryVerdict{
						Repo: q.Repo, At: atText, Entry: entry.PullRequest,
						PullRequest: v.Number, Head: head.Head, Kind: bridge.Name(v.Kind),
						Unread: slices.Clone(v.Unread), Missing: slices.Clone(missing[v.Number]), Line: v.Line,
						QueueCap: 0, ApprovalMode: "review",
					})
				}
			}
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

// judge prepares once so carry proof, conflict planning and evaluation share one snapshot.
func (r *Rule) judge(in bridge.SnapshotInput, at time.Time) bridge.Evaluation {
	if r.err != nil {
		return bridge.Evaluation{}
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		r.err = fmt.Errorf("prepare %s at %s: %w", in.Repo, at.Format(time.RFC3339Nano), err)
		return bridge.Evaluation{}
	}
	lookups := bridge.CarryLookups{}
	carryQuestions := prepared.CarryQuestions()
	reader := r.readers[in.Repo]
	if reader != nil && len(carryQuestions) > 0 {
		memo := reader.carry
		var byBase map[string][]bridge.ForwardMergePair
		for _, q := range carryQuestions {
			if _, held := memo[q]; !held {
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
		for _, q := range questions {
			key := bridge.ConflictKeyOf(in.BaseSHA, q)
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
	}
	return preparedWindow.Judge(answers)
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
	repositoryUnread
)

// missingFields maps every field windowfeed emits to its effect on evaluator input.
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
	"unreadable_inputs":                     repositoryUnread,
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

// applyMissing applies repository fields to all pulls, and pull/issue fields to their pull.
func applyMissing(in *bridge.SnapshotInput, p *bridge.SnapshotPullRequest, fields []windowfeed.Missing, headSeen bool) {
	for _, missing := range fields {
		e, known := missingFields[missing.Field]
		if !known || e&repositoryUnread != 0 {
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

// viewAt shares bounded, slim per-moment projections, including missing observations.
func (r *Rule) viewAt(repo string, moment time.Time) *cachedView {
	moment = moment.UTC()
	repoViews := r.views[repo]
	if repoViews == nil {
		if r.views == nil {
			r.views = make(map[string]*viewCache)
		}
		repoViews = &viewCache{
			entries: make(map[time.Time]*cachedView, maxCachedViews),
			order:   make([]time.Time, 0, maxCachedViews),
		}
		r.views[repo] = repoViews
	}
	if v, held := repoViews.entries[moment]; held {
		return v
	}
	var view *cachedView
	if feed := r.feeds[repo]; feed != nil {
		if projected, err := feed.At(moment); err == nil && len(projected) == 1 {
			source := &projected[0]
			view = &cachedView{
				baseBranch: source.BaseBranch, baseSHA: source.BaseSHA,
				missing: source.Missing, pulls: make(map[int]cachedPull, len(source.PullRequests)),
			}
			for i := range source.PullRequests {
				p := &source.PullRequests[i]
				if _, held := view.pulls[p.Number]; held {
					continue
				}
				cached := cachedPull{
					headSHA: p.HeadSHA, recordedBase: p.RecordedBase,
					open: p.Open, merged: p.Merged, missing: p.Missing,
				}
				if p.Issue != nil {
					facts, missing := issueFacts(p.Issue)
					cached.issueKey, cached.issueFacts = p.Issue.Key, &facts
					if len(missing) > 0 {
						cached.missing = slices.Concat(cached.missing, missing)
					}
				}
				view.pulls[p.Number] = cached
			}
		}
	}
	if len(repoViews.order) == maxCachedViews {
		delete(repoViews.entries, repoViews.order[0])
		copy(repoViews.order, repoViews.order[1:])
		repoViews.order = repoViews.order[:len(repoViews.order)-1]
	}
	repoViews.entries[moment] = view
	repoViews.order = append(repoViews.order, moment)
	return view
}

// snapshot reads repository facts at entry and each pull's facts at its reached moment.
func (r *Rule) snapshot(q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time) (bridge.SnapshotInput, map[int][]string) {
	repo := r.viewAt(q.Repo, at)
	in := bridge.SnapshotInput{Repo: q.Repo, ReadAt: &at, QueueReadAt: &at, Issues: map[string]bridge.IssueFacts{}}
	var repoMissing []windowfeed.Missing
	if repo == nil {
		in.ReadAt = nil
		repoMissing = []windowfeed.Missing{{Field: "observation_coverage"}}
	} else {
		in.DefaultBranch, in.BaseSHA = repo.baseBranch, repo.baseSHA
		repoMissing = repo.missing
		applyMissing(&in, nil, repoMissing, false)
	}
	missing := make(map[int][]string)
	for _, pull := range pulls {
		reached := pull.Reached(at).UTC()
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
		var observed cachedPull
		var held bool
		if view := r.viewAt(q.Repo, reached); view != nil {
			observed, held = view.pulls[pull.Number]
		} else {
			in.ReadAt = nil
		}
		// A run's merge wins over the recorded merge. Only an observed non-merge
		// close removes a pull outside the run's queue and waiting entries.
		if queued < 0 && !waiting && held && observed.open != nil && !*observed.open && observed.merged == nil {
			continue
		}
		p := bridge.SnapshotPullRequest{PullRequest: bridge.PullRequest{
			Number: pull.Number, Head: pull.Head, Unread: []string{bridge.UnreadReviews}, Queued: queued >= 0,
		}}
		fields := slices.Clone(repoMissing)
		if !held {
			fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "base_branch"},
				windowfeed.Missing{Field: "open"}, windowfeed.Missing{Field: "issue_attribution_and_rank"}, windowfeed.Missing{Field: "queue_head_sha"})
		} else {
			p.FactsHead, p.BaseRef = observed.headSHA, observed.recordedBase
			fields = append(fields, observed.missing...)
			if observed.issueFacts != nil {
				p.IssueKey, p.CheckedAt = observed.issueKey, &at
				in.Issues[observed.issueKey] = *observed.issueFacts
			}
		}
		headSeen := false
		if queued >= 0 {
			if entry, held := seen[p.Number]; held && entry.at.Equal(q.Entries[queued].Entered) {
				p.QueueHead, headSeen = entry.head, entry.head == pull.Head
			}
			in.Queue = append(in.Queue, bridge.QueueEntry{Number: p.Number, Head: p.QueueHead, Position: queued + 1})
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

func init() {
	var params []sim.Param
	for _, description := range sim.Rules.Describe(sim.Merge) {
		if description.Name == "github-queue" {
			params = description.Params
			break
		}
	}
	if err := sim.Register(sim.Rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "recorded-window", Doc: "observe canonical merge-window verdicts at recorded entries without gating GitHub's queue; queueCap 0, review mode",
		Params: params,
		New: func(given sim.Params) (sim.MergeRule, error) {
			name := "github-queue"
			for _, key := range slices.Sorted(maps.Keys(given)) {
				name += "+" + key + "=" + given[key]
			}
			built, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, name)
			if err != nil {
				return nil, err
			}
			return &Rule{github: built.(*queue.GitHubRule)}, nil
		},
	}); err != nil {
		panic(err)
	}
}
