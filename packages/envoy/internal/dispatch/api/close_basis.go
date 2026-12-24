package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

const (
	closeCheck       = "check"
	closeAfterMerge  = "after_merge"
	closeDeliverySet = "delivery_set"
	closeDelivery    = "delivery"
	closeRequest     = "request"

	causeNotMerged            = "not_merged"
	causeBaseNotProtected     = "base_not_protected"
	causeRepositoryUnreadable = "repository_unreadable"
	causeNoRepositoryChange   = "no_repository_change"

	deliversNoRepositoryChange = "no_repository_change"
)

type closeChecks struct {
	artifactID string
	approved   *int64
	checks     []displaymodel.CheckBlock
	inputs     string
	defaults   map[string]defaultBranchRead
}

type defaultBranchRead struct {
	branch   string
	readable bool
}

type engineCloseBasis struct {
	recordRevision      int64
	verificationVersion *int64
	unmet               []engineevent.EngineCloseCondition
}

func (b engineCloseBasis) holds() bool { return len(b.unmet) == 0 }

func (b *engineCloseBasis) miss(condition, ref string) {
	b.unmet = append(b.unmet, engineevent.EngineCloseCondition{Condition: condition, Ref: ref})
}

func (b *engineCloseBasis) missFor(condition, ref, cause string) {
	b.unmet = append(b.unmet, engineevent.EngineCloseCondition{Condition: condition, Ref: ref, Cause: &cause})
}

var errCloseInputsMoved = errors.New("the check results of the close moved while it was read")

func (s *server) closeChecks(ctx context.Context, key string) (closeChecks, error) {
	read, _, err := s.readIssueChecks(ctx, key, noCommitNamed, nil, nil, nil)
	if err != nil {
		return closeChecks{}, err
	}
	pool := s.deps.Store.Pool
	held := closeChecks{artifactID: read.VerificationArtifactID, checks: read.Checks}
	if held.approved, err = closeApproval(ctx, pool, held.artifactID); err != nil {
		return closeChecks{}, err
	}
	rows, err := pool.Query(ctx, `select distinct lower(pr->>'repo') from work_delivery_sets s
		cross join jsonb_array_elements(s.pull_requests) pr where s.issue_key = $1`, key)
	if err != nil {
		return closeChecks{}, err
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return closeChecks{}, err
	}
	held.defaults = make(map[string]defaultBranchRead, len(repos))
	for _, repo := range repos {
		branch, read := s.branches.DefaultBranchOf(ctx, s.deps.resultsGitHub(), repo, s.resultsNow())
		held.defaults[repo] = defaultBranchRead{branch: branch, readable: read == delivery.RepositoryReadable}
	}
	held.inputs, err = closeInputs(ctx, pool, key, held.artifactID)
	return held, err
}

func closeApproval(ctx context.Context, q queryer, artifactID string) (*int64, error) {
	if artifactID == "" {
		return nil, nil
	}
	version, err := approvedVerificationVersion(ctx, q, artifactID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		var applies bool
		var latest int
		if err := q.QueryRow(ctx, `select `+verificationApprovalApplies+`, coalesce((select max(number) from artifact_versions where artifact_id = a.id), 0)
			from artifacts a join issues i on i.key = a.issue_key join projects p on p.key = i.project_key
			where a.id = $1`, artifactID).Scan(&applies, &latest); err != nil {
			return nil, err
		}
		if applies || latest == 0 {
			return nil, nil
		}
		version = latest
	}
	standing := int64(version)
	return &standing, nil
}

func closeInputs(ctx context.Context, q store.Queryer, key, artifactID string) (string, error) {
	var inputs string
	err := q.QueryRow(ctx, `select concat_ws('/',
			(select count(*) from check_results where check_artifact_id::text = $2),
			(select count(*) from check_result_retractions x join check_results c on c.id = x.result_id where c.check_artifact_id::text = $2),
			(select count(*) from pull_request_heads where issue_key = $1 and state = 'merged'),
			(select coalesce(max(record_revision), 0) from work_delivery_sets where issue_key = $1))`, key, artifactID).Scan(&inputs)
	return inputs, err
}

func (s *server) engineCloseBasis(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, checks closeChecks) (engineCloseBasis, error) {
	moved, err := closeInputs(ctx, tx, issue.Key, checks.artifactID)
	if err != nil {
		return engineCloseBasis{}, err
	}
	approved, err := closeApproval(ctx, tx, checks.artifactID)
	if err != nil {
		return engineCloseBasis{}, err
	}
	if moved != checks.inputs || (approved == nil) != (checks.approved == nil) || approved != nil && *approved != *checks.approved {
		return engineCloseBasis{}, errCloseInputsMoved
	}
	basis := engineCloseBasis{verificationVersion: checks.approved, unmet: []engineevent.EngineCloseCondition{}}
	if basis.recordRevision, err = workrecord.RecordRevision(ctx, tx, issue.Key); err != nil {
		return basis, err
	}
	for _, check := range checks.checks {
		if check.PassStands.Answer == model.PassStandsYes {
			continue
		}
		condition := closeCheck
		if check.When == checkWhenAfterMerge {
			condition = closeAfterMerge
		}
		basis.miss(condition, check.BlockID)
	}
	var set engineevent.EngineWorkDeliverySet
	var invalidated bool
	err = tx.QueryRow(ctx, `select verification_version, delivers, pull_requests, invalidated_at_revision is not null
		from work_delivery_sets where issue_key = $1`, issue.Key).Scan(&set.VerificationVersion, &set.Delivers, &set.PullRequests, &invalidated)
	present := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return basis, err
	}
	if !present || invalidated || checks.approved == nil || set.VerificationVersion != *checks.approved {
		basis.miss(closeDeliverySet, issue.Key)
	}
	if present && set.Delivers == deliversNoRepositoryChange {
		basis.missFor(closeDelivery, issue.Key, causeNoRepositoryChange)
	}
	for _, pr := range set.PullRequests {
		if cause, err := deliveryCause(ctx, tx, pr, checks.defaults); err != nil {
			return basis, err
		} else if cause != "" {
			basis.missFor(closeDelivery, fmt.Sprintf("%s#%d", pr.Repo, pr.Number), cause)
		}
	}
	rows, err := tx.Query(ctx, `select a.action_id::text from work_actions a
		where a.issue_key = $1 and a.kind = 'session_request' and a.run_epoch = $2 and a.mode_epoch = $3
		  and not exists (`+creditedReportOf+`)
		order by a.action_id`, issue.Key, issue.RunEpoch, issue.ModeEpoch)
	if err != nil {
		return basis, err
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return basis, err
	}
	for _, request := range open {
		basis.miss(closeRequest, request)
	}
	return basis, nil
}

func deliveryCause(ctx context.Context, tx pgx.Tx, pr engineevent.EngineDeliveryPullRequest, defaults map[string]defaultBranchRead) (string, error) {
	var base string
	var listed bool
	err := tx.QueryRow(ctx, `select h.base_ref, exists (select 1 from repository_protected_bases b
			where b.repo = lower(h.repo) and b.base_ref = h.base_ref)
		from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'merged'`,
		pr.Repo, pr.Number).Scan(&base, &listed)
	switch read := defaults[strings.ToLower(pr.Repo)]; {
	case errors.Is(err, pgx.ErrNoRows):
		return causeNotMerged, nil
	case err != nil:
		return "", err
	case listed || read.readable && base == read.branch:
		return "", nil
	case read.readable:
		return causeBaseNotProtected, nil
	default:
		return causeRepositoryUnreadable, nil
	}
}

const creditedReportOf = `select 1 from handoffs h
		join work_obligations o on o.issue_key = h.issue_key and o.source_kind = 'handoff' and o.source_id = h.id::text
		where h.issue_key = a.issue_key and h.session_request_id = a.action_id`

func (s *server) persistCloseBasis(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, basis engineCloseBasis) ([]model.Event, error) {
	var revision int64
	err := tx.QueryRow(ctx, `
		insert into issue_close_basis as stored (issue_key, basis_revision, work_record_revision, verification_version, holds, unmet)
		values ($1, 1, $2, $3, $4, $5)
		on conflict (issue_key) do update set basis_revision = stored.basis_revision + 1,
			work_record_revision = excluded.work_record_revision, verification_version = excluded.verification_version,
			holds = excluded.holds, unmet = excluded.unmet
		where (stored.work_record_revision, stored.verification_version, stored.holds, stored.unmet)
			is distinct from (excluded.work_record_revision, excluded.verification_version, excluded.holds, excluded.unmet)
		returning basis_revision
	`, issue.Key, basis.recordRevision, basis.verificationVersion, basis.holds(), basis.unmet).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	event, err := workrecord.AppendEvent(ctx, tx, s.deps.Events, issue, workrecord.Actor, engineevent.EventIssueCloseBasis, engineevent.IssueCloseBasisPayload{
		RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch, Holds: basis.holds(), BasisRevision: revision,
		WorkRecordRevision: basis.recordRevision, VerificationVersion: basis.verificationVersion, Unmet: basis.unmet,
	})
	if err != nil {
		return nil, err
	}
	return []model.Event{event}, nil
}
