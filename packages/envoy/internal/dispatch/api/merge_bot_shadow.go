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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mergeBotShadowReads is what GET /api/v2/merge-bot/shadow reads of the merge bot's records: the
// part of mergebot.Store it needs, with the Store's own signatures, so any mergebot.Store serves
// it.
type mergeBotShadowReads interface {
	DayGroups(ctx context.Context, repo string, day time.Time) ([]mergebot.Group, error)
	DayQueueReads(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error)
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error)
}

// mergeBotShadowWorkflow is the workflow whose runs the report reads: the CI router, the one
// workflow of cybermonklabs/legion that GitHub's merge queue starts (its merge_group trigger), and
// the one a push to the bot's staging branches starts.
const mergeBotShadowWorkflow = ".github/workflows/ci.yaml"

// mergeBotStagingBranches is the prefix of the bot's staging branches,
// automation/merge-bot/<group>: a CI run on one of them is a run the bot started.
const mergeBotStagingBranches = "automation/merge-bot/"

// mergeBotShadowTail is how long past the day's end the report reads the records of the day's
// merge-group runs: a run created late in the day ends after midnight, and the outcomes of the
// heads it ends are recorded then, as are queue reads of its merge group. Six hours is GitHub's
// limit on one job of a hosted runner and three times the longest merge-group run of
// cybermonklabs/legion on 2026-12-06 (118 minutes, created to last update).
const mergeBotShadowTail = 6 * time.Hour

// The kinds of a mergeBotShadowFailureV2: each reason a day fails as the bot's print-only day.
const (
	shadowNoGroup            = "no_group"
	shadowNoRun              = "no_run"
	shadowMembershipsUnknown = "memberships_unknown"
	shadowBotRanCI           = "bot_ran_ci"
	shadowDayNotOver         = "day_not_over"
)

// mergeBotRunV2 is one GitHub Actions run of mergeBotShadowWorkflow: its id and attempt, the
// commit and branch it ran on, when it was created, its status and its conclusion (null while it
// runs), and its page.
type mergeBotRunV2 struct {
	ID         int64     `json:"id"`
	Attempt    *int      `json:"attempt"`
	HeadSHA    string    `json:"head_sha"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
	Status     string    `json:"status"`
	Conclusion *string   `json:"conclusion"`
	URL        string    `json:"url"`
}

// mergeBotShadowRunV2 is one of GitHub's merge-group runs of the day. Members are the entries of
// the first queue read that holds its merge group (head_sha), front first, read at
// members_read_at; both are null where no queue read holds it, and its membership is unknown.
// bot_group is the id of the bot's group recorded last at or before the run was created, null
// where the day holds none by then. cause is null where the run did not fail.
type mergeBotShadowRunV2 struct {
	mergeBotRunV2
	Members       []mergeBotShadowMemberV2 `json:"members"`
	MembersReadAt *time.Time               `json:"members_read_at"`
	BotGroup      *string                  `json:"bot_group"`
	Cause         *mergeBotShadowCauseV2   `json:"cause"`
}

// mergeBotShadowMemberV2 is one entry of a merge group: the pull request, the head the entry
// names, its place in the queue, and the outcome recorded for that head, null where none is.
type mergeBotShadowMemberV2 struct {
	Number   int                `json:"number"`
	Head     string             `json:"head"`
	Position int                `json:"position"`
	Outcome  *mergeBotOutcomeV2 `json:"outcome"`
}

// mergeBotShadowCauseV2 is the cause of a failed merge-group run, from the outcomes that name the
// run. known is false where none names it: the cause is not recorded. named are the pull requests
// whose own failure the cause names, each with its failed test; empty where it names none, a
// failure the group did not cause.
type mergeBotShadowCauseV2 struct {
	Known bool                    `json:"known"`
	Named []mergeBotShadowNamedV2 `json:"named" nullable:"false"`
}

// mergeBotShadowNamedV2 is one pull request a failed run's cause names, and its failed test.
type mergeBotShadowNamedV2 struct {
	Number int    `json:"number"`
	Test   string `json:"test"`
}

// mergeBotShadowFailureV2 is one reason the day fails as the bot's print-only day, which a
// comparison of the bot's groups with GitHub's runs cannot pass with: no group recorded, no
// merge-group run, no run whose members are known, a CI run the bot started, or a day not over.
type mergeBotShadowFailureV2 struct {
	Kind   string `json:"kind" enum:"no_group,no_run,memberships_unknown,bot_ran_ci,day_not_over"`
	Detail string `json:"detail"`
}

// mergeBotShadowAnswers are the shadow read's answers beside its success, each in writeError's
// plain body, which the document then declares (routeShape.Also): FEATURE_OFF's 404 on a Dispatch
// with no merge bot records, GITHUB_UNREADABLE's 502 and GITHUB_APP_UNCONFIGURED's 503.
var mergeBotShadowAnswers = []routeAnswer{
	{Status: http.StatusNotFound}, {Status: http.StatusBadGateway}, {Status: http.StatusServiceUnavailable},
}

// getMergeBotShadow answers GET /api/v2/merge-bot/shadow: the bot's print-only day of a
// repository beside GitHub's merge-group runs of it (mergeBotShadow), its groups answered to the
// projects the caller sees, resolved once from its credential (access.Resolve, as the search
// records' read resolves them). A Dispatch whose Deps hold no merge bot records is 404
// FEATURE_OFF, as a credential route on a Dispatch with no broker is; one with no GitHub App key
// 503 GITHUB_APP_UNCONFIGURED; and a GitHub read that fails, or a window GitHub lists short, 502
// GITHUB_UNREADABLE naming the read.
func (s *server) getMergeBotShadow(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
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
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := access.Resolve(r.Context(), pool, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	report, err := mergeBotShadow(r.Context(), s.deps.MergeBot, s.deps.GitHub, viewer, repo, day, s.clock().Now())
	var unread *mergeBotGitHubUnread
	switch {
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

// mergeBotGitHubUnread is a read of GitHub the report could not make, and what it read.
type mergeBotGitHubUnread struct {
	what string
	err  error
}

func (e *mergeBotGitHubUnread) Error() string { return "read " + e.what + ": " + e.err.Error() }
func (e *mergeBotGitHubUnread) Unwrap() error { return e.err }

// mergeBotShadow is repo's print-only day as viewer may read it: the groups the bot recorded on
// day (mergeBotGroupV2Of), the day's queue reads and outcomes, and GitHub's merge-group runs of
// mergeBotShadowWorkflow created on day up to now, oldest first, each with its members, its
// outcome and its cause. The runs are read from GitHub in windows that each list whole
// (delivery.ListWorkflowEventRuns); a run's members and its heads' outcomes are read from the
// day's records and those of the mergeBotShadowTail after it, and from the day before where a
// run's merge group was read only then. bot_runs are the CI runs the bot started: push runs of
// the workflow on a staging branch created on day. failures names each reason the day fails as a
// print-only day.
func mergeBotShadow(ctx context.Context, reads mergeBotShadowReads, github *githubapp.Client, viewer model.Viewer, repo string, day, now time.Time) (mergeBotShadowV2, error) {
	end := day.Add(24 * time.Hour)
	groups, err := reads.DayGroups(ctx, repo, day)
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's groups: %w", err)
	}
	queueReads, err := reads.DayQueueReads(ctx, repo, day)
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's queue reads: %w", err)
	}
	outcomes, err := reads.OutcomesBetween(ctx, repo, day, end.Add(mergeBotShadowTail))
	if err != nil {
		return mergeBotShadowV2{}, fmt.Errorf("read the merge bot's outcomes: %w", err)
	}

	// GitHub's created range includes both its ends, at a granularity of one second, so the day
	// is read to its last second, or to now on a day not over: a run created later is in no
	// window, so no page moves while the walk reads it.
	through := end.Add(-time.Second)
	if read := now.UTC().Truncate(time.Second); read.Before(through) {
		through = read
	}
	var groupRuns, pushRuns []delivery.FetchedRun
	if !through.Before(day) {
		owner, name, _ := strings.Cut(repo, "/")
		if groupRuns, err = delivery.ListWorkflowEventRuns(ctx, github, owner, name, mergeBotShadowWorkflow, "merge_group", day, through); err != nil {
			return mergeBotShadowV2{}, gitHubRunsUnread("merge_group", repo, err)
		}
		if pushRuns, err = delivery.ListWorkflowEventRuns(ctx, github, owner, name, mergeBotShadowWorkflow, "push", day, through); err != nil {
			return mergeBotShadowV2{}, gitHubRunsUnread("push", repo, err)
		}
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
	known := 0
	for _, fetched := range groupRuns {
		run := mergeBotShadowRunV2{mergeBotRunV2: mergeBotRunV2Of(fetched), BotGroup: botGroupAt(groups, fetched.CreatedAt)}
		if read, ok := members.first[fetched.HeadSHA]; ok {
			known++
			run.MembersReadAt = &read.at
			run.Members = make([]mergeBotShadowMemberV2, 0, len(read.entries))
			for _, entry := range read.entries {
				member := mergeBotShadowMemberV2{Number: entry.Number, Head: entry.Head, Position: entry.Position}
				if outcome, ok := ended[mergeBotHead{entry.Number, entry.Head}]; ok {
					member.Outcome = new(mergeBotOutcomeV2Of(outcome))
				}
				run.Members = append(run.Members, member)
			}
		}
		if mergeBotRunFailed(fetched.Conclusion) {
			run.Cause = runCause(outcomes, fetched.RunID)
		}
		report.Runs = append(report.Runs, run)
	}
	slices.SortFunc(pushRuns, oldestRunFirst)
	for _, fetched := range pushRuns {
		if fetched.HeadBranch != nil && strings.HasPrefix(*fetched.HeadBranch, mergeBotStagingBranches) {
			report.BotRuns = append(report.BotRuns, mergeBotRunV2Of(fetched))
		}
	}
	report.Failures = shadowFailures(repo, day, through, now, len(groups), len(report.Runs), known, report.BotRuns)
	return report, nil
}

// gitHubRunsUnread is the failed read of repo's merge-group or push runs of the workflow: GitHub's
// App key missing as it is (githubapp.ErrNoAppKey), every other failure as a read GitHub did not
// answer.
func gitHubRunsUnread(event, repo string, err error) error {
	if errors.Is(err, githubapp.ErrNoAppKey) {
		return err
	}
	return &mergeBotGitHubUnread{what: fmt.Sprintf("the %s %s runs of %s", mergeBotShadowWorkflow, event, repo), err: err}
}

// shadowFailures names each reason the day fails as a print-only day: a day the bot recorded no
// group on; a day GitHub holds no merge-group run of, which compares nothing; a day of runs none
// of whose members are known, which compares no group; any CI run the bot started; and a day not
// over when it was read, whose runs and records are part of it.
func shadowFailures(repo string, day, through, now time.Time, groups, runs, known int, botRuns []mergeBotRunV2) []mergeBotShadowFailureV2 {
	failures := []mergeBotShadowFailureV2{}
	date := day.Format(time.DateOnly)
	if groups == 0 {
		failures = append(failures, mergeBotShadowFailureV2{shadowNoGroup, fmt.Sprintf("the merge bot recorded no group of %s on %s", repo, date)})
	}
	switch {
	case runs == 0:
		failures = append(failures, mergeBotShadowFailureV2{shadowNoRun, fmt.Sprintf(
			"GitHub holds no merge-group run of %s created on %s, so no group of GitHub's is compared", repo, date)})
	case known == 0:
		failures = append(failures, mergeBotShadowFailureV2{shadowMembershipsUnknown, fmt.Sprintf(
			"no queue read holds the merge group of any of the %d merge-group runs of %s on %s, so no run's members are known", runs, repo, date)})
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
	return failures
}

// mergeBotHead is one pull-request head: an outcome's key.
type mergeBotHead struct {
	number int
	head   string
}

// mergeGroupRead is the entries a queue read found in one merge group, and when it read them.
type mergeGroupRead struct {
	at      time.Time
	entries []mergebot.QueueEntry
}

// mergeGroupReads is, for each merge group's head commit, the first queue read that holds it.
type mergeGroupReads struct {
	first map[string]mergeGroupRead
}

// mergeGroupMembers is the merge groups reads hold, each at the first read that holds it.
func mergeGroupMembers(reads []mergebot.QueueRead) mergeGroupReads {
	members := mergeGroupReads{first: map[string]mergeGroupRead{}}
	members.add(reads)
	return members
}

// add keeps each merge group reads hold at the earlier of its read there and the one kept. The
// entries GitHub builds no merge group for (GroupSHA empty) are no group's.
func (m mergeGroupReads) add(reads []mergebot.QueueRead) {
	for _, read := range reads {
		for _, group := range read.Groups {
			if group.GroupSHA == "" {
				continue
			}
			if kept, ok := m.first[group.GroupSHA]; !ok || read.ReadAt.Before(kept.at) {
				m.first[group.GroupSHA] = mergeGroupRead{at: read.ReadAt, entries: group.Entries}
			}
		}
	}
}

// holds reports whether a read holds the merge group whose head commit is sha.
func (m mergeGroupReads) holds(sha string) bool {
	_, ok := m.first[sha]
	return ok
}

// botGroupAt is the id of the last of groups, oldest first, recorded at or before at; nil where
// none is.
func botGroupAt(groups []mergebot.Group, at time.Time) *string {
	var id *string
	for _, group := range groups {
		if group.PassAt.After(at) {
			break
		}
		id = new(group.ID.String())
	}
	return id
}

// mergeBotRunFailed reports whether a run's conclusion is a failure: failure, timed_out or
// startup_failure. A run still going, cancelled, skipped or passed did not fail.
func mergeBotRunFailed(conclusion *string) bool {
	return conclusion != nil && slices.Contains([]string{"failure", "timed_out", "startup_failure"}, *conclusion)
}

// runCause is the cause of the failed run id, from the outcomes the run decided: known where one
// names it, and naming each pull request whose own failure it names, with its test.
func runCause(outcomes []mergebot.Outcome, id int64) *mergeBotShadowCauseV2 {
	cause := &mergeBotShadowCauseV2{Named: []mergeBotShadowNamedV2{}}
	for _, outcome := range outcomes {
		if outcome.Run != id {
			continue
		}
		cause.Known = true
		if outcome.Kind == mergebot.OutcomeLeftOwnFailure {
			cause.Named = append(cause.Named, mergeBotShadowNamedV2{Number: outcome.Number, Test: outcome.Test})
		}
	}
	return cause
}

// oldestRunFirst orders runs by creation, then by id.
func oldestRunFirst(a, b delivery.FetchedRun) int {
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return int(a.RunID - b.RunID)
}

// mergeBotRunV2Of is a fetched run as the report answers it.
func mergeBotRunV2Of(run delivery.FetchedRun) mergeBotRunV2 {
	branch := ""
	if run.HeadBranch != nil {
		branch = *run.HeadBranch
	}
	return mergeBotRunV2{
		ID: run.RunID, Attempt: run.RunAttempt, HeadSHA: run.HeadSHA, HeadBranch: branch,
		CreatedAt: run.CreatedAt.UTC(), Status: run.Status, Conclusion: run.Conclusion, URL: run.URL,
	}
}

// mergeBotQueueReadV2Of is one queue read as the report answers it.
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

// mergeBotOutcomeV2Of is one outcome as the report answers it: its group, group id, run and test
// null for none.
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
