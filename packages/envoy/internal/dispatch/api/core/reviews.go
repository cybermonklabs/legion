package core

import (
	"context"
	"encoding/json"
	"fmt"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"slices"
)

func latestVersionNumber(ctx context.Context, q Queryer, artifactID string) (*int, error) {
	var latest *int
	if err := q.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&latest); err != nil {
		return nil, fmt.Errorf("latest artifact version: %w", err)
	}
	return latest, nil
}

func SettledVersionNumber(ctx context.Context, q Queryer, artifactID string) (int, error) {
	latest, err := latestVersionNumber(ctx, q, artifactID)
	if err != nil || latest == nil {
		return 0, err
	}
	return *latest, nil
}

func versionOfText(ctx context.Context, q Queryer, artifactID, markdown string) (version *int, unsettled bool, err error) {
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

type OpenApprovalRequest struct {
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

func scanOpenApprovalRequests(rows pgx.Rows, requests map[string]OpenApprovalRequest) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load open approval asks: %w", err)
	}
	for rows.Next() {
		artifactID, request, err := ScanOpenApprovalRequest(rows)
		if err != nil {
			return err
		}
		requests[artifactID] = request
	}
	return rows.Err()
}

func ScanOpenApprovalRequest(row pgx.Row) (string, OpenApprovalRequest, error) {
	var id, artifactID, waitingOn string
	var author, documents []byte
	if err := row.Scan(&id, &author, &artifactID, &documents, &waitingOn); err != nil {
		return "", OpenApprovalRequest{}, err
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return "", OpenApprovalRequest{}, fmt.Errorf("decode approval ask author: %w", err)
	}
	request := OpenApprovalRequest{id: id, author: actor, waitingOn: waitingOn, documentsUnknown: documents == nil}
	var named []model.AskApprovalDocument
	if documents != nil {
		if err := json.Unmarshal(documents, &named); err != nil {
			return "", OpenApprovalRequest{}, fmt.Errorf("decode approval ask documents: %w", err)
		}
	}
	if len(named) > 1 {
		request.documents = named
	}
	return artifactID, request, nil
}

type ApprovalFacts struct {
	Reviews  map[string]model.ArtifactReview `json:"-" dispatch:"private"`
	Requests map[string]OpenApprovalRequest  `json:"-" dispatch:"private"`
}

func applyApprovals(id string, latest int, retired bool, facts ApprovalFacts) *model.ArtifactApproval {
	approval := &model.ArtifactApproval{State: "draft", LatestVersion: latest}
	if review, ok := facts.Reviews[id]; ok {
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
	if request, ok := facts.Requests[id]; ok && (approval.State != "approved" || approval.Kind == docs.ReviewKindParentOwner) {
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

func NewestListedVersion(artifact *model.Artifact) int {
	newest := 0
	for _, version := range artifact.Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

func QueueApprovals(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, newest func(*model.Artifact) int) func() {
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

func queueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews, requests, requestsAtCut string) ApprovalFacts {
	facts := ApprovalFacts{Reviews: map[string]model.ArtifactReview{}, Requests: map[string]OpenApprovalRequest{}}
	b.Queue(reviews, keys).Query(func(rows pgx.Rows) error {
		return scanLatestReviews(rows, facts.Reviews)
	})
	if _, atCut := asof.CutFrom(ctx); atCut {
		requests = requestsAtCut
	}
	b.Queue(requests, keys).Query(func(rows pgx.Rows) error {
		return scanOpenApprovalRequests(rows, facts.Requests)
	})
	return facts
}

func ReviewFromAnswer(selected []string, text *string) (string, *string, error) {
	if len(selected) != 1 {
		return "", nil, Errorf(apicode.InvalidAnswer, "an approval ask takes exactly one of Approve or Request changes")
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
			return "", nil, Errorf(apicode.ReasonRequired, "requesting changes requires a reason")
		}
		return "changes_requested", reason, nil
	default:
		return "", nil, Errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
	}
}

func (s *Server) QueueApprovalReviews(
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
	documents, err := s.Deps.SpecForm.ApprovalDocuments(ctx, tx, request, document, state)
	if err != nil {
		return nil, nil, err
	}
	named := new(model.ArtifactReview)
	appended := make([]*model.Event, 0, len(documents))
	for _, document := range documents {
		reviewed, review := artifact, named
		if document.ArtifactID != artifact.ID {
			var err error
			if reviewed, err = ArtifactMetadata(ctx, tx, document.ArtifactID); err != nil {
				return nil, nil, err
			}
			review = new(model.ArtifactReview)
		}
		if err := TaskApprovalReviewChanged(ctx, tx, reviewed.ID, document.Version, state, askID != nil && document.RequestedVersion == document.Version); err != nil {
			return nil, nil, err
		}
		reviewEvent := new(model.Event)
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			return ledger.QueueReview(b, s.Deps.Events, reviewed, document.Version, state, docs.ReviewKindPerson,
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

func ArtifactMetadata(ctx context.Context, q Queryer, id string) (model.Artifact, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+` where id = $1`, id))
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the document an approval request names: %w", err)
	}
	return artifact, nil
}

var ApprovalAskOptions = []model.AskOption{
	{Label: docs.ApprovalOptionApprove, Description: "Approve this version of the document."},
	{Label: docs.ApprovalOptionRequestChanges, Description: "Say what must change before it can be approved."},
}

type ApprovalRequestInput struct {
	Actor               *model.Actor `json:"actor"`
	Summary             *string      `json:"summary" description:"The summary, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	IncludeVerification bool         `json:"include_verification"`
}

func ApprovalSummaryOf(sent *string) (string, error) {
	if sent == nil {
		return "", nil
	}
	if err := ValidateAskInputLength(*sent, "summary"); err != nil {
		return "", err
	}
	summary := strings.TrimSpace(pmdoc.LineFeeds(*sent))
	if summary == "" {
		return "", Errorf(apicode.SummaryInput, "summary is blank; say what the human is approving, or omit it")
	}
	return summary, nil
}

func ApprovedDocumentRefusal(artifact model.Artifact) error {
	if artifact.Kind != "doc" {
		return Errorf(apicode.NotDocument, "only documents can be approved")
	}
	return nil
}

func (s *Server) ApprovalRequestDocuments(ctx context.Context, q Queryer, artifact model.Artifact, includeVerification bool, version ApiVersion) ([]model.AskApprovalDocument, error) {
	if DocumentPlays(artifact, model.ArtifactRolePlan) {
		return nil, Errorf(apicode.PlanApprovedByReview,
			"a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST %s/artifacts/{id}/plan-reviews)",
			VersionPrefix(version))
	}
	if includeVerification && !IsSpecDocument(artifact) {
		return nil, Errorf(apicode.NotSpecDocument,
			"include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone")
	}
	settled, err := SettledVersionNumber(ctx, q, artifact.ID)
	if err != nil {
		return nil, err
	}
	if settled == 0 {
		return nil, Errorf(apicode.NoVersion, "the document has no settled version to approve yet")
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

func ApprovalRequestSettled(ctx context.Context, q Queryer, documents []model.AskApprovalDocument, artifact model.Artifact) (bool, error) {
	return docs.NamedDocumentsApproved(ctx, q, documents, artifact.ID,
		artifact.Approval != nil && artifact.Approval.State == "approved" && artifact.Approval.Kind == docs.ReviewKindPerson)
}

func OpenApprovalOver(ctx context.Context, q Queryer, documents []model.AskApprovalDocument) (*model.Ask, []model.AskApprovalDocument, error) {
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
	Summary   string                      `json:"-" dispatch:"private"`
	Documents []model.AskApprovalDocument `json:"-" dispatch:"private"`
	Changed   bool                        `json:"-" dispatch:"private"`
	WaitingOn string                      `json:"-" dispatch:"private"`
}

func ReadApprovalRenewal(ctx context.Context, q Queryer, open *model.Ask, documents []model.AskApprovalDocument, summary string) (approvalRenewal, error) {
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
		return approvalRenewal{}, Errorf(apicode.ApprovalWaitsOnHuman,
			"the approval request already waits on the human, asking %q, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary",
			open.Question)
	}
	return approvalRenewal{Summary: summary, Documents: renewed, Changed: changed, WaitingOn: waitingOn}, nil
}

const MaxApprovalVersion = 9_999_999_999

func ApprovalQuestion(documents []model.AskApprovalDocument, summary string) (string, error) {
	question := docs.ApprovalQuestion(documents, summary)
	if summary == "" {
		return question, nil
	}
	longest := slices.Clone(documents)
	for index := range longest {
		longest[index].Version = MaxApprovalVersion
	}
	fixed := docs.AskWordingUnits(docs.ApprovalQuestion(longest, ""), ApprovalAskOptions)
	left := max(0, contracts.DispatchEventBodyMax-fixed-1)
	if length := text.Units16(summary); length > left {
		return "", CapExceededError("summary", length, left)
	}
	return question, nil
}

func (s *Server) verificationDocumentFor(ctx context.Context, q Queryer, issueKey string) (model.AskApprovalDocument, error) {
	const noVerification = "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
	verification, held, err := s.VerificationDocument(ctx, q, issueKey, "")
	if err != nil {
		return model.AskApprovalDocument{}, fmt.Errorf("read the issue's Verification document: %w", err)
	}
	if !held {
		return model.AskApprovalDocument{}, Errorf(apicode.NoVerificationDocument, "%s", noVerification)
	}
	version, err := SettledVersionNumber(ctx, q, verification.ID)
	if err != nil {
		return model.AskApprovalDocument{}, err
	}
	if version == 0 {
		return model.AskApprovalDocument{}, Errorf(apicode.NoVersion,
			"%s has no settled version to approve yet", verification.Name)
	}
	return model.AskApprovalDocument{
		ArtifactID: verification.ID, Name: verification.Name, Version: version, RequestedVersion: version,
	}, nil
}
