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

// goalBotMerger is the login GitHub gives as merged_by for a merge made with a token of App
// 5341240, the merge bot's App: its bot user, id 343353655 (GET /users/legion-implementer%5Bbot%5D).
// Every token of that App is one GitHub actor.
const goalBotMerger = "legion-implementer[bot]"

// goalPersonAccount is GitHub's merged_by.type of a person's account; an App's is Bot.
const goalPersonAccount = "User"

// goalAddJournal adds the rows of one day's journal read to r.Journal. The route serves a row on
// each day it was written on, so the same unit can come back on several days; a unit is its
// staging, action, intent time and layers, and the one read last is kept, which is at least as
// settled as an earlier read.
func goalAddJournal(r *goalRecord, rows []goalJournalRow) {
	key := func(row goalJournalRow) string {
		layers := make([]string, len(row.Layers))
		for i, layer := range row.Layers {
			layers[i] = fmt.Sprintf("%d@%s", layer.Number, layer.Head)
		}
		return fmt.Sprintf("%s|%s|%s|%s", row.Staging, row.Action, row.IntendedAt.UTC().Format(time.RFC3339Nano), strings.Join(layers, ","))
	}
	index := make(map[string]int, len(r.Journal)+len(rows))
	for i, have := range r.Journal {
		k := key(have)
		if _, ok := index[k]; !ok {
			index[k] = i
		}
	}
	for _, row := range rows {
		k := key(row)
		if i, ok := index[k]; ok {
			r.Journal[i] = row
			continue
		}
		index[k] = len(r.Journal)
		r.Journal = append(r.Journal, row)
	}
	slices.SortStableFunc(r.Journal, func(a, b goalJournalRow) int {
		return cmp.Or(a.IntendedAt.Compare(b.IntendedAt), strings.Compare(a.Staging, b.Staging), strings.Compare(a.Action, b.Action))
	})
}

// goalLanding is the bot's landing of one staging in the window, as the merge journal links it: the
// staging, its members merged into main in the window (in number order), and the one of them whose
// squash commit main reached last. A landing is partial where the staging holds a member that did
// not merge in the window; the last commit of a whole landing has the staging's tested tree, while
// a partial landing's last commit holds only part of it and is judged on the staging run alone.
type goalLanding struct {
	staging stagingRead
	numbers []int
	last    pullRequest
	partial bool
}

// goalLandings binds the merge journal's receipts first: a confirmed row whose action is
// success_posted or found_done (receipt) is the bot's own landing of its layers, whatever each
// merge's merged_by reads, since a member that another token merged at the tested head, onto the
// commit the bot read, is the bot's own merge. Each pull request merged into main in the window,
// its merge commit on main's first-parent history (goalLanded), binds to the receipt layer whose
// commit is that merge commit, at its number and merged head, and that receipt to its staging, of
// which it must be a member. Main's first-parent history orders each staging's merges, and the
// newest is its last.
//
// A merge that matches no receipt leaves the failed-test rule when a person merged it, the admin
// bypass: it is listed in others, and counts for the floor and the waits as every merge does. One
// that App 5341240 merged, and one whose identity was not read, are problems: a reading that cannot
// fail is no pass. Each pull request that cannot be bound is a problem naming it; the landings are
// those that bind, in order of their staging's start.
func goalLandings(r *goalRecord) (landings []goalLanding, others, problems []string) {
	from, end := r.From, r.end()
	onMain := goalOnMain(r)
	byStaging := map[string]*goalLanding{}
	facts := map[string]pullRequest{}
	// Each receipt's layers, by the squash commit they made: the bot's own merges, bound first.
	type receiptLayer struct {
		row   goalJournalRow
		layer goalJournalLayer
	}
	byCommit := map[string][]receiptLayer{}
	for _, row := range r.Journal {
		if !row.receipt() {
			continue
		}
		for _, layer := range row.Layers {
			byCommit[layer.Commit] = append(byCommit[layer.Commit], receiptLayer{row, layer})
		}
	}
	for _, pr := range r.PullRequests {
		if !goalLanded(pr, from, end, onMain) {
			continue
		}
		facts[pr.MergeCommitSHA] = pr
		merged := pr.MergedAt.UTC().Format(time.RFC3339)
		bound := byCommit[pr.MergeCommitSHA]
		switch {
		case len(bound) > 1:
			problems = append(problems, fmt.Sprintf("#%d's commit %s maps to %d receipts of the merge bot", pr.Number, pr.MergeCommitSHA, len(bound)))
			continue
		case len(bound) == 0:
			// No receipt: a person's merge, merged_by.type User, as the admin bypass is, leaves the
			// rule; a merge by the bot's own App, by another App, or by an identity or account type
			// that was not read, is UNKNOWN.
			switch {
			case pr.MergedBy == "":
				problems = append(problems, fmt.Sprintf("#%d merged into main at %s and the identity that merged it was not read", pr.Number, merged))
			case pr.MergedBy == goalBotMerger:
				problems = append(problems, fmt.Sprintf("#%d merged into main at %s as commit %s by %s, and no receipt of the merge bot holds it", pr.Number, merged, pr.MergeCommitSHA, pr.MergedBy))
			case pr.MergedByType == "":
				problems = append(problems, fmt.Sprintf("#%d merged into main at %s as commit %s by %s, whose account type was not read, and no receipt of the merge bot holds it", pr.Number, merged, pr.MergeCommitSHA, pr.MergedBy))
			case pr.MergedByType != goalPersonAccount:
				problems = append(problems, fmt.Sprintf("#%d merged into main at %s as commit %s by %s, an account of type %s, and no receipt of the merge bot holds it", pr.Number, merged, pr.MergeCommitSHA, pr.MergedBy, pr.MergedByType))
			default:
				others = append(others, fmt.Sprintf("#%d by %s", pr.Number, pr.MergedBy))
			}
			continue
		}
		row, layer := bound[0].row, bound[0].layer
		if layer.Number != pr.Number || layer.Head != pr.Head {
			problems = append(problems, fmt.Sprintf("#%d's commit %s: its receipt names #%d at head %.12s, not the merged head %.12s", pr.Number, pr.MergeCommitSHA, layer.Number, layer.Head, pr.Head))
			continue
		}
		i := slices.IndexFunc(r.Stagings, func(s stagingRead) bool { return s.ID == row.Staging })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("#%d's receipt names staging %s, which the record does not hold", pr.Number, row.Staging))
			continue
		}
		staging := r.Stagings[i]
		if !slices.ContainsFunc(staging.Members, func(m goalMember) bool { return m.Number == pr.Number && m.Head == pr.Head }) {
			problems = append(problems, fmt.Sprintf("#%d at head %.12s is no member of staging %s, which its receipt names", pr.Number, pr.Head, staging.ID))
			continue
		}
		landing := byStaging[staging.ID]
		if landing == nil {
			landing = &goalLanding{staging: staging}
			byStaging[staging.ID] = landing
		}
		landing.numbers = append(landing.numbers, pr.Number)
	}
	for _, landing := range byStaging {
		// Each landed merge commit is on main's first-parent history, newest first.
		i := slices.IndexFunc(r.MainHistory.Commits, func(c goalCommit) bool {
			pr, ok := facts[c.SHA]
			return ok && slices.Contains(landing.numbers, pr.Number)
		})
		landing.last = facts[r.MainHistory.Commits[i].SHA]
		landing.partial = len(landing.numbers) < len(landing.staging.Members)
		landings = append(landings, *landing)
	}
	slices.SortFunc(landings, func(a, b goalLanding) int {
		return cmp.Or(a.staging.StartedAt.Compare(b.staging.StartedAt), strings.Compare(a.staging.ID, b.staging.ID))
	})
	return landings, others, problems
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
// record" through the merge journal's receipts. Each pull request merged into main in the window
// must bind to one (goalLandings); each problem is UNKNOWN naming it, and a person's merge that
// matches no receipt is listed, outside this rule. Each landing must have its recorded evidence, at
// its last merge's commit and time, and its staging's exact-tree evidence run, completed at attempt
// 1, at the staging's commit. A landing of every member of its staging is held to the tested tree
// as well: the last merge's tree, the staging's tree and the run's tree are one, so the commits
// main holds after it are the tree that run tested. A landing of part of its staging, after a stop,
// is judged on that run alone, since its tree held each merged member, and the report names it
// partial with its merged members. Where any merge the bot counts as its own has no readable
// evidence, the week's failed-test rule is UNKNOWN, naming the staging, its merges and the reason;
// the waits, the floor, the backlog and the cancellation rule are judged and reported as ever. A
// failed target of the run at an input key that the main record at the last merge does not hold
// fails, naming the last commit or the run, the staging and its merged pull requests.
func goalCheckLandings(r *goalRecord, out *result) {
	landings, others, problems := goalLandings(r)
	for _, problem := range problems {
		out.unread("%s", problem)
	}
	if len(others) > 0 {
		out.summary = append(out.summary, "merged into main by another identity, outside the failed-test rule: "+strings.Join(others, ", "))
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
		s, names := landing.staging, listed(landing.numbers)
		linked[s.ID] = true
		land, ok := recorded[s.ID]
		run, runErr := goalStagingRun(s)
		// A merge of the bot's whose evidence cannot be read leaves the whole week's rule UNKNOWN.
		weekUnknown := func(format string, args ...any) {
			out.unread("the week's failed-test rule is UNKNOWN: staging %s's merges %s have no readable evidence: %s", s.ID, names, fmt.Sprintf(format, args...))
		}
		line := fmt.Sprintf("landed through the merge journal: staging %s merged %s", s.ID, names)
		if landing.partial {
			line += fmt.Sprintf(" of its %d members, partial, judged on staging run %d", len(s.Members), run)
		}
		out.summary = append(out.summary, line+fmt.Sprintf("; its last commit %s", landing.last.MergeCommitSHA))
		switch {
		case !ok:
			weekUnknown("no landed record holds that staging")
			continue
		case land.ReadError != "":
			weekUnknown("%s", land.ReadError)
			continue
		case land.Commit != landing.last.MergeCommitSHA || !land.MergedAt.Equal(*landing.last.MergedAt):
			weekUnknown("its landed record names commit %s at %s, not its last merge %s at %s", land.Commit, land.MergedAt.UTC().Format(time.RFC3339), landing.last.MergeCommitSHA, landing.last.MergedAt.UTC().Format(time.RFC3339))
			continue
		}
		switch {
		case runErr != nil:
			weekUnknown("its staging run cannot be read: %v", runErr)
			continue
		case run != land.Evidence.Run.ID || land.Evidence.Run.Status != "completed" || land.Evidence.Run.Attempt != 1:
			weekUnknown("its staging run cannot be read: run %d of the record is not the staging's run %d completed at attempt 1", land.Evidence.Run.ID, run)
			continue
		case s.SHA != land.Evidence.Run.HeadSHA:
			weekUnknown("its staging run %d ran at %s, not at the staging's commit %s", run, land.Evidence.Run.HeadSHA, s.SHA)
			continue
		}
		if !landing.partial {
			switch {
			case land.Tree == "" || land.EvidenceTree != land.Tree:
				weekUnknown("its last commit %s has tree %q, and its staging run's tree is %q", land.Commit, land.Tree, land.EvidenceTree)
				continue
			case s.Tree != land.Tree:
				weekUnknown("its last commit %s has tree %q, and the staging's tree is %q", land.Commit, land.Tree, s.Tree)
				continue
			}
		}
		who := fmt.Sprintf("landed commit %s, the last merge of staging %s (%s),", land.Commit, s.ID, names)
		if landing.partial {
			who = fmt.Sprintf("staging %s's run %d, whose tree held its merges %s,", s.ID, run, names)
		}
		goalCheckEvidence(r, land, who, out)
	}
	for _, land := range r.Landed {
		if !linked[land.Staging] {
			out.unread("landed record of staging %s at %s matches no merge the journal binds", land.Staging, land.Commit)
		}
	}
}

// goalCheckEvidence holds land's evidence run to the main record at its merge: each failed target
// at an input key the record does not hold fails, naming who as the merge that added it. A target
// that failed to build with a failure that names no member (FailedTarget.UnknownBuildFailure) is
// unread, whatever keys the record holds.
func goalCheckEvidence(r *goalRecord, land landedRecord, who string, out *result) {
	e := land.Evidence
	verdict := runVerdictJob(e.Jobs)
	switch {
	case unrecognizedCILayout(e, verdict):
		out.unread("landed commit %s evidence job %s is not the only job and has no %s verdict", land.Commit, mergebot.CICheck, mergebot.CIOKCheck)
		return
	case verdict == mergebot.CICheck:
		if knownFailedCI(e) {
			out.fail("landed commit %s despite failed one-job CI run %d", land.Commit, e.Run.ID)
			if e.BazelReadError != "" {
				out.summary = append(out.summary, e.BazelReadError)
			}
			if file := e.FailedTargets[strconv.FormatInt(e.Jobs[0].ID, 10)]; file != nil {
				for _, target := range file.Targets {
					out.summary = append(out.summary, fmt.Sprintf("staging CI run %d: %s %s", e.Run.ID, target.Label, target.Status))
				}
			}
			if e.MainCI != nil {
				for _, target := range e.MainCI.Targets {
					out.summary = append(out.summary, fmt.Sprintf("main CI run %d: %s %s", e.MainCI.Run, target.Label, target.Status))
				}
			}
			if e.MainCIError != "" {
				out.summary = append(out.summary, "main CI context unreadable: "+e.MainCIError)
			}
			return
		}
		failed, err := goalCIFailure(e)
		if err != nil {
			out.unread("landed commit %s evidence: %v", land.Commit, err)
			return
		}
		if !failed {
			return
		}
		file := e.FailedTargets[strconv.FormatInt(e.Jobs[0].ID, 10)]
		if file == nil || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s evidence job %s has no readable failed Bazel test", land.Commit, verdict)
			return
		}
		for _, target := range file.Targets {
			out.unread("landed commit %s evidence job %s failed target %s without the input key needed to judge whether the failure was new", land.Commit, verdict, target.Label)
		}
		return
	}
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
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || j.Name == mergebot.CIOKCheck {
			continue
		}
		file := land.Evidence.FailedTargets[strconv.FormatInt(j.ID, 10)]
		if !cievidence.Conclusion(j.Conclusion).IsExactFailure() || file == nil || !file.Complete || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s evidence job %s has no complete failed-target file", land.Commit, j.Name)
			continue
		}
		for _, target := range file.Targets {
			if why := target.UnknownBuildFailure(); why != "" {
				out.unread("landed commit %s evidence target %s failed to build %s", land.Commit, target.Label, why)
				continue
			}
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
