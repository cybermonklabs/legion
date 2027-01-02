package checkkit

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

func storedCheckVersionTree(ctx context.Context, q versions.Querier, artifactID string, version int, onlyUnindexed bool) (*pmdoc.Node, bool, error) {
	var markdown *string
	stored := versions.Stored{Number: version}
	unreadable := func(cause error) error {
		return &refs.UnreadableVersionError{ArtifactID: artifactID, Version: version, Cause: cause}
	}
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
		return nil, false, unreadable(errors.New("Dispatch stores no such version"))
	}
	if err != nil {
		return nil, false, fmt.Errorf("read Verification %s version %d: %w", artifactID, version, err)
	}
	if onlyUnindexed && indexed {
		return nil, true, nil
	}
	if markdown == nil {
		return nil, indexed, unreadable(errors.New("it has no stored Markdown"))
	}
	stored.Text = *markdown
	if !indexed {
		stored.Text = lineending.ToLF(stored.Text)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, indexed, unreadable(err)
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
			return nil, &refs.UnreadableVersionError{ArtifactID: artifactID, Version: version, Cause: fmt.Errorf("stamp its checks: %w", err)}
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

// preparedCheckBlocks reads the checks a results read answers, with the approved version it read
// them from: 0 where it read the live text.
func preparedCheckBlocks(
	ctx context.Context, q core.Queryer, documents docs.API, artifact model.Artifact,
	trees *texttrees.Reader, projection *IssueStateVerification,
) ([]displaymodel.CheckBlock, int, error) {
	approved, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, 0, err
	}
	if projection == nil || projection.Artifact != artifact.ID {
		checks, err := CheckBlocksAt(ctx, q, documents, artifact, approved, trees)
		return checks, approved, err
	}
	if projection.Approved != 0 {
		approved = projection.Approved
	}
	if approved != 0 && approved != projection.Version {
		checks, err := ApprovedCheckBlocks(ctx, q, artifact.ID, approved, "", trees)
		if err == nil {
			AddressChecks(checks, artifact)
		}
		return checks, approved, err
	}
	checks, err := ProjectedCheckBlocks(ctx, q, projection, trees)
	if err == nil {
		AddressChecks(checks, artifact)
	}
	return checks, approved, err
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
	version, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	return CheckBlocksAt(ctx, q, documents, artifact, version, trees)
}

const ResultLatestStoredSQL = `coalesce((select max(number) from artifact_versions where artifact_id = a.id), 0)`

var standingVerificationVersionSQL = docs.StandingDesignVersionSQL("$1")

// readApprovedVerificationChecks reads the checks of the standing approved version of a
// Verification document, even where its project has no design gates, with that version and the
// document's newest stored version. With no approved version it reads no checks.
func readApprovedVerificationChecks(ctx context.Context, q core.Queryer, artifact model.Artifact, trees *texttrees.Reader) ([]displaymodel.CheckBlock, int, int, error) {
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
	AddressChecks(checks, artifact)
	return checks, approved, live, nil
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
	tree, err := documentkit.ParseTypedBlocks(artifactID, "check", markdown)
	if err != nil {
		return nil, err
	}
	checks := documentkit.CheckBlocksOfTree(artifactID, tree, texts, trees)
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	rows, err := q.Query(ctx, newestIndexedChecksSQL, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	version, indexed := 0, true
	var held []indexedCheck
	var check indexedCheck
	if _, err := pgx.ForEachRow(rows, []any{&version, &indexed, &check.blockID, &check.version, &check.sha256}, func() error {
		held = append(held, check)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	if indexed {
		completeChecks(held, checks)
		return checks, nil
	}
	// The rows can still be of the words before the newest version, and a result recorded for those
	// words must not count for these.
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil, err
	}
	newest := &IssueStateVerification{Artifact: artifactID, Version: version}
	if err := stampPreparedVersion(ctx, q, newest, rendered, offsets, checks); err != nil {
		return nil, err
	}
	// The index can hold unchanged words in another build's spelling, and a close reads that stamp.
	for i, check := range checks {
		if at := slices.IndexFunc(held, func(row indexedCheck) bool {
			return row.blockID == check.BlockID && row.version == check.Version
		}); at >= 0 {
			checks[i].SHA256 = held[at].sha256
		}
	}
	return checks, nil
}

func completeLiveCheckIndex(ctx context.Context, q core.Queryer, artifactID string, checks []displaymodel.CheckBlock) error {
	rows, err := q.Query(ctx, indexedChecksSQL, artifactID)
	if err == nil {
		err = completeCheckIndex(rows, checks, false)
	}
	if err != nil {
		return fmt.Errorf("read the indexed checks of %s: %w", artifactID, err)
	}
	return nil
}

const indexedChecksSQL = `
	select block_id, changed_version, text_sha256
	from document_blocks where artifact_id = $1 and type = 'check'`

// newestIndexedChecksSQL answers one row with an empty block id where the index holds no check.
var newestIndexedChecksSQL = `
	select newest.number, newest.indexed,
	       coalesce(block.block_id, ''), coalesce(block.changed_version, 0), coalesce(block.text_sha256, '')
	from (
		select v.artifact_id, v.number, exists (
			select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number
		) as indexed
		from artifact_versions v
		where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	) newest
	left join document_blocks block on block.artifact_id = newest.artifact_id and block.type = 'check'`

type indexedCheck struct {
	blockID string
	version int
	sha256  string
}

func completeChecks(held []indexedCheck, checks []displaymodel.CheckBlock) {
	byID := make(map[string]indexedCheck, len(held))
	for _, row := range held {
		byID[row.blockID] = row
	}
	for i := range checks {
		if row, ok := byID[checks[i].BlockID]; ok && (checks[i].SHA256 == "" || checks[i].SHA256 == row.sha256) {
			checks[i].Version, checks[i].SHA256 = row.version, row.sha256
		}
	}
}

func completeCheckIndex(rows pgx.Rows, checks []displaymodel.CheckBlock, approved bool) error {
	var held []indexedCheck
	var check indexedCheck
	if _, err := pgx.ForEachRow(rows, []any{&check.blockID, &check.version, &check.sha256}, func() error {
		held = append(held, check)
		return nil
	}); err != nil {
		return err
	}
	completeChecks(held, checks)
	if approved {
		for _, check := range checks {
			if check.Version == 0 {
				return fmt.Errorf("no indexed text for approved check %s", check.BlockID)
			}
		}
	}
	return nil
}
