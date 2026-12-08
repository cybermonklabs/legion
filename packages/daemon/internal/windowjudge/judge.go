// Package windowjudge observes recorded queue entries with the merge window's own rules.
// It uses the public mergewindowreplay bridge, queueCap 0 (no cap), and review mode
// (ApprovalCheck's zero value). It never treats recorded reviews as proven approvals or pair
// verdicts as directional conflict answers. It admits, builds and merges exactly as GitHubRule.
package windowjudge

import (
	"maps"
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
// The queue and its heads are the run's; other pull facts are read at each pull's Reached
// moment, and repository facts at the entry moment. Rank is derived by BuildSnapshot from
// recorded issue facts, never from QueuePull.Rank. GitHubRule alone changes the queue.
type Rule struct {
	github   *queue.GitHubRule
	feeds    map[string]*windowfeed.Feed
	seen     map[string]map[int]enteredHead
	from     time.Time
	verdicts []sim.EntryVerdict
}

type enteredHead struct {
	head string
	at   time.Time
}

var _ sim.EntryObserver = (*Rule)(nil)
var _ sim.GroupsBuilt = (*Rule)(nil)

func (r *Rule) ObserveWindow(w *window.Window) error {
	r.from = w.From
	r.feeds = make(map[string]*windowfeed.Feed, len(w.Repositories))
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

func (r *Rule) EntryVerdicts() []sim.EntryVerdict { return r.verdicts }

func (r *Rule) RebuiltGroups(repo string) []time.Time { return r.github.RebuiltGroups(repo) }

// Step observes only entry moments: it schedules no extra pass, filters no waiting pull and
// changes none of GitHubRule's answer. Queue heads are remembered only for actual run entries;
// a stay already standing before the run has no observed entry head.
func (r *Rule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	seen := r.seen[q.Repo]
	if seen == nil {
		seen = make(map[int]enteredHead)
		r.seen[q.Repo] = seen
	}
	var pulls []sim.QueuePull
	if len(q.Waiting) > 0 {
		pulls = q.Pulls()
		in, missing := snapshot(r.feeds[q.Repo], q, pulls, seen, at)
		// The frozen feed supplies no directional Base/Below answers. In particular, neither
		// q.Conflicts nor recorded pair verdicts can answer bridge.Questions.
		evaluation, err := bridge.Judge(in, 0, nil, at)
		if err != nil {
			// This package constructs no approval evidence or Rank; a Refusal is a code error.
			panic(err)
		}
		for _, entry := range q.Waiting {
			for _, head := range evaluation.Heads {
				for _, v := range head.PullRequests {
					r.verdicts = append(r.verdicts, sim.EntryVerdict{
						Repo: q.Repo, At: at.UTC().Format(time.RFC3339Nano), Entry: entry.PullRequest,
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
			// An earlier recorded entry may be standing at the run's start. The step sees
			// its present head, not the head at which it entered before the run.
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

// effect is the bridge input a missing field prevents us from asserting. A zero row means
// the bridge reads no such fact in this experiment, not that the missing fact became known.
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

// missingFields is the ONE mapping from every field windowfeed can emit to bridge input.
// Unknown fields are repositoryUnread, never a zero/no-op row. Group-only and historical
// queue-outcome fields are not inputs: run queue state replaces the recorded stays/groups.
var missingFields = map[string]effect{
	"draft_head_ref_base_ref_stack_course":  state | stack,
	"reviewer_permission":                   reviews,
	"merger_write_permission":               reviews,
	"forward_merge_carry":                   reviews,
	"required_check_contexts_course":        checks | approvalCheck,
	"required_check_context_results":        checks | approvalCheck,
	"directional_base_below_conflicts":      0, // no conflict answers are supplied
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
	"own_priority":                          0, // BuildSnapshot reads resolved priority, not own priority
	"created":                               0, // open is independently nullable
	"merge_commit":                          0,
	"queue_membership":                      0, // membership is the run's, not the feed's
	"queue_entry":                           0,
	"queue_exit_cause":                      0,
	"queue_merge_commit":                    0,
	"end":                                   0, // recorded merge groups are not the run's groups
	"conclusion":                            0,
	"head_branch":                           0,
	"merge_after_completion_coverage_peers": 0, // no such bridge input
	"queue_cap_read_gaps":                   0, // queueCap 0; queue and QueueReadAt come from the run
	"queue_settings_history":                0, // no evaluator cap is inferred from GitHub's settings
	"observation_coverage":                  0, // individual missing facts below remain unread
}

// applyMissing keeps unknown fields fail-closed even when they occur on just one pull or issue.
// A repository field is applied to all pulls; a pull/issue field only to its own pull.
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

// snapshot uses short-lived per-moment views: pulls at the same reached moment share a feed
// projection, but a run never retains every full projection of its history.
func snapshot(feed *windowfeed.Feed, q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time) (bridge.SnapshotInput, map[int][]string) {
	views := make(map[time.Time]*windowfeed.View)
	viewAt := func(moment time.Time) *windowfeed.View {
		moment = moment.UTC()
		if v, held := views[moment]; held {
			return v
		}
		if feed != nil {
			if projected, err := feed.At(moment); err == nil && len(projected) == 1 {
				views[moment] = &projected[0]
				return &projected[0]
			}
		}
		return nil
	}
	repo := viewAt(at)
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
		if view := viewAt(pull.Reached(at)); view != nil {
			if place := slices.IndexFunc(view.PullRequests, func(p windowfeed.PullRequest) bool { return p.Number == pull.Number }); place >= 0 {
				observed = &view.PullRequests[place]
			}
		} else {
			in.ReadAt = nil
		}
		// A run's merge wins over the recorded merge. A reached non-merge close removes a
		// pull only outside the run's queue/waiting entries; unknown open state stays in.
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
				facts := bridge.IssueFacts{Project: issue.Project}
				var rankAt, priorityAt time.Time
				for _, value := range issue.BoardRank {
					if !value.At.Before(rankAt) {
						facts.Rank, rankAt = value.Rank, value.At
					}
				}
				for _, value := range issue.ResolvedPriority {
					if !value.At.Before(priorityAt) {
						priorityAt, facts.Priority = value.At, nil
						if value.Priority != "" {
							number, err := strconv.Atoi(strings.TrimPrefix(value.Priority, "P"))
							if err == nil {
								facts.Priority = &number
							} else {
								fields = append(fields, windowfeed.Missing{Field: "resolved_priority"})
							}
						}
					}
				}
				in.Issues[issue.Key] = facts
				fields = append(fields, issue.Missing...)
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

func init() {
	var params []sim.Param
	for _, description := range sim.Rules.Describe(sim.Merge) {
		if description.Name == "github-queue" {
			params = description.Params
			break
		}
	}
	if err := sim.Register(sim.Rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "recorded-window", Doc: "observe the merge window's own verdicts at recorded queue entries, without gating GitHub's queue; no cap (queueCap 0), review mode",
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
