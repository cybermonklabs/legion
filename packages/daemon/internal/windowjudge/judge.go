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
	views         map[string]map[time.Time]*windowfeed.View
	seen          map[string]map[int]enteredHead
	from          time.Time
	verdicts      []sim.EntryVerdict
	err           error
	readers       map[string]*gitReader
	scratchParent string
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
	r.feeds = make(map[string]*windowfeed.Feed, len(w.Repositories))
	r.views = make(map[string]map[time.Time]*windowfeed.View, len(w.Repositories))
	for _, repo := range slices.Sorted(maps.Keys(w.Repositories)) {
		feed, err := windowfeed.New(w, []string{repo})
		if err != nil {
			return err
		}
		r.feeds[repo] = feed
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

// viewAt shares a repository's per-moment projection, including missing observations.
func (r *Rule) viewAt(repo string, moment time.Time) *windowfeed.View {
	moment = moment.UTC()
	repoViews := r.views[repo]
	if repoViews == nil {
		if r.views == nil {
			r.views = make(map[string]map[time.Time]*windowfeed.View)
		}
		repoViews = make(map[time.Time]*windowfeed.View)
		r.views[repo] = repoViews
	}
	if v, held := repoViews[moment]; held {
		return v
	}
	if feed := r.feeds[repo]; feed != nil {
		if projected, err := feed.At(moment); err == nil && len(projected) == 1 {
			repoViews[moment] = &projected[0]
			return &projected[0]
		}
	}
	repoViews[moment] = nil
	return nil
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
		in.DefaultBranch, in.BaseSHA = repo.BaseBranch, repo.BaseSHA
		repoMissing = repo.Missing
		applyMissing(&in, nil, repoMissing, false)
	}
	missing := make(map[int][]string)
	for _, pull := range pulls {
		queued := slices.IndexFunc(q.Entries, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		waiting := slices.ContainsFunc(q.Waiting, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		if pull.Merged && queued < 0 && !waiting {
			continue
		}
		var observed *windowfeed.PullRequest
		if view := r.viewAt(q.Repo, pull.Reached(at)); view != nil {
			if place := slices.IndexFunc(view.PullRequests, func(p windowfeed.PullRequest) bool { return p.Number == pull.Number }); place >= 0 {
				observed = &view.PullRequests[place]
			}
		} else {
			in.ReadAt = nil
		}
		// A run's merge wins over the recorded merge. Only an observed non-merge
		// close removes a pull outside the run's queue and waiting entries.
		if queued < 0 && !waiting && observed != nil && observed.Open != nil && !*observed.Open && observed.Merged == nil {
			continue
		}
		p := bridge.SnapshotPullRequest{PullRequest: bridge.PullRequest{
			Number: pull.Number, Head: pull.Head, Unread: []string{bridge.UnreadReviews}, Queued: queued >= 0,
		}}
		fields := slices.Clone(repoMissing)
		if observed == nil {
			fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "base_branch"},
				windowfeed.Missing{Field: "open"}, windowfeed.Missing{Field: "issue_attribution_and_rank"}, windowfeed.Missing{Field: "queue_head_sha"})
		} else {
			p.FactsHead, p.BaseRef = observed.HeadSHA, observed.RecordedBase
			fields = append(fields, observed.Missing...)
			if issue := observed.Issue; issue != nil {
				p.IssueKey, p.CheckedAt = issue.Key, &at
				facts, issueMissing := issueFacts(issue)
				in.Issues[issue.Key] = facts
				fields = append(fields, issueMissing...)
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
