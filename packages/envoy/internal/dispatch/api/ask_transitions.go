package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type askTransition struct {
	EventType      string
	ReplacesAnswer *time.Time
	Apply          func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error)
	Payload        func(model.AskEventPayload) any
	After          func(context.Context, pgx.Tx, *docs.Ledger, model.Ask) ([]*model.Event, error)
}

type answerRevision struct {
	EditedAt *string
}

type answerOptions struct {
	Revision       *answerRevision
	ReplacesAnswer *time.Time
	WriteBlock     func(context.Context, pgx.Tx, model.Ask, model.AskAnswer) error
	NamedTargets   []string
}

func answerTransition(actor model.Actor, selected []string, text *string, options answerOptions) askTransition {
	var previousAnswer *model.AskAnswer
	return askTransition{
		EventType:      "ask.answered",
		ReplacesAnswer: options.ReplacesAnswer,
		Apply: func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if options.Revision != nil && !stringPointersEqual(options.Revision.EditedAt, ask.EditedAt) {
				return model.Ask{}, errorf(
					apicode.AskEdited,
					"the question changed after you reviewed it; review the latest version and confirm your answer",
				)
			}
			if ask.State == "answered" {
				switch {
				case ask.Kind == "approval":
					return model.Ask{}, errorf(apicode.AskApprovalReview, "an approval is a review of a document version; record a new review on the document instead")
				case !ask.Answer.At.Equal(*options.ReplacesAnswer):
					return model.Ask{}, errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
				case model.CanonicalLogin(ask.Answer.User) != model.CanonicalLogin(actor.ID):
					return model.Ask{}, errorf(apicode.NotAnswerer, "only the person who gave the current answer may change it")
				}
				previousAnswer = ask.Answer
			}
			hasText := text != nil && strings.TrimSpace(*text) != ""
			switch ask.Kind {
			case "approval":
				if _, _, err := reviewFromAnswer(selected, text); err != nil {
					return model.Ask{}, err
				}
			default:
				if !ask.Multiple && len(selected) > 1 {
					return model.Ask{}, errorf(apicode.InvalidAnswer, "single-select asks accept at most one selected answer")
				}
				if len(selected) > 0 && !selectedOptions(ask.Options, selected) {
					return model.Ask{}, errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
				}
				if len(selected) == 0 && !hasText {
					return model.Ask{}, errorf(apicode.InvalidAnswer, "answer requires a selected option or free-text answer")
				}
			}
			if selected == nil {
				selected = []string{}
			}
			answeredAt, err := ledger.Now(ctx)
			if err != nil {
				return model.Ask{}, err
			}
			answer := model.AskAnswer{User: actor.ID, Selected: selected, Text: text, At: answeredAt.UTC(), Act: actor.Act}
			if options.WriteBlock != nil {
				if err := options.WriteBlock(ctx, tx, ask, answer); err != nil {
					return model.Ask{}, err
				}
			}
			change := asks.Answered(answer)
			change.Who, change.At, change.Held = actor, answer.At, held
			settled, err := ledger.PlanSettle(ctx, ask.ID, change)
			if err != nil {
				return model.Ask{}, err
			}
			if err := ledger.Queue(settled.Queue); err != nil {
				return model.Ask{}, err
			}
			ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
			return ask, nil
		},
		Payload: func(payload model.AskEventPayload) any {
			return model.AskAnsweredEventPayload{
				AskEventPayload: payload,
				PreviousAnswer:  previousAnswer,
				NamedTargets:    options.NamedTargets,
			}
		},
	}
}

func parseAnswerPrecondition(field string, raw json.RawMessage) (value *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errorf(apicode.InvalidAnswer, "%s must be an RFC3339 timestamp or null", field)
		}
		return &text, nil
	})
}

func parseReplacesAnswer(raw json.RawMessage) (*time.Time, error) {
	text, _, err := parseAnswerPrecondition("expected_answer_at", raw)
	if err != nil || text == nil {
		return nil, err
	}
	value, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return nil, errorf(apicode.InvalidAnswer, "expected_answer_at must be an RFC3339 timestamp or null")
	}
	return &value, nil
}

type answerAskInput struct {
	Selected         []string        `json:"selected"`
	Text             *string         `json:"text"`
	ExpectedEditedAt json.RawMessage `json:"expected_edited_at" required:"true"`
	ExpectedAnswerAt json.RawMessage `json:"expected_answer_at"`
	Actor            *model.Actor    `json:"actor"`
}

func (s *server) answerAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input answerAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var people []string
	ask, ok := s.recordAnswer(w, r, actor, input, nil, &people)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, askMentionResponse{shapedAsk: newShapedAsk(ask, wantsDisplayTrees(r)), People: people})
}

func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request, actor model.Actor, input answerAskInput, readBack askReadBack, people *[]string) (model.Ask, bool) {
	// own decision, so it is refused here on both routes that answer (refusePersonPodDecision), as
	if refusePersonPodDecision(w, r, "an answer") {
		return model.Ask{}, false
	}
	actor, ok := actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	if input.Text != nil {
		lined := pmdoc.LineFeeds(*input.Text)
		input.Text = &lined
		if length := text.Units16(lined); length > contracts.DispatchEventBodyMax {
			capExceeded(w, r, "text", length, contracts.DispatchEventBodyMax)
			return model.Ask{}, false
		}
	}
	expectedEditedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !provided {
		writeError(w, r, apicode.AskRevisionRequired, "expected_edited_at is required")
		return model.Ask{}, false
	}
	replacesAnswer, err := parseReplacesAnswer(input.ExpectedAnswerAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	approveOnly := approveOnlyRequest(r)
	var named commentParties
	if input.Text != nil && !approveOnly {
		readBodyParties(&named, map[string]struct{}{}, pmdoc.ReadBodyReferences(*input.Text, s.deps.Origins))
	}
	transition := answerTransition(actor, input.Selected, input.Text, answerOptions{
		Revision:       &answerRevision{EditedAt: expectedEditedAt},
		ReplacesAnswer: replacesAnswer,
		NamedTargets:   named.targets,
		WriteBlock: func(ctx context.Context, tx pgx.Tx, ask model.Ask, answer model.AskAnswer) error {
			if ask.BlockID == nil {
				return nil
			}
			if err := s.deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
				return err
			}
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			ask.State, ask.Answer = asks.StateAnswered, &answer
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			return s.deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
		},
	})
	applyAnswer := transition.Apply
	transition.Apply = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
		if err := approveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return model.Ask{}, err
		}
		if err := approvalAnswerRefusal(ask, actor); err != nil {
			return model.Ask{}, err
		}
		written, err := applyAnswer(ctx, tx, ledger, ask, held)
		if err != nil {
			return model.Ask{}, err
		}
		if err := queuePersonMentions(ctx, tx, ledger, inbox.MentionWrite{
			ThreadID: written.ID, Kind: "ask", IssueKey: written.IssueKey, ArtifactID: written.ArtifactID,
			ID: written.ID, At: written.Answer.At, Author: actor,
		}, named.people, nil, people); err != nil {
			return model.Ask{}, err
		}
		return written, nil
	}
	transition.After = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) ([]*model.Event, error) {
		if ask.Kind != "approval" {
			return nil, nil
		}
		state, reason, err := reviewFromAnswer(input.Selected, input.Text)
		if err != nil {
			return nil, err
		}
		artifact, err := s.loadArtifact(ctx, tx, ask.Approval.ArtifactID)
		if err != nil {
			return nil, err
		}
		lead := ask.Approval.Document(artifact.ID)
		if lead == nil {
			return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", ask.ID, artifact.ID)
		}
		_, reviewEvents, err := s.queueApprovalReviews(ctx, tx, ledger, artifact, ask.Approval, *lead, state, actor, reason, new(ask.ID))
		if err != nil {
			return nil, err
		}
		return reviewEvents, nil
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, transition, readBack)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func approvalAnswerRefusal(ask model.Ask, actor model.Actor) error {
	if ask.Kind == "approval" && !actor.Act.Holds(model.ScopeApprove) {
		return missingScopeError(model.ScopeApprove,
			"this request's credential does not hold the approve scope, which answering an approval request requires")
	}
	return nil
}

type resolveAskInput struct {
	Kind   string       `json:"kind" required:"true"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) resolveAsk(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input resolveAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor, ok = s.askCloser(w, r, actor, input.Actor, func() (model.Actor, error) {
		ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
		return ask.Author, err
	}); !ok {
		return
	}
	ask, ok := s.recordResolution(w, r, actor, input.Kind, input.Reason, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

func (s *server) askCloser(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor, author func() (model.Actor, error)) (model.Actor, bool) {
	if actor.Kind != "session" || !actsAsPerson(r, s.callerHoldsScope(r, model.ScopePerson)) {
		return actor, true
	}
	asker, err := author()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if asker.SameAs(actor) {
		return actor, true
	}
	return s.personWithAgent(w, r, supplied)
}

func (s *server) recordResolution(w http.ResponseWriter, r *http.Request, actor model.Actor, kind, reason string, readBack askReadBack) (model.Ask, bool) {
	kind = strings.TrimSpace(kind)
	reason = strings.TrimSpace(pmdoc.LineFeeds(reason))
	if kind != "retracted" && kind != "resolved" {
		writeError(w, r, apicode.InvalidResolution,
			`resolution kind must be "retracted" or "resolved", not `+strconv.Quote(kind))
		return model.Ask{}, false
	}
	if reason == "" {
		writeError(w, r, apicode.InvalidResolution, "resolution requires a kind and reason")
		return model.Ask{}, false
	}
	if length := text.Units16(reason); length > contracts.DispatchEventBodyMax {
		capExceeded(w, r, "reason", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	if strings.HasPrefix(reason, docs.SettlementRetractionReason) {
		writeError(w, r, apicode.InvalidResolution,
			"reason may not begin with "+strconv.Quote(docs.SettlementRetractionReason)+", which marks a retraction the document's settlement wrote")
		return model.Ask{}, false
	}
	pod := personPodRequest(r)
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, askTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if ask.Kind == "approval" && actor.Kind == "session" && !ask.Author.SameAs(actor) {
				if pod {
					return model.Ask{}, errorf(apicode.PersonPodToken,
						"this request's credential is a person's pod's token, which acts for its person but is not that person, and closing another session's approval request is the person's own decision: nothing was recorded")
				}
				return model.Ask{}, errorf(apicode.NotAuthor,
					"only the session that asked for an approval request, or a credential holding the person scope, may resolve or retract it")
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolution(ctx, tx, ask, kind, reason, actor, held)
		},
	}, readBack)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) writeClosedBlockState(ctx context.Context, ask model.Ask, actor model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if err := s.deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
		return err
	}
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	ask.State = asks.StateResolved
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	return s.deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
}

type declineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) declineAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input declineAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask, ok := s.recordDecline(w, r, actor, input, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

func (s *server) recordDecline(w http.ResponseWriter, r *http.Request, actor model.Actor, input declineAskInput, readBack askReadBack) (model.Ask, bool) {
	// recordAnswer refuses it an answer (refusePersonPodDecision).
	if refusePersonPodDecision(w, r, "a decline") {
		return model.Ask{}, false
	}
	actor, ok := actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	note := ""
	if input.Note != nil {
		note = strings.TrimSpace(pmdoc.LineFeeds(*input.Note))
	}
	if length := text.Units16(note); length > contracts.DispatchEventBodyMax {
		capExceeded(w, r, "note", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, askTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if ask.Kind == "approval" {
				return model.Ask{}, errorf(apicode.AskNotDeclinable,
					"an approval request is answered with %s or %s; it is not declined",
					docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			var declinedAt time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&declinedAt); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolutionAt(ctx, tx, ask, model.AskResolutionDeclined, note, actor, declinedAt.UTC(), held)
		},
	}, readBack)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) closeAsk(ctx context.Context, id string, actor model.Actor, transition askTransition, readBack askReadBack) (model.Ask, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Ask{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	ask, events, err := s.closeAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err != nil {
		return model.Ask{}, err
	}
	if err := readBack.commit(ctx, ledger, ask.ID); err != nil {
		return model.Ask{}, err
	}
	s.publish(ctx, appendedEvents(events...)...)
	return ask, nil
}

func (s *server) closeAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string, actor model.Actor, transition askTransition) (model.Ask, []*model.Event, error) {
	var held graphstore.Uncaused
	ask, scope, blockHeld, err := s.transitionAskTx(ctx, tx, ledger, id, transition, &held)
	if err != nil {
		return model.Ask{}, nil, err
	}
	if login := directPersonLogin(actor); login != "" {
		var closedAt *time.Time
		switch {
		case transition.EventType == "ask.answered" && ask.Answer != nil && login == model.CanonicalLogin(ask.Answer.User):
			closedAt = &ask.Answer.At
		case ask.Resolution != nil && ask.Resolution.Kind == model.AskResolutionDeclined:
			closedAt = &ask.Resolution.At
		}
		if closedAt != nil {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				queueOwnReplyDismissal(ctx, b, login, ask.ID, *closedAt)
				return nil
			}); err != nil {
				return model.Ask{}, nil, err
			}
		}
	}
	at := refs.AskPartsAt(ask)
	changes, err := s.queueAskParts(ctx, ledger, ask, refs.AskIndexedText(ask, blockHeld), nil, at, false, model.ReferenceChanges{})
	if err != nil {
		return model.Ask{}, nil, err
	}
	base := model.NewAskEventPayload(ask, changes, scope)
	payload := any(base)
	if transition.Payload != nil {
		payload = transition.Payload(base)
	}
	event, err := s.queueLoggedEvent(ledger, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		transition.EventType, actor, payload,
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		return model.Ask{}, nil, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.Ask{}, nil, err
	}
	events := []*model.Event{event}
	if transition.After != nil {
		more, err := transition.After(ctx, tx, ledger, ask)
		if err != nil {
			return model.Ask{}, nil, err
		}
		events = append(events, more...)
	}
	return ask, events, nil
}

const askOwnerForTransitionQuery = `
		select ` + askOwnerColumns + `,
			case when not ` + events.AskOpenedEventExistsSQL + ` then a.id::text end
		` + askOwnerByID

func (s *server) loadAskOwnerForTransition(ctx context.Context, tx pgx.Tx, askID string) (owner, error) {
	if hidesID(ctx, askID) {
		return owner{}, pgx.ErrNoRows
	}
	var issueKey, artifactID, missingIdentityOf *string
	if err := tx.QueryRow(ctx, askOwnerForTransitionQuery, askID).Scan(&issueKey, &artifactID, &missingIdentityOf); err != nil {
		return owner{}, err
	}
	if missingIdentityOf != nil {
		return owner{}, missingAskOpenedEvent(*missingIdentityOf)
	}
	return ownerOf(issueKey, artifactID), nil
}

// transitionAskTx reads an open ask under its owner's lock and applies a transition inside the
// caller's transaction, leaving in held what it states on the ask's node; it appends no event. It
// answers the ask's scope at the write beside it, which the transition's event names. Every read
// the transition plans from after the lock goes out in one batch (readTransitionAsk).
//
// An ask of a document an earlier build marked deleted is refused 410 ARTIFACT_DELETED
// (askDocument.deletedError) before its state is read: an answer, a change of an answer, a decline
// and a resolve alike, so the ask and the document stay as they were. An answered ask of a deleted
// document stays answered, and a change of that answer would write its block into the deleted
// document (recordAnswer's WriteBlock: docs.SettleCopiesOf, docs.KeepAskBlockInStep), as a resolve
// or a decline would (writeClosedBlockState); an ask that build's delete withdrew is refused for
// the delete rather than for being resolved. The document's row is read with the ask in tx
// (readTransitionAsk), under the owner's lock (a block ask's owner is its block document's), and
// no route of this build writes or clears the mark, so the mark read is the mark as it stands.
func (s *server) transitionAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string, transition askTransition, held *graphstore.Uncaused) (model.Ask, string, bool, error) {
	own, err := s.loadAskOwnerForTransition(ctx, tx, id)
	if err != nil {
		return model.Ask{}, "", false, err
	}
	if err := s.requireOpenOwner(ctx, tx, own); err != nil {
		return model.Ask{}, "", false, err
	}
	ask, document, scope, blockHeld, err := readTransitionAsk(ctx, tx, ledger, id)
	if err != nil {
		return model.Ask{}, "", false, err
	}
	if err := document.deletedError(); err != nil {
		return model.Ask{}, "", false, err
	}
	switch ask.State {
	case "open":
		if transition.ReplacesAnswer != nil {
			return model.Ask{}, "", false, errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
		}
	case "answered":
		switch {
		case transition.EventType != "ask.answered":
			return model.Ask{}, "", false, errorf(apicode.AskAnswered, "ask is already answered")
		case transition.ReplacesAnswer == nil:
			// A first answer to an ask someone answered first.
			return model.Ask{}, "", false, errorf(apicode.AskClosed, "ask is already answered")
		}
	case "resolved":
		return model.Ask{}, "", false, errorf(apicode.AskResolved, "ask is already resolved")
	default:
		return model.Ask{}, "", false, errorf(apicode.AskStateInvalid, "ask has an invalid state")
	}
	applied, err := transition.Apply(ctx, tx, ledger, ask, held)
	return applied, scope, blockHeld, err
}

// readTransitionAsk is transitionAskTx's read phase once it holds the ask's owner lock, sent in tx
// as one batch, one round trip, since each read needs only the ask's id and none needs another's
// answer: the ask's row, its scope and the document a write of it would write (askDocument) as
// readAskForTransition reads them, with the transaction's now(), the issue, project and name of
// the document that holds the ask's block, and whether that document's block index holds the
// block (refs.AskBlockHeldSQL, which decides what the ask's own indexes read of its text) beside
// them; the ask's opened event
// (events.QueueOpenedEventIDs); and the reads the ledger's plans of the ask make
// (docs.Ledger.QueueAskReads), what its row and node hold of its answer state and its part index.
// The ledger is given that now() (docs.Ledger.SeedNow), the time an answer records, so no later
// read of it costs a statement, and that document's row (docs.Ledger.RegisterArtifactOwner), which
// the document service's first reads of the document's owner take rather than reading it again:
// an answer or a resolution of a block ask writes its block, and settles the copies of it its
// document's owner holds.
//
// The batch goes out after requireOpenOwner's has returned, never in it: beside an earlier build
// in the fleet, store.LockOwnerAndRead drops the answer of the read it guards and runs that read
// again behind the owner's row, so a read in that batch could run before the row is locked. Its
// results are read in order up to the first statement that fails, whose error is the one answered
// rather than the aborted transaction's that every statement after it reports; an ask whose row
// is gone answers pgx.ErrNoRows, as readAskForTransition does.
//
// The opened event and the ledger's reads take the id as the ask's row and its events spell it,
// which readAskForTransition reads from the row: here they go out beside the row, so they take id
// as uuid.Parse spells it, and every caller's id is one it parses (the routes canonicalize the
// path's id, canonicalizeUUIDPath, and the review route passes a row's).
func readTransitionAsk(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string) (model.Ask, *askDocument, string, bool, error) {
	canonical := id
	if parsed, err := uuid.Parse(id); err == nil {
		canonical = parsed.String()
	}
	var ask model.Ask
	var scope, blockIssue, blockName *string
	var block, approval askDocument
	var blockProject string
	var now time.Time
	var blockHeld bool
	opened := make(map[string]int64, 1)
	b := &pgx.Batch{}
	b.Queue(askForTransitionSelect+`, now(), ba.issue_key, coalesce(ba.project_key, ''), ba.name, `+refs.AskBlockHeldSQL("a")+askForTransitionFrom, id).QueryRow(func(row pgx.Row) error {
		var err error
		ask, err = scanAskRow(row, append(askDocumentTargets(&block, &approval), &scope, &now, &blockIssue, &blockProject, &blockName, &blockHeld)...)
		return err
	})
	events.QueueOpenedEventIDs(ctx, b, []string{canonical}, opened)
	if err := ledger.QueueAskReads(b, canonical); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	if err := applyOpenedEventIDs([]*model.Ask{&ask}, opened); err != nil {
		return model.Ask{}, nil, "", false, err
	}
	ledger.SeedNow(now)
	if ask.BlockArtifact != nil && blockName != nil {
		ledger.RegisterArtifactOwner(ask.BlockArtifact.ID, docs.ArtifactOwnerRow{
			IssueKey: blockIssue, Project: blockProject, Slug: ask.BlockArtifact.Slug, Name: *blockName,
			Primary: ask.BlockArtifact.Primary,
		})
	}
	return ask, documentOfAsk(ask, &block, &approval), deref(scope), blockHeld, nil
}

func selectedOptions(options []model.AskOption, selected []string) bool {
	labels := make(map[string]struct{}, len(options))
	for _, option := range options {
		labels[option.Label] = struct{}{}
	}
	seen := make(map[string]struct{}, len(selected))
	for _, value := range selected {
		if _, exists := labels[value]; !exists {
			return false
		}
		if _, duplicate := seen[value]; duplicate {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}
