package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func latestVersionNumber(ctx context.Context, q queryer, artifactID string) (*int, error) {
	var latest *int
	if err := q.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&latest); err != nil {
		return nil, fmt.Errorf("latest artifact version: %w", err)
	}
	return latest, nil
}

func settledVersionNumber(ctx context.Context, q queryer, artifactID string) (int, error) {
	latest, err := latestVersionNumber(ctx, q, artifactID)
	if err != nil || latest == nil {
		return 0, err
	}
	return *latest, nil
}

func versionOfText(ctx context.Context, q queryer, artifactID, markdown string) (version *int, unsettled bool, err error) {
	return scanVersionOfText(q.QueryRow(ctx, versionOfTextStatement, artifactID, markdown))
}

const versionOfTextStatement = versions.MatchStatement

func scanVersionOfText(row pgx.Row) (version *int, unsettled bool, err error) {
	var matched, latest *int
	if err := row.Scan(&matched, &latest); err != nil {
		return nil, false, fmt.Errorf("read the version of the document's text: %w", err)
	}
	if matched != nil {
		return matched, false, nil
	}
	return latest, true, nil
}

func (s *server) loadReviews(ctx context.Context, q queryer, artifactID string) ([]model.ArtifactReview, error) {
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

const latestReviewsSelect = `
		select distinct on (artifact_id) ` + docs.ReviewColumns + `
		from artifact_reviews where artifact_id = any(`

const latestReviewsOrder = `) and ` + docs.CurrentReviewAuthoritySQL + `
		order by artifact_id, ` + docs.ReviewOrder + `
	`

const latestReviewsStatement = latestReviewsSelect + `$1::uuid[]` + latestReviewsOrder

var (
	openApprovalAsksStatement      = inboxsql.OpenApprovalAsksFor(`$1::text[]`)
	openApprovalAsksAtCutStatement = inboxsql.OpenApprovalAsksAtCutFor(`$1::text[]`)
)

type openApprovalRequest struct {
	id               string
	author           model.Actor
	waitingOn        string
	documents        []model.AskApprovalDocument
	documentsUnknown bool
}

func approvalTargets(artifacts []*model.Artifact) []string {
	ids := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		if artifact.Kind == "doc" {
			ids = append(ids, artifact.ID)
		}
	}
	return ids
}

func scanLatestReviews(rows pgx.Rows, latestReviews map[string]model.ArtifactReview) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load latest reviews: %w", err)
	}
	for rows.Next() {
		review, err := docs.ScanReview(rows)
		if err != nil {
			return err
		}
		latestReviews[review.ArtifactID] = review
	}
	return rows.Err()
}

func scanOpenApprovalRequests(rows pgx.Rows, requests map[string]openApprovalRequest) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load open approval asks: %w", err)
	}
	for rows.Next() {
		artifactID, request, err := scanOpenApprovalRequest(rows)
		if err != nil {
			return err
		}
		requests[artifactID] = request
	}
	return rows.Err()
}

func scanOpenApprovalRequest(row pgx.Row) (string, openApprovalRequest, error) {
	var id, artifactID, waitingOn string
	var author, documents []byte
	if err := row.Scan(&id, &author, &artifactID, &documents, &waitingOn); err != nil {
		return "", openApprovalRequest{}, err
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return "", openApprovalRequest{}, fmt.Errorf("decode approval ask author: %w", err)
	}
	request := openApprovalRequest{id: id, author: actor, waitingOn: waitingOn, documentsUnknown: documents == nil}
	var named []model.AskApprovalDocument
	if documents != nil {
		if err := json.Unmarshal(documents, &named); err != nil {
			return "", openApprovalRequest{}, fmt.Errorf("decode approval ask documents: %w", err)
		}
	}
	if len(named) > 1 {
		request.documents = named
	}
	return artifactID, request, nil
}

type approvalFacts struct {
	reviews  map[string]model.ArtifactReview
	requests map[string]openApprovalRequest
}

func applyApprovals(id string, latest int, retired bool, facts approvalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	if review, ok := facts.reviews[id]; ok {
		version := review.Version
		at := review.CreatedAt.UTC().Format(time.RFC3339Nano)
		actor := review.Actor
		approval.Version = &version
		approval.By = &actor
		approval.At = &at
		approval.Seq = review.EventSeq
		approval.Reason = review.Reason
		approval.AskID = review.AskID
		approval.Kind = review.Kind
		approval.CarriesVersion = review.CarriesVersion
		approval.ContentSHA256 = review.ContentSHA256
		approval.ContentSHA256Source = review.ContentSHA256Source
		switch {
		case review.State == "changes_requested":
			approval.State = "changes_requested"
		case review.Version == latest && !retired:
			approval.State = "approved"
		default:
			approval.State = "stale"
		}
	}
	if request, ok := facts.requests[id]; ok && (approval.State != "approved" || approval.Kind == docs.ReviewKindParentOwner) {
		author := request.author
		askID := request.id
		approval.State = "awaiting"
		approval.RequestedBy = &author
		approval.AskID = &askID
		approval.WaitingOn = request.waitingOn
		approval.Documents = request.documents
		approval.DocumentsUnknown = request.documentsUnknown
	}
	return approval
}

func newestListedVersion(artifact *model.Artifact) int {
	newest := 0
	for _, version := range artifact.Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

func queueApprovals(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, newest func(*model.Artifact) int) func() {
	ids := approvalTargets(artifacts)
	if len(ids) == 0 {
		return func() {}
	}
	facts := queueApprovalFacts(ctx, b, ids, latestReviewsStatement, openApprovalAsksStatement, openApprovalAsksAtCutStatement)
	return func() {
		for _, artifact := range artifacts {
			if artifact.Kind != "doc" {
				continue
			}
			latest := newest(artifact)
			artifact.Approval = applyApprovals(artifact.ID, latest, artifact.Retired, facts)
		}
	}
}

func queueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) approvalFacts {
	facts := approvalFacts{reviews: map[string]model.ArtifactReview{}, requests: map[string]openApprovalRequest{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return scanLatestReviews(rows, facts.reviews)
	})
	if _, atCut := asof.CutFrom(ctx); atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return scanOpenApprovalRequests(rows, facts.requests)
	})
	return facts
}

func (s *server) listArtifactReviews(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.deps.Store.Pool, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := artifactReviewReads(reviews, reader)
	reader.Resolve()
	WriteJSON(w, http.StatusOK, reads)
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
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	actor, ok = s.actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	var readVersion *int
	if versioned {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || number < 1 {
			writeError(w, r, apicode.InvalidReview, "version must name a version of the document, 1 or more")
			return
		}
		readVersion = &number
	}
	s.recordReview(w, r, actor, input, readVersion)
}

func (s *server) recordReview(w http.ResponseWriter, r *http.Request, actor model.Actor, input createArtifactReviewInput, readVersion *int) {
	state := strings.TrimSpace(input.State)
	if state != "approved" && state != "changes_requested" {
		writeError(w, r, apicode.InvalidReview, "state must be approved or changes_requested")
		return
	}
	var reason *string
	if input.Reason != nil {
		if trimmed := strings.TrimSpace(pmdoc.LineFeeds(*input.Reason)); trimmed != "" {
			reason = &trimmed
		}
	}
	if state == "changes_requested" && reason == nil {
		writeError(w, r, apicode.ReasonRequired, "requesting changes requires a reason")
		return
	}
	if reason != nil {
		if length := text.Units16(*reason); length > contracts.DispatchEventBodyMax {
			capExceeded(w, r, "reason", length, contracts.DispatchEventBodyMax)
			return
		}
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	artifact, err := s.loadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "only documents are reviewed")
		return
	}
	lock, _, err := holdOwnerForWrite(r.Context(), tx, ownerForArtifact(artifact), refusedWhenClosed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	version, err := settledVersionNumber(r.Context(), tx, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if version == 0 {
		writeError(w, r, apicode.NoVersion, "the document has no settled version to review yet")
		return
	}
	open, err := asks.OpenRequest(r.Context(), ledger.Asks, lock, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reviewed := model.AskApprovalDocument{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}
	var request *model.AskApproval
	if open != nil {
		request = open.Approval
		entry := request.Document(artifact.ID)
		if entry == nil {
			s.writeHandlerError(w, r, fmt.Errorf("the open approval request %s names no entry for the document %s it was found by", open.ID, artifact.ID))
			return
		}
		reviewed = *entry
	}
	recorded := reviewed.Version
	if readVersion != nil && *readVersion != recorded {
		writeError(w, r, apicode.ReviewVersionMoved, fmt.Sprintf(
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
		answered, event, err := s.askUses().AnswerRequest(documentCtx, tx, ledger, open.ID, []string{selected}, reason, actor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
		askID = &answered.ID
	}
	review, reviewEvents, err := s.queueApprovalReviews(documentCtx, tx, ledger, artifact, request, reviewed, state, actor, reason, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	appended = append(appended, reviewEvents...)
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appendedEvents(appended...)...)
	if reason != nil {
		s.storeDisplayTrees(r.Context(), artifact.ID, *reason)
	}
	WriteJSON(w, http.StatusCreated, *review)
}

func (s *server) queueApprovalReviews(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	artifact model.Artifact,
	request *model.AskApproval,
	document model.AskApprovalDocument,
	state string,
	actor model.Actor,
	reason *string,
	askID *string,
) (*model.ArtifactReview, []*model.Event, error) {
	documents, err := s.deps.SpecForm.approvalDocuments(ctx, tx, request, document, state)
	if err != nil {
		return nil, nil, err
	}
	named := new(model.ArtifactReview)
	appended := make([]*model.Event, 0, len(documents))
	for _, document := range documents {
		reviewed, review := artifact, named
		if document.ArtifactID != artifact.ID {
			var err error
			if reviewed, err = artifactMetadata(ctx, tx, document.ArtifactID); err != nil {
				return nil, nil, err
			}
			review = new(model.ArtifactReview)
		}
		if err := taskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
			return nil, nil, err
		}
		reviewEvent := new(model.Event)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
				actor, reason, askID, func(written model.ArtifactReview, event model.Event) {
					*review, *reviewEvent = written, event
				})
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, reviewEvent)
	}
	return named, appended, nil
}

type approvalRequestInput struct {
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
	SpecForm       *specFormSummary                      `json:"spec_form,omitempty"`
}

func (s *server) requestArtifactApproval(w http.ResponseWriter, r *http.Request) {
	var input approvalRequestInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	if status, answer, ok := s.requestApproval(w, r, input, nil); ok {
		WriteJSON(w, status, answer)
	}
}

func (s *server) requestApproval(w http.ResponseWriter, r *http.Request, input approvalRequestInput, readBack asking.ReadBack) (
	status int, answer approvalRequestResponse, answered bool,
) {
	summary, err := approvalSummaryOf(input.Summary)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	coverage, coverageUnread, err := s.approvalCoverage(r.Context(), pool, actor, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	var held requestedDocuments
	var waitingOnPerson string
	var formSummary *specFormSummary
	requesting, err := s.askUses().RequestApproval(r.Context(), asking.ApprovalRequest{
		Summary: summary,
		Hold: func(ctx context.Context, tx pgx.Tx) (_ asking.Requested, err error) {
			held, err = s.holdRequestedDocuments(ctx, tx, r, input.IncludeVerification, summary)
			return held.Requested, err
		},
		Judge: func(ctx context.Context, tx pgx.Tx, open *asks.Ask, documents []model.AskApprovalDocument) (string, error) {
			form, err := s.deps.SpecForm.refuseSpecForm(ctx, tx, documents, specform.ActRequest)
			if err != nil {
				return "", err
			}
			if readBack == nil {
				if formSummary, err = form.summaryFor(ctx, tx, held.artifact.ID); err != nil {
					return "", err
				}
			}
			if open == nil {
				on := ownerForArtifact(held.artifact)
				waitingOnPerson, err = asks.WaitsOn(ctx, tx, asks.Ask{IssueKey: on.IssueKey, ArtifactID: on.ArtifactID})
				return "", err
			}
			if waitingOnPerson, err = asks.WaitsOn(ctx, tx, *open); err != nil {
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
		s.writeHandlerError(w, r, err)
		return
	}
	trees, artifact := texttrees.Wanted(r), held.artifact
	answer = approvalRequestResponse{ArtifactID: artifact.ID, Version: held.Documents[0].Version, Coverage: coverage, CoverageUnread: coverageUnread, SpecForm: formSummary}
	if requesting.Ask == nil {
		answer.Approval = newArtifactApprovalRead(*artifact.Approval, trees)
		return http.StatusOK, answer, true
	}
	ask := *requesting.Ask
	ask.WaitingOnPerson = waitingOnPerson
	s.publish(r.Context(), requesting.Events...)
	s.storeDisplayTrees(r.Context(), ask.ID, ask.Question)
	status = http.StatusOK
	if slices.ContainsFunc(requesting.Events, func(event model.Event) bool { return event.Type != "ask.follower_added" }) {
		status = http.StatusCreated
	}
	read := texttrees.NewShapedAsk(ask, trees)
	answer.Ask, answer.Approval = &read, newArtifactApprovalRead(approvalAfterRequest(*artifact.Approval, ask), trees)
	return status, answer, true
}

type requestedDocuments struct {
	asking.Requested
	artifact model.Artifact
	// taskSlots says whether the document's issue holds a task slot. A request moves only the
	// readiness of task slots (taskApprovalRequestChanged, through workflowstore.TaskReadinessChanged),
	// so for an issue that never selected a task-form workflow the request reads nothing more.
	taskSlots bool
}

func (s *server) holdRequestedDocuments(
	ctx context.Context, tx pgx.Tx, r *http.Request, withVerification bool, summary string,
) (requestedDocuments, error) {
	refused := func(err error) (requestedDocuments, error) { return requestedDocuments{}, err }
	artifact, err := s.loadArtifactForRequest(ctx, tx, r)
	if err != nil {
		return refused(err)
	}
	if artifact.Kind != "doc" {
		return refused(errorf(apicode.NotDocument, "only documents can be approved"))
	}
	owner := ownerForArtifact(artifact)
	lock, _, err := holdOwnerForWrite(ctx, tx, owner, refusedWhenClosed)
	if err != nil {
		return refused(err)
	}
	documents, err := s.approvalRequestDocuments(ctx, tx, artifact, withVerification, requestAPIVersion(r))
	if err != nil {
		return refused(err)
	}
	if err := refuseLongSummary(documents, summary); err != nil {
		return refused(err)
	}
	requested := requestedDocuments{artifact: artifact, Requested: asking.Requested{
		Lock: lock, Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, Documents: documents,
		Project: artifact.Project,
	}}
	var spec *string
	batch := &pgx.Batch{}
	applyApproval := queueApprovals(ctx, batch, []*model.Artifact{&requested.artifact}, newestListedVersion)
	batch.Queue(`select now(), `+refs.IssueSpec(`$1::text`)+`, exists (select 1 from workflow_task_slots where issue_key = $1::text)`,
		owner.IssueKey).QueryRow(func(row pgx.Row) error { return row.Scan(&requested.At, &spec, &requested.taskSlots) })
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return refused(err)
	}
	applyApproval()
	requested.Spec = deref(spec)
	approval := requested.artifact.Approval
	requested.Approved, err = docs.NamedDocumentsApproved(ctx, tx, documents, artifact.ID,
		approval != nil && approval.State == "approved" && approval.Kind == docs.ReviewKindPerson)
	return requested, err
}

func approvalSummaryOf(sent *string) (string, error) {
	if sent == nil {
		return "", nil
	}
	if err := asking.RefuseOverlong(*sent, "summary"); err != nil {
		return "", err
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(*sent))
	if summary == "" {
		return "", errorf(apicode.SummaryInput, "summary is blank; say what the human is approving, or omit it")
	}
	return summary, nil
}

func (s *server) approvalRequestDocuments(ctx context.Context, q queryer, artifact model.Artifact, includeVerification bool, version apiVersion) ([]model.AskApprovalDocument, error) {
	if documentPlays(artifact, model.ArtifactRolePlan) {
		return nil, errorf(apicode.PlanApprovedByReview,
			"a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST %s/artifacts/{id}/plan-reviews)",
			versionPrefix(version))
	}
	if includeVerification && !isSpecDocument(artifact) {
		return nil, errorf(apicode.NotSpecDocument,
			"include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone")
	}
	settled, err := settledVersionNumber(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if settled == 0 {
		return nil, errorf(apicode.NoVersion, "the document has no settled version to approve yet")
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
	if asks.AwaitsHandBack(ask.Approval.Documents) {
		approval.WaitingOn = "agent"
	}
	if len(ask.Approval.Documents) > 1 {
		approval.Documents = ask.Approval.Documents
	}
	return approval
}

const maxApprovalVersion = 9_999_999_999

func refuseLongSummary(documents []model.AskApprovalDocument, summary string) error {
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

func artifactMetadata(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where id = $1`, id))
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the document an approval request names: %w", err)
	}
	return artifact, nil
}

func (s *server) verificationDocumentFor(ctx context.Context, q queryer, issueKey string) (model.AskApprovalDocument, error) {
	const noVerification = "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
	verification, held, err := s.verificationDocument(ctx, q, issueKey, "")
	if err != nil {
		return model.AskApprovalDocument{}, fmt.Errorf("read the issue's Verification document: %w", err)
	}
	if !held {
		return model.AskApprovalDocument{}, errorf(apicode.NoVerificationDocument, "%s", noVerification)
	}
	version, err := settledVersionNumber(ctx, q, verification.ID)
	if err != nil {
		return model.AskApprovalDocument{}, err
	}
	if version == 0 {
		return model.AskApprovalDocument{}, errorf(apicode.NoVersion,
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
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.recordPlanReview(w, r, input)
}

func (s *server) recordPlanReview(w http.ResponseWriter, r *http.Request, input createPlanReviewInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	_, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	artifact, err := s.loadArtifactForRequest(r.Context(), tx, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := planReviewDocumentRefusal(artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.requireOpenOwner(r.Context(), tx, ownerForArtifact(artifact)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := planReviewVersionRefusal(r.Context(), tx, artifact.ID, input.Version); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var review model.ArtifactReview
	reviewEvent := new(model.Event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return ledger.QueueReview(b, s.deps.Events, artifact, input.Version, "approved", docs.ReviewKindPlanReview,
			actor, nil, nil, func(written model.ArtifactReview, event model.Event) {
				review, *reviewEvent = written, event
			})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), *reviewEvent)
	WriteJSON(w, http.StatusCreated, review)
}

func planReviewDocumentRefusal(artifact model.Artifact) error {
	if !documentPlays(artifact, model.ArtifactRolePlan) {
		return errorf(apicode.NotPlanDocument, "only an issue's plan document (plan.md) is approved by a plan review")
	}
	if artifact.Kind != "doc" {
		stored := "a file"
		if artifact.Kind == "image" {
			stored = "an image"
		}
		return errorf(apicode.NotPlanDocument,
			"%s (%s) is %s, not a document: a plan review approves a version of a document; upload its Markdown under %s to make it one",
			artifact.Name, artifact.Slug, stored, artifact.Name)
	}
	return nil
}

func planReviewVersionRefusal(ctx context.Context, q queryer, artifactID string, version int) error {
	latest, err := settledVersionNumber(ctx, q, artifactID)
	if err != nil {
		return err
	}
	if latest == 0 {
		return errorf(apicode.NoVersion, "the document has no settled version to review yet")
	}
	if version < 1 || version > latest {
		return errorf(apicode.InvalidReview, "version must name a settled version of the plan, between 1 and %d", latest)
	}
	return nil
}
