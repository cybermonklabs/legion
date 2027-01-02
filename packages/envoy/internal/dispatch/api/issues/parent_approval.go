package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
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

type parentApprovalInput struct {
	SpecVersion         parentApprovalVersion `json:"spec_version,omitempty"`
	VerificationVersion parentApprovalVersion `json:"verification_version,omitempty"`
	Divides             parentApprovalLinks   `json:"divides,omitempty"`
	Carries             parentApprovalLinks   `json:"carries,omitempty"`
}

type parentApprovalVersion int

func (v *parentApprovalVersion) UnmarshalJSON(raw []byte) error {
	var number int
	if err := json.Unmarshal(raw, &number); err != nil || number < 1 {
		return errors.New("document version must be a positive integer")
	}
	*v = parentApprovalVersion(number)
	return nil
}

type parentApprovalLink string

func (link *parentApprovalLink) UnmarshalJSON(raw []byte) error {
	if raw[0] != '"' {
		return errors.New("parent block link must be a string")
	}
	return json.Unmarshal(raw, (*string)(link))
}

type parentApprovalLinks map[string]parentApprovalLink

func (links *parentApprovalLinks) UnmarshalJSON(raw []byte) error {
	if raw[0] != '{' {
		return errors.New("parent block links must be a JSON object")
	}
	return json.Unmarshal(raw, (*map[string]parentApprovalLink)(links))
}

var _ routing.JSONBodyValidator = (*parentApprovalInput)(nil)

func (input *parentApprovalInput) ValidateJSONBody(_ []byte) error {
	if input.SpecVersion == 0 && input.VerificationVersion == 0 {
		return core.Errorf(apicode.InvalidJSON, "Give spec_version, verification_version, or both.")
	}
	if input.SpecVersion == 0 && input.Divides != nil {
		return core.Errorf(apicode.InvalidJSON, "Give spec_version with divides.")
	}
	if input.VerificationVersion == 0 && input.Carries != nil {
		return core.Errorf(apicode.InvalidJSON, "Give verification_version with carries.")
	}
	return nil
}

func (parentApprovalInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["spec_version"].TypeObject.WithMinimum(1)
	schema.Properties["verification_version"].TypeObject.WithMinimum(1)
	schema.WithAnyOf(
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{"spec_version"}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{"verification_version"}}},
	)
	schema.WithExtraPropertiesItem("dependentRequired", map[string][]string{
		"divides": {"spec_version"},
		"carries": {"verification_version"},
	})
	return nil
}

type parentApprovalResponse struct {
	Reviews []model.ArtifactReview `json:"reviews"`
	Notice  string                 `json:"notice,omitempty"`
	created bool
}

type parentApprovalNotice string

func (n parentApprovalNotice) Error() string { return string(n) }

func unrecordedParentApproval(message string) parentApprovalResponse {
	return parentApprovalResponse{Reviews: []model.ArtifactReview{}, Notice: message}
}

type parentApprovalDocument struct {
	artifact   model.Artifact
	version    int
	existing   *model.ArtifactReview
	reason     string
	specDigest *string
}

func (d parentApprovalDocument) named() model.AskApprovalDocument {
	return model.AskApprovalDocument{ArtifactID: d.artifact.ID, Name: d.artifact.Name,
		Version: d.version, RequestedVersion: d.version}
}

func (s *Server) recordParentApproval(w http.ResponseWriter, r *http.Request) {
	if s.AnsweredUnderWriteSchema(w, r, s.recordParentApproval) {
		return
	}
	input := core.V2Body[parentApprovalInput](r)
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	recorded, err := s.BearerSessionActor(r, actor, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	answer, refusal, err := s.takeParentApproval(r.Context(), r.PathValue("key"), core.TieOf(actor), recorded, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal != "" {
		core.WriteError(w, r, apicode.ParentApprovalNeedsPerson, refusal)
		return
	}
	status := http.StatusOK
	if answer.created {
		status = http.StatusCreated
	}
	routing.WriteJSON(w, status, answer)
}

func (s *Server) takeParentApproval(ctx context.Context, key string, project core.ProjectTie, actor model.Actor, input parentApprovalInput) (parentApprovalResponse, string, error) {
	var response parentApprovalResponse
	owner := core.IssueOwner(key)
	var parent string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if parent, err = lockParentApprover(ctx, tx, key, project, actor.ID); err != nil {
			return err
		}
		return s.RequireOpenOwner(ctx, tx, owner)
	})
	if err != nil {
		return response, "", err
	}
	defer tx.Rollback(ctx)
	ctx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()

	type parentJudgment struct {
		documents       []parentApprovalDocument
		notice, refusal string
		refused         parentApprovalDocument
	}
	judge := func() (parentJudgment, error) {
		var documents []parentApprovalDocument
		var notice, refusal string
		var refused parentApprovalDocument
		for _, target := range []struct {
			kind, label, refName string
			version              int
			links                parentApprovalLinks
		}{
			{"requirement", "spec", "spec", int(input.SpecVersion), input.Divides},
			{"check", "Verification", "", int(input.VerificationVersion), input.Carries},
		} {
			if target.version == 0 {
				continue
			}
			var childDoc model.Artifact
			var err error
			if target.kind == "requirement" {
				childDoc, err = parentApprovalSpec(ctx, tx, key)
			} else {
				childDoc, _, err = checkkit.Of(s.Server).VerificationDocument(ctx, tx, key, "")
			}
			if err != nil {
				return parentJudgment{}, err
			}
			if childDoc.ID == "" || childDoc.Kind != "doc" || childDoc.DeletedAt != nil {
				if notice == "" {
					notice = fmt.Sprintf("No approval recorded. %s has no %s document to review.", key, target.label)
				}
				continue
			}
			latest, err := documentkit.SettledVersionNumber(ctx, tx, childDoc.ID)
			if err != nil {
				return parentJudgment{}, err
			}
			if latest != target.version {
				if notice == "" {
					if latest == 0 {
						notice = fmt.Sprintf("No approval recorded. %s (document %s) has no stored version.", childDoc.Name, childDoc.ID)
					} else {
						notice = fmt.Sprintf("No approval recorded. %s (document %s) is at version %d. Review that version first.", childDoc.Name, childDoc.ID, latest)
					}
				}
				continue
			}
			documents = append(documents, parentApprovalDocument{artifact: childDoc, version: target.version})
			changed := func(model.ArtifactReview) bool { return false }
			if core.IsSpecDocument(childDoc) {
				spec, err := core.TakeSpecFact(ctx, tx, *childDoc.IssueKey)
				if err != nil {
					return parentJudgment{}, err
				}
				documents[len(documents)-1].specDigest = &spec.Digest
				changed = func(review model.ArtifactReview) bool { return core.SpecChangedSince(review, spec) }
			}
			standing, err := readNewestDesignReview(ctx, tx, childDoc.ID)
			if err != nil {
				return parentJudgment{}, err
			}
			if standing != nil && standing.State == "changes_requested" {
				refusal = fmt.Sprintf("A person requested changes to version %d of %s. A person must approve the document before you approve a later version.", standing.Version, childDoc.Name)
				refused = documents[len(documents)-1]
				break
			}
			if standing != nil && standing.Version == target.version && !changed(*standing) {
				documents[len(documents)-1].existing = standing
				continue
			}
			var parentDoc model.Artifact
			if len(target.links) != 0 {
				if target.kind == "requirement" {
					parentDoc, err = parentApprovalSpec(ctx, tx, parent)
				} else {
					parentDoc, _, err = checkkit.Of(s.Server).VerificationDocument(ctx, tx, parent, "")
				}
				if err != nil {
					return parentJudgment{}, err
				}
			}
			refName := target.refName
			if refName == "" {
				refName = parentDoc.Slug
			}
			verdict, err := s.judgeParentDocument(ctx, tx, parent, target.kind, refName, parentDoc, childDoc, target.version, target.links)
			if err != nil {
				var unavailable parentApprovalNotice
				if errors.As(err, &unavailable) {
					if notice == "" {
						notice = string(unavailable)
					}
					continue
				}
				return parentJudgment{}, err
			}
			refusal = verdict.refusal
			if refusal != "" {
				refused = documents[len(documents)-1]
				break
			}
			documents[len(documents)-1].reason = verdict.reason
		}
		if refusal != "" || notice != "" {
			return parentJudgment{documents: documents, notice: notice, refusal: refusal, refused: refused}, nil
		}
		named := make([]model.AskApprovalDocument, len(documents))
		for i, document := range documents {
			named[i] = document.named()
		}
		_, err := s.Deps.SpecForm.RefuseSpecForm(ctx, tx, core.HoldTerms(tx), named, specform.ActParentApproval)
		return parentJudgment{documents: documents}, err
	}
	judged, err := docs.UnderWriteSchema(ctx, judge)
	if err != nil {
		return response, "", err
	}
	documents, notice, refusal, refused := judged.documents, judged.notice, judged.refusal, judged.refused
	if refusal != "" {
		return response, fmt.Sprintf("%s (document %s) v%d: %s", refused.artifact.Name, refused.artifact.ID, refused.version, refusal), nil
	}
	if notice != "" {
		return unrecordedParentApproval(notice), "", nil
	}
	response.Reviews = make([]model.ArtifactReview, len(documents))
	for i, document := range documents {
		if document.existing != nil {
			response.Reviews[i] = *document.existing
			continue
		}
		if err := core.TaskApprovalReviewChanged(ctx, tx, document.artifact.ID, document.version, "approved", false); err != nil {
			return parentApprovalResponse{}, "", err
		}
		response.created = true
		if err := ledger.PlanParentReview(ctx, s.Deps.Events, document.artifact, document.version, parent, actor, document.reason, document.specDigest, func(review model.ArtifactReview, _ model.Event) {
			response.Reviews[i] = review
		}); err != nil {
			return parentApprovalResponse{}, "", err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return parentApprovalResponse{}, "", err
	}
	return response, "", nil
}

func lockParentApprover(ctx context.Context, tx pgx.Tx, key string, callerProject core.ProjectTie, session string) (string, error) {
	forbidden := core.Errorf(apicode.ParentApproverRequired, "Only the session that holds the child's parent architect claim can approve it.")
	parent, err := issuekit.ParentOf(ctx, tx, key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", core.Errorf(apicode.IssueNotFound, "Issue %s was not found.", key)
		}
		return "", err
	}
	if parent == nil {
		return "", forbidden
	}
	var stillParent, private bool
	var childProject, project, claim string
	if err := store.LockOwnersAndRead(ctx, tx, []store.Owner{store.IssueOwner(key), store.IssueOwner(*parent)}, `
		select c.parent_key is not distinct from p.key, c.project_key, p.project_key, projects.visibility = 'private', coalesce(h.claim, '')
		from issues c join issues p on p.key = $2 join projects on projects.key = p.project_key
		left join issue_role_session_holders h on h.issue_key = p.key and h.session = $3
			and h.role = 'architect' and h.daemon_proven
		where c.key = $1
	`, []any{key, *parent, session}, &stillParent, &childProject, &project, &private, &claim); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", forbidden
		}
		return "", err
	}
	_, issue, agent, proved := legionclaim.CutClaimToken(claim)
	if !stillParent || !proved || issue != *parent || agent != "architect" ||
		!issuekit.SeesAnswerProject(ctx, callerProject, project, private) {
		return "", forbidden
	}
	if childProject != project {
		return "", core.Errorf(apicode.ParentApprovalNeedsPerson, "Issue %s belongs to a different project from its parent. A person must approve its design.", key)
	}
	return *parent, nil
}

func parentApprovalSpec(ctx context.Context, q core.Queryer, issue string) (model.Artifact, error) {
	var id *string
	if err := q.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), issue).Scan(&id); err != nil || id == nil {
		return model.Artifact{}, err
	}
	return core.ArtifactMetadata(ctx, q, *id)
}

type parentDocumentVerdict struct {
	reason, refusal string
}

func (s *Server) judgeParentDocument(ctx context.Context, q core.Queryer, parent, kind, refName string,
	parentDoc, childDoc model.Artifact, version int, links parentApprovalLinks) (parentDocumentVerdict, error) {
	current, err := readParentApprovalContent(ctx, q, childDoc, version, kind)
	if err != nil {
		return parentDocumentVerdict{}, err
	}
	prior, err := readParentApprovalBasis(ctx, q, childDoc.ID, kind == "check")
	if err != nil {
		return parentDocumentVerdict{}, err
	}
	previous, err := readParentApprovalContent(ctx, q, childDoc, prior, kind)
	if err != nil {
		return parentDocumentVerdict{}, err
	}
	refuse := func(format string, args ...any) (parentDocumentVerdict, error) {
		return parentDocumentVerdict{refusal: fmt.Sprintf(format, args...) + " A person must approve this version."}, nil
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
	if len(links) != 0 && parentDoc.ID != "" && parentDoc.Kind == "doc" && parentDoc.DeletedAt == nil {
		if approvedParent, err = readParentApprovalBasis(ctx, q, parentDoc.ID, false); err != nil {
			return parentDocumentVerdict{}, err
		}
		if targets, err = readParentApprovalContent(ctx, q, parentDoc, approvedParent, kind); err != nil {
			return parentDocumentVerdict{}, err
		}
	}
	var audit strings.Builder
	fmt.Fprintf(&audit, "Approved by the architect of dispatch://%s.", parent)
	relation := "carries"
	if kind == "requirement" {
		relation = "divides"
	}
	for _, id := range slices.Sorted(maps.Keys(links)) {
		ref, ok := text.ParseRef(string(links[id]), s.Deps.Origins)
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
	return parentDocumentVerdict{reason: audit.String()}, nil
}

type parentApprovalContent struct {
	tree   *pmdoc.Node
	blocks map[string]*pmdoc.Node
}

func readParentApprovalContent(ctx context.Context, q core.Queryer, doc model.Artifact, version int, kind string) (parentApprovalContent, error) {
	if version == 0 {
		return parentApprovalContent{}, nil
	}
	unreadable := func(reason string) error {
		return parentApprovalNotice(fmt.Sprintf("No approval recorded. Dispatch cannot check %s (document %s) version %d: %s", doc.Name, doc.ID, version, reason))
	}
	stored, err := versions.Text(ctx, q, doc.ID, version)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, versions.ErrCorruptVersion) {
		return parentApprovalContent{}, unreadable("the stored version cannot be read.")
	}
	if err != nil {
		return parentApprovalContent{}, err
	}
	if stored.File {
		return parentApprovalContent{}, unreadable("the stored version has no Markdown.")
	}
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return parentApprovalContent{}, unreadable("the stored document is outside the schema this build can read.")
	}
	blocks := make(map[string]*pmdoc.Node)
	var invalid bool
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == kind {
			id := node.ID()
			invalid = invalid || id == "" || blocks[id] != nil
			blocks[id] = node
		}
		return !invalid
	})
	if invalid {
		return parentApprovalContent{}, unreadable("each " + kind + " needs a distinct block ID.")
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
