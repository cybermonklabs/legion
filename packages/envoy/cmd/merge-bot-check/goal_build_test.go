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
			Repo: "acme/widgets", Branch: goalMainBranch, BotLogin: goalBotMerger, From: goalWeekStart, Days: 7,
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

// goalTopStarvedRecord is a week of 70 groups of 10 that the build service tested, each merged
// 50 minutes after its judgement with a run of main that passed, while #1, the top-ranked pull
// request, stays ready and not merged.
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
	for k := range batches {
		pass := goalAt(30*time.Minute + time.Duration(k)*2*time.Hour)
		merged := pass.Add(50 * time.Minute)
		group := groupRecord{ID: fmt.Sprintf("batch-%02d", k), PassAt: pass, Judgement: int64(3 + k), LeftOut: []goalLeftOut{starved}}
		staging := stagingRead{ID: fmt.Sprintf("staging-%02d", k), SHA: fmt.Sprintf("staged-%02d", k), Tree: fmt.Sprintf("tree-%02d", k), StartedAt: pass.Add(time.Minute), Tester: "build",
			Pushes: []stagingPushRead{{N: 1, IntendedAt: pass.Add(5 * time.Minute), Build: goalServiceRun("passed")}}}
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
		staging.MainRuns = []buildMainRead{{Commit: last, IntendedAt: new(merged.Add(time.Minute)), Build: goalServiceRun("passed")}}
		r.Groups = append(r.Groups, group)
		r.Stagings = append(r.Stagings, staging)
	}
	r.MainHistory = &goalHistory{Ref: "origin/main", Tip: r.end().Add(time.Hour), Commits: []goalCommit{goalBoundaryCommit(r.From)}}
	for _, pr := range r.PullRequests[1:] {
		r.MainHistory.Commits = append(r.MainHistory.Commits, goalMergeCommit(pr.Number, "main", pr.MergeCommitSHA, *pr.MergedAt))
	}
	slices.Reverse(r.MainHistory.Commits)
	return r
}

// goalServiceRun is a build-service run whose result has outcome, recorded three hours into the week.
func goalServiceRun(outcome string) *buildService {
	return &buildService{
		Jobs:   []buildJob{{Name: "mbb-plan", Run: "mbb-plan", Role: "plan", ManagerUID: "uid-plan", End: "complete", Objects: []buildObject{}}},
		Result: &buildResult{Outcome: outcome, RecordedAt: new(goalAt(3 * time.Hour))},
	}
}

func goalWeekRecord(t *testing.T) *goalRecord {
	t.Helper()
	r := readFixture[goalRecord](t, "goal", "week")
	r.Actions = fixtureActions(t)
	r.Branch, r.BotLogin = goalMainBranch, goalBotMerger
	r.MainRecordWorkflow = ".github/workflows/ci-main-record.yaml"
	return &r
}

// goalBuildWeekRecord is the week with its one group tested by the build service: its push ran on
// the build service and passed, and the build service's run of main at landed-c, the commit of the
// group's last merge, launched 30 seconds after that merge and passed. GitHub ran no group run, and
// the record holds no landed record, which goal reads only for a group GitHub tested.
func goalBuildWeekRecord(t *testing.T) *goalRecord {
	t.Helper()
	r := goalWeekRecord(t)
	s := &r.Stagings[0]
	s.Tester = "build"
	s.Pushes = []stagingPushRead{{N: 1, IntendedAt: goalAt(66 * time.Minute), Build: goalServiceRun("passed")}}
	s.MainRuns = []buildMainRead{{Commit: "landed-c", IntendedAt: new(goalAt(2*time.Hour + 30*time.Second)), Build: goalServiceRun("passed")}}
	r.Runs, r.Landed = nil, nil
	return r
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

// goalMergedAt moves every merge of the week to at; a build-service run of main moves with it, to
// 30 seconds after at.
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
		for i := range r.Landed {
			r.Landed[i].MergedAt = at
		}
		for i := range r.Stagings {
			for j := range r.Stagings[i].MainRuns {
				r.Stagings[i].MainRuns[j].IntendedAt = new(at.Add(30 * time.Second))
			}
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

// goalFixOwner is the owner of a failure's fix that the fixtures' main records name.
const goalFixOwner = "ACME-9"

// goalOnMainRecord adds a failure to the main record of the week's landing, with the owner of its
// fix when owner is not empty. mergebotgithub.MainRecord holds no owner, so the row is written
// into the record's JSON.
func goalOnMainRecord(target, key, owner string) func(*goalRecord) {
	return func(r *goalRecord) {
		publication := &r.Landed[0].Publications[0]
		var data map[string]any
		if err := json.Unmarshal(publication.Data, &data); err != nil {
			panic(err)
		}
		row := map[string]any{"target": target, "input_key": key, "since_run": 190}
		if owner != "" {
			row["owner"] = owner
		}
		rows, _ := data["failing_on_main"].([]any)
		data["failing_on_main"] = append(rows, row)
		var err error
		if publication.Data, err = json.Marshal(data); err != nil {
			panic(err)
		}
	}
}

func goalFailingOnMain(key string) func(*goalRecord) {
	return goalOnMainRecord("//tests:new", key, goalFixOwner)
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
