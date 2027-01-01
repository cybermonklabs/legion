package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// The branch and the merge bot the recorded week fixtures were taken with.
const goalMainBranch = "main"

const goalBotMerger = "legion-implementer[bot]"

var goalWeekStart = time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)

func goalAt(d time.Duration) time.Time { return goalWeekStart.Add(d) }

var goalNotMerged time.Time

var goalIssueCreated = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func goalRankedBy(issue, board string) *goalRanked {
	base := goalRankBase{Issue: issue, Project: "ACME", Board: board, CreatedAt: goalIssueCreated}
	return &goalRanked{Own: base, Effective: base}
}

func goalRankOf(number, priority int, board string) *goalRank {
	issue := fmt.Sprintf("ACME-%d", number)
	return &goalRank{Known: true, HasIssue: true, IssueKey: issue, Project: "ACME", ResolvedPriority: &priority, BoardRank: board, Ranked: goalRankedBy(issue, board)}
}

func goalPriorityRank(number, priority int) *goalRank {
	rank := goalRankOf(number, priority, fmt.Sprintf("b%04d", number))
	rank.Ranked = goalRankedBy(rank.IssueKey, fmt.Sprintf("%d-%04d", priority, number))
	return rank
}

type goalBuild struct {
	r     goalRecord
	ranks map[int]*goalRank
}

func newGoalBuild() *goalBuild {
	return &goalBuild{
		r: goalRecord{
			Repo: "acme/widgets", Branch: goalMainBranch, BotLogin: goalBotMerger, From: goalWeekStart, Days: 7, MergedBefore: []int{},
			Groups: []groupRecord{{ID: "prior", PassAt: goalAt(-29 * time.Hour), Judgement: 1, Members: []goalMember{}, LeftOut: []goalLeftOut{}}},
			Runs:   []workflowRun{{ID: 1, Event: "merge_group", Path: ".github/workflows/ci.yaml", Status: "completed", Conclusion: "success", CreatedAt: goalAt(time.Hour)}},
		},
		ranks: map[int]*goalRank{},
	}
}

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

func (b *goalBuild) stacked(number int, base string, stack int, trunk string) *goalBuild {
	for i := range b.r.PullRequests {
		if pr := &b.r.PullRequests[i]; pr.Number == number {
			pr.Base, pr.Stack, pr.StackRead = base, &goalStack{Number: stack, Trunk: trunk}, true
		}
	}
	return b
}

func (b *goalBuild) headed(number int, ref string) *goalBuild {
	for i := range b.r.PullRequests {
		if pr := &b.r.PullRequests[i]; pr.Number == number {
			pr.HeadRef = ref
		}
	}
	return b
}

func (b *goalBuild) ranked(number int, rank goalRank) *goalBuild {
	b.ranks[number] = &rank
	return b
}

func goalHead(number int) string { return fmt.Sprintf("%040x", number) }

func (b *goalBuild) rank(number int) *goalRank {
	if rank, ok := b.ranks[number]; ok {
		return rank
	}
	return goalPriorityRank(number, 2)
}

type goalRow struct {
	number int
	reason string
}

func goalIn(number int) goalRow                 { return goalRow{number: number} }
func goalOut(number int, reason string) goalRow { return goalRow{number: number, reason: reason} }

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

func (b *goalBuild) judged(judgement int64) *goalBuild {
	b.r.Groups[len(b.r.Groups)-1].Judgement = judgement
	return b
}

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

func (b *goalBuild) record() *goalRecord {
	r := b.r
	r.FirstGroupAt = time.Time{}
	for _, g := range r.Groups {
		if !g.PassAt.IsZero() && (r.FirstGroupAt.IsZero() || g.PassAt.Before(r.FirstGroupAt)) {
			r.FirstGroupAt = g.PassAt
		}
	}
	r.Merged = []int{}
	r.Bases = nil
	for _, pr := range r.PullRequests {
		if !goalReadsBase(pr, r.Branch) || slices.ContainsFunc(r.Bases, func(b goalBase) bool { return b.Branch == pr.Base }) {
			continue
		}
		base := goalBase{Branch: pr.Base, PullRequests: []goalBasedPull{}}
		for _, other := range r.PullRequests {
			if other.Base == pr.Base {
				base.PullRequests = append(base.PullRequests, goalBasedPull{Number: other.Number, CreatedAt: other.CreatedAt, ClosedAt: cmp.Or(other.ClosedAt, other.MergedAt)})
			}
		}
		r.Bases = append(r.Bases, base)
	}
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

func goalMergeCommit(number int, base, sha string, at time.Time) goalCommit {
	return goalCommit{SHA: sha, CommittedAt: at,
		Pulls: []goalCommitPull{{Number: number, MergedAt: at, Base: base, MergeCommitSHA: sha}}, PullsRead: true}
}

func goalBoundaryCommit(from time.Time) goalCommit {
	return goalMergeCommit(9999, "main", fmt.Sprintf("%040d", 9999), from.Add(-30*24*time.Hour))
}

func goalReport(r *goalRecord) string {
	actions := r.Actions
	if actions == nil {
		actions = &stagingConfig{Workflow: "ci.yaml", SingleJob: "ci", VerdictJob: "ci-ok", BuildStep: "Build and test"}
	}
	out := checkGoal(r, options{actions: actions})
	lines := slices.Clone(out.summary)
	for _, failure := range out.failures {
		lines = append(lines, "FAIL: "+failure)
	}
	for _, unknown := range out.unknown {
		lines = append(lines, "UNKNOWN: "+unknown)
	}
	return strings.Join(lines, "\n")
}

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

func goalTopStarvedRecord() *goalRecord {
	const batches, size = 70, 10
	starved := goalLeftOut{Number: 1, Head: goalHead(1), Reason: "beyond_size", Rank: goalRankOf(1, 1, "a0")}
	r := &goalRecord{
		Repo: "acme/widgets", Branch: goalMainBranch, BotLogin: goalBotMerger, From: goalWeekStart, Days: 7, FirstGroupAt: goalAt(-29 * time.Hour),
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
		staging := stagingRead{ID: fmt.Sprintf("staging-%02d", k), SHA: fmt.Sprintf("staged-%02d", k), Tree: tree, StartedAt: pass.Add(time.Minute), Pushes: []stagingPushRead{{N: 1, Run: ci}}}
		last, previous := "", "main-before"
		for j := range size {
			n := 100 + k*size + j
			last = fmt.Sprintf("landed-%02d-%d", k, j)
			r.PullRequests = append(r.PullRequests, pullRequest{Number: n, Head: goalHead(n), Base: "main", MergedBy: goalBotMerger, CreatedAt: pass.Add(-20 * time.Minute), MergedAt: &merged, MergeCommitSHA: last})
			r.Merged = append(r.Merged, n)
			member := goalMember{Number: n, Head: goalHead(n), Rank: goalRankOf(n, 2, fmt.Sprintf("b%04d", n-100))}
			group.Members = append(group.Members, member)
			staging.Members = append(staging.Members, member)
			r.Journal = append(r.Journal, goalJournalRow{Staging: staging.ID, Action: mergebot.MergeSuccessPosted, MainBefore: previous, IntendedAt: merged.Add(-10 * time.Second), PostedAt: &merged, ConfirmedAt: &merged,
				Layers: []goalJournalLayer{{Number: n, Head: goalHead(n), Commit: last}}})
			previous = last
		}
		r.Groups = append(r.Groups, group)
		r.Stagings = append(r.Stagings, staging)
		run := workflowRun{ID: int64(3000 + k), Event: "merge_group", Path: ".github/workflows/ci.yaml", HeadSHA: staging.SHA, Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: pass.Add(5 * time.Minute)}
		r.Runs = append(r.Runs, run)
		r.Landed = append(r.Landed, landedRecord{
			Commit: last, Tree: tree, MergedAt: merged, Staging: staging.ID, EvidenceTree: tree, Publications: publications,
			Evidence: runEvidence{
				Run:           workflowRun{ID: ci, Event: "push", Path: ".github/workflows/ci.yaml", HeadSHA: staging.SHA, Attempt: 1, Status: "completed", Conclusion: "success"},
				Jobs:          []job{{ID: int64(5000 + k), Name: "ci", Status: "completed", Conclusion: "success"}},
				FailedTargets: map[string]*mergebot.FailedTargetsFile{},
			},
		})
	}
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

func goalWeekRecord(t *testing.T) *goalRecord {
	t.Helper()
	r := readFixture[goalRecord](t, "goal", "week")
	r.Actions = fixtureActions(t)
	r.Branch, r.BotLogin = goalMainBranch, goalBotMerger
	r.MainRecordWorkflow = ".github/workflows/ci-main-record.yaml"
	return &r
}

func goalNoneReady(*testing.T) *goalRecord {
	return newGoalBuild().group("idle", goalAt(25*time.Hour), goalOut(5, "check_not_passed")).record()
}

func goalEdits(edits ...func(*goalRecord)) func(*goalRecord) {
	return func(r *goalRecord) {
		for _, edit := range edits {
			edit(r)
		}
	}
}

func goalCommitOf(r *goalRecord, sha string) *goalCommit {
	i := slices.IndexFunc(r.MainHistory.Commits, func(c goalCommit) bool { return c.SHA == sha })
	if i < 0 {
		panic("main's history holds no commit " + sha)
	}
	return &r.MainHistory.Commits[i]
}

func goalAddCommit(r *goalRecord, c goalCommit) {
	r.MainHistory.Commits = append(r.MainHistory.Commits, c)
	slices.SortStableFunc(r.MainHistory.Commits, func(a, b goalCommit) int { return b.CommittedAt.Compare(a.CommittedAt) })
}

func goalMergedAt(at time.Time) func(*goalRecord) {
	return func(r *goalRecord) {
		for i := range r.PullRequests {
			if r.PullRequests[i].MergedAt != nil {
				r.PullRequests[i].MergedAt = new(at)
			}
		}
		for i := range r.MainHistory.Commits {
			if c := &r.MainHistory.Commits[i]; !c.CommittedAt.Before(r.From) {
				c.CommittedAt, c.Pulls[0].MergedAt = at, at
			}
		}
		posted := at.Add(-10 * time.Second)
		for i := range r.Journal {
			r.Journal[i].IntendedAt, r.Journal[i].PostedAt, r.Journal[i].ConfirmedAt = posted, new(posted), new(at)
		}
		r.Landed[0].MergedAt = at
	}
}

func goalWeekBefore(gap time.Duration, numbers ...int) func(*goalRecord) {
	return func(r *goalRecord) {
		start := r.From.Add(-goalWeek)
		r.MergedBefore = numbers
		r.MainHistory.Commits = slices.DeleteFunc(r.MainHistory.Commits, func(c goalCommit) bool {
			return len(c.Pulls) == 1 && !c.Pulls[0].MergedAt.Before(start) && c.Pulls[0].MergedAt.Before(r.From)
		})
		for i, number := range numbers {
			merged := start.Add(time.Duration(i+1) * time.Minute)
			c := goalMergeCommit(number, goalMainBranch, fmt.Sprintf("%040d", number), merged)
			c.CommittedAt = merged.Add(-gap)
			goalAddCommit(r, c)
		}
	}
}

func goalWaiting(r *goalRecord) {
	r.PullRequests = append(r.PullRequests, pullRequest{Number: 4, Head: goalHead(4), Base: goalMainBranch, CreatedAt: goalAt(55 * time.Minute)})
	r.Groups[1].LeftOut = append(r.Groups[1].LeftOut, goalLeftOut{Number: 4, Head: goalHead(4), Reason: "beyond_size", Rank: goalRankOf(4, 3, "a3")})
}

func goalDropped(number int, at time.Time) func(*goalRecord) {
	return func(r *goalRecord) {
		row := goalLeftOut{Number: number, Reason: "check_not_passed"}
		for _, m := range r.Groups[1].Members {
			if m.Number == number {
				row.Head, row.Rank = m.Head, m.Rank
			}
		}
		for _, l := range r.Groups[1].LeftOut {
			if l.Number == number {
				row.Head, row.Rank = l.Head, l.Rank
			}
		}
		r.Groups = append(r.Groups, groupRecord{ID: "dropped", PassAt: at, Judgement: int64(len(r.Groups) + 1), Members: []goalMember{}, LeftOut: []goalLeftOut{row}})
	}
}

func goalReadyThenDropped(number int, base string, stack *goalStack) func(*goalRecord) {
	return func(r *goalRecord) {
		r.PullRequests = append(r.PullRequests, pullRequest{Number: number, Head: goalHead(number), Base: base, Stack: stack, StackRead: base != goalMainBranch, CreatedAt: goalAt(45 * time.Minute)})
		r.Groups[1].Members = append(r.Groups[1].Members, goalMember{Number: number, Head: goalHead(number), Rank: goalRankOf(number, 2, "a3")})
		goalDropped(number, goalAt(3*time.Hour))(r)
	}
}

func goalBelowFloor(gap time.Duration) func(*goalRecord) {
	return goalEdits(goalWaiting, goalDropped(4, goalAt(25*time.Hour)), goalWeekBefore(gap, 90, 91, 92, 93, 94))
}

func goalWithoutReceipt(number int) func(*goalRecord) {
	return func(r *goalRecord) {
		r.Journal = slices.DeleteFunc(r.Journal, func(row goalJournalRow) bool {
			return slices.ContainsFunc(row.Layers, func(layer goalJournalLayer) bool { return layer.Number == number })
		})
	}
}

func goalLandsTwo(r *goalRecord) {
	r.MainHistory.Commits = slices.DeleteFunc(r.MainHistory.Commits, func(c goalCommit) bool { return c.SHA == "landed-c" })
	goalWithoutReceipt(3)(r)
	r.Landed[0].Commit, r.Landed[0].Tree = "landed-2", "tree-landed-2"
}

func goalStopped(r *goalRecord) {
	goalLandsTwo(r)
	three := &r.PullRequests[2]
	three.MergedAt, three.MergeCommitSHA, three.MergedBy, three.MergedByType = nil, "", "", ""
	r.Merged = []int{1, 2}
	goalDropped(3, goalAt(3*time.Hour))(r)
}

func goalNoStagingRun(r *goalRecord) { r.Stagings[0].Pushes = nil }

func goalPersonMerge(login, accountType string) func(*goalRecord) {
	return func(r *goalRecord) {
		at := goalAt(150 * time.Minute)
		r.PullRequests = append(r.PullRequests, pullRequest{Number: 5, Head: goalHead(5), Base: goalMainBranch, MergedBy: login, MergedByType: accountType, CreatedAt: goalAt(30 * time.Minute), MergedAt: &at, MergeCommitSHA: "admin-c"})
		r.Merged = append(r.Merged, 5)
		goalAddCommit(r, goalMergeCommit(5, goalMainBranch, "admin-c", at))
	}
}

func goalFastForward(r *goalRecord) {
	r.PullRequests = append(r.PullRequests, pullRequest{Number: 8, Head: "landed-1", Base: "scratch/i8778-base", StackRead: true, MergedBy: "legion-reviewer[bot]", MergedByType: "Bot",
		CreatedAt: goalAt(4 * time.Hour), MergedAt: new(goalAt(270 * time.Minute)), MergeCommitSHA: "landed-1"})
	r.Merged = append(r.Merged, 8)
}

var goalNewTestKey = strings.Repeat("1", 64)

func goalFailedTargets(keys ...string) *mergebot.FailedTargetsFile {
	return &mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"}, GlobalSuffixes: []string{}, GlobalDirs: []string{},
		Packages: []string{"tests"}, Targets: []mergebot.FailedTarget{{Label: "//tests:new", Status: "FAILED", Inputs: []string{"tests/new.go"}, FailedInputKeys: keys}}}
}

func goalFailedJob(file *mergebot.FailedTargetsFile) func(*goalRecord) {
	return func(r *goalRecord) {
		e := &r.Landed[0].Evidence
		e.Run.Conclusion, e.Jobs[0].Conclusion = "failure", "failure"
		e.FailedTargets["31"] = file
	}
}

func goalFailedTest(r *goalRecord) { goalFailedJob(goalFailedTargets(goalNewTestKey))(r) }

func goalMainRecord(edit func(*mergebotgithub.MainRecord)) func(*goalRecord) {
	return func(r *goalRecord) {
		publication := &r.Landed[0].Publications[0]
		record, err := mergebotgithub.DecodeMainRecord(publication.Data)
		if err != nil {
			panic(err)
		}
		edit(&record)
		if publication.Data, err = json.Marshal(record); err != nil {
			panic(err)
		}
	}
}

func goalFailingOnMain(key string) func(*goalRecord) {
	return goalMainRecord(func(m *mergebotgithub.MainRecord) {
		m.FailingOnMain = append(m.FailingOnMain, mergebotgithub.MainFailure{Target: "//tests:new", InputKey: key, SinceRun: 190})
	})
}

func goalKnownFailure(r *goalRecord) { goalEdits(goalFailedTest, goalFailingOnMain(goalNewTestKey))(r) }

func goalFoundDoneByPerson(r *goalRecord) {
	goalFailedTest(r)
	for i, row := range r.Journal {
		if row.Layers[0].Number == 3 {
			r.Journal[i].Action = mergebot.MergeFoundDone
		}
	}
	r.PullRequests[2].MergedBy, r.PullRequests[2].MergedByType = "sjawhar", goalPersonAccount
}
