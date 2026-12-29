package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotShadowReads interface {
	DayGroups(ctx context.Context, repo string, day time.Time) ([]mergebot.Group, error)
	DayQueueReads(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error)
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error)
	RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.RunCause, error)
	GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (mergebot.Group, bool, error)
	TestedBases(ctx context.Context, repo string, heads []string) (map[string]string, error)
	QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, bool, error)
}

const mergeBotShadowWorkflow = ".github/workflows/ci.yaml"

const mergeBotStagingBranches = "automation/merge-bot/"

const mergeBotShadowTail = 6 * time.Hour

const (
	shadowNoGroup            = "no_group"
	shadowNoRun              = "no_run"
	shadowMembershipsUnknown = "memberships_unknown"
	shadowBotRanCI           = "bot_ran_ci"
	shadowDayNotOver         = "day_not_over"
	shadowStageDay           = "stage_day"
)

const (
	shadowGroupsNotTested = "groups_not_tested"
	shadowNoKnownCause    = "no_known_cause"
)

type mergeBotRunV2 struct {
	ID         int64     `json:"id"`
	Attempt    *int      `json:"attempt"`
	HeadSHA    string    `json:"head_sha"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"started_at"`
	Status     string    `json:"status"`
	Conclusion *string   `json:"conclusion"`
	URL        string    `json:"url"`
}

type mergeBotShadowRunV2 struct {
	mergeBotRunV2
	Members       []mergeBotShadowMemberV2     `json:"members"`
	MembersReadAt *time.Time                   `json:"members_read_at"`
	BotGroup      *string                      `json:"bot_group"`
	Cause         *mergeBotShadowCauseV2       `json:"cause"`
	BotGroupAt    *time.Time                   `json:"bot_group_at"`
	BotMembers    []int                        `json:"bot_members"`
	BotVerdict    string                       `json:"bot_verdict" enum:"lands,leaves,splits,runs_again,unknown,not_tested"`
	Differences   []mergeBotShadowDifferenceV2 `json:"differences" nullable:"false"`
}

type mergeBotShadowMemberV2 struct {
	Number   int                `json:"number"`
	Head     string             `json:"head"`
	Position int                `json:"position"`
	Outcome  *mergeBotOutcomeV2 `json:"outcome"`
}

type mergeBotShadowCauseV2 struct {
	Known     bool     `json:"known"`
	Verdict   string   `json:"verdict" enum:"lands,leaves,splits,runs_again,unknown"`
	Named     []int    `json:"named" nullable:"false"`
	Tests     []string `json:"tests" nullable:"false"`
	Cancelled bool     `json:"cancelled"`
}

type mergeBotShadowDifferenceV2 struct {
	Kind   string `json:"kind" enum:"github_only,bot_only,head,order,outcome,unknown"`
	Number int    `json:"number"`
	GitHub string `json:"github"`
	Bot    string `json:"bot"`
	Reason string `json:"reason"`
}

type mergeBotShadowFailureV2 struct {
	Kind   string `json:"kind" enum:"no_group,no_run,memberships_unknown,bot_ran_ci,day_not_over,stage_day"`
	Detail string `json:"detail"`
}

type mergeBotShadowDiagnosticV2 struct {
	Kind   string `json:"kind" enum:"groups_not_tested,no_known_cause"`
	Detail string `json:"detail"`
}

var mergeBotShadowAnswers = []routeAnswer{
	{Status: http.StatusNotFound}, {Status: http.StatusBadGateway}, {Status: http.StatusServiceUnavailable},
}

func (s *server) getMergeBotShadow(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if s.deps.MergeBot == nil {
		writeError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	if !slices.Contains(s.deps.MergeWindowRepos, repo) {
		writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	open, err := func() (bool, error) {
		ctx, tx, viewer, err := s.beginItemRead(withRequestViewer(r.Context(), caller))
		if err != nil {
			return false, err
		}
		defer tx.Rollback(ctx)
		return s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	}()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !open {
		writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	now := s.clock().Now()
	groupRuns, workflowRuns, through, err := readMergeBotShadowRuns(r.Context(), s.deps.GitHub, repo, day, now)
	var report mergeBotShadowV2
	if err == nil {
		err = func() error {
			ctx, tx, viewer, err := s.beginItemRead(withRequestViewer(r.Context(), caller))
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			open, err = s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
			if err != nil || !open {
				return err
			}
			workflowRuns, err = readableMergeBotWorkflowRuns(ctx, tx, viewer, repo, workflowRuns)
			if err != nil {
				return err
			}
			report, err = mergeBotShadowFromRuns(ctx, mergebotstore.NewReader(tx), viewer, repo, day, groupRuns, workflowRuns)
			if err != nil {
				return err
			}
			visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, mergeBotShadowNumbers(report))
			if err != nil {
				return err
			}
			visible.shadow(&report)
			if err := projectMergeBotOutcomePointers(ctx, tx, viewer, repo, &report); err != nil {
				return err
			}
			report.Failures, report.Diagnostics = shadowDayStatus(repo, day, through, now, report.Groups, report.Runs, report.BotRuns)
			return s.projectRelationshipText(ctx, tx, mergeBotShadowText(&report)...)
		}()
	}
	var unread *mergeBotGitHubUnread
	switch {
	case err == nil && !open:
		writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
	case errors.Is(err, githubapp.ErrNoAppKey):
		writeError(w, r, apicode.GitHubAppUnconfigured, err.Error())
	case errors.As(err, &unread):
		writeError(w, r, apicode.GitHubUnreadable, fmt.Sprintf("read %s: %s", unread.what, gitHubReason(unread.err)))
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, report)
	}
}

type mergeBotGitHubUnread struct {
	what string
	err  error
}

func (e *mergeBotGitHubUnread) Error() string { return "read " + e.what + ": " + e.err.Error() }
func (e *mergeBotGitHubUnread) Unwrap() error { return e.err }

func readMergeBotShadowRuns(ctx context.Context, github *githubapp.Client, repo string, day, now time.Time) ([]delivery.FetchedRun, []delivery.FetchedRun, time.Time, error) {
	through := day.Add(24 * time.Hour).Add(-time.Second)
	if read := now.UTC().Truncate(time.Second); read.Before(through) {
		through = read
	}
	var groupRuns, workflowRuns []delivery.FetchedRun
	if !through.Before(day) {
		owner, name, _ := strings.Cut(repo, "/")
		var err error
		groupRuns, err = delivery.ListWorkflowEventRuns(ctx, github, owner, name, mergeBotShadowWorkflow, "merge_group", day, through)
		if err != nil {
			return nil, nil, through, gitHubRunsUnread("merge_group", repo, err)
		}
		for _, event := range []string{"push", "workflow_dispatch"} {
			runs, err := delivery.ListWorkflowEventRuns(ctx, github, owner, name, mergeBotShadowWorkflow, event, day, through)
			if err != nil {
				return nil, nil, through, gitHubRunsUnread(event, repo, err)
			}
			workflowRuns = append(workflowRuns, runs...)
		}
	}
	return groupRuns, workflowRuns, through, nil
}

func readableMergeBotWorkflowRuns(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, runs []delivery.FetchedRun) ([]delivery.FetchedRun, error) {
	if viewer.All || viewer.EveryProject {
		return runs, nil
	}
	var branches []string
	for _, run := range runs {
		if run.HeadBranch != nil && strings.HasPrefix(*run.HeadBranch, mergeBotStagingBranches) {
			branches = append(branches, *run.HeadBranch)
		}
	}
	if len(branches) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select p.ref from merge_bot_staging_pushes p
		join merge_bot_stagings s on s.repo=p.repo and s.id=p.staging
		where p.repo=$1 and p.ref=any($2::text[])`, repo, branches)
	if err != nil {
		return nil, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(refs))
	for _, ref := range refs {
		readable[ref] = true
	}
	return slices.DeleteFunc(runs, func(run delivery.FetchedRun) bool {
		return run.HeadBranch == nil || !readable[*run.HeadBranch]
	}), nil
}

func mergeBotShadowFromRuns(ctx context.Context, reads mergeBotShadowReads, viewer model.Viewer, repo string, day time.Time, groupRuns, workflowRuns []delivery.FetchedRun) (mergeBotShadowV2, error) {
	end := day.Add(24 * time.Hour)
	groups, err := reads.DayGroups(ctx, repo, day)
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's groups: %w", err)
	}
	queueReads, err := reads.DayQueueReads(ctx, repo, day)
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's queue reads: %w", err)
	}
	members := mergeGroupMembers(queueReads)
	if slices.ContainsFunc(groupRuns, func(run delivery.FetchedRun) bool { return !members.holds(run.HeadSHA) }) {
		for _, neighbour := range []time.Time{day.Add(-24 * time.Hour), end} {
			more, err := reads.DayQueueReads(ctx, repo, neighbour)
			if err != nil {
				return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's queue reads of %s: %w", neighbour.Format(time.DateOnly), err)
			}
			members.add(more)
		}
	}
	if !viewer.All && !viewer.EveryProject {
		groupRuns = slices.DeleteFunc(groupRuns, func(run delivery.FetchedRun) bool { return !members.named[run.HeadSHA] })
	}
	outcomes, err := reads.OutcomesBetween(ctx, repo, day, end.Add(mergeBotShadowTail))
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's outcomes: %w", err)
	}
	causes, err := reads.RunCausesBetween(ctx, repo, day, end.Add(mergeBotShadowTail))
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's run causes: %w", err)
	}
	causesByAttempt := make(map[mergeBotAttempt]mergebot.RunCause, len(causes))
	for _, cause := range causes {
		causesByAttempt[mergeBotAttempt{cause.Run, cause.Attempt}] = cause
	}

	heads := make([]string, len(groupRuns))
	for i, run := range groupRuns {
		heads[i] = run.HeadSHA
	}
	bases, err := reads.TestedBases(ctx, repo, heads)
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge groups' tested bases: %w", err)
	}

	ended := make(map[mergeBotHead]mergebot.Outcome, len(outcomes))
	for _, outcome := range outcomes {
		ended[mergeBotHead{outcome.Number, outcome.Head}] = outcome
	}

	report := mergeBotShadowV2{
		Groups:     make([]mergeBotGroupV2, 0, len(groups)),
		QueueReads: make([]mergeBotQueueReadV2, 0, len(queueReads)),
		Outcomes:   []mergeBotOutcomeV2{},
		Runs:       make([]mergeBotShadowRunV2, 0, len(groupRuns)),
		BotRuns:    []mergeBotRunV2{},
		Failures:   []mergeBotShadowFailureV2{},
	}
	for _, group := range groups {
		report.Groups = append(report.Groups, mergeBotGroupV2Of(group, viewer))
	}
	for _, read := range queueReads {
		report.QueueReads = append(report.QueueReads, mergeBotQueueReadV2Of(read))
	}
	for _, outcome := range outcomes {
		if outcome.At.Before(end) {
			report.Outcomes = append(report.Outcomes, mergeBotOutcomeV2Of(outcome))
		}
	}
	slices.SortFunc(groupRuns, oldestRunFirst)
	for _, fetched := range groupRuns {
		run := mergeBotShadowRunV2{mergeBotRunV2: mergeBotRunV2Of(fetched), BotVerdict: "not_tested"}
		if read, ok := members.first[fetched.HeadSHA]; ok {
			run.MembersReadAt = &read.at
			run.Members = make([]mergeBotShadowMemberV2, 0, len(read.entries))
			for _, entry := range read.entries {
				member := mergeBotShadowMemberV2{Number: entry.Number, Head: entry.Head, Position: entry.Position}
				if outcome, ok := ended[mergeBotHead{entry.Number, entry.Head}]; ok &&
					(outcome.GroupSHA != "" || !outcome.At.Before(read.at)) &&
					(outcome.GroupSHA == "" || slices.ContainsFunc(read.groups, func(group mergebot.QueueGroup) bool { return group.GroupSHA == outcome.GroupSHA })) {
					member.Outcome = new(mergeBotOutcomeV2Of(outcome))
				}
				run.Members = append(run.Members, member)
			}
		}
		var entryAt time.Time
		var entryAfter *time.Time
		entryKnown := false
		entryAmbiguous := false
		if run.MembersReadAt != nil {
			for _, member := range run.Members {
				at, previousEnd, found, ambiguous, err := reads.QueueEntryStart(ctx, repo, member.Number, member.Head, *run.MembersReadAt)
				if err != nil {
					return mergeBotShadowV2{}, fmt.Errorf("read queue entry for #%d in run %d: %w", member.Number, fetched.RunID, err)
				}
				entryAmbiguous = entryAmbiguous || ambiguous
				if found && (!entryKnown || at.Before(entryAt)) {
					entryAt, entryAfter, entryKnown = at, previousEnd, true
				} else if found && at.Equal(entryAt) && previousEnd != nil && (entryAfter == nil || previousEnd.After(*entryAfter)) {
					entryAfter = previousEnd
				}
			}
		}
		var group mergebot.Group
		var hasGroup bool
		if entryKnown && !entryAmbiguous {
			memberNumbers := make([]int, len(run.Members))
			for i, member := range run.Members {
				memberNumbers[i] = member.Number
			}
			group, hasGroup, err = reads.GroupAtOrBefore(ctx, repo, entryAt, entryAfter, memberNumbers)
			if err != nil {
				return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's group at run %d's queue entry: %w", fetched.RunID, err)
			}
		}
		if hasGroup {
			run.BotGroup = new(group.ID.String())
			run.BotGroupAt = new(group.PassAt.UTC())
			run.BotMembers = make([]int, 0, len(group.Members))
			for _, member := range group.Members {
				run.BotMembers = append(run.BotMembers, member.Number)
			}
		}
		verdict := "unknown"
		if mergeBotRunFailed(fetched.Conclusion) {
			run.Cause = runCause(causesByAttempt, fetched)
			verdict = run.Cause.Verdict
		}
		if fetched.Conclusion != nil && cievidence.Conclusion(*fetched.Conclusion).Class() == cievidence.ClassPass {
			verdict = "lands"
		}
		if hasGroup && shadowGroupWasTested(run.Members, group.Members, bases[fetched.HeadSHA], group.BaseSHA) {
			run.BotVerdict = verdict
		}
		entryProblem := ""
		if entryAmbiguous {
			entryProblem = "queue read unnamed"
		} else if !entryKnown {
			entryProblem = "queue entry unknown"
		}
		run.Differences = shadowDifferences(run, group, hasGroup, entryProblem)
		if hasGroup {
			base := bases[fetched.HeadSHA]
			switch {
			case base == "" || group.BaseSHA == "":
				actual, proposed := "base unknown", "base unknown"
				if base != "" {
					actual = "base " + base
				}
				if group.BaseSHA != "" {
					proposed = "base " + group.BaseSHA
				}
				run.Differences = append(run.Differences, mergeBotShadowDifferenceV2{
					Kind: "unknown", GitHub: actual, Bot: proposed, Reason: "fact_not_read",
				})
			case base != group.BaseSHA:
				run.Differences = append(run.Differences, mergeBotShadowDifferenceV2{
					Kind: "head", GitHub: "base " + base, Bot: "base " + group.BaseSHA, Reason: "head_changed",
				})
			}
		}
		report.Runs = append(report.Runs, run)
	}
	slices.SortFunc(workflowRuns, oldestRunFirst)
	for _, fetched := range workflowRuns {
		if fetched.HeadBranch != nil && strings.HasPrefix(*fetched.HeadBranch, mergeBotStagingBranches) {
			report.BotRuns = append(report.BotRuns, mergeBotRunV2Of(fetched))
		}
	}
	return report, nil
}

func gitHubRunsUnread(event, repo string, err error) error {
	if errors.Is(err, githubapp.ErrNoAppKey) {
		return err
	}
	return &mergeBotGitHubUnread{what: fmt.Sprintf("the %s %s runs of %s", mergeBotShadowWorkflow, event, repo), err: err}
}

func shadowDayStatus(repo string, day, through, now time.Time, groups []mergeBotGroupV2, runs []mergeBotShadowRunV2, botRuns []mergeBotRunV2) ([]mergeBotShadowFailureV2, []mergeBotShadowDiagnosticV2) {
	failures := []mergeBotShadowFailureV2{}
	diagnostics := []mergeBotShadowDiagnosticV2{}
	date := day.Format(time.DateOnly)
	nonempty := slices.ContainsFunc(groups, func(group mergeBotGroupV2) bool { return len(group.Members) > 0 })
	known, tested, failedCause := false, false, false
	for _, run := range runs {
		known = known || (len(run.Members) > 0 && !slices.ContainsFunc(run.Members, func(member mergeBotShadowMemberV2) bool {
			return member.Number <= 0 || member.Head == ""
		}))
		switch run.BotVerdict {
		case "lands", "leaves", "splits", "runs_again":
			tested = true
		}
		failedCause = failedCause || (mergeBotRunFailed(run.Conclusion) && run.Cause != nil && run.Cause.Known)
	}
	if !nonempty {
		failures = append(failures, mergeBotShadowFailureV2{shadowNoGroup, fmt.Sprintf("the merge bot recorded no group with members of %s on %s", repo, date)})
	}
	if slices.ContainsFunc(groups, func(group mergeBotGroupV2) bool {
		return group.Mode == mergebot.ModeStage || group.Mode == mergebot.ModeLand
	}) {
		failures = append(failures, mergeBotShadowFailureV2{shadowStageDay,
			fmt.Sprintf("the merge bot recorded a stage or land group of %s on %s", repo, date)})
	}
	switch {
	case len(runs) == 0:
		failures = append(failures, mergeBotShadowFailureV2{shadowNoRun, fmt.Sprintf(
			"GitHub holds no merge-group run of %s created on %s, so no group of GitHub's is compared", repo, date)})
	case !known:
		failures = append(failures, mergeBotShadowFailureV2{shadowMembershipsUnknown, fmt.Sprintf(
			"no queue read identifies every pull request and head in a nonempty membership for any of the %d merge-group runs of %s on %s", len(runs), repo, date)})
	}
	if len(runs) > 0 && !tested {
		diagnostics = append(diagnostics, mergeBotShadowDiagnosticV2{shadowGroupsNotTested, fmt.Sprintf(
			"none of the %d merge-group runs of %s on %s tested the proposed bot group", len(runs), repo, date)})
	}
	if !failedCause {
		diagnostics = append(diagnostics, mergeBotShadowDiagnosticV2{shadowNoKnownCause, fmt.Sprintf(
			"no failed merge-group run of %s on %s has a known recorded cause", repo, date)})
	}
	if len(botRuns) > 0 {
		ids := make([]string, len(botRuns))
		for i, run := range botRuns {
			ids[i] = fmt.Sprint(run.ID)
		}
		failures = append(failures, mergeBotShadowFailureV2{shadowBotRanCI, fmt.Sprintf(
			"the merge bot started %d CI runs on its staging branches (%s*) on %s: %s", len(botRuns), mergeBotStagingBranches, date, strings.Join(ids, ", "))})
	}
	if end := day.Add(24 * time.Hour); now.Before(end) {
		failures = append(failures, mergeBotShadowFailureV2{shadowDayNotOver, fmt.Sprintf(
			"%s ends at %s and was read at %s: its runs are read through %s", date, end.Format(time.RFC3339), now.UTC().Format(time.RFC3339), through.Format(time.RFC3339))})
	}
	return failures, diagnostics
}

type mergeBotHead struct {
	number int
	head   string
}

type mergeGroupRead struct {
	at      time.Time
	entries []mergebot.QueueEntry
	groups  []mergebot.QueueGroup
}

type mergeGroupReads struct {
	first map[string]mergeGroupRead
	named map[string]bool
}

func mergeGroupMembers(reads []mergebot.QueueRead) mergeGroupReads {
	members := mergeGroupReads{first: map[string]mergeGroupRead{}, named: map[string]bool{}}
	members.add(reads)
	return members
}

func (m mergeGroupReads) add(reads []mergebot.QueueRead) {
	for _, read := range reads {
		for _, group := range read.Groups {
			if group.GroupSHA != "" {
				m.named[group.GroupSHA] = true
			}
		}
		entries, ends, disorder := mergebot.QueueOrder(read.Groups)
		if disorder != "" {
			continue
		}
		for i, group := range read.Groups {
			if group.GroupSHA == "" {
				continue
			}
			if kept, ok := m.first[group.GroupSHA]; !ok || read.ReadAt.Before(kept.at) {
				m.first[group.GroupSHA] = mergeGroupRead{at: read.ReadAt, entries: entries[:ends[i]:ends[i]], groups: read.Groups[: i+1 : i+1]}
			}
		}
	}
}

func (m mergeGroupReads) holds(sha string) bool {
	_, ok := m.first[sha]
	return ok
}

func mergeBotRunFailed(conclusion *string) bool {
	return conclusion != nil && mergebot.FailedConclusion(*conclusion)
}

type mergeBotAttempt struct {
	run     int64
	attempt int
}

func runCause(records map[mergeBotAttempt]mergebot.RunCause, run delivery.FetchedRun) *mergeBotShadowCauseV2 {
	cause := &mergeBotShadowCauseV2{Verdict: "unknown", Named: []int{}, Tests: []string{}}
	if run.RunAttempt == nil {
		return cause
	}
	record, found := records[mergeBotAttempt{run.RunID, *run.RunAttempt}]
	if !found || record.GroupSHA != run.HeadSHA {
		return cause
	}
	cause.Cancelled = record.Cancelled
	switch record.Verdict {
	case "lands", "leaves", "splits", "runs_again":
		cause.Known = true
		cause.Verdict = record.Verdict
		if len(record.Tests) > 0 {
			cause.Tests = record.Tests
		}
		if len(record.Named) > 0 && (record.Verdict == "leaves" || record.Verdict == "splits") {
			cause.Named = record.Named
		}
	}
	return cause
}

func shadowGroupWasTested(actual []mergeBotShadowMemberV2, proposed []mergebot.Member, actualBase, proposedBase string) bool {
	if actualBase == "" || actualBase != proposedBase || actual == nil || len(actual) != len(proposed) {
		return false
	}
	for i, member := range actual {
		if member.Number != proposed[i].Number || member.Head != proposed[i].Head {
			return false
		}
	}
	return true
}

func shadowDifferences(run mergeBotShadowRunV2, group mergebot.Group, hasGroup bool, entryProblem string) []mergeBotShadowDifferenceV2 {
	differences := []mergeBotShadowDifferenceV2{}
	if !hasGroup {
		difference := mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "not compared", Bot: "unknown", Reason: "no_bot_group"}
		if entryProblem != "" {
			difference.GitHub, difference.Bot, difference.Reason = entryProblem, "not compared", "fact_not_read"
		}
		differences = append(differences, difference)
	}
	if run.Members == nil {
		return append(differences, mergeBotShadowDifferenceV2{
			Kind: "unknown", GitHub: "unknown", Bot: "not compared", Reason: "membership_unknown",
		})
	}
	if !hasGroup {
		return differences
	}
	botHeads := make(map[int]string, len(group.Members))
	for _, member := range group.Members {
		botHeads[member.Number] = member.Head
	}
	githubMembers := make(map[int]bool, len(run.Members))
	var githubOrder, botOrder []int
	for _, member := range run.Members {
		githubMembers[member.Number] = true
		botHead, included := botHeads[member.Number]
		if !included {
			reason := "not_in_bot_group"
			for _, left := range group.LeftOut {
				if left.Number == member.Number {
					reason = string(left.Reason)
					break
				}
			}
			differences = append(differences, mergeBotShadowDifferenceV2{
				Kind: "github_only", Number: member.Number, GitHub: "member", Bot: "left_out", Reason: reason,
			})
			continue
		}
		githubOrder = append(githubOrder, member.Number)
		if member.Head != botHead {
			differences = append(differences, mergeBotShadowDifferenceV2{
				Kind: "head", Number: member.Number, GitHub: member.Head, Bot: botHead, Reason: "head_changed",
			})
			continue
		}
		if member.Outcome == nil {
			differences = append(differences, mergeBotShadowDifferenceV2{
				Kind: "unknown", Number: member.Number, GitHub: "unknown", Bot: run.BotVerdict, Reason: "outcome_not_recorded",
			})
			continue
		}
		botOutcome, reason := "unknown", "bot_verdict_unknown"
		switch run.BotVerdict {
		case "lands":
			botOutcome, reason = "land", "bot_would_land"
		case "leaves":
			botOutcome, reason = "retest", "bot_would_retest"
			if run.Cause != nil && slices.Contains(run.Cause.Named, member.Number) {
				botOutcome, reason = "remove", "bot_cause_names_member"
			}
		case "splits", "runs_again":
			botOutcome, reason = "retest", "bot_would_retest"
		case "not_tested":
			botOutcome, reason = "not_tested", "bot_group_not_tested"
		}
		landed := member.Outcome.Kind == mergebot.OutcomeLanded
		if (landed && botOutcome == "land") || (!landed && botOutcome == "remove") {
			continue
		}
		differences = append(differences, mergeBotShadowDifferenceV2{
			Kind: "outcome", Number: member.Number, GitHub: member.Outcome.Kind, Bot: botOutcome, Reason: reason,
		})
	}
	for _, member := range group.Members {
		if githubMembers[member.Number] {
			botOrder = append(botOrder, member.Number)
		} else {
			differences = append(differences, mergeBotShadowDifferenceV2{
				Kind: "bot_only", Number: member.Number, GitHub: "absent", Bot: "member", Reason: "not_in_github_group",
			})
		}
	}
	if !slices.Equal(githubOrder, botOrder) {
		differences = append(differences, mergeBotShadowDifferenceV2{
			Kind: "order", GitHub: shadowOrderText(githubOrder), Bot: shadowOrderText(botOrder), Reason: "admission_order",
		})
	}
	return differences
}

func shadowOrderText(numbers []int) string {
	order := make([]string, len(numbers))
	for i, number := range numbers {
		order[i] = fmt.Sprintf("#%d", number)
	}
	return strings.Join(order, ", ")
}

func oldestRunFirst(a, b delivery.FetchedRun) int {
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return int(a.RunID - b.RunID)
}

func mergeBotRunV2Of(run delivery.FetchedRun) mergeBotRunV2 {
	branch := ""
	if run.HeadBranch != nil {
		branch = *run.HeadBranch
	}
	return mergeBotRunV2{
		ID: run.RunID, Attempt: run.RunAttempt, HeadSHA: run.HeadSHA, HeadBranch: branch,
		CreatedAt: run.CreatedAt.UTC(), StartedAt: run.StartedAt.UTC(), Status: run.Status, Conclusion: run.Conclusion, URL: run.URL,
	}
}

func mergeBotQueueReadV2Of(read mergebot.QueueRead) mergeBotQueueReadV2 {
	groups := make([]mergeBotQueueGroupV2, 0, len(read.Groups))
	for _, group := range read.Groups {
		entries := make([]mergeBotQueueEntryV2, 0, len(group.Entries))
		for _, entry := range group.Entries {
			entries = append(entries, mergeBotQueueEntryV2{Number: entry.Number, Head: entry.Head, Position: entry.Position})
		}
		groups = append(groups, mergeBotQueueGroupV2{GroupSHA: group.GroupSHA, Entries: entries})
	}
	return mergeBotQueueReadV2{ReadAt: read.ReadAt.UTC(), Groups: groups}
}

func mergeBotOutcomeV2Of(outcome mergebot.Outcome) mergeBotOutcomeV2 {
	answer := mergeBotOutcomeV2{Number: outcome.Number, Head: outcome.Head, Kind: outcome.Kind, EndedAt: outcome.At.UTC()}
	if outcome.GroupSHA != "" {
		answer.GroupSHA = new(outcome.GroupSHA)
	}
	if outcome.GroupID != uuid.Nil {
		answer.GroupID = new(outcome.GroupID.String())
	}
	if outcome.Run != 0 {
		answer.Run = new(outcome.Run)
	}
	if outcome.Test != "" {
		answer.Test = new(outcome.Test)
	}
	return answer
}
