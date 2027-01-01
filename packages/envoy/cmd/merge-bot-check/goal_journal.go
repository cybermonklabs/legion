package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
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
			case pr.MergedBy == r.BotLogin:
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

func goalCheckLandings(r *goalRecord, out *result) {
	landings, others, problems := goalLandings(r)
	for _, problem := range problems {
		out.unread("%s", problem)
	}
	if len(others) > 0 {
		out.summary = append(out.summary, "merged into "+r.Branch+" by another identity, outside the failed-test rule: "+strings.Join(others, ", "))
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
		push, runErr := goalStagingPush(s)
		run := push.Run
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
		case land.Evidence.Run.Event != stagingEvent:
			weekUnknown("its staging run %d has event %q, not %s", run, land.Evidence.Run.Event, stagingEvent)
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
		goalCheckEvidence(r, land, who, push.BaseRuns, out)
	}
	for _, land := range r.Landed {
		if !linked[land.Staging] {
			out.unread("landed record of staging %s at %s matches no merge the journal binds", land.Staging, land.Commit)
		}
	}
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
			out.fail("landed commit %s despite failed %s run %d", land.Commit, kind, e.Run.ID)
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
	record, err := selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
	if err != nil {
		out.unread("landed commit %s record: %v", land.Commit, err)
		return
	}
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
			goalCheckFailureKeys(record, land.Commit, who, j.Name, target.Label, target.FailedInputKeys, out)
		}
	}
}

func goalCheckBaseEvidence(r *goalRecord, land landedRecord, who string, refs []mergebot.BaseRun, out *result) {
	legs, err := goalReplayedBase(land.Evidence, refs, land.BaseEvidence, *r.Actions)
	if err != nil {
		out.unread("landed commit %s: %v", land.Commit, err)
		return
	}
	var record mergebotgithub.MainRecord
	if goalNeedsMainRecord(legs) {
		record, err = selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
		if err != nil {
			out.unread("landed commit %s record: %v", land.Commit, err)
		}
	}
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
			case err == nil:
				goalCheckFailureKeys(record, land.Commit, who, job.Name, target.Label, target.Keys, out)
			}
		}
	}
}

func goalCheckFailureKeys(record mergebotgithub.MainRecord, commit, who, job, label string, keys []string, out *result) {
	if len(keys) == 0 {
		out.unread("landed commit %s evidence job %s failed target %s has no failed input key", commit, job, label)
		return
	}
	for _, key := range keys {
		if key == "" {
			out.unread("landed commit %s evidence job %s failed target %s has an empty failed input key", commit, job, label)
			continue
		}
		known := slices.ContainsFunc(record.FailingOnMain, func(row mergebotgithub.MainFailure) bool {
			return row.Target == label && row.InputKey == key
		})
		if !known {
			out.fail("%s added failed target %s at input key %s", who, label, key)
		}
	}
}
