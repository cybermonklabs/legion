package checkkit

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func approvedVerificationVersion(ctx context.Context, q core.Queryer, artifactID string) (int, error) {
	version, _, err := ReadVerificationApproval(ctx, q, artifactID)
	return version, err
}

func ReadVerificationApproval(ctx context.Context, q core.Queryer, artifactID string) (version int, required bool, err error) {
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

func ApprovedCheckBlocks(ctx context.Context, q core.Queryer, artifactID string, version int, blockID string, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	tree, indexed, err := storedCheckVersionTree(ctx, q, artifactID, version, false)
	if err != nil {
		return nil, err
	}
	checks := documentkit.CheckBlocksOfTree(artifactID, tree, nil, trees)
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
	return stampChecks(markdown, offsets, checks, version)
}

func stampChecks(markdown string, offsets []pmdoc.BlockOffset, checks []displaymodel.CheckBlock, version int) error {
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

type IssueStateVerification struct {
	Artifact string `json:"-" dispatch:"private"`
	Markdown string `json:"-" dispatch:"private"`
	Version  int    `json:"-" dispatch:"private"`
	Approved int    `json:"-" dispatch:"private"`

	Unchanged bool `json:"-" dispatch:"private"`
}

func preparedCheckBlocks(
	ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact,
	trees *texttrees.Reader, projection *IssueStateVerification,
) ([]displaymodel.CheckBlock, error) {
	if projection == nil || projection.Artifact != artifact.ID {
		return CheckBlocksOf(ctx, q, documents, artifact, trees)
	}
	approved, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if projection.Approved != 0 {
		approved = projection.Approved
	}
	if approved != 0 && approved != projection.Version {
		checks, err := ApprovedCheckBlocks(ctx, q, artifact.ID, approved, "", trees)
		if err == nil {
			AddressChecks(checks, artifact)
		}
		return checks, err
	}
	checks, err := ProjectedCheckBlocks(ctx, q, projection, trees)
	if err == nil {
		AddressChecks(checks, artifact)
	}
	return checks, err
}

func (projection *IssueStateVerification) isIndexedVersion(ctx context.Context, q core.Queryer) (bool, error) {
	var latest int
	var indexed bool
	if err := q.QueryRow(ctx, `
		select v.number, exists (
			select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number
		)
		from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1
	`, projection.Artifact).Scan(&latest, &indexed); err != nil {
		return false, fmt.Errorf("read whether the latest version of %s is indexed: %w", projection.Artifact, err)
	}
	return indexed && (projection.Unchanged || projection.Version == latest), nil
}

func ProjectedCheckBlocks(ctx context.Context, q core.Queryer, projection *IssueStateVerification, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	tree, err := documentkit.ParseTypedBlocks(projection.Artifact, "check", projection.Markdown)
	if err != nil {
		return nil, err
	}
	checks := documentkit.CheckBlocksOfTree(projection.Artifact, tree, nil, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	indexed, err := projection.isIndexedVersion(ctx, q)
	if err != nil {
		return nil, err
	}
	if indexed && projection.Version == 0 {
		return checks, completeLiveCheckIndex(ctx, q, projection.Artifact, checks)
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil, err
	}
	switch {
	case projection.Version == 0:
		return checks, keepIndexedWords(ctx, q, projection.Artifact, markdown, offsets, checks)
	case indexed:
		return checks, stampIndexedVersion(ctx, q, projection.Artifact, markdown, offsets, checks)
	default:
		return checks, stampPreparedVersion(ctx, q, projection, markdown, offsets, checks)
	}
}

func stampIndexedVersion(
	ctx context.Context, q core.Queryer, artifactID, markdown string, offsets []pmdoc.BlockOffset, checks []displaymodel.CheckBlock,
) error {
	if err := completeLiveCheckIndex(ctx, q, artifactID, checks); err != nil {
		return err
	}
	texts := checkTexts(markdown, offsets)
	for i := range checks {
		if checks[i].Version != 0 {
			checks[i].SHA256 = refs.BlockTextSum(texts[checks[i].BlockID])
		}
	}
	return nil
}

func stampPreparedVersion(
	ctx context.Context, q core.Queryer, projection *IssueStateVerification,
	markdown string, offsets []pmdoc.BlockOffset, checks []displaymodel.CheckBlock,
) error {
	if err := stampChecks(markdown, offsets, checks, projection.Version); err != nil {
		return err
	}
	if err := completeLiveCheckIndex(ctx, q, projection.Artifact, checks); err != nil {
		return err
	}
	var written []string
	for _, check := range checks {
		if check.Version == projection.Version {
			written = append(written, check.BlockID)
		}
	}
	if len(written) == 0 {
		return nil
	}
	kept, err := refs.KeptVersions(ctx, q, projection.Artifact, markdown, offsets, written)
	if err != nil {
		return err
	}
	for i := range checks {
		if version, held := kept[checks[i].BlockID]; held && checks[i].Version == projection.Version {
			checks[i].Version = version
		}
	}
	return nil
}

func keepIndexedWords(
	ctx context.Context, q core.Queryer, artifactID, markdown string, offsets []pmdoc.BlockOffset, checks []displaymodel.CheckBlock,
) error {
	if err := completeLiveCheckIndex(ctx, q, artifactID, checks); err != nil {
		return err
	}
	texts := checkTexts(markdown, offsets)
	var differing []string
	for _, check := range checks {
		if check.Version != 0 && check.SHA256 != refs.BlockTextSum(texts[check.BlockID]) {
			differing = append(differing, check.BlockID)
		}
	}
	if len(differing) == 0 {
		return nil
	}
	kept, err := refs.KeptVersions(ctx, q, artifactID, markdown, offsets, differing)
	if err != nil {
		return err
	}
	var words CheckWordsMemo
	for i := range checks {
		check := &checks[i]
		if !slices.Contains(differing, check.BlockID) || kept[check.BlockID] == check.Version {
			continue
		}
		indexed, err := words.recordedCheckText(ctx, q, artifactID, check.BlockID, check.Version, check.SHA256)
		if err != nil {
			return err
		}
		if !EqualCheckWords(indexed, texts[check.BlockID]) {
			check.Version, check.SHA256 = 0, ""
		}
	}
	return nil
}

func SeedPreparedCheckWords(reader *ComparisonReader, projection *IssueStateVerification, checks []displaymodel.CheckBlock) error {
	if projection == nil || projection.Version == 0 {
		return nil
	}
	tree, err := documentkit.ParseTypedBlocks(projection.Artifact, "check", projection.Markdown)
	if err != nil {
		return err
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return err
	}
	texts := checkTexts(markdown, offsets)
	if reader.words.checks == nil {
		reader.words.checks = make(map[checkWordsKey]checkWordsHistory)
	}
	for _, check := range checks {
		text := texts[check.BlockID]
		if check.Version == 0 || check.SHA256 != refs.BlockTextSum(text) {
			continue
		}
		reader.words.checks[checkWordsKey{check.ArtifactID, check.BlockID, check.Version}] = checkWordsHistory{
			current: []string{text},
		}
	}
	return nil
}

func CheckBlocksOf(ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	return readVerificationChecks(ctx, q, documents, artifact, trees, false)
}

// RequiredCheckBlocksOf reads the checks that verified close requires: those of the Verification's
// approved version, or of its live text while it needs no approval. A draft that waits for
// approval gives none.
func RequiredCheckBlocksOf(ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact) ([]displaymodel.CheckBlock, error) {
	return readVerificationChecks(ctx, q, documents, artifact, nil, true)
}

func readVerificationChecks(ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact, trees *texttrees.Reader, requireApproval bool) ([]displaymodel.CheckBlock, error) {
	version, required, err := ReadVerificationApproval(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if requireApproval && required && version == 0 {
		return nil, nil
	}
	return CheckBlocksAt(ctx, q, documents, artifact, version, trees)
}

// CheckBlocksAt reads the checks of a Verification document's approved version, or of its live text
// where approved is 0.
func CheckBlocksAt(ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact, approved int, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	var checks []displaymodel.CheckBlock
	var err error
	if approved == 0 {
		checks, err = LiveCheckBlocks(ctx, q, documents, artifact.ID, trees)
	} else {
		checks, err = ApprovedCheckBlocks(ctx, q, artifact.ID, approved, "", trees)
	}
	if err != nil {
		return nil, err
	}
	AddressChecks(checks, artifact)
	return checks, nil
}

func LiveCheckBlocks(ctx context.Context, q core.Queryer, documents docs.API, artifactID string, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	markdown, texts, err := documentkit.TypedBlockMarkdown(ctx, documents, artifactID, "check", trees != nil)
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
	return checks, completeLiveCheckIndex(ctx, q, artifactID, checks)
}

func completeLiveCheckIndex(ctx context.Context, q core.Queryer, artifactID string, checks []displaymodel.CheckBlock) error {
	rows, err := q.Query(ctx, `
		select block_id, changed_version, text_sha256
		from document_blocks where artifact_id = $1 and type = 'check'
	`, artifactID)
	if err == nil {
		err = completeCheckIndex(rows, checks, false)
	}
	if err != nil {
		return fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	return nil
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
