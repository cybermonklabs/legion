package raw

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// commitSHA is a whole commit id as git and GitHub write it: 40 lower-case hex digits.
var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// IsCommitSHA says whether sha is a whole commit id as git and GitHub write one, which the
// reader and the collector both refuse anything else as.
func IsCommitSHA(sha string) bool { return commitSHA.MatchString(sha) }

// MergeQueueApp is the login GitHub's REST API gives its merge queue's App, the actor of each
// removal the queue makes itself.
const MergeQueueApp = "github-merge-queue[bot]"

// Merge is a first-parent commit of a base branch as GitHub's commit listing gives it: its sha, its
// committer's time, the branch, and the pull request its subject's squash suffix ` (#<n>)` names,
// 0 for none. That time estimates when the commit landed, and that number is a hint, which the
// reader holds to GitHub's record of the merge (ParsePulls, ParsePullRequest).
type Merge struct {
	SHA    string
	At     time.Time
	Branch string
	PR     int
}

// ParseMerges reads pages of GitHub's commit listing of one base branch
// (GET /repos/<owner>/<name>/commits?sha=<branch>&since=<t>, each page newest first) and returns
// the branch's first-parent commits among them, oldest first: the walk from the first page's first
// commit, the branch's tip, along each commit's first parent through every listed commit, whatever
// its time, since a first parent can be committed after its child. The walk ends at a root commit
// or at the first commit whose first parent no page holds, and ParseMerges also returns that
// parent, "" where the walk ended at a root or walked nothing. No page, or an empty first page, is
// a branch with no commit listed. A page that is not a list of commits, or a commit without its sha
// or committer's time, is refused.
func ParseMerges(branch string, pages ...[]byte) ([]Merge, string, error) {
	type listed struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message   string `json:"message"`
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	bySHA := make(map[string]listed)
	var head string
	for i, page := range pages {
		var commits []listed
		if err := json.Unmarshal(page, &commits); err != nil {
			return nil, "", fmt.Errorf("page %d of the commits of %s is not a list of commits: %w", i+1, branch, err)
		}
		for _, commit := range commits {
			if commit.SHA == "" || commit.Commit.Committer.Date.IsZero() {
				return nil, "", fmt.Errorf("page %d of the commits of %s lists a commit without its sha or its committer's time", i+1, branch)
			}
			bySHA[commit.SHA] = commit
		}
		if i == 0 && len(commits) > 0 {
			head = commits[0].SHA
		}
	}
	var merges []Merge
	var lacking string
	for sha := head; sha != ""; {
		commit, ok := bySHA[sha]
		if !ok {
			lacking = sha
			break
		}
		delete(bySHA, sha) // a commit is walked once, whatever a page says of its parents
		merges = append(merges, Merge{SHA: commit.SHA, At: commit.Commit.Committer.Date, Branch: branch, PR: squashedPullRequest(commit.Commit.Message)})
		sha = ""
		if len(commit.Parents) > 0 {
			sha = commit.Parents[0].SHA
		}
	}
	slices.Reverse(merges)
	return merges, lacking, nil
}

// squashSuffix is GitHub's suffix of a squash merge's subject, the pull request's number.
var squashSuffix = regexp.MustCompile(` \(#([0-9]+)\)$`)

// squashedPullRequest is the pull request a commit message's first line names by GitHub's squash
// suffix ` (#<n>)`, 0 for a first line that does not end with one.
func squashedPullRequest(message string) int {
	subject, _, _ := strings.Cut(message, "\n")
	found := squashSuffix.FindStringSubmatch(strings.TrimRight(subject, "\r"))
	if found == nil {
		return 0
	}
	number, err := strconv.Atoi(found[1])
	if err != nil {
		return 0
	}
	return number
}

// PullRequest is a pull request as GitHub's REST API serves it whole (GET
// /repos/<owner>/<name>/pulls/<n>) and in the list of a commit's pull requests: its number, state,
// author, head and base branches and commits, the repository its base lies in and that
// repository's default branch, its times, and the commit GitHub records as its merge. Merged is
// zero for a pull request that did not merge; MergeCommit is "" where GitHub names none, as the
// list of a commit's pull requests may leave it out. BaseRepo is the repository's canonical name,
// owner/name, whatever name the read took, so the pull requests of a repository GitHub renamed
// name the one it has now; it is "" where the answer read names none. DefaultBranch is the base
// repository's default branch as GitHub gave it when the pull request was read
// (base.repo.default_branch), "" where the answer names none.
type PullRequest struct {
	Number        int
	State         string
	Draft         bool
	Author        string
	HeadRef       string
	HeadSHA       string
	BaseRef       string
	BaseSHA       string
	BaseRepo      string
	DefaultBranch string
	Created       time.Time
	Closed        time.Time
	Merged        time.Time
	MergeCommit   string
}

// pullFields is a pull request as GitHub serves it, the members the reader takes.
type pullFields struct {
	Number *int    `json:"number"`
	State  *string `json:"state"`
	Draft  bool    `json:"draft"`
	User   *struct {
		Login string `json:"login"`
	} `json:"user"`
	Head *struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base *struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName      string `json:"full_name"`
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
	CreatedAt      *time.Time `json:"created_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
}

// pull is f as the reader keeps it, refusing a pull request without its number, state, head, base
// or created_at, a head or base that names no whole commit, and a merge commit that is not one.
func (f pullFields) pull() (PullRequest, error) {
	if f.Number == nil || *f.Number < 1 || f.State == nil || f.Head == nil || f.Base == nil || f.CreatedAt == nil {
		return PullRequest{}, errors.New("a pull request lacks its number, state, head, base or created_at")
	}
	pull := PullRequest{Number: *f.Number, State: *f.State, Draft: f.Draft, HeadRef: f.Head.Ref, HeadSHA: f.Head.SHA, BaseRef: f.Base.Ref,
		BaseSHA: f.Base.SHA, Created: *f.CreatedAt, MergeCommit: deref(f.MergeCommitSHA)}
	if !commitSHA.MatchString(pull.HeadSHA) || !commitSHA.MatchString(pull.BaseSHA) {
		return PullRequest{}, fmt.Errorf("the pull request #%d names its head or its base by no whole commit", pull.Number)
	}
	if pull.MergeCommit != "" && !commitSHA.MatchString(pull.MergeCommit) {
		return PullRequest{}, fmt.Errorf("the pull request #%d names the merge commit %q, no whole commit", pull.Number, pull.MergeCommit)
	}
	if f.User != nil {
		pull.Author = f.User.Login
	}
	if f.Base.Repo != nil {
		pull.BaseRepo, pull.DefaultBranch = f.Base.Repo.FullName, f.Base.Repo.DefaultBranch
	}
	if f.ClosedAt != nil {
		pull.Closed = *f.ClosedAt
	}
	if f.MergedAt != nil {
		pull.Merged = *f.MergedAt
	}
	return pull, nil
}

// ParsePullRequest reads one pull request as GitHub serves it (GET
// /repos/<owner>/<name>/pulls/<n>). It refuses an answer that is no pull request (pullFields.pull).
func ParsePullRequest(body []byte) (PullRequest, error) {
	var fields pullFields
	if err := json.Unmarshal(body, &fields); err != nil {
		return PullRequest{}, fmt.Errorf("GitHub's answer is no pull request: %w", err)
	}
	return fields.pull()
}

// ParsePulls reads a page of the pull requests GitHub associates with a commit (GET
// /repos/<owner>/<name>/commits/<sha>/pulls). It refuses a page that is no list of pull requests.
func ParsePulls(page []byte) ([]PullRequest, error) {
	var listed []pullFields
	if err := json.Unmarshal(page, &listed); err != nil {
		return nil, fmt.Errorf("GitHub's answer is no list of pull requests: %w", err)
	}
	pulls := make([]PullRequest, 0, len(listed))
	for i, fields := range listed {
		pull, err := fields.pull()
		if err != nil {
			return nil, fmt.Errorf("pull request %d of the list: %w", i+1, err)
		}
		pulls = append(pulls, pull)
	}
	return pulls, nil
}

// repositoryFields is a repository as GitHub serves it, the member the reader takes.
type repositoryFields struct {
	FullName string `json:"full_name"`
}

// repositoryName is the canonical name of a repository as GitHub writes it: owner/name.
var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// IsRepositoryName says whether name is a repository as GitHub writes one, owner/name, which
// the reader and the collector both refuse anything else as.
func IsRepositoryName(name string) bool { return repositoryName.MatchString(name) }

// ParseRepositoryName reads the canonical name of a repository as GitHub serves it (GET
// /repos/<owner>/<name>): its full_name. A read of a name GitHub has renamed answers, once its
// redirect is followed, with the repository under the name it has now, so the name read back
// need not be the name asked for. It refuses an answer that is no repository and one whose
// full_name is no owner/name.
func ParseRepositoryName(body []byte) (string, error) {
	var fields repositoryFields
	if err := json.Unmarshal(body, &fields); err != nil {
		return "", fmt.Errorf("GitHub's answer is no repository: %w", err)
	}
	if !repositoryName.MatchString(fields.FullName) {
		return "", fmt.Errorf("the repository names itself %q, no owner/name", fields.FullName)
	}
	return fields.FullName, nil
}

// The kinds of a pull request's timeline event the reader keeps (TimelineEvent).
const (
	EventAddedToQueue     = "added_to_merge_queue"
	EventRemovedFromQueue = "removed_from_merge_queue"
	EventMerged           = "merged"
	EventCommitted        = "committed"
	EventForcePushed      = "head_ref_force_pushed"
	EventBaseChanged      = "base_ref_changed"
	EventReviewed         = "reviewed"
)

// eventReviewDismissed is the kind of a timeline event that dismisses a review, which the reader
// keeps as the time of that review's dismissal and as no event of its own (ParseTimeline).
const eventReviewDismissed = "review_dismissed"

// TimelineEvent is one event of a pull request's timeline of a kind the reader keeps: its kind,
// GitHub's id of it (0 for a commit, which GitHub gives none), its time, its actor's login ("" where
// GitHub names none), the commit it names, and a review's state. The time is the event's
// created_at; a commit's is its committer's time, which only estimates when it was pushed; a
// review's is when it was submitted. The commit is a merge's commit, a force push's new head, the
// commit a commit event is, and the head a review was made on; "" for a queue event, a base change
// and a merge or a force push whose commit GitHub does not name. A review's state is as REST
// writes it: approved, changes_requested, commented or dismissed.
//
// REST writes the state of a review dismissed at any time as dismissed, from its submission on.
// Dismissed is the time a review_dismissed event of the timeline dismissed the review at, and
// DismissedState the state that event says the review stood in until then
// (dismissed_review.state); both are zero for a review no such event names.
type TimelineEvent struct {
	Kind           string
	ID             int64
	At             time.Time
	Actor          string
	Commit         string
	State          string
	Dismissed      time.Time
	DismissedState string
}

// ParseTimeline reads the pages of a pull request's timeline as GitHub's REST API serves them
// (GET /repos/<owner>/<name>/issues/<n>/timeline), in the timeline's order, and keeps each event
// of a kind the reader reads: the queue's adds and removals, the merge, each commit and force
// push, each base change and each review. A review a review_dismissed event names keeps the time
// of that dismissal and the state it stood in until then (dismiss). Every other kind is skipped.
// It refuses a page that is no JSON array of events, an event with no kind, a kept event without
// its id or time, a commit without its sha or its committer's time, a review without its state or
// the head it was made on, a dismissal without its time, the review it names or that review's
// state, and a commit named by no whole commit id.
func ParseTimeline(pages ...[]byte) ([]TimelineEvent, error) {
	events := []TimelineEvent{}
	var dismissals []TimelineEvent
	for i, page := range pages {
		var items []json.RawMessage
		if err := json.Unmarshal(page, &items); err != nil {
			return nil, fmt.Errorf("page %d of a timeline is no JSON array of its events: %w", i+1, err)
		}
		for j, item := range items {
			event, kept, err := timelineEvent(item)
			switch {
			case err != nil:
				return nil, fmt.Errorf("event %d of page %d of a timeline: %w", j+1, i+1, err)
			case !kept:
			case event.Kind == eventReviewDismissed:
				dismissals = append(dismissals, event)
			default:
				events = append(events, event)
			}
		}
	}
	dismiss(events, dismissals)
	return events, nil
}

// dismiss gives each review of events that one of dismissals names the time of its dismissal and
// the state it stood in until then: the first dismissal of it, in the timeline's order, where the
// timeline holds more than one. Each dismissal names its review by the review's id (ID). A
// dismissal of a review the timeline holds none of names nothing the reader keeps.
func dismiss(events, dismissals []TimelineEvent) {
	if len(dismissals) == 0 {
		return
	}
	reviews := make(map[int64]int, len(dismissals))
	for at, event := range events {
		if _, held := reviews[event.ID]; event.Kind == EventReviewed && !held {
			reviews[event.ID] = at
		}
	}
	for _, dismissal := range dismissals {
		at, held := reviews[dismissal.ID]
		if !held || !events[at].Dismissed.IsZero() {
			continue
		}
		events[at].Dismissed, events[at].DismissedState = dismissal.At, dismissal.State
	}
}

// timelineEvent reads one item of a timeline, and whether it is of a kind the reader keeps. A
// dismissal reads as an event of its own kind whose ID is the id of the review it dismisses and
// whose state is the state that review stood in, which ParseTimeline gives that review.
func timelineEvent(item json.RawMessage) (TimelineEvent, bool, error) {
	var fields struct {
		Event     *string    `json:"event"`
		ID        *int64     `json:"id"`
		CreatedAt *time.Time `json:"created_at"`
		Actor     *struct {
			Login string `json:"login"`
		} `json:"actor"`
		CommitID *string `json:"commit_id"`
		// A commit event's own members.
		SHA       *string `json:"sha"`
		Committer *struct {
			Date *time.Time `json:"date"`
		} `json:"committer"`
		// A review's own members.
		User *struct {
			Login string `json:"login"`
		} `json:"user"`
		State       *string    `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
		// A dismissal's own member: the review it dismisses and the state that review stood in.
		DismissedReview *struct {
			ReviewID *int64  `json:"review_id"`
			State    *string `json:"state"`
		} `json:"dismissed_review"`
	}
	if err := json.Unmarshal(item, &fields); err != nil || fields.Event == nil {
		return TimelineEvent{}, false, errors.New("it names no kind")
	}
	event := TimelineEvent{Kind: *fields.Event}
	switch event.Kind {
	case EventAddedToQueue, EventRemovedFromQueue, EventMerged, EventForcePushed, EventBaseChanged:
		if fields.ID == nil || fields.CreatedAt == nil {
			return TimelineEvent{}, false, fmt.Errorf("the %s event has no id or no created_at", event.Kind)
		}
		event.ID, event.At = *fields.ID, fields.CreatedAt.UTC()
		if fields.Actor != nil {
			event.Actor = fields.Actor.Login
		}
		if event.Kind == EventMerged || event.Kind == EventForcePushed {
			event.Commit = deref(fields.CommitID)
		}
	case EventCommitted:
		if fields.SHA == nil || fields.Committer == nil || fields.Committer.Date == nil {
			return TimelineEvent{}, false, errors.New("the commit event has no sha or no committer's time")
		}
		event.Commit, event.At = *fields.SHA, fields.Committer.Date.UTC()
	case EventReviewed:
		// A review its author started and never submitted reads as `pending` with no
		// submitted_at: it stands on no head and approves nothing, so it is no review here.
		if fields.State != nil && strings.EqualFold(*fields.State, "pending") && fields.SubmittedAt == nil {
			return TimelineEvent{}, false, nil
		}
		if fields.ID == nil || fields.State == nil || fields.SubmittedAt == nil || fields.CommitID == nil {
			return TimelineEvent{}, false, errors.New("the review has no id, state, submitted_at or commit_id")
		}
		event.ID, event.At, event.State, event.Commit = *fields.ID, fields.SubmittedAt.UTC(), *fields.State, *fields.CommitID
		if fields.User != nil {
			event.Actor = fields.User.Login
		}
	case eventReviewDismissed:
		dismissed := fields.DismissedReview
		if fields.CreatedAt == nil || dismissed == nil || dismissed.ReviewID == nil || dismissed.State == nil {
			return TimelineEvent{}, false, errors.New("the review_dismissed event has no created_at, or names no review or no state it dismissed")
		}
		event.ID, event.At, event.State = *dismissed.ReviewID, fields.CreatedAt.UTC(), *dismissed.State
	default:
		return TimelineEvent{}, false, nil
	}
	if event.Commit != "" && !commitSHA.MatchString(event.Commit) {
		return TimelineEvent{}, false, fmt.Errorf("the %s event names the commit %q, no whole commit", event.Kind, event.Commit)
	}
	return event, true, nil
}

// Run is one run of a GitHub Actions workflow as GitHub's listing of a repository's runs gives
// it: its id, its workflow's name, the event that made it (merge_group, pull_request), its head
// branch and commit, its status and conclusion ("" while it runs), its attempt, and when it was
// made, started and last updated (its end, once completed). PullRequests is the numbers GitHub
// lists for a pull_request run. A merge group's run (event merge_group) names its group in its
// head branch, `gh-readonly-queue/<base>/pr-<n>-<base commit>`: Group is that group.
type Run struct {
	ID           int64
	Name         string
	Event        string
	HeadBranch   string
	HeadSHA      string
	Status       string
	Conclusion   string
	Attempt      int
	Created      time.Time
	Started      time.Time
	Updated      time.Time
	PullRequests []int
	Group        *QueueGroup
}

// QueueGroup is the merge queue group a merge_group run builds, as its head branch names it: the
// queue's base branch, the pull request at the group's end, and the base commit the group was
// built on.
type QueueGroup struct {
	Base        string
	PullRequest int
	BaseSHA     string
}

// queueBranch is the head branch of a merge group's run, gh-readonly-queue/<base>/pr-<n>-<sha>; the
// base branch may hold a "/".
var queueBranch = regexp.MustCompile(`^gh-readonly-queue/(.+)/pr-([0-9]+)-([0-9a-f]{40})$`)

// ParseRuns reads one page of GitHub's listing of a repository's workflow runs
// (GET /repos/<owner>/<name>/actions/runs?event=<event>&created=<range>) and returns the listing's
// count of runs beside them, which says whether a later page holds more. It refuses a page that is
// not {total_count, workflow_runs}, a run without its id, name, event, head branch, head commit,
// status, attempt or times, and a merge group's run whose head branch names no group.
func ParseRuns(page []byte) (int, []Run, error) {
	var listing struct {
		TotalCount *int `json:"total_count"`
		Runs       []struct {
			ID           *int64     `json:"id"`
			Name         *string    `json:"name"`
			Event        *string    `json:"event"`
			HeadBranch   *string    `json:"head_branch"`
			HeadSHA      *string    `json:"head_sha"`
			Status       *string    `json:"status"`
			Conclusion   *string    `json:"conclusion"`
			RunAttempt   *int       `json:"run_attempt"`
			CreatedAt    *time.Time `json:"created_at"`
			RunStartedAt *time.Time `json:"run_started_at"`
			UpdatedAt    *time.Time `json:"updated_at"`
			PullRequests []struct {
				Number int `json:"number"`
			} `json:"pull_requests"`
		} `json:"workflow_runs"`
	}
	if err := json.Unmarshal(page, &listing); err != nil {
		return 0, nil, fmt.Errorf("a page of workflow runs is no listing of runs: %w", err)
	}
	if listing.TotalCount == nil || listing.Runs == nil {
		return 0, nil, errors.New("a page of workflow runs lacks its total_count or its workflow_runs")
	}
	runs := make([]Run, 0, len(listing.Runs))
	for i, r := range listing.Runs {
		if r.ID == nil || r.Name == nil || r.Event == nil || r.HeadBranch == nil || r.HeadSHA == nil || r.Status == nil || r.RunAttempt == nil ||
			r.CreatedAt == nil || r.RunStartedAt == nil || r.UpdatedAt == nil {
			return 0, nil, fmt.Errorf("run %d of the page lacks its id, name, event, head branch, head commit, status, attempt or times", i+1)
		}
		run := Run{ID: *r.ID, Name: *r.Name, Event: *r.Event, HeadBranch: *r.HeadBranch, HeadSHA: *r.HeadSHA, Status: *r.Status,
			Conclusion: deref(r.Conclusion), Attempt: *r.RunAttempt, Created: r.CreatedAt.UTC(), Started: r.RunStartedAt.UTC(),
			Updated: r.UpdatedAt.UTC()}
		for _, pull := range r.PullRequests {
			run.PullRequests = append(run.PullRequests, pull.Number)
		}
		if run.Event == "merge_group" {
			named := queueBranch.FindStringSubmatch(run.HeadBranch)
			if named == nil {
				return 0, nil, fmt.Errorf("the merge group's run %d has the head branch %q, which names no group", run.ID, run.HeadBranch)
			}
			number, err := strconv.Atoi(named[2])
			if err != nil {
				return 0, nil, fmt.Errorf("the merge group's run %d names the pull request %q: %w", run.ID, named[2], err)
			}
			run.Group = &QueueGroup{Base: named[1], PullRequest: number, BaseSHA: named[3]}
		}
		runs = append(runs, run)
	}
	return *listing.TotalCount, runs, nil
}

// QueueParams is the parameters of a merge queue rule as GitHub writes them: how the queue merges,
// how many entries it builds at once and merges in one group at most and at least, how long it
// waits for the least, how it groups, and how long a required check may take to answer.
type QueueParams struct {
	MergeMethod                  string `json:"merge_method"`
	MaxEntriesToBuild            int    `json:"max_entries_to_build"`
	MinEntriesToMerge            int    `json:"min_entries_to_merge"`
	MaxEntriesToMerge            int    `json:"max_entries_to_merge"`
	MinEntriesToMergeWaitMinutes int    `json:"min_entries_to_merge_wait_minutes"`
	GroupingStrategy             string `json:"grouping_strategy"`
	CheckResponseTimeoutMinutes  int    `json:"check_response_timeout_minutes"`
}

// queueParamMembers is every member of a merge queue rule's parameters, each of which the reader
// reads.
var queueParamMembers = []string{"merge_method", "max_entries_to_build", "min_entries_to_merge", "max_entries_to_merge",
	"min_entries_to_merge_wait_minutes", "grouping_strategy", "check_response_timeout_minutes"}

// rule is one rule of a ruleset, or of the rules that apply to a branch, as GitHub writes it.
type rule struct {
	Type       *string         `json:"type"`
	RulesetID  *int64          `json:"ruleset_id"`
	Parameters json.RawMessage `json:"parameters"`
}

// mergeQueueOf is the parameters of the merge queue rule among rules, nil where none is, refusing
// rules of no type, a second merge queue rule, and parameters that lack a member the reader reads
// or carry one of another JSON type.
func mergeQueueOf(rules []rule) (*QueueParams, *int64, error) {
	var params *QueueParams
	var ruleset *int64
	for i, r := range rules {
		if r.Type == nil {
			return nil, nil, fmt.Errorf("rule %d names no type", i+1)
		}
		if *r.Type != "merge_queue" {
			continue
		}
		if params != nil {
			return nil, nil, errors.New("two merge queue rules")
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(r.Parameters, &members); err != nil || members == nil {
			return nil, nil, errors.New("the merge queue rule has no parameters")
		}
		for _, name := range queueParamMembers {
			if value, ok := members[name]; !ok || isNull(value) {
				return nil, nil, fmt.Errorf("the merge queue rule's parameters have no %s", name)
			}
		}
		params = new(QueueParams)
		if err := json.Unmarshal(r.Parameters, params); err != nil {
			return nil, nil, fmt.Errorf("the merge queue rule's parameters: %w", err)
		}
		ruleset = r.RulesetID
	}
	return params, ruleset, nil
}

// BranchQueue is the merge queue rule that applies to a branch, as GitHub's rules of the branch
// give it: the ruleset it comes from and its parameters.
type BranchQueue struct {
	RulesetID int64
	Params    QueueParams
}

// ParseBranchRules reads the rules that apply to a branch as GitHub serves them
// (GET /repos/<owner>/<name>/rules/branches/<branch>) and returns its merge queue rule, false
// where the branch has none. It refuses an answer that is no list of rules, a rule of no type, two
// merge queue rules, and a merge queue rule that names no ruleset or lacks a parameter.
func ParseBranchRules(body []byte) (BranchQueue, bool, error) {
	var rules []rule
	if err := json.Unmarshal(body, &rules); err != nil {
		return BranchQueue{}, false, fmt.Errorf("GitHub's answer is no list of a branch's rules: %w", err)
	}
	params, ruleset, err := mergeQueueOf(rules)
	switch {
	case err != nil:
		return BranchQueue{}, false, fmt.Errorf("the rules of a branch: %w", err)
	case params == nil:
		return BranchQueue{}, false, nil
	case ruleset == nil:
		return BranchQueue{}, false, errors.New("the rules of a branch: the merge queue rule names no ruleset")
	}
	return BranchQueue{RulesetID: *ruleset, Params: *params}, true, nil
}

// Ruleset is a repository's ruleset as GitHub serves it (GET /repos/<owner>/<name>/rulesets/<id>),
// and as each version of its history holds it: its id, name, when it was last changed, and its
// merge queue rule's parameters, nil where it has none.
type Ruleset struct {
	ID         int64
	Name       string
	Updated    time.Time
	MergeQueue *QueueParams
}

// rulesetFields is a ruleset as GitHub writes it, the members the reader takes.
type rulesetFields struct {
	ID        *int64     `json:"id"`
	Name      *string    `json:"name"`
	UpdatedAt *time.Time `json:"updated_at"`
	Rules     []rule     `json:"rules"`
}

// ruleset is f as the reader keeps it, refusing a ruleset without its id or rules (mergeQueueOf).
// A version's state need not carry updated_at; the ruleset read whole does.
func (f rulesetFields) ruleset() (Ruleset, error) {
	if f.ID == nil || f.Rules == nil {
		return Ruleset{}, errors.New("a ruleset lacks its id or its rules")
	}
	params, _, err := mergeQueueOf(f.Rules)
	if err != nil {
		return Ruleset{}, fmt.Errorf("the ruleset %d: %w", *f.ID, err)
	}
	set := Ruleset{ID: *f.ID, Name: deref(f.Name), MergeQueue: params}
	if f.UpdatedAt != nil {
		set.Updated = f.UpdatedAt.UTC()
	}
	return set, nil
}

// ParseRuleset reads a repository's ruleset as GitHub serves it (GET
// /repos/<owner>/<name>/rulesets/<id>). It refuses an answer that is no ruleset, one without its
// id, rules or updated_at, and a merge queue rule it cannot read (mergeQueueOf).
func ParseRuleset(body []byte) (Ruleset, error) {
	var fields rulesetFields
	if err := json.Unmarshal(body, &fields); err != nil {
		return Ruleset{}, fmt.Errorf("GitHub's answer is no ruleset: %w", err)
	}
	if fields.UpdatedAt == nil {
		return Ruleset{}, errors.New("a ruleset lacks its updated_at")
	}
	return fields.ruleset()
}

// RulesetVersion is one version of a ruleset's history: its id, when it was made, and, where the
// version was read whole (ParseRulesetVersion), the ruleset as it stood from then on.
type RulesetVersion struct {
	ID      int64
	Updated time.Time
	State   *Ruleset
}

// versionFields is a version of a ruleset's history as GitHub's documentation gives it.
type versionFields struct {
	VersionID *int64          `json:"version_id"`
	UpdatedAt *time.Time      `json:"updated_at"`
	State     json.RawMessage `json:"state"`
}

// version is f as the reader keeps it, refusing a version without its id or time.
func (f versionFields) version() (RulesetVersion, error) {
	if f.VersionID == nil || f.UpdatedAt == nil {
		return RulesetVersion{}, errors.New("a version of a ruleset lacks its version_id or updated_at")
	}
	return RulesetVersion{ID: *f.VersionID, Updated: f.UpdatedAt.UTC()}, nil
}

// ParseRulesetHistory reads a page of a ruleset's history (GET
// /repos/<owner>/<name>/rulesets/<id>/history): each version's id and time, as GitHub's
// documentation gives them. No answer of this route could be read for the record: GitHub refused
// every credential the collection holds (ParseRefusal, testdata/captured/CAPTURED.md). It refuses
// an answer that is no list of versions, and a version without its id or time.
func ParseRulesetHistory(page []byte) ([]RulesetVersion, error) {
	var listed []versionFields
	if err := json.Unmarshal(page, &listed); err != nil {
		return nil, fmt.Errorf("GitHub's answer is no list of a ruleset's versions: %w", err)
	}
	versions := make([]RulesetVersion, 0, len(listed))
	for i, fields := range listed {
		version, err := fields.version()
		if err != nil {
			return nil, fmt.Errorf("version %d of the history: %w", i+1, err)
		}
		versions = append(versions, version)
	}
	return versions, nil
}

// ParseRulesetVersion reads one version of a ruleset's history (GET
// /repos/<owner>/<name>/rulesets/<id>/history/<version>): its id and time, as GitHub's
// documentation gives them, and its state, the ruleset as ParseRuleset reads one. No answer of this
// route could be read for the record (ParseRulesetHistory). It refuses a version without its id,
// time or state, and a state that is no ruleset.
func ParseRulesetVersion(body []byte) (RulesetVersion, error) {
	var fields versionFields
	if err := json.Unmarshal(body, &fields); err != nil {
		return RulesetVersion{}, fmt.Errorf("GitHub's answer is no version of a ruleset: %w", err)
	}
	version, err := fields.version()
	if err != nil {
		return RulesetVersion{}, err
	}
	var state rulesetFields
	if fields.State == nil || isNull(fields.State) || json.Unmarshal(fields.State, &state) != nil {
		return RulesetVersion{}, fmt.Errorf("the version %d of a ruleset has no state", version.ID)
	}
	set, err := state.ruleset()
	if err != nil {
		return RulesetVersion{}, fmt.Errorf("the state of the version %d: %w", version.ID, err)
	}
	version.State = &set
	return version, nil
}

// Refusal is a read GitHub refused, as its answer gives it: the status, GitHub's message, and the
// permissions GitHub says the route needs (X-Accepted-GitHub-Permissions), "" where it names none.
type Refusal struct {
	Status      int
	Message     string
	Permissions string
}

// ParseRefusal reads an answer of GitHub's that refuses a read, whole as an HTTP client receives it
// (`gh api -i`): its status line, its header lines, an empty line, and its body, GitHub's JSON
// object of message and documentation_url. It refuses an answer that is no HTTP answer, an answer
// of a status below 400, which is no refusal, and a body that is no object of GitHub's message.
func ParseRefusal(answer []byte) (Refusal, error) {
	head, body, found := bytes.Cut(answer, []byte("\r\n\r\n"))
	if !found {
		head, body, found = bytes.Cut(answer, []byte("\n\n"))
	}
	if !found {
		return Refusal{}, errors.New("an answer of GitHub's has no empty line after its headers")
	}
	lines := bufio.NewScanner(bytes.NewReader(head))
	if !lines.Scan() {
		return Refusal{}, errors.New("an answer of GitHub's has no status line")
	}
	version, rest, _ := strings.Cut(strings.TrimSpace(lines.Text()), " ")
	code, _, _ := strings.Cut(rest, " ")
	status, err := strconv.Atoi(code)
	if !strings.HasPrefix(version, "HTTP/") || err != nil {
		return Refusal{}, fmt.Errorf("an answer of GitHub's has the status line %q", lines.Text())
	}
	if status < 400 {
		return Refusal{}, fmt.Errorf("an answer of GitHub's of status %d refuses nothing", status)
	}
	refusal := Refusal{Status: status}
	for lines.Scan() {
		name, value, _ := strings.Cut(lines.Text(), ":")
		if strings.EqualFold(strings.TrimSpace(name), "X-Accepted-GitHub-Permissions") {
			refusal.Permissions = strings.TrimSpace(value)
		}
	}
	var message struct {
		Message *string `json:"message"`
	}
	if err := json.Unmarshal(body, &message); err != nil || message.Message == nil {
		return Refusal{}, fmt.Errorf("the body of GitHub's refusal of status %d is no object of its message", status)
	}
	refusal.Message = *message.Message
	return refusal, nil
}
