package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// goalWeekStart is the window's start, the cutover's time, of the records the tests build.
var goalWeekStart = time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)

// goalAt is the time d after the window's start.
func goalAt(d time.Duration) time.Time { return goalWeekStart.Add(d) }

// goalNotMerged is the merge time of a pull request that did not merge.
var goalNotMerged time.Time

// goalBuild builds a goal record in memory: the window of 7 days from goalWeekStart, an empty
// group the day before it so readiness is read from there, one group run that succeeded, and the
// pull requests, groups and stagings a test adds. It holds no landed evidence and no merge journal,
// so a pull request merged in the window reads "which no journal row of the merge bot holds"; the
// population rules are judged before that, and the tests that use it read only the lines of the
// rule they test.
type goalBuild struct {
	r     goalRecord
	ranks map[int]*goalRank
}

func newGoalBuild() *goalBuild {
	return &goalBuild{
		r: goalRecord{
			Repo: "acme/widgets", From: goalWeekStart, Days: 7, MergedBefore: []int{},
			Groups: []groupRecord{{ID: "prior", PassAt: goalAt(-29 * time.Hour), Judgement: 1, Members: []goalMember{}, LeftOut: []goalLeftOut{}}},
			Runs:   []workflowRun{{ID: 1, Event: "merge_group", Status: "completed", Conclusion: "success", CreatedAt: goalAt(time.Hour)}},
		},
		ranks: map[int]*goalRank{},
	}
}

// goalPriorityRank is a rank of project ACME at priority, its board rank in number order.
func goalPriorityRank(number, priority int) *goalRank {
	return &goalRank{Known: true, HasIssue: true, IssueKey: fmt.Sprintf("ACME-%d", number), Project: "ACME", ResolvedPriority: &priority, BoardRank: fmt.Sprintf("b%04d", number)}
}

// pr adds pull request number's GitHub facts, ranked at priority (goalPriorityRank): based on main,
// created at created and merged at merged, or not merged where merged is goalNotMerged.
func (b *goalBuild) pr(number, priority int, created, merged time.Time) *goalBuild {
	pr := pullRequest{Number: number, Head: goalHead(number), Base: "main", CreatedAt: created}
	if !merged.IsZero() {
		pr.MergedAt = &merged
		pr.MergeCommitSHA = fmt.Sprintf("merged-%d", number)
		pr.MergedBy = goalBotMerger
	}
	b.r.PullRequests = append(b.r.PullRequests, pr)
	b.ranks[number] = goalPriorityRank(number, priority)
	return b
}

// based gives pull request number, already added, base in its facts and no stack: merged, it
// merged into that branch, with no merge commit on main.
func (b *goalBuild) based(number int, base string) *goalBuild {
	for i := range b.r.PullRequests {
		if pr := &b.r.PullRequests[i]; pr.Number == number {
			pr.Base, pr.Stack, pr.StackRead = base, nil, true
			if pr.MergedAt != nil {
				pr.MergeCommitSHA = fmt.Sprintf("elsewhere-%d", number)
			}
		}
	}
	return b
}

// stacked makes pull request number, already added, a layer of stack whose trunk is trunk, based
// on the layer below's branch base: merged, it merged into trunk with its own squash commit, as a
// native stack lands.
func (b *goalBuild) stacked(number int, base string, stack int, trunk string) *goalBuild {
	for i := range b.r.PullRequests {
		if pr := &b.r.PullRequests[i]; pr.Number == number {
			pr.Base, pr.Stack, pr.StackRead = base, &goalStack{Number: stack, Trunk: trunk}, true
		}
	}
	return b
}

// ranked gives pull request number rank in every record added after it.
func (b *goalBuild) ranked(number int, rank goalRank) *goalBuild {
	b.ranks[number] = &rank
	return b
}

func goalHead(number int) string { return fmt.Sprintf("%040x", number) }

// rank is pull request number's rank: the one pr or ranked gave it, else priority 2.
func (b *goalBuild) rank(number int) *goalRank {
	if rank, ok := b.ranks[number]; ok {
		return rank
	}
	return goalPriorityRank(number, 2)
}

// goalRow is a pull request a group holds: a member where reason is empty, else left out for it.
type goalRow struct {
	number int
	reason string
}

func goalIn(number int) goalRow                 { return goalRow{number: number} }
func goalOut(number int, reason string) goalRow { return goalRow{number: number, reason: reason} }

// group adds group id, recorded at pass, holding rows, each at its pull request's rank. Its
// judgement follows the last group's, as each pass of the window takes the next; judged changes
// it.
func (b *goalBuild) group(id string, pass time.Time, rows ...goalRow) *goalBuild {
	g := groupRecord{ID: id, PassAt: pass, Judgement: int64(len(b.r.Groups) + 1), Members: []goalMember{}, LeftOut: []goalLeftOut{}}
	for _, row := range rows {
		if row.reason == "" {
			g.Members = append(g.Members, goalMember{Number: row.number, Head: goalHead(row.number), Rank: b.rank(row.number)})
		} else {
			g.LeftOut = append(g.LeftOut, goalLeftOut{Number: row.number, Head: goalHead(row.number), Reason: row.reason, Rank: b.rank(row.number)})
		}
	}
	b.r.Groups = append(b.r.Groups, g)
	return b
}

// judged gives the last group added judgement.
func (b *goalBuild) judged(judgement int64) *goalBuild {
	b.r.Groups[len(b.r.Groups)-1].Judgement = judgement
	return b
}

// staging adds staging id, in flight from start until end (zero while still in flight), holding
// members.
func (b *goalBuild) staging(id string, start, end time.Time, members ...int) *goalBuild {
	s := stagingRead{ID: id, StartedAt: start}
	if !end.IsZero() {
		s.EndedAt = &end
	}
	for _, number := range members {
		s.Members = append(s.Members, goalMember{Number: number, Head: goalHead(number), Rank: b.rank(number)})
	}
	b.r.Stagings = append(b.r.Stagings, s)
	return b
}

// record finishes the record as collectGoal does: FirstGroupAt is the earliest group's time,
// GitHub's merged search of the window lists each pull request whose facts merge it there,
// whatever its base, and, unless the test set it, main's first-parent history at origin/main holds
// the merge commit of each pull request merged into main: each of the week before's search, merged
// a minute apart from the week before's start, and each merged in the window whose base is main or
// whose stack's trunk is main, committed when it merged; each with GitHub's commits/pulls answer
// read, that pull request with its merge commit, newest first as git log gives it, down to the
// walk's boundary (goalBoundaryCommit), with its tip an hour past the window's end.
func (b *goalBuild) record() *goalRecord {
	r := b.r
	r.FirstGroupAt = time.Time{}
	for _, g := range r.Groups {
		if !g.PassAt.IsZero() && (r.FirstGroupAt.IsZero() || g.PassAt.Before(r.FirstGroupAt)) {
			r.FirstGroupAt = g.PassAt
		}
	}
	r.Merged = []int{}
	history := &goalHistory{Ref: "origin/main", Tip: r.end().Add(time.Hour), Commits: []goalCommit{goalBoundaryCommit(r.From)}}
	for i, number := range r.MergedBefore {
		history.Commits = append(history.Commits, goalMergeCommit(number, "main", fmt.Sprintf("%040d", number), r.From.Add(-goalWeek+time.Duration(i+1)*time.Minute)))
	}
	for _, pr := range r.PullRequests {
		if !goalMerged(pr, r.From, r.end()) {
			continue
		}
		r.Merged = append(r.Merged, pr.Number)
		if pr.Base == "main" || pr.Stack != nil && pr.Stack.Trunk == "main" {
			history.Commits = append(history.Commits, goalMergeCommit(pr.Number, pr.Base, pr.MergeCommitSHA, *pr.MergedAt))
		}
	}
	slices.SortStableFunc(history.Commits, func(a, b goalCommit) int { return b.CommittedAt.Compare(a.CommittedAt) })
	if r.MainHistory == nil {
		r.MainHistory = history
	}
	return &r
}

// goalMergeCommit is the first-parent commit sha of pull request number, based on base, committed
// and merged into main at at, with GitHub's commits/pulls answer read: that pull request, its merge
// commit sha.
func goalMergeCommit(number int, base, sha string, at time.Time) goalCommit {
	return goalCommit{SHA: sha, CommittedAt: at, Number: number,
		Pulls: []goalCommitPull{{Number: number, MergedAt: at, Base: base, MergeCommitSHA: sha}}, PullsRead: true}
}

// goalBoundaryCommit is the walk's boundary of a built history: #9999's merge commit, committed and
// merged into main 30 days before from, before the week before's start; it is the oldest commit, so
// it ends the history.
func goalBoundaryCommit(from time.Time) goalCommit {
	return goalMergeCommit(9999, "main", fmt.Sprintf("%040d", 9999), from.Add(-30*24*time.Hour))
}

// goalReport is checkGoal's report of r as goal prints it: each summary line, then each failure
// after "FAIL: " and each unknown after "UNKNOWN: ".
func goalReport(r *goalRecord) string {
	out := checkGoal(r, options{})
	lines := slices.Clone(out.summary)
	for _, failure := range out.failures {
		lines = append(lines, "FAIL: "+failure)
	}
	for _, unknown := range out.unknown {
		lines = append(lines, "UNKNOWN: "+unknown)
	}
	return strings.Join(lines, "\n")
}

// goalJobMinutesFor is job-minutes.sh's file for r's two windows, each UTC day they touch loaded
// whole: 20 runs of 600 job-minutes the week before and 30 runs of 900 in the window. edit, where
// set, changes it before it is written.
func goalJobMinutesFor(r *goalRecord, edit func(*goalJobMinutesDoc)) json.RawMessage {
	window := func(name string, from, to time.Time, runs, minutes int64) goalJobMinutesWindow {
		w := goalJobMinutesWindow{Name: name, From: from, To: to, Runs: &runs, JobMinutes: &minutes}
		for day := from.UTC().Truncate(24 * time.Hour); day.Before(to); day = day.AddDate(0, 0, 1) {
			w.Days = append(w.Days, goalJobMinutesDay{Day: day.Format(time.DateOnly), Complete: true})
		}
		return w
	}
	doc := goalJobMinutesDoc{Repo: r.Repo, Windows: []goalJobMinutesWindow{
		window("the week before", r.From.Add(-goalWeek), r.From, 20, 600),
		window("the window", r.From, r.end(), 30, 900),
	}}
	if edit != nil {
		edit(&doc)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return b
}

// goalTopStarvedRecord is the plan's top-starved.json, built in memory: the highest-ranked ready
// pull request stays unmerged all week while 700 lower-ranked ones each merge within an hour, and
// every other condition passes. #1, the only P1 pull request, is created an hour before the window
// and left out beyond_size by a group a minute before it and by each of 70 groups two hours apart
// from 05:30, each of which holds 10 P2 pull requests; those are created 20 minutes before their
// group and merge 50 minutes after it. The week before merged 350 (a floor of 50 a day against
// 100), #1 waits at the start and at the end, and each group lands from a staging whose last push's
// run tested its tree and passed: the bot squash-merges its 10 members one by one, each journalled,
// the last one's tree is the staging's, and the main record names no failing test.
func goalTopStarvedRecord() *goalRecord {
	const batches, size = 70, 10
	one, two := 1, 2
	top := &goalRank{Known: true, HasIssue: true, IssueKey: "ACME-1", Project: "ACME", ResolvedPriority: &one, BoardRank: "a0"}
	starved := goalLeftOut{Number: 1, Head: goalHead(1), Reason: "beyond_size", Rank: top}
	r := &goalRecord{
		Repo: "acme/widgets", From: goalWeekStart, Days: 7, FirstGroupAt: goalAt(-29 * time.Hour),
		PullRequests: []pullRequest{{Number: 1, Head: goalHead(1), Base: "main", CreatedAt: goalAt(-time.Hour)}},
		Groups: []groupRecord{
			{ID: "prior", PassAt: goalAt(-29 * time.Hour), Judgement: 1, Members: []goalMember{}, LeftOut: []goalLeftOut{}},
			{ID: "start", PassAt: goalAt(-time.Minute), Judgement: 2, Members: []goalMember{}, LeftOut: []goalLeftOut{starved}},
		},
		Stagings: []stagingRead{},
	}
	for n := 2000; n < 2350; n++ {
		r.MergedBefore = append(r.MergedBefore, n)
	}
	var publications []recordPublication
	if err := json.Unmarshal([]byte(`[{"publication":{"ID":701,"CreatedAt":"2026-12-09T00:00:00Z","Workflow":".github/workflows/ci-main-record.yaml","Branch":"main","HeadRepository":"acme/widgets","Conclusion":"success","Expired":false},
		"data":{"version":1,"repository":"acme/widgets","read_from":"2026-12-01T00:00:00Z","read_through":"2026-12-08T23:59:00Z","complete":true,"confirmed_flaky":[],"failing_on_main":[]}}]`), &publications); err != nil {
		panic(err)
	}
	for k := range batches {
		pass := goalAt(30*time.Minute + time.Duration(k)*2*time.Hour)
		merged := pass.Add(50 * time.Minute)
		tree, ci := fmt.Sprintf("tree-%02d", k), int64(1000+k)
		group := groupRecord{ID: fmt.Sprintf("batch-%02d", k), PassAt: pass, Judgement: int64(3 + k), LeftOut: []goalLeftOut{starved}}
		staging := stagingRead{ID: fmt.Sprintf("staging-%02d", k), SHA: fmt.Sprintf("staged-%02d", k), Tree: tree, StartedAt: pass.Add(time.Minute), Pushes: []struct {
			N   int   `json:"n"`
			Run int64 `json:"run"`
		}{{1, ci}}}
		last, previous := "", "main-before"
		for j := range size {
			n := 100 + k*size + j
			last = fmt.Sprintf("landed-%02d-%d", k, j)
			r.PullRequests = append(r.PullRequests, pullRequest{Number: n, Head: goalHead(n), Base: "main", MergedBy: goalBotMerger, CreatedAt: pass.Add(-20 * time.Minute), MergedAt: &merged, MergeCommitSHA: last})
			r.Merged = append(r.Merged, n)
			member := goalMember{Number: n, Head: goalHead(n), Rank: &goalRank{Known: true, HasIssue: true, IssueKey: fmt.Sprintf("ACME-%d", n), Project: "ACME", ResolvedPriority: &two, BoardRank: fmt.Sprintf("b%04d", n-100)}}
			group.Members = append(group.Members, member)
			staging.Members = append(staging.Members, member)
			r.Journal = append(r.Journal, goalJournalRow{Staging: staging.ID, Action: goalJournalActionSuccessPosted, MainBefore: previous, IntendedAt: merged.Add(-10 * time.Second), PostedAt: &merged, ConfirmedAt: &merged,
				Layers: []goalJournalLayer{{Number: n, Head: goalHead(n), Commit: last}}})
			previous = last
		}
		r.Groups = append(r.Groups, group)
		r.Stagings = append(r.Stagings, staging)
		run := workflowRun{ID: int64(3000 + k), Event: "merge_group", HeadSHA: staging.SHA, Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: pass.Add(5 * time.Minute)}
		r.Runs = append(r.Runs, run)
		r.Landed = append(r.Landed, landedRecord{
			Commit: last, Tree: tree, MergedAt: merged, Staging: staging.ID, EvidenceTree: tree, Publications: publications,
			Evidence: runEvidence{
				Run:           workflowRun{ID: ci, Event: "push", HeadSHA: staging.SHA, Attempt: 1, Status: "completed", Conclusion: "success"},
				Jobs:          []job{{ID: int64(5000 + k), Name: "test-x86_64 (2)", Status: "completed", Conclusion: "success"}},
				FailedTargets: map[string]*mergebot.FailedTargetsFile{},
			},
		})
	}
	// main's first-parent history holds the merge commit of each merge both searches list, each with
	// GitHub's commits/pulls answer read, newest first, down to the walk's boundary.
	r.MainHistory = &goalHistory{Ref: "origin/main", Tip: r.end().Add(time.Hour), Commits: []goalCommit{goalBoundaryCommit(r.From)}}
	for i, n := range r.MergedBefore {
		r.MainHistory.Commits = append(r.MainHistory.Commits, goalMergeCommit(n, "main", fmt.Sprintf("%040d", n), r.From.Add(-goalWeek+time.Duration(i+1)*time.Minute)))
	}
	for _, pr := range r.PullRequests[1:] {
		r.MainHistory.Commits = append(r.MainHistory.Commits, goalMergeCommit(pr.Number, "main", pr.MergeCommitSHA, *pr.MergedAt))
	}
	slices.Reverse(r.MainHistory.Commits)
	return r
}
