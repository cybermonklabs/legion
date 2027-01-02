package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
)

const goalPersonAccount = "User"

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

type goalLanding struct {
	staging stagingRead
	numbers []int
	last    pullRequest
	partial bool
}

func goalLandings(r *goalRecord) (landings []goalLanding, others, problems []string) {
	from, end := r.From, r.end()
	onMain := goalOnMain(r)
	byStaging := map[string]*goalLanding{}
	facts := map[string]pullRequest{}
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
	// Without --bot-login, the merge bot's logins are those that merged a pull request whose
	// commit a merge the bot posted binds.
	bots := map[string]bool{r.BotLogin: r.BotLogin != ""}
	if r.BotLogin == "" {
		for _, pr := range r.PullRequests {
			posted := slices.ContainsFunc(byCommit[pr.MergeCommitSHA], func(bound receiptLayer) bool { return bound.row.Action == mergebot.MergeSuccessPosted })
			if pr.MergedBy != "" && pr.MergeCommitSHA != "" && posted {
				bots[pr.MergedBy] = true
			}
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
			switch {
			case pr.MergedBy == "":
				problems = append(problems, fmt.Sprintf("#%d merged into %s at %s and the identity that merged it was not read", pr.Number, r.Branch, merged))
			case bots[pr.MergedBy]:
				problems = append(problems, fmt.Sprintf("#%d merged into %s at %s as commit %s by %s, and no receipt of the merge bot holds it", pr.Number, r.Branch, merged, pr.MergeCommitSHA, pr.MergedBy))
			case pr.MergedByType == "":
				problems = append(problems, fmt.Sprintf("#%d merged into %s at %s as commit %s by %s, whose account type was not read, and no receipt of the merge bot holds it", pr.Number, r.Branch, merged, pr.MergeCommitSHA, pr.MergedBy))
			case pr.MergedByType != goalPersonAccount:
				problems = append(problems, fmt.Sprintf("#%d merged into %s at %s as commit %s by %s, an account of type %s, and no receipt of the merge bot holds it", pr.Number, r.Branch, merged, pr.MergeCommitSHA, pr.MergedBy, pr.MergedByType))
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

func goalStagingPush(s stagingRead) (stagingPushRead, error) {
	var latest stagingPushRead
	for _, push := range s.Pushes {
		if push.N > latest.N {
			latest = push
		}
	}
	if latest.Run <= 0 {
		return stagingPushRead{}, fmt.Errorf("staging %s has no exact-tree evidence run", s.ID)
	}
	return latest, nil
}

// goalCheckLandings judges the two outcomes for each group that landed through the merge
// journal: (a) after the group's last merge, a full run tested the new branch; (b) each new failed
// test on the branch is on main's record with an owner of its fix. Only the build service's run of
// main is a full run: the bot runs every test target at the commit of a group's last merge, while
// GitHub's runs of main test only the targets a change affects.
func goalCheckLandings(r *goalRecord, out *result) {
	landings, others, problems := goalLandings(r)
	for _, problem := range problems {
		out.unread("%s", problem)
	}
	if len(others) > 0 {
		out.summary = append(out.summary, "merged into "+r.Branch+" by another identity, outside the two outcomes: "+strings.Join(others, ", "))
	}
	recorded := map[string]landedRecord{}
	for _, land := range r.Landed {
		if _, twice := recorded[land.Staging]; twice {
			out.unread("staging %s has more than one landed record", land.Staging)
		}
		recorded[land.Staging] = land
	}
	linked := map[string]bool{}
	clean := len(landings) > 0
	facts := make(map[int]pullRequest, len(r.PullRequests))
	for _, pr := range r.PullRequests {
		facts[pr.Number] = pr
	}
	onMain := goalOnMain(r)
	for _, landing := range landings {
		s, names, last := landing.staging, listed(landing.numbers), landing.last.MergeCommitSHA
		linked[s.ID] = true
		land, ok := recorded[s.ID]
		unknown := func(format string, args ...any) {
			clean = false
			out.unread("the outcomes of staging %s are UNKNOWN: its merges %s have no readable evidence: %s", s.ID, names, fmt.Sprintf(format, args...))
		}
		noFullRun := func(format string, args ...any) {
			clean = false
			line := fmt.Sprintf("after staging %s's last merge, commit %s, no full run tested the new %s: %s", s.ID, last, r.Branch, fmt.Sprintf(format, args...))
			if landing.partial {
				line += fmt.Sprintf("; the group merged %s of its %d members", names, len(s.Members))
			}
			out.fail("%s", line)
		}
		line := fmt.Sprintf("landed through the merge journal: staging %s merged %s", s.ID, names)
		if landing.partial {
			line += fmt.Sprintf(" of its %d members, partial", len(s.Members))
		}
		out.summary = append(out.summary, line+"; its last commit "+last)
		// A member that did not land through the journal may still have merged later in the
		// group: GitHub's merged search lists it with a merge time it cannot place in the window,
		// or the first-parent history holds its merge commit without the answer that names it.
		// The count of merges reports each such member UNKNOWN already.
		var unplaced []int
		for _, m := range s.Members {
			if !landing.partial || slices.Contains(landing.numbers, m.Number) {
				continue
			}
			pr, read := facts[m.Number]
			merged := read && goalMerged(pr, r.From, r.end())
			number, onHistory := onMain[pr.MergeCommitSHA]
			if slices.Contains(r.Merged, m.Number) && !merged || merged && onHistory && number == 0 {
				unplaced = append(unplaced, m.Number)
			}
		}
		switch s.Tester {
		case "build":
			if len(unplaced) > 0 {
				unknown("the merges of its members %s into %s cannot be placed, so which commit is the group's last merge is unknown", listed(unplaced), r.Branch)
				continue
			}
			if !goalCheckMainRun(r, s, last, *landing.last.MergedAt, out, unknown, noFullRun) {
				clean = false
			}
			continue
		case "", "github":
		default:
			unknown("staging %s was tested by %q, a tester goal does not know", s.ID, s.Tester)
			continue
		}
		// Dispatch records runs of the branch only for a staging the build service tested, and
		// GitHub's runs of the branch test only the targets a change affects, so no full run tested
		// the new branch after a group GitHub tested: (a) fails whatever its staging run shows. That
		// run decides only outcome (b), so a run that cannot be read leaves (b) UNKNOWN beside the
		// FAIL of (a).
		githubFails := func() {
			noFullRun("Dispatch records no run of %s for a staging that GitHub tested, and GitHub's runs of %s test only the targets a change affects", r.Branch, r.Branch)
		}
		runUnread := func(format string, args ...any) {
			githubFails()
			out.unread("outcome (b) of staging %s is UNKNOWN: its merges %s have no readable evidence: %s", s.ID, names, fmt.Sprintf(format, args...))
		}
		switch {
		case r.Actions == nil:
			runUnread("%v", actionsEvidence(nil))
			continue
		case !ok:
			runUnread("no landed record holds that staging")
			continue
		case land.Commit != last || !land.MergedAt.Equal(*landing.last.MergedAt):
			runUnread("its landed record names commit %s at %s, not its last merge %s at %s", land.Commit, land.MergedAt.UTC().Format(time.RFC3339), last, landing.last.MergedAt.UTC().Format(time.RFC3339))
			continue
		case s.Pushes != nil && len(s.Pushes) == 0:
			noFullRun("the staging records no run of its commit")
			continue
		}
		push, runErr := goalStagingPush(s)
		run := push.Run
		switch {
		case runErr != nil:
			runUnread("its staging run cannot be read: %v", runErr)
			continue
		case land.ReadError != "":
			runUnread("%s", land.ReadError)
			continue
		case run != land.Evidence.Run.ID || land.Evidence.Run.Status != "completed" || land.Evidence.Run.Attempt != 1:
			runUnread("its staging run cannot be read: run %d of the record is not the staging's run %d completed at attempt 1", land.Evidence.Run.ID, run)
			continue
		case s.SHA != land.Evidence.Run.HeadSHA:
			runUnread("its staging run %d ran at %s, not at the staging's commit %s", run, land.Evidence.Run.HeadSHA, s.SHA)
			continue
		case land.Evidence.Run.Event != stagingEvent:
			runUnread("its staging run %d has event %q, not %s", run, land.Evidence.Run.Event, stagingEvent)
			continue
		case land.Tree == "" || land.EvidenceTree == "":
			runUnread("its last commit %s has tree %q, and its staging run's tree is %q", land.Commit, land.Tree, land.EvidenceTree)
			continue
		case land.EvidenceTree != land.Tree && len(unplaced) > 0:
			githubFails()
			out.summary = append(out.summary, fmt.Sprintf("outcome (b) of staging %s is not judged: the merges of its members %s into %s cannot be placed, so which commit is the group's last merge is unknown", s.ID, listed(unplaced), r.Branch))
			if len(out.unknown) == 0 {
				out.unread("outcome (b) of staging %s is UNKNOWN: the merges of its members %s into %s cannot be placed", s.ID, listed(unplaced), r.Branch)
			}
			continue
		case land.EvidenceTree != land.Tree:
			noFullRun("its staging run %d tested tree %s, and the new %s has tree %s", run, land.EvidenceTree, r.Branch, land.Tree)
			continue
		case s.Tree != land.EvidenceTree:
			runUnread("its last commit %s has tree %q, and the staging's tree is %q", land.Commit, land.Tree, s.Tree)
			continue
		}
		githubFails()
		who := fmt.Sprintf("landed commit %s, the last merge of staging %s (%s),", land.Commit, s.ID, names)
		failures, unknowns, summary := len(out.failures), len(out.unknown), len(out.summary)
		goalCheckEvidence(r, land, who, push.BaseRuns, out)
		if len(out.failures) != failures || len(out.unknown) != unknowns || len(out.summary) != summary {
			clean = false
		}
	}
	for _, land := range r.Landed {
		if !linked[land.Staging] {
			out.unread("landed record of staging %s at %s matches no merge the journal binds", land.Staging, land.Commit)
		}
	}
	switch {
	case clean:
		out.summary = append(out.summary, fmt.Sprintf("new failed tests on %s: none", r.Branch))
	case len(landings) == 0 && len(out.failures) == 0 && len(out.unknown) == 0:
		out.unread("no group landed through the merge journal in the window, so neither outcome has a group to judge")
	}
}

// goalCheckMainRun judges both outcomes of a group the build service tested from Dispatch's runs
// of the branch for its staging: (a) needs one run at last, the commit of the group's last merge,
// launched at or after that merge at merged, with a result that passed or failed; (b) is met by a
// run that passed, and is UNKNOWN for one that failed, since goal reads neither the run's failed
// tests nor the branch's failure document. It reports whether both outcomes were met.
func goalCheckMainRun(r *goalRecord, s stagingRead, last string, merged time.Time, out *result, unknown, noFullRun func(string, ...any)) bool {
	branch := r.Branch
	if s.MainRuns == nil {
		unknown("Dispatch's staging record holds no main_runs for staging %s, which the build service tested, so its runs of %s were not read", s.ID, branch)
		return false
	}
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	var accepted, running, cancelled, early []buildMainRead
	for _, run := range s.MainRuns {
		if run.Commit != last {
			continue
		}
		switch {
		case run.IntendedAt == nil || run.IntendedAt.IsZero():
			unknown("Dispatch records a run of %s at %s with no launch time", branch, last)
			return false
		case run.IntendedAt.Before(merged):
			early = append(early, run)
		case run.Build == nil || run.Build.Result == nil:
			running = append(running, run)
		case run.Build.Result.Outcome == "passed" || run.Build.Result.Outcome == "failed":
			accepted = append(accepted, run)
		case run.Build.Result.Outcome == "none":
			cancelled = append(cancelled, run)
		default:
			unknown("the build service's run of %s at %s, launched %s, has outcome %q, not passed, failed or none", branch, last, stamp(*run.IntendedAt), run.Build.Result.Outcome)
			return false
		}
	}
	switch {
	case len(accepted) > 1:
		unknown("Dispatch records %d runs of %s at %s with a result, not one", len(accepted), branch, last)
		return false
	case len(accepted) == 1:
	case len(running) > 0:
		unknown("the build service's run of %s at %s, launched %s, has no result yet", branch, last, stamp(*running[0].IntendedAt))
		return false
	case len(cancelled) > 0:
		run := cancelled[len(cancelled)-1]
		reason := ""
		if run.Build.Result.Reason != "" {
			reason = " (" + run.Build.Result.Reason + ")"
		}
		noFullRun("the build service's run of %s at %s, launched %s, ended with no result%s", branch, last, stamp(*run.IntendedAt), reason)
		return false
	case len(early) > 0:
		run := slices.MaxFunc(early, func(a, b buildMainRead) int { return a.IntendedAt.Compare(*b.IntendedAt) })
		noFullRun("the build service's run of %s at %s launched at %s, before the merge at %s", branch, last, stamp(*run.IntendedAt), stamp(merged))
		return false
	default:
		noFullRun("Dispatch records no run of %s at %s", branch, last)
		return false
	}
	run := accepted[0]
	outcome := run.Build.Result.Outcome
	out.summary = append(out.summary, fmt.Sprintf("after staging %s's last merge, commit %s, a full run tested the new %s: the build service's run of %s at %s, launched %s, %s",
		s.ID, last, branch, branch, last, stamp(*run.IntendedAt), outcome))
	if outcome == "failed" {
		out.unread("new failed tests on %s after staging %s's last merge, commit %s: the build service's run of %s at %s failed, and goal does not read that run's failed tests or %s's failure document",
			branch, s.ID, last, branch, last, branch)
		return false
	}
	return true
}

func goalCheckEvidence(r *goalRecord, land landedRecord, who string, bases []mergebot.BaseRun, out *result) {
	e := land.Evidence
	verdict, ci, err := goalRunVerdict(e, *r.Actions)
	if err != nil {
		out.unread("landed commit %s evidence: %v", land.Commit, err)
		return
	}
	if ci != nil {
		file := e.FailedTargets[strconv.FormatInt(ci.ID, 10)]
		if knownFailedCI(e, *r.Actions) {
			kind := "one-job CI"
			if len(e.Jobs) > 1 {
				kind = "staging CI"
			}
			if e.BazelReadError != "" {
				out.summary = append(out.summary, e.BazelReadError)
			}
			if file != nil {
				for _, target := range file.Targets {
					out.summary = append(out.summary, fmt.Sprintf("staging CI run %d: %s %s", e.Run.ID, target.Label, target.Status))
				}
			}
			if e.MainCI != nil && r.MainCacheWorkflow != "" && r.MainCacheJob != "" &&
				(e.MainCI.Workflow == "" || e.MainCI.Workflow == r.MainCacheWorkflow) &&
				(e.MainCI.Job == "" || e.MainCI.Job == r.MainCacheJob) {
				for _, target := range e.MainCI.Targets {
					out.summary = append(out.summary, fmt.Sprintf("main CI run %d: %s %s", e.MainCI.Run, target.Label, target.Status))
				}
			} else if e.MainCI != nil {
				out.summary = append(out.summary, "main CI context unreadable: the recorded workflow and job are not bound to this replay's --main-cache-workflow and --main-cache-job")
			}
			if e.MainCIError != "" {
				out.summary = append(out.summary, "main CI context unreadable: "+e.MainCIError)
			}
			if file == nil || len(file.Targets) == 0 {
				out.fail("landed commit %s despite failed %s run %d, whose evidence names no failed test that main's record can hold", land.Commit, kind, e.Run.ID)
				return
			}
			records := &goalMainRecords{r: r, land: land}
			for _, target := range file.Targets {
				keys := slices.DeleteFunc(slices.Clone(target.FailedInputKeys), func(key string) bool { return key == "" })
				if len(keys) == 0 {
					out.fail("landed commit %s despite failed %s run %d: failed target %s has no input key, so main's record cannot hold it", land.Commit, kind, e.Run.ID, target.Label)
					continue
				}
				for _, key := range keys {
					records.check(who, target.Label, key, out)
				}
			}
			return
		}
		failed, err := goalCIFailure(e.Run, ci, r.BuildStep)
		if err != nil {
			out.unread("landed commit %s evidence: %v", land.Commit, err)
			return
		}
		if !failed {
			return
		}
		if file == nil || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s evidence job %s has no readable failed Bazel test", land.Commit, ci.Name)
			return
		}
		for _, target := range file.Targets {
			out.unread("landed commit %s evidence job %s failed target %s without the input key needed to judge whether the failure was new", land.Commit, ci.Name, target.Label)
		}
		return
	}
	if len(bases) != 0 {
		goalCheckBaseEvidence(r, land, who, bases, out)
		return
	}
	records := &goalMainRecords{r: r, land: land}
	for _, j := range land.Evidence.Jobs {
		class := cievidence.Conclusion(j.Conclusion).Class()
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || j.Name == verdict {
			continue
		}
		file := land.Evidence.FailedTargets[strconv.FormatInt(j.ID, 10)]
		if !cievidence.Conclusion(j.Conclusion).IsExactFailure() || file == nil || !file.Complete && !file.IncompleteOnlyForBuildService() || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
			out.unread("landed commit %s evidence job %s has no complete failed-target file", land.Commit, j.Name)
			continue
		}
		if !file.HasGraph() {
			out.unread("landed commit %s evidence job %s has a failed-target file that names no packages or global files", land.Commit, j.Name)
			continue
		}
		if file.Infrastructure != "" && !file.BuildServiceMark() {
			out.unread("landed commit %s evidence job %s: %s", land.Commit, j.Name, file.Infrastructure)
			continue
		}
		for _, target := range file.Targets {
			if target.BuildServiceFailure() {
				out.unread("landed commit %s evidence target %s failed to build for a fault of the build service (%s), and the landed record holds no member change to show that none reaches it", land.Commit, target.Label, target.Class)
				continue
			}
			if why := target.UnknownBuildFailure(); why != "" {
				out.unread("landed commit %s evidence target %s failed to build %s", land.Commit, target.Label, why)
				continue
			}
			goalCheckFailureKeys(records, land.Commit, who, j.Name, target.Label, target.FailedInputKeys, out)
		}
	}
}

func goalCheckBaseEvidence(r *goalRecord, land landedRecord, who string, refs []mergebot.BaseRun, out *result) {
	legs, err := goalReplayedBase(land.Evidence, refs, land.BaseEvidence, *r.Actions)
	if err != nil {
		out.unread("landed commit %s: %v", land.Commit, err)
		return
	}
	records := &goalMainRecords{r: r, land: land}
	for _, job := range land.Evidence.Jobs {
		class := cievidence.Conclusion(job.Conclusion).Class()
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || job.Name == r.Actions.VerdictJob {
			continue
		}
		leg, ok := legs[job.ID]
		if !ok || leg.cause.Unknown != "" || len(leg.cause.NoResult) != 0 ||
			!leg.cause.Complete && !slices.ContainsFunc(leg.cause.Targets, func(t mergebot.CauseTarget) bool { return !t.BuildService }) {
			out.unread("landed commit %s evidence job %s has no complete failed-target file after comparison with the base", land.Commit, job.Name)
			continue
		}
		for _, target := range leg.cause.Targets {
			if target.BuildService {
				out.unread("landed commit %s evidence job %s failed target %s failed to build for a fault of the build service, and the landed record holds no member change to show that none reaches it", land.Commit, job.Name, target.Label)
				continue
			}
			switch {
			case leg.mismatch[target.Label] && !leg.cause.Complete:
				out.fail("%s added failed target %s: its failure records differ from the recorded base", who, target.Label)
			case !leg.cause.Complete:
				out.unread("landed commit %s evidence job %s has no complete failed-target file after comparison with the base", land.Commit, job.Name)
			default:
				goalCheckFailureKeys(records, land.Commit, who, job.Name, target.Label, target.Keys, out)
			}
		}
	}
}

func goalCheckFailureKeys(records *goalMainRecords, commit, who, job, label string, keys []string, out *result) {
	if len(keys) == 0 {
		out.unread("landed commit %s evidence job %s failed target %s has no failed input key", commit, job, label)
		return
	}
	for _, key := range keys {
		if key == "" {
			out.unread("landed commit %s evidence job %s failed target %s has an empty failed input key", commit, job, label)
			continue
		}
		records.check(who, label, key, out)
	}
}

// goalFixRow is one row of failing_on_main in main's record, with the owner of its fix.
type goalFixRow struct {
	Target   string `json:"target"`
	InputKey string `json:"input_key"`
	Owner    string `json:"owner"`
}

// goalMainRecords reads main's records for one landing when a new failed test needs them: the
// record selected as of the merge, and the one selected as of each later publication up to the
// window's end, since the failure may reach main's record after the merge.
type goalMainRecords struct {
	r        *goalRecord
	land     landedRecord
	read     bool
	rows     []goalFixRow
	errs     []string
	reported bool
}

// goalLaterRecordTimes gives the upload time of each publication after the landing's merge,
// up to end, in order.
func goalLaterRecordTimes(land landedRecord, end time.Time) []time.Time {
	var times []time.Time
	for _, p := range land.Publications {
		if at := p.Publication.CreatedAt; at.After(land.MergedAt) && !at.After(end) {
			times = append(times, at)
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	return slices.CompactFunc(times, time.Time.Equal)
}

func (m *goalMainRecords) load() {
	if m.read {
		return
	}
	m.read = true
	for i, at := range append([]time.Time{m.land.MergedAt}, goalLaterRecordTimes(m.land, m.r.end())...) {
		rows, err := goalFixRowsAsOf(m.r, m.land, at)
		switch {
		case err != nil && i == 0:
			m.errs = append(m.errs, fmt.Sprintf("landed commit %s record: %v", m.land.Commit, err))
		case err != nil:
			m.errs = append(m.errs, fmt.Sprintf("landed commit %s record as of %s: %v", m.land.Commit, at.UTC().Format(time.RFC3339), err))
		default:
			m.rows = append(m.rows, rows...)
		}
	}
}

// goalFixRowsAsOf gives the failing_on_main rows of the record selected as of at, with the
// owner of each fix, which the selection's decoded record does not carry.
func goalFixRowsAsOf(r *goalRecord, land landedRecord, at time.Time) ([]goalFixRow, error) {
	loaded := map[int64][]byte{}
	record, err := selectRecordedMain(context.Background(), r.Repo, at, land.Publications, func(_ context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
		for _, recorded := range land.Publications {
			if recorded.Publication.ID == p.ID && len(recorded.Data) > 0 {
				loaded[p.ID] = recorded.Data
				return recorded.Data, nil
			}
		}
		return nil, fmt.Errorf("artifact %d has no recorded bytes", p.ID)
	})
	if err != nil {
		return nil, err
	}
	selected := int64(-1)
	for id, b := range loaded {
		decoded, err := mergebotgithub.DecodeMainRecord(b)
		if err == nil && decoded.ReadThrough.Equal(record.ReadThrough) && id > selected {
			selected = id
		}
	}
	var doc struct {
		FailingOnMain []goalFixRow `json:"failing_on_main"`
	}
	if err := json.Unmarshal(loaded[selected], &doc); err != nil {
		return nil, fmt.Errorf("main record artifact %d: %w", selected, err)
	}
	return doc.FailingOnMain, nil
}

// check reports the failed target at the input key as a new failed test with the owner of its
// fix, or fails it when main's record does not hold it or names no owner.
func (m *goalMainRecords) check(who, label, key string, out *result) {
	m.load()
	found, owner := false, ""
	for _, row := range m.rows {
		if row.Target == label && row.InputKey == key {
			found = true
			owner = cmp.Or(owner, row.Owner)
		}
	}
	switch {
	case owner != "":
		out.summary = append(out.summary, fmt.Sprintf("new failed test on %s: %s at input key %s, added by %s owner of its fix on main's record: %s", m.r.Branch, label, key, who, owner))
	case found:
		out.fail("%s added failed target %s at input key %s, and main's record names no owner of its fix", who, label, key)
	case len(m.errs) > 0:
		if !m.reported {
			m.reported = true
			for _, e := range m.errs {
				out.unread("%s", e)
			}
		}
	default:
		out.fail("%s added failed target %s at input key %s, which is not on main's record", who, label, key)
	}
}
