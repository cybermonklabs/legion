package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/choice-offers", Versions: onlyV2, Auth: authAny,
		Scope: scopeProject, ProjectOf: projectPathIssue, Sight: sightPath,
		Resource: "choice-offers", Kind: kindCollection,
		Description: "Register a study offer before rendering its ask block, open a registered offer, or replace an unopened current offer. " +
			"The write checks the issue sequence and exact study, offer generation, document, block, presentation digest, question and ordered option labels. " +
			"A repeated write ID returns the committed receipt if the request matches. A different request with that ID is refused.",
		Body:    requestBody{Kind: bodyJSON, Type: choiceOfferInput{}},
		Shape:   routeShape{Status: http.StatusCreated, Response: choiceOfferReceipt{}},
		Handler: s.writeChoiceOffer,
		Refusals: documentRefusals(issueMissingRefusal, issueClosedRefusal, askInvalidRefusal,
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.WriteIDCarried, Code: apicode.WriteIDTaken}),
	}
})

type choiceOfferInput struct {
	model.ChoiceOffer
	docs.ChoiceOfferWords
	Action             string       `json:"action" required:"true"`
	PreviousGeneration *int64       `json:"previous_generation"`
	ExpectedSequence   *int64       `json:"expected_sequence" required:"true"`
	WriteID            string       `json:"write_id" required:"true"`
	Markdown           string       `json:"markdown"`
	Actor              *model.Actor `json:"actor"`
}

type choiceOfferReceipt struct {
	model.ChoiceOfferEvent
	IssueKey string `json:"issue_key"`
	AskID    string `json:"ask_id,omitempty"`
	EventID  int64  `json:"event_id"`
	Sequence int    `json:"sequence"`
}

func (input choiceOfferInput) check() error {
	_, artifactErr := uuid.Parse(input.ArtifactID)
	digest, digestErr := hex.DecodeString(input.PresentationSHA256)
	if artifactErr != nil || len(input.ArtifactID) != 36 || digestErr != nil || len(digest) != sha256.Size ||
		!isWriteID(input.StudyID) || !isWriteID(input.WriteID) || input.Generation <= 0 || input.BlockID == "" ||
		len(input.BlockID) > 255 || input.ExpectedSequence == nil || *input.ExpectedSequence < 0 ||
		(input.PreviousGeneration != nil && *input.PreviousGeneration <= 0) {
		return errorf(apicode.InvalidAsk, "an offer needs the issue sequence, study and write UUIDs, generation, document, block and presentation digest")
	}
	if input.Question == "" || input.Options == nil {
		return errorf(apicode.InvalidAsk, "an offer needs its question and ordered option labels")
	}
	switch input.Action {
	case "register":
		if input.Markdown != "" && input.PreviousGeneration == nil {
			return nil
		}
	case "open", "replace":
		if input.Markdown == "" && (input.Action != "replace" || input.PreviousGeneration != nil) {
			return nil
		}
	}
	return errorf(apicode.InvalidAsk, "register needs the reviewed block markdown, and replace needs the previous generation")
}

func (s *server) writeChoiceOffer(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	input := v2Body[choiceOfferInput](r)
	if err := input.check(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	receipt, err := s.commitChoiceOffer(r.Context(), key, actor, input)
	if errors.Is(err, docs.ErrChoiceConflict) {
		err = errorf(apicode.IssueChanged, "%s", err.Error())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, receipt)
}

func (s *server) commitChoiceOffer(ctx context.Context, key string, actor model.Actor, input choiceOfferInput) (choiceOfferReceipt, error) {
	basis, err := json.Marshal(struct {
		IssueKey  string
		ActorKind string
		ActorID   string
		Input     choiceOfferInput
	}{key, actor.Kind, actor.ID, input})
	if err != nil {
		return choiceOfferReceipt{}, err
	}
	digest := sha256.Sum256(basis)
	requestSHA := hex.EncodeToString(digest[:])
	tx, err := s.begin(ctx)
	if err != nil {
		return choiceOfferReceipt{}, err
	}
	defer tx.Rollback(ctx)
	_, open, err := ownerStatus(ctx, issueOwner(key), lockedOwnerRead(tx), refusesDeleted)
	if err != nil {
		return choiceOfferReceipt{}, err
	}
	if previous, found, err := replayChoiceOffer(ctx, tx, key, input.WriteID, requestSHA); found || err != nil {
		return previous, err
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return choiceOfferReceipt{}, err
	}
	var seq int64
	if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		return choiceOfferReceipt{}, err
	}
	if seq != *input.ExpectedSequence {
		return choiceOfferReceipt{}, errorf(apicode.IssueChanged, "the issue's last sequence is %d, expected %d", seq, *input.ExpectedSequence)
	}
	joined, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	marked := model.ChoiceOfferEvent{ChoiceOffer: input.ChoiceOffer, PreviousGeneration: input.PreviousGeneration,
		WriteID: input.WriteID, RequestSHA256: requestSHA}
	var askID string
	var event *model.Event
	if input.Action == "register" {
		if err := ledger.RegisterChoiceOffer(joined, key, input.ChoiceOffer, input.ChoiceOfferWords, input.Markdown, actor); err != nil {
			return choiceOfferReceipt{}, err
		}
		event, err = s.queueEvent(ledger, issueOwner(key).event("choice.offer_registered", actor, marked))
	} else {
		askID, event, err = ledger.OpenChoiceOffer(joined, key, &marked, input.ChoiceOfferWords, input.Action == "replace", actor)
	}
	if err != nil {
		return choiceOfferReceipt{}, err
	}
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into event_write_ids (write_id, event_id, issue_key) values ($1, $2, $3)`, input.WriteID, event.ID, key)
		return writeIDTaken(err, input.WriteID)
	}); err != nil {
		return choiceOfferReceipt{}, err
	}
	if input.Action == "register" {
		s.publish(ctx, *event)
	}
	return choiceOfferReceipt{ChoiceOfferEvent: marked, IssueKey: key, AskID: askID, EventID: event.ID, Sequence: event.Seq}, nil
}

func replayChoiceOffer(ctx context.Context, tx pgx.Tx, key, writeID, requestSHA string) (choiceOfferReceipt, bool, error) {
	var receipt choiceOfferReceipt
	var stored *json.RawMessage
	err := tx.QueryRow(ctx, `select w.issue_key, e.id, e.seq,
		case e.type when 'ask.opened' then e.payload->'choice_offer' when 'choice.offer_registered' then e.payload end,
		case e.type when 'ask.opened' then coalesce(e.payload->>'id', '') else '' end
		from event_write_ids w join events e on e.id = w.event_id where w.write_id = $1`, writeID).
		Scan(&receipt.IssueKey, &receipt.EventID, &receipt.Sequence, &stored, &receipt.AskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return choiceOfferReceipt{}, false, nil
	}
	if err != nil {
		return choiceOfferReceipt{}, false, err
	}
	if stored == nil || receipt.IssueKey != key {
		return choiceOfferReceipt{}, true, errorf(apicode.WriteIDTaken, "the write ID belongs to a different request")
	}
	if err := json.Unmarshal(*stored, &receipt.ChoiceOfferEvent); err != nil {
		return choiceOfferReceipt{}, true, err
	}
	if receipt.RequestSHA256 != requestSHA {
		return choiceOfferReceipt{}, true, errorf(apicode.WriteIDTaken, "the write ID belongs to a different request")
	}
	return receipt, true, nil
}
