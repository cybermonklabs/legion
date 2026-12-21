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
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// askTransition is one way of closing or changing an ask's answer. Its writes are the
// transaction's (ledger): Apply and After make them in the order they run, each queued on
// ledger when the caller joined one, and the events After returns are filled in once Commit has run
// the write phase (queueEvent).
type askTransition struct {
	EventType      string
	ReplacesAnswer *time.Time
	// Apply writes the transition's answer state through the one writer of an ask's answer state
	// (docs.Ledger.PlanSettle, queued on ledger), and leaves what that write states on the ask's
	// node in held: closeAskTx queues its append under the transition's event, right after that
	// event.
	Apply func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error)
	// Payload builds the event's payload from the one every transition carries (the ask after
	// the transition, whose thread_logins the event's insert reads); nil appends that payload as
	// it is.
	Payload func(model.AskEventPayload) any
	// After runs once the transition's own event is appended, still inside the
	// transaction; the events it returns are published with it.
	After func(context.Context, pgx.Tx, *docs.Ledger, model.Ask) ([]*model.Event, error)
}

// answerRevision is the question revision a human reviewed before choosing an answer.
// A nil EditedAt represents an ask that had not yet been edited.
type answerRevision struct {
	EditedAt *string
}

// answerOptions are what an answer write carries beyond its selection and text, each optional:
// Revision is the question revision the human reviewed (the answer route always sends one),
// ReplacesAnswer the `at` of the current answer a change replaces, WriteBlock writes a block
// ask's answer into its document, and NamedTargets are the routes of the agents and roles the
// answer's text names (answerPartiesOf), which the ask.answered event records for the outbox to
// send it to (model.AskAnsweredEventPayload.NamedTargets). Only recordAnswer sets them, for both
// routes that answer (answerAsk and putAskStateV2) and for no answer an approve-only token makes:
// the review route's answer of an approval request records none.
type answerOptions struct {
	Revision       *answerRevision
	ReplacesAnswer *time.Time
	WriteBlock     func(context.Context, pgx.Tx, model.Ask, model.AskAnswer) error
	NamedTargets   []string
}

// answerTransition records a human answer. Approval asks have their review options and always name
// the document's latest settled version, since every version write moves the open request to it
// (docs.MoveApprovalAsk) and stamps edited_at, so the revision, which the answer route requires,
// refuses an answer to a version the human was not shown (ASK_EDITED). Questions accept their
// configured options. text comes with line feeds alone, as each caller reads it (recordAnswer,
// recordReview): a block ask's answer is written into its document, where text reaches the parser
// with line feeds alone (pmdoc.LineFeeds), and the ask's row takes the same text, so settlement,
// which writes the row's answer onto the block, agrees with it.
func answerTransition(actor model.Actor, selected []string, text *string, options answerOptions) askTransition {
	var previousAnswer *model.AskAnswer
	return askTransition{
		EventType:      "ask.answered",
		ReplacesAnswer: options.ReplacesAnswer,
		Apply: func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if err := answerRefusal(ask, actor, selected, text, options.Revision, options.ReplacesAnswer); err != nil {
				return model.Ask{}, err
			}
			if ask.State == "answered" {
				previousAnswer = ask.Answer
			}
			// An answer that chose no option stores an empty list, never null.
			if selected == nil {
				selected = []string{}
			}
			// The transaction's now(): the time it started, which Postgres holds fixed for every
			// statement of it, so it is the created_at the ask.answered event's insert defaults to
			// as well. transitionAskTx read it with the ask's row and gave it to the ledger
			// (readTransitionAsk), so it costs no statement here. It is the database's clock and
			// not this host's: each process's host keeps its own clock, and this `at` is compared
			// with times the database stamped: the carry rule holds it against an approval's
			// created_at (docs.carryVerdict).
			answeredAt, err := ledger.Now(ctx)
			if err != nil {
				return model.Ask{}, err
			}
			// Act comes from the actor actingPerson handed the handler: the answer is the
			// person's, and the agent that made it for them is named beside it. A browser's
			// actor carries none, and so does a write of docs' own (the carry's answer).
			answer := model.AskAnswer{User: actor.ID, Selected: selected, Text: text, At: answeredAt.UTC(), Act: actor.Act}
			if options.WriteBlock != nil {
				if err := options.WriteBlock(ctx, tx, ask, answer); err != nil {
					return model.Ask{}, err
				}
			}
			// The answer goes through the one writer of an ask's answer state, planned here under
			// the ask's owner lock, from the last settle of this ask the ledger holds where this
			// transaction made one (Ledger.PlanSettle), and queued on the ledger: its facts on the
			// ask's node, held for the ask.answered event closeAskTx queues, then the row.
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

// answerRefusal is the refusal of actor's answer to ask, read under its owner's lock, as
// answerTransition's Apply makes it: a question edited since the revision the human reviewed;
// for an answered ask, a change of an approval's answer, one the current answer has moved past
// (replacesAnswer, which transitionAskTx holds every change of an answered ask to naming) and one
// by another person than the one who gave it; and a selection or a text the ask's kind refuses.
func answerRefusal(ask model.Ask, actor model.Actor, selected []string, text *string, revision *answerRevision, replacesAnswer *time.Time) error {
	if revision != nil && !stringPointersEqual(revision.EditedAt, ask.EditedAt) {
		return errorf(
			apicode.AskEdited,
			"the question changed after you reviewed it; review the latest version and confirm your answer",
		)
	}
	if ask.State == "answered" {
		switch {
		case ask.Kind == "approval":
			return errorf(apicode.AskApprovalReview, "an approval is a review of a document version; record a new review on the document instead")
		case !ask.Answer.At.Equal(*replacesAnswer):
			return errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
		case model.CanonicalLogin(ask.Answer.User) != model.CanonicalLogin(actor.ID):
			return errorf(apicode.NotAnswerer, "only the person who gave the current answer may change it")
		}
	}
	hasText := text != nil && strings.TrimSpace(*text) != ""
	switch ask.Kind {
	case "approval":
		if _, _, err := reviewFromAnswer(selected, text); err != nil {
			return err
		}
	default:
		if !ask.Multiple && len(selected) > 1 {
			return errorf(apicode.InvalidAnswer, "single-select asks accept at most one selected answer")
		}
		if len(selected) > 0 && !selectedOptions(ask.Options, selected) {
			return errorf(apicode.InvalidAnswer, "selected answers must be ask option labels")
		}
		if len(selected) == 0 && !hasText {
			return errorf(apicode.InvalidAnswer, "answer requires a selected option or free-text answer")
		}
	}
	return nil
}

// parseAnswerPrecondition decodes one of an answer's tri-state precondition fields, named field.
// Absent → (nil, false): no precondition. JSON null → (nil, true): the precondition is that the
// value is unset. A string → it. Anything else → 400 INVALID_ANSWER.
func parseAnswerPrecondition(field string, raw json.RawMessage) (value *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errorf(apicode.InvalidAnswer, "%s must be an RFC3339 timestamp or null", field)
		}
		return &text, nil
	})
}

// parseReplacesAnswer reads expected_answer_at, the `at` of the current answer a change replaces:
// nil when absent or null (a first answer), else an RFC 3339 timestamp.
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

// answerAskInput is the body of POST /api/v1/asks/{id}/answer, and the fields of PUT
// /api/v2/asks/{id}/state's answered arm (answerAskStateInput).
type answerAskInput struct {
	Selected []string `json:"selected"`
	Text     *string  `json:"text"`
	// ExpectedEditedAt is required: an answer names the wording it answers, and a body without
	// the field is refused (400 ASK_REVISION_REQUIRED, recordAnswer below). Null is the
	// precondition that the ask has never been edited, so the field is required and nullable
	// both, which is why the handler holds the bytes unparsed (rawFieldSchemas).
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
	ask, ok := s.recordAnswer(w, r, actor, input, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

// recordAnswer answers the ask the path names as input says, for actor, once the route has read
// its body: the first answer, or a change of the current one by the person who gave it, through
// the transition engine (closeAsk), with an approval's reviews. POST /api/v1/asks/{id}/answer
// (answerAsk) and PUT /api/v2/asks/{id}/state with state answered (putAskStateV2) each answer it
// in their own shape, the /api/v2 route reading its own on the write's transaction (readBack). It
// writes a refusal itself and answers false.
func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request, actor model.Actor, input answerAskInput, readBack askReadBack) (model.Ask, bool) {
	// An agent in the person's own pod acts for them, and an answer or an approval is the person's
	// own decision, so it is refused here on both routes that answer (personPodDecisionRefusal), as
	// recordDecline refuses a decline and recordResolution the close of another session's approval
	// request. Everything else such a token writes stands.
	if err := personPodDecisionRefusal(personPodRequest(r), "an answer"); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// The acting session the body names, where the caller's credential proved none: both routes
	// decode an actor, and a personal token names its session nowhere else.
	actor, ok := s.actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	// The answer's text with line feeds alone (pmdoc.LineFeeds), read once: the ask's row, a block
	// ask's document, the parties it names and an approval's review all take this one text, and
	// every reader is shown it as the tree the server reads it into. It is bounded so, before the
	// transition opens its own transaction: it rides the ask.answered event beside the ask's
	// wording, so it takes the same bound.
	if input.Text != nil {
		lined := pmdoc.LineFeeds(*input.Text)
		input.Text = &lined
		if err := askEventBodyRefusal("text", lined); err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	expectedEditedAt, replacesAnswer, err := answerPreconditions(input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// The agents and roles the answer's text names, each of whom the outbox sends the answer to
	// beside whoever asked and each follower, read from the text as the ask stores it, with its
	// line feeds. Nothing they name refuses the answer. An approve-only token's answer names
	// nobody: Dispatch serves that token no comment and no message (approveList), so its text
	// reaches whoever asked and the followers alone.
	approveOnly := approveOnlyRequest(r)
	var named []string
	if input.Text != nil && !approveOnly {
		named = answerPartiesOf(*input.Text, s.deps.Origins)
	}
	transition := answerTransition(actor, input.Selected, input.Text, answerOptions{
		Revision:       &answerRevision{EditedAt: expectedEditedAt},
		ReplacesAnswer: replacesAnswer,
		NamedTargets:   named,
		WriteBlock: func(ctx context.Context, tx pgx.Tx, ask model.Ask, answer model.AskAnswer) error {
			if ask.BlockID == nil {
				return nil
			}
			// A copy of this ask on another document of its owner shows its state, so the
			// answer settles each copy again; the copies' pending rows are taken before this
			// document's (docs.SettleCopiesOf).
			if err := s.deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
				return err
			}
			// The answer is held on the ask's node alone. While a process of the release before
			// serves, whose page reads it from the block, the block is kept in step with it.
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			ask.State, ask.Answer = asks.StateAnswered, &answer
			// kept for one release: roll-window-attributes
			// kept for one release: stored-ask-state
			return s.deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
		},
	})
	// The approve scope an approval request's answer needs (approvalAnswerRefusal) cannot be
	// checked at the gate: an ask's kind is known only once its row is read, and reading it before
	// the transaction would decide on a row another writer could still move. It sits here instead,
	// inside Apply, under the ask's owner lock (requireOpenOwner in transitionAskTx), which every
	// writer of an ask takes first and which the transaction holds until Commit writes the queued
	// answer, so the kind checked is the kind answered.
	//
	// An approve-only token (model.Credential.ApproveOnly) reaches this answer because the approve
	// list names it on both versions (POST /api/v1/asks/{id}/answer, and PUT /api/v2/asks/{id}/state
	// for the state answered alone: approveList) for the answer of an approval request, and
	// for nothing else: an answer of any other ask, a question's free text among them, is no
	// approval, so it is refused here (approveOnlyAnswerRefusal), under the same lock and for the
	// same reason, with the approve-only checks' own code. This is the check of the write itself. A
	// keyed answer is refused before that, ahead of the keyed layer, so no key is looked up, claimed
	// or replayed for an ask the token may not answer (gateApproveOnlyAskAnswer).
	applyAnswer := transition.Apply
	transition.Apply = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
		if err := approveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return model.Ask{}, err
		}
		if err := approvalAnswerRefusal(ask, actor); err != nil {
			return model.Ask{}, err
		}
		return applyAnswer(ctx, tx, ledger, ask, held)
	}
	// An approval ask's answer is a review of every document it names, each pinned to the version
	// its question named: that document's latest settled one, which every version write moves the
	// request to, and the one the human reviewed (revision). A request naming a spec and its
	// issue's Verification document writes one review on each (approvalDocuments). The reviews are
	// queued on the ledger in the order the request names the documents (queueApprovalReviews), as
	// the document header's review is, so the write phase writes the rows and appends their events
	// in that order and this route publishes them.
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
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, transition, readBack)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

// askEventBodyRefusal is the refusal of text, which an ask's event carries whole, past the event's
// bound, contracts.DispatchEventBodyMax UTF-16 units: an answer's text, a resolution's reason and
// a decline's note, each named field.
func askEventBodyRefusal(field, text string) error {
	if length := itemblocks.Units16(text); length > contracts.DispatchEventBodyMax {
		return capExceededError(field, length, contracts.DispatchEventBodyMax)
	}
	return nil
}

// answerPreconditions are the two preconditions an answer names, as recordAnswer holds every
// answer to them: the revision of the wording it answers (expected_edited_at), which it must name
// (400 ASK_REVISION_REQUIRED), and the current answer a change replaces (expected_answer_at).
func answerPreconditions(input answerAskInput) (*string, *time.Time, error) {
	expectedEditedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		return nil, nil, err
	}
	if !provided {
		return nil, nil, errorf(apicode.AskRevisionRequired, "expected_edited_at is required")
	}
	replacesAnswer, err := parseReplacesAnswer(input.ExpectedAnswerAt)
	if err != nil {
		return nil, nil, err
	}
	return expectedEditedAt, replacesAnswer, nil
}

// approvalAnswerRefusal is the refusal of actor's answer to ask, and nil where actor may answer it:
// answering an approval request approves its document, so it needs the approve scope beside the
// person scope the answer's routes declare. The refusal is the gate's own (missingScopeError),
// which writeHandlerError gives the challenge header. recordAnswer holds every answer to it, and
// PUT /api/v2/asks/{id}/state holds the answer it would answer as it stands (putAskStateV2), so
// the no-op tells no caller that may not approve that its approval stands.
func approvalAnswerRefusal(ask model.Ask, actor model.Actor) error {
	if ask.Kind == "approval" && !actor.Act.Holds(model.ScopeApprove) {
		return missingScopeError(model.ScopeApprove,
			"this request's credential does not hold the approve scope, which answering an approval request requires")
	}
	return nil
}

// answerPartiesOf is the route of each agent and each role an answer's text names, each once and
// in the order the text names them, read with the shared reader (text.ExtractAt) by the rules a
// comment's body is read by (readBodyParties): a reference inside code names nobody and a named
// person is not told. Unlike a comment, an answer is refused for nothing it names: a reference
// whose route model.ParseRoute cannot read names nobody, and the routes take no cap, as an ask's
// followers take none. Nil for a text that names no agent and no role. recordAnswer reads none
// for an answer an approve-only token makes (approveOnlyRequest).
func answerPartiesOf(answer string, origins text.Origins) []string {
	var parties commentParties
	readBodyParties(&parties, map[string]struct{}{}, text.ExtractAt(answer, origins))
	return parties.targets
}

// resolveAskInput is the body of POST /api/v1/asks/{id}/resolve.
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
	ask, ok := s.recordResolution(w, r, actor, input.Kind, input.Reason, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

// recordResolution resolves or retracts the ask the path names without an answer, for actor, once
// the route has read its body: kind is retracted or resolved, and reason is required, held to the
// event's bound and to no opening of the settlement's own. POST /api/v1/asks/{id}/resolve
// (resolveAsk) and PUT /api/v2/asks/{id}/state with state resolved or retracted (putAskStateV2)
// each answer it in their own shape, the /api/v2 route reading its own on the write's transaction
// (readBack). It writes a refusal itself and answers false.
func (s *server) recordResolution(w http.ResponseWriter, r *http.Request, actor model.Actor, kind, reason string, readBack askReadBack) (model.Ask, bool) {
	kind = strings.TrimSpace(kind)
	// The reason is markdown every reader of the resolution is shown as the tree the server reads
	// it into, so it is read with line feeds alone (pmdoc.LineFeeds), as a comment's body is,
	// before any rule below reads it.
	reason = strings.TrimSpace(pmdoc.LineFeeds(reason))
	if err := resolutionInputRefusal(kind, reason); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// Read before closeAsk opens its transaction, for the approval request's check in Apply.
	person, pod := s.callerHoldsScope(r, model.ScopePerson), personPodRequest(r)
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, askTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if err := approvalCloseRefusal(ask, actor, person, pod); err != nil {
				return model.Ask{}, err
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			// ctx is joined to the transaction's ledger (closeAsk), so the resolution's write is
			// queued there, after the block's writes.
			return docs.WriteAskResolution(ctx, tx, ask, kind, reason, actor, held)
		},
	}, readBack)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

// resolutionInputRefusal is recordResolution's refusal of a resolution's kind, trimmed, and its
// reason, trimmed and read with line feeds alone: a kind that is neither retracted nor resolved, a
// blank reason, one past the event's bound (askEventBodyRefusal), and one that opens with the words
// that mark a retraction the document's settlement wrote.
func resolutionInputRefusal(kind, reason string) error {
	if kind != "retracted" && kind != "resolved" {
		return errorf(apicode.InvalidResolution,
			"%s", `resolution kind must be "retracted" or "resolved", not `+strconv.Quote(kind))
	}
	if reason == "" {
		return errorf(apicode.InvalidResolution, "resolution requires a kind and reason")
	}
	// A resolution's reason rides the ask.resolved event, so it takes the event's bound; before
	// the transition opens its transaction, so nothing is written.
	if err := askEventBodyRefusal("reason", reason); err != nil {
		return err
	}
	// Settlement's own retraction reason is how a resolution written before this rule is
	// recognised as settlement's, and such a resolution is restored when its block comes back.
	// A caller writing that reason would have their retract undone, so it is not theirs to
	// write.
	if strings.HasPrefix(reason, docs.SettlementRetractionReason) {
		return errorf(apicode.InvalidResolution,
			"%s", "reason may not begin with "+strconv.Quote(docs.SettlementRetractionReason)+", which marks a retraction the document's settlement wrote")
	}
	return nil
}

// approvalCloseRefusal is the refusal of a resolve or a retraction of ask, read under its owner's
// lock, by actor, person saying whether the credential holds the person scope and pod whether it
// is a person's pod's token (personPodRequest). An approval request waits on its person's review,
// so closing it without an answer is the asking session's act or the person's, by editAsk's rule
// for a reword: another session, on a credential without the person scope, is refused. A person's
// pod's token holds the person scope but is an agent acting for the person, so it may close only
// an approval request its own session asked for: closing another session's is the person's
// decision, refused as recordAnswer refuses the pod an approval. recordResolution's Apply decides
// it after the locked read's state checks, so a closed request answers its state's refusal first,
// and the rolled-back transaction writes nothing. Unlike a reword, a permitted close is recorded
// as the actor that made it, a person's credential naming a session as that session.
func approvalCloseRefusal(ask model.Ask, actor model.Actor, person, pod bool) error {
	if ask.Kind == "approval" && pod && !ask.Author.SameAs(actor) {
		return errorf(apicode.PersonPodToken,
			"this request's credential is a person's pod's token, which acts for its person but is not that person, and closing another session's approval request is the person's own decision: nothing was recorded")
	}
	if ask.Kind == "approval" && actor.Kind == "session" && !person && !ask.Author.SameAs(actor) {
		return errorf(apicode.NotAuthor,
			"only the session that asked for an approval request, or a credential holding the person scope, may resolve or retract it")
	}
	return nil
}

// writeClosedBlockState settles again each copy of a closed block ask on another document of its
// owner, which shows its state (docs.SettleCopiesOf), as the resolve and the decline both must,
// and keeps the ask's own block in step with its resolution while a process of the release before
// serves, whose page reads the state from the block (docs.KeepAskBlockInStep). An ask with no
// block writes nothing.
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

// declineAskInput is the body of POST /api/v1/asks/{id}/decline, and what PUT
// /api/v2/asks/{id}/state's declined arm hands recordDecline, its reason as the note
// (putAskStateV2). Both fields are optional: a person who writes no note declines all the same,
// and a browser names no acting session.
type declineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

// declineAsk records that a person chose not to answer an ask. The ask closes as every other
// resolution closes, its kind is model.AskResolutionDeclined, and the row keeps the person's
// note apart from the four sentences Dispatch writes for the asking agent
// (model.DeclineDispatchWords).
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

// recordDecline declines the ask the path names for actor, a person, once the route has read its
// body: the ask resolves with the kind declined, the note as its reason beside the words Dispatch
// writes for the asking agent. POST /api/v1/asks/{id}/decline (declineAsk) and PUT
// /api/v2/asks/{id}/state with state declined (putAskStateV2) each answer it in their own shape,
// the /api/v2 route reading its own on the write's transaction (readBack). It writes a refusal
// itself and answers false.
func (s *server) recordDecline(w http.ResponseWriter, r *http.Request, actor model.Actor, input declineAskInput, readBack askReadBack) (model.Ask, bool) {
	// A decline is the person's own word that they will not answer, as an answer is their own
	// decision, so an agent in the person's pod is refused it on both routes that decline, as
	// recordAnswer refuses it an answer (personPodDecisionRefusal).
	if err := personPodDecisionRefusal(personPodRequest(r), "a decline"); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// The acting session the body names, where the caller's credential proved none, as the
	// answer route reads it: a personal token names its session nowhere else.
	actor, ok := s.actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	// Read with line feeds alone, as recordResolution reads a reason (pmdoc.LineFeeds).
	note := ""
	if input.Note != nil {
		note = strings.TrimSpace(pmdoc.LineFeeds(*input.Note))
	}
	// The note is the resolution's reason and rides the ask.resolved event, so it takes the
	// event's bound; before the transition opens its transaction, so nothing is written.
	if err := askEventBodyRefusal("note", note); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// The resolve route refuses a reason opening with docs.SettlementRetractionReason because
	// such a reason marks a retraction settlement itself wrote, which returning the block undoes
	// (docs.settlementRetraction, which reads that prefix on a retraction alone). A decline is
	// no retraction, so no note written here can be read as settlement's work and nothing of a
	// person's words is refused for how they open.
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, askTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if err := declineKindRefusal(ask); err != nil {
				return model.Ask{}, err
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			// The decline's moment is the transaction's now(), read under the ask's owner lock, as
			// an answer's is (answerTransition): the database's clock, not this process's. The
			// dismissal closeAskTx writes for the person who declined is dated by it, and its read
			// mark is the same now(), so a filtered Move to Inbox, which compares dismissed_at with
			// the database's clock, reads the decline at the time it was made.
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

// declineKindRefusal is recordDecline's refusal of a decline of ask, an approval request, which is
// answered and never declined. recordDecline's Apply decides it for the reason recordAnswer states
// for its own kind-dependent refusal: an ask's kind is known only once its row is read, and a read
// before the transaction would decide on a row another writer could still move. Under the ask's
// owner lock, which transitionAskTx takes before it reads the row (requireOpenOwner), the kind
// refused is the kind the write would close.
func declineKindRefusal(ask model.Ask) error {
	if ask.Kind == "approval" {
		return errorf(apicode.AskNotDeclinable,
			"an approval request is answered with %s or %s; it is not declined",
			docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
	}
	return nil
}

// closeAsk applies transition to the ask id names (an open ask, or an answered one whose answer
// the transition changes), for actor, in a transaction of its own (closeAskTx), and commits it;
// readBack reads on that transaction what the route answers of the ask once the write phase has
// written the transition and before the commit (askReadBack.commit).
func (s *server) closeAsk(ctx context.Context, id string, actor model.Actor, transition askTransition, readBack askReadBack) (model.Ask, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Ask{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer discardLedger(ledger)
	ask, events, err := s.closeAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err != nil {
		return model.Ask{}, err
	}
	if err := readBack.commit(ctx, ledger, ask.ID); err != nil {
		return model.Ask{}, err
	}
	s.publish(ctx, appendedEvents(events...)...)
	// Publishing stores the trees of the texts the transition wrote: the ask event carries the
	// answer's text and the resolution's reason whole, each held to the event's bound before the
	// transaction opened.
	return ask, nil
}

// closeAskTx applies a transition to an open ask inside the caller's transaction, indexes the
// ask's parts, appends the transition's event and runs its After; the caller commits and
// publishes the events. Every write is queued on ledger, in the order made, so the copies'
// pending rows SettleCopiesOf takes come before the parts' index and the event appends, as the
// copy lock's order requires (docs.lockProjectCopies), and the events are filled in once Commit
// has run the write phase (appendedEvents).
func (s *server) closeAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string, actor model.Actor, transition askTransition) (model.Ask, []*model.Event, error) {
	// What the transition states on the ask's node waits for its event, queued below.
	var held graphstore.Uncaused
	ask, scope, err := s.transitionAskTx(ctx, tx, ledger, id, transition, &held)
	if err != nil {
		return model.Ask{}, nil, err
	}
	// A person's own answer or decline takes the ask's thread out of their Inbox (own_dismiss.go),
	// at the moment the close records; an answer or decline an agent makes for them does not.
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
	// A transition writes no question text, but it holds the ask's parts alone: an answer is a
	// part of the ask, so both transitions index the parts here, where the row write they queued
	// comes before the index, and the parts' step reconciles the question's references after them
	// and settles the ask's row of the forms queue there (questionReconciled false): a resolution
	// adds no part, but its indexing still takes the ask's state row, reconciles the links its
	// parts hold and clears owed_at, and writes every part of an ask an older build left owed. The
	// answer a transition wrote is queued before the event, so the ask's Replies rows are read by
	// the event's insert, after it.
	at := refs.AskPartsAt(ask)
	changes, err := s.queueAskParts(ctx, ledger, ask, nil, at, false, model.ReferenceChanges{})
	if err != nil {
		return model.Ask{}, nil, err
	}
	base := model.NewAskEventPayload(ask, changes, scope)
	payload := any(base)
	if transition.Payload != nil {
		payload = transition.Payload(base)
	}
	// The part edges the index above moves are new rows of this transaction, so the event stamps
	// them with its id ("ask", ask.ID) and a ?since= read lists them, as a create's and an edit's
	// do.
	event, err := s.queueLoggedEvent(ledger, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		transition.EventType, actor, payload,
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		return model.Ask{}, nil, err
	}
	// What the transition stated on the ask's node learns the event the step before appended.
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

// loadAskOwnerForTransition refuses a missing identity before the owner's closed-state check.
// readTransitionAsk resolves the canonical event id after the caller locks the owner.
func (s *server) loadAskOwnerForTransition(ctx context.Context, tx pgx.Tx, askID string) (owner, error) {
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
func (s *server) transitionAskTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string, transition askTransition, held *graphstore.Uncaused) (model.Ask, string, error) {
	own, err := s.loadAskOwnerForTransition(ctx, tx, id)
	if err != nil {
		return model.Ask{}, "", err
	}
	if err := s.requireOpenOwner(ctx, tx, own); err != nil {
		return model.Ask{}, "", err
	}
	ask, document, scope, err := readTransitionAsk(ctx, tx, ledger, id)
	if err != nil {
		return model.Ask{}, "", err
	}
	if err := document.deletedError(); err != nil {
		return model.Ask{}, "", err
	}
	if err := askStateRefusal(ask.State, transition.EventType, transition.ReplacesAnswer); err != nil {
		return model.Ask{}, "", err
	}
	applied, err := transition.Apply(ctx, tx, ledger, ask, held)
	return applied, scope, err
}

// askStateRefusal is transitionAskTx's refusal of a transition of eventType, replacing the answer
// given at replacesAnswer where it names one, of an ask in state: a change of an answer an open ask
// does not hold, a close of an answered ask and a first answer to one, any transition of a
// resolved ask, and a state no ask holds. A change of an answered ask's current answer passes,
// for the transition's Apply to check that it is the answer the human reviewed.
func askStateRefusal(state, eventType string, replacesAnswer *time.Time) error {
	switch state {
	case "open":
		if replacesAnswer != nil {
			return errorf(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
		}
	case "answered":
		switch {
		case eventType != "ask.answered":
			return errorf(apicode.AskAnswered, "ask is already answered")
		case replacesAnswer == nil:
			// A first answer to an ask someone answered first.
			return errorf(apicode.AskClosed, "ask is already answered")
		}
	case "resolved":
		return errorf(apicode.AskResolved, "ask is already resolved")
	default:
		return errorf(apicode.AskStateInvalid, "ask has an invalid state")
	}
	return nil
}

// readTransitionAsk is transitionAskTx's read phase once it holds the ask's owner lock, sent in tx
// as one batch, one round trip, since each read needs only the ask's id and none needs another's
// answer: the ask's row, its scope and the document a write of it would write (askDocument) as
// readAskForTransition reads them, with the transaction's now() and the issue, project and name of
// the document that holds the ask's block beside them; the ask's opened event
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
func readTransitionAsk(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, id string) (model.Ask, *askDocument, string, error) {
	canonical := id
	if parsed, err := uuid.Parse(id); err == nil {
		canonical = parsed.String()
	}
	var ask model.Ask
	var scope, blockIssue, blockName *string
	var block, approval askDocument
	var blockProject string
	var now time.Time
	opened := make(map[string]int64, 1)
	b := &pgx.Batch{}
	b.Queue(askForTransitionSelect+`, now(), ba.issue_key, coalesce(ba.project_key, ''), ba.name`+askForTransitionFrom, id).QueryRow(func(row pgx.Row) error {
		var err error
		ask, err = scanAskRow(row, append(askDocumentTargets(&block, &approval), &scope, &now, &blockIssue, &blockProject, &blockName)...)
		return err
	})
	events.QueueOpenedEventIDs(ctx, b, []string{canonical}, opened)
	if err := ledger.QueueAskReads(b, canonical); err != nil {
		return model.Ask{}, nil, "", err
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return model.Ask{}, nil, "", err
	}
	if err := applyOpenedEventIDs([]*model.Ask{&ask}, opened); err != nil {
		return model.Ask{}, nil, "", err
	}
	ledger.SeedNow(now)
	if ask.BlockArtifact != nil && blockName != nil {
		ledger.RegisterArtifactOwner(ask.BlockArtifact.ID, docs.ArtifactOwnerRow{
			IssueKey: blockIssue, Project: blockProject, Slug: ask.BlockArtifact.Slug, Name: *blockName,
			Primary: ask.BlockArtifact.Primary,
		})
	}
	return ask, documentOfAsk(ask, &block, &approval), deref(scope), nil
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
