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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specanswer"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var approvalAskOptions = []model.AskOption{
	{Label: docs.ApprovalOptionApprove, Description: "Approve this version of the document."},
	{Label: docs.ApprovalOptionRequestChanges, Description: "Say what must change before it can be approved."},
}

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
	bindings map[string]approvalBinding
}

// approvalBinding is the stored snapshot of an issue's spec query that the latest review of the
// issue's spec binds (inboxsql.ApprovalBindingsOf): the review, the snapshot's revision and
// digest, and the digest of the spec query's head now.
type approvalBinding struct {
	review            string
	revision          int64
	approved, current string
}

func scanApprovalBindings(rows pgx.Rows, bindings map[string]approvalBinding) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load the snapshots approvals bind: %w", err)
	}
	for rows.Next() {
		artifactID, binding, err := scanApprovalBinding(rows)
		if err != nil {
			return err
		}
		bindings[artifactID] = binding
	}
	return rows.Err()
}

func scanApprovalBinding(row pgx.Row) (string, approvalBinding, error) {
	var artifactID string
	var binding approvalBinding
	if err := row.Scan(&binding.review, &artifactID, &binding.revision, &binding.approved, &binding.current); err != nil {
		return "", approvalBinding{}, fmt.Errorf("read the snapshot an approval binds: %w", err)
	}
	return artifactID, binding, nil
}

// applyApprovals is the approval of the document id at its latest version. The latest review
// decides it. A review that binds a stored snapshot of its issue's spec query (approvalBinding)
// approves while the snapshot's digest is the head's, whatever the document's version, and the
// approval then names the revision, the head's digest and digest_owed false; every other review
// approves its own version only while that version is the latest.
func applyApprovals(id string, latest int, retired bool, facts approvalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	if review, ok := facts.reviews[id]; ok {
		binding, bound := facts.bindings[id]
		bound = bound && binding.review == review.ID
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
		case bound:
			approval.State = "stale"
			if binding.approved == binding.current && !retired {
				approval.State = "approved"
			}
		case review.Version == latest && !retired:
			approval.State = "approved"
		default:
			approval.State = "stale"
		}
		if bound {
			revision, current, owed := binding.revision, binding.current, false
			approval.QueryRevision, approval.CurrentSHA256, approval.DigestOwed = &revision, &current, &owed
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

// queueApprovalFacts queues on b the reads of the approvals of keys: reviews, the latest review of
// each document, requests (requestsAtCut at a cut), each document's open approval request, and,
// outside a cut, the snapshot each latest review binds. The heads of the spec queries keep no
// history, so at a cut every review reads by its version.
func queueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) approvalFacts {
	facts := approvalFacts{reviews: map[string]model.ArtifactReview{}, requests: map[string]openApprovalRequest{}, bindings: map[string]approvalBinding{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return scanLatestReviews(rows, facts.reviews)
	})
	_, atCut := asof.CutFrom(ctx)
	if !atCut {
		b.Queue(inboxsql.ApprovalBindingsOf(reviews), keys).Query(func(rows pgx.Rows) error {
			return scanApprovalBindings(rows, facts.bindings)
		})
	}
	if atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return scanOpenApprovalRequests(rows, facts.requests)
	})
	return facts
}

func reviewFromAnswer(selected []string, text *string) (string, *string, error) {
	if len(selected) != 1 {
		return "", nil, errorf(apicode.InvalidAnswer, "an approval ask takes exactly one of Approve or Request changes")
	}
	reason := (*string)(nil)
	if text != nil && strings.TrimSpace(*text) != "" {
		trimmed := strings.TrimSpace(*text)
		reason = &trimmed
	}
	switch selected[0] {
	case docs.ApprovalOptionApprove:
		return "approved", reason, nil
	case docs.ApprovalOptionRequestChanges:
		if reason == nil {
			return "", nil, errorf(apicode.ReasonRequired, "requesting changes requires a reason")
		}
		return "changes_requested", reason, nil
	default:
		return "", nil, errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
	}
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
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	reads := artifactReviewReads(reviews, reader)
	reader.resolve()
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
	actor, ok = actSessionFromBody(w, r, actor, input.Actor)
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
	s.recordReview(w, r, actor, input, readVersion, nil)
}

// recordReview records a person's review of the document the request names. readVersion and
// readRevision are what the caller read, guards: a review that would record another version is
// refused 409 REVIEW_VERSION_MOVED, and one that would bind another revision of the issue's spec
// query, or none, 409 SNAPSHOT_MOVED. With an approval request open the review takes the version
// and the revision the request names; with none, a review of the spec of an issue with
// requirement or check nodes binds the head's revision, whose snapshot it stores.
func (s *server) recordReview(w http.ResponseWriter, r *http.Request, actor model.Actor, input createArtifactReviewInput, readVersion *int, readRevision *int64) {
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
	if err := s.requireOpenOwner(r.Context(), tx, ownerForArtifact(artifact)); err != nil {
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
	open, err := docs.OpenApprovalAsk(r.Context(), tx, artifact.ID)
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
	if open == nil {
		snapshot, bound, err := specSnapshotFor(r.Context(), tx, artifact)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if bound {
			reviewed.QueryRevision = &snapshot.Revision
		}
	}
	if err := snapshotMoved(artifact, reviewed.QueryRevision, readRevision); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	appended := []*model.Event{}
	var askID *string
	if open != nil {
		selected := docs.ApprovalOptionApprove
		if state == "changes_requested" {
			selected = docs.ApprovalOptionRequestChanges
		}
		answered, answeredEvents, err := s.closeAskTx(documentCtx, tx, ledger, open.ID, actor, answerTransition(actor, []string{selected}, reason, answerOptions{}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = append(appended, answeredEvents...)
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
		binding, err := docs.ReadReviewBinding(ctx, tx, reviewed, document.Version, state, document.QueryRevision)
		if err != nil {
			return nil, nil, err
		}
		reviewEvent, digestEvent := new(model.Event), (*model.Event)(nil)
		if binding != nil && binding.Stale != nil {
			digestEvent = new(model.Event)
			binding.Appended = func(event model.Event) { *digestEvent = event }
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
				actor, reason, askID, binding, func(written model.ArtifactReview, event model.Event) {
					*review, *reviewEvent = written, event
				})
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, reviewEvent)
		if digestEvent != nil {
			appended = append(appended, digestEvent)
		}
	}
	return named, appended, nil
}

// specSnapshotFor stores, in tx, the snapshot of the spec query of artifact's issue at its head's
// revision, where artifact is the spec of an issue with requirement or check nodes, after it
// brings the head to those nodes (specquery.ReconcileIssue): the head of an issue that the
// maintenance sweep has not reached can lack nodes a release before the head wrote. It answers
// false for every other document. Its caller holds the owner lock of the document's issue.
func specSnapshotFor(ctx context.Context, tx pgx.Tx, artifact model.Artifact) (specanswer.Snapshot, bool, error) {
	if !isSpecDocument(artifact) {
		return specanswer.Snapshot{}, false, nil
	}
	if holds, err := specquery.ReconcileIssue(ctx, tx, *artifact.IssueKey); err != nil || !holds {
		return specanswer.Snapshot{}, false, err
	}
	return specanswer.TakeSnapshot(ctx, tx, *artifact.IssueKey)
}

// snapshotMoved refuses a review whose caller read revision of the issue's spec query where the
// review would bind recorded, or bind none.
func snapshotMoved(artifact model.Artifact, recorded, revision *int64) error {
	switch {
	case revision == nil || (recorded != nil && *recorded == *revision):
		return nil
	case recorded == nil:
		return errorf(apicode.SnapshotMoved,
			"query_revision names revision %d of a spec query, and the review of %s would bind none: only a review of the spec of an issue with requirement or check nodes binds one, and an approval request that names no revision keeps its review unbound; omit query_revision",
			*revision, artifact.Name)
	}
	return errorf(apicode.SnapshotMoved,
		"the review would bind revision %d of the issue's spec query, not revision %d: read revision %d (GET /api/v2/issues/{key}/requirements?revision=%d) and review it",
		*recorded, *revision, *recorded, *recorded)
}

type approvalRequestInput struct {
	Actor               *model.Actor `json:"actor"`
	Summary             *string      `json:"summary" description:"The summary, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	IncludeVerification bool         `json:"include_verification"`
}

type approvalRequestResponse struct {
	Ask            *shapedAsk                            `json:"ask"`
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

func (s *server) requestApproval(w http.ResponseWriter, r *http.Request, input approvalRequestInput, readBack askReadBack) (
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
		writeError(w, r, apicode.NotDocument, "only documents can be approved")
		return
	}
	owner := ownerForArtifact(artifact)
	if err := s.requireOpenOwner(r.Context(), tx, owner); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// On the spec of an issue with requirement or check nodes the request stores the snapshot of
	// the issue's spec query and names the spec alone, at that revision: one approval covers the
	// requirements and the checks, so include_verification adds no second document there.
	documents, holds, err := s.approvalRequestDocuments(r.Context(), tx, artifact, input.IncludeVerification, requestAPIVersion(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	bound := false
	if holds {
		snapshot, taken, err := specSnapshotFor(r.Context(), tx, artifact)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if bound = taken; bound {
			documents[0].QueryRevision = &snapshot.Revision
		}
	}
	version := documents[0].Version
	question, err := approvalQuestion(documents, summary)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	var now time.Time
	var issueSpec *string
	// taskSlots says whether the document's issue holds a task slot. A request moves only the
	// readiness of task slots (taskApprovalRequestChanged, through workflowstore.TaskReadinessChanged),
	// so for an issue that never selected a task-form workflow the request reads nothing more.
	var taskSlots bool
	batch := &pgx.Batch{}
	applyApproval := queueApprovals(r.Context(), batch, []*model.Artifact{&artifact}, newestListedVersion)
	batch.Queue(`select now(), `+refs.IssueSpec(`$1::text`)+`, exists (select 1 from workflow_task_slots where issue_key = $1::text)`,
		owner.IssueKey).QueryRow(func(row pgx.Row) error { return row.Scan(&now, &issueSpec, &taskSlots) })
	if err := tx.SendBatch(r.Context(), batch).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	applyApproval()
	// A request that binds a snapshot is settled only by an approval that binds one and stands by
	// its digest; an approval read by its version leaves it to ask.
	settled, err := docs.NamedDocumentsApproved(r.Context(), tx, documents, artifact.ID,
		artifact.Approval != nil && artifact.Approval.State == "approved" && artifact.Approval.Kind == docs.ReviewKindPerson &&
			(!bound || artifact.Approval.QueryRevision != nil))
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return
	}
	form, err := s.deps.SpecForm.refuseSpecForm(r.Context(), tx, judged, specform.ActRequest)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var formSummary *specFormSummary
	if readBack == nil {
		if formSummary, err = form.summaryFor(r.Context(), tx, artifact.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	reached, askedOf := owner, (*string)(nil)
	if open != nil {
		reached, askedOf = ownerOf(open.IssueKey, open.ArtifactID), open.AskedOf
	}
	waitingOnPerson, err := askWaitingOnPerson(r.Context(), tx, reached, askedOf)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask := open
	var previous []model.AskApprovalDocument
	var appended []*model.Event
	var opened *model.Event
	approvalScope := refs.AskScopeOf(model.Ask{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, deref(issueSpec))
	if open != nil {
		previous = slices.Clone(open.Approval.Documents)
		if appended, err = s.renewApprovalAsk(documentCtx, tx, ledger, open, actor, documents, summary, now, approvalScope); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else {
		if ask, opened, err = s.openApprovalAsk(documentCtx, tx, ledger, owner, artifact, actor, documents, question, now, approvalScope); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = []*model.Event{opened}
	}
	if taskSlots {
		if err := taskApprovalRequestChanged(r.Context(), tx, previous, ask.Approval.Documents); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	ask.WaitingOnPerson = waitingOnPerson
	approval := approvalAfterRequest(*artifact.Approval, *ask)
	if err := readBack.commit(r.Context(), ledger, ask.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if opened != nil {
		ask.OpenedEventID = &opened.ID
	}
	s.publish(r.Context(), appendedEvents(appended...)...)
	if ask != nil {
		s.storeDisplayTrees(r.Context(), ask.ID, ask.Question)
	}
	status = http.StatusOK
	for _, event := range appended {
		if event.Type != "ask.follower_added" {
			status = http.StatusCreated
			break
		}
	}
	var askAnswer *shapedAsk
	if ask != nil {
		read := newShapedAsk(*ask, trees)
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
	if err := validateAskInputLength(*sent, "summary"); err != nil {
		return "", err
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(*sent))
	if summary == "" {
		return "", errorf(apicode.SummaryInput, "summary is blank; say what the human is approving, or omit it")
	}
	return summary, nil
}

// approvalRequestDocuments is the documents a request of artifact names, and whether artifact is
// the spec of an issue with requirement or check nodes: such a request names the spec alone, so
// includeVerification adds no document there. The spec's settled version and that fact are one
// read.
func (s *server) approvalRequestDocuments(ctx context.Context, q queryer, artifact model.Artifact, includeVerification bool, version apiVersion) ([]model.AskApprovalDocument, bool, error) {
	if documentPlays(artifact, model.ArtifactRolePlan) {
		return nil, false, errorf(apicode.PlanApprovedByReview,
			"a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST %s/artifacts/{id}/plan-reviews)",
			versionPrefix(version))
	}
	if includeVerification && !isSpecDocument(artifact) {
		return nil, false, errorf(apicode.NotSpecDocument,
			"include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone")
	}
	settled, holds, err := settledVersionAndNodes(ctx, q, artifact)
	if err != nil {
		return nil, false, err
	}
	if settled == 0 {
		return nil, false, errorf(apicode.NoVersion, "the document has no settled version to approve yet")
	}
	documents := []model.AskApprovalDocument{
		{ArtifactID: artifact.ID, Name: artifact.Name, Version: settled, RequestedVersion: settled},
	}
	if includeVerification && !holds {
		verification, err := s.verificationDocumentFor(ctx, q, *artifact.IssueKey)
		if err != nil {
			return nil, false, err
		}
		documents = append(documents, verification)
	}
	return documents, holds, nil
}

// settledVersionAndNodes is artifact's settled version, 0 for none, and, where artifact is its
// issue's spec, whether the issue holds a requirement or a check node (specquery.HoldsNodes), in one
// statement.
func settledVersionAndNodes(ctx context.Context, q queryer, artifact model.Artifact) (int, bool, error) {
	if !isSpecDocument(artifact) {
		settled, err := settledVersionNumber(ctx, q, artifact.ID)
		return settled, false, err
	}
	var latest *int
	var holds bool
	if err := q.QueryRow(ctx, `select (select max(number) from artifact_versions where artifact_id = $1), `+specquery.HoldsNodes("$2"),
		artifact.ID, *artifact.IssueKey).Scan(&latest, &holds); err != nil {
		return 0, false, fmt.Errorf("latest artifact version and the requirement nodes of %s: %w", *artifact.IssueKey, err)
	}
	if latest == nil {
		return 0, holds, nil
	}
	return *latest, holds, nil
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
	owner owner,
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
			At: timestampValue(approved.CreatedAt), By: approved.Actor,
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
	options, err := encodeJSON(ask.Options)
	if err != nil {
		return nil, nil, err
	}
	author, err := encodeJSON(actor)
	if err != nil {
		return nil, nil, err
	}
	encodedApproval, err := docs.EncodeApproval(ask.Approval)
	if err != nil {
		return nil, nil, err
	}
	project, parties := graphstore.SessionScope(artifact.Project, deref(artifact.SessionID))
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
	if err := queueExec(ledger, `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, approval, created_at, node_kind, node_address)
		values ($1, $2, $3, $4, $5, $6, false, 'high', null, 'approval', $7, $8, $9, $10)
	`, ask.ID, owner.IssueKey, owner.ArtifactID, author, ask.Question, options, encodedApproval, ask.CreatedAt, nodeKind, nodeAddress); err != nil {
		return nil, nil, err
	}
	askChanges, err := s.queueNewAskReferences(ctx, tx, ledger, ask)
	if err != nil {
		return nil, nil, err
	}
	event, err := s.queueLoggedEvent(ledger, owner.event(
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
			if err := docs.RewriteApprovalAsk(ctx, tx, s.deps.Events, open, actor, renewal.documents, renewal.summary, s.deps.Origins); err != nil {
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
		followed, err := s.queueEvent(ledger, ownerOf(open.IssueKey, open.ArtifactID).event(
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
	if err := s.attachOpenedEventIDs(ctx, tx, []*model.Ask{open}); err != nil {
		return nil, err
	}
	return appended, nil
}

func openApprovalOver(ctx context.Context, q queryer, documents []model.AskApprovalDocument) (*model.Ask, []model.AskApprovalDocument, error) {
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

// renewedApprovalDocuments is the open request's documents with each requested one it does not
// name added, and each entry that a requested one binds to a revision of the issue's spec query
// moved to that revision.
func renewedApprovalDocuments(open, requested []model.AskApprovalDocument) []model.AskApprovalDocument {
	renewed := slices.Clone(open)
	for _, document := range requested {
		at := slices.IndexFunc(renewed, func(named model.AskApprovalDocument) bool {
			return named.ArtifactID == document.ArtifactID
		})
		switch {
		case at < 0:
			renewed = append(renewed, document)
		case document.QueryRevision != nil:
			renewed[at].QueryRevision = document.QueryRevision
		}
	}
	return renewed
}

// revisionMoved reports whether renewed binds an entry of open to another revision.
func revisionMoved(open, renewed []model.AskApprovalDocument) bool {
	for index := range min(len(open), len(renewed)) {
		before, after := open[index].QueryRevision, renewed[index].QueryRevision
		if (before == nil) != (after == nil) || (before != nil && *before != *after) {
			return true
		}
	}
	return false
}

type approvalRenewal struct {
	summary   string
	documents []model.AskApprovalDocument
	changed   bool
	waitingOn string
}

func readApprovalRenewal(ctx context.Context, q queryer, open *model.Ask, documents []model.AskApprovalDocument, summary string) (approvalRenewal, error) {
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
	moved := revisionMoved(open.Approval.Documents, renewed)
	changed := summary != openSummary || len(renewed) != len(open.Approval.Documents) || moved
	if waitingOn == "human" && changed {
		what := "a different summary or another document"
		if moved {
			what = "a newer revision of the issue's requirements and checks"
		}
		return approvalRenewal{}, errorf(apicode.ApprovalWaitsOnHuman,
			"the approval request already waits on the human, asking %q, and %s would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary",
			open.Question, what)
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
	if err := queueExec(ledger, `
		update asks a
		set approval = $2, handed_back_reply_id = (select lr.id from (`+inboxsql.NewestReply+`) lr)
		where a.id = $1
	`, ask.ID, approval); err != nil {
		return nil, err
	}
	return s.queueEvent(ledger, ownerOf(ask.IssueKey, ask.ArtifactID).event(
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
		return "", capExceededError("summary", length, left)
	}
	return question, nil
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
			actor, nil, nil, nil, func(written model.ArtifactReview, event model.Event) {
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
