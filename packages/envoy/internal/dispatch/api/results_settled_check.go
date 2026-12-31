package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) resolveCheck(ctx context.Context, q core.Queryer, issueKey, caller, value string) (resolvedCheck, error) {
	check, err := s.resolveCheckRows(ctx, q, issueKey, caller, value)
	if err != nil {
		return resolvedCheck{}, err
	}
	if check.pin != 0 || check.approvedDocumentVersion != 0 {
		return check, nil
	}
	if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
		return resolvedCheck{}, err
	}
	return check, nil
}

func (s *server) resolveCheckRows(ctx context.Context, q core.Queryer, issueKey, caller, value string) (resolvedCheck, error) {
	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
	if err != nil {
		return resolvedCheck{}, err
	}
	scope := append([]string{issueKey}, ancestors...)

	blockID, artifactFilter := value, ""
	var pin int
	if ref, ok := text.CanonicalBlockRef(value); ok {
		if ref.Item != "" || ref.IssueKey == "" || ref.ID == "" || ref.Block == "" {
			return resolvedCheck{}, unknownCheck(value)
		}
		blockID = ref.Block
		pin = ref.Pin
		document, held, err := s.VerificationDocument(ctx, q, ref.IssueKey, ref.ID)
		if err != nil {
			return resolvedCheck{}, err
		}
		if !held {
			return resolvedCheck{}, unknownCheck(value)
		}
		artifactFilter = document.ID
	}

	rows, err := q.Query(ctx, `
		select a.issue_key, a.slug, a.id::text, `+resultCheckIndexSQL+`,
		       coalesce(approved.version, 0), i.project_key, p.visibility = 'private',
		       case when $4 or owed.artifact_id is not null then `+resultLatestStoredSQL+` else 0 end
		from artifacts a
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		left join lateral (`+approvedCheckCandidateSQL+`) approved on true
		left join `+resultCheckIndexJoinSQL+`
		left join document_block_versions owed on owed.artifact_id = a.id and owed.version is null
		where `+inboxsql.AliasedVerificationRole+`
		  and a.issue_key = any($1)
		  and (approved.version is not null or d.block_id is not null or owed.artifact_id is not null or $4)
		  and ($3 = '' or a.id = nullif($3, '')::uuid)
		order by a.issue_key
	`, scope, blockID, artifactFilter, pin != 0)
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	type matchedCheck struct {
		check         resolvedCheck
		slug, project string
		private       bool
		latest        int
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedCheck, error) {
		match := matchedCheck{check: resolvedCheck{checkBlockRef: checkBlockRef{BlockID: blockID}}}
		err := row.Scan(&match.check.IssueKey, &match.slug, &match.check.ArtifactID, &match.check.Version, &match.check.SHA256,
			&match.check.approvalCandidate, &match.project, &match.private, &match.latest)
		return match, err
	})
	if err != nil {
		return resolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	if len(found) > 0 {
		readCtx, err := freshResultViewer(ctx, q)
		if err != nil {
			return resolvedCheck{}, err
		}
		found = slices.DeleteFunc(found, func(match matchedCheck) bool {
			return !core.SeesAnswerProject(readCtx, caller, match.project, match.private)
		})
	}
	if pin != 0 {
		if len(found) == 0 {
			return resolvedCheck{}, unknownCheck(value)
		}
		match := found[0]
		check := match.check
		check.pin, check.pinned = pin, value
		check.checkResolution, err = s.resolveCheckPin(ctx, q, check.checkBlockRef, check.indexedCheck, match.latest, pin, value)
		return check, err
	}
	matches := found[:0]
	for _, match := range found {
		if version := match.check.approvalCandidate; version != 0 {
			approved, held, err := approvedCheckResolution(ctx, q, match.check.checkBlockRef, version)
			if err != nil {
				var unreadable *core.UnreadableCheckVersion
				if artifactFilter == "" && match.check.Version == 0 && errors.As(err, &unreadable) {
					continue
				}
				return resolvedCheck{}, err
			}
			if held {
				match.check.checkResolution = approved
			}
		}
		// An index behind its document can hold the check's earlier words, and a result of those never
		// counts. So the result is of the newest version, as if the caller had named that one.
		if match.latest != 0 && match.check.approvedDocumentVersion == 0 {
			check := &match.check
			check.pin = match.latest
			check.pinned, _ = text.FormatBlockRef(text.Ref{
				Kind: "block", IssueKey: check.IssueKey, ID: match.slug, Block: blockID, Pin: check.pin,
			})
			check.checkResolution, err = s.resolveCheckPin(ctx, q, check.checkBlockRef, check.indexedCheck, match.latest, check.pin, check.pinned)
			var refusal *apicode.Refused
			if errors.As(err, &refusal) && refusal.Code == apicode.UnknownCheck {
				continue
			}
			if err != nil {
				return resolvedCheck{}, err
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
		return resolvedCheck{}, core.Errorf(apicode.CheckAmbiguous,
			"check %s is a check of the Verification document of %s: name one with its reference, %s",
			blockID, strings.Join(issues, " and "), strings.Join(references, " or "))
	}
	return found[0].check, nil
}

const resultIndexWait = time.Second

func withResultIndexRetry[T any](ctx context.Context, s *server, waited *bool, read func() (T, error)) (T, error) {
	result, err := read()
	refusal, ok := err.(*apicode.Refused)
	if !ok || refusal.Code != apicode.BlockIndexOwed || *waited {
		return result, err
	}
	*waited = true
	if err := s.Clock().Sleep(ctx, resultIndexWait); err != nil {
		var zero T
		return zero, err
	}
	return read()
}

const (
	resultCheckIndexSQL     = `coalesce(d.changed_version, 0), coalesce(d.text_sha256, '')`
	resultCheckIndexJoinSQL = `document_blocks d on d.artifact_id = a.id and d.type = 'check' and d.block_id = $2`
	resultLatestStoredSQL   = `coalesce((select max(number) from artifact_versions where artifact_id = a.id), 0)`
)

func unknownResultPin(value string, latest int) error {
	return core.Errorf(apicode.UnknownCheck,
		"%s names a missing version or does not name the check's current words. Read the check before retrying: the current document version is v%d",
		value, latest)
}

func (s *server) resolveCheckPin(ctx context.Context, q core.Queryer, check checkBlockRef, indexed indexedCheck, latest, pin int, value string) (checkResolution, error) {
	if latest == 0 {
		return checkResolution{}, unknownCheck(value)
	}
	if pin > latest {
		return checkResolution{}, unknownResultPin(value, latest)
	}
	currentVersion := latest
	var approved checkResolution
	if indexed.approvalCandidate != 0 {
		resolution, held, err := approvedCheckResolution(ctx, q, check, indexed.approvalCandidate)
		if err != nil {
			return checkResolution{}, err
		}
		if held {
			approved = resolution
			currentVersion = approved.approvedDocumentVersion
			if pin == currentVersion {
				return approved, nil
			}
		}
	}
	pinned, held, err := s.OwedVersionTexts.BlockText(ctx, q, check.ArtifactID, pin, check.BlockID)
	if err != nil {
		return checkResolution{}, err
	}
	if !held {
		return checkResolution{}, unknownResultPin(value, currentVersion)
	}
	current := pinned
	if pin != currentVersion {
		current, held, err = s.OwedVersionTexts.BlockText(ctx, q, check.ArtifactID, currentVersion, check.BlockID)
		if err != nil {
			return checkResolution{}, err
		}
		if !held || (pinned != current && !core.EqualCheckWords(pinned, current)) {
			return checkResolution{}, unknownResultPin(value, currentVersion)
		}
	}
	if approved.approvedDocumentVersion != 0 {
		return approved, nil
	}
	opening, _, _ := strings.Cut(current, "\n")
	kind, attrs, ok := pmdoc.ParseTypedDirectiveOpen(opening)
	if !ok || kind != "check" {
		return checkResolution{}, unknownResultPin(value, latest)
	}

	behind := indexed.Version == 0
	if !behind && indexed.Version != latest && indexed.Version != pin {
		stamped, held, err := s.OwedVersionTexts.BlockText(ctx, q, check.ArtifactID, indexed.Version, check.BlockID)
		if err != nil {
			return checkResolution{}, err
		}
		behind = !held || (stamped != current && !core.EqualCheckWords(stamped, current))
	}
	if behind {
		document, _, _ := strings.Cut(value, "#")
		return checkResolution{}, core.BlockIndexOwed(document, value, latest)
	}
	return checkResolution{
		indexedCheck:          indexed,
		Attributes:            docs.CheckAttributesOf(&pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{Block: attrs}}),
		pinnedDocumentVersion: latest,
	}, nil
}

func approvedCheckResolution(ctx context.Context, q core.Queryer, ref checkBlockRef, version int) (checkResolution, bool, error) {
	checks, err := core.ApprovedCheckBlocks(ctx, q, ref.ArtifactID, version, ref.BlockID, nil)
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

var approvedCheckCandidateSQL = `
	select approved.version from (` + inboxsql.VerificationApprovalSQL + `) approved
	where not exists (
		select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = approved.version
	) or coalesce((
		select t.present from document_block_history t
		where t.artifact_id = a.id and t.block_id = $2 and t.version <= approved.version
		order by t.version desc limit 1
	), false)`

const approvedCheckIndexSQL = core.ApprovedCheckHistorySQL + `
	  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = $2)`
