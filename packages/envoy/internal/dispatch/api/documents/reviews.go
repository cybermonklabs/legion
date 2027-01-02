package documents

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) loadReviews(ctx context.Context, q core.Queryer, artifactID string) ([]model.ArtifactReview, error) {
	rows, err := q.Query(ctx, `select `+docs.ReviewColumns+` from artifact_reviews where artifact_id = $1 order by `+docs.ReviewOrder, artifactID)
	if err != nil {
		return nil, err
	}
	reviews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArtifactReview, error) { return docs.ScanReview(row) })
	if err != nil {
		return nil, err
	}
	if reviews == nil {
		reviews = []model.ArtifactReview{}
	}
	return reviews, nil
}

func (s *Server) listArtifactReviews(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := artifactReviewReads(reviews, reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, reads)
}

type createArtifactReviewInput struct {
	Actor  *model.Actor `json:"actor"`
	State  string       `json:"state" required:"true"`
	Reason *string      `json:"reason"`
}

func (s *Server) createArtifactReview(w http.ResponseWriter, r *http.Request) {
	s.recordArtifactReview(w, r, false)
}

func (s *Server) createArtifactVersionReview(w http.ResponseWriter, r *http.Request) {
	s.recordArtifactReview(w, r, true)
}

func (s *Server) recordArtifactReview(w http.ResponseWriter, r *http.Request, versioned bool) {
	var input createArtifactReviewInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	var readVersion *int
	if versioned {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || number < 1 {
			core.WriteError(w, r, apicode.InvalidReview, "version must name a version of the document, 1 or more")
			return
		}
		readVersion = &number
	}
	s.recordReview(w, r, actor, input, readVersion, nil)
}

func (s *Server) recordReview(w http.ResponseWriter, r *http.Request, actor model.Actor, input createArtifactReviewInput, readVersion *int, readDocuments []model.AskApprovalDocument) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.recordReview(w, r, actor, input, readVersion, readDocuments)
	}) {
		return
	}
	state := strings.TrimSpace(input.State)
	if state != "approved" && state != "changes_requested" {
		core.WriteError(w, r, apicode.InvalidReview, "state must be approved or changes_requested")
		return
	}
	var reason *string
	if input.Reason != nil {
		if trimmed := strings.TrimSpace(pmdoc.LineFeeds(*input.Reason)); trimmed != "" {
			reason = &trimmed
		}
	}
	if state == "changes_requested" && reason == nil {
		core.WriteError(w, r, apicode.ReasonRequired, "requesting changes requires a reason")
		return
	}
	if reason != nil {
		if length := text.Units16(*reason); length > contracts.DispatchEventBodyMax {
			core.CapExceeded(w, r, "reason", length, contracts.DispatchEventBodyMax)
			return
		}
	}
	var artifact model.Artifact
	var lock store.OwnerLock
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if artifact, err = documentkit.Of(s.Server).LoadArtifactRowForRequest(ctx, tx, r); err != nil {
			return err
		}
		if artifact.Kind != "doc" {
			return core.Errorf(apicode.NotDocument, "only documents are reviewed")
		}
		lock, _, err = core.HoldOwnerForWrite(ctx, tx, core.OwnerForArtifact(artifact), core.RefusedWhenClosed)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	version, err := documentkit.SettledVersionNumber(r.Context(), tx, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if version == 0 {
		core.WriteError(w, r, apicode.NoVersion, "the document has no settled version to review yet")
		return
	}
	open, err := asks.OpenRequest(r.Context(), ledger.Asks, lock, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var request *model.AskApproval
	if open != nil {
		request = open.Approval
	}
	reviewed, named := core.ReviewedDocument(artifact.ID, artifact.Name, version, request)
	if !named {
		s.WriteHandlerError(w, r, fmt.Errorf("the open approval request %s names no entry for the document %s it was found by", open.ID, artifact.ID))
		return
	}
	recorded := reviewed.Version
	if readVersion != nil && *readVersion != recorded {
		core.WriteError(w, r, apicode.ReviewVersionMoved, fmt.Sprintf(
			"the review would record version %d of %s, not version %d: read version %d and review it",
			recorded, artifact.Name, *readVersion, recorded))
		return
	}
	requested := core.ReviewedDocuments(request)
	if readDocuments != nil && !sameReadDocuments(requested, readDocuments) {
		core.WriteError(w, r, apicode.ReviewVersionMoved, fmt.Sprintf(
			"the review would record %s, not %s: read the document again and review it",
			documentVersionWords(requested), documentVersionWords(readDocuments)))
		return
	}
	appended := []*model.Event{}
	var askID *string
	var dismissed asking.Dismissal
	if open != nil {
		selected := docs.ApprovalOptionApprove
		if state == "changes_requested" {
			selected = docs.ApprovalOptionRequestChanges
		}
		answered, event, err := conversationkit.Of(s.Server).AskUses().AnswerRequest(documentCtx, tx, ledger, open.ID, []string{selected}, reason, actor, &dismissed)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
		askID = &answered.ID
	}
	review, reviewEvents, err := documentkit.Of(s.Server).QueueApprovalReviews(documentCtx, tx, ledger, artifact, request, reviewed, state, actor, reason, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended = append(appended, reviewEvents...)
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	dismissed.Note(r.Context())
	s.PublishAt(r.Context(), ledger.CommittedAt(), core.AppendedEvents(appended...)...)
	if reason != nil {
		graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), artifact.ID, *reason)
	}
	routing.WriteJSON(w, http.StatusCreated, *review)
}

func sameReadDocuments(requested, read []model.AskApprovalDocument) bool {
	named := func(documents []model.AskApprovalDocument) map[string]model.AskApprovalDocument {
		held := make(map[string]model.AskApprovalDocument, len(documents))
		for _, document := range documents {
			held[document.ArtifactID] = model.AskApprovalDocument{Name: document.Name, Version: document.Version}
		}
		return held
	}
	return len(requested) == len(read) && maps.Equal(named(requested), named(read))
}

func documentVersionWords(documents []model.AskApprovalDocument) string {
	if len(documents) == 0 {
		return "no other document"
	}
	words := make([]string, len(documents))
	for at, document := range documents {
		words[at] = fmt.Sprintf("%s version %d", document.Name, document.Version)
	}
	return strings.Join(words, " and ")
}

type ApprovalRequestInput struct {
	Actor               *model.Actor `json:"actor"`
	Summary             *string      `json:"summary" description:"The summary, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	IncludeVerification bool         `json:"include_verification"`
}

type approvalRequestResponse struct {
	Ask            *displaymodel.ShapedAsk               `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
	IndexOwed      *displaymodel.IndexOwed               `json:"index_owed,omitempty"`
	SpecForm       *core.SpecFormSummary                 `json:"spec_form,omitempty"`
}

func (s *Server) requestArtifactApproval(w http.ResponseWriter, r *http.Request) {
	var input ApprovalRequestInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	if status, answer, ok := s.RequestApproval(w, r, input, nil, nil); ok {
		routing.WriteJSON(w, status, answer)
	}
}

// RequestApproval asks a person to approve the document that r names. document is its row where the
// caller has read it already, or nil.
func (s *Server) RequestApproval(w http.ResponseWriter, r *http.Request, input ApprovalRequestInput, document *model.Artifact, readBack asking.ReadBack) (
	status int, answer approvalRequestResponse, answered bool,
) {
	if !core.DecodedWriteSchema(r) {
		type reply struct {
			status   int
			answer   approvalRequestResponse
			answered bool
		}
		made := core.UnderDecodedWriteSchema(s.Server, w, r, func(w http.ResponseWriter, r *http.Request) reply {
			status, answer, answered := s.RequestApproval(w, r, input, document, readBack)
			return reply{status, answer, answered}
		})
		return made.status, made.answer, made.answered
	}
	summary, err := ApprovalSummaryOf(input.Summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if document == nil {
		loaded, err := core.LoadArtifactRowByID(r.Context(), pool, r.PathValue("id"))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		document = &loaded
	}
	coverage := s.approvalCoverage(r.Context(), pool, actor, *document)

	var held requestedDocuments
	var waitingOnPerson string
	var formSummary *core.SpecFormSummary
	requesting, err := conversationkit.Of(s.Server).AskUses().RequestApproval(r.Context(), asking.ApprovalRequest{
		Summary: summary,
		Hold: func(ctx context.Context, tx pgx.Tx) (_ asking.Requested, err error) {
			held, err = s.holdRequestedDocuments(ctx, tx, r, input.IncludeVerification, summary)
			return held.Requested, err
		},
		Judge: func(ctx context.Context, tx pgx.Tx, open *asks.Ask, documents []model.AskApprovalDocument) (string, error) {
			var err error
			formSummary, err = docs.UnderWriteSchema(ctx, func() (*core.SpecFormSummary, error) {
				form, err := s.Deps.SpecForm.RefuseSpecForm(ctx, tx, conversationkit.TermsUnheld(), documents, specform.ActRequest)
				if err != nil {
					return nil, err
				}
				return form.SummaryFor(ctx, tx, held.artifact.ID)
			})
			if err != nil {
				return "", err
			}
			if open == nil {
				on := core.OwnerForArtifact(held.artifact)
				if waitingOnPerson, err = asks.WaitsOn(ctx, tx, asks.Ask{IssueKey: on.IssueKey, ArtifactID: on.ArtifactID}); err != nil {
					return "", err
				}
				return "", refuseUnreadApprover(ctx, tx, held, nil, waitingOnPerson)
			}
			if waitingOnPerson, err = asks.WaitsOn(ctx, tx, *open); err != nil {
				return "", err
			}
			if err := refuseUnreadApprover(ctx, tx, held, open, waitingOnPerson); err != nil {
				return "", err
			}
			facts, err := asks.FactsUnchecked(ctx, tx, open.ID)
			return facts.Turn, err
		},
		Changed: func(ctx context.Context, tx pgx.Tx, previous, current []model.AskApprovalDocument) error {
			if !held.taskSlots {
				return nil
			}
			return taskApprovalRequestChanged(ctx, tx, previous, current)
		},
	}, actor, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees, artifact := texttrees.Wanted(r), held.artifact
	answer = approvalRequestResponse{ArtifactID: artifact.ID, Version: held.Documents[0].Version,
		Coverage: coverage.gaps, CoverageUnread: coverage.unread, IndexOwed: coverage.indexOwed, SpecForm: formSummary}
	if requesting.Ask == nil {
		answer.Approval = newArtifactApprovalRead(*artifact.Approval, trees)
		return http.StatusOK, answer, true
	}
	ask := *requesting.Ask
	ask.WaitingOnPerson = waitingOnPerson
	s.PublishAt(r.Context(), requesting.CommittedAt, requesting.Events...)
	graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), ask.ID, ask.Question)
	status = http.StatusOK
	if slices.ContainsFunc(requesting.Events, func(event model.Event) bool { return event.Type != "ask.follower_added" }) {
		status = http.StatusCreated
	}
	read := texttrees.NewShapedAsk(ask.Wire(), trees)
	answer.Ask, answer.Approval = &read, newArtifactApprovalRead(approvalAfterRequest(*artifact.Approval, artifact.ID, ask), trees)
	return status, answer, true
}

func refuseUnreadApprover(ctx context.Context, tx pgx.Tx, held requestedDocuments, open *asks.Ask, person string) error {
	if held.everyoneReads || person == "" {
		return nil
	}
	err := asks.RefuseUnread(ctx, tx, asks.Ask{IssueKey: held.Owner.IssueKey, ArtifactID: held.Owner.ArtifactID, AskedOf: &person})
	if !errors.As(err, new(asks.Unread)) {
		return err
	}
	who := strconv.Quote(person) + ", whom the approval request would wait on,"
	if _, restricted := core.RestrictedPersonViewer(ctx); restricted {
		who = "the person whom the approval request would wait on"
	}
	instead := "assign the issue to somebody who can"
	switch {
	case open != nil && open.AskedOf != nil:
		instead = "hand the open request on to somebody who can"
	case held.Owner.IssueKey == nil:
		instead = "make somebody who can the project's default assignee"
	}
	return core.Errorf(apicode.AssigneeNotAllowed, "%s can't read this project: %s, then ask again", who, instead)
}

type requestedDocuments struct {
	asking.Requested
	everyoneReads bool
	artifact      model.Artifact
	// taskSlots says whether the document's issue holds a task slot. A request moves only the
	// readiness of task slots (taskApprovalRequestChanged, through workflowstore.TaskReadinessChanged),
	// so for an issue that never selected a task-form workflow the request reads nothing more.
	taskSlots bool
}

func (s *Server) holdRequestedDocuments(
	ctx context.Context, tx pgx.Tx, r *http.Request, withVerification bool, summary string,
) (requestedDocuments, error) {
	refused := func(err error) (requestedDocuments, error) { return requestedDocuments{}, err }
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(ctx, tx, r)
	if err != nil {
		return refused(err)
	}
	if err := ApprovedDocumentRefusal(artifact); err != nil {
		return refused(err)
	}
	owner := core.OwnerForArtifact(artifact)
	lock, _, err := core.HoldOwnerForWrite(ctx, tx, owner, core.RefusedWhenClosed)
	if err != nil {
		return refused(err)
	}
	documents, err := s.ApprovalRequestDocuments(ctx, tx, artifact, withVerification)
	if err != nil {
		return refused(err)
	}
	if err := RefuseLongSummary(documents, summary); err != nil {
		return refused(err)
	}
	requested := requestedDocuments{artifact: artifact, Requested: asking.Requested{
		Lock: lock, Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, Documents: documents,
		Project: artifact.Project,
	}}
	var spec *string
	batch := &pgx.Batch{}
	applyApproval := core.QueueApprovals(ctx, batch, []*model.Artifact{&requested.artifact},
		func(*model.Artifact) int { return documents[0].Version })
	batch.Queue(`select now(), `+refs.IssueSpec(`$1::text`)+`,
		exists (select 1 from workflow_task_slots where issue_key = $1::text), `+asks.EveryoneReadsSQL,
		owner.IssueKey).QueryRow(func(row pgx.Row) error {
		return row.Scan(&requested.At, &spec, &requested.taskSlots, &requested.everyoneReads)
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return refused(err)
	}
	applyApproval()
	requested.Spec = core.Deref(spec)
	requested.Approved, err = ApprovalRequestSettled(ctx, tx, documents, requested.artifact)
	return requested, err
}

func ApprovalSummaryOf(sent *string) (string, error) {
	if sent == nil {
		return "", nil
	}
	if err := asking.RefuseOverlong(*sent, "summary"); err != nil {
		return "", err
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(*sent))
	if summary == "" {
		return "", core.Errorf(apicode.SummaryInput, "summary is blank; say what the human is approving, or omit it")
	}
	return summary, nil
}

func ApprovedDocumentRefusal(artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return core.Errorf(apicode.NotDocument, "only documents can be approved")
	}
	return nil
}

func (s *Server) ApprovalRequestDocuments(ctx context.Context, q core.Queryer, artifact model.Artifact, includeVerification bool) ([]model.AskApprovalDocument, error) {
	if core.DocumentPlays(artifact, model.ArtifactRolePlan) {
		return nil, core.Errorf(apicode.PlanApprovedByReview,
			"a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v2/artifacts/{id}/plan-reviews)")
	}
	if includeVerification && !core.IsSpecDocument(artifact) {
		return nil, core.Errorf(apicode.NotSpecDocument,
			"include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone")
	}
	settled, err := documentkit.SettledVersionNumber(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if settled == 0 {
		return nil, core.Errorf(apicode.NoVersion, "the document has no settled version to approve yet")
	}
	documents := []model.AskApprovalDocument{
		{ArtifactID: artifact.ID, Name: artifact.Name, Version: settled, RequestedVersion: settled},
	}
	if includeVerification {
		verification, err := s.verificationDocumentFor(ctx, q, *artifact.IssueKey)
		if err != nil {
			return nil, err
		}
		documents = append(documents, verification)
	}
	return documents, nil
}

func approvalAfterRequest(approval model.ArtifactApproval, artifactID string, ask asks.Ask) model.ArtifactApproval {
	requester := ask.Author
	id := ask.ID
	approval.State = "awaiting"
	approval.RequestedBy = &requester
	approval.AskID = &id
	approval.WaitingOn = "human"
	if asks.AwaitsHandBack(ask.Approval.Documents) {
		approval.WaitingOn = "agent"
	}
	if len(ask.Approval.Documents) > 1 {
		approval.Documents = ask.Approval.Documents
	}
	approval.ReviewVersion = 0
	if reviewed, named := core.ReviewedDocument(artifactID, "", approval.LatestVersion, ask.Approval); named {
		approval.ReviewVersion = reviewed.Version
	}
	approval.ReviewDocuments = core.ReviewedDocuments(ask.Approval)
	return approval
}

func ApprovalRequestSettled(ctx context.Context, q core.Queryer, documents []model.AskApprovalDocument, artifact model.Artifact) (bool, error) {
	return docs.NamedDocumentsApproved(ctx, q, documents, artifact.ID,
		artifact.Approval != nil && artifact.Approval.State == "approved" && artifact.Approval.Kind == docs.ReviewKindPerson)
}

const maxApprovalVersion = 9_999_999_999

func RefuseLongSummary(documents []model.AskApprovalDocument, summary string) error {
	if summary == "" {
		return nil
	}
	longest := slices.Clone(documents)
	for index := range longest {
		longest[index].Version = maxApprovalVersion
	}
	fixed := asks.WordingUnits(asks.ApprovalQuestion(longest, ""), asking.ApprovalOptions)
	left := max(0, contracts.DispatchEventBodyMax-fixed-1)
	if length := text.Units16(summary); length > left {
		return apiform.CapExceeded("summary", length, left)
	}
	return nil
}

func (s *Server) verificationDocumentFor(ctx context.Context, q core.Queryer, issueKey string) (model.AskApprovalDocument, error) {
	const noVerification = "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
	verification, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, q, issueKey, "")
	if err != nil {
		return model.AskApprovalDocument{}, fmt.Errorf("read the issue's Verification document: %w", err)
	}
	if !held {
		return model.AskApprovalDocument{}, core.Errorf(apicode.NoVerificationDocument, "%s", noVerification)
	}
	version, err := documentkit.SettledVersionNumber(ctx, q, verification.ID)
	if err != nil {
		return model.AskApprovalDocument{}, err
	}
	if version == 0 {
		return model.AskApprovalDocument{}, core.Errorf(apicode.NoVersion,
			"%s has no settled version to approve yet", verification.Name)
	}
	return model.AskApprovalDocument{
		ArtifactID: verification.ID, Name: verification.Name, Version: version, RequestedVersion: version,
	}, nil
}

type CreatePlanReviewInput struct {
	Actor   *model.Actor `json:"actor"`
	Version int          `json:"version" required:"true"`
}

func (s *Server) createArtifactPlanReview(w http.ResponseWriter, r *http.Request) {
	var input CreatePlanReviewInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordPlanReview(w, r, input)
}

func (s *Server) recordPlanReview(w http.ResponseWriter, r *http.Request, input CreatePlanReviewInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	var artifact model.Artifact
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if artifact, err = documentkit.Of(s.Server).LoadArtifactRowForRequest(ctx, tx, r); err != nil {
			return err
		}
		if err := PlanReviewDocumentRefusal(artifact); err != nil {
			return err
		}
		return s.RequireOpenOwner(ctx, tx, core.OwnerForArtifact(artifact))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	_, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if err := PlanReviewVersionRefusal(r.Context(), tx, artifact.ID, input.Version); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var review model.ArtifactReview
	reviewEvent := new(model.Event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return ledger.QueueReview(b, s.Deps.Events, artifact, input.Version, "approved", docs.ReviewKindPlanReview,
			actor, nil, nil, func(written model.ArtifactReview, event model.Event) {
				review, *reviewEvent = written, event
			})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), *reviewEvent)
	routing.WriteJSON(w, http.StatusCreated, review)
}

func PlanReviewDocumentRefusal(artifact model.Artifact) error {
	if !core.DocumentPlays(artifact, model.ArtifactRolePlan) {
		return core.Errorf(apicode.NotPlanDocument, "only an issue's plan document (plan.md) is approved by a plan review")
	}
	if artifact.Kind != "doc" {
		stored := "a file"
		if artifact.Kind == "image" {
			stored = "an image"
		}
		return core.Errorf(apicode.NotPlanDocument,
			"%s (%s) is %s, not a document: a plan review approves a version of a document; upload its Markdown under %s to make it one",
			artifact.Name, artifact.Slug, stored, artifact.Name)
	}
	return nil
}

func PlanReviewVersionRefusal(ctx context.Context, q core.Queryer, artifactID string, version int) error {
	latest, err := documentkit.SettledVersionNumber(ctx, q, artifactID)
	if err != nil {
		return err
	}
	if latest == 0 {
		return core.Errorf(apicode.NoVersion, "the document has no settled version to review yet")
	}
	if version < 1 || version > latest {
		return core.InputErrorf("version", apicode.InvalidReview, "version must name a settled version of the plan, between 1 and %d", latest)
	}
	return nil
}
