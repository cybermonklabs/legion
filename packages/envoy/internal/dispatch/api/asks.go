package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const maxAskOptions = 8
const maxAskInputUnits = 1000

const (
	askHintLimit         = 8
	askQuestionHintLimit = 120
)

func (s *server) askIDInputForOwner(ctx context.Context, q queryer, who model.Actor, owner owner) error {
	asks, _, err := s.readOwnerAsks(ctx, q, who, owner, "open")
	if err != nil {
		return err
	}
	scope := "this document's"
	if owner.IssueKey != nil {
		scope = "this issue's"
	}
	hints := make([]string, 0, min(len(asks), askHintLimit))
	for index, ask := range asks {
		if index == askHintLimit {
			break
		}
		hints = append(hints, ask.ID[:8]+"… "+askQuestionHint(ask.Question))
	}
	if len(hints) == 0 {
		hints = append(hints, "none")
	}
	return errorf(apicode.AskIDInput, "ask IDs are UUIDs; use the full ask ID; %s open asks: %s", scope, strings.Join(hints, ", "))
}

func askQuestionHint(question string) string {
	oneLine := strings.Join(strings.Fields(question), " ")
	runes := []rune(oneLine)
	if len(runes) <= askQuestionHintLimit {
		return oneLine
	}
	return string(runes[:askQuestionHintLimit]) + "…"
}

func validateAskQuestion(question string) error {
	if strings.TrimSpace(question) == "" {
		return errorf(apicode.InvalidAsk, "ask question is required")
	}
	return nil
}

func validateAskInputLength(value, field string) error {
	if len(value) <= maxAskInputUnits {
		return nil
	}
	if units := text.Units16(value); units > maxAskInputUnits {
		err := capExceededError(field, units, maxAskInputUnits)
		err.message += fmt.Sprintf(". Shorten the %s to 1,000 characters or fewer (UTF-16 code units). Put supporting facts in the issue or in a document it links to.", field)
		return err
	}
	return nil
}

func validateAskWording(question string, options []model.AskOption) error {
	if units := docs.AskWordingUnits(question, options); units > contracts.DispatchEventBodyMax {
		return capExceededError("question and options", units, contracts.DispatchEventBodyMax)
	}
	return nil
}

func validateAskOptions(options []model.AskOption) error {
	if len(options) > maxAskOptions {
		return countExceededError(apicode.CapExceeded, "options", len(options), maxAskOptions)
	}
	seen := make(map[string]struct{}, len(options))
	for index := range options {
		label := strings.TrimSpace(options[index].Label)
		if label == "" {
			return errorf(apicode.InvalidAsk, "ask option labels are required")
		}
		if _, duplicate := seen[label]; duplicate {
			return errorf(apicode.InvalidAsk, "ask option labels must be unique")
		}
		seen[label] = struct{}{}
		options[index].Label = label
		options[index].ID = ""
	}
	return nil
}

func normalizeAskUrgency(value string) (string, error) {
	urgency := strings.TrimSpace(value)
	if urgency == "" {
		urgency = "med"
	}
	if !validUrgency(urgency) {
		return "", errorf(apicode.InvalidAsk, "ask urgency must be low, med, high, or blocking")
	}
	return urgency, nil
}

func normalizeAskKind(value string) (string, error) {
	switch kind := strings.TrimSpace(value); kind {
	case "", "question":
		return "question", nil
	case "approval":
		return "", errorf(apicode.AskKindInput, "approval asks are server-created only")
	case "action":
		return "", errorf(apicode.AskKindInput, "the action ask kind was removed; open a question with the options you want, such as Done / Can't")
	default:
		return "", errorf(apicode.AskKindInput, "ask kind must be question")
	}
}

func (s *server) createAsk(w http.ResponseWriter, r *http.Request) {
	s.createAskFor(w, r, issueOwner(r.PathValue("key")))
}

type createAskInput struct {
	Question string             `json:"question" required:"true" description:"The question, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	Kind     string             `json:"kind"`
	Options  []model.AskOption  `json:"options"`
	Multiple *bool              `json:"multiple"`
	Urgency  string             `json:"urgency"`
	Anchor   *model.AnchorInput `json:"anchor"`
	AskedOf  *string            `json:"asked_of" description:"A signed-in person's email; it stays selected even if the issue's assignee changes. When absent the issue assignee or project default receives the ask."`
	Under    *string            `json:"under" description:"The dispatch:// address of the node of the issue's conversation tree the ask is written under: the issue itself, which writes it at the top of the tree, or an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included."`
	After    *string            `json:"after" description:"With under, the dispatch:// address of the node right above the ask's place among the nodes that stand right under under, or under's own address for the first place. The ask stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the ask stands after every node under under made before it."`
	Actor    *model.Actor       `json:"actor"`
}

func (s *server) createAskFor(w http.ResponseWriter, r *http.Request, owner owner) {
	var input createAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var people []string
	opened, advice, suggestions, ok := s.openAsk(w, r, owner, input, nil, &people)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusCreated, withSuggestions(askMentionResponse{
		shapedAsk: newShapedAsk(opened.Ask, wantsDisplayTrees(r)), People: people, Under: opened.under,
	}, advice, suggestions))
}

type askReadBack func(ctx context.Context, q queryer, id string) error

func (readBack askReadBack) read(ctx context.Context, q queryer, id string) error {
	if readBack == nil {
		return nil
	}
	return readBack(ctx, q, id)
}

func (readBack askReadBack) commit(ctx context.Context, ledger *docs.Ledger, id string) error {
	if readBack == nil {
		return ledger.Commit(ctx)
	}
	return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return readBack(ctx, tx, id)
	})
}

type openedAsk struct {
	model.Ask
	under string
}

func (s *server) openAsk(
	w http.ResponseWriter, r *http.Request, owner owner, input createAskInput, readBack askReadBack, people *[]string,
) (openedAsk, *writeAdvice, *displaymodel.Suggestions, bool) {
	for index := range input.Options {
		input.Options[index].Label = pmdoc.LineFeeds(input.Options[index].Label)
		input.Options[index].Description = pmdoc.LineFeeds(input.Options[index].Description)
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return openedAsk{}, nil, nil, false
	}
	kind, err := normalizeAskKind(input.Kind)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	if err := validateAskInputLength(input.Question, "question"); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	input.Question = lineending.ToLF(input.Question)
	if err := validateAskQuestion(input.Question); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	if input.Options == nil {
		input.Options = []model.AskOption{}
	}
	if err := validateAskOptions(input.Options); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	if err := validateAskWording(input.Question, input.Options); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	multiple := false
	if input.Multiple != nil {
		multiple = *input.Multiple
	}
	urgency, err := normalizeAskUrgency(input.Urgency)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var askedOf *string
	if input.AskedOf != nil {
		canonical, err := s.allowedProjectLogin(r.Context(), *input.AskedOf, func() (string, error) {
			if hidesPathTarget(r) {
				return "", nil
			}
			project, _, err := graphstore.ScopeOf(r.Context(), s.deps.Store.Pool, owner.IssueKey, owner.ArtifactID)
			return project, err
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
		askedOf = &canonical
	}

	if err := askUnderInput(owner, input); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var reader model.Actor
	if input.Under != nil {
		if reader, ok = s.underReader(w, r); !ok {
			return openedAsk{}, nil, nil, false
		}
	}
	if owner.IssueKey != nil {
		if err := s.refuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	status, err := s.requireOpenOwnerStatus(r.Context(), tx, owner)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	place, err := askUnderPlace(r.Context(), tx, reader, deref(owner.IssueKey), input.Under)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var ask model.Ask
	var issueSpec *string
	if err := tx.QueryRow(r.Context(), `select gen_random_uuid()::text, now(), `+refs.IssueSpec(`$1::text`), owner.IssueKey).
		Scan(&ask.ID, &ask.CreatedAt, &issueSpec); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	rowID := ask.ID
	ranked, err := afterRank(r.Context(), tx, actor, deref(owner.IssueKey), deref(input.Under), input.After, graphstore.KindAsk, rowID, ask.CreatedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var waitingOnPerson string
	if readBack == nil {
		waitingOnPerson, err = askWaitingOnPerson(r.Context(), tx, owner, askedOf)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
	}
	var advice *writeAdvice
	if owner.IssueKey != nil && status != nil {
		advice = s.writeAdvice(
			r.Context(), tx, routeName(r.Context()), *owner.IssueKey, actor, adviceAsks{excluded: []string{rowID}}, *status, "ask.opened", true,
		)
	}
	anchor, artifactName, snapshot, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, docs.MarkAsk, rowID, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}

	options, err := encodeJSON(input.Options)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	author, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var anchorJSON any
	if anchor != nil {
		anchorJSON, err = encodeJSON(anchor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
	}
	project, parties, err := graphstore.ScopeOf(r.Context(), tx, owner.IssueKey, owner.ArtifactID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	var anchorArtifact *string
	if anchor != nil {
		anchorArtifact = &anchor.ArtifactID
	}
	places, err := graphstore.ReadAskPlaces(r.Context(), tx, anchorArtifact, owner.ArtifactID, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	nodes, facts, marked := graphstore.AskFacts(rowID, project, parties, actor, ask.CreatedAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	askNode := graphstore.PlanUncaused(nodes, append(append(facts, place.tuples(graphstore.KindAsk, rowID, actor, ask.CreatedAt)...), ranked...))
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, askNode)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	nodeKind, nodeAddress := graphstore.AskRowNode(rowID, marked)
	if err := queueExec(ledger, `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, created_at, node_kind, node_address, asked_of, turn)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, rowID, owner.IssueKey, owner.ArtifactID, author, input.Question, options, multiple, urgency, anchorJSON, kind, ask.CreatedAt, nodeKind, nodeAddress, askedOf, place.openingTurn(actor, askedOf)); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	if err := queuePersonMentions(r.Context(), tx, ledger, inbox.MentionWrite{
		ThreadID: rowID, Kind: "ask", ItemKind: "ask", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: rowID, At: ask.CreatedAt, Author: actor, Question: true,
	}, bodyPersonMentions(input.Question, s.deps.Origins), nil, people); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	follow := asks.PlanFollowNewAsk(rowID, actor, ask.CreatedAt)
	var followed graphstore.Uncaused
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		followed, err = follow.Queue(b, graphstore.NoEvent)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	ask.IssueKey = owner.IssueKey
	ask.ArtifactID = owner.ArtifactID
	ask.Author = actor
	ask.Question = input.Question
	ask.Options = input.Options
	ask.Multiple = multiple
	ask.Urgency = urgency
	ask.Anchor = anchor
	ask.State = "open"
	ask.Kind = kind
	ask.AskedOf = askedOf
	if anchor != nil {
		ask.AnchorArtifact, err = s.loadAskAnchorArtifact(r.Context(), tx, anchor.ArtifactID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
	}
	askChanges, err := s.queueNewAskReferences(r.Context(), tx, ledger, ask)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	appended := []*model.Event{}
	if snapshot != nil {
		snapshotEvent, err := s.commitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return openedAsk{}, nil, nil, false
		}
		appended = append(appended, snapshotEvent)
	}
	payload := model.NewAskEventPayload(ask, askChanges, refs.AskScopeOf(ask, deref(issueSpec)))
	payload.Under = place.address()
	event, err := s.queueLoggedEvent(ledger, owner.event("ask.opened", actor, payload), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, askNode, graphstore.LatestEvent)
		graphstore.QueueCaused(b, followed, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	ask.WaitingOnPerson = waitingOnPerson
	appended = append(appended, event)
	if err := readBack.commit(r.Context(), ledger, ask.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return openedAsk{}, nil, nil, false
	}
	ask.OpenedEventID = &event.ID
	s.publish(r.Context(), appendedEvents(appended...)...)
	s.storeDisplayTrees(r.Context(), ask.ID, texttrees.AskWrittenTexts(nil, ask.Question, ask.Options)...)
	source := suggestionSource{kind: "ask", askID: ask.ID, actor: actor}
	if owner.IssueKey != nil {
		source.issueKey = *owner.IssueKey
	} else if owner.ArtifactID != nil {
		source.artifactID = *owner.ArtifactID
	}
	suggestions := s.relatedCheckOf(r, relatedInput{
		text: ask.Question, title: ask.Question, source: source, question: true, record: true,
	})
	return openedAsk{Ask: ask, under: place.address()}, advice, suggestions, true
}

type editAskInput struct {
	Question    *string            `json:"question"`
	Options     *[]model.AskOption `json:"options"`
	Multiple    *bool              `json:"multiple"`
	Urgency     *string            `json:"urgency"`
	Actor       *model.Actor       `json:"actor"`
	DeleteCount *int64             `json:"delete_count" minimum:"0" description:"For an ask held in a document's block, the document's count of deletes (the delete_count its text read answers) the reword was made at; absent is 0. A reword made at another count is refused 409 and stores nothing."`
}

func (s *server) editAsk(w http.ResponseWriter, r *http.Request) {
	var input editAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask, ok := s.rewordAsk(w, r, input, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

func (s *server) rewordAsk(w http.ResponseWriter, r *http.Request, input editAskInput, readBack askReadBack) (model.Ask, bool) {
	if input.Question == nil && input.Options == nil && input.Multiple == nil && input.Urgency == nil {
		writeError(w, r, apicode.InvalidAsk, "ask edit requires at least one field")
		return model.Ask{}, false
	}
	if input.Question != nil {
		question := pmdoc.LineFeeds(*input.Question)
		input.Question = &question
	}
	if input.Options != nil {
		options := make([]model.AskOption, len(*input.Options))
		for index, option := range *input.Options {
			options[index] = model.AskOption{Label: pmdoc.LineFeeds(option.Label), Description: pmdoc.LineFeeds(option.Description)}
		}
		input.Options = &options
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return model.Ask{}, false
	}
	if input.Question != nil {
		if err := validateAskQuestion(*input.Question); err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	if input.Options != nil {
		if err := validateAskOptions(*input.Options); err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	var requestedUrgency string
	if input.Urgency != nil {
		var err error
		requestedUrgency, err = normalizeAskUrgency(*input.Urgency)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	holdsPerson := s.callerHoldsScope(r, model.ScopePerson)
	var asThePerson *model.Actor
	if actsAsPerson(r) {
		person, held := s.personWithAgent(w, r, input.Actor)
		if !held {
			return model.Ask{}, false
		}
		asThePerson = &person
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	unlockedAsk, err := s.loadAsk(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if unlockedAsk.BlockID != nil {
		if document, err := blockArtifactOf(unlockedAsk); err == nil {
			s.pauseContentWrite(r.Context(), document)
		}
	}
	if err := s.requireOpenOwner(documentCtx, tx, ownerOf(unlockedAsk.IssueKey, unlockedAsk.ArtifactID)); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, document, scope, err := s.readAskForTransition(documentCtx, tx, unlockedAsk.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := document.deletedError(); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if ask.State != "open" {
		writeError(w, r, apicode.AskNotOpen, "only open asks may be edited")
		return model.Ask{}, false
	}
	if ask.Kind == "approval" {
		writeError(w, r, apicode.AskKindFixed, "an approval ask's question and options are fixed; revise its document, then, once the human has agreed to every point in it, hand the request back with `dispatch request-approval`")
		return model.Ask{}, false
	}
	if actor.Kind == "session" && !ask.Author.SameAs(actor) {
		if !holdsPerson {
			writeError(w, r, apicode.NotAuthor,
				"only the asking session, or a credential holding the person scope, may edit an ask")
			return model.Ask{}, false
		}
		if asThePerson != nil {
			actor = *asThePerson
		}
	}

	wording := askWording{Question: input.Question, Options: input.Options, Multiple: input.Multiple}
	if input.Urgency != nil {
		wording.Urgency = &requestedUrgency
	}
	edited := wording.applyTo(ask)
	if err := validateAskWording(edited.Question, edited.Options); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, previous, event, err := s.writeAskEdit(documentCtx, tx, ledger, ask, scope, wording, actor, nil, input.DeleteCount)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := readBack.commit(r.Context(), ledger, ask.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), *event)
	s.storeDisplayTrees(r.Context(), ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, ask.Question, ask.Options), previous.Question, previous.Options)...)
	return ask, true
}

func actsAsPerson(r *http.Request) bool {
	caller, _, ok := admittedCallerOf(r)
	return ok && caller.Credential.IsPerson()
}

func (s *server) personWithAgent(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	person, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return s.actSessionFromBody(w, r, person, supplied)
}

type askWording struct {
	Question         *string
	Options          *[]model.AskOption
	Multiple         *bool
	Urgency          *string
	QuestionMarkdown bool
}

func (wording askWording) applyTo(ask model.Ask) model.Ask {
	if wording.Question != nil {
		ask.Question = *wording.Question
	}
	if wording.Options != nil {
		ask.Options = *wording.Options
	}
	if wording.Multiple != nil {
		ask.Multiple = *wording.Multiple
	}
	if wording.Urgency != nil {
		ask.Urgency = *wording.Urgency
	}
	return ask
}

func (s *server) writeAskEdit(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, scope string, wording askWording, actor model.Actor, rewrite *model.AskRewriteEdit, deleteCount *int64) (model.Ask, model.AskEditPrevious, *model.Event, error) {
	previous := model.NewAskEditPrevious(ask)
	ask = wording.applyTo(ask)
	if ask.BlockID != nil {
		blockArtifact, err := blockArtifactOf(ask)
		if err != nil {
			return model.Ask{}, previous, nil, err
		}
		edit := docs.AskBlockEdit{
			Question: wording.Question, Options: wording.Options, Multiple: wording.Multiple, Urgency: wording.Urgency,
			QuestionMarkdown: wording.QuestionMarkdown,
		}
		stored, err := s.deps.Docs.SetAskBlockText(ctx, blockArtifact, *ask.BlockID, edit, actor, documentPrecondition(nil, deleteCount))
		if err != nil {
			return model.Ask{}, previous, nil, err
		}
		ask.Question = stored.Question
		if stored.SeveralOptionLists {
			ask.Options = previous.Options
		} else {
			ask.Options = stored.Options
		}
		ask.Multiple = stored.Multiple
		ask.Urgency = stored.Urgency
	}
	options, err := encodeJSON(ask.Options)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	editedAt, err := ledger.Now(ctx)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	if err := queueExec(ledger, `
		update asks
		set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6
		where id = $1
	`, ask.ID, ask.Question, options, ask.Multiple, ask.Urgency, editedAt); err != nil {
		return model.Ask{}, previous, nil, err
	}
	ask.EditedAt = timestampPtr(&editedAt)
	held, err := refs.AskBlockHeld(ctx, tx, ask)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	indexed := refs.AskIndexedText(ask, held)
	askChanges, err := s.queueEditedReferences(ctx, tx, ledger, ask.Author, "ask", ask.ID,
		indexed.Before(previous.Question), indexed.Question)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	askChanges, err = s.queueAskParts(ctx, ledger, ask, indexed, nil, editedAt, true, askChanges)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	// An edit of an ask's words made for a run (store.WithRun, which withinGoingRun puts on a
	var askNode graphstore.Uncaused
	if askWordsChanged(previous, ask) {
		askNode, err = graphstore.PlanChangedForRun(ctx, editedAt, actor, func() (graphstore.Node, error) {
			project, parties, err := graphstore.ScopeOf(ctx, tx, ask.IssueKey, ask.ArtifactID)
			if err != nil {
				return graphstore.Node{}, err
			}
			return graphstore.AskNode(ask.ID, project, parties, ask.Author, ask.CreatedAt), nil
		})
		if err != nil {
			return model.Ask{}, previous, nil, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, askNode)
			return nil
		}); err != nil {
			return model.Ask{}, previous, nil, err
		}
	}
	payload := model.NewAskEditEventPayload(ask, previous, actor, askChanges, scope)
	if rewrite != nil {
		payload.Rewrite, payload.Quiet = rewrite, true
	}
	event, err := s.queueStampedEvent(ledger, ownerOf(ask.IssueKey, ask.ArtifactID).event("ask.edited", actor, payload), "ask", ask.ID)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, askNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.Ask{}, previous, nil, err
	}
	return ask, previous, event, nil
}

func blockArtifactOf(ask model.Ask) (string, error) {
	if ask.BlockArtifactID == nil {
		return "", fmt.Errorf("ask %q has block id without block artifact", ask.ID)
	}
	return *ask.BlockArtifactID, nil
}

type askDocument struct {
	found      bool
	slug, name *string
	deletedAt  *time.Time
	deletedBy  []byte
}

func (document *askDocument) targets() []any {
	return []any{&document.found, &document.slug, &document.name, &document.deletedAt, &document.deletedBy}
}

func (document *askDocument) deletedError() error {
	switch {
	case document == nil:
		return nil
	case !document.found:
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	artifact := model.Artifact{Slug: *document.slug, Name: *document.name}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(document.deletedAt, document.deletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return artifactDeletedError(artifact)
}

func askWordsChanged(previous model.AskEditPrevious, ask model.Ask) bool {
	return previous.Question != ask.Question || !slices.EqualFunc(previous.Options, ask.Options, func(was, now model.AskOption) bool {
		return was.Label == now.Label && was.Description == now.Description
	})
}

func timestampPtr(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := timestampValue(*value)
	return &text
}

func timestampValue(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

type openAskOwner struct {
	Issue    *inboxIssue    `json:"issue,omitempty"`
	Document *inboxDocument `json:"document,omitempty"`
}

type openAsk struct {
	ID               string                   `json:"id"`
	Ref              string                   `json:"ref"`
	Question         string                   `json:"question"`
	QuestionTree     displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Kind             string                   `json:"kind"`
	Urgency          string                   `json:"urgency"`
	CreatedAt        time.Time                `json:"created_at"`
	AgeSeconds       int64                    `json:"age_seconds"`
	Priority         *int                     `json:"priority"`
	ResolvedPriority *int                     `json:"resolved_priority"`
	PriorityFrom     *string                  `json:"priority_from"`
	Owner            openAskOwner             `json:"owner"`
	HumanReplied     bool                     `json:"human_replied"`
	LastReply        *model.AskLastReply      `json:"last_reply"`
	WaitingOn        string                   `json:"waiting_on"`
	WaitingOnPerson  string                   `json:"waiting_on_person"`
}

type openAsksResponse struct {
	SessionID      string    `json:"session_id"`
	AsOf           string    `json:"as_of"`
	OpenedSince    bool      `json:"opened_since"`
	Count          int       `json:"count"`
	WaitingOnHuman int       `json:"waiting_on_human"`
	WaitingOnAgent int       `json:"waiting_on_agent"`
	Asks           []openAsk `json:"asks"`
}

func openAsksStatement(atCut bool) string {
	scope := inboxsql.InboxAskVisible(inboxViewer) + `
				and (($1 <> '' and a.author->>'kind' = 'session' and a.author->>'id' = $1)
				or ($3 <> '' and ` + inboxsql.AskOwnerProject + ` = $3))`
	ofScope := `
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where ` + scope
	clock, source := `statement_timestamp()`, `asks a`
	anySince := `exists (select 1 from mine where $2::timestamptz is not null and created_at >= $2)`
	if atCut {
		clock = `$5::timestamptz`
		built := func(candidates string) string {
			return `(` + candidates + `) candidate
			cross join lateral (select one.* from asks one where one.id = candidate.id offset 0) a`
		}
		source = built(asof.OpenAskCandidates(clock, scope))
		anySince = `exists (select 1 from ` + built(asof.AskCandidatesSince(clock, `$2::timestamptz`, scope)) + ofScope + `)`
	}
	return `
		with recursive ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$4") + ` as arg), mine as (
			select a.id, a.issue_key, a.artifact_id, a.question, a.kind, a.urgency, a.state, a.created_at,
				a.approval, a.asked_of, a.handed_back_reply_id, a.node_kind, a.turn
			from ` + source + ofScope + `
		), subjects as (
			-- The issues of the scope's asks that are open as the listing below tests it, by their
			-- row and their node (askOpenOf), which the priority walk climbs from once for the
			-- whole answer.
			select distinct a.issue_key as key from mine a
			where ` + inboxsql.AskOpenOf("a") + ` and a.issue_key is not null
		), ` + refs.IssuePriorityTerms + `, active as (
			select
				a.id::text,
				` + inboxsql.AskItemRefExpression + ` as ref,
				a.question,
				a.kind,
				a.urgency,
				a.created_at,
				greatest(0, floor(extract(epoch from (` + clock + ` - a.created_at))))::bigint as age_seconds,
				i.priority,
				` + refs.IssuePriorityResolved + ` as resolved_priority,
				` + refs.IssuePrioritySource + ` as priority_from,
				-- The issue's assignee is not necessarily the person the question reaches.
				-- An unassigned issue carries null here; waiting_on_person resolves the explicit
				-- recipient or project default. Inbox rows carry the pair the same way.
				case
					when i.key is not null then jsonb_build_object('issue', jsonb_build_object('key', i.key, 'title', i.title, 'assignee', i.assignee))
					else jsonb_build_object('document', jsonb_build_object('project', ar.project_key, 'slug', ar.slug, 'name', ar.name))
				end as owner,
				exists (
					select 1 from comments c
					where c.ask_id = a.id and c.author->>'kind' = 'user'
				) as human_replied,
				case when lr.created_at is null then null else jsonb_build_object(
					'author', lr.author,
					'created_at', lr.created_at
				) end as last_reply,
				` + inboxsql.WaitingOnExpression + ` as waiting_on,
				` + inboxsql.AskedOfPersonExpression + ` as waiting_on_person
			from mine a` + inboxsql.AskedOfPersonJoins + `
			` + refs.IssuePriorityJoin + inboxsql.LastReplyJoin + `
			where ` + inboxsql.AskOpenOf("a") + ` and (i.key is null or i.closed_at is null)
		)
		select
			` + clock + `,
			` + anySince + `,
			coalesce((select jsonb_agg(to_jsonb(active) order by resolved_priority asc nulls last, created_at asc, id) from active), '[]'::jsonb)
	`
}

func (s *server) listOpenAsks(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.URL.Query().Get("author_session"))
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if sessionID == "" && project == "" {
		writeError(w, r, apicode.AuthorSessionOrProjectRequired, "exactly one of author_session or project is required")
		return
	}
	if sessionID != "" && project != "" {
		writeError(w, r, apicode.AuthorSessionOrProjectConflict, "author_session and project are mutually exclusive; supply exactly one")
		return
	}
	var since *time.Time
	if values, ok := r.URL.Query()["since"]; ok {
		if len(values) != 1 {
			writeError(w, r, apicode.InvalidSince, "since must be one RFC3339 timestamp")
			return
		}
		value, err := time.Parse(time.RFC3339, values[0])
		if err != nil {
			writeError(w, r, apicode.InvalidSince, "since must be an RFC3339 timestamp")
			return
		}
		since = &value
	}

	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	args := []any{sessionID, since, project, credential}
	cut, atCut := asof.CutFrom(r.Context())
	if atCut {
		args = append(args, cut.Time())
	}
	var asOf time.Time
	var openedSince bool
	var rawAsks []byte
	err = s.deps.Store.Pool.QueryRow(r.Context(), openAsksStatement(atCut), args...).Scan(&asOf, &openedSince, &rawAsks)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	asks := []openAsk{}
	if err := json.Unmarshal(rawAsks, &asks); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("decode open asks: %w", err))
		return
	}
	response := openAsksResponse{
		SessionID:   sessionID,
		AsOf:        timestampValue(asOf),
		OpenedSince: openedSince,
		Asks:        asks,
	}
	for _, ask := range asks {
		switch ask.WaitingOn {
		case "human":
			response.WaitingOnHuman++
		case "agent":
			response.WaitingOnAgent++
		default:
			s.writeHandlerError(w, r, fmt.Errorf("open ask %q has invalid waiting_on %q", ask.ID, ask.WaitingOn))
			return
		}
	}
	response.Count = len(response.Asks)
	openAsksAtTheCut(r.Context(), asks)
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range asks {
		reader.text(&asks[index].QuestionTree, asks[index].Question)
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, response)
}

type issueAskRow struct {
	shapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
	Thread    *askThread          `json:"thread,omitempty"`
}

// no page (refuseThreadPageAtCut), and its rows leave out what queueListedAsksAtTheCut names.
func (s *server) listIssueAsks(w http.ResponseWriter, r *http.Request) {
	if refuseThreadPageAtCut(w, r) {
		return
	}
	state, err := parseAskListState(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	withThread, err := parseAskListThread(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page, err := parseThreadPage(r.URL.Query())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	document := r.URL.Query()["document"]
	if len(document) > 0 && (len(document) != 1 || !canonicalUUID(document[0]) || page != nil) {
		writeError(w, r, apicode.InvalidQuery, "document must be one full document ID without thread pagination")
		return
	}
	open := r.URL.Query()["include_issue_open"]
	if len(open) > 0 && (len(open) != 1 || open[0] != "1" || len(document) != 1 || state != "all") {
		writeError(w, r, apicode.InvalidQuery, "include_issue_open=1 requires document and state=all")
		return
	}
	if page != nil {
		result, err := s.readAskThreadPage(r.Context(), who, r.PathValue("key"), state, *page, withThread, wantsDisplayTrees(r))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, result)
		return
	}
	ctx, trees := r.Context(), wantsDisplayTrees(r)
	key := r.PathValue("key")
	var asks []model.Ask
	var lastReplies map[string]model.AskLastReply
	if len(document) == 1 {
		asks, lastReplies, err = s.readDocumentIssueAskRows(ctx, who, key, document[0], state, len(open) == 1)
	} else {
		asks, lastReplies, err = s.readOwnerAskRows(ctx, who, issueOwner(key), state)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var threads *listedAskThreadRows
	if withThread {
		threads = &listedAskThreadRows{includeAnswers: true}
	}
	if err := s.readAskListDetails(ctx, nil, who, askReadPointers(asks), threads, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows := s.shapeIssueAskRows(ctx, asks, lastReplies, threads, trees)
	WriteJSON(w, http.StatusOK, rows)
}

func (s *server) readDocumentIssueAskRows(ctx context.Context, who model.Actor, key, document, state string, withOpen bool) ([]model.Ask, map[string]model.AskLastReply, error) {
	q := s.deps.Store.Pool
	copies, err := refs.DocumentCopiedFrom(ctx, q, document)
	if err != nil {
		return nil, nil, err
	}
	sources := make([]string, 0, len(copies))
	for _, copy := range copies {
		sources = append(sources, copy.Ask)
	}
	var b pgx.Batch
	var listed []model.Ask
	var replies map[string]model.AskLastReply
	queueAskReads(&b, &listed, &replies, `
		select `+inboxsql.AskReadColumns+`, `+askReaderScopeColumn(6)+` `+inboxsql.AskReadFrom+`
		where a.issue_key = $1
		  and exists (select 1 from artifacts doc where doc.id = $2::uuid and doc.issue_key = $1 and doc.kind = 'doc')
		  and (coalesce(a.block_artifact_id, (a.anchor->>'artifact_id')::uuid) = $2::uuid
		       or a.id = any($3::uuid[]) or ($5::boolean and `+asks.NodeStateOf("a")+` = 'open'))
		  and ($4::text = 'all' or `+asks.NodeStateOf("a")+` = $4)
		order by a.created_at, a.id
	`, key, document, sources, state, withOpen, refs.VisibilityArg(who))
	if err := q.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		return nil, nil, err
	}
	return listed, replies, nil
}

func parseAskListState(r *http.Request) (string, error) {
	state := r.URL.Query().Get("state")
	if state == "" {
		return "all", nil
	}
	if state != "all" && state != "open" && state != "answered" {
		return "", errorf(apicode.InvalidAskState, "state must be all, open, or answered")
	}
	return state, nil
}

func parseAskListThread(r *http.Request) (bool, error) {
	thread := r.URL.Query().Get("thread")
	if thread == "" {
		return false, nil
	}
	if thread != "1" {
		return false, errorf(apicode.InvalidAskThread, "thread must be 1 or absent")
	}
	return true, nil
}

type askRead struct {
	Ask shapedAsk `json:"ask"`
	askThread
}

func (s *server) getAsk(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	if hidesID(ctx, id) {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	trees := wantsDisplayTrees(r)
	ids := []string{id}
	var first pgx.Batch
	var ask model.Ask
	var scope *string
	first.Queue(askRowStatement(ctx), id, refs.VisibilityArg(who)).QueryRow(func(row pgx.Row) error {
		var err error
		ask, err = scanAskRowRead(row, &scope)
		return err
	})
	applyFields := queueOneAskCountsAndParts(ctx, &first, who, id)
	var thread singleAskThreadRows
	queueSingleAskThread(ctx, &first, id, &thread)
	applyCut := queueSingleAskAtTheCut(ctx, &first, ids, trees)
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask.Scope = model.ScopeNamed(scope)
	if err := applyFields([]*model.Ask{&ask}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask.Rewrite = thread.rewrite
	if !anchorAtTheCut(ctx, ask.Anchor, "/ask", applyCut(&ask)) {
		position, err := s.anchorBlock(ctx, ask.Anchor)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		ask.AnchorPosition = position
	}
	if err := s.completeSingleAskThread(ctx, who, ask.ID, &thread, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(ctx, trees)
	read := askRead{askThread: thread.shape(ask.ID, reader)}
	read.Ask.Ask = ask
	read.Ask.shape(reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, read)
}

const (
	answerEventKey        = `e.payload->>'id', e.payload->'answer'->>'at'`
	answerEventActorMatch = `e.actor->>'kind' = 'user'
		  and e.actor->>'id' = e.payload->'answer'->>'user'`
	answerEventOrder = `order by ` + answerEventKey + `, e.id asc`
)

func answerEventsQuery(columns, from, filter string) string {
	return `select distinct on (` + answerEventKey + `) ` + columns + `
		from ` + from + `
		where e.type = 'ask.answered' and ` + answerEventActorMatch + ` and ` + filter + `
		` + answerEventOrder
}

const askAnswersPresentStatement = `
		with answer_events as materialized (
			select e.id, e.payload, e.actor
			from events e
			where e.type = 'ask.answered' and e.payload->>'id' = any($1::text[])
		)
		select distinct on (` + answerEventKey + `) ` + askAnswerColumns + `
		from answer_events e
		where ` + answerEventActorMatch + `
		` + answerEventOrder

const askAnswerColumns = `e.payload->>'id', e.payload->'answer', e.id`

func askAnswersStatement(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		from, filter := inboxsql.AskEventsSource(ctx)
		return answerEventsQuery(askAnswerColumns, from, filter)
	}
	return askAnswersPresentStatement
}

func (s *server) loadAskAnswersByAsk(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskAnswer, error) {
	if len(askIDs) == 0 {
		return map[string][]model.AskAnswer{}, nil
	}
	rows, err := q.Query(ctx, askAnswersStatement(ctx), askIDs)
	if err != nil {
		return nil, fmt.Errorf("load ask answers: %w", err)
	}
	defer rows.Close()
	return scanAskAnswers(rows, askIDs)
}

func queueAskAnswersByAsk(ctx context.Context, b *pgx.Batch, askIDs []string, answers *map[string][]model.AskAnswer) {
	b.Queue(askAnswersStatement(ctx), askIDs).Query(func(rows pgx.Rows) error {
		var err error
		*answers, err = scanAskAnswers(rows, askIDs)
		return err
	})
}

func scanAskAnswers(rows pgx.Rows, askIDs []string) (map[string][]model.AskAnswer, error) {
	answers := make(map[string][]model.AskAnswer, len(askIDs))
	for _, askID := range askIDs {
		answers[askID] = []model.AskAnswer{}
	}
	type answerEvent struct {
		answer model.AskAnswer
		id     int64
	}
	events := map[string][]answerEvent{}
	for rows.Next() {
		var askID string
		var encoded []byte
		var event answerEvent
		if err := rows.Scan(&askID, &encoded, &event.id); err != nil {
			return nil, fmt.Errorf("scan ask answer: %w", err)
		}
		if err := json.Unmarshal(encoded, &event.answer); err != nil {
			return nil, fmt.Errorf("decode ask answer: %w", err)
		}
		events[askID] = append(events[askID], event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask answers: %w", err)
	}
	for askID, askEvents := range events {
		sort.Slice(askEvents, func(left, right int) bool { return askEvents[left].id < askEvents[right].id })
		ordered := make([]model.AskAnswer, len(askEvents))
		for index := range askEvents {
			ordered[index] = askEvents[index].answer
		}
		answers[askID] = ordered
	}
	return answers, nil
}

var (
	askRowSelect = `
		select ` + inboxsql.AskReadColumns + `, `
	askRowWhere = `
		` + inboxsql.AskReadFrom + `
		where a.id = $1
	`
)

func askRowStatement(ctx context.Context) string {
	return askRowSelect + events.AskOpenedEventIDSQL(ctx) + `, ` + askReaderScopeColumn(2) + askRowWhere
}

func scanAskRowRead(row pgx.Row, extra ...any) (model.Ask, error) {
	var openedEventID *int64
	ask, _, err := scanAskRead(row, append([]any{&openedEventID}, extra...)...)
	if err != nil {
		return model.Ask{}, err
	}
	if openedEventID == nil {
		return model.Ask{}, missingAskOpenedEvent(ask.ID)
	}
	ask.OpenedEventID = openedEventID
	return ask, nil
}

func (s *server) loadAsk(ctx context.Context, q queryer, id string) (model.Ask, error) {
	if hidesID(ctx, id) {
		return model.Ask{}, pgx.ErrNoRows
	}
	return scanAskRowRead(q.QueryRow(ctx, askRowSelect+events.AskOpenedEventIDSQL(ctx)+askRowWhere, id))
}

var (
	readerIssueAsksQueryAll         = ownerAsksStatement(`a.issue_key = $1`)
	readerIssueAsksQueryOpen        = ownerAsksStatement(`a.issue_key = $1 and ` + asks.NodeStateOf("a") + ` = 'open'`)
	readerIssueAsksQueryAnswered    = ownerAsksStatement(`a.issue_key = $1 and ` + asks.NodeStateOf("a") + ` = 'answered'`)
	readerArtifactAsksQueryAll      = ownerAsksStatement(`a.artifact_id = $1`)
	readerArtifactAsksQueryOpen     = ownerAsksStatement(`a.artifact_id = $1 and ` + asks.NodeStateOf("a") + ` = 'open'`)
	readerArtifactAsksQueryAnswered = ownerAsksStatement(`a.artifact_id = $1 and ` + asks.NodeStateOf("a") + ` = 'answered'`)
)

func ownerAsksStatement(where string) string {
	return `select ` + inboxsql.AskReadColumns + `, ` + askReaderScopeColumn(2) + ` ` + inboxsql.AskReadFrom + `
		where ` + where + ` order by a.created_at, a.id`
}

func ownerAskRows(owner owner, state string) (string, string, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		value = *owner.IssueKey
		switch state {
		case "open":
			query = readerIssueAsksQueryOpen
		case "answered":
			query = readerIssueAsksQueryAnswered
		default:
			query = readerIssueAsksQueryAll
		}
	case owner.ArtifactID != nil:
		value = *owner.ArtifactID
		switch state {
		case "open":
			query = readerArtifactAsksQueryOpen
		case "answered":
			query = readerArtifactAsksQueryAnswered
		default:
			query = readerArtifactAsksQueryAll
		}
	default:
		return "", "", errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	return query, value, nil
}

func (s *server) readOwnerAsks(ctx context.Context, q queryer, who model.Actor, owner owner, state string) ([]model.Ask, map[string]model.AskLastReply, error) {
	statement, value, err := ownerAskRows(owner, state)
	if err != nil {
		return nil, nil, err
	}
	rows, err := q.Query(ctx, statement, value, refs.VisibilityArg(who))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	asks, replies, err := scanAskReads(rows)
	if err != nil {
		return nil, nil, err
	}
	if err := loadAskReadDetails(ctx, q, who, askReadPointers(asks)); err != nil {
		return nil, nil, err
	}
	return asks, replies, nil
}

func (s *server) readOwnerAskRows(ctx context.Context, who model.Actor, owner owner, state string) ([]model.Ask, map[string]model.AskLastReply, error) {
	statement, value, err := ownerAskRows(owner, state)
	if err != nil {
		return nil, nil, err
	}
	var b pgx.Batch
	var asks []model.Ask
	var replies map[string]model.AskLastReply
	queueAskReads(&b, &asks, &replies, statement, value, refs.VisibilityArg(who))
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		return nil, nil, err
	}
	return asks, replies, nil
}

func queueAskReads(b *pgx.Batch, asks *[]model.Ask, replies *map[string]model.AskLastReply, statement string, args ...any) {
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		var err error
		*asks, *replies, err = scanAskReads(rows)
		return err
	})
}

func scanAskReads(rows pgx.Rows) ([]model.Ask, map[string]model.AskLastReply, error) {
	asks := []model.Ask{}
	replies := map[string]model.AskLastReply{}
	var scope *string
	for rows.Next() {
		ask, reply, err := scanAskRead(rows, &scope)
		if err != nil {
			return nil, nil, err
		}
		ask.Scope = model.ScopeNamed(scope)
		if reply != nil {
			replies[ask.ID] = *reply
		}
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return asks, replies, nil
}

func askReadPointers(asks []model.Ask) []*model.Ask {
	pointers := make([]*model.Ask, len(asks))
	for index := range asks {
		pointers[index] = &asks[index]
	}
	return pointers
}

var (
	askScopeColumn = refs.AskScopeColumn("a", "sp") + `::text`
	askScopeJoin   = "\n\t" + refs.AskScopeJoin("a", "sp")
)

func (s *server) readAskForTransition(ctx context.Context, tx pgx.Tx, id string) (model.Ask, *askDocument, string, error) {
	var block, approval askDocument
	var scope *string
	ask, err := scanAskRow(tx.QueryRow(ctx, askForTransitionSelect+askForTransitionFrom, id),
		append(askDocumentTargets(&block, &approval), &scope)...)
	if err != nil {
		return model.Ask{}, nil, "", err
	}
	if err := s.attachOpenedEventIDs(ctx, tx, []*model.Ask{&ask}); err != nil {
		return model.Ask{}, nil, "", err
	}
	return ask, documentOfAsk(ask, &block, &approval), deref(scope), nil
}

var (
	askForTransitionSelect = `
		select ` + inboxsql.AskRowColumns + `,
			ba.id is not null, ba.slug, ba.name, ba_deletion.deleted_at, ba_deletion.deleted_by,
			pa.id is not null, pa.slug, pa.name, pa_deletion.deleted_at, pa_deletion.deleted_by,
			` + askScopeColumn
	askForTransitionFrom = `
		` + inboxsql.AskRowFrom + askScopeJoin + `
		left join artifact_deletions ba_deletion on ba_deletion.artifact_id = ba.id
		left join artifact_deletions pa_deletion on pa_deletion.artifact_id = pa.id
		where a.id = $1
	`
)

func askDocumentTargets(block, approval *askDocument) []any {
	return append(block.targets(), approval.targets()...)
}

func documentOfAsk(ask model.Ask, block, approval *askDocument) *askDocument {
	switch {
	case ask.BlockArtifactID != nil:
		return block
	case ask.Approval != nil:
		return approval
	}
	return nil
}

func (s *server) attachOpenedEventIDs(
	ctx context.Context,
	q queryer,
	asks []*model.Ask,
) error {
	askIDs := distinctAskIDs(asks)
	if len(askIDs) == 0 {
		return nil
	}

	openedEventIDs, err := events.OpenedEventIDs(ctx, q, askIDs)
	if err != nil {
		return err
	}
	return applyOpenedEventIDs(asks, openedEventIDs)
}

func distinctAskIDs(asks []*model.Ask) []string {
	askIDs := make([]string, 0, len(asks))
	seen := make(map[string]struct{}, len(asks))
	for _, ask := range asks {
		if _, exists := seen[ask.ID]; !exists {
			seen[ask.ID] = struct{}{}
			askIDs = append(askIDs, ask.ID)
		}
	}
	return askIDs
}

func applyOpenedEventIDs(asks []*model.Ask, openedEventIDs map[string]int64) error {
	for _, ask := range asks {
		openedEventID, ok := openedEventIDs[ask.ID]
		if !ok {
			return missingAskOpenedEvent(ask.ID)
		}
		ask.OpenedEventID = &openedEventID
	}
	return nil
}

func missingAskOpenedEvent(id string) error {
	return fmt.Errorf("ask %q has no event", id)
}

func validUrgency(value string) bool {
	switch value {
	case "low", "med", "high", "blocking":
		return true
	default:
		return false
	}
}
