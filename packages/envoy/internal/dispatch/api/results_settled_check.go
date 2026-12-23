package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
func (s *server) resolveCheck(ctx context.Context, q queryer, issueKey, caller, value string) (resolvedCheck, error) {
	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
	if err != nil {
		return resolvedCheck{}, err
	}
	scope := append([]string{issueKey}, ancestors...)

	blockID, artifactFilter := value, ""
	var pin int
	if ref, ok := text.CanonicalBlockRef(value); ok {
		// A block of a document carries its document's fields and no Item; a block of a comment
		// or a message names that item in Item and is no check.
		if ref.Item != "" || ref.IssueKey == "" || ref.ID == "" || ref.Block == "" {
			return resolvedCheck{}, unknownCheck(value)
		}
		blockID = ref.Block
		pin = ref.Pin
		document, held, err := s.verificationDocument(ctx, q, ref.IssueKey, ref.ID)
		if err != nil {
			return resolvedCheck{}, err
		}
		if !held {
			return resolvedCheck{}, unknownCheck(value)
		}
		artifactFilter = document.ID
	}

	indexJoin := "join"
	latest := "0"
	if pin != 0 {
		// The document can already hold a check that its index has not seen.
		indexJoin = "left join"
		latest = resultLatestStoredSQL
	}
	rows, err := q.Query(ctx, `
		select a.issue_key, a.slug, a.id::text, `+resultCheckIndexSQL+`,
		       i.project_key, p.visibility = 'private', `+latest+`
		from artifacts a
		`+indexJoin+` `+resultCheckIndexJoinSQL+`
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		where `+inboxsql.AliasedVerificationRole+`
		  and a.issue_key = any($1)
		  and ($3 = '' or a.id = $3::uuid)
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
		latest        int
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedCheck, error) {
		match := matchedCheck{check: resolvedCheck{checkBlockRef: checkBlockRef{BlockID: blockID}}}
		err := row.Scan(&match.check.IssueKey, &match.slug, &match.check.ArtifactID, &match.check.Version, &match.check.SHA256,
			&match.project, &match.private, &match.latest)
		return match, err
	})
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	found = seenBy(ctx, caller, found, func(match matchedCheck) (string, bool) { return match.project, match.private })
	if viewer, held := viewerFrom(ctx); held && !viewerSeesEveryRow(viewer) {
		found = slices.DeleteFunc(found, func(match matchedCheck) bool { return !slices.Contains(viewer.Sees, match.project) })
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
	check := found[0].check
	if pin != 0 {
		check.pin = pin
		check.checkResolution, err = s.resolveCheckPin(ctx, q, check.checkBlockRef, check.indexedCheck, found[0].latest, pin, value)
		return check, err
	}
	if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
		return resolvedCheck{}, err
	}
	return check, nil
}

// Reconciliation runs every 30 seconds. One short wait can catch a pass already in progress.
const resultIndexWait = time.Second

// Only an owed index can get one more read. The initial resolution and later refreshes share
// the request's wait, and neither holds the owner locks while the index catches up.
func withResultIndexRetry[T any](ctx context.Context, s *server, waited *bool, read func() (T, error)) (T, error) {
	result, err := read()
	refusal, ok := err.(*apiError)
	if !ok || refusal.code != apicode.BlockIndexOwed || *waited {
		return result, err
	}
	*waited = true
	if err := s.clock().Sleep(ctx, resultIndexWait); err != nil {
		var zero T
		return zero, err
	}
	return read()
}

// Read the newest stored version alongside the index stamp: separate reads can make a check
// look owed even when a save updated both in one commit.
const (
	resultCheckIndexSQL     = `coalesce(d.changed_version, 0), coalesce(d.text_sha256, '')`
	resultCheckIndexJoinSQL = `document_blocks d on d.artifact_id = a.id and d.type = 'check' and d.block_id = $2`
	resultLatestStoredSQL   = `coalesce((select max(number) from artifact_versions where artifact_id = a.id), 0)`
)

// Only use this after resolving a document the caller may see. Missing and hidden documents
// must not disclose a current version.
func unknownResultPin(value string, latest int) error {
	return errorf(apicode.UnknownCheck,
		"%s names a missing version or does not name the check's current words. Read the check before retrying: the current document version is v%d",
		value, latest)
}

// A pin must agree with both the newest stored words and the words the index can stamp on a
// result. A large version can commit before reconciliation updates the block's index row.
// Read the immutable versions with one renderer so a change in spelling alone cannot move a pin.
func (s *server) resolveCheckPin(ctx context.Context, q queryer, check checkBlockRef, indexed indexedCheck, latest, pin int, value string) (checkResolution, error) {
	if latest == 0 {
		return checkResolution{}, unknownCheck(value)
	}
	if pin > latest {
		return checkResolution{}, unknownResultPin(value, latest)
	}
	pinned, held, err := s.owedVersionTexts.BlockText(ctx, q, check.ArtifactID, pin, check.BlockID)
	if err != nil {
		return checkResolution{}, err
	}
	if !held {
		return checkResolution{}, unknownResultPin(value, latest)
	}
	current := pinned
	if pin != latest {
		current, held, err = s.owedVersionTexts.BlockText(ctx, q, check.ArtifactID, latest, check.BlockID)
		if err != nil {
			return checkResolution{}, err
		}
		if !held || (pinned != current && !equalCheckWords(pinned, current)) {
			return checkResolution{}, unknownResultPin(value, latest)
		}
	}
	opening, _, _ := strings.Cut(current, "\n")
	kind, attrs, ok := pmdoc.ParseTypedDirectiveOpen(opening)
	if !ok || kind != "check" {
		return checkResolution{}, unknownResultPin(value, latest)
	}

	behind := indexed.Version == 0
	if !behind && indexed.Version != latest && indexed.Version != pin {
		stamped, held, err := s.owedVersionTexts.BlockText(ctx, q, check.ArtifactID, indexed.Version, check.BlockID)
		if err != nil {
			return checkResolution{}, err
		}
		behind = !held || (stamped != current && !equalCheckWords(stamped, current))
	}
	if behind {
		document, _, _ := strings.Cut(value, "#")
		return checkResolution{}, blockIndexOwed(document, value, latest)
	}
	return checkResolution{
		indexedCheck:          indexed,
		Attributes:            docs.CheckAttributesOf(&pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{Block: attrs}}),
		pinnedDocumentVersion: latest,
	}, nil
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
