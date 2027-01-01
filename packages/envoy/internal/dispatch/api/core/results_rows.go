package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const checkResultColumnsBeforeObserved = `select id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, `

const checkResultColumnsAfterObserved = `, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, check_results.created_at, event_seq, commit_repo,
	check_results.recorded_at, run_branch, check_subject, check_program,
	carried_from, ci_absent, ci_superseded, ci_superseding_run_id,
	check_results.request_id, check_results.attempt_id, check_results.ran,
	coalesce(earlier_result_id::text, ''), coalesce(reason, ''), recorded_by,
	coalesce(earlier_context, '{}'::jsonb), coalesce(later_context, '{}'::jsonb),
	coalesce(legacy_branches_attested, false),
	coalesce(check_result_supersessions.created_at, check_results.created_at)
	from check_results left join check_result_supersessions on later_result_id = id`

const CheckResultSelect = checkResultColumnsBeforeObserved + `observed` + checkResultColumnsAfterObserved

const checkResultSelectWithoutObserved = checkResultColumnsBeforeObserved + `''` + checkResultColumnsAfterObserved

func LoadCheckResults(ctx context.Context, q Queryer, artifactID string) (map[string][]displaymodel.CheckResult, error) {
	return loadCheckResults(ctx, q, artifactID, CheckResultSelect)
}

func loadCheckResults(ctx context.Context, q Queryer, artifactID, selected string) (map[string][]displaymodel.CheckResult, error) {
	rows, err := q.Query(ctx, selected+`
		where check_artifact_id = $1::uuid
		order by check_block_id, coalesce(check_results.recorded_at, check_results.created_at) desc, id desc
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	defer rows.Close()
	results := map[string][]displaymodel.CheckResult{}
	for rows.Next() {
		result, err := ScanCheckResult(rows)
		if err != nil {
			return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
		}
		results[result.CheckBlockID] = append(results[result.CheckBlockID], result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	if err := annotateCIAttesters(ctx, q, results); err != nil {
		return nil, err
	}
	return results, nil
}

func loadObserved(ctx context.Context, q Queryer, checks []displaymodel.CheckBlock) error {
	recorded := map[string]*displaymodel.CheckResult{}
	for index := range checks {
		for i := range checks[index].Results {
			if result := &checks[index].Results[i]; !strings.HasPrefix(result.ID, CiResultIDPrefix) {
				recorded[result.ID] = result
			}
		}
	}
	if len(recorded) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `select id::text, observed from check_results where id = any($1::uuid[])`, slices.Collect(maps.Keys(recorded)))
	if err != nil {
		return fmt.Errorf("read the observed texts of %d results: %w", len(recorded), err)
	}
	var id, observed string
	if _, err := pgx.ForEachRow(rows, []any{&id, &observed}, func() error {
		recorded[id].Observed = observed
		return nil
	}); err != nil {
		return fmt.Errorf("read the observed texts of %d results: %w", len(recorded), err)
	}
	return nil
}

func ScanCheckResult(row pgx.Row) (displaymodel.CheckResult, error) {
	var result displaymodel.CheckResult
	var supersession displaymodel.CheckResultSupersession
	var recordedAt *time.Time
	var actorJSON, supersessionActor []byte
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo,
		&recordedAt, &result.RunBranch, &result.CheckSubject, &result.CheckProgram,
		&result.CarriedFrom, &result.CIAbsent, &result.CISuperseded, &result.CISupersedingRunID,
		&result.RequestID, &result.AttemptID, &result.Ran,
		&supersession.Supersedes, &supersession.Reason, &supersessionActor,
		&supersession.EarlierContext, &supersession.LaterContext,
		&supersession.LegacyBranchesAttested, &supersession.CreatedAt,
	); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if recordedAt != nil {
		result.RecordedAt = *recordedAt
	}
	if result.RunBranch == "" {
		result.RunBranch = SwitchedRunBranch(result.Run)
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	if supersession.Supersedes != "" {
		if err := json.Unmarshal(supersessionActor, &supersession.Actor); err != nil {
			return displaymodel.CheckResult{}, fmt.Errorf("decode a supersession's actor: %w", err)
		}
		result.Supersession = &supersession
	}
	return result, nil
}

type ciSupersession int16

const (
	CiNeverSuperseded ciSupersession = iota
	ciSupersededOther
	ciSupersededFailure
	ciSupersededPass
)

type ciSupersedingRun struct {
	Id      int64 `json:"-" dispatch:"private"`
	outcome ciSupersession
}

const fallbackCommitScope = `check_artifact_id = $1::uuid and check_block_id = $2
	and commit_repo = $3 and commit_sha = $4 and ci_absent`

const fallbackSupersessionScope = fallbackCommitScope +
	` and (check_version = $5 or check_sha256 = $6 or check_version = any($7::integer[]))`

func equivalentFallbackVersions(ctx context.Context, q Queryer, check *displaymodel.CheckBlock, repo, sha string) ([]int32, error) {
	rows, err := q.Query(ctx, `select distinct check_version, check_sha256 from check_results where `+fallbackCommitScope+`
		and check_version <> $5 and check_sha256 <> $6`, check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256)
	if err != nil {
		return nil, fmt.Errorf("read fallback versions of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	stamps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkWordStamp, error) {
		var stamp checkWordStamp
		err := row.Scan(&stamp.version, &stamp.digest)
		return stamp, err
	})
	if err != nil {
		return nil, fmt.Errorf("read fallback versions of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	var words CheckWordsMemo
	matching := make([]int32, 0, len(stamps))
	for _, stamp := range stamps {
		moved, err := words.checkWordsMoved(ctx, q, check, &displaymodel.CheckResult{CheckVersion: stamp.version, CheckSHA256: stamp.digest})
		if err != nil {
			return nil, err
		}
		if !moved {
			matching = append(matching, int32(stamp.version))
		}
	}
	return matching, nil
}

func ReadCISupersession(ctx context.Context, q Queryer, check *displaymodel.CheckBlock, repo, sha string) (ciSupersession, error) {
	versions, err := equivalentFallbackVersions(ctx, q, check, repo, sha)
	if err != nil {
		return CiNeverSuperseded, err
	}
	var state int16
	err = q.QueryRow(ctx, `select coalesce((
		select ci_superseded from check_results where `+fallbackSupersessionScope+`
		order by ci_superseding_run_id desc, (ci_superseded = 2) desc, ci_superseded desc
		limit 1), 0)`,
		check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256, versions).Scan(&state)
	if err != nil {
		return CiNeverSuperseded, fmt.Errorf("read the CI authority of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	return ciSupersession(state), nil
}

type ciSupersessionKey struct {
	artifact, block, repo, sha string
}

type ciSupersessionReads struct {
	proved []provedCI
	loaded bool
	marked map[ciSupersessionKey]bool
	err    error
}

func (r *ciSupersessionReads) superseded(ctx context.Context, q Queryer, check *displaymodel.CheckBlock, repo, sha string) (bool, error) {
	if r == nil {
		state, err := ReadCISupersession(ctx, q, check, strings.ToLower(repo), sha)
		return state != CiNeverSuperseded, err
	}
	if !r.loaded {
		r.loaded = true
		r.err = r.load(ctx, q)
	}
	return r.marked[ciSupersessionKey{check.ArtifactID, check.BlockID, strings.ToLower(repo), sha}], r.err
}

type ciSupersessionAsk struct {
	key   ciSupersessionKey
	check *displaymodel.CheckBlock
}

// asked is each key a CI-absent result of a check of r at one of its heads is stored under: the
// head's commit repository, and the parent's whose CI record the check reads there where main
// stored it under the parent (CiAbsenceRepos).
func (r *ciSupersessionReads) asked() []ciSupersessionAsk {
	var asks []ciSupersessionAsk
	seen := make(map[ciSupersessionKey]bool)
	for _, p := range r.proved {
		for index, head := range p.heads {
			if !p.fallbackHeads[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] {
				continue
			}
			for _, record := range p.records[index] {
				for _, repo := range CiAbsenceRepos(head.CommitRepo(), record.CommitRepo()) {
					key := ciSupersessionKey{p.check.ArtifactID, p.check.BlockID, repo, head.HeadSHA}
					if !seen[key] {
						seen[key] = true
						asks = append(asks, ciSupersessionAsk{key: key, check: p.check})
					}
				}
			}
		}
	}
	return asks
}

var fallbackMarkedVersionsSQL = `
	with wanted as (
		select * from unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::integer[]) with ordinality
			as inputs(artifact, block, repo, sha, version, ordinality)
	), marked as (
		select distinct wanted.*, result.check_version, result.check_sha256
		from wanted join check_results result on result.check_artifact_id = wanted.artifact
			and result.check_block_id = wanted.block and result.commit_repo = wanted.repo and result.commit_sha = wanted.sha
		where result.ci_absent and result.ci_superseded <> 0
	)
	select marked.ordinality, marked.check_version, marked.check_sha256,
	       historical_text.text, current_text.text,
	       case when historical_version.id is not null and coalesce(historical_text.opening, '') = '' and not exists (
	           select 1 from document_indexed_versions indexed
	           where indexed.artifact_id = marked.artifact and indexed.version = marked.check_version
	       ) then ` + versions.TextOf("historical_version") + ` end,
	       coalesce(` + versions.SchemaVersionOf("historical_version") + `, 0),
	       case when current_version.id is not null and coalesce(current_text.opening, '') = '' and not exists (
	           select 1 from document_indexed_versions indexed
	           where indexed.artifact_id = marked.artifact and indexed.version = marked.version
	       ) then ` + versions.TextOf("current_version") + ` end,
	       coalesce(` + versions.SchemaVersionOf("current_version") + `, 0)
	from marked
	left join artifact_versions historical_version
		on historical_version.artifact_id = marked.artifact and historical_version.number = marked.check_version
	left join document_block_history historical_text
		on historical_version.id is not null and historical_text.artifact_id = marked.artifact
			and historical_text.block_id = marked.block and historical_text.version = marked.check_version
	left join artifact_versions current_version
		on current_version.artifact_id = marked.artifact and current_version.number = marked.version
	left join document_block_history current_text
		on current_version.id is not null and current_text.artifact_id = marked.artifact
			and current_text.block_id = marked.block and current_text.version = marked.version`

func (r *ciSupersessionReads) load(ctx context.Context, q Queryer) error {
	asks := r.asked()
	if len(asks) == 0 {
		return nil
	}
	artifacts := make([]string, len(asks))
	blocks := make([]string, len(asks))
	repos := make([]string, len(asks))
	commits := make([]string, len(asks))
	versions := make([]int32, len(asks))
	for index, ask := range asks {
		artifacts[index], blocks[index] = ask.key.artifact, ask.key.block
		repos[index], commits[index] = ask.key.repo, ask.key.sha
		versions[index] = int32(ask.check.Version)
	}
	rows, err := q.Query(ctx, fallbackMarkedVersionsSQL, artifacts, blocks, repos, commits, versions)
	if err != nil {
		return fmt.Errorf("read the CI authority of this read's fallbacks: %w", err)
	}
	defer rows.Close()
	r.marked = make(map[ciSupersessionKey]bool)
	for rows.Next() {
		var index, version int
		var digest string
		var historical, current fallbackCheckText
		if err := rows.Scan(&index, &version, &digest, &historical.recorded, &current.recorded,
			&historical.markdown, &historical.schema, &current.markdown, &current.schema); err != nil {
			return fmt.Errorf("read the CI authority of this read's fallbacks: %w", err)
		}
		ask := asks[index-1]
		if version == ask.check.Version || digest == ask.check.SHA256 || slices.ContainsFunc(ask.check.Results, func(result displaymodel.CheckResult) bool {
			return result.CheckVersion == version && FallbackAt(&result, ask.key.repo, ask.key.sha) && sameFallbackWords(&result)
		}) {
			r.marked[ask.key] = true
			continue
		}
		before := historical.block(ask.key.block, version, digest)
		after := current.block(ask.key.block, ask.check.Version, ask.check.SHA256)
		if before != "" && after != "" && EqualCheckWords(before, after) {
			r.marked[ask.key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the CI authority of this read's fallbacks: %w", err)
	}
	return nil
}

type fallbackCheckText struct {
	recorded, markdown *string
	schema             int
}

func (t fallbackCheckText) block(id string, version int, digest string) string {
	if t.recorded != nil && *t.recorded != "" {
		return *t.recorded
	}
	if t.markdown == nil || version <= 0 {
		return ""
	}
	tree, err := docs.ReadStoredVersion(versions.Stored{Number: version, Text: pmdoc.LineFeeds(*t.markdown), SchemaVersion: t.schema})
	if err != nil {
		return ""
	}
	text := checkTextsOfTree(tree)[id]
	if text != "" && refs.BlockTextSum(text) == digest {
		return text
	}
	return ""
}

func markCISupersession(ctx context.Context, pool *store.Pool, check *displaymodel.CheckBlock, repo, sha string, run ciSupersedingRun) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin CI supersession for check %s: %w", check.BlockID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	versions, err := equivalentFallbackVersions(ctx, tx, check, repo, sha)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `with marked as (
		update check_results set ci_superseded = $8, ci_superseding_run_id = $9 where `+fallbackSupersessionScope+`
			and ($9 > ci_superseding_run_id or ($9 = ci_superseding_run_id and
				(ci_superseded = 0 or (ci_superseded = 1 and $8 in (2, 3)) or (ci_superseded = 3 and $8 = 2))))
		returning check_issue_key
	)
	select check_states_owe(check_issue_key) from (select distinct check_issue_key from marked) issues`,
		check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256, versions, int16(run.outcome), run.Id)
	if err != nil {
		return fmt.Errorf("keep the CI authority of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
	}
	if err := docs.CheckTransactionSchema(ctx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
