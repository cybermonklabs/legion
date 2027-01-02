package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func approvedVerificationVersion(ctx context.Context, q Queryer, artifactID string) (int, error) {
	version, _, err := ReadVerificationApproval(ctx, q, artifactID)
	return version, err
}

func ReadVerificationApproval(ctx context.Context, q Queryer, artifactID string) (version int, required bool, err error) {
	err = q.QueryRow(ctx, `
		select coalesce(approved.version, 0), `+inboxsql.VerificationApprovalApplies+`
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		left join lateral (`+inboxsql.VerificationApprovalSQL+`) approved on true
		where a.id = $1
	`, artifactID).Scan(&version, &required)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the Verification approval of %s: %w", artifactID, err)
	}
	return version, required, nil
}

const ApprovedCheckHistorySQL = `
	select ids.block_id, held.changed_version as version, held.text_sha256
	from unnest($3::text[]) as ids(block_id)
	cross join lateral (
		select version as changed_version, present, text_sha256 from document_block_history
		where artifact_id = $1 and block_id = ids.block_id and version <= $2
		order by version desc limit 1
	) held
	where held.present`

type UnreadableCheckVersion struct{ cause error }

func (e *UnreadableCheckVersion) Error() string { return e.cause.Error() }
func (e *UnreadableCheckVersion) Unwrap() error { return e.cause }

func storedCheckVersionTree(ctx context.Context, q versions.Querier, artifactID string, version int, onlyUnindexed bool) (*pmdoc.Node, bool, error) {
	var markdown *string
	stored := versions.Stored{Number: version}
	var indexed bool
	err := q.QueryRow(ctx, `
		select case when not $3 or not i.indexed then `+versions.TextOf("v")+` end,
		       coalesce(`+versions.SchemaVersionOf("v")+`, 0), i.indexed
		from artifact_versions v cross join lateral (select exists (
			select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number
		) as indexed) i
		where v.artifact_id = $1 and v.number = $2
	`, artifactID, version, onlyUnindexed).Scan(&markdown, &stored.SchemaVersion, &indexed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, &UnreadableCheckVersion{fmt.Errorf("Verification %s has no stored version %d", artifactID, version)}
	}
	if err != nil {
		return nil, false, fmt.Errorf("read Verification %s version %d: %w", artifactID, version, err)
	}
	if onlyUnindexed && indexed {
		return nil, true, nil
	}
	if markdown == nil {
		return nil, indexed, &UnreadableCheckVersion{fmt.Errorf("Verification %s version %d has no stored Markdown", artifactID, version)}
	}
	stored.Text = *markdown
	if !indexed {
		stored.Text = lineending.ToLF(stored.Text)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, indexed, &UnreadableCheckVersion{fmt.Errorf("read the check blocks of document %s: %w", artifactID, err)}
	}
	return tree, indexed, nil
}

func ApprovedCheckBlocks(ctx context.Context, q Queryer, artifactID string, version int, blockID string, trees *DisplayTreeReader) ([]displaymodel.CheckBlock, error) {
	tree, indexed, err := storedCheckVersionTree(ctx, q, artifactID, version, false)
	if err != nil {
		return nil, err
	}
	checks := checkBlocksOfTree(artifactID, tree, nil, trees)
	if blockID != "" {
		i := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == blockID })
		if i < 0 {
			return nil, nil
		}
		checks = checks[i : i+1]
	}
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	if !indexed {
		if err := stampChecksFromStoredVersion(tree, checks, version); err != nil {
			return nil, &UnreadableCheckVersion{fmt.Errorf("stamp the checks of Verification %s version %d: %w", artifactID, version, err)}
		}
	}
	ids := make([]string, len(checks))
	for i := range checks {
		ids[i] = checks[i].BlockID
	}
	rows, err := q.Query(ctx, ApprovedCheckHistorySQL, artifactID, version, ids)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of approved Verification %s version %d: %w", artifactID, version, err)
	}
	if err := completeCheckIndex(rows, checks, true); err != nil {
		return nil, fmt.Errorf("read the indexed checks of approved Verification %s version %d: %w", artifactID, version, err)
	}
	return checks, nil
}

func stampChecksFromStoredVersion(tree *pmdoc.Node, checks []displaymodel.CheckBlock, version int) error {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return err
	}
	byID := make(map[string]*displaymodel.CheckBlock, len(checks))
	for i := range checks {
		byID[checks[i].BlockID] = &checks[i]
	}
	for _, offset := range offsets {
		if check := byID[offset.ID]; offset.Type == "check" && check != nil {
			check.Version, check.SHA256 = version, refs.BlockTextSum(markdown[offset.From:offset.To])
			delete(byID, offset.ID)
			if len(byID) == 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("no rendered text for %d check blocks", len(byID))
}

func CheckBlocksOf(ctx context.Context, q Queryer, documents docs.API, artifact model.Artifact, trees *DisplayTreeReader) ([]displaymodel.CheckBlock, error) {
	checks, _, err := readVerificationChecks(ctx, q, documents, artifact, trees)
	return checks, err
}

func readVerificationChecks(ctx context.Context, q Queryer, documents docs.API, artifact model.Artifact, trees *DisplayTreeReader) ([]displaymodel.CheckBlock, int, error) {
	version, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, 0, err
	}
	var checks []displaymodel.CheckBlock
	if version == 0 {
		checks, err = LiveCheckBlocks(ctx, q, documents, artifact.ID, trees)
	} else {
		checks, err = ApprovedCheckBlocks(ctx, q, artifact.ID, version, "", trees)
	}
	if err != nil {
		return nil, 0, err
	}
	addressChecks(checks, artifact)
	return checks, version, nil
}

const ResultLatestStoredSQL = `coalesce((select max(number) from artifact_versions where artifact_id = a.id), 0)`

var standingVerificationVersionSQL = docs.StandingDesignVersionSQL("$1")

func readApprovedVerificationChecks(ctx context.Context, q Queryer, artifact model.Artifact, trees *DisplayTreeReader) ([]displaymodel.CheckBlock, int, int, error) {
	var approved, live int
	err := q.QueryRow(ctx, `
		select coalesce((`+standingVerificationVersionSQL+`), 0), `+ResultLatestStoredSQL+`
		from artifacts a where a.id = $1
	`, artifact.ID).Scan(&approved, &live)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("read the standing and live Verification versions of %s: %w", artifact.ID, err)
	}
	if approved == 0 {
		return nil, 0, live, nil
	}
	checks, err := ApprovedCheckBlocks(ctx, q, artifact.ID, approved, "", trees)
	if err != nil {
		return nil, 0, 0, err
	}
	addressChecks(checks, artifact)
	return checks, approved, live, nil
}

func LiveCheckBlocks(ctx context.Context, q Queryer, documents docs.API, artifactID string, trees *DisplayTreeReader) ([]displaymodel.CheckBlock, error) {
	markdown, texts, err := typedBlockMarkdown(ctx, documents, artifactID, "check", trees != nil)
	if err != nil {
		return nil, err
	}
	checks, err := checkBlocksOfRendering(artifactID, markdown, texts, trees)
	if err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	rows, err := q.Query(ctx, `
		select block_id, changed_version, text_sha256
		from document_blocks where artifact_id = $1 and type = 'check'
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	if err := completeCheckIndex(rows, checks, false); err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	return checks, nil
}

func completeCheckIndex(rows pgx.Rows, checks []displaymodel.CheckBlock, approved bool) error {
	byID := make(map[string]int, len(checks))
	for i := range checks {
		byID[checks[i].BlockID] = i
	}
	var id, digest string
	var version int
	_, err := pgx.ForEachRow(rows, []any{&id, &version, &digest}, func() error {
		if i, ok := byID[id]; ok && (checks[i].SHA256 == "" || checks[i].SHA256 == digest) {
			checks[i].Version, checks[i].SHA256 = version, digest
		}
		return nil
	})
	if err != nil {
		return err
	}
	if approved {
		for _, check := range checks {
			if check.Version == 0 {
				return fmt.Errorf("no indexed text for approved check %s", check.BlockID)
			}
		}
	}
	return nil
}
