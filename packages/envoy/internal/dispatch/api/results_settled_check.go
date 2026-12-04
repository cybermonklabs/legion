package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Both the result write and the present results read use the index for a check it holds
// and the same stored version on a miss when indexing is owed.
//
// Each lookup reads the index and any owed version in one snapshot: reconciliation cannot
// fill a miss before a second statement looks for debt and finds it gone.
const owedCheckVersionColumns = `
	coalesce(v.number, 0), coalesce(v.markdown, ''), coalesce(v.doc_update_version, 0), v.renderer_version`

const owedCheckVersionQuery = `
	select latest.* from document_block_versions b
	join lateral (
		select number, markdown, doc_update_version, renderer_version
		from artifact_versions where artifact_id = a.id and markdown is not null
		order by number desc limit 1
	) latest on b.version is null or b.version < latest.number
	where b.artifact_id = a.id`

const resultCheckSourceColumns = `
	coalesce(d.type, ''), coalesce(d.changed_version, 0), coalesce(d.text_sha256, ''),
	` + owedCheckVersionColumns

const resultCheckSourceJoins = `
	left join document_blocks d on d.artifact_id = a.id and d.block_id = $2
	left join lateral (` + owedCheckVersionQuery + ` and d.type is distinct from 'check') v on true`

type resultCheckSource struct {
	blockType string
	indexedCheck
	owedVersion  int
	markdown     string
	updateCursor int64
	renderer     *int
}

func (c *resultCheckSource) scan(row pgx.Row, first ...any) error {
	return row.Scan(append(first, &c.blockType, &c.Version, &c.SHA256,
		&c.owedVersion, &c.markdown, &c.updateCursor, &c.renderer)...)
}

// checkResolutionOf supplies the attributes as well as the pair for an owed check, since both
// come from the same stored rendering. An indexed check's attributes are read separately,
// outside the owner locks.
func (s *server) checkResolutionOf(ctx context.Context, q queryer, check checkBlockRef, source resultCheckSource) (checkResolution, error) {
	if source.blockType == "check" {
		return checkResolution{indexedCheck: source.indexedCheck}, nil
	}
	if source.owedVersion == 0 {
		return checkResolution{}, nil
	}
	sum, attributes, err := s.deps.Docs.OwedCheckBlock(ctx, q, check.ArtifactID, check.BlockID,
		source.markdown, source.updateCursor, source.renderer, source.Version, source.SHA256)
	if err != nil || sum == "" {
		return checkResolution{}, err
	}
	return checkResolution{
		indexedCheck:      indexedCheck{Version: source.owedVersion, SHA256: sum},
		Attributes:        attributes,
		fromStoredVersion: true,
	}, nil
}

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
		select a.issue_key, a.slug, a.id::text, i.project_key, p.visibility = 'private',
		       `+resultCheckSourceColumns+`
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		`+resultCheckSourceJoins+`
		where `+aliasedVerificationRole+`
		  and a.issue_key = any($1) and (d.type = 'check' or v.number is not null)
		  and ($3 = '' or a.id = nullif($3, '')::uuid)
		order by a.issue_key
	`, scope, blockID, artifactFilter)
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	// matchedCheck is one check the value matches, with its document's slug, which its reference
	// names, and its issue's project and whether that project is private.
	type matchedCheck struct {
		check         resolvedCheck
		source        resultCheckSource
		slug, project string
		private       bool
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedCheck, error) {
		match := matchedCheck{check: resolvedCheck{checkBlockRef: checkBlockRef{BlockID: blockID}}}
		err := match.source.scan(row, &match.check.IssueKey, &match.slug, &match.check.ArtifactID, &match.project, &match.private)
		return match, err
	})
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	if caller != "" {
		candidates = seenBy(caller, candidates, func(match matchedCheck) (string, bool) { return match.project, match.private })
	}
	found := candidates[:0]
	for _, match := range candidates {
		resolution, err := s.checkResolutionOf(ctx, q, match.check.checkBlockRef, match.source)
		if err != nil {
			return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
		}
		if resolution.Version != 0 {
			match.check.checkResolution = resolution
			found = append(found, match)
		}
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
	if !check.fromStoredVersion {
		if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
			return resolvedCheck{}, err
		}
	}
	return check, nil
}

// checkBlocksOf is checkBlocksIn with each block's reference and issue filled in (addressChecks)
// and the version and digest the result write would use for that check.
func (s *server) checkBlocksOf(ctx context.Context, q queryer, artifact model.Artifact, trees *displayTreeReader) ([]model.CheckBlock, error) {
	checks, err := s.checkBlocksIn(ctx, artifact.ID, trees)
	if err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return []model.CheckBlock{}, nil
	}
	if err := s.fillCheckDigests(ctx, q, artifact.ID, checks); err != nil {
		return nil, fmt.Errorf("read the check versions and digests of %s: %w", artifact.ID, err)
	}
	addressChecks(checks, artifact)
	return checks, nil
}

func (s *server) fillCheckDigests(ctx context.Context, q queryer, artifactID string, checks []model.CheckBlock) error {
	ids := make([]string, len(checks))
	for i := range checks {
		ids[i] = checks[i].BlockID
	}
	var (
		indexed  []bool
		versions []int
		sums     []string
		owed     int
		markdown string
		cursor   int64
		renderer *int
	)
	// Keep a non-check row under the same id as input to the owed-version lookup. The version
	// is selected only when a displayed check misses the index and is returned just once.
	err := q.QueryRow(ctx, `
		select indexed.holds_check, indexed.versions, indexed.sums, `+owedCheckVersionColumns+`
		from (select $1::uuid as id) a
		cross join lateral (
			select array_agg(coalesce(d.type = 'check', false) order by named.ord) as holds_check,
			       array_agg(coalesce(d.changed_version, 0) order by named.ord) as versions,
			       array_agg(coalesce(d.text_sha256, '') order by named.ord) as sums,
			       bool_or(d.type is distinct from 'check') as missing
			from unnest($2::text[]) with ordinality as named(id, ord)
			left join document_blocks d on d.artifact_id = a.id and d.block_id = named.id
		) indexed
		left join lateral (`+owedCheckVersionQuery+` and indexed.missing) v on true
	`, artifactID, ids).Scan(&indexed, &versions, &sums, &owed, &markdown, &cursor, &renderer)
	if err != nil {
		return err
	}
	var prior map[string]docs.OwedCheckPrior
	for i := range checks {
		if indexed[i] {
			checks[i].Version, checks[i].SHA256 = versions[i], sums[i]
		} else if owed != 0 {
			if prior == nil {
				prior = make(map[string]docs.OwedCheckPrior)
			}
			prior[checks[i].BlockID] = docs.OwedCheckPrior{Version: versions[i], SHA256: sums[i]}
		}
	}
	if len(prior) == 0 {
		return nil
	}
	digests, err := s.deps.Docs.OwedCheckDigests(ctx, q, artifactID, markdown, cursor, renderer, prior)
	if err != nil {
		return err
	}
	for i := range checks {
		if !indexed[i] {
			if sum := digests[checks[i].BlockID]; sum != "" {
				checks[i].Version, checks[i].SHA256 = owed, sum
			}
		}
	}
	return nil
}
