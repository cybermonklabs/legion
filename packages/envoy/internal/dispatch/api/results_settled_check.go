package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// results_settled_check.go reads the checks of Verification documents with what the block index
// (document_blocks) holds of each: the one check a result names (resolveCheck), and every check of
// one document with the version its words last changed in and their digest (checkBlocksOf).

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
//
// The check's attributes are read out of the live document once the block index names one check
// (checkBlockAttributes); resolveCheckRows is the rest, which a capability check reads on its
// transaction.
func (s *server) resolveCheck(ctx context.Context, q queryer, issueKey, caller, value string) (resolvedCheck, error) {
	check, err := s.resolveCheckRows(ctx, q, issueKey, caller, value)
	if err != nil {
		return resolvedCheck{}, err
	}
	if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
		return resolvedCheck{}, err
	}
	return check, nil
}

// resolveCheckRows is resolveCheck's reading of the block index and the documents' rows: the one
// check value names for caller, with no attributes, or its refusal.
func (s *server) resolveCheckRows(ctx context.Context, q queryer, issueKey, caller, value string) (resolvedCheck, error) {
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
		select a.issue_key, a.slug, d.artifact_id::text, d.changed_version, d.text_sha256,
		       i.project_key, p.visibility = 'private'
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		where `+aliasedVerificationRole+`
		  and a.issue_key = any($1) and d.type = 'check' and d.block_id = $2
		  and ($3 = '' or d.artifact_id = $3::uuid)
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
			&match.project, &match.private)
		return match, err
	})
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	if caller != "" {
		found = seenBy(caller, found, func(match matchedCheck) (string, bool) { return match.project, match.private })
	}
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
	return found[0].check, nil
}

// checkBlocksOf is checkBlocksIn with each block's reference and issue filled in (addressChecks),
// and from the block index the version its words last changed in and their digest. A check that
// the index does not hold keeps neither. The reference is built from the document's own slug,
// which is a property of the artifacts row and not of a block row, so a Verification document
// whose blocks the index does not hold yet still answers a reference every check can be
// addressed by.
func (s *server) checkBlocksOf(ctx context.Context, q queryer, artifact model.Artifact, trees *displayTreeReader) ([]displaymodel.CheckBlock, error) {
	checks, err := s.checkBlocksIn(ctx, artifact.ID, trees)
	if err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return []displaymodel.CheckBlock{}, nil
	}
	indexed := make(map[string]displaymodel.CheckBlock, len(checks))
	rows, err := q.Query(ctx, `
		select block_id, changed_version, text_sha256
		from document_blocks where artifact_id = $1 and type = 'check'
	`, artifact.ID)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var block displaymodel.CheckBlock
		if err := rows.Scan(&block.BlockID, &block.Version, &block.SHA256); err != nil {
			return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
		}
		indexed[block.BlockID] = block
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	for index := range checks {
		if block, ok := indexed[checks[index].BlockID]; ok {
			checks[index].Version, checks[index].SHA256 = block.Version, block.SHA256
		}
	}
	addressChecks(checks, artifact)
	return checks, nil
}
