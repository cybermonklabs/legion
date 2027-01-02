package results

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) resolveCheck(ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (ResolvedCheck, error) {
	check, err := s.ResolveCheckRows(ctx, q, issueKey, caller, value)
	if err != nil {
		return ResolvedCheck{}, err
	}
	if check.Pin != 0 || check.ApprovedDocumentVersion != 0 {
		return check, nil
	}
	if check.Attributes, err = s.checkBlockAttributes(ctx, check.ArtifactID, check.BlockID); err != nil {
		return ResolvedCheck{}, err
	}
	return check, nil
}

func (s *Server) ResolveCheckRows(ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (ResolvedCheck, error) {
	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
	if err != nil {
		return ResolvedCheck{}, err
	}
	scope := append([]string{issueKey}, ancestors...)

	blockID, artifactFilter := value, ""
	var pin int
	if ref, ok := text.CanonicalBlockRef(value); ok {
		if ref.Item != "" || ref.IssueKey == "" || ref.ID == "" || ref.Block == "" {
			return ResolvedCheck{}, unknownCheck(value)
		}
		blockID = ref.Block
		pin = ref.Pin
		document, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, ref.IssueKey, ref.ID)
		if err != nil {
			return ResolvedCheck{}, err
		}
		if !held {
			return ResolvedCheck{}, unknownCheck(value)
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
		return ResolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (matchedCheck, error) {
		match := matchedCheck{check: ResolvedCheck{CheckBlockRef: CheckBlockRef{BlockID: blockID}}}
		err := row.Scan(&match.check.IssueKey, &match.slug, &match.check.ArtifactID, &match.check.Version, &match.check.SHA256,
			&match.check.approvalCandidate, &match.project, &match.private, &match.latest)
		return match, err
	})
	if err != nil {
		return ResolvedCheck{}, fmt.Errorf("resolve check %q of %s: %w", value, issueKey, err)
	}
	if len(found) > 0 {
		readCtx, err := freshResultViewer(ctx, q)
		if err != nil {
			return ResolvedCheck{}, err
		}
		found = slices.DeleteFunc(found, func(match matchedCheck) bool {
			return !issuekit.SeesAnswerProject(readCtx, caller, match.project, match.private)
		})
	}
	if pin != 0 {
		if len(found) == 0 {
			return ResolvedCheck{}, unknownCheck(value)
		}
		match := found[0]
		check := match.check
		check.Pin, check.pinned = pin, value
		check.checkResolution, err = s.resolveNamedCheckPin(ctx, q, check.CheckBlockRef, check.indexedCheck, match.latest, pin, value)
		return check, err
	}
	var matches []matchedCheck
	var candidates []string
	var unread, behind error
	for _, match := range found {
		held, err := s.resolveMatchedCheck(ctx, q, &match)
		var unreadable *refs.UnreadableVersionError
		var refusal *apicode.Refused
		switch {
		case err == nil && !held:
			continue
		case err == nil:
			matches = append(matches, match)
		case artifactFilter != "":
			return ResolvedCheck{}, s.unreadableNamedCheck(ctx, q, err, match.check.approvalCandidate, match.reference())
		case errors.As(err, &unreadable) && match.latest != 0:
			unread = cmp.Or(unread, err)
		case errors.As(err, &unreadable) && match.check.Version == 0:
			continue
		case errors.As(err, &refusal) && refusal.Code == apicode.BlockIndexOwed:
			behind = cmp.Or(behind, err)
		default:
			return ResolvedCheck{}, err
		}
		candidates = append(candidates, match.reference())
	}
	switch {
	case len(matches) > 1:
		issues := make([]string, len(matches))
		references := make([]string, len(matches))
		for index, match := range matches {
			issues[index], references[index] = match.check.IssueKey, match.reference()
		}
		return ResolvedCheck{}, core.Errorf(apicode.CheckAmbiguous,
			"check %s is a check of the Verification document of %s: name one with its reference, %s",
			blockID, strings.Join(issues, " and "), strings.Join(references, " or "))
	case unread != nil:
		return ResolvedCheck{}, unreadableCandidate(unread, blockID, candidates)
	case behind != nil:
		return ResolvedCheck{}, behind
	case len(matches) == 0:
		return ResolvedCheck{}, unknownCheck(value)
	}
	return matches[0].check, nil
}

type matchedCheck struct {
	check         ResolvedCheck
	slug, project string
	private       bool
	latest        int
}

func (m matchedCheck) reference() string {
	named, _ := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: m.check.IssueKey, ID: m.slug, Block: m.check.BlockID})
	return named
}

func (s *Server) resolveMatchedCheck(ctx context.Context, q core.Queryer, match *matchedCheck) (held bool, err error) {
	check := &match.check
	if version := check.approvalCandidate; version != 0 {
		approved, held, err := approvedCheckResolution(ctx, q, s.Deps.Text, check.CheckBlockRef, version)
		if err != nil {
			return false, err
		}
		if held {
			check.checkResolution = approved
		}
	}
	// An index behind its document can hold the check's earlier words, and a result of those never
	// counts. So the result is of the newest version, as if the caller had named that one.
	if match.latest != 0 && check.ApprovedDocumentVersion == 0 {
		check.Pin = match.latest
		check.pinned, _ = text.FormatBlockRef(text.Ref{
			Kind: "block", IssueKey: check.IssueKey, ID: match.slug, Block: check.BlockID, Pin: check.Pin,
		})
		resolution, err := s.resolveCheckPin(ctx, q, check.CheckBlockRef, check.indexedCheck, match.latest, check.Pin, check.pinned)
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && refusal.Code == apicode.UnknownCheck {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		check.checkResolution = resolution
	}
	return check.Version != 0, nil
}

// unreadableCandidate answers a check named by a bare id while a document in scope owes its index at a version
// that this build cannot read: the check can be that document's too.
func unreadableCandidate(err error, blockID string, candidates []string) error {
	return owedCheckRefusal("the block index of a Verification document in scope is owed, and this server cannot read check %s there: %v. Nothing was written. Name the check with its document: %s",
		blockID, err, strings.Join(candidates, " or "))
}

func owedCheckRefusal(format string, args ...any) error {
	refusal := core.Errorf(apicode.BlockIndexOwed, format, args...)
	refusal.RetryAfter = core.BlockIndexOwedRetryAfter
	return refusal
}

// unreadableNamedCheck answers a check that the caller named with its document, where err says that this build
// cannot read a version it needs. No pass over the index settles an approved version, or an index that is
// complete, so those are refused for their cause.
func (s *Server) unreadableNamedCheck(ctx context.Context, q core.Queryer, err error, approved int, value string) error {
	var unreadable *refs.UnreadableVersionError
	if !errors.As(err, &unreadable) || unreadable.Version == approved {
		return err
	}
	var owed bool
	if err := q.QueryRow(ctx, `select `+refs.BlockIndexBehind("$1"), unreadable.ArtifactID).Scan(&owed); err != nil {
		return fmt.Errorf("read whether the index of document %s is owed: %w", unreadable.ArtifactID, err)
	}
	if !owed {
		return docs.StoredVersionError(err)
	}
	return owedCheckRefusal("the block index of the document of %s is owed, and this server cannot tell which words the check has: %v. Nothing was written. Send a new request once the index is complete: a write sent again under the same Idempotency-Key gets this answer again",
		value, err)
}

func (s *Server) resolveNamedCheckPin(ctx context.Context, q core.Queryer, check CheckBlockRef, indexed indexedCheck, latest, pin int, value string) (checkResolution, error) {
	resolution, err := s.resolveCheckPin(ctx, q, check, indexed, latest, pin, value)
	if err != nil {
		return checkResolution{}, s.unreadableNamedCheck(ctx, q, err, indexed.approvalCandidate, value)
	}
	return resolution, nil
}

const resultIndexWait = time.Second

func withResultIndexRetry[T any](ctx context.Context, s *core.Server, waited *bool, read func() (T, error)) (T, error) {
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

func (s *Server) resolveCheckPin(ctx context.Context, q core.Queryer, check CheckBlockRef, indexed indexedCheck, latest, pin int, value string) (checkResolution, error) {
	if latest == 0 {
		return checkResolution{}, unknownCheck(value)
	}
	if pin > latest {
		return checkResolution{}, unknownResultPin(value, latest)
	}
	currentVersion := latest
	var approved checkResolution
	if indexed.approvalCandidate != 0 {
		resolution, held, err := approvedCheckResolution(ctx, q, s.Deps.Text, check, indexed.approvalCandidate)
		if err != nil {
			return checkResolution{}, err
		}
		if held {
			approved = resolution
			currentVersion = approved.ApprovedDocumentVersion
			if pin == currentVersion {
				return approved, nil
			}
		}
	}
	pinned, held, err := s.OwedVersionTexts.BlockText(ctx, q, s.Deps.Text, check.ArtifactID, pin, check.BlockID)
	if err != nil {
		return checkResolution{}, docs.NoAnswer(check.ArtifactID, err)
	}
	if !held {
		return checkResolution{}, unknownResultPin(value, currentVersion)
	}
	current := pinned
	if pin != currentVersion {
		current, held, err = s.OwedVersionTexts.BlockText(ctx, q, s.Deps.Text, check.ArtifactID, currentVersion, check.BlockID)
		if err != nil {
			return checkResolution{}, docs.NoAnswer(check.ArtifactID, err)
		}
		if !held {
			return checkResolution{}, unknownResultPin(value, currentVersion)
		}
		equal, err := checkkit.EqualCheckWords(ctx, s.Deps.Text, pinned, current)
		if err != nil {
			return checkResolution{}, docs.NoAnswer(check.ArtifactID, err)
		}
		if !equal {
			return checkResolution{}, unknownResultPin(value, currentVersion)
		}
	}
	if approved.ApprovedDocumentVersion != 0 {
		return approved, nil
	}
	opening, _, _ := strings.Cut(current, "\n")
	kind, attrs, ok := pmdoc.ParseTypedDirectiveOpen(opening)
	if !ok || kind != "check" {
		return checkResolution{}, unknownResultPin(value, latest)
	}

	behind := indexed.Version == 0
	if !behind && indexed.Version != latest && indexed.Version != pin {
		stamped, held, err := s.OwedVersionTexts.BlockText(ctx, q, s.Deps.Text, check.ArtifactID, indexed.Version, check.BlockID)
		if err != nil {
			return checkResolution{}, docs.NoAnswer(check.ArtifactID, err)
		}
		equal, err := checkkit.EqualCheckWords(ctx, s.Deps.Text, stamped, current)
		if err != nil {
			return checkResolution{}, docs.NoAnswer(check.ArtifactID, err)
		}
		behind = !held || !equal
	}
	if behind {
		document, _, _ := strings.Cut(value, "#")
		return checkResolution{}, core.BlockIndexOwed(ctx, document, value, latest)
	}
	return checkResolution{
		indexedCheck:          indexed,
		Attributes:            docs.CheckAttributesOf(&pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{Block: attrs}}),
		pinnedDocumentVersion: latest,
	}, nil
}

func approvedCheckResolution(ctx context.Context, q core.Queryer, codec doctext.Codec, ref CheckBlockRef, version int) (checkResolution, bool, error) {
	checks, err := checkkit.ApprovedCheckBlocks(ctx, q, codec, ref.ArtifactID, version, ref.BlockID, nil)
	if err != nil || len(checks) == 0 {
		return checkResolution{}, false, err
	}
	check := checks[0]
	return checkResolution{
		indexedCheck: indexedCheck{Version: check.Version, SHA256: check.SHA256,
			approvalCandidate: version, ApprovedDocumentVersion: version},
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

const approvedCheckIndexSQL = checkkit.ApprovedCheckHistorySQL + `
	  and exists (select 1 from document_indexed_versions i where i.artifact_id = $1 and i.version = $2)`
