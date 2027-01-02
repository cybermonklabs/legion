package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/approvals"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// ParentApprovalOperations binds the operation of package approvals whose path names an issue to a handler
// that runs on the server that server answers.
func ParentApprovalOperations(server func() *core.Server) []routing.Binding {
	approve := func(ctx context.Context, in *approvals.ApproveChildInput) (*approvals.ApproveChildAnswer, error) {
		s := &Server{Server: server()}
		session, err := writerOf(in.Callers(), nil)
		if err != nil {
			return nil, err
		}
		return core.UnderRequestSchema(ctx, s.Server, func(ctx context.Context) (*approvals.ApproveChildAnswer, error) {
			return s.takeParentApproval(ctx, in.Key, session, in.Body)
		})
	}
	return []routing.Binding{routing.Bind(approvals.ApproveChild, approve, requestkit.IssueHooks(server))}
}

type unrecordedApproval struct {
	code   apicode.Code
	reason string
}

func (unrecorded unrecordedApproval) Error() string { return unrecorded.reason }

func unrecorded(code apicode.Code, format string, args ...any) error {
	return unrecordedApproval{code, fmt.Sprintf(format, args...)}
}

type parentApprovalTarget struct {
	kind    string
	version int
	links   map[string]string
}

type parentApprovalDocument struct {
	artifact model.Artifact
	version  int
	existing *model.ArtifactReview
	reason   string
}

func (d parentApprovalDocument) named() model.AskApprovalDocument {
	return model.AskApprovalDocument{ArtifactID: d.artifact.ID, Name: d.artifact.Name,
		Version: d.version, RequestedVersion: d.version}
}

func (d parentApprovalDocument) needsPerson(format string, args ...any) error {
	return core.Errorf(apicode.ParentApprovalNeedsPerson, "%s (document %s) v%d: %s", d.artifact.Name, d.artifact.ID, d.version, fmt.Sprintf(format, args...))
}

func (s *Server) takeParentApproval(ctx context.Context, key string, session model.Actor, input approvals.ParentApprovalInput) (*approvals.ApproveChildAnswer, error) {
	caller, _, _ := core.AdmittedCallerIn(ctx)
	owner := core.IssueOwner(key)
	var parent, project string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if parent, project, err = lockParentApprover(ctx, tx, key, core.TieOf(caller), session.ID); err != nil {
			return err
		}
		return s.RequireOpenOwner(ctx, tx, owner)
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	ctx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()

	documents, err := docs.UnderWriteSchema(ctx, func() ([]parentApprovalDocument, error) {
		return s.judgeParentApproval(ctx, tx, key, parent, project, input)
	})
	if err != nil {
		return nil, err
	}
	answer := &approvals.ApproveChildAnswer{
		Status: http.StatusOK, Body: approvals.ParentApprovalResponse{Reviews: make([]model.ArtifactReview, len(documents))},
	}
	for i, document := range documents {
		if document.existing != nil {
			answer.Body.Reviews[i] = *document.existing
			continue
		}
		if err := core.TaskApprovalReviewChanged(ctx, tx, document.artifact.ID, document.version, "approved", false); err != nil {
			return nil, err
		}
		answer.Status = http.StatusCreated
		if err := ledger.PlanParentReview(ctx, s.Deps.Events, document.artifact, document.version, parent, session, document.reason, func(review model.ArtifactReview, _ model.Event) {
			answer.Body.Reviews[i] = review
		}); err != nil {
			return nil, err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return nil, err
	}
	return answer, nil
}

func (s *Server) judgeParentApproval(ctx context.Context, tx pgx.Tx, key, parent, project string, input approvals.ParentApprovalInput) ([]parentApprovalDocument, error) {
	var documents []parentApprovalDocument
	var reasons []string
	var blocked unrecordedApproval
	for _, target := range []parentApprovalTarget{
		{"requirement", input.SpecVersion, input.Divides},
		{"check", input.VerificationVersion, input.Carries},
	} {
		if target.version == 0 {
			continue
		}
		document, err := s.judgeParentTarget(ctx, tx, key, parent, project, target)
		if unavailable, ok := errors.AsType[unrecordedApproval](err); ok {
			blocked, reasons = cmp.Or(blocked, unavailable), append(reasons, unavailable.reason)
			continue
		}
		if err != nil {
			return nil, err
		}
		documents = append(documents, document)
		sound := "%s (document %s) is at version %d, and Dispatch can read that version."
		if document.existing != nil {
			sound = "%s (document %s) is at version %d, which is approved already."
		}
		reasons = append(reasons, fmt.Sprintf(sound, document.artifact.Name, document.artifact.ID, document.version))
	}
	if blocked.reason != "" {
		return nil, core.Errorf(blocked.code, "No approval recorded. %s", strings.Join(reasons, " "))
	}
	named := make([]model.AskApprovalDocument, len(documents))
	for i, document := range documents {
		named[i] = document.named()
	}
	_, err := s.Deps.SpecForm.RefuseSpecForm(ctx, tx, core.HoldTerms(tx), named, specform.ActParentApproval)
	return documents, err
}

func (s *Server) judgeParentTarget(ctx context.Context, tx pgx.Tx, key, parent, project string, target parentApprovalTarget) (parentApprovalDocument, error) {
	judged := parentApprovalDocument{version: target.version}
	child, err := s.parentApprovalDocumentOf(ctx, tx, key, project, target.kind)
	if err != nil {
		return judged, err
	}
	if child.ID == "" || child.Kind != "doc" || child.DeletedAt != nil {
		if target.kind == "check" {
			return judged, unrecorded(apicode.NoVerificationDocument, "%s has no Verification document to review. Write verification.md and review it first, or leave out verification_version.", key)
		}
		return judged, unrecorded(apicode.ArtifactNotFound, "%s has no spec document to review. Write spec.md and review it first, or leave out spec_version.", key)
	}
	judged.artifact = child
	latest, err := documentkit.SettledVersionNumber(ctx, tx, child.ID)
	if err != nil {
		return judged, err
	}
	if latest == 0 {
		return judged, unrecorded(apicode.NoVersion, "%s (document %s) has no stored version. Write it, then review and approve the version that Dispatch stores.", child.Name, child.ID)
	}
	if latest != target.version {
		return judged, unrecorded(apicode.ReviewVersionMoved, "%s (document %s) is at version %d. Review that version first.", child.Name, child.ID, latest)
	}
	standing, err := readNewestDesignReview(ctx, tx, child.ID)
	if err != nil {
		return judged, err
	}
	if standing != nil && standing.State == "changes_requested" {
		return judged, judged.needsPerson("A person requested changes to version %d of %s. A person must approve the document before you approve a later version.", standing.Version, child.Name)
	}
	if standing != nil && standing.Version == target.version {
		judged.existing = standing
		return judged, nil
	}
	var source model.Artifact
	if len(target.links) != 0 {
		if source, err = s.parentApprovalDocumentOf(ctx, tx, parent, project, target.kind); err != nil {
			return judged, err
		}
	}
	judged.reason, err = s.judgeParentDocument(ctx, tx, parent, source, judged, target)
	return judged, err
}

func lockParentApprover(ctx context.Context, tx pgx.Tx, key string, callerProject core.ProjectTie, session string) (parent, project string, err error) {
	forbidden := core.Errorf(apicode.ParentApproverRequired, "Only the session that holds the child's parent architect claim can approve it.")
	above, err := issuekit.ParentOf(ctx, tx, key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", core.Errorf(apicode.IssueNotFound, "Issue %s was not found.", key)
		}
		return "", "", err
	}
	if above == nil {
		return "", "", forbidden
	}
	var stillParent, private bool
	var childProject, claim string
	if err := store.LockOwnersAndRead(ctx, tx, []store.Owner{store.IssueOwner(key), store.IssueOwner(*above)}, `
		select c.parent_key is not distinct from p.key, c.project_key, p.project_key, projects.visibility = 'private', coalesce(h.claim, '')
		from issues c join issues p on p.key = $2 join projects on projects.key = p.project_key
		left join issue_role_session_holders h on h.issue_key = p.key and h.session = $3
			and h.role = 'architect' and h.daemon_proven
		where c.key = $1
	`, []any{key, *above, session}, &stillParent, &childProject, &project, &private, &claim); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", forbidden
		}
		return "", "", err
	}
	_, issue, agent, proved := legionclaim.CutClaimToken(claim)
	if !stillParent || !proved || issue != *above || agent != "architect" ||
		!issuekit.SeesAnswerProject(ctx, callerProject, project, private) {
		return "", "", forbidden
	}
	if childProject != project {
		return "", "", core.Errorf(apicode.ParentApprovalNeedsPerson, "Issue %s belongs to a different project from its parent. A person must approve its design.", key)
	}
	return *above, project, nil
}

// parentApprovalDocumentOf is the spec or the Verification document of issue, or none where it stands in another
// project than the issue.
func (s *Server) parentApprovalDocumentOf(ctx context.Context, tx pgx.Tx, issue, project, kind string) (document model.Artifact, err error) {
	if kind == "check" {
		document, _, err = checkkit.Of(s.Server).VerificationDocument(ctx, tx, issue, "")
	} else {
		var id *string
		if err := tx.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), issue).Scan(&id); err != nil || id == nil {
			return model.Artifact{}, err
		}
		document, err = core.ArtifactMetadata(ctx, tx, *id)
	}
	if err != nil || document.Project != project {
		return model.Artifact{}, err
	}
	return document, nil
}

func (s *Server) judgeParentDocument(ctx context.Context, q pgx.Tx, parent string, source model.Artifact, child parentApprovalDocument, target parentApprovalTarget) (string, error) {
	kind, links := target.kind, target.links
	current, err := readParentApprovalContent(ctx, q, child.artifact, child.version, kind, saveNew)
	if err != nil {
		return "", err
	}
	prior, err := readParentApprovalBasis(ctx, q, child.artifact.ID, kind == "check")
	if err != nil {
		return "", err
	}
	previous, err := readParentApprovalContent(ctx, q, child.artifact, prior, kind, askPerson)
	if err != nil {
		return "", err
	}
	refuse := func(format string, args ...any) (string, error) {
		return "", child.needsPerson(format+" A person must approve this version.", args...)
	}
	if !specform.SameTermDefinitions(previous.tree, current.tree) {
		return refuse("The child document changes term definitions.")
	}
	for _, id := range slices.Sorted(maps.Keys(previous.blocks)) {
		now := current.blocks[id]
		if now == nil {
			return refuse("The new version removes the approved %s %q.", kind, id)
		}
		if kind == "check" && !docs.CheckKeepsApprovedAssertion(previous.blocks[id], now) {
			return refuse("Dispatch cannot confirm that the edited check %q is still as strong.", id)
		}
	}
	var targets parentApprovalContent
	var approvedParent int
	if len(links) != 0 && source.ID != "" && source.Kind == "doc" && source.DeletedAt == nil {
		if approvedParent, err = readParentApprovalBasis(ctx, q, source.ID, false); err != nil {
			return "", err
		}
		if targets, err = readParentApprovalContent(ctx, q, source, approvedParent, kind, askPerson); err != nil {
			return "", err
		}
	}
	var audit strings.Builder
	fmt.Fprintf(&audit, "Approved by the architect of dispatch://%s.", parent)
	relation, refName := "carries", source.Slug
	if kind == "requirement" {
		relation, refName = "divides", "spec"
	}
	for _, id := range slices.Sorted(maps.Keys(links)) {
		ref, ok := text.ParseRef(links[id], s.Deps.Origins)
		if !ok || ref.Kind != "block" || ref.Item != "" || ref.IssueKey != parent ||
			ref.ID != refName || ref.Pin != 0 && ref.Pin != approvedParent || targets.blocks[ref.Block] == nil {
			return refuse("The %s %q does not name an approved parent %s.", kind, id, kind)
		}
		if current.blocks[id] == nil {
			return refuse("The child does not have the mapped %s %q.", kind, id)
		}
		if kind == "check" && !docs.CheckKeepsApprovedAssertion(targets.blocks[ref.Block], current.blocks[id]) {
			return refuse("Dispatch cannot confirm that the child check %q is as strong as the mapped parent check.", id)
		}
		ref.Pin = approvedParent
		pinned, _ := text.FormatBlockRef(ref)
		fmt.Fprintf(&audit, "\n\n- %q %s %s", id, relation, pinned)
	}
	if kind == "requirement" {
		for _, id := range slices.Sorted(maps.Keys(current.blocks)) {
			if links[id] == "" && (previous.blocks[id] == nil || !current.blocks[id].Equal(previous.blocks[id])) {
				return refuse("The changed requirement %q names no approved parent requirement.", id)
			}
		}
	}
	return audit.String(), nil
}

type parentApprovalContent struct {
	tree   *pmdoc.Node
	blocks map[string]*pmdoc.Node
}

const (
	saveNew   = "Save a new version of it as Markdown, then review and approve that version."
	askPerson = "Ask a person to approve a version of it that Dispatch can read, with dispatch request-approval. Then send this approval again."
)

func readParentApprovalContent(ctx context.Context, tx pgx.Tx, doc model.Artifact, version int, kind, next string) (parentApprovalContent, error) {
	if version == 0 {
		return parentApprovalContent{}, nil
	}
	unreadable := func(code apicode.Code, reason, next string) (parentApprovalContent, error) {
		return parentApprovalContent{}, unrecorded(code, "Dispatch cannot check %s (document %s) version %d: %s %s", doc.Name, doc.ID, version, reason, next)
	}
	var stored versions.Stored
	var lost bool
	readErr, err := documentkit.ReadOnSavepoint(ctx, tx, func(read pgx.Tx) (err error) {
		if stored, err = versions.Text(ctx, read, doc.ID, version); err == nil && stored.File {
			lost, err = versions.Lost(ctx, read, doc.ID, version)
		}
		return err
	})
	if err != nil {
		return parentApprovalContent{}, err
	}
	if lost || errors.Is(readErr, pgx.ErrNoRows) || errors.Is(readErr, versions.ErrCorruptVersion) {
		return unreadable(apicode.DocumentUnloadable, "the stored version cannot be read.", next)
	}
	if readErr != nil {
		return parentApprovalContent{}, readErr
	}
	if stored.File {
		return unreadable(apicode.NotDocument, "the stored version has no Markdown.", next)
	}
	const outside = "the stored document is outside the schema this build can read."
	given := make(map[string]bool)
	tree, err := docs.ReadStoredVersionWithBlockIDs(stored, func() string {
		id := pmdoc.MintBlockID()
		given[id] = true
		return id
	})
	if errors.Is(err, docs.ErrDocNewerContent) {
		return unreadable(apicode.DocNewerContent, outside, "Send the approval again in a minute.")
	}
	if err != nil {
		return unreadable(apicode.DocSchema, outside, next)
	}
	blocks := make(map[string]*pmdoc.Node)
	var unnamed string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if (node.Type == "requirement" || node.Type == "check") && given[node.ID()] {
			unnamed = node.Type
		}
		if node.Type == kind {
			blocks[node.ID()] = node
		}
		return unnamed == ""
	})
	if unnamed != "" {
		return unreadable(apicode.DocSchema, "each "+unnamed+" needs a distinct block ID.", next)
	}
	return parentApprovalContent{tree: tree, blocks: blocks}, nil
}

var standingParentApprovalBasisSQL = docs.StandingDesignVersionSQL("$1")

func readParentApprovalBasis(ctx context.Context, q core.Queryer, artifactID string, protectChecks bool) (int, error) {
	var version int
	if protectChecks {
		err := q.QueryRow(ctx, `select coalesce(max(version), 0) from artifact_reviews
			where artifact_id = $1 and `+docs.HistoricalDesignReviewSQL, artifactID).Scan(&version)
		return version, err
	}
	err := q.QueryRow(ctx, standingParentApprovalBasisSQL, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return version, err
}

func readNewestDesignReview(ctx context.Context, q core.Queryer, artifactID string) (*model.ArtifactReview, error) {
	review, err := docs.ScanReview(q.QueryRow(ctx, `select `+docs.ReviewColumns+`
		from artifact_reviews where artifact_id = $1 and `+docs.DesignReviewAuthoritySQL+`
		order by `+docs.ReviewOrder+` limit 1`, artifactID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &review, err
}
