package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type parentApprovalInput struct {
	SpecVersion         int               `json:"spec_version,omitempty"`
	VerificationVersion int               `json:"verification_version,omitempty"`
	Divides             map[string]string `json:"divides,omitempty"`
	Carries             map[string]string `json:"carries,omitempty"`
}

type parentApprovalResponse struct {
	Reviews []model.ArtifactReview `json:"reviews"`
	created bool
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

func (s *server) recordParentApproval(w http.ResponseWriter, r *http.Request) {
	input := v2Body[parentApprovalInput](r)
	actor, ok := s.brokerCredentialActor(r)
	if !ok || actor.Kind != "session" || !actor.Proven || actor.ID == "" {
		writeError(w, r, apicode.ParentApproverRequired, "Only the child's parent architect can approve it. Use that session's proven credential.")
		return
	}
	if input.SpecVersion < 0 || input.VerificationVersion < 0 || input.SpecVersion == 0 && input.VerificationVersion == 0 ||
		input.SpecVersion == 0 && len(input.Divides) != 0 || input.VerificationVersion == 0 && len(input.Carries) != 0 {
		writeError(w, r, apicode.ArtifactInput, "Give at least one positive document version. If you give a map, also give the version of the document it describes.")
		return
	}
	recorded, err := bearerSessionActor(r, actor, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	answer, refusal, err := s.takeParentApproval(r.Context(), r.PathValue("key"), deref(actor.Project), recorded, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refusal != "" {
		writeError(w, r, apicode.ParentApprovalNeedsPerson, refusal)
		return
	}
	status := http.StatusOK
	if answer.created {
		status = http.StatusCreated
	}
	WriteJSON(w, status, answer)
}

func (s *server) takeParentApproval(ctx context.Context, key, project string, actor model.Actor, input parentApprovalInput) (parentApprovalResponse, string, error) {
	var response parentApprovalResponse
	tx, err := s.begin(ctx)
	if err != nil {
		return response, "", err
	}
	defer tx.Rollback(ctx)
	owner := issueOwner(key)
	parent, err := lockParentApprover(ctx, tx, key, project, actor.ID)
	if err != nil {
		return response, "", err
	}
	if err := s.requireOpenOwner(ctx, tx, owner); err != nil {
		return response, "", err
	}
	ctx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()

	var specID *string
	if err := tx.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), key).Scan(&specID); err != nil {
		return response, "", err
	}
	var documents []parentApprovalDocument
	var refusal string
	var refused parentApprovalDocument
	for _, target := range []struct {
		kind, refName string
		version       int
		links         map[string]string
	}{
		{"requirement", "spec", input.SpecVersion, input.Divides},
		{"check", "", input.VerificationVersion, input.Carries},
	} {
		if target.version == 0 {
			continue
		}
		var childDoc, parentDoc model.Artifact
		if target.kind == "requirement" {
			childDoc, err = parentApprovalSpec(ctx, tx, key)
			if err == nil {
				parentDoc, err = parentApprovalSpec(ctx, tx, parent)
			}
		} else {
			childDoc, _, err = s.verificationDocument(ctx, tx, key, "")
			if err == nil {
				parentDoc, _, err = s.verificationDocument(ctx, tx, parent, "")
			}
		}
		if err != nil {
			return response, "", err
		}
		if childDoc.ID == "" || childDoc.Kind != "doc" || childDoc.DeletedAt != nil {
			return response, "", errorf(apicode.ArtifactNotFound, "The child has no document for the named %s version.", target.kind)
		}
		latest, err := settledVersionNumber(ctx, tx, childDoc.ID)
		if err != nil {
			return response, "", err
		}
		if latest != target.version {
			return response, "", errorf(apicode.ReviewVersionMoved, "Read the current version %d of %s before you review it.", latest, childDoc.Name)
		}
		documents = append(documents, parentApprovalDocument{artifact: childDoc, version: target.version})
		if refusal != "" {
			continue
		}
		standing, err := readDesignReviewAt(ctx, tx, childDoc.ID, target.version)
		if err != nil {
			return response, "", err
		}
		if standing != nil {
			if standing.State == "changes_requested" {
				refusal = fmt.Sprintf("A person requested changes to version %d of %s. A person must approve this version.", target.version, childDoc.Name)
				refused = documents[len(documents)-1]
			} else {
				documents[len(documents)-1].existing = standing
			}
			continue
		}
		refName := target.refName
		if refName == "" {
			refName = parentDoc.Slug
		}
		verdict, err := s.judgeParentDocument(ctx, tx, parent, target.kind, refName, parentDoc, childDoc, target.version, target.links)
		if err != nil {
			return response, "", err
		}
		refusal = verdict.refusal
		if refusal != "" {
			refused = documents[len(documents)-1]
		}
		documents[len(documents)-1].reason = verdict.reason
	}
	if refusal != "" {
		return response, fmt.Sprintf("%s (document %s) v%d: %s", refused.artifact.Name, refused.artifact.ID, refused.version, refusal), nil
	}
	named := make([]model.AskApprovalDocument, len(documents))
	for i, document := range documents {
		named[i] = document.named()
	}
	if _, err := s.deps.SpecForm.refuseSpecForm(ctx, tx, named, specform.ActApproval); err != nil {
		return response, "", err
	}
	response.Reviews = make([]model.ArtifactReview, len(documents))
	eventSlots := make([]model.Event, len(documents))
	for i, document := range documents {
		if document.existing != nil {
			response.Reviews[i] = *document.existing
			continue
		}
		response.created = true
		if err := ledger.PlanParentReview(ctx, s.deps.Events, document.artifact, document.version, parent, actor, document.reason, func(review model.ArtifactReview, event model.Event) {
			response.Reviews[i], eventSlots[i] = review, event
		}); err != nil {
			return parentApprovalResponse{}, "", err
		}
	}
	answered := make(map[string]bool, len(documents))
	for _, document := range documents {
		open, err := docs.OpenApprovalAsk(ctx, tx, document.artifact.ID)
		if err != nil {
			return parentApprovalResponse{}, "", err
		}
		if open == nil || answered[open.ID] {
			continue
		}
		answered[open.ID] = true
		if err := docs.AnswerSatisfiedApproval(ctx, tx, s.deps.Events, open, actor, deref(specID), s.deps.Origins); err != nil {
			return parentApprovalResponse{}, "", err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return parentApprovalResponse{}, "", err
	}
	s.publish(ctx, slices.DeleteFunc(eventSlots, func(event model.Event) bool { return event.Type == "" })...)
	return response, "", nil
}

func lockParentApprover(ctx context.Context, tx pgx.Tx, key, callerProject, session string) (string, error) {
	forbidden := errorf(apicode.ParentApproverRequired, "Only the session that holds the child's parent architect claim can approve it.")
	var parent *string
	if err := tx.QueryRow(ctx, `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errorf(apicode.IssueNotFound, "No issue %s.", key)
		}
		return "", err
	}
	if parent == nil {
		return "", forbidden
	}
	var stillParent, private bool
	var project, claim string
	if err := store.LockOwnersAndRead(ctx, tx, []store.Owner{store.IssueOwner(key), store.IssueOwner(*parent)}, `
		select c.parent_key is not distinct from p.key, p.project_key, projects.visibility = 'private', coalesce(h.claim, '')
		from issues c join issues p on p.key = $2 join projects on projects.key = p.project_key
		left join issue_role_session_holders h on h.issue_key = p.key and h.session = $3
			and h.role = 'architect' and h.daemon_proven
		where c.key = $1
	`, []any{key, *parent, session}, &stillParent, &project, &private, &claim); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", forbidden
		}
		return "", err
	}
	_, issue, agent, proved := legionclaim.CutClaimToken(claim)
	if !stillParent || !proved || issue != *parent || agent != "architect" ||
		!access.CredentialCovers(access.Credential{Listed: []string{callerProject}}, project, private) {
		return "", forbidden
	}
	return *parent, nil
}

func parentApprovalSpec(ctx context.Context, q queryer, issue string) (model.Artifact, error) {
	var id *string
	if err := q.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), issue).Scan(&id); err != nil || id == nil {
		return model.Artifact{}, err
	}
	return artifactMetadata(ctx, q, *id)
}

type parentDocumentVerdict struct {
	reason, refusal string
}

func (s *server) judgeParentDocument(ctx context.Context, q queryer, parent, kind, refName string,
	parentDoc, childDoc model.Artifact, version int, links map[string]string) (parentDocumentVerdict, error) {
	current, err := s.parentApprovalBlocks(ctx, q, childDoc.ID, version, kind)
	if err != nil {
		return parentDocumentVerdict{}, err
	}
	previous, targets := map[string]*pmdoc.Node(nil), map[string]*pmdoc.Node(nil)
	var approvedParent int
	if parentDoc.ID != "" && parentDoc.Kind == "doc" && parentDoc.DeletedAt == nil {
		if approvedParent, err = readParentApprovalBasis(ctx, q, parentDoc.ID, false); err != nil {
			return parentDocumentVerdict{}, err
		}
		if targets, err = s.parentApprovalBlocks(ctx, q, parentDoc.ID, approvedParent, kind); err != nil {
			return parentDocumentVerdict{}, err
		}
	}
	// A withdrawal ends the basis for scope. It does not authorize weakening its checks.
	prior, err := readParentApprovalBasis(ctx, q, childDoc.ID, kind == "check")
	if err != nil {
		return parentDocumentVerdict{}, err
	}
	if previous, err = s.parentApprovalBlocks(ctx, q, childDoc.ID, prior, kind); err != nil {
		return parentDocumentVerdict{}, err
	}
	refuse := func(format string, args ...any) (parentDocumentVerdict, error) {
		return parentDocumentVerdict{refusal: fmt.Sprintf(format, args...) + " A person must approve this version."}, nil
	}
	if kind == "requirement" && len(current) == 0 {
		return refuse("The child spec has no requirement block to link to an approved parent requirement.")
	}
	for _, id := range slices.Sorted(maps.Keys(previous)) {
		now := current[id]
		if now == nil {
			return refuse("The new version removes the approved %s %q.", kind, id)
		}
		if kind == "check" && !now.Equal(previous[id]) {
			return refuse("The new version changes the approved check %q.", id)
		}
	}
	var audit strings.Builder
	fmt.Fprintf(&audit, "Approved by the architect of dispatch://%s.", parent)
	relation := "carries"
	if kind == "requirement" {
		relation = "divides"
	}
	for _, id := range slices.Sorted(maps.Keys(links)) {
		ref, ok := text.ParseRef(links[id], s.deps.Origins)
		if !ok || ref.Kind != "block" || ref.Item != "" || ref.IssueKey != parent ||
			ref.ID != refName || ref.Pin != 0 && ref.Pin != approvedParent || targets[ref.Block] == nil {
			return refuse("The %s %q does not name an approved parent %s.", kind, id, kind)
		}
		if current[id] == nil || kind == "check" && !current[id].Equal(targets[ref.Block]) {
			return refuse("The child does not keep the mapped parent %s %q unchanged.", kind, id)
		}
		ref.Pin = approvedParent
		pinned, _ := text.FormatBlockRef(ref)
		fmt.Fprintf(&audit, "\n\n- %q %s %s", id, relation, pinned)
	}
	if kind == "requirement" {
		for _, id := range slices.Sorted(maps.Keys(current)) {
			if links[id] == "" && (previous[id] == nil || !current[id].Equal(previous[id])) {
				return refuse("The changed requirement %q names no approved parent requirement.", id)
			}
		}
	} else {
		for _, id := range slices.Sorted(maps.Keys(current)) {
			if targets[id] != nil && links[id] == "" && previous[id] == nil {
				return refuse("The child check %q has the same ID as a parent check. Name the check it carries.", id)
			}
		}
	}
	return parentDocumentVerdict{reason: audit.String()}, nil
}

func (s *server) parentApprovalBlocks(ctx context.Context, q queryer, id string, version int, kind string) (map[string]*pmdoc.Node, error) {
	if version == 0 {
		return nil, nil
	}
	var markdown *string
	stored := versions.Stored{Number: version}
	if err := q.QueryRow(ctx, `select `+versions.TextOf("v")+`, coalesce(`+versions.SchemaVersionOf("v")+`, 0)
		from artifact_versions v where v.artifact_id = $1 and v.number = $2`, id, version).
		Scan(&markdown, &stored.SchemaVersion); err != nil {
		return nil, err
	}
	if markdown == nil {
		return nil, fmt.Errorf("document %s version %d has no Markdown", id, version)
	}
	stored.Text = *markdown
	tree, err := docs.ReadStoredVersion(stored)
	if err != nil {
		return nil, fmt.Errorf("read approved blocks of document %s version %d: %w", id, version, err)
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
		return nil, errorf(apicode.ArtifactInput, "Each %s needs a distinct block ID.", kind)
	}
	return blocks, nil
}

func readParentApprovalBasis(ctx context.Context, q queryer, artifactID string, protectChecks bool) (int, error) {
	var version int
	if protectChecks {
		err := q.QueryRow(ctx, `select coalesce(max(version), 0) from artifact_reviews
			where artifact_id = $1 and `+docs.HistoricalDesignReviewSQL, artifactID).Scan(&version)
		return version, err
	}
	err := q.QueryRow(ctx, `
		select coalesce((
			select version from (
				select distinct on (version) version, state from artifact_reviews
				where artifact_id = $1 and `+docs.DesignReviewAuthoritySQL+`
				order by version, `+docs.ReviewOrder+`
			) latest where state = 'approved'
			order by version desc limit 1
		), 0)`, artifactID).Scan(&version)
	return version, err
}

func readDesignReviewAt(ctx context.Context, q queryer, artifactID string, version int) (*model.ArtifactReview, error) {
	review, err := docs.ScanReview(q.QueryRow(ctx, `select `+docs.ReviewColumns+`
		from artifact_reviews where artifact_id = $1 and version = $2 and `+docs.DesignReviewAuthoritySQL+`
		order by `+docs.ReviewOrder+` limit 1`, artifactID, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &review, err
}
