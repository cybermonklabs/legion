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
// document version and publishes no deliveries or notifications. It answers 404 TEST_HOOKS_OFF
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

// fixtureAskApproval holds an approval request's mapped documents, optional prior-approved
// snapshot, optional source comment id for handed_back_reply_id (resolved through the preassigned
// map), and optional explicit person reviews to record for an answered request.
type fixtureAskApproval struct {
	Documents         []model.AskApprovalDocument `json:"documents" required:"true"`
	Approved          *model.AskApprovalApproved  `json:"approved"`
	HandedBackReplyID *string                     `json:"handed_back_reply_id"`
	Reviews           []fixtureAskReview          `json:"reviews"`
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
	HandedBackReplyID          *string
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
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Ask                 shapedAsk                `json:"ask"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

func (s *server) importAskFixture(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireDocumentTestHooks(w, r); !ok {
		return
	}
	hooks, ok := s.deps.Docs.(fixtureImportHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	if err := hooks.RequireTestHooks(); err != nil {
		writeDocumentTestHookError(w, r, err)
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
	var target owner
	switch {
	case input.Issue != nil && input.Artifact == nil && strings.TrimSpace(*input.Issue) != "":
		target = issueOwner(*input.Issue)
	case input.Artifact != nil && input.Issue == nil:
		id, err := importedUUID("artifact", *input.Artifact)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// Use the ordinary document-owner boundary: an issue-linked document's asks belong to its
		// issue; an agent conversation holds no asks.
		r.SetPathValue("id", id)
		_, target, err = s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	default:
		writeError(w, r, apicode.ArtifactInput, "an ask import names exactly one owner: issue or artifact")
		return
	}
	stored, err := s.writeFixtureAsk(r.Context(), target, fixture)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, fixture.receipt(stored))
}

func (input fixtureAskInput) request(origins text.Origins) (fixtureAskWrite, error) {
	row := input.Ask
	if row.BlockID != nil {
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "block asks belong to artifact import; omit ask.block_id for standalone ask import")
	}
	source, err := importedUUID("ask.source_id", row.SourceID)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	id, err := importedUUID("ask.id", row.ID)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	kind := strings.TrimSpace(row.Kind)
	switch kind {
	case "question", "approval":
	default:
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.kind must be question or approval")
	}
	author, err := validateFixtureActor("ask.author", row.Author)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	if err := validateFixtureTime("ask.created_at", row.CreatedAt); err != nil {
		return fixtureAskWrite{}, err
	}
	createdAt := row.CreatedAt.UTC()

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

	digest := strings.ToLower(row.SourceSHA256)
	if row.SourceQuestion == nil || !isSHA256Hex(digest) {
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask names source_question and its fixed source_sha256 (64 hex digits)")
	}
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	if preassigned.targets["ask/"+source] != id {
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.id must be the preassigned map's target for ask.source_id")
	}

	// Verify raw source bytes before parsing or deriving any reference.
	derivedQuestion, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceQuestion, digest, preassigned.identities, origins)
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
	switch state {
	case asks.StateOpen, asks.StateAnswered, asks.StateResolved:
	default:
		return fixtureAskWrite{}, errorf(apicode.ArtifactInput, "ask.state must be open, answered or resolved")
	}

	var approval *model.AskApproval
	var handedBackReplyID *string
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
		approval, handedBackReplyID, reviews, reviewUnresolved, err = validateFixtureAskApproval(
			*row.Approval, state, preassigned, origins, createdAt,
		)
		if err != nil {
			return fixtureAskWrite{}, err
		}
		unresolved = append(unresolved, reviewUnresolved...)
	}

	answer, priorAnswers, resolution, decisionUnresolved, err := validateFixtureAskState(
		kind, state, options, multiple, createdAt, row.Answer, row.AnswerHistory, row.Resolution, preassigned.identities, origins,
	)
	if err != nil {
		return fixtureAskWrite{}, err
	}
	unresolved = append(unresolved, decisionUnresolved...)

	return fixtureAskWrite{
		ID: id, SourceID: source, SourceSHA256: digest,
		Kind: kind, Question: question, Urgency: urgency,
		Author: author, CreatedAt: createdAt, EditedAt: editedAt,
		Options: options, Multiple: multiple, Anchor: anchor,
		AskedOf: askedOf, AskedOfBy: askedOfBy, AskedOfAt: askedOfAt,
		State: state, Answer: answer, PriorAnswers: priorAnswers, Resolution: resolution,
		Approval: approval, HandedBackReplyID: handedBackReplyID, Reviews: reviews,
		Allocated: preassigned.allocated, Unresolved: unresolved,
	}, nil
}

func validateFixtureActor(field string, actor model.Actor) (model.Actor, error) {
	if strings.TrimSpace(actor.ID) == "" {
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s names its id", field)
	}
	switch actor.Kind {
	case "user", "session", "system":
	default:
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s.kind is user, session or system", field)
	}
	return actor.Recorded(), nil
}

func validateFixtureTime(field string, at time.Time) error {
	if at.IsZero() || !at.Equal(at.Truncate(time.Microsecond)) {
		return errorf(apicode.ArtifactInput, "%s must be a nonzero timestamp in whole microseconds", field)
	}
	return nil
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
) (*model.AskApproval, *string, []fixtureAskReviewWrite, []docs.ImportedReference, error) {
	if len(raw.Documents) == 0 {
		return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents names at least one document")
	}
	documents := make([]model.AskApprovalDocument, 0, len(raw.Documents))
	namedDocs := make(map[string]bool, len(raw.Documents))
	for _, doc := range raw.Documents {
		artifactID, err := importedUUID("ask.approval.documents.artifact_id", doc.ArtifactID)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if namedDocs[artifactID] {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents repeats document %s", artifactID)
		}
		if strings.TrimSpace(doc.Name) == "" {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents[%s] names its document name", artifactID)
		}
		if doc.Version < 1 || doc.Version > maxApprovalVersion || doc.RequestedVersion < 1 || doc.RequestedVersion > doc.Version {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.documents[%s] requires 1 <= requested_version <= version <= %d", artifactID, maxApprovalVersion)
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
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.approved.version must be between 1 and %d", maxApprovalVersion)
		}
		parsedAt, err := time.Parse(time.RFC3339Nano, raw.Approved.At)
		if err != nil || parsedAt.IsZero() {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.approved.at must be an RFC3339 timestamp")
		}
		by, err := validateFixtureActor("ask.approval.approved.by", raw.Approved.By)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		approved = &model.AskApprovalApproved{
			Version: raw.Approved.Version,
			At:      raw.Approved.At,
			By:      by,
		}
	}

	var handedBackReplyID *string
	if raw.HandedBackReplyID != nil {
		sourceReply, err := importedUUID("ask.approval.handed_back_reply_id", *raw.HandedBackReplyID)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		copiedReply, found := preassigned.targets["comment/"+sourceReply]
		if !found {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.handed_back_reply_id must name a source comment in the preassigned map")
		}
		handedBackReplyID = &copiedReply
	}

	var reviews []fixtureAskReviewWrite
	var unresolved []docs.ImportedReference
	if len(raw.Reviews) > 0 {
		if state != asks.StateAnswered {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews requires an answered approval ask")
		}
		reviews = make([]fixtureAskReviewWrite, 0, len(raw.Reviews))
		for _, rev := range raw.Reviews {
			artifactID, err := importedUUID("ask.approval.reviews.artifact_id", rev.ArtifactID)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if !namedDocs[artifactID] {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews document %s is not in ask.approval.documents", artifactID)
			}
			if rev.Version < 1 || rev.Version > maxApprovalVersion {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.version must be between 1 and %d", maxApprovalVersion)
			}
			if rev.State != "approved" && rev.State != "changes_requested" {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.state must be approved or changes_requested")
			}
			actor, err := validateFixtureActor("ask.approval.reviews.actor", rev.Actor)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if actor.Kind != "user" {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.actor.kind must be user")
			}
			if err := validateFixtureTime("ask.approval.reviews.at", rev.At); err != nil {
				return nil, nil, nil, nil, err
			}
			if rev.At.Before(createdAt) {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.approval.reviews.at must not precede ask.created_at")
			}
			reason, revUnresolved, err := deriveFixtureOptionalText(
				"ask.approval.reviews.source_reason", rev.SourceReason, rev.SourceSHA256, preassigned.identities, origins,
			)
			if err != nil {
				return nil, nil, nil, nil, err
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
				return nil, nil, nil, nil, errorf(apicode.ReasonRequired, "requesting changes requires a reason")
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
	}, handedBackReplyID, reviews, unresolved, nil
}

func deriveFixtureOptionalText(
	field string,
	source *string,
	sha *string,
	identities []docs.ImportedIdentity,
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
	if !isSHA256Hex(digest) {
		return nil, nil, errorf(apicode.ArtifactInput, "%s requires a fixed source_sha256 (64 hex digits)", field)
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
	options []model.AskOption,
	multiple bool,
	createdAt time.Time,
	raw fixtureAskAnswer,
	identities []docs.ImportedIdentity,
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
	if !multiple && len(selected) > 1 {
		return model.AskAnswer{}, nil, errorf(apicode.InvalidAnswer, "%s selects multiple options on a single-choice ask", field)
	}
	if !selectedOptions(options, selected) {
		return model.AskAnswer{}, nil, errorf(apicode.InvalidAnswer, "%s.selected must name unique ask option labels", field)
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
	options []model.AskOption,
	multiple bool,
	createdAt time.Time,
	rawAnswer *fixtureAskAnswer,
	rawHistory []fixtureAskAnswer,
	rawResolution *fixtureAskResolution,
	identities []docs.ImportedIdentity,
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
		if rawResolution == nil {
			return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "a resolved ask carries a resolution")
		}
	}

	var answer *model.AskAnswer
	if rawAnswer != nil {
		parsed, answerUnresolved, err := validateFixtureAskAnswer("ask.answer", kind, options, multiple, createdAt, *rawAnswer, identities, origins)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		answer = &parsed
		unresolved = append(unresolved, answerUnresolved...)
	}

	history := make([]model.AskAnswer, 0, len(rawHistory))
	for index, entry := range rawHistory {
		parsed, entryUnresolved, err := validateFixtureAskAnswer(
			fmt.Sprintf("ask.answer_history[%d]", index), kind, options, multiple, createdAt, entry, identities, origins,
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

	// Preserve any historical answers supplied alongside a resolved ask, ending with answer if not
	// already the final entry.
	priorAnswers = history
	if answer != nil {
		if len(priorAnswers) == 0 || !sameAskAnswer(priorAnswers[len(priorAnswers)-1], *answer) {
			if len(priorAnswers) > 0 && !answer.At.After(priorAnswers[len(priorAnswers)-1].At) {
				return nil, nil, nil, nil, errorf(apicode.ArtifactInput, "ask.answer.at must follow earlier ask.answer_history entries")
			}
			priorAnswers = append(priorAnswers, *answer)
		}
	}
	return answer, priorAnswers, resolution, unresolved, nil
}

func (fixture fixtureAskWrite) decider() model.Actor {
	if fixture.State == asks.StateResolved && fixture.Resolution != nil {
		return fixture.Resolution.Actor
	}
	if fixture.Answer != nil {
		return model.Actor{Kind: "user", ID: fixture.Answer.User, Act: fixture.Answer.Act}
	}
	return fixture.Author
}

func (fixture fixtureAskWrite) decisionAt() time.Time {
	if fixture.State == asks.StateResolved && fixture.Resolution != nil {
		return fixture.Resolution.At
	}
	if fixture.Answer != nil {
		return fixture.Answer.At
	}
	return fixture.CreatedAt
}

// writeFixtureAsk stores one standalone question or approval request in a single transaction under
// its owner's advisory lock. Creation (node before row, author follow, parts/references dated at
// source created_at, ask.opened event and node cause) is queued first; for an answered or resolved
// ask, those writes are flushed inside the same transaction (ledger.FlushImport) before planning
// the source lifecycle state through asks.Recorded + Ledger.PlanSettle + asks.Settled.Queue,
// appending any earlier answer history and recording real artifact_reviews through
// queueApprovalReviews. Nothing is published to the outbox or live subscribers, and no artifact
// version is written.
func (s *server) writeFixtureAsk(ctx context.Context, target owner, fixture fixtureAskWrite) (model.Ask, error) {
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

	var anchorArtifact *string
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
		anchorArtifact = &anchored.ID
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
		if fixture.HandedBackReplyID != nil {
			if err := requireFixtureHandedBackReply(ctx, tx, target, *fixture.HandedBackReplyID); err != nil {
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

	optionsJSON, err := encodeJSON(fixture.Options)
	if err != nil {
		return model.Ask{}, err
	}
	authorJSON, err := encodeJSON(fixture.Author)
	if err != nil {
		return model.Ask{}, err
	}
	var anchorJSON any
	if fixture.Anchor != nil {
		anchorJSON, err = encodeJSON(fixture.Anchor)
		if err != nil {
			return model.Ask{}, err
		}
	}
	var approvalJSON any
	if fixture.Approval != nil {
		approvalJSON, err = docs.EncodeApproval(fixture.Approval)
		if err != nil {
			return model.Ask{}, err
		}
	}

	project, parties, err := graphstore.ScopeOf(ctx, tx, target.IssueKey, target.ArtifactID)
	if err != nil {
		return model.Ask{}, err
	}
	places, err := graphstore.ReadAskPlaces(ctx, tx, anchorArtifact, target.ArtifactID, nil)
	if err != nil {
		return model.Ask{}, err
	}
	nodes, facts, marked := graphstore.AskFacts(fixture.ID, project, parties, fixture.Author, fixture.CreatedAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	askNode := graphstore.PlanUncaused(nodes, facts)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, askNode)
		return nil
	}); err != nil {
		return model.Ask{}, err
	}
	nodeKind, nodeAddress := graphstore.AskRowNode(fixture.ID, marked)
	if err := queueExec(ledger, `
		insert into asks (
			id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor,
			kind, approval, created_at, edited_at, node_kind, node_address,
			asked_of, asked_of_by, asked_of_at, handed_back_reply_id
		)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
	`, fixture.ID, target.IssueKey, target.ArtifactID, authorJSON, fixture.Question, optionsJSON,
		fixture.Multiple, fixture.Urgency, anchorJSON, fixture.Kind, approvalJSON,
		fixture.CreatedAt, fixture.EditedAt, nodeKind, nodeAddress,
		fixture.AskedOf, fixture.AskedOfBy, fixture.AskedOfAt, fixture.HandedBackReplyID); err != nil {
		return model.Ask{}, err
	}

	follow := asks.PlanFollowNewAsk(fixture.ID, fixture.Author, fixture.CreatedAt)
	var followed graphstore.Uncaused
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		followed, err = follow.Queue(b, graphstore.NoEvent)
		return err
	}); err != nil {
		return model.Ask{}, err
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

	// Index the ask's question references and parts dated explicitly at source created_at.
	askChanges, err := s.queueFixtureNewAskReferences(ctx, tx, ledger, ask)
	if err != nil {
		return model.Ask{}, err
	}
	if _, err := s.queueLoggedEvent(ledger, target.event(
		"ask.opened", fixture.Author, model.NewAskEventPayload(ask, askChanges, scope),
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID); err != nil {
		return model.Ask{}, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, askNode, graphstore.LatestEvent)
		graphstore.QueueCaused(b, followed, graphstore.LatestEvent)
		return nil
	}); err != nil {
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
			histActor := model.Actor{Kind: "user", ID: prior.User, Act: prior.Act}
			if _, err := s.queueLoggedEvent(ledger, target.event(
				"ask.answered", histActor, model.NewAskEventPayload(histAsk, model.ReferenceChanges{}, scope),
			), events.ThreadLoginsOf(ask.ID), "ask", ask.ID); err != nil {
				return model.Ask{}, err
			}
		}

		var held graphstore.Uncaused
		change := asks.Recorded(fixture.State, fixture.Answer, fixture.Resolution)
		change.From = asks.StateOpen
		change.Who = fixture.decider()
		change.At = fixture.decisionAt()
		change.Held = &held
		settled, err := ledger.PlanSettle(ctx, ask.ID, change)
		if err != nil {
			return model.Ask{}, err
		}
		if err := ledger.Queue(settled.Queue); err != nil {
			return model.Ask{}, err
		}
		ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution

		decisionChanges, err := s.queueAskParts(ctx, ledger, ask, nil, change.At, false, model.ReferenceChanges{})
		if err != nil {
			return model.Ask{}, err
		}
		eventType := "ask.answered"
		if fixture.State == asks.StateResolved {
			eventType = "ask.resolved"
		}
		if _, err := s.queueLoggedEvent(ledger, target.event(
			eventType, change.Who, model.NewAskEventPayload(ask, decisionChanges, scope),
		), events.ThreadLoginsOf(ask.ID), "ask", ask.ID); err != nil {
			return model.Ask{}, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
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
					if _, _, err := s.queueApprovalReviews(
						documentCtx, tx, ledger, docArtifact, nil, docEntry, rev.State, rev.Actor, rev.Reason, new(ask.ID),
						&fixtureReviewWrite{At: rev.At},
					); err != nil {
						return model.Ask{}, err
					}
				}
			} else {
				reviewState, reason, err := reviewFromAnswer(fixture.Answer.Selected, fixture.Answer.Text)
				if err != nil {
					return model.Ask{}, err
				}
				lead := ask.Approval.Documents[0]
				if _, _, err := s.queueApprovalReviews(
					documentCtx, tx, ledger, leadApprovalArtifact, ask.Approval, lead, reviewState, change.Who, reason, new(ask.ID),
					&fixtureReviewWrite{At: fixture.Answer.At},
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

// queueFixtureNewAskReferences reconciles an imported ask's question references and parts with
// explicit historical reference insertion time (ask.CreatedAt) rather than Postgres now().
func (s *server) queueFixtureNewAskReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	document := refs.PendingAskDocument(ask)
	located := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.deps.Origins, document).Mentions(ask.Question)
	insertedAt := ask.CreatedAt
	replacement, err := refs.PlanReplace(ctx, tx, "ask", ask.ID, text.Refs(located), &insertedAt)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	changes, err := refs.CountedChanges(ctx, tx, replacement.Changed())
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := queueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	return s.queueAskParts(ctx, ledger, ask, document, ask.CreatedAt, true, changes)
}

// validate holds, under the owner lock, the copy's id to one no ask row and no retained ask graph
// node holds, and the source's creation time to one the store can order (graphstore.OrdersAt).
func (fixture fixtureAskWrite) validate(ctx context.Context, tx pgx.Tx) error {
	var taken bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from asks where id = $1::uuid)
		    or exists(select 1 from graph_nodes where kind = $2 and id = $1::text)
	`, fixture.ID, graphstore.KindAsk).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the ask's mapped id or graph address already exists")
	}
	orders, err := graphstore.OrdersAt(ctx, tx, graphstore.KindAsk, fixture.ID, fixture.CreatedAt)
	if err != nil {
		return err
	}
	if !orders {
		return errorf(apicode.ArtifactInput, "the store cannot order the ask's source creation time at its mapped address")
	}
	return nil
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

func requireFixtureHandedBackReply(ctx context.Context, tx pgx.Tx, target owner, replyID string) error {
	var issueKey, artifactID *string
	if err := tx.QueryRow(ctx, `
		select issue_key, artifact_id::text from comments where id = $1::uuid
	`, replyID).Scan(&issueKey, &artifactID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.ArtifactInput, "ask.approval.handed_back_reply_id %s does not exist", replyID)
		}
		return err
	}
	if !sameOwner(ownerOf(issueKey, artifactID), target) {
		return errorf(apicode.ArtifactInput, "ask.approval.handed_back_reply_id %s does not belong to this owner", replyID)
	}
	return nil
}

func (fixture fixtureAskWrite) receipt(ask model.Ask) fixtureAskReceipt {
	notCreated := make([]string, 0, len(fixture.Allocated))
	for _, id := range fixture.Allocated {
		if id != ask.ID {
			notCreated = append(notCreated, id)
		}
	}
	return fixtureAskReceipt{
		SourceID: fixture.SourceID, ID: ask.ID, Ask: newShapedAsk(ask, false),
		Allocated: fixture.Allocated, Created: []string{ask.ID}, AllocatedNotCreated: notCreated,
		SourceSHA256: fixture.SourceSHA256, StoredSHA256: itemblocks.BodySHA256(ask.Question),
		Unresolved: fixtureList(fixture.Unresolved), Protected: []docs.ImportedReference{},
	}
}
