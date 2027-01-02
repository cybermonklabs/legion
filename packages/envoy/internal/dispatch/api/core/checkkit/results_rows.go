package checkkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const CheckResultSelect = core.CheckResultColumnsBeforeObserved + `observed` + core.CheckResultColumnsAfterObserved

// LoadCheckResults are the results of a document's checks by check, those that the request may not see included
// (store.OwnerJudgesChecks). An answer leaves the hidden ones out.
func LoadCheckResults(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string) (map[string][]displaymodel.CheckResult, error) {
	return loadCheckResults(ctx, q, codec, artifactID, CheckResultSelect)
}

func loadCheckResults(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID, selected string) (results map[string][]displaymodel.CheckResult, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		results, err = readCheckResults(ctx, q, codec, artifactID, selected)
		return err
	})
	return results, err
}

// LoadResultsOfCheck are the results of one check, the newest first, those that the request may not see included
// (store.OwnerJudgesChecks).
func LoadResultsOfCheck(ctx context.Context, q store.Queryer, artifactID, blockID string) (results []displaymodel.CheckResult, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		results, err = collectCheckResults(ctx, q, artifactID, CheckResultSelect+`
		where check_artifact_id = $1::uuid and check_block_id = $2
		order by coalesce(check_results.recorded_at, check_results.created_at) desc, id desc`, blockID)
		return err
	})
	return results, err
}

func collectCheckResults(ctx context.Context, q store.Queryer, artifactID, query string, more ...any) ([]displaymodel.CheckResult, error) {
	rows, err := q.Query(ctx, query, append([]any{artifactID}, more...)...)
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (displaymodel.CheckResult, error) { return ScanCheckResult(row) })
	if err != nil {
		return nil, fmt.Errorf("read the results of document %s: %w", artifactID, err)
	}
	return results, nil
}

func readCheckResults(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID, selected string) (map[string][]displaymodel.CheckResult, error) {
	every, err := collectCheckResults(ctx, q, artifactID, selected+`
		where check_artifact_id = $1::uuid
		order by check_block_id, coalesce(check_results.recorded_at, check_results.created_at) desc, id desc
	`)
	if err != nil {
		return nil, err
	}
	results := map[string][]displaymodel.CheckResult{}
	for _, result := range every {
		results[result.CheckBlockID] = append(results[result.CheckBlockID], result)
	}
	if err := annotateCIAttesters(ctx, q, codec, results); err != nil {
		return nil, err
	}
	return results, nil
}

func loadObserved(ctx context.Context, q core.Queryer, checks []displaymodel.CheckBlock) error {
	recorded := map[string]*displaymodel.CheckResult{}
	for index := range checks {
		for i := range checks[index].Results {
			if result := &checks[index].Results[i]; !strings.HasPrefix(result.ID, core.CiResultIDPrefix) {
				recorded[result.ID] = result
			}
		}
	}
	if len(recorded) == 0 {
		return nil
	}
	if err := store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select id::text, observed from check_results where id = any($1::uuid[])`, slices.Collect(maps.Keys(recorded)))
		if err != nil {
			return err
		}
		var id, observed string
		_, err = pgx.ForEachRow(rows, []any{&id, &observed}, func() error {
			recorded[id].Observed = observed
			return nil
		})
		return err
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
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo, &result.CommitRepoID,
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

func equivalentFallbackVersions(ctx context.Context, q store.Queryer, codec doctext.Codec, check *displaymodel.CheckBlock, repo, sha string) ([]int32, error) {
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
		moved, err := words.checkWordsMoved(ctx, q, codec, check, &displaymodel.CheckResult{CheckVersion: stamp.version, CheckSHA256: stamp.digest})
		if err != nil {
			return nil, err
		}
		if !moved {
			matching = append(matching, int32(stamp.version))
		}
	}
	return matching, nil
}

func ReadCISupersession(ctx context.Context, q store.Queryer, codec doctext.Codec, check *displaymodel.CheckBlock, repo, sha string) (ciSupersession, error) {
	var state int16
	err := store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error {
		versions, err := equivalentFallbackVersions(ctx, q, codec, check, repo, sha)
		if err != nil {
			return err
		}
		err = q.QueryRow(ctx, `select coalesce((
		select ci_superseded from check_results where `+fallbackSupersessionScope+`
		order by ci_superseding_run_id desc, (ci_superseded = 2) desc, ci_superseded desc
		limit 1), 0)`,
			check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256, versions).Scan(&state)
		if err != nil {
			return fmt.Errorf("read the CI authority of check %s at %s in %s: %w", check.BlockID, sha, repo, err)
		}
		return nil
	})
	return ciSupersession(state), err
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

func (r *ciSupersessionReads) superseded(ctx context.Context, q core.Queryer, codec doctext.Codec, check *displaymodel.CheckBlock, repo, sha string) (bool, error) {
	if r == nil {
		state, err := ReadCISupersession(ctx, q, codec, check, strings.ToLower(repo), sha)
		return state != CiNeverSuperseded, err
	}
	if !r.loaded {
		r.loaded = true
		r.err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) error { return r.load(ctx, q, codec) })
	}
	return r.marked[ciSupersessionKey{check.ArtifactID, check.BlockID, strings.ToLower(repo), sha}], r.err
}

type ciSupersessionAsk struct {
	key   ciSupersessionKey
	check *displaymodel.CheckBlock
}

func (r *ciSupersessionReads) asked() []ciSupersessionAsk {
	var asks []ciSupersessionAsk
	seen := make(map[ciSupersessionKey]bool)
	for _, p := range r.proved {
		for _, head := range p.heads {
			if !HasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) {
				continue
			}
			key := ciSupersessionKey{p.check.ArtifactID, p.check.BlockID, strings.ToLower(head.Repo), head.HeadSHA}
			if !seen[key] {
				seen[key] = true
				asks = append(asks, ciSupersessionAsk{key: key, check: p.check})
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

func (r *ciSupersessionReads) load(ctx context.Context, q store.Queryer, codec doctext.Codec) error {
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
	r.marked = make(map[ciSupersessionKey]bool)
	type markedVersion struct {
		ask                 ciSupersessionAsk
		version             int
		digest              string
		historical, current fallbackCheckText
	}
	marked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held markedVersion, err error) {
		var index int
		err = row.Scan(&index, &held.version, &held.digest, &held.historical.recorded, &held.current.recorded,
			&held.historical.markdown, &held.historical.schema, &held.current.markdown, &held.current.schema)
		if err == nil {
			held.ask = asks[index-1]
		}
		return held, err
	})
	if err != nil {
		return fmt.Errorf("read the CI authority of this read's fallbacks: %w", err)
	}
	for _, held := range marked {
		ask := held.ask
		if held.version == ask.check.Version || held.digest == ask.check.SHA256 || slices.ContainsFunc(ask.check.Results, func(result displaymodel.CheckResult) bool {
			return result.CheckVersion == held.version && fallbackAt(&result, ask.key.repo, ask.key.sha) && sameFallbackWords(&result)
		}) {
			r.marked[ask.key] = true
			continue
		}
		before, err := held.historical.block(ctx, codec, ask.key, held.version, held.digest)
		if err != nil {
			return err
		}
		after, err := held.current.block(ctx, codec, ask.key, ask.check.Version, ask.check.SHA256)
		if err != nil {
			return err
		}
		equal, err := EqualCheckWords(ctx, codec, before, after)
		if err != nil {
			return docs.NoAnswer(ask.key.artifact, err)
		}
		if equal {
			r.marked[ask.key] = true
		}
	}
	return nil
}

type fallbackCheckText struct {
	recorded, markdown *string
	schema             int
}

func (t fallbackCheckText) block(ctx context.Context, codec doctext.Codec, of ciSupersessionKey, version int, digest string) (string, error) {
	if t.recorded != nil && *t.recorded != "" {
		return *t.recorded, nil
	}
	if t.markdown == nil || version <= 0 {
		return "", nil
	}
	document, err := documentkit.ReadVersionText(ctx, codec, of.artifact, versions.Stored{Number: version, Text: pmdoc.LineFeeds(*t.markdown), SchemaVersion: t.schema})
	if failed := doctext.Unanswered(ctx, err); failed != nil {
		return "", fmt.Errorf("read check %s in version %d of %s: %w", of.block, version, of.artifact, failed)
	}
	if err != nil {
		return "", nil
	}
	return spellingOf(spellingsOf(document), of.block, digest), nil
}

func markCISupersession(ctx context.Context, pool *store.Pool, codec doctext.Codec, check *displaymodel.CheckBlock, repo, sha string, run ciSupersedingRun) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin CI supersession for check %s: %w", check.BlockID, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	versions, err := equivalentFallbackVersions(ctx, tx, codec, check, repo, sha)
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
