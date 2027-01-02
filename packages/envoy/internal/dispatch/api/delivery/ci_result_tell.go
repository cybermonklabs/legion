package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// CIResultActor is the author of the messages that tell a session the CI verdict at the head of a
// pull request.
var CIResultActor = model.Actor{Kind: "system", ID: "dispatch-ci-result"}

// CIResultKeyPrefix begins the dedupe id of a CI-result message, which is also the record that
// Dispatch sent it: the id names the repository, the pull request, the head, the verdict and the
// session.
const CIResultKeyPrefix = "ci-result:"

const ciResultListMost = 20

// CIResultTeller sends the CI verdict at the head of an issue's pull request to each session that
// works on it: the live launch of each current task of the issue whose placement names the pull
// request, and a session that claims the issue, unless it is the Legion daemon or holds a role of
// the issue. It sends each session one message for each head and verdict: it reads, under the
// issue's owner lock, the messages it sent before.
type CIResultTeller struct{ s *core.Server }

var _ delivery.CIResultTeller = (*CIResultTeller)(nil)

func NewCIResultTeller(deps core.Deps) *CIResultTeller {
	return &CIResultTeller{s: &core.Server{Deps: deps}}
}

func (t *CIResultTeller) TellCIResult(ctx context.Context, result delivery.CIResult) error {
	if result.Issue != "" {
		return nil
	}
	s := t.s
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	ctx = s.Deps.WorkflowContext(ctx)
	var events []model.Event
	recipients := false
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "ci-result", Subject: result.Issue,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := delivery.LockPullRequestHeadWrites(ctx, tx, []report.ResultPullRequest{{Repository: result.Repo, Number: result.Number}}); err != nil {
				return err
			}
			return store.LockOwner(ctx, tx, store.IssueOwner(result.Issue))
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			events, recipients = nil, false
			notices, reached, err := ciResultNotices(ctx, tx, result)
			recipients = reached
			if err != nil || len(notices) == 0 {
				return err
			}
			events, err = legionkit.AppendTaskNoticeMessages(ctx, tx, s.Deps.Events, nil, CIResultActor, graphstore.LatestEvent, notices)
			return err
		},
	})
	if err != nil {
		return fmt.Errorf("tell the CI result of %s#%d at %s: %w", result.Repo, result.Number, result.Head, err)
	}
	s.Publish(ctx, events...)
	if !recipients {
		return delivery.ErrNoCIResultRecipient
	}
	return nil
}

func ciResultNotices(ctx context.Context, tx pgx.Tx, result delivery.CIResult) ([]legionkit.TaskNoticeMessage, bool, error) {
	var open bool
	if err := tx.QueryRow(ctx, `select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2
		and head_sha = $3 and state = 'open' and issue_key = $4)`, result.Repo, result.Number, result.Head, result.Issue).Scan(&open); err != nil {
		return nil, false, fmt.Errorf("read the head of %s#%d: %w", result.Repo, result.Number, err)
	}
	if !open {
		return nil, true, nil
	}
	sessions, err := ciResultSessions(ctx, tx, result)
	if err != nil || len(sessions) == 0 {
		return nil, false, err
	}
	keys := make([]string, len(sessions))
	for i, session := range sessions {
		keys[i] = fmt.Sprintf("%s%s#%d@%s:%s:%s", CIResultKeyPrefix, strings.ToLower(result.Repo), result.Number, result.Head, result.Verdict, session)
	}
	var sent []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct dedupe_id), '{}') from delivery_intents where dedupe_id = any($1)`, keys).Scan(&sent); err != nil {
		return nil, false, fmt.Errorf("read the CI-result messages sent before: %w", err)
	}
	body := CIResultBody(result)
	var notices []legionkit.TaskNoticeMessage
	for i, session := range sessions {
		if !slices.Contains(sent, keys[i]) {
			notices = append(notices, legionkit.TaskNoticeMessage{Session: session, Body: body, DedupeID: keys[i]})
		}
	}
	return notices, true, nil
}

func ciResultSessions(ctx context.Context, tx pgx.Tx, result delivery.CIResult) ([]string, error) {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, result.Issue)
	if err != nil {
		return nil, fmt.Errorf("read the tasks of %s: %w", result.Issue, err)
	}
	var sessions []string
	for _, slot := range workflow.Tasks {
		if slot.Attempt == "" || slot.Cancelled || slot.ClosedAt != nil {
			continue
		}
		attempt := workflow.Attempt(slot.Attempt)
		if attempt == nil {
			continue
		}
		launch := attempt.LatestLaunch()
		if launch == nil || launch.Session == "" || launch.Retired || launch.EndedAt != nil || !ciResultOnPull(workflow, attempt, launch, result) {
			continue
		}
		sessions = append(sessions, launch.Session)
	}
	var claimant string
	err = tx.QueryRow(ctx, `
		select coalesce((select i.claimed_by->>'id' from issues i
			where i.key = $1 and i.closed_at is null and i.claimed_by->>'kind' = 'session'
				and not exists (select from issue_role_session_holders h where h.issue_key = i.key and h.session = i.claimed_by->>'id')), '')`,
		result.Issue).Scan(&claimant)
	if err != nil {
		return nil, fmt.Errorf("read the session that claims %s: %w", result.Issue, err)
	}
	if claimant != "" && !strings.HasPrefix(claimant, cipheroauth.LegionDaemonSessionPrefix) {
		sessions = append(sessions, claimant)
	}
	slices.Sort(sessions)
	return slices.Compact(sessions), nil
}

func ciResultOnPull(workflow *workflowstore.TaskWorkflow, attempt *workflowstore.TaskAttempt, launch *workflowstore.AttemptLaunch, result delivery.CIResult) bool {
	repository, number := attempt.Definition.Repository, attempt.Definition.PullRequest
	if placement := launch.Placement; placement != nil && (placement.PullRequest != 0 || placement.Repository != "") {
		if workflow.StandaloneTestingBasis(attempt, placement) {
			return false
		}
		repository, number = placement.Repository, placement.PullRequest
	}
	if repository == "" && workflow.Repository != nil {
		repository = *workflow.Repository
	}
	return strings.EqualFold(repository, result.Repo) && (number == 0 || number == result.Number)
}

// CIResultBody is the text of the message that tells a session the CI verdict at the head of a pull
// request.
func CIResultBody(result delivery.CIResult) string {
	var b strings.Builder
	short := result.Head
	if len(short) > 7 {
		short = short[:7]
	}
	fmt.Fprintf(&b, "CI is %s for %s#%d at head %s (%s) of %s.", result.Verdict, result.Repo, result.Number, short, result.Head, result.Issue)
	if result.URL != "" {
		fmt.Fprintf(&b, " Pull request: %s", result.URL)
	}
	switch result.Verdict {
	case delivery.CIRed:
		b.WriteString("\n\nFailed required checks:")
		ciResultChecks(&b, result.Failed)
		if len(result.Running) != 0 {
			fmt.Fprintf(&b, "\n\nRequired checks that have not finished: %s.", ciResultNames(result.Running))
		}
	default:
		b.WriteString("\n\nAll required checks passed.")
	}
	if len(result.OtherFailed) != 0 {
		b.WriteString("\n\nFailed checks that are not required:")
		ciResultChecks(&b, result.OtherFailed)
	}
	if !result.Required {
		b.WriteString("\n\nDispatch has no branch rules for this pull request, so all checks count as required.")
	}
	b.WriteString("\n\nDispatch sends you at most one red and one green CI message for each head, and new ones when CI runs on a new head. ")
	if result.Verdict == delivery.CIRed {
		b.WriteString("Read the log of each failed check from its link. ")
	}
	b.WriteString("Do not poll CI for this head.")
	return b.String()
}

func ciResultChecks(b *strings.Builder, checks []delivery.CICheck) {
	for i, check := range checks {
		if i == ciResultListMost {
			fmt.Fprintf(b, "\n- and %d more", len(checks)-i)
			return
		}
		if check.URL == "" {
			fmt.Fprintf(b, "\n- %s (the CI record has no log link)", check.Name)
			continue
		}
		fmt.Fprintf(b, "\n- %s: %s", check.Name, check.URL)
	}
}

func ciResultNames(names []string) string {
	if len(names) > ciResultListMost {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:ciResultListMost], ", "), len(names)-ciResultListMost)
	}
	return strings.Join(names, ", ")
}
