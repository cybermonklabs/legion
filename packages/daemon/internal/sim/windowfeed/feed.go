// Package windowfeed projects recorded window facts onto chronological moments. It reads no
// store, runs no simulation and makes no readiness, rank, conflict or queue-order decision.
package windowfeed

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Missing names an observation that the projection cannot supply. An omitted fact is not a
// negative answer. Reasons describe the record, not an evaluator's decision about it.
type Missing struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// View is one repository's recorded facts at At. Reviews remain raw observations,
// and Runs are Actions workflows, not check contexts. Optional recorded courses
// supply the separately named facts only over their readable intervals.
// CompleteRead is the newest complete read of the queue and approvals by At,
// nil where none is held. Missing names everything the view cannot supply.
type View struct {
	Repo             string                   `json:"repo"`
	At               time.Time                `json:"at"`
	BaseBranch       string                   `json:"baseBranch,omitempty"`
	BaseSHA          string                   `json:"baseSha,omitempty"`
	CompleteRead     *time.Time               `json:"completeRead,omitempty"`
	RequiredChecks   map[string][]string      `json:"requiredChecks,omitempty"`
	PullRequests     []PullRequest            `json:"pullRequests"`
	MergeGroups      []MergeGroup             `json:"mergeGroups"`
	Unreadable       []window.UnreadableInput `json:"unreadable,omitempty"`
	MissingAncestors []string                 `json:"missingAncestors,omitempty"`
	Missing          []Missing                `json:"missing"`
}

// PullRequest keeps collection-time RecordedBase separate from the optional
// historical BaseRef. A reached review exposes its dismissal only from that time.
type PullRequest struct {
	Number              int                   `json:"number"`
	Created             *time.Time            `json:"created,omitempty"`
	Open                *bool                 `json:"open"`
	Closed              *time.Time            `json:"closed,omitempty"`
	Merged              *time.Time            `json:"merged,omitempty"`
	MergeCommit         string                `json:"mergeCommit,omitempty"`
	HeadSHA             string                `json:"headSha,omitempty"`
	RecordedBase        string                `json:"recordedBase,omitempty"`
	BaseChanges         []time.Time           `json:"baseChanges,omitempty"`
	OtherProject        bool                  `json:"otherProject,omitempty"`
	Attribution         string                `json:"attribution"`
	Issue               *Issue                `json:"issue,omitempty"`
	Queue               Queue                 `json:"queue"`
	Reviews             []window.Review       `json:"reviews"`
	Runs                []window.CheckRun     `json:"runs"`
	Draft               *bool                 `json:"draft,omitempty"`
	HeadRef             string                `json:"headRef,omitempty"`
	BaseRef             string                `json:"baseRef,omitempty"`
	Stack               *StackPlace           `json:"stack,omitempty"`
	StackKnown          bool                  `json:"stackKnown,omitempty"`
	ChecksHead          string                `json:"checksHead,omitempty"`
	CheckRuns           []window.HeadCheckRun `json:"checkRuns,omitempty"`
	Statuses            []window.HeadStatus   `json:"statuses,omitempty"`
	ReviewerPermissions []ReviewPermission    `json:"reviewerPermissions,omitempty"`
	ReviewsRead         bool                  `json:"reviewsRead,omitempty"`
	Missing             []Missing             `json:"missing,omitempty"`
}

// StackPlace is membership read at the moment. Number zero means no stack;
// a nonzero number needs a trunk before StackKnown can be true.
type StackPlace struct {
	Number int    `json:"number"`
	Trunk  string `json:"trunk,omitempty"`
}

// ReviewPermission is the reviewer's effective permission at submission, not at
// the projected moment. An empty Level is unread and has a named missing entry.
type ReviewPermission struct {
	ReviewID int64     `json:"reviewId,omitempty"`
	Reviewer string    `json:"reviewer"`
	At       time.Time `json:"at"`
	Level    string    `json:"level,omitempty"`
}

// Issue preserves the observed priority and board-rank courses without resolving or ordering
// them again. An empty course is unknown, not a known absent priority or lowest rank. A recorded
// empty priority value, in contrast, remains an observation in OwnPriority or ResolvedPriority.
type Issue struct {
	Key              string                   `json:"key"`
	Project          string                   `json:"project,omitempty"`
	OwnPriority      []window.PriorityAt      `json:"ownPriority"`
	ResolvedPriority []window.ResolvedAt      `json:"resolvedPriority"`
	BoardRank        []window.RankAt          `json:"boardRank"`
	Predecessors     []window.PredecessorLink `json:"predecessors,omitempty"`
	Missing          []Missing                `json:"missing,omitempty"`
}

// Queue contains observed stays only. Member is unknown before the first reached entry or exit; a
// recorded exit makes it false unless another observed stay is active. No queue head SHA is
// recorded for a stay, so this type deliberately has none: merge-group run heads are separate.
type Queue struct {
	Member *bool       `json:"member"`
	Stays  []QueueStay `json:"stays"`
}

// QueueStay is a recorded window.QueueStay as reached at a moment, with the same fields and JSON
// names. Entered is nil, and omitted, where the window records an exit with no entry: the pull
// then names queue_entry missing, and the stay is absent before that exit. The exit fields,
// EventID included, appear only from the exit.
type QueueStay struct {
	Entered         *time.Time `json:"entered,omitempty"`
	Exited          time.Time  `json:"exited,omitzero"`
	EventID         int64      `json:"eventId,omitempty"`
	ExitCause       string     `json:"exitCause,omitempty"`
	ExitCauseSource string     `json:"exitCauseSource,omitempty"`
	GitHubReason    string     `json:"githubReason,omitempty"`
	Merged          bool       `json:"merged,omitempty"`
	MergeCommit     string     `json:"mergeCommit,omitempty"`
}

// MergeGroup is an observed group, with workflow head SHAs in Runs. Its end and conclusion
// appear only at the recorded end boundary, so completed workflow observations remain readable.
type MergeGroup struct {
	PullRequest int               `json:"pullRequest"`
	Base        string            `json:"base,omitempty"`
	BaseSHA     string            `json:"baseSha,omitempty"`
	HeadBranch  string            `json:"headBranch,omitempty"`
	Start       time.Time         `json:"start"`
	End         *time.Time        `json:"end,omitempty"`
	Conclusion  string            `json:"conclusion,omitempty"`
	Runs        []window.CheckRun `json:"runs"`
	Missing     []Missing         `json:"missing,omitempty"`
}

// Feed selects its repositories in New, and builds its moment index, its view index and its
// index of each repository's transitions once, each on first use, so concurrent Moments, At,
// Select, CompleteRead and Transitions calls are safe. The input Window must remain immutable for
// the Feed's lifetime. Returned values are read-only; no input is mutated or deeply copied, and
// pulls that link one issue share its projected Issue within a call. Course ties keep their
// recorded order; repository and pull order are lexical repository name and increasing pull
// number, never merge-window rank.
type Feed struct {
	window *window.Window
	repos  []repository

	momentsOnce     sync.Once
	moments         []time.Time
	viewsOnce       sync.Once
	views           []viewIndex // one for each of repos, in the same order
	transitionsOnce sync.Once
	transitions     [][]time.Time // one for each of repos, in the same order
}

type repository struct {
	name   string
	record *window.Repository
}

// viewIndex is one selected repository's pull presentation order and read gaps, whether any of its
// pull requests links an issue, and the places of its unread spans by subject ("" holding the spans
// of every subject) and of its permission spans by login, each in recorded order.
type viewIndex struct {
	pulls       []int
	unreadable  []window.UnreadableInput
	branches    []string
	linked      bool
	spans       map[string][]int
	permissions map[string][]int
}

// New selects repositories, or all recorded repositories when names is empty. Repeated names
// select a repository once. An unknown or unread repository is an error, not an empty clean view,
// and so is a repository whose complete reads are out of time order or hold the zero time
// (window.Repository.CheckCompleteReads), which no reader of the newest read at a moment can read.
func New(w *window.Window, names []string) (*Feed, error) {
	if w == nil {
		return nil, fmt.Errorf("windowfeed: no window")
	}
	if w.Format != window.Format {
		return nil, fmt.Errorf("windowfeed: format %d, want %d", w.Format, window.Format)
	}
	selected := slices.Clone(names)
	if len(selected) == 0 {
		for name := range w.Repositories {
			selected = append(selected, name)
		}
	}
	slices.Sort(selected)
	selected = slices.Compact(selected)
	f := &Feed{window: w, repos: make([]repository, 0, len(selected))}
	for _, name := range selected {
		r := w.Repositories[name]
		if r == nil {
			return nil, fmt.Errorf("windowfeed: unknown or unread repository %q", name)
		}
		if err := r.CheckCompleteReads(); err != nil {
			return nil, fmt.Errorf("windowfeed: repository %q: %w", name, err)
		}
		if err := r.CheckRecordedFacts(); err != nil {
			return nil, fmt.Errorf("windowfeed: repository %q: %w", name, err)
		}
		f.repos = append(f.repos, repository{name: name, record: r})
	}
	return f, nil
}

// Repositories returns the selected names in deterministic order.
func (f *Feed) Repositories() []string {
	names := make([]string, len(f.repos))
	for i, r := range f.repos {
		names[i] = r.name
	}
	return names
}

// Missing returns unsupported capabilities common to the selected repositories.
// A kind no selected repository lacks is omitted here; each moment's view still
// names incomplete coverage and individual unread subjects independently.
func (f *Feed) Missing() []Missing {
	recorded := true
	for _, r := range f.repos {
		recorded = recorded && len(r.record.CompleteReads) > 0
	}
	return slices.DeleteFunc(unsupported(recorded), func(m Missing) bool {
		for _, r := range f.repos {
			if kind := factFields[m.Field]; kind != "" {
				if !slices.ContainsFunc(r.record.RecordedFacts, func(f window.RecordedFact) bool { return f.Kind == kind }) {
					return false
				}
			} else if m.Field != "other_project_attribution_rank" || !linkedIssues(r.record) {
				return false
			}
		}
		return len(f.repos) > 0
	})
}

// Moments returns start followed by the deduplicated recorded changes in (start, end], within
// the window's input reach. It invents no ticks and does not force an unobserved end boundary.
func (f *Feed) Moments(start, end time.Time) ([]time.Time, error) {
	if err := f.inReach(start); err != nil {
		return nil, err
	}
	if err := f.inReach(end); err != nil {
		return nil, err
	}
	if end.Before(start) {
		return nil, fmt.Errorf("windowfeed: end precedes start")
	}
	f.momentsOnce.Do(f.indexMoments)
	lo, found := slices.BinarySearchFunc(f.moments, start, time.Time.Compare)
	if found {
		lo++
	}
	hi, found := slices.BinarySearchFunc(f.moments, end, time.Time.Compare)
	if found {
		hi++
	}
	out := make([]time.Time, 1, 1+hi-lo)
	out[0] = start.UTC()
	return append(out, f.moments[lo:hi]...), nil
}

// CompleteRead is the newest complete read of the selected repository repo at or before at
// (window.Repository.CompleteReadAt), nil where the record holds none by then, and whether the
// record holds any complete read of repo at all: a repository whose record holds none says
// nothing of when it was read, and one whose record holds some but none by at was not read in
// full yet. A moment outside the input reach and a repository not selected are refused.
func (f *Feed) CompleteRead(repo string, at time.Time) (*time.Time, bool, error) {
	if err := f.inReach(at); err != nil {
		return nil, false, err
	}
	i, err := f.selected(repo)
	if err != nil {
		return nil, false, err
	}
	r := f.repos[i].record
	read, ok := r.CompleteReadAt(at)
	if !ok {
		return nil, len(r.CompleteReads) > 0, nil
	}
	read = read.UTC()
	return &read, true, nil
}

// Transitions returns the selected repository repo's recorded merge boundaries and complete
// reads in (start, end], sorted and deduplicated: each merge of a base commit onto the recorded
// default branch that the view's reader can select (window.BaseCommit.OnBranch), each pull
// request's recorded merge and close, and each complete read (window.Repository.CompleteReads).
// Each is a moment of Moments too. It invents no moment between them, and refuses a moment
// outside the input reach, an end before start and a repository not selected.
func (f *Feed) Transitions(repo string, start, end time.Time) ([]time.Time, error) {
	if err := f.inReach(start); err != nil {
		return nil, err
	}
	if err := f.inReach(end); err != nil {
		return nil, err
	}
	if end.Before(start) {
		return nil, fmt.Errorf("windowfeed: end precedes start")
	}
	i, err := f.selected(repo)
	if err != nil {
		return nil, err
	}
	f.transitionsOnce.Do(f.indexTransitions)
	moments := f.transitions[i]
	lo, found := slices.BinarySearchFunc(moments, start, time.Time.Compare)
	if found {
		lo++
	}
	hi, found := slices.BinarySearchFunc(moments, end, time.Time.Compare)
	if found {
		hi++
	}
	return slices.Clone(moments[lo:hi]), nil
}

// indexTransitions collects each selected repository's merge boundaries and complete reads
// (Transitions), sorted and deduplicated.
func (f *Feed) indexTransitions() {
	f.transitions = make([][]time.Time, len(f.repos))
	for i, selected := range f.repos {
		r := selected.record
		var moments []time.Time
		add := func(at time.Time) {
			if !at.IsZero() {
				moments = append(moments, at.UTC())
			}
		}
		for _, c := range r.BaseCommits {
			if c.OnBranch(r.BaseBranch) {
				add(c.At)
			}
		}
		for _, p := range r.PullRequests {
			add(p.Merged)
			add(p.Closed)
		}
		for _, at := range r.CompleteReads {
			add(at)
		}
		slices.SortFunc(moments, time.Time.Compare)
		f.transitions[i] = slices.CompactFunc(moments, time.Time.Equal)
	}
}

// selected is the place of the selected repository repo in f.repos, or the refusal of a
// repository New did not select.
func (f *Feed) selected(repo string) (int, error) {
	i, found := slices.BinarySearchFunc(f.repos, repo, func(r repository, name string) int {
		return cmp.Compare(r.name, name)
	})
	if !found {
		return 0, fmt.Errorf("windowfeed: repository %q not selected", repo)
	}
	return i, nil
}

// At projects the observations reached by at. A view outside the recorded input reach is
// refused, rather than extending the last observation indefinitely past the window.
func (f *Feed) At(at time.Time) ([]View, error) {
	if err := f.inReach(at); err != nil {
		return nil, err
	}
	f.viewsOnce.Do(f.indexViews)
	issues := make(map[string]*Issue)
	views := make([]View, 0, len(f.repos))
	for i, selected := range f.repos {
		r, index := selected.record, &f.views[i]
		v := f.repositoryAt(i, at)
		for _, j := range index.pulls {
			f.appendPullAt(&v, &r.PullRequests[j], r, index, at, issues)
		}
		for j := range r.MergeGroups {
			appendGroupAt(&v, &r.MergeGroups[j], r.BaseBranch, at)
		}
		views = append(views, v)
	}
	return views, nil
}

// Select projects one selected repository at `at` as At does, keeping only the pull requests
// numbered in pulls and the merge groups of the pull requests numbered in groups.
func (f *Feed) Select(repo string, at time.Time, pulls, groups []int) (View, error) {
	if err := f.inReach(at); err != nil {
		return View{}, err
	}
	i, err := f.selected(repo)
	if err != nil {
		return View{}, err
	}
	f.viewsOnce.Do(f.indexViews)
	r, index := f.repos[i].record, &f.views[i]
	v := f.repositoryAt(i, at)
	if len(pulls) > 0 {
		issues := make(map[string]*Issue)
		wanted := slices.Clone(pulls)
		slices.Sort(wanted)
		wanted = slices.Compact(wanted)
		for _, number := range wanted {
			pos, ok := slices.BinarySearchFunc(index.pulls, number, func(j, target int) int {
				return cmp.Compare(r.PullRequests[j].Number, target)
			})
			if !ok {
				continue
			}
			for ; pos < len(index.pulls) && r.PullRequests[index.pulls[pos]].Number == number; pos++ {
				f.appendPullAt(&v, &r.PullRequests[index.pulls[pos]], r, index, at, issues)
			}
		}
	}
	if len(groups) > 0 {
		wanted := slices.Clone(groups)
		slices.Sort(wanted)
		wanted = slices.Compact(wanted)
		for j := range r.MergeGroups {
			g := &r.MergeGroups[j]
			if _, ok := slices.BinarySearch(wanted, g.PullRequest); ok {
				appendGroupAt(&v, g, r.BaseBranch, at)
			}
		}
	}
	return v, nil
}

func (f *Feed) repositoryAt(i int, at time.Time) View {
	selected := f.repos[i]
	r, index := selected.record, &f.views[i]
	recorded := len(r.CompleteReads) > 0
	v := View{Repo: selected.name, At: at.UTC(), BaseBranch: r.BaseBranch,
		PullRequests: []PullRequest{}, MergeGroups: []MergeGroup{}, MissingAncestors: f.window.MissingAncestors, Missing: repositoryMissing(r, at, recorded, index.linked)}
	if read, ok := r.CompleteReadAt(at); ok {
		read = read.UTC()
		v.CompleteRead = &read
	} else if recorded {
		v.Missing = append(v.Missing, Missing{"complete_read", "the record holds no complete read of the queue and approvals by this moment"})
	}
	if r.BaseBranch == "" {
		v.Missing = append(v.Missing, Missing{"base_branch", "not recorded"})
	}
	// BaseAt is the window's canonical reader: it selects the last commit merged by at that is
	// on the recorded default branch, and skips every commit labeled with another branch. It
	// also accepts a commit that names no branch. Such a selection is the only one that fails
	// the check below, and its SHA stays missing: the record does not say the commit is on the
	// default branch. No earlier commit is searched for in its place, and no branch is inferred.
	place := r.BaseAt(r.BaseBranch, at)
	if place < 0 {
		v.Missing = append(v.Missing, Missing{"base_sha", "no default-branch base commit observed by this moment"})
	} else if c := r.BaseCommits[place]; r.BaseBranch == "" || c.Branch != r.BaseBranch {
		v.Missing = append(v.Missing, Missing{"base_sha", "the selected base commit names no branch"})
	} else if v.BaseSHA = r.BaseSHA(place); v.BaseSHA == "" {
		v.Missing = append(v.Missing, Missing{"base_sha", "base commit SHA not recorded"})
	}
	for _, branch := range index.branches {
		if !r.RecordedAt(window.FactRequiredChecks, at) {
			break
		}
		if contexts, read := r.RequiredContextsAt(branch, at); read {
			if v.RequiredChecks == nil {
				v.RequiredChecks = make(map[string][]string)
			}
			v.RequiredChecks[branch] = contexts
		}
	}
	if r.RecordedAt(window.FactRequiredChecks, at) {
		if _, read := v.RequiredChecks[r.BaseBranch]; !read {
			v.Missing = append(v.Missing, Missing{"required_check_contexts_course", "the default branch's required contexts were not read at this moment"})
		}
	}
	for _, span := range r.UnreadSpans {
		if span.Covers(at) {
			v.Missing = append(v.Missing, unreadMissing(span))
		}
	}
	v.Unreadable = index.unreadable
	if len(v.Unreadable) > 0 {
		v.Missing = append(v.Missing, Missing{"unreadable_inputs", "see unreadable; entries have no observation time"})
	}
	return v
}

func (f *Feed) appendPullAt(v *View, p *window.PullRequest, r *window.Repository, index *viewIndex, at time.Time, issues map[string]*Issue) {
	if !p.Created.IsZero() && p.Created.After(at) {
		return
	}
	projected := f.pullAt(p, r, index, at, issues)
	if projected.ReviewsRead && len(v.Unreadable) > 0 {
		subject := fmt.Sprintf("%s#%d", v.Repo, p.Number)
		if slices.ContainsFunc(v.Unreadable, func(gap window.UnreadableInput) bool {
			return (gap.Kind == "timeline" || gap.Kind == "pull-request") && gap.Subject == subject
		}) {
			projected.ReviewsRead = false
			projected.Missing = append(projected.Missing, Missing{"review_observations", "the pull request's review timeline was not read in full"})
		}
	}
	v.PullRequests = append(v.PullRequests, projected)
}

func appendGroupAt(v *View, g *window.MergeGroup, base string, at time.Time) {
	if observed(g.Start, at) {
		v.MergeGroups = append(v.MergeGroups, groupAt(g, base, at))
	}
}

// groupAt projects an observed group. Its end and conclusion appear only from the recorded end.
func groupAt(g *window.MergeGroup, base string, at time.Time) MergeGroup {
	out := MergeGroup{PullRequest: g.PullRequest, Base: g.Base, BaseSHA: g.BaseSHA,
		HeadBranch: g.HeadBranch, Start: g.Start, Runs: runsAt(g.Runs, at)}
	ended := observed(g.End, at)
	if ended {
		end := g.End
		out.End, out.Conclusion = &end, g.Conclusion
	} else {
		out.Missing = append(out.Missing, Missing{"end", "no group end observed by this moment"})
	}
	if g.Base == "" || g.Base != base {
		out.Missing = append(out.Missing, Missing{"base_branch", "missing or different from recorded default branch"})
	}
	if g.BaseSHA == "" {
		out.Missing = append(out.Missing, Missing{"base_sha", "not recorded"})
	}
	if ended && g.Conclusion == "" {
		out.Missing = append(out.Missing, Missing{"conclusion", "not recorded at group end"})
	}
	if g.HeadBranch == "" {
		out.Missing = append(out.Missing, Missing{"head_branch", "not recorded"})
	}
	if !slices.ContainsFunc(out.Runs, func(run window.CheckRun) bool { return run.HeadSHA != "" }) {
		out.Missing = append(out.Missing, Missing{"head_sha", "no workflow head observed"})
	}
	return out
}

// indexViews orders each selected repository's pulls and classifies each read gap once. A gap
// whose subject names a recorded repository belongs to that repository's view. Any other gap,
// file paths included, may describe a global read and stays in every view, except a
// repository-kind gap that names an unrecorded repository. The format has no typed scope.
func (f *Feed) indexViews() {
	f.views = make([]viewIndex, len(f.repos))
	byName := make(map[string]*viewIndex, len(f.repos))
	for i, selected := range f.repos {
		r := selected.record
		pulls := r.PullRequests
		order := make([]int, len(pulls))
		for j := range order {
			order[j] = j
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(pulls[a].Number, pulls[b].Number) })
		f.views[i].pulls = order
		for _, step := range r.RequiredChecks {
			f.views[i].branches = append(f.views[i].branches, step.Branch)
		}
		slices.Sort(f.views[i].branches)
		f.views[i].branches = slices.Compact(f.views[i].branches)
		f.views[i].linked = linkedIssues(r)
		f.views[i].spans = make(map[string][]int)
		for j := range r.UnreadSpans {
			subject := r.UnreadSpans[j].Subject
			f.views[i].spans[subject] = append(f.views[i].spans[subject], j)
		}
		f.views[i].permissions = make(map[string][]int)
		for j := range r.Permissions {
			login := r.Permissions[j].Login
			f.views[i].permissions[login] = append(f.views[i].permissions[login], j)
		}
		byName[selected.name] = &f.views[i]
	}
	for _, unread := range f.window.Unreadable {
		owned := false
		if unread.Subject != "" {
			for name := range f.window.Repositories {
				if repositorySubject(unread.Subject, name) {
					owned = true
					if index := byName[name]; index != nil {
						index.unreadable = append(index.unreadable, unread)
					}
				}
			}
		}
		if !owned && (unread.Subject == "" || unread.Kind != "repository") {
			for i := range f.views {
				f.views[i].unreadable = append(f.views[i].unreadable, unread)
			}
		}
	}
}

// repositorySubject reports whether subject names the repository name exactly, or name followed
// by '#', ':' or ' '; any other continuation is another name.
func repositorySubject(subject, name string) bool {
	rest, ok := strings.CutPrefix(subject, name)
	return ok && (rest == "" || rest[0] == '#' || rest[0] == ':' || rest[0] == ' ')
}

func (f *Feed) inReach(at time.Time) error {
	start := f.window.From.Add(-time.Duration(f.window.Before))
	if at.IsZero() || at.Before(start) || at.After(f.window.End()) {
		return fmt.Errorf("windowfeed: moment %s outside input reach [%s, %s]", at.Format(time.RFC3339Nano), start.Format(time.RFC3339Nano), f.window.End().Format(time.RFC3339Nano))
	}
	return nil
}

// indexMoments collects the selected repositories' recorded change times, sorted and
// deduplicated. Each issue's courses are read once, however many selected pulls link it.
func (f *Feed) indexMoments() {
	var moments []time.Time
	add := func(at time.Time) {
		if !at.IsZero() {
			moments = append(moments, at.UTC())
		}
	}
	addRuns := func(runs []window.CheckRun) {
		for _, run := range runs {
			add(run.Created)
			add(run.Started)
			add(run.Ended)
		}
	}
	issues := make(map[string]bool)
	for _, selected := range f.repos {
		r := selected.record
		recordedMoments(r, add)
		// A base commit changes the view only where the canonical reader can select it for the
		// recorded default branch: a commit of that branch, or one that names no branch.
		for _, c := range r.BaseCommits {
			if c.OnBranch(r.BaseBranch) {
				add(c.At)
			}
		}
		// A complete read changes the view's newest complete read (View.CompleteRead).
		for _, at := range r.CompleteReads {
			add(at)
		}
		for _, g := range r.MergeGroups {
			add(g.Start)
			add(g.End)
			addRuns(g.Runs)
		}
		for _, p := range r.PullRequests {
			add(p.Created)
			add(p.Closed)
			add(p.Merged)
			for _, at := range p.BaseChanges {
				add(at)
			}
			for _, h := range p.Heads {
				add(h.At)
			}
			for _, review := range p.Reviews {
				add(review.At)
				add(review.Dismissed)
			}
			addRuns(p.Checks)
			for _, stay := range p.QueueStays {
				add(stay.Entered)
				add(stay.Exited)
			}
			key := p.IssueKey()
			if issues[key] {
				continue
			}
			issues[key] = true
			if issue := f.window.Issues[key]; issue != nil {
				for _, priority := range issue.Priority {
					add(priority.At)
				}
				for _, priority := range issue.ResolvedPriority {
					add(priority.At)
				}
				for _, rank := range issue.Rank {
					add(rank.At)
				}
				for _, link := range issue.Predecessors {
					add(link.From)
					add(link.To)
				}
			}
		}
	}
	slices.SortFunc(moments, time.Time.Compare)
	f.moments = slices.CompactFunc(moments, time.Time.Equal)
}

func (f *Feed) pullAt(p *window.PullRequest, r *window.Repository, index *viewIndex, at time.Time, issues map[string]*Issue) PullRequest {
	out := PullRequest{Number: p.Number, HeadSHA: p.HeadAt(at), RecordedBase: p.Base,
		Attribution: "unknown", Reviews: []window.Review{}, Runs: runsAt(p.Checks, at),
		Queue:   Queue{Stays: []QueueStay{}},
		Missing: []Missing{{"queue_head_sha", "QueueStay records no head SHA"}}}
	if out.HeadSHA != "" && !slices.ContainsFunc(p.Heads, func(h window.PRHead) bool {
		return h.SHA == out.HeadSHA && observed(h.At, at)
	}) {
		out.HeadSHA = ""
	}
	if observed(p.Created, at) {
		created, open := p.Created, true
		out.Created, out.Open = &created, &open
	}
	if p.Created.IsZero() {
		out.Missing = append(out.Missing, Missing{"created", "creation time not recorded"})
	}
	if observed(p.Closed, at) {
		closed, open := p.Closed, false
		out.Closed, out.Open = &closed, &open
	}
	if observed(p.Merged, at) {
		merged, open := p.Merged, false
		out.Merged, out.Open, out.MergeCommit = &merged, &open, p.MergeCommit
		if p.MergeCommit == "" {
			out.Missing = append(out.Missing, Missing{"merge_commit", "not recorded at merge"})
		}
	}
	unknownLifecycle := p.Closed.IsZero() && p.Merged.IsZero() && p.State != "open"
	if unknownLifecycle {
		out.Open = nil
	}
	if out.Open == nil {
		reason := "no creation, close or merge observed by this moment"
		if unknownLifecycle {
			reason = "terminal or unknown state without a lifecycle time"
		}
		out.Missing = append(out.Missing, Missing{"open", reason})
	}
	if out.HeadSHA == "" {
		out.Missing = append(out.Missing, Missing{"head_sha", "no head observed by this moment"})
	}
	baseChangePending := false
	for _, changed := range p.BaseChanges {
		if changed.After(at) {
			baseChangePending = true
		} else if !changed.IsZero() {
			out.BaseChanges = append(out.BaseChanges, changed)
		}
	}
	if baseChangePending {
		out.Missing = append(out.Missing, Missing{"base_branch", "the recorded base is the one after a base change this moment has not reached"})
	} else if p.Base == "" || p.Base != r.BaseBranch {
		out.Missing = append(out.Missing, Missing{"base_branch", "missing or different from recorded default branch"})
	}
	untimedReview := false
	for _, review := range p.Reviews {
		if observed(review.At, at) {
			if !observed(review.Dismissed, at) {
				review.Dismissed = time.Time{}
			}
			out.Reviews = append(out.Reviews, review)
		} else if review.At.IsZero() {
			untimedReview = true
		}
	}
	if (len(out.Reviews) == 0 && !r.RecordedAt(window.FactReviewerPermission, at)) || untimedReview {
		out.Missing = append(out.Missing, Missing{"review_observations", "no observations reached or an observation lacks time; absence is not no reviews"})
	}
	if len(out.Runs) == 0 {
		out.Missing = append(out.Missing, Missing{"workflow_observations", "no timed runs reached; absence is not passing checks"})
	}
	out.OtherProject = p.OtherProject
	active, exited, noEntry, noCause, noCommit := false, false, false, false, false
	for i := range p.QueueStays {
		stay := &p.QueueStays[i]
		var view QueueStay
		switch {
		case stay.Entered.After(at):
			continue
		case observed(stay.Exited, at):
			exited = true
			noCause = noCause || stay.ExitCause == ""
			noCommit = noCommit || (stay.Merged && stay.MergeCommit == "")
			view = QueueStay{Exited: stay.Exited, EventID: stay.EventID, ExitCause: stay.ExitCause,
				ExitCauseSource: stay.ExitCauseSource, GitHubReason: stay.GitHubReason,
				Merged: stay.Merged, MergeCommit: stay.MergeCommit}
		case stay.Entered.IsZero():
			continue
		default:
			active = true
		}
		if stay.Entered.IsZero() {
			noEntry = true
		} else {
			entered := stay.Entered
			view.Entered = &entered
		}
		out.Queue.Stays = append(out.Queue.Stays, view)
	}
	if active || exited {
		out.Queue.Member = &active
	} else {
		out.Missing = append(out.Missing, Missing{"queue_membership", "no queue entry observed by this moment"})
	}
	if noEntry {
		out.Missing = append(out.Missing, Missing{"queue_entry", "a reached queue exit has no recorded entry"})
	}
	if noCause {
		out.Missing = append(out.Missing, Missing{"queue_exit_cause", "not recorded at a reached queue exit"})
	}
	if noCommit {
		out.Missing = append(out.Missing, Missing{"queue_merge_commit", "not recorded at a reached merged queue exit"})
	}
	if p.OtherProject {
		out.Attribution = "other_project"
	}
	key := p.IssueKey()
	if key != "" {
		if out.Issue = issues[key]; out.Issue == nil {
			out.Issue = f.issueAt(key, at)
			issues[key] = out.Issue
		}
		out.Attribution = "recorded_issue"
	}
	if out.Issue == nil {
		out.Missing = append(out.Missing, Missing{"issue_attribution_and_rank", "no recorded issue; other-project or unknown is not lowest rank"})
	}
	projectRecorded(&out, p, r, index, at)
	return out
}

func (f *Feed) issueAt(key string, at time.Time) *Issue {
	out := &Issue{Key: key, OwnPriority: []window.PriorityAt{}, ResolvedPriority: []window.ResolvedAt{}, BoardRank: []window.RankAt{}}
	if issue := f.window.Issues[key]; issue != nil {
		out.Project = issue.Project
		for _, value := range issue.Priority {
			if observed(value.At, at) {
				out.OwnPriority = append(out.OwnPriority, value)
			}
		}
		for _, value := range issue.ResolvedPriority {
			if observed(value.At, at) {
				out.ResolvedPriority = append(out.ResolvedPriority, value)
			}
		}
		for _, value := range issue.Rank {
			if observed(value.At, at) {
				out.BoardRank = append(out.BoardRank, value)
			}
		}
		for _, link := range issue.Predecessors {
			if observed(link.From, at) {
				if !observed(link.To, at) {
					link.To = time.Time{}
				}
				out.Predecessors = append(out.Predecessors, link)
			}
		}
	}
	if out.Project == "" {
		out.Missing = append(out.Missing, Missing{"project", "not recorded"})
	}
	if len(out.OwnPriority) == 0 {
		out.Missing = append(out.Missing, Missing{"own_priority", "no observation reached"})
	}
	if len(out.ResolvedPriority) == 0 {
		out.Missing = append(out.Missing, Missing{"resolved_priority", "no observation reached; no ancestor walk is performed"})
	}
	if len(out.BoardRank) == 0 {
		out.Missing = append(out.Missing, Missing{"board_rank", "no observation reached"})
	}
	return out
}

func observed(when, at time.Time) bool { return !when.IsZero() && !when.After(at) }

func runsAt(runs []window.CheckRun, at time.Time) []window.CheckRun {
	out := make([]window.CheckRun, 0, len(runs))
	for _, run := range runs {
		if !observed(run.Created, at) && !observed(run.Started, at) && !observed(run.Ended, at) {
			continue
		}
		if !observed(run.Created, at) {
			run.Created = time.Time{}
		}
		if !observed(run.Started, at) {
			run.Started, run.Attempt = time.Time{}, 0
		}
		if !observed(run.Ended, at) {
			run.Ended, run.Status, run.Conclusion = time.Time{}, "", ""
		}
		out = append(out, run)
	}
	return out
}

// unsupported is the evaluator inputs this format cannot establish. Queue stays never establish a
// queue's capacity; complete queue-read coverage is unsupported too (queue_cap_read_gaps) unless
// readsRecorded says the record holds complete reads (window.Repository.CompleteReads), and then
// capacity alone is (queue_capacity).
func unsupported(readsRecorded bool) []Missing {
	queue := Missing{"queue_cap_read_gaps", "queue stays do not establish capacity or complete queue-read coverage"}
	if readsRecorded {
		queue = Missing{"queue_capacity", "queue stays and complete reads do not establish capacity"}
	}
	return []Missing{
		{"required_check_contexts_course", "workflow names are not required-check contexts; no requirement course is recorded"},
		{"required_check_context_results", "workflow runs do not supply required check-context results"},
		{"reviewer_permission", "reviews do not record reviewer permission or standing approval"},
		{"merger_write_permission", "no merger write permission is recorded"},
		{"draft_course", "no draft course is recorded"},
		{"head_ref", "no head branch name is recorded"},
		{"base_ref_course", "branch metadata and base-change times are not a base-ref course"},
		{"stack_course", "no native-stack membership and trunk course is recorded"},
		{"workflow_status_course", "only created/started/ended times are recorded; final status and conclusion are withheld until end"},
		{"forward_merge_carry", "no evaluator carry state is recorded"},
		{"directional_base_below_conflicts", "git verdicts are not evaluator directional Base/Below answers"},
		{"other_project_attribution_rank", "other-project markers do not supply another project's attribution and rank"},
		{"merge_after_completion_coverage_peers", "recorded predecessor links alone do not supply completion, coverage or peers"},
		queue,
		{"queue_settings_history", "taken settings snapshots and observed group overlap do not establish a historical capacity limit"},
		{"observation_coverage", "an export is recorded facts only, not proof, completeness or replay"},
	}
}
