package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// resolveCheck finds the check a result names among the Verification documents of the recording
// issue and of every issue above it. The value is a block id, or the canonical block reference
// (`dispatch://KEY/artifact/verification-md#b-<id>`) that names one document when a block id is
// not unique in that set: an id two documents share is 409 CHECK_AMBIGUOUS, and an id no
// Verification document of the set holds — or one that is not a `check` block — is 400
// UNKNOWN_CHECK.
//
// caller is the one project the request's credential names, empty for a credential that names
// none. Such a caller does not see a check of an issue of a private project that the credential
// does not name, so resolveCheck leaves out each such check before it counts the matches (seenBy):
// a private check alone is 400 UNKNOWN_CHECK, the answer of a check that does not exist, and a
// 409 CHECK_AMBIGUOUS names no issue that the caller does not see.
func (s *server) resolveCheck(ctx context.Context, q queryer, issueKey, caller, value string) (resolvedCheck, error) {
	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
	if err != nil {
		return resolvedCheck{}, err
	}
	scope := append([]string{issueKey}, ancestors...)

	blockID, artifactFilter := value, ""
	if ref, ok := text.CanonicalBlockRef(value); ok {
		// A block of a document carries its document's fields and no Item; a block of a comment
		// or a message names that item in Item and is no check.
		if ref.Item != "" || ref.IssueKey == "" || ref.ID == "" || ref.Block == "" {
			return resolvedCheck{}, unknownCheck(value)
		}
		blockID = ref.Block
		document, held, err := s.verificationDocument(ctx, q, ref.IssueKey, ref.ID)
		if err != nil {
			return resolvedCheck{}, err
		}
		if !held {
			return resolvedCheck{}, unknownCheck(value)
		}
		artifactFilter = document.ID
	}

	rows, err := q.Query(ctx, `
		select a.issue_key, a.slug, a.id::text, coalesce(d.changed_version, 0), coalesce(d.text_sha256, ''),
		       coalesce(approved.version, 0), i.project_key, p.visibility = 'private'
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		left join lateral (`+approvedCheckCandidateSQL+`) approved on true
		left join document_blocks d on d.artifact_id = a.id
		    and d.type = 'check' and d.block_id = $2
		where `+inboxsql.AliasedVerificationRole+`
		  and a.issue_key = any($1) and (approved.version is not null or d.block_id is not null)
		  and ($3 = '' or a.id::text = $3)
		order by a.issue_key
	`, scope, blockID, artifactFilter)
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	// matchedCheck is one check the value matches, with its document's slug, which its reference
	// names, and its issue's project and whether that project is private.
	type matchedCheck struct {
		check         resolvedCheck
		slug, project string
		private       bool
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedCheck, error) {
		match := matchedCheck{check: resolvedCheck{checkBlockRef: checkBlockRef{BlockID: blockID}}}
		err := row.Scan(&match.check.IssueKey, &match.slug, &match.check.ArtifactID, &match.check.Version, &match.check.SHA256,
			&match.check.approvalCandidate, &match.project, &match.private)
		return match, err
	})
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	found = seenBy(ctx, caller, found, func(match matchedCheck) (string, bool) { return match.project, match.private })
	if viewer, held := viewerFrom(ctx); held && !viewerSeesEveryRow(viewer) {
		found = slices.DeleteFunc(found, func(match matchedCheck) bool { return !slices.Contains(viewer.Sees, match.project) })
	}
	matches := found[:0]
	for _, match := range found {
		if version := match.check.approvalCandidate; version != 0 {
			approved, held, err := approvedCheckResolution(ctx, q, match.check.checkBlockRef, version)
			if err != nil {
				// An unreadable snapshot is not evidence of a second match. Do not
				// let it stop a write naming a check in a different document.
				var unreadable *unreadableCheckVersion
				if artifactFilter == "" && match.check.Version == 0 && errors.As(err, &unreadable) {
					continue
				}
				return resolvedCheck{}, err
			}
			if held {
				match.check.checkResolution = approved
			}
		}
		if match.check.Version == 0 {
			continue
		}
		matches = append(matches, match)
	}
	found = matches
	if len(found) == 0 {
		return resolvedCheck{}, unknownCheck(value)
	}
	if len(found) > 1 {
		issues := make([]string, len(found))
		var references []string
		for index, match := range found {
			issues[index] = match.check.IssueKey
			if reference, ok := text.FormatBlockRef(text.Ref{
				Kind: "block", IssueKey: match.check.IssueKey, ID: match.slug, Block: blockID,
			}); ok {
				references = append(references, reference)
			}
		}
		return resolvedCheck{}, errorf(apicode.CheckAmbiguous,
			"check %s is a check of the Verification document of %s: name one with its reference, %s",
			blockID, strings.Join(issues, " and "), strings.Join(references, " or "))
	}
	check := found[0].check
	if check.approvedDocumentVersion == 0 {
		if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
			return resolvedCheck{}, err
		}
	}
	return check, nil
}

func approvedCheckResolution(ctx context.Context, q queryer, ref checkBlockRef, version int) (checkResolution, bool, error) {
	checks, err := approvedCheckBlocks(ctx, q, ref.ArtifactID, version, ref.BlockID, nil)
	if err != nil || len(checks) == 0 {
		return checkResolution{}, false, err
	}
	check := checks[0]
	return checkResolution{
		indexedCheck: indexedCheck{Version: check.Version, SHA256: check.SHA256,
			approvalCandidate: version, approvedDocumentVersion: version},
		Attributes: docs.CheckAttributesOfBlock(check),
	}, true, nil
}

// Every nonempty stored list gates a step, including the legacy list [decisions].
const projectRequiresDesignApproval = `cardinality(p.gated_steps) > 0`

// Only the newest person's verdict can approve a version. A later request for changes
// removes that version from consideration, not the approvals of earlier versions.
const latestVerificationApprovalSQL = `
	select version
	from (
		select distinct on (version) version, state
		from artifact_reviews
		where artifact_id = a.id and ` + projectRequiresDesignApproval + `
		  and kind = '` + docs.ReviewKindPerson + `' and actor->>'kind' = 'user' and actor->>'id' <> ''
		  and state in ('approved', 'changes_requested')
		order by version, ` + docs.ReviewOrder + `
	) latest
	where state = 'approved'
	order by version desc
	limit 1`

// An indexed version can rule out a block without reading its Markdown. An
// unindexed version still needs a read: its block history can be incomplete.
const approvedCheckCandidateSQL = `
	select approved.version from (` + latestVerificationApprovalSQL + `) approved
	where not exists (
		select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = approved.version
	) or coalesce((
		select t.text is not null from document_block_texts t
		where t.artifact_id = a.id and t.block_id = $2 and t.version <= approved.version
		order by t.version desc limit 1
	), false)`

func approvedVerificationVersion(ctx context.Context, q queryer, artifactID string) (int, error) {
	var version int
	err := q.QueryRow(ctx, `
		select approved.version
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		cross join lateral (`+latestVerificationApprovalSQL+`) approved
		where a.id = $1
	`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the approved Verification version of %s: %w", artifactID, err)
	}
	return version, nil
}

const approvedCheckHistorySQL = `
	select ids.block_id, held.changed_version as version, encode(sha256(convert_to(held.text, 'UTF8')), 'hex')
	from unnest($3::text[]) as ids(block_id)
	cross join lateral (
		select version as changed_version, text from document_block_texts
		where artifact_id = $1 and block_id = ids.block_id and version <= $2
		order by version desc limit 1
	) held
	where held.text is not null`

const approvedCheckIndexSQL = approvedCheckHistorySQL + `
	  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = $2)`

// unreadableCheckVersion distinguishes an unusable snapshot from a database read failure.
// It preserves the document reader's error, such as DOC_NEWER_CONTENT.
type unreadableCheckVersion struct{ cause error }

func (e *unreadableCheckVersion) Error() string { return e.cause.Error() }
func (e *unreadableCheckVersion) Unwrap() error { return e.cause }

// storedCheckVersionTree reads an exact snapshot, never the live document. When
// onlyUnindexed is set, an indexed version with missing history is not a fallback candidate.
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
		return nil, false, &unreadableCheckVersion{fmt.Errorf("Verification %s has no stored version %d", artifactID, version)}
	}
	if err != nil {
		return nil, false, fmt.Errorf("read Verification %s version %d: %w", artifactID, version, err)
	}
	if onlyUnindexed && indexed {
		return nil, true, nil
	}
	if markdown == nil {
		return nil, indexed, &unreadableCheckVersion{fmt.Errorf("Verification %s version %d has no stored Markdown", artifactID, version)}
	}
	stored.Text = *markdown
	if !indexed {
		stored.Text = pmdoc.LineFeeds(stored.Text)
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, indexed, &unreadableCheckVersion{fmt.Errorf("read the check blocks of document %s: %w", artifactID, err)}
	}
	return tree, indexed, nil
}

func approvedCheckBlocks(ctx context.Context, q queryer, artifactID string, version int, blockID string, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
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
		// Reconciliation can index a newer draft without indexing this approved version.
		if err := stampChecksFromStoredVersion(tree, checks, version); err != nil {
			return nil, &unreadableCheckVersion{fmt.Errorf("stamp the checks of Verification %s version %d: %w", artifactID, version, err)}
		}
		// A later pass may have dated a text back to an older version; use that
		// version only when the text agrees with the approved snapshot.
	}
	ids := make([]string, len(checks))
	for i := range checks {
		ids[i] = checks[i].BlockID
	}
	rows, err := q.Query(ctx, approvedCheckHistorySQL, artifactID, version, ids)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of approved Verification %s version %d: %w", artifactID, version, err)
	}
	if err := completeCheckIndex(rows, checks, true); err != nil {
		return nil, fmt.Errorf("read the indexed checks of approved Verification %s version %d: %w", artifactID, version, err)
	}
	return checks, nil
}

// stampChecksFromStoredVersion uses the same rendered block ranges as the index.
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

func checkBlocksOf(ctx context.Context, q queryer, documents docs.API, artifact model.Artifact, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	version, err := approvedVerificationVersion(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	var checks []displaymodel.CheckBlock
	if version == 0 {
		checks, err = liveCheckBlocks(ctx, q, documents, artifact.ID, trees)
	} else {
		checks, err = approvedCheckBlocks(ctx, q, artifact.ID, version, "", trees)
	}
	if err != nil {
		return nil, err
	}
	addressChecks(checks, artifact)
	return checks, nil
}

func liveCheckBlocks(ctx context.Context, q queryer, documents docs.API, artifactID string, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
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
