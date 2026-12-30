package api

import (
	"context"

	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var approvalAskOptions = []model.AskOption{
	{Label: docs.ApprovalOptionApprove, Description: "Approve this version of the document."},
	{Label: docs.ApprovalOptionRequestChanges, Description: "Say what must change before it can be approved."},
}

func (s *server) loadReviews(ctx context.Context, q core.Queryer, artifactID string) ([]model.ArtifactReview, error) {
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

func (s *server) listArtifactReviews(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.LoadArtifact(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	reads := artifactReviewReads(reviews, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, reads)
}

type createArtifactReviewInput struct {
	Actor  *model.Actor `json:"actor"`
	State  string       `json:"state" required:"true"`
	Reason *string      `json:"reason"`
}

func (s *server) createArtifactReview(w http.ResponseWriter, r *http.Request) {
	s.recordArtifactReview(w, r, false)
}

func (s *server) createArtifactVersionReview(w http.ResponseWriter, r *http.Request) {
	s.recordArtifactReview(w, r, true)
}

func (s *server) recordArtifactReview(w http.ResponseWriter, r *http.Request, versioned bool) {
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

func (s *server) recordReview(w http.ResponseWriter, r *http.Request, actor model.Actor, input createArtifactReviewInput, readVersion *int, expected *approvalReviewSnapshot) {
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
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	artifact, err := s.LoadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "only documents are reviewed")
		return
	}
	if err := s.RequireOpenOwner(r.Context(), tx, core.OwnerForArtifact(artifact)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	version, err := core.SettledVersionNumber(r.Context(), tx, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if version == 0 && expected == nil {
		core.WriteError(w, r, apicode.NoVersion, "the document has no settled version to review yet")
		return
	}
	open, err := docs.OpenApprovalAsk(r.Context(), tx, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if expected != nil {
		if err := expected.check(documentCtx, tx, artifact, open); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	reviewed := model.AskApprovalDocument{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}
	var request *model.AskApproval
	if open != nil {
		request = open.Approval
		entry := request.Document(artifact.ID)
		if entry == nil {
			s.WriteHandlerError(w, r, fmt.Errorf("the open approval request %s names no entry for the document %s it was found by", open.ID, artifact.ID))
			return
		}
		reviewed = *entry
	}
	recorded := reviewed.Version
	if readVersion != nil && *readVersion != recorded {
		core.WriteError(w, r, apicode.ReviewVersionMoved, fmt.Sprintf(
			"the review would record version %d of %s, not version %d: read version %d and review it",
			recorded, artifact.Name, *readVersion, recorded))
		return
	}
	appended := []*model.Event{}
	var askID *string
	if open != nil {
		selected := docs.ApprovalOptionApprove
		if state == "changes_requested" {
			selected = docs.ApprovalOptionRequestChanges
		}
		options := core.AnswerOptions{}
		if expected != nil {
			options.ExpectedWaitingOnPerson = expected.waitingOnPerson
		}
		answered, answeredEvents, err := s.CloseAskTx(documentCtx, tx, ledger, open.ID, actor, core.AnswerTransition(actor, []string{selected}, reason, options))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = append(appended, answeredEvents...)
		askID = &answered.ID
	}
	review, reviewEvents, err := s.QueueApprovalReviews(documentCtx, tx, ledger, artifact, request, reviewed, state, actor, reason, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended = append(appended, reviewEvents...)
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), core.AppendedEvents(appended...)...)
	if reason != nil {
		s.StoreDisplayTrees(r.Context(), artifact.ID, *reason)
	}
	core.WriteJSON(w, http.StatusCreated, *review)
}

func (s *server) queueApprovalReview(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact,
	document model.AskApprovalDocument, state string, actor model.Actor, reason, askID *string, review *model.ArtifactReview,
) (*model.Event, error) {
	if err := core.TaskApprovalReviewChanged(ctx, tx, artifact.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
		return nil, err
	}
	reviewEvent := new(model.Event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return ledger.QueueReview(b, s.Deps.Events, artifact, document.Version, state, docs.ReviewKindPerson,
			actor, reason, askID, func(written model.ArtifactReview, event model.Event) {
				*review, *reviewEvent = written, event
			})
	}); err != nil {
		return nil, err
	}
	return reviewEvent, nil
}

type approvalRequestInput struct {
	Actor               *model.Actor `json:"actor"`
	Summary             *string      `json:"summary" description:"The summary, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	IncludeVerification bool         `json:"include_verification"`
}

type approvalRequestResponse struct {
	Ask            *core.ShapedAsk                       `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
	SpecForm       *core.SpecFormSummary                 `json:"spec_form,omitempty"`
}

func (s *server) requestArtifactApproval(w http.ResponseWriter, r *http.Request) {
	var input approvalRequestInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	if status, answer, ok := s.requestApproval(w, r, input, nil); ok {
		core.WriteJSON(w, status, answer)
	}
}

func (s *server) requestApproval(w http.ResponseWriter, r *http.Request, input approvalRequestInput, readBack core.AskReadBack) (
	status int, answer approvalRequestResponse, answered bool,
) {
	summary, err := approvalSummaryOf(input.Summary)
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
	coverage, coverageUnread, err := s.approvalCoverage(r.Context(), pool, actor, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	artifact, err := s.LoadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := approvedDocumentRefusal(artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	owner := core.OwnerForArtifact(artifact)
	if err := s.RequireOpenOwner(r.Context(), tx, owner); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	documents, err := s.approvalRequestDocuments(r.Context(), tx, artifact, input.IncludeVerification, core.RequestAPIVersion(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	version := documents[0].Version
	question, err := approvalQuestion(documents, summary)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := core.WantsDisplayTrees(r)
	var now time.Time
	var issueSpec *string
	// taskSlots says whether the document's issue holds a task slot. A request moves only the
	// readiness of task slots (taskApprovalRequestChanged, through workflowstore.TaskReadinessChanged),
	// so for an issue that never selected a task-form workflow the request reads nothing more.
	var taskSlots bool
	batch := &pgx.Batch{}
	applyApproval := core.QueueApprovals(r.Context(), batch, []*model.Artifact{&artifact}, core.NewestListedVersion)
	batch.Queue(`select now(), `+refs.IssueSpec(`$1::text`)+`, exists (select 1 from workflow_task_slots where issue_key = $1::text)`,
		owner.IssueKey).QueryRow(func(row pgx.Row) error { return row.Scan(&now, &issueSpec, &taskSlots) })
	if err := tx.SendBatch(r.Context(), batch).Close(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	applyApproval()
	settled, err := approvalRequestSettled(r.Context(), tx, documents, artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if settled {
		return http.StatusOK, approvalRequestResponse{Ask: nil, ArtifactID: artifact.ID, Version: version,
			Approval:       newArtifactApprovalRead(*artifact.Approval, trees),
			Coverage:       coverage,
			CoverageUnread: coverageUnread}, true
	}
	open, judged, err := openApprovalOver(r.Context(), tx, documents)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	form, err := s.Deps.SpecForm.RefuseSpecForm(r.Context(), tx, judged, specform.ActRequest)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var formSummary *core.SpecFormSummary
	if readBack == nil {
		if formSummary, err = form.SummaryFor(r.Context(), tx, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	reached, askedOf := owner, (*string)(nil)
	if open != nil {
		reached, askedOf = core.OwnerOf(open.IssueKey, open.ArtifactID), open.AskedOf
	}
	waitingOnPerson, err := core.AskWaitingOnPerson(r.Context(), tx, reached, askedOf)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ask := open
	var previous []model.AskApprovalDocument
	var appended []*model.Event
	var opened *model.Event
	approvalScope := refs.AskScopeOf(model.Ask{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, core.Deref(issueSpec))
	if open != nil {
		previous = slices.Clone(open.Approval.Documents)
		if appended, err = s.renewApprovalAsk(documentCtx, tx, ledger, open, actor, documents, summary, now, approvalScope); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else {
		if ask, opened, err = s.openApprovalAsk(documentCtx, tx, ledger, owner, artifact, actor, documents, question, now, approvalScope); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = []*model.Event{opened}
	}
	if taskSlots {
		if err := taskApprovalRequestChanged(r.Context(), tx, previous, ask.Approval.Documents); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	ask.WaitingOnPerson = waitingOnPerson
	approval := approvalAfterRequest(*artifact.Approval, *ask)
	if err := readBack.Commit(r.Context(), ledger, ask.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if opened != nil {
		ask.OpenedEventID = &opened.ID
	}
	s.Publish(r.Context(), core.AppendedEvents(appended...)...)
	if ask != nil {
		s.StoreDisplayTrees(r.Context(), ask.ID, ask.Question)
	}
	status = http.StatusOK
	for _, event := range appended {
		if event.Type != "ask.follower_added" {
			status = http.StatusCreated
			break
		}
	}
	var askAnswer *core.ShapedAsk
	if ask != nil {
		read := core.NewShapedAsk(*ask, trees)
		askAnswer = &read
	}
	return status, approvalRequestResponse{Ask: askAnswer, ArtifactID: artifact.ID, Version: version,
		Approval:       newArtifactApprovalRead(approval, trees),
		Coverage:       coverage,
		CoverageUnread: coverageUnread,
		SpecForm:       formSummary}, true
}

func approvalSummaryOf(sent *string) (string, error) {
	if sent == nil {
		return "", nil
	}
	if err := core.ValidateAskInputLength(*sent, "summary"); err != nil {
		return "", err
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(*sent))
	if summary == "" {
		return "", core.Errorf(apicode.SummaryInput, "summary is blank; say what the human is approving, or omit it")
	}
	return summary, nil
}

func approvedDocumentRefusal(artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return core.Errorf(apicode.NotDocument, "only documents can be approved")
	}
	return nil
}

func (s *server) approvalRequestDocuments(ctx context.Context, q core.Queryer, artifact model.Artifact, includeVerification bool, version core.ApiVersion) ([]model.AskApprovalDocument, error) {
	if core.DocumentPlays(artifact, model.ArtifactRolePlan) {
		return nil, core.Errorf(apicode.PlanApprovedByReview,
			"a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST %s/artifacts/{id}/plan-reviews)",
			core.VersionPrefix(version))
	}
	if includeVerification && !core.IsSpecDocument(artifact) {
		return nil, core.Errorf(apicode.NotSpecDocument,
			"include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone")
	}
	settled, err := core.SettledVersionNumber(ctx, q, artifact.ID)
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

func approvalAfterRequest(approval model.ArtifactApproval, ask model.Ask) model.ArtifactApproval {
	requester := ask.Author
	id := ask.ID
	approval.State = "awaiting"
	approval.RequestedBy = &requester
	approval.AskID = &id
	approval.WaitingOn = "human"
	for _, document := range ask.Approval.Documents {
		if document.RequestedVersion < document.Version {
			approval.WaitingOn = "agent"
			break
		}
	}
	return approval
}

func (s *server) openApprovalAsk(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	owner core.Owner,
	artifact model.Artifact,
	actor model.Actor,
	documents []model.AskApprovalDocument,
	question string,
	createdAt time.Time,
	scope string,
) (*model.Ask, *model.Event, error) {
	rowID := uuid.NewString()
	approval := &model.AskApproval{Documents: documents}
	approved, err := docs.LatestApprovedReview(ctx, tx, artifact.ID)
	if err != nil {
		return nil, nil, err
	}
	if approved != nil {
		approval.Approved = &model.AskApprovalApproved{
			Version: approved.Version, CarriesVersion: approved.CarriesVersion,
			At: core.TimestampValue(approved.CreatedAt), By: approved.Actor,
		}
	}
	ask := model.Ask{
		ID:         rowID,
		IssueKey:   owner.IssueKey,
		ArtifactID: owner.ArtifactID,
		Author:     actor,
		Kind:       "approval",
		Question:   question,
		Options:    approvalAskOptions,
		Multiple:   false,
		Urgency:    "high",
		Anchor:     nil,
		State:      "open",
		CreatedAt:  createdAt,
		Approval:   approval,
	}
	options, err := core.EncodeJSON(ask.Options)
	if err != nil {
		return nil, nil, err
	}
	author, err := core.EncodeJSON(actor)
	if err != nil {
		return nil, nil, err
	}
	encodedApproval, err := docs.EncodeApproval(ask.Approval)
	if err != nil {
		return nil, nil, err
	}
	project, parties := graphstore.SessionScope(artifact.Project, core.Deref(artifact.SessionID))
	places, err := graphstore.ReadAskPlaces(ctx, tx, nil, owner.ArtifactID, nil)
	if err != nil {
		return nil, nil, err
	}
	nodes, facts, marked := graphstore.AskFacts(ask.ID, project, parties, actor, ask.CreatedAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	askNode := graphstore.PlanUncaused(nodes, facts)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, askNode)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	nodeKind, nodeAddress := graphstore.AskRowNode(ask.ID, marked)
	if err := core.QueueExec(ledger, `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, approval, created_at, node_kind, node_address)
		values ($1, $2, $3, $4, $5, $6, false, 'high', null, 'approval', $7, $8, $9, $10)
	`, ask.ID, owner.IssueKey, owner.ArtifactID, author, ask.Question, options, encodedApproval, ask.CreatedAt, nodeKind, nodeAddress); err != nil {
		return nil, nil, err
	}
	askChanges, err := s.QueueNewAskReferences(ctx, tx, ledger, ask)
	if err != nil {
		return nil, nil, err
	}
	event, err := s.QueueLoggedEvent(ledger, owner.Event(
		"ask.opened", actor, model.NewAskEventPayload(ask, askChanges, scope),
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		return nil, nil, err
	}
	follow := asks.PlanFollowNewAsk(ask.ID, actor, ask.CreatedAt)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, askNode, graphstore.LatestEvent)
		_, err := follow.Queue(b, graphstore.LatestEvent)
		return err
	}); err != nil {
		return nil, nil, err
	}
	return &ask, event, nil
}

func (s *server) renewApprovalAsk(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	open *model.Ask,
	actor model.Actor,
	documents []model.AskApprovalDocument,
	summary string,
	now time.Time,
	scope string,
) ([]*model.Event, error) {
	renewal, err := readApprovalRenewal(ctx, tx, open, documents, summary)
	if err != nil {
		return nil, err
	}
	var appended []*model.Event
	if renewal.waitingOn == "agent" {
		if renewal.changed {
			if err := docs.RewriteApprovalAsk(ctx, tx, s.Deps.Events, open, actor, renewal.documents, renewal.summary, s.Deps.Origins); err != nil {
				return nil, err
			}
		}
		handedBack, err := s.handBackApprovalAsk(ledger, open, actor, scope)
		if err != nil {
			return nil, err
		}
		appended = append(appended, handedBack)
	}
	follow, err := asks.PlanFollowAuthor(ctx, tx, open.ID, actor, now)
	if err != nil {
		return nil, err
	}
	followCause := graphstore.NoEvent
	if len(appended) > 0 {
		followCause = graphstore.LatestEvent
	}
	var held graphstore.Uncaused
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		held, err = follow.Queue(b, followCause)
		return err
	}); err != nil {
		return nil, err
	}
	heldCause := followCause
	if len(appended) == 0 && follow.Added {
		followed, err := s.QueueEvent(ledger, core.OwnerOf(open.IssueKey, open.ArtifactID).Event(
			"ask.follower_added", actor, model.AskFollowerEventPayload{AskID: open.ID, SessionID: actor.ID, By: actor, ScopeArtifactID: scope},
		))
		if err != nil {
			return nil, err
		}
		appended = append(appended, followed)
		heldCause = graphstore.LatestEvent
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, held, heldCause)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.AttachOpenedEventIDs(ctx, tx, []*model.Ask{open}); err != nil {
		return nil, err
	}
	return appended, nil
}

func approvalRequestSettled(ctx context.Context, q core.Queryer, documents []model.AskApprovalDocument, artifact model.Artifact) (bool, error) {
	return docs.NamedDocumentsApproved(ctx, q, documents, artifact.ID,
		artifact.Approval != nil && artifact.Approval.State == "approved" && artifact.Approval.Kind == docs.ReviewKindPerson)
}

func openApprovalOver(ctx context.Context, q core.Queryer, documents []model.AskApprovalDocument) (*model.Ask, []model.AskApprovalDocument, error) {
	named := make([]string, 0, len(documents))
	for _, document := range documents {
		named = append(named, document.ArtifactID)
	}
	open, err := docs.OpenApprovalAskForDocuments(ctx, q, named)
	if err != nil || open == nil {
		return open, documents, err
	}
	return open, renewedApprovalDocuments(open.Approval.Documents, documents), nil
}

func renewedApprovalDocuments(open, requested []model.AskApprovalDocument) []model.AskApprovalDocument {
	renewed := slices.Clone(open)
	for _, document := range requested {
		if !slices.ContainsFunc(renewed, func(named model.AskApprovalDocument) bool {
			return named.ArtifactID == document.ArtifactID
		}) {
			renewed = append(renewed, document)
		}
	}
	return renewed
}

type approvalRenewal struct {
	summary   string
	documents []model.AskApprovalDocument
	changed   bool
	waitingOn string
}

func readApprovalRenewal(ctx context.Context, q core.Queryer, open *model.Ask, documents []model.AskApprovalDocument, summary string) (approvalRenewal, error) {
	openSummary, err := docs.ApprovalAskSummary(*open)
	if err != nil {
		return approvalRenewal{}, err
	}
	openSummary = pmdoc.LineFeeds(openSummary)
	if summary == "" {
		summary = openSummary
	}
	renewed := renewedApprovalDocuments(open.Approval.Documents, documents)
	waitingOn, err := askWaitingOn(ctx, q, open.ID)
	if err != nil {
		return approvalRenewal{}, err
	}
	changed := summary != openSummary || len(renewed) != len(open.Approval.Documents)
	if waitingOn == "human" && changed {
		return approvalRenewal{}, core.Errorf(apicode.ApprovalWaitsOnHuman,
			"the approval request already waits on the human, asking %q, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary",
			open.Question)
	}
	return approvalRenewal{summary: summary, documents: renewed, changed: changed, waitingOn: waitingOn}, nil
}

func (s *server) handBackApprovalAsk(ledger *docs.Ledger, ask *model.Ask, actor model.Actor, scope string) (*model.Event, error) {
	for index := range ask.Approval.Documents {
		ask.Approval.Documents[index].RequestedVersion = ask.Approval.Documents[index].Version
	}
	approval, err := docs.EncodeApproval(ask.Approval)
	if err != nil {
		return nil, err
	}
	if err := core.QueueExec(ledger, `
		update asks a
		set approval = $2, handed_back_reply_id = (select lr.id from (`+inboxsql.NewestReply+`) lr)
		where a.id = $1
	`, ask.ID, approval); err != nil {
		return nil, err
	}
	return s.QueueEvent(ledger, core.OwnerOf(ask.IssueKey, ask.ArtifactID).Event(
		"ask.handed_back", actor, model.NewAskEventPayload(*ask, model.ReferenceChanges{}, scope),
	))
}

const maxApprovalVersion = 9_999_999_999

func approvalQuestion(documents []model.AskApprovalDocument, summary string) (string, error) {
	question := docs.ApprovalQuestion(documents, summary)
	if summary == "" {
		return question, nil
	}
	longest := slices.Clone(documents)
	for index := range longest {
		longest[index].Version = maxApprovalVersion
	}
	fixed := docs.AskWordingUnits(docs.ApprovalQuestion(longest, ""), approvalAskOptions)
	left := max(0, contracts.DispatchEventBodyMax-fixed-1)
	if length := text.Units16(summary); length > left {
		return "", core.CapExceededError("summary", length, left)
	}
	return question, nil
}

func (s *server) verificationDocumentFor(ctx context.Context, q core.Queryer, issueKey string) (model.AskApprovalDocument, error) {
	const noVerification = "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
	verification, held, err := s.VerificationDocument(ctx, q, issueKey, "")
	if err != nil {
		return model.AskApprovalDocument{}, fmt.Errorf("read the issue's Verification document: %w", err)
	}
	if !held {
		return model.AskApprovalDocument{}, core.Errorf(apicode.NoVerificationDocument, "%s", noVerification)
	}
	version, err := core.SettledVersionNumber(ctx, q, verification.ID)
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

type createPlanReviewInput struct {
	Actor   *model.Actor `json:"actor"`
	Version int          `json:"version" required:"true"`
}

func (s *server) createArtifactPlanReview(w http.ResponseWriter, r *http.Request) {
	var input createPlanReviewInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordPlanReview(w, r, input)
}

func (s *server) recordPlanReview(w http.ResponseWriter, r *http.Request, input createPlanReviewInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	_, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	artifact, err := s.LoadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := planReviewDocumentRefusal(artifact); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.RequireOpenOwner(r.Context(), tx, core.OwnerForArtifact(artifact)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := planReviewVersionRefusal(r.Context(), tx, artifact.ID, input.Version); err != nil {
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
	s.Publish(r.Context(), *reviewEvent)
	core.WriteJSON(w, http.StatusCreated, review)
}

func planReviewDocumentRefusal(artifact model.Artifact) error {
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

func planReviewVersionRefusal(ctx context.Context, q core.Queryer, artifactID string, version int) error {
	latest, err := core.SettledVersionNumber(ctx, q, artifactID)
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
