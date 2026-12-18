package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// goalAddJournal adds the rows of one day's journal read to r.Journal. The route serves a row on
// each day it was intended, confirmed or revoked, so the same row can come back on several days; a
// row is its staging, pull request, head and intent time, and the one read last is kept, which is
// at least as settled as an earlier read.
func goalAddJournal(r *goalRecord, rows []goalJournalRow) {
	key := func(row goalJournalRow) string {
		return fmt.Sprintf("%s|%d|%s|%s", row.Staging, row.Number, row.Head, row.At.UTC().Format(time.RFC3339Nano))
	}
	for _, row := range rows {
		i := slices.IndexFunc(r.Journal, func(have goalJournalRow) bool { return key(have) == key(row) })
		if i >= 0 {
			r.Journal[i] = row
			continue
		}
		r.Journal = append(r.Journal, row)
	}
	slices.SortStableFunc(r.Journal, func(a, b goalJournalRow) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Number, b.Number), strings.Compare(a.Staging, b.Staging))
	})
}

// goalLanding is the bot's landing of one staging in the window, as the merge journal links it: the
// staging, its members merged into main in the window (in number order), and the one of them whose
// squash commit main reached last, whose tree is the staging's tested tree when the whole staging
// landed.
type goalLanding struct {
	staging stagingRead
	numbers []int
	last    pullRequest
}

// goalLandings links each pull request merged into main in the window to the bot's merge through
// the merge journal: the one row whose commit is the pull request's squash commit, confirmed and
// not revoked, at the pull request's merged head; then the row's staging, of which it must be a
// member. A row whose merge call GitHub refused counts when the merge was then confirmed, since the
// bot found it done at the tested head ("A merge found done"); a revoked row does not, since
// merge-bot went back to failure on its head, so the merge was not the bot's. Main's first-parent
// history orders each staging's merges, and the newest is its last. Each pull request that cannot
// be linked, and each staging whose merges cannot be ordered, is a problem naming it; the landings
// are those that link, in order of their staging's start.
func goalLandings(r *goalRecord) ([]goalLanding, []string) {
	from, end := r.From, r.end()
	var problems []string
	byStaging := map[string]*goalLanding{}
	facts := map[int]pullRequest{}
	for _, pr := range r.PullRequests {
		if !goalLanded(pr, from, end) {
			continue
		}
		facts[pr.Number] = pr
		merged := pr.MergedAt.UTC().Format(time.RFC3339)
		if pr.MergeCommitSHA == "" {
			problems = append(problems, fmt.Sprintf("#%d merged into main at %s with no merge commit in its GitHub facts", pr.Number, merged))
			continue
		}
		var rows, counting []goalJournalRow
		for _, row := range r.Journal {
			if row.Commit == pr.MergeCommitSHA {
				rows = append(rows, row)
				if row.ConfirmedAt != nil && row.RevokedAt == nil {
					counting = append(counting, row)
				}
			}
		}
		switch {
		case len(rows) == 0:
			problems = append(problems, fmt.Sprintf("#%d merged into main at %s as commit %s, which no journal row of the merge bot holds", pr.Number, merged, pr.MergeCommitSHA))
			continue
		case len(counting) == 0:
			var why []string
			for _, row := range rows {
				var reasons []string
				if row.ConfirmedAt == nil {
					reasons = append(reasons, "not confirmed")
				}
				if row.RevokedAt != nil {
					reasons = append(reasons, "revoked at "+row.RevokedAt.UTC().Format(time.RFC3339))
				}
				why = append(why, strings.Join(reasons, " and "))
			}
			problems = append(problems, fmt.Sprintf("#%d's commit %s has journal rows, none of them a merge of the bot's: %s", pr.Number, pr.MergeCommitSHA, strings.Join(why, "; ")))
			continue
		case len(counting) > 1:
			problems = append(problems, fmt.Sprintf("#%d's commit %s maps to %d journal rows of the merge bot", pr.Number, pr.MergeCommitSHA, len(counting)))
			continue
		}
		row := counting[0]
		if row.Number != pr.Number || row.Head != pr.Head {
			problems = append(problems, fmt.Sprintf("#%d's commit %s: its journal row names #%d at head %.12s, not the merged head %.12s", pr.Number, pr.MergeCommitSHA, row.Number, row.Head, pr.Head))
			continue
		}
		i := slices.IndexFunc(r.Stagings, func(s stagingRead) bool { return s.ID == row.Staging })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("#%d's journal row names staging %s, which the record does not hold", pr.Number, row.Staging))
			continue
		}
		staging := r.Stagings[i]
		if !slices.ContainsFunc(staging.Members, func(m goalMember) bool { return m.Number == pr.Number && m.Head == pr.Head }) {
			problems = append(problems, fmt.Sprintf("#%d at head %.12s is no member of staging %s, which its journal row names", pr.Number, pr.Head, staging.ID))
			continue
		}
		landing := byStaging[staging.ID]
		if landing == nil {
			landing = &goalLanding{staging: staging}
			byStaging[staging.ID] = landing
		}
		landing.numbers = append(landing.numbers, pr.Number)
	}
	var landings []goalLanding
	for _, landing := range byStaging {
		h := r.MainHistory
		names := goalNumbers(landing.numbers)
		switch {
		case h == nil:
			problems = append(problems, fmt.Sprintf("staging %s's merges %s cannot be ordered: main's first-parent history was not read", landing.staging.ID, names))
			continue
		case h.ReadError != "":
			problems = append(problems, fmt.Sprintf("staging %s's merges %s cannot be ordered: main's first-parent history at %s cannot be read", landing.staging.ID, names, h.Ref))
			continue
		}
		i := slices.IndexFunc(h.Commits, func(c goalCommit) bool { return c.Number != 0 && slices.Contains(landing.numbers, c.Number) })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("staging %s's merges %s are not on main's first-parent history at %s", landing.staging.ID, names, h.Ref))
			continue
		}
		landing.last = facts[h.Commits[i].Number]
		landings = append(landings, *landing)
	}
	slices.SortFunc(landings, func(a, b goalLanding) int {
		return cmp.Or(a.staging.StartedAt.Compare(b.staging.StartedAt), strings.Compare(a.staging.ID, b.staging.ID))
	})
	return landings, problems
}

// goalNumbers is numbers as "#1, #2, #3".
func goalNumbers(numbers []int) string {
	names := make([]string, len(numbers))
	for i, n := range numbers {
		names[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(names, ", ")
}

// goalStagingRun is the staging's exact-tree evidence run: the run of its last push.
func goalStagingRun(s stagingRead) (int64, error) {
	n, run := 0, int64(0)
	for _, push := range s.Pushes {
		if push.N > n {
			n, run = push.N, push.Run
		}
	}
	if run <= 0 {
		return 0, fmt.Errorf("staging %s has no exact-tree evidence run", s.ID)
	}
	return run, nil
}

// goalCheckLandings judges "no commit that the bot merged adds a failed test that is not on main's
// record" through the merge journal. Each pull request merged into main in the window must link to
// the bot's merge (goalLandings); each problem is UNKNOWN naming it. Each landing must have its
// recorded evidence, at its last merge's commit and time: the staging's exact-tree evidence run,
// completed at attempt 1, at the staging's commit, whose tree is the staging's tree and the last
// merge's tree, so the commits main holds after the landing are the tree that run tested. A failed
// target of that run at an input key that the main record at the last merge does not hold fails,
// naming the last commit, the staging and its merged pull requests.
func goalCheckLandings(r *goalRecord, out *result) {
	landings, problems := goalLandings(r)
	for _, problem := range problems {
		out.unread("%s", problem)
	}
	recorded := map[string]landedRecord{}
	for _, land := range r.Landed {
		if _, twice := recorded[land.Staging]; twice {
			out.unread("staging %s has more than one landed record", land.Staging)
		}
		recorded[land.Staging] = land
	}
	linked := map[string]bool{}
	for _, landing := range landings {
		s, names := landing.staging, goalNumbers(landing.numbers)
		linked[s.ID] = true
		out.summary = append(out.summary, fmt.Sprintf("landed through the merge journal: staging %s merged %s, its last commit %s", s.ID, names, landing.last.MergeCommitSHA))
		land, ok := recorded[s.ID]
		switch {
		case !ok:
			out.unread("staging %s's merges %s have no recorded evidence", s.ID, names)
			continue
		case land.Commit != landing.last.MergeCommitSHA || !land.MergedAt.Equal(*landing.last.MergedAt):
			out.unread("staging %s's landed record names commit %s at %s, not its last merge %s at %s", s.ID, land.Commit, land.MergedAt.UTC().Format(time.RFC3339), landing.last.MergeCommitSHA, landing.last.MergedAt.UTC().Format(time.RFC3339))
			continue
		}
		run, err := goalStagingRun(s)
		if err != nil || run != land.Evidence.Run.ID || land.Evidence.Run.Status != "completed" || land.Evidence.Run.Attempt != 1 {
			out.unread("landed commit %s exact-tree evidence run is unreadable", land.Commit)
			continue
		}
		if land.Tree == "" || land.EvidenceTree != land.Tree {
			out.unread("landed commit %s evidence tree differs", land.Commit)
			continue
		}
		if s.Tree != land.Tree || s.SHA != land.Evidence.Run.HeadSHA {
			out.unread("landed commit %s staging evidence is not bound to its tree", land.Commit)
			continue
		}
		goalCheckEvidence(r, land, fmt.Sprintf("landed commit %s, the last merge of staging %s (%s),", land.Commit, s.ID, names), out)
	}
	for _, land := range r.Landed {
		if !linked[land.Staging] {
			out.unread("landed record of staging %s at %s matches no merge the journal links", land.Staging, land.Commit)
		}
	}
}

// goalCheckEvidence holds land's evidence run to the main record at its merge: each failed target
// at an input key the record does not hold fails, naming who as the merge that added it.
func goalCheckEvidence(r *goalRecord, land landedRecord, who string, out *result) {
	record, err := selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
	if err != nil {
		out.unread("landed commit %s record: %v", land.Commit, err)
		return
	}
	if len(land.Evidence.Jobs) == 0 {
		out.unread("landed commit %s evidence enumerated no jobs", land.Commit)
		return
	}
	for _, j := range land.Evidence.Jobs {
		class := cievidence.Conclusion(j.Conclusion).Class()
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || verdictJob(j.Name) {
			continue
		}
		file := land.Evidence.FailedTargets[strconv.FormatInt(j.ID, 10)]
		if !cievidence.Conclusion(j.Conclusion).IsExactFailure() || file == nil || !file.Complete || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s evidence job %s has no complete failed-target file", land.Commit, j.Name)
			continue
		}
		for _, target := range file.Targets {
			if len(target.FailedInputKeys) == 0 {
				out.unread("landed commit %s evidence target %s has no failed input key", land.Commit, target.Label)
				continue
			}
			for _, key := range target.FailedInputKeys {
				if key == "" {
					out.unread("landed commit %s evidence target %s has an empty failed input key", land.Commit, target.Label)
					continue
				}
				known := slices.ContainsFunc(record.FailingOnMain, func(row mergebotgithub.MainFailure) bool {
					return row.Target == target.Label && row.InputKey == key
				})
				if !known {
					out.fail("%s added failed target %s at input key %s", who, target.Label, key)
				}
			}
		}
	}
}
