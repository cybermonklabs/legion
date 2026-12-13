package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The fixture ask hook: POST /api/v1/asks/_test/import (and /api/v2/_test/asks/import), mounted
// only with Deps.TestHooksEnabled, which imports one standalone question or approval request of
// another Dispatch under its preassigned target UUID with its source provenance, metadata,
// lifecycle state, answer history and approval review standing in one transaction. It writes
// through the shared node-before-row, ask-state (asks.Recorded / Ledger.PlanSettle /
// asks.Settled.Queue) and review (queueApprovalReviews / Ledger.QueueReview) boundaries, adds no
// document version and queues no outbox deliveries. It answers 404 TEST_HOOKS_OFF
// where the document service carries no test hooks.

// fixtureAskInput is the body of POST /api/v1/asks/_test/import: exactly one owner (issue or
// artifact), the ask as its source recorded it, and the whole preassigned source-to-copy map.
type fixtureAskInput struct {
	Issue    *string                 `json:"issue"`
	Artifact *string                 `json:"artifact"`
	Ask      fixtureAskRecord        `json:"ask" required:"true"`
	IDs      []fixtureImportIdentity `json:"ids" required:"true"`
}

// fixtureAskRecord is the standalone question or approval request as its source recorded it.
// Block asks (block_id != nil) are refused here and belong to POST /api/v1/artifacts/_test/import.
type fixtureAskRecord struct {
	SourceID       string                `json:"source_id" required:"true"`
	ID             string                `json:"id" required:"true"`
	Kind           string                `json:"kind" required:"true"`
	BlockID        *string               `json:"block_id"`
	Author         model.Actor           `json:"author" required:"true"`
	CreatedAt      time.Time             `json:"created_at" required:"true"`
	SourceQuestion *string               `json:"source_question" required:"true"`
	SourceSHA256   string                `json:"source_sha256" required:"true"`
	Options        []model.AskOption     `json:"options"`
	Multiple       bool                  `json:"multiple"`
	Urgency        string                `json:"urgency"`
	Anchor         *model.Anchor         `json:"anchor"`
	EditedAt       *time.Time            `json:"edited_at"`
	AskedOf        *string               `json:"asked_of"`
	AskedOfBy      *string               `json:"asked_of_by"`
	AskedOfAt      *time.Time            `json:"asked_of_at"`
	State          string                `json:"state" required:"true"`
	Answer         *fixtureAskAnswer     `json:"answer"`
	AnswerHistory  []fixtureAskAnswer    `json:"answer_history"`
	Resolution     *fixtureAskResolution `json:"resolution"`
	Approval       *fixtureAskApproval   `json:"approval"`
}

// fixtureAskAnswer is one historical or current answer as its source recorded it. When
// source_text is supplied, source_sha256 is verified over those raw bytes before any reference is
// parsed or mapped.
type fixtureAskAnswer struct {
	User         string          `json:"user" required:"true"`
	Selected     []string        `json:"selected"`
	SourceText   *string         `json:"source_text"`
	SourceSHA256 *string         `json:"source_sha256"`
	At           time.Time       `json:"at" required:"true"`
	Act          *model.ActorAct `json:"act"`
}

// fixtureAskResolution is the resolution of a resolved, retracted, withdrawn or declined ask as
// its source recorded it. Non-empty source_reason requires source_sha256 verified before reference
// derivation.
type fixtureAskResolution struct {
	Kind          string      `json:"kind" required:"true"`
	SourceReason  string      `json:"source_reason"`
	SourceSHA256  *string     `json:"source_sha256"`
	DispatchWords string      `json:"dispatch_words"`
	Actor         model.Actor `json:"actor" required:"true"`
	At            time.Time   `json:"at" required:"true"`
}

// fixtureAskApproval holds mapped documents, an optional prior-approved snapshot and explicit
// person reviews. Import its handed-back reply afterward through comment.handed_back, in the
// ask's own thread; the ask must exist before that reply can satisfy its foreign key.
type fixtureAskApproval struct {
	Documents []model.AskApprovalDocument `json:"documents" required:"true"`
	Approved  *model.AskApprovalApproved  `json:"approved"`
	Reviews   []fixtureAskReview          `json:"reviews"`
}

// fixtureAskReview is one explicit person review recorded through QueueReview for an answered
// approval request, preserving its document version, outcome, actor, verified reason and time.
type fixtureAskReview struct {
	ArtifactID   string      `json:"artifact_id" required:"true"`
	Version      int         `json:"version" required:"true"`
	State        string      `json:"state" required:"true"`
	Actor        model.Actor `json:"actor" required:"true"`
	SourceReason *string     `json:"source_reason"`
	SourceSHA256 *string     `json:"source_sha256"`
	At           time.Time   `json:"at" required:"true"`
}

// fixtureAskWrite is private to the authenticated fixture boundary. Ordinary ask and approval
// inputs cannot populate it.
type fixtureAskWrite struct {
	ID, SourceID, SourceSHA256 string
	Kind, Question, Urgency    string
	Author                     model.Actor
	CreatedAt                  time.Time
	EditedAt                   *time.Time
	Options                    []model.AskOption
	Multiple                   bool
	Anchor                     *model.Anchor
	AskedOf, AskedOfBy         *string
	AskedOfAt                  *time.Time
	State                      string
	Answer                     *model.AskAnswer
	PriorAnswers               []model.AskAnswer
	Resolution                 *model.AskResolution
	Approval                   *model.AskApproval
	Reviews                    []fixtureAskReviewWrite
	Allocated                  []string
	Unresolved                 []docs.ImportedReference
}

type fixtureAskReviewWrite struct {
	ArtifactID string
	Version    int
	State      string
	Actor      model.Actor
	Reason     *string
	At         time.Time
}

// fixtureAskReceipt is what POST /api/v1/asks/_test/import and /api/v2/_test/asks/import answer.
type fixtureAskReceipt struct {
	fixtureItemReceipt
	Ask fixtureAskRead `json:"ask"`
}

// fixtureAskRead is the imported ask with its historical ask.opened event's id as a required value
// (R6). The import writes that event already published, so the id names no delivery.
type fixtureAskRead struct {
	shapedAsk
	OpenedEventID int64 `json:"opened_event_id"`
}

func (s *server) importAskFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	var input fixtureAskInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	fixture, err := input.request(s.deps.Origins)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	target, err := s.fixtureItemOwner(r, input.Issue, input.Artifact, "an ask")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stored, err := s.writeFixtureAsk(r.Context(), target, fixture)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	receipt, err := fixture.receipt(stored)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, receipt)
}

func (input fixtureAskInput) request(origins text.Origins) (fixtureAskWrite, error) {
	row := input.Ask
	if row.BlockID != nil {
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "block asks belong to artifact import; omit ask.block_id for standalone ask import")
	}
	item, err := readFixtureItem("ask", row.SourceID, row.ID, row.Author, row.CreatedAt, row.SourceQuestion, row.SourceSHA256)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	source, id, digest := item.SourceID, item.ID, item.SourceSHA256
	kind := strings.TrimSpace(row.Kind)
	switch kind {
	case "question", "approval":
	default:
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.kind must be question or approval")
	}
	author, createdAt := item.Author, item.CreatedAt

	var editedAt *time.Time
	if row.EditedAt != nil {
		if err := validateFixtureTime("ask.edited_at", *row.EditedAt); err != nil {
			return fixtureAskWrite{}, err
		}
		if row.EditedAt.Before(createdAt) {
			return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.edited_at must not precede ask.created_at")
		}
		utc := row.EditedAt.UTC()
		editedAt = &utc
	}

	askedOf, askedOfBy, askedOfAt, err := validateFixtureAskedOf(row.AskedOf, row.AskedOfBy, row.AskedOfAt, createdAt)
	if err != nil {
		return fixtureAskWrite{}, err
	}

	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	if preassigned.targets["ask/"+source] != id {
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.id must be the preassigned map's target for ask.source_id")
	}

	// Verify raw source bytes before parsing or deriving any reference.
	derivedQuestion, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceQuestion, digest, preassigned.targets, origins)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	question := pmdoc.LineFeeds(derivedQuestion)
	if err := validateAskQuestion(question); err != nil {
		return fixtureAskWrite{}, err
	}

	options, multiple, urgency, err := validateFixtureAskShape(kind, row.Options, row.Multiple, row.Urgency)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	if err := validateAskWording(question, options); err != nil {
		return fixtureAskWrite{}, err
	}

	var anchor *model.Anchor
	if row.Anchor != nil {
		if kind == "approval" {
			return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "an approval ask cannot carry an anchor")
		}
		validatedAnchor, err := validateFixtureAskAnchor(*row.Anchor)
		if err != nil {
			return fixtureAskWrite{}, err
		}
		anchor = &validatedAnchor
	}

	state := strings.TrimSpace(row.State)

	var approval *model.AskApproval
	var reviews []fixtureAskReviewWrite
	if kind == "question" {
		if row.Approval != nil {
			return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "only approval asks carry approval metadata")
		}
	} else {
		if row.Approval == nil {
			return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "an approval ask requires approval metadata")
		}
		var reviewUnresolved []docs.ImportedReference
		approval, reviews, reviewUnresolved, err = validateFixtureAskApproval(
			*row.Approval, state, preassigned, origins, createdAt,
		)
		if err != nil {
			return fixtureAskWrite{}, err
		}
		unresolved = append(unresolved, reviewUnresolved...)
	}

	answer, priorAnswers, resolution, decisionUnresolved, err := validateFixtureAskState(
		kind, state, createdAt, row.Answer, row.AnswerHistory, row.Resolution, preassigned.targets, origins,
	)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	for index := -1; index < len(priorAnswers); index++ {
		candidate := answer
		if index >= 0 {
			candidate = &priorAnswers[index]
		}
		if candidate == nil {
			continue
		}
		if err := asks.ValidateSelection(options, multiple, candidate.Selected); err != nil {
			member := "ask.answer"
			if index >= 0 {
				member = fmt.Sprintf("ask.answer_history[%d]", index)
			}
			return fixtureAskWrite{}, errorf(apicode.InvalidAnswer, "%s.selected: %v", member, err)
		}
	}
	unresolved = append(unresolved, decisionUnresolved...)

	return fixtureAskWrite{
		ID: id, SourceID: source, SourceSHA256: digest,
		Kind: kind, Question: question, Urgency: urgency,
		Author: author, CreatedAt: createdAt, EditedAt: editedAt,
		Options: options, Multiple: multiple, Anchor: anchor,
		AskedOf: askedOf, AskedOfBy: askedOfBy, AskedOfAt: askedOfAt,
		State: state, Answer: answer, PriorAnswers: priorAnswers, Resolution: resolution,
		Approval: approval, Reviews: reviews,
		Allocated: preassigned.allocated, Unresolved: unresolved,
	}, nil
}

func validateFixtureAskedOf(askedOf, askedOfBy *string, askedOfAt *time.Time, createdAt time.Time) (*string, *string, *time.Time, error) {
	var canonicalAskedOf *string
	if askedOf != nil {
		trimmed := strings.TrimSpace(*askedOf)
		if trimmed == "" {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.asked_of must be a non-empty login when present")
		}
		login := model.CanonicalLogin(trimmed)
		canonicalAskedOf = &login
	}
	if (askedOfBy == nil) != (askedOfAt == nil) {
		return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.asked_of_by and ask.asked_of_at must be provided together")
	}
	var canonicalBy *string
	var handoffAt *time.Time
	if askedOfBy != nil {
		trimmed := strings.TrimSpace(*askedOfBy)
		if trimmed == "" {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.asked_of_by must be a non-empty login when present")
		}
		if err := validateFixtureTime("ask.asked_of_at", *askedOfAt); err != nil {
			return nil, nil, nil, err
		}
		if askedOfAt.Before(createdAt) {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.asked_of_at must not precede ask.created_at")
		}
		login := model.CanonicalLogin(trimmed)
		utc := askedOfAt.UTC()
		canonicalBy, handoffAt = &login, &utc
	}
	return canonicalAskedOf, canonicalBy, handoffAt, nil
}

func validateFixtureAskShape(kind string, rawOptions []model.AskOption, multiple bool, rawUrgency string) ([]model.AskOption, bool, string, error) {
	var options []model.AskOption
	if kind == "approval" {
		if multiple {
			return nil, false, "", errorf(apicode.ArtifactInput, "an approval ask cannot allow multiple selections")
		}
		if len(rawOptions) == 0 {
			options = slices.Clone(approvalAskOptions)
		} else {
			options = slices.Clone(rawOptions)
		}
	} else {
		if rawOptions == nil {
			options = []model.AskOption{}
		} else {
			options = slices.Clone(rawOptions)
		}
	}
	for index := range options {
		options[index].Label = pmdoc.LineFeeds(options[index].Label)
		options[index].Description = pmdoc.LineFeeds(options[index].Description)
	}
	if err := validateAskOptions(options); err != nil {
		return nil, false, "", err
	}
	if kind == "approval" {
		if len(options) != 2 || options[0].Label != docs.ApprovalOptionApprove || options[1].Label != docs.ApprovalOptionRequestChanges {
			return nil, false, "", errorf(apicode.ArtifactInput, "an approval ask's options must be %q and %q", docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
		}
	}
	urgencyInput := rawUrgency
	if kind == "approval" && strings.TrimSpace(urgencyInput) == "" {
		urgencyInput = "high"
	}
	urgency, err := normalizeAskUrgency(urgencyInput)
	if err != nil {
		return nil, false, "", err
	}
	return options, multiple, urgency, nil
}

func validateFixtureAskAnchor(anchor model.Anchor) (model.Anchor, error) {
	artifactID, err := importedUUID("ask.anchor.artifact_id", anchor.ArtifactID)
	if err != nil {
		return model.Anchor{}, err
	}
	if strings.TrimSpace(anchor.MarkID) == "" || anchor.Version < 1 || anchor.Version > maxApprovalVersion || anchor.Quote == "" {
		return model.Anchor{}, errorf(apicode.ArtifactInput, "ask.anchor requires artifact_id, mark_id, version >= 1 and quote")
	}
	anchor.ArtifactID = artifactID
	return anchor, nil
}

func validateFixtureAskApproval(
	raw fixtureAskApproval,
	state string,
	preassigned preassignedMap,
	origins text.Origins,
	createdAt time.Time,
) (*model.AskApproval, []fixtureAskReviewWrite, []docs.ImportedReference, error) {
	if len(raw.Documents) == 0 {
		return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents names at least one document")
	}
	documents := make([]model.AskApprovalDocument, 0, len(raw.Documents))
	namedDocs := make(map[string]bool, len(raw.Documents))
	for _, doc := range raw.Documents {
		artifactID, err := importedUUID("ask.approval.documents.artifact_id", doc.ArtifactID)
		if err != nil {
			return nil, nil, nil, err
		}
		if namedDocs[artifactID] {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents repeats document %s", artifactID)
		}
		if strings.TrimSpace(doc.Name) == "" {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents[%s] names its document name", artifactID)
		}
		if doc.Version < 1 || doc.Version > maxApprovalVersion || doc.RequestedVersion < 1 || doc.RequestedVersion > doc.Version {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents[%s] requires 1 <= requested_version <= version <= %d", artifactID, maxApprovalVersion)
		}
		namedDocs[artifactID] = true
		documents = append(documents, model.AskApprovalDocument{
			ArtifactID:       artifactID,
			Name:             doc.Name,
			Version:          doc.Version,
			RequestedVersion: doc.RequestedVersion,
		})
	}

	var approved *model.AskApprovalApproved
	if raw.Approved != nil {
		if raw.Approved.Version < 1 || raw.Approved.Version > maxApprovalVersion {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.approved.version must be between 1 and %d", maxApprovalVersion)
		}
		parsedAt, err := time.Parse(time.RFC3339Nano, raw.Approved.At)
		if err != nil || parsedAt.IsZero() {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.approved.at must be an RFC3339 timestamp")
		}
		by, err := validateFixtureActor("ask.approval.approved.by", raw.Approved.By)
		if err != nil {
			return nil, nil, nil, err
		}
		approved = &model.AskApprovalApproved{
			Version:        raw.Approved.Version,
			CarriesVersion: raw.Approved.CarriesVersion,
			At:             raw.Approved.At,
			By:             by,
		}
	}

	var reviews []fixtureAskReviewWrite
	var unresolved []docs.ImportedReference
	if len(raw.Reviews) > 0 {
		if state != asks.StateAnswered {
			return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews requires an answered approval ask")
		}
		reviews = make([]fixtureAskReviewWrite, 0, len(raw.Reviews))
		for _, rev := range raw.Reviews {
			artifactID, err := importedUUID("ask.approval.reviews.artifact_id", rev.ArtifactID)
			if err != nil {
				return nil, nil, nil, err
			}
			if !namedDocs[artifactID] {
				return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews document %s is not in ask.approval.documents", artifactID)
			}
			if rev.Version < 1 || rev.Version > maxApprovalVersion {
				return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.version must be between 1 and %d", maxApprovalVersion)
			}
			if rev.State != "approved" && rev.State != "changes_requested" {
				return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.state must be approved or changes_requested")
			}
			actor, err := validateFixtureActor("ask.approval.reviews.actor", rev.Actor)
			if err != nil {
				return nil, nil, nil, err
			}
			if actor.Kind != "user" {
				return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.actor.kind must be user")
			}
			if err := validateFixtureTime("ask.approval.reviews.at", rev.At); err != nil {
				return nil, nil, nil, err
			}
			if rev.At.Before(createdAt) {
				return nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.at must not precede ask.created_at")
			}
			reason, revUnresolved, err := deriveFixtureOptionalText(
				"ask.approval.reviews.source_reason", rev.SourceReason, rev.SourceSHA256, preassigned.targets, origins,
			)
			if err != nil {
				return nil, nil, nil, err
			}
			unresolved = append(unresolved, revUnresolved...)
			if reason != nil {
				trimmed := strings.TrimSpace(*reason)
				if trimmed == "" {
					reason = nil
				} else {
					reason = &trimmed
				}
			}
			if rev.State == "changes_requested" && reason == nil {
				return nil, nil, nil, errorf(apicode.ReasonRequired, "requesting changes requires a reason")
			}
			reviews = append(reviews, fixtureAskReviewWrite{
				ArtifactID: artifactID,
				Version:    rev.Version,
				State:      rev.State,
				Actor:      actor,
				Reason:     reason,
				At:         rev.At.UTC(),
			})
		}
	}

	return &model.AskApproval{
		Documents: documents,
		Approved:  approved,
	}, reviews, unresolved, nil
}

func deriveFixtureOptionalText(
	field string,
	source *string,
	sha *string,
	identities map[string]string,
	origins text.Origins,
) (*string, []docs.ImportedReference, error) {
	if source == nil {
		if sha != nil {
			return nil, nil, errorf(apicode.ArtifactInput, "%s omits source text and cannot supply source_sha256", field)
		}
		return nil, nil, nil
	}
	if sha == nil {
		return nil, nil, errorf(apicode.ArtifactInput, "%s requires source_sha256 (64 hex digits)", field)
	}
	digest := strings.ToLower(*sha)
	if err := readFixtureSource(field, source, digest); err != nil {
		return nil, nil, err
	}
	derived, unresolved, err := docs.DeriveFixtureItemBody(*source, digest, identities, origins)
	if err != nil {
		return nil, nil, err
	}
	lined := pmdoc.LineFeeds(derived)
	if units := itemblocks.Units16(lined); units > contracts.DispatchEventBodyMax {
		return nil, nil, capExceededError(field, units, contracts.DispatchEventBodyMax)
	}
	return &lined, unresolved, nil
}

func validateFixtureAskAnswer(
	field, kind string,
	createdAt time.Time,
	raw fixtureAskAnswer,
	identities map[string]string,
	origins text.Origins,
) (model.AskAnswer, []docs.ImportedReference, error) {
	user := strings.TrimSpace(raw.User)
	if user == "" {
		return model.AskAnswer{}, nil, errorf(apicode.ArtifactInput, "%s.user is required", field)
	}
	if err := validateFixtureTime(field+".at", raw.At); err != nil {
		return model.AskAnswer{}, nil, err
	}
	if raw.At.Before(createdAt) {
		return model.AskAnswer{}, nil, errorf(apicode.ArtifactInput, "%s.at must not precede ask.created_at", field)
	}
	selected := raw.Selected
	if selected == nil {
		selected = []string{}
	}
	textValue, unresolved, err := deriveFixtureOptionalText(
		field+".source_text", raw.SourceText, raw.SourceSHA256, identities, origins,
	)
	if err != nil {
		return model.AskAnswer{}, nil, err
	}
	if len(selected) == 0 && (textValue == nil || strings.TrimSpace(*textValue) == "") {
		return model.AskAnswer{}, nil, errorf(apicode.InvalidAnswer, "%s requires at least one selected option or answer text", field)
	}
	if kind == "approval" {
		if _, _, err := reviewFromAnswer(selected, textValue); err != nil {
			return model.AskAnswer{}, nil, err
		}
	}
	return model.AskAnswer{
		User:     model.CanonicalLogin(user),
		Selected: selected,
		Text:     textValue,
		At:       raw.At.UTC(),
		Act:      raw.Act,
	}, unresolved, nil
}

func sameAskAnswer(left, right model.AskAnswer) bool {
	if left.User != right.User || !left.At.Equal(right.At) || !slices.Equal(left.Selected, right.Selected) {
		return false
	}
	if (left.Text == nil) != (right.Text == nil) || (left.Text != nil && *left.Text != *right.Text) {
		return false
	}
	if (left.Act == nil) != (right.Act == nil) {
		return false
	}
	if left.Act != nil {
		return left.Act.Session == right.Act.Session &&
			left.Act.SessionProven == right.Act.SessionProven &&
			left.Act.TokenID == right.Act.TokenID &&
			left.Act.TokenName == right.Act.TokenName &&
			slices.Equal(left.Act.Scopes, right.Act.Scopes)
	}
	return true
}

func validateFixtureAskState(
	kind, state string,
	createdAt time.Time,
	rawAnswer *fixtureAskAnswer,
	rawHistory []fixtureAskAnswer,
	rawResolution *fixtureAskResolution,
	identities map[string]string,
	origins text.Origins,
) (*model.AskAnswer, []model.AskAnswer, *model.AskResolution, []docs.ImportedReference, error) {
	var unresolved []docs.ImportedReference
	switch state {
	case asks.StateOpen:
		if rawAnswer != nil || len(rawHistory) > 0 || rawResolution != nil {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "an open ask carries no answer, answer_history or resolution")
		}
		return nil, nil, nil, nil, nil
	case asks.StateAnswered:
		if rawAnswer == nil || rawResolution != nil {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "an answered ask carries an answer and no resolution")
		}
	case asks.StateResolved:
		if rawResolution == nil || rawAnswer != nil {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "a resolved ask carries a resolution and no current answer")
		}
	default:
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.state must be open, answered or resolved")
	}

	var answer *model.AskAnswer
	if rawAnswer != nil {
		parsed, answerUnresolved, err := validateFixtureAskAnswer("ask.answer", kind, createdAt, *rawAnswer, identities, origins)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		answer = &parsed
		unresolved = append(unresolved, answerUnresolved...)
	}

	history := make([]model.AskAnswer, 0, len(rawHistory))
	for index, entry := range rawHistory {
		parsed, entryUnresolved, err := validateFixtureAskAnswer(
			fmt.Sprintf("ask.answer_history[%d]", index), kind, createdAt, entry, identities, origins,
		)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if len(history) > 0 && !parsed.At.After(history[len(history)-1].At) {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.answer_history must be ordered with strictly ascending timestamps")
		}
		history = append(history, parsed)
		unresolved = append(unresolved, entryUnresolved...)
	}

	var priorAnswers []model.AskAnswer
	if state == asks.StateAnswered {
		for index, entry := range history {
			switch {
			case entry.At.Before(answer.At):
				priorAnswers = append(priorAnswers, entry)
			case entry.At.Equal(answer.At) && index == len(history)-1 && sameAskAnswer(entry, *answer):
				// Caller included the current answer as the final history entry; the settle event
				// below records it once.
			default:
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.answer_history entries must precede ask.answer.at or match ask.answer as the final entry")
			}
		}
		return answer, priorAnswers, nil, unresolved, nil
	}

	// state == asks.StateResolved
	var resolution *model.AskResolution
	resKind := strings.TrimSpace(rawResolution.Kind)
	switch resKind {
	case "resolved", "retracted", model.AskResolutionWithdrawn, model.AskResolutionDeclined:
	default:
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.resolution.kind must be resolved, retracted, withdrawn or declined")
	}
	if resKind == model.AskResolutionDeclined && kind == "approval" {
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "an approval ask cannot be declined")
	}
	resActor, err := validateFixtureActor("ask.resolution.actor", rawResolution.Actor)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if err := validateFixtureTime("ask.resolution.at", rawResolution.At); err != nil {
		return nil, nil, nil, nil, err
	}
	if rawResolution.At.Before(createdAt) {
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.resolution.at must not precede ask.created_at")
	}
	var reason string
	if rawResolution.SourceReason != "" || rawResolution.SourceSHA256 != nil {
		sourceReason := rawResolution.SourceReason
		derivedReason, reasonUnresolved, err := deriveFixtureOptionalText(
			"ask.resolution.source_reason", &sourceReason, rawResolution.SourceSHA256, identities, origins,
		)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		reason = *derivedReason
		unresolved = append(unresolved, reasonUnresolved...)
	}
	if (resKind == "resolved" || resKind == "retracted") && strings.TrimSpace(reason) == "" {
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.resolution.source_reason is required for %s asks", resKind)
	}
	if rawResolution.DispatchWords != "" && resKind != model.AskResolutionDeclined {
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.resolution.dispatch_words is valid only for declined asks")
	}
	resolution = &model.AskResolution{
		Kind:          resKind,
		Reason:        reason,
		DispatchWords: rawResolution.DispatchWords,
		Actor:         resActor,
		At:            rawResolution.At.UTC(),
	}

	// A resolved ask holds no current answer; its earlier answers stay its history.
	return nil, history, resolution, unresolved, nil
}

// writeFixtureAsk stores one standalone question or approval request in a single transaction under
// its owner's advisory lock. Creation (node before row, author follow, parts/references dated at
// source created_at, ask.opened event and node cause) is queued first; for an answered or resolved
// ask, those writes are flushed inside the same transaction (ledger.FlushImport) before planning
// the source lifecycle state through asks.Recorded + Ledger.PlanSettle + asks.Settled.Queue,
// appending any earlier answer history and recording real artifact_reviews through
// queueReviewsOn. Its historical events are never sent by the outbox. Event-log relays
// still read them. No artifact version is written.
func (s *server) writeFixtureAsk(ctx context.Context, target owner, fixture fixtureAskWrite) (model.Ask, error) {
	ctx = store.WithHistoricalEvents(ctx)
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Ask{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := s.requireOpenOwnerStatus(ctx, tx, target); err != nil {
		return model.Ask{}, err
	}
	if err := fixture.validate(ctx, tx); err != nil {
		return model.Ask{}, err
	}

	if fixture.Anchor != nil {
		anchored, err := s.loadAnchorArtifact(ctx, tx, target, fixture.Anchor.ArtifactID)
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Ask{}, errorf(apicode.ArtifactInput, "anchor artifact %s does not belong to this owner", fixture.Anchor.ArtifactID)
		}
		if err != nil {
			return model.Ask{}, err
		}
		if anchored.Kind != "doc" {
			return model.Ask{}, errorf(apicode.ArtifactInput, "anchor artifact %s must be a document", anchored.ID)
		}
		if err := requireFixtureArtifactVersion(ctx, tx, anchored.ID, fixture.Anchor.Version, "ask.anchor.version"); err != nil {
			return model.Ask{}, err
		}
	}

	approvalArtifacts := make(map[string]model.Artifact)
	var leadApprovalArtifact model.Artifact
	if fixture.Kind == "approval" {
		for index, doc := range fixture.Approval.Documents {
			loaded, err := artifactMetadata(ctx, tx, doc.ArtifactID)
			if errors.Is(err, pgx.ErrNoRows) {
				return model.Ask{}, errorf(apicode.ArtifactInput, "approval document %s does not exist", doc.ArtifactID)
			}
			if err != nil {
				return model.Ask{}, err
			}
			// The first document holds the role of the ordinary approval request's own document,
			// which that route refuses 410 ARTIFACT_DELETED when its delete marked it, right after
			// reading it (loadArtifactForRequest). That route refuses no deleted second document.
			if index == 0 {
				if err := artifactDeletedError(loaded); err != nil {
					return model.Ask{}, err
				}
			}
			if loaded.Kind != "doc" || loaded.SessionID != nil {
				return model.Ask{}, errorf(apicode.ArtifactInput, "approval document %s must be an issue or project document", loaded.ID)
			}
			if !sameOwner(ownerForArtifact(loaded), target) {
				return model.Ask{}, errorf(apicode.ArtifactInput, "approval document %s does not belong to this owner", loaded.ID)
			}
			if err := requireFixtureArtifactVersion(ctx, tx, loaded.ID, doc.Version, "ask.approval.documents.version"); err != nil {
				return model.Ask{}, err
			}
			if doc.RequestedVersion != doc.Version {
				if err := requireFixtureArtifactVersion(ctx, tx, loaded.ID, doc.RequestedVersion, "ask.approval.documents.requested_version"); err != nil {
					return model.Ask{}, err
				}
			}
			approvalArtifacts[loaded.ID] = loaded
			if index == 0 {
				leadApprovalArtifact = loaded
			}
		}
		for _, rev := range fixture.Reviews {
			if err := requireFixtureArtifactVersion(ctx, tx, rev.ArtifactID, rev.Version, "ask.approval.reviews.version"); err != nil {
				return model.Ask{}, err
			}
		}
	}

	var issueSpec *string
	if target.IssueKey != nil {
		if err := tx.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), target.IssueKey).Scan(&issueSpec); err != nil {
			return model.Ask{}, err
		}
	}

	var editedStr *string
	if fixture.EditedAt != nil {
		formatted := timestampValue(*fixture.EditedAt)
		editedStr = &formatted
	}
	ask := model.Ask{
		ID:         fixture.ID,
		IssueKey:   target.IssueKey,
		ArtifactID: target.ArtifactID,
		Author:     fixture.Author,
		Kind:       fixture.Kind,
		Question:   fixture.Question,
		Options:    fixture.Options,
		Multiple:   fixture.Multiple,
		Urgency:    fixture.Urgency,
		Anchor:     fixture.Anchor,
		State:      asks.StateOpen,
		CreatedAt:  fixture.CreatedAt,
		EditedAt:   editedStr,
		Approval:   fixture.Approval,
		AskedOf:    fixture.AskedOf,
		AskedOfBy:  fixture.AskedOfBy,
		AskedOfAt:  fixture.AskedOfAt,
	}
	scope := refs.AskScopeOf(ask, deref(issueSpec))

	if _, err := s.queueNewAsk(ctx, tx, ledger, ask, &ask.CreatedAt, scope, nil); err != nil {
		return model.Ask{}, err
	}

	if fixture.State != asks.StateOpen {
		// Flush creation inside the same transaction so Ledger.PlanSettle reads the newly
		// inserted row and node without ever committing an intermediate open state.
		if err := ledger.FlushImport(ctx); err != nil {
			return model.Ask{}, err
		}

		// Record supplied historical answers oldest first as ask.answered events so
		// loadAskAnswersByAsk returns the full answer history.
		for _, prior := range fixture.PriorAnswers {
			histAsk := ask
			histAsk.State = asks.StateAnswered
			copied := prior
			histAsk.Answer = &copied
			histActor := docs.ImportedAnswerActor(prior)
			if _, err := s.queueLoggedEvent(ledger, target.event(
				"ask.answered", histActor, model.NewAskEventPayload(histAsk, model.ReferenceChanges{}, scope),
			), events.ThreadLoginsOf(ask.ID), "ask", ask.ID); err != nil {
				return model.Ask{}, err
			}
		}

		var held graphstore.Uncaused
		decided, change, err := docs.DecideImportedAsk(documentCtx, tx, ask, fixture.State, fixture.Answer, fixture.Resolution, &held)
		if err != nil {
			return model.Ask{}, err
		}
		ask = decided

		if err := docs.FinishImportedAsk(documentCtx, tx, ask, change, scope, &held); err != nil {
			return model.Ask{}, err
		}

		if fixture.Kind == "approval" && fixture.State == asks.StateAnswered {
			if len(fixture.Reviews) > 0 {
				for _, rev := range fixture.Reviews {
					docArtifact := approvalArtifacts[rev.ArtifactID]
					docEntry := model.AskApprovalDocument{
						ArtifactID:       docArtifact.ID,
						Name:             docArtifact.Name,
						Version:          rev.Version,
						RequestedVersion: rev.Version,
					}
					if _, _, err := s.queueReviewsOn(
						documentCtx, tx, ledger, []model.AskApprovalDocument{docEntry}, docArtifact, rev.State, rev.Actor, rev.Reason, new(ask.ID),
						&rev.At,
					); err != nil {
						return model.Ask{}, err
					}
				}
			} else {
				reviewState, reason, err := reviewFromAnswer(fixture.Answer.Selected, fixture.Answer.Text)
				if err != nil {
					return model.Ask{}, err
				}
				if _, _, err := s.queueReviewsOn(
					documentCtx, tx, ledger, ask.Approval.Documents, leadApprovalArtifact, reviewState, change.Who, reason, new(ask.ID),
					&fixture.Answer.At,
				); err != nil {
					return model.Ask{}, err
				}
			}
		}
	}

	var stored model.Ask
	err = ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var readErr error
		stored, readErr = s.loadAsk(ctx, tx, ask.ID)
		if readErr != nil {
			return readErr
		}
		return attachAskPartIDs(ctx, tx, []*model.Ask{&stored})
	})
	if isUniqueViolation(err) {
		return model.Ask{}, errorf(apicode.ArtifactInput, "the ask's mapped identity is already occupied")
	}
	if err != nil {
		return model.Ask{}, err
	}
	return stored, nil
}

// validate holds, under the owner lock, the copy's id to one no ask row and no retained ask graph
// node holds, and the source's creation time to one the store can order (graphstore.OrdersAt).
func (fixture fixtureAskWrite) validate(ctx context.Context, tx pgx.Tx) error {
	return requireFreshFixtureIdentity(ctx, tx, "asks", graphstore.KindAsk, fixture.ID, fixture.CreatedAt)
}

func sameOwner(left, right owner) bool {
	if (left.IssueKey == nil) != (right.IssueKey == nil) || (left.ArtifactID == nil) != (right.ArtifactID == nil) {
		return false
	}
	if left.IssueKey != nil && *left.IssueKey != *right.IssueKey {
		return false
	}
	if left.ArtifactID != nil && *left.ArtifactID != *right.ArtifactID {
		return false
	}
	return true
}

func requireFixtureArtifactVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, field string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from artifact_versions where artifact_id = $1::uuid and number = $2)
	`, artifactID, version).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errorf(apicode.ArtifactInput, "%s names version %d of document %s, which does not exist", field, version, artifactID)
	}
	return nil
}

func (fixture fixtureAskWrite) receipt(ask model.Ask) (fixtureAskReceipt, error) {
	if ask.OpenedEventID == nil {
		return fixtureAskReceipt{}, fmt.Errorf("imported ask %s has no ask.opened event", ask.ID)
	}
	return fixtureAskReceipt{
		fixtureItemReceipt: itemFixtureReceipt(fixture.SourceID, ask.ID, fixture.SourceSHA256, ask.Question, fixture.Allocated, fixture.Unresolved),
		Ask:                fixtureAskRead{shapedAsk: newShapedAsk(ask, false), OpenedEventID: *ask.OpenedEventID},
	}, nil
}
