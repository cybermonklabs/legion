package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"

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

const MaxAskOptions = 8
const MaxAskInputUnits = 1000

const (
	askHintLimit         = 8
	askQuestionHintLimit = 120
)

func (s *Server) askIDInputForOwner(ctx context.Context, q Queryer, who model.Actor, owner Owner) error {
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
	return Errorf(apicode.AskIDInput, "ask IDs are UUIDs; use the full ask ID; %s open asks: %s", scope, strings.Join(hints, ", "))
}

func askQuestionHint(question string) string {
	oneLine := strings.Join(strings.Fields(question), " ")
	runes := []rune(oneLine)
	if len(runes) <= askQuestionHintLimit {
		return oneLine
	}
	return string(runes[:askQuestionHintLimit]) + "…"
}

func ValidateAskQuestion(question string) error {
	if strings.TrimSpace(question) == "" {
		return Errorf(apicode.InvalidAsk, "ask question is required")
	}
	return nil
}

func ValidateAskInputLength(value, field string) error {
	if len(value) <= MaxAskInputUnits {
		return nil
	}
	if units := text.Units16(value); units > MaxAskInputUnits {
		err := CapExceededError(field, units, MaxAskInputUnits)
		err.Message += fmt.Sprintf(". Shorten the %s to 1,000 characters or fewer (UTF-16 code units). Put supporting facts in the issue or in a document it links to.", field)
		return err
	}
	return nil
}

func ValidateAskWording(question string, options []model.AskOption) error {
	if units := docs.AskWordingUnits(question, options); units > contracts.DispatchEventBodyMax {
		return CapExceededError("question and options", units, contracts.DispatchEventBodyMax)
	}
	return nil
}

func ValidateAskOptions(options []model.AskOption) error {
	if len(options) > MaxAskOptions {
		return CountExceededError(apicode.CapExceeded, "options", len(options), MaxAskOptions)
	}
	seen := make(map[string]struct{}, len(options))
	for index := range options {
		label := strings.TrimSpace(options[index].Label)
		if label == "" {
			return Errorf(apicode.InvalidAsk, "ask option labels are required")
		}
		if _, duplicate := seen[label]; duplicate {
			return Errorf(apicode.InvalidAsk, "ask option labels must be unique")
		}
		seen[label] = struct{}{}
		options[index].Label = label
		options[index].ID = ""
	}
	return nil
}

func NormalizeAskUrgency(value string) (string, error) {
	urgency := strings.TrimSpace(value)
	if urgency == "" {
		urgency = "med"
	}
	if !ValidUrgency(urgency) {
		return "", Errorf(apicode.InvalidAsk, "ask urgency must be low, med, high, or blocking")
	}
	return urgency, nil
}

func normalizeAskKind(value string) (string, error) {
	switch kind := strings.TrimSpace(value); kind {
	case "", "question":
		return "question", nil
	case "approval":
		return "", Errorf(apicode.AskKindInput, "approval asks are server-created only")
	case "action":
		return "", Errorf(apicode.AskKindInput, "the action ask kind was removed; open a question with the options you want, such as Done / Can't")
	default:
		return "", Errorf(apicode.AskKindInput, "ask kind must be question")
	}
}

type CreateAskInput struct {
	Question string             `json:"question" required:"true" description:"The question, at most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document it links to."`
	Kind     string             `json:"kind"`
	Options  []model.AskOption  `json:"options"`
	Multiple *bool              `json:"multiple"`
	Urgency  string             `json:"urgency"`
	Anchor   *model.AnchorInput `json:"anchor"`
	AskedOf  *string            `json:"asked_of" description:"A signed-in person's email; it stays selected even if the issue's assignee changes. When absent the issue assignee or project default receives the ask."`
	Actor    *model.Actor       `json:"actor"`
}

func (s *Server) CreateAskFor(w http.ResponseWriter, r *http.Request, owner Owner) {
	var input CreateAskInput
	if err := DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var people []string
	ask, advice, suggestions, ok := s.OpenAsk(w, r, owner, input, nil, &people)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusCreated, WithSuggestions(AskMentionResponse{
		ShapedAsk: NewShapedAsk(ask, WantsDisplayTrees(r)), People: people,
	}, advice, suggestions))
}

type AskReadBack func(ctx context.Context, q Queryer, id string) error

func (readBack AskReadBack) Read(ctx context.Context, q Queryer, id string) error {
	if readBack == nil {
		return nil
	}
	return readBack(ctx, q, id)
}

func (readBack AskReadBack) Commit(ctx context.Context, ledger *docs.Ledger, id string) error {
	if readBack == nil {
		return ledger.Commit(ctx)
	}
	return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return readBack(ctx, tx, id)
	})
}

func AskLineFed(options []model.AskOption) []model.AskOption {
	lined := make([]model.AskOption, len(options))
	for index, option := range options {
		lined[index] = model.AskOption{Label: pmdoc.LineFeeds(option.Label), Description: pmdoc.LineFeeds(option.Description)}
	}
	return lined
}

func askOwnerProject(ctx context.Context, q Queryer, path PathValues, owner Owner) func() (string, error) {
	return func() (string, error) {
		if HidesPathTarget(ctx, path) {
			return "", nil
		}
		project, _, err := graphstore.ScopeOf(ctx, q, owner.IssueKey, owner.ArtifactID)
		return project, err
	}
}

func (s *Server) OpenAsk(
	w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput, readBack AskReadBack, people *[]string,
) (model.Ask, *WriteAdvice, *displaymodel.Suggestions, bool) {
	input.Options = AskLineFed(input.Options)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return model.Ask{}, nil, nil, false
	}
	kind, err := normalizeAskKind(input.Kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	if err := ValidateAskInputLength(input.Question, "question"); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	input.Question = lineending.ToLF(input.Question)
	if err := ValidateAskQuestion(input.Question); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	if err := ValidateAskOptions(input.Options); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	if err := ValidateAskWording(input.Question, input.Options); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	embedding := s.startRelatedEmbedding(r.Context(), input.Question)
	defer embedding.end()
	multiple := false
	if input.Multiple != nil {
		multiple = *input.Multiple
	}
	urgency, err := NormalizeAskUrgency(input.Urgency)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	var askedOf *string
	if input.AskedOf != nil {
		canonical, err := AllowedProjectLogin(r.Context(), s.Deps.Store.Pool, *input.AskedOf, askOwnerProject(r.Context(), s.Deps.Store.Pool, r, owner))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
		askedOf = &canonical
	}

	if owner.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	status, err := s.requireOpenOwnerStatus(r.Context(), tx, owner)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	var ask model.Ask
	var issueSpec *string
	if err := tx.QueryRow(r.Context(), `select gen_random_uuid()::text, now(), `+refs.IssueSpec(`$1::text`), owner.IssueKey).
		Scan(&ask.ID, &ask.CreatedAt, &issueSpec); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	rowID := ask.ID
	var waitingOnPerson string
	if readBack == nil {
		waitingOnPerson, err = AskWaitingOnPerson(r.Context(), tx, owner, askedOf)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
	}
	var advice *WriteAdvice
	if owner.IssueKey != nil && status != nil {
		advice = s.WriteAdvice(
			r.Context(), tx, RouteName(r.Context()), *owner.IssueKey, actor, adviceAsks{excluded: []string{rowID}}, *status, "ask.opened", true,
		)
	}
	anchor, artifactName, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, docs.MarkAsk, rowID, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	var resolved model.Anchor
	if anchor != nil {
		resolved = *anchor
		ledger.RegisterPendingAnchor(docs.PendingAnchor{
			ID: rowID, Kind: docs.MarkAsk, Anchor: resolved, Open: true, Writes: docs.RefreshWritesNothing,
		})
	}
	snapshot, err := s.snapshotAnchor(documentCtx, anchor, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	anchor = AnchorTheWriteLeft(ledger, rowID, anchor)

	options, err := EncodeJSON(input.Options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	author, err := EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	var anchorJSON any
	var refresh docs.AnchorRefresh
	var refreshed bool
	if anchor != nil {
		refresh, refreshed = docs.AnchorRefreshOf(resolved, *anchor)
		anchorJSON, err = EncodeJSON(docs.StoredAnchor{Anchor: *anchor, ClearedBlockID: refresh.ClearedBlockID})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
	}
	project, parties, err := graphstore.ScopeOf(r.Context(), tx, owner.IssueKey, owner.ArtifactID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	var anchorArtifact *string
	if anchor != nil {
		anchorArtifact = &anchor.ArtifactID
	}
	places, err := graphstore.ReadAskPlaces(r.Context(), tx, anchorArtifact, owner.ArtifactID, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	nodes, facts, marked := graphstore.AskFacts(rowID, project, parties, actor, ask.CreatedAt, graphstore.NoEvent, places)
	nodes[0] = graphstore.Created(nodes[0])
	askNode := graphstore.PlanUncaused(nodes, facts)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, askNode)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	nodeKind, nodeAddress := graphstore.AskRowNode(rowID, marked)
	if err := QueueExec(ledger, `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, created_at, node_kind, node_address, asked_of)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`, rowID, owner.IssueKey, owner.ArtifactID, author, input.Question, options, multiple, urgency, anchorJSON, kind, ask.CreatedAt, nodeKind, nodeAddress, askedOf); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	if err := QueuePersonMentions(r.Context(), tx, ledger, inbox.MentionWrite{
		ThreadID: rowID, Kind: "ask", ItemKind: "ask", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: rowID, At: ask.CreatedAt, Author: actor, Question: true,
	}, bodyPersonMentions(input.Question, s.Deps.Origins), nil, people); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	follow := asks.PlanFollowNewAsk(rowID, actor, ask.CreatedAt)
	var followed graphstore.Uncaused
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		followed, err = follow.Queue(b, graphstore.NoEvent)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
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
		ask.AnchorArtifact, err = s.LoadAskAnchorArtifact(r.Context(), tx, anchor.ArtifactID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
	}
	askChanges, err := s.QueueNewAskReferences(r.Context(), tx, ledger, ask)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	appended := []*model.Event{}
	if snapshot != nil {
		snapshotEvent, err := s.CommitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
		appended = append(appended, snapshotEvent)
	}
	scope := refs.AskScopeOf(ask, Deref(issueSpec))
	event, err := s.QueueLoggedEvent(ledger, owner.Event(
		"ask.opened", actor, askEventPayload(ledger, ask, askChanges, scope),
	), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, askNode, graphstore.LatestEvent)
		graphstore.QueueCaused(b, followed, graphstore.LatestEvent)
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	appended = append(appended, event)
	if refreshed {
		refreshEvent, err := s.QueueEvent(ledger, docs.AskAnchorRefreshedEvent(ask, scope, refresh, actor))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, nil, nil, false
		}
		appended = append(appended, refreshEvent)
	}
	ask.WaitingOnPerson = waitingOnPerson
	if err := readBack.Commit(r.Context(), ledger, ask.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, nil, nil, false
	}
	committed := s.Clock().Now()
	ask.OpenedEventID = &event.ID
	s.Publish(r.Context(), AppendedEvents(appended...)...)
	s.StoreDisplayTrees(r.Context(), ask.ID, texttrees.AskWrittenTexts(nil, ask.Question, ask.Options)...)
	source := suggestionSource{kind: "ask", askID: ask.ID, actor: actor}
	if owner.IssueKey != nil {
		source.issueKey = *owner.IssueKey
	} else if owner.ArtifactID != nil {
		source.artifactID = *owner.ArtifactID
	}
	suggestions, _ := s.RelatedCheckOf(r, RelatedInput{
		Text: ask.Question, Title: ask.Question, source: source, Question: true, record: true,
		meaningBy: s.writeMeaningDeadline(committed, 0), embedding: embedding,
	})
	return ask, advice, suggestions, true
}

func askEventPayload(ledger *docs.Ledger, ask model.Ask, changes model.ReferenceChanges, scope string) model.AskEventPayload {
	ask.Anchor = AnchorTheWriteLeft(ledger, ask.ID, ask.Anchor)
	return model.NewAskEventPayload(ask, changes, scope)
}

type AskDocument struct {
	found      bool
	slug, name *string
	deletedAt  *time.Time
	deletedBy  []byte
}

func (document *AskDocument) targets() []any {
	return []any{&document.found, &document.slug, &document.name, &document.deletedAt, &document.deletedBy}
}

func (document *AskDocument) DeletedError() error {
	switch {
	case document == nil:
		return nil
	case !document.found:
		return Errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	artifact := model.Artifact{Slug: *document.slug, Name: *document.name}
	var err error
	if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(document.deletedAt, document.deletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the artifact: %w", err)
	}
	return ArtifactDeletedError(artifact)
}

func TimestampPtr(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := TimestampValue(*value)
	return &text
}

func TimestampValue(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

type OpenAskOwner struct {
	Issue    *inboxIssue    `json:"issue,omitempty"`
	Document *inboxDocument `json:"document,omitempty"`
}

type IssueAskRow struct {
	ShapedAsk `dispatch:"private"`
	LastReply *model.AskLastReply `json:"last_reply"`
	Thread    *AskThread          `json:"thread,omitempty"`
}

func ParseAskListState(r *http.Request) (string, error) {
	state := r.URL.Query().Get("state")
	if state == "" {
		return "all", nil
	}
	if state != "all" && state != "open" && state != "answered" {
		return "", Errorf(apicode.InvalidAskState, "state must be all, open, or answered")
	}
	return state, nil
}

type AskRead struct {
	Ask       ShapedAsk `json:"ask"`
	AskThread `dispatch:"private"`
}

const (
	answerEventKey        = `e.payload->>'id', e.payload->'answer'->>'at'`
	answerEventActorMatch = `e.actor->>'kind' = 'user'
		  and e.actor->>'id' = e.payload->'answer'->>'user'`
	answerEventOrder = `order by ` + answerEventKey + `, e.id asc`
)

func AnswerEventsQuery(columns, from, filter string) string {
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
		return AnswerEventsQuery(askAnswerColumns, from, filter)
	}
	return askAnswersPresentStatement
}

func (s *Server) loadAskAnswersByAsk(ctx context.Context, q store.Queryer, askIDs []string) (map[string][]model.AskAnswer, error) {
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

func QueueAskAnswersByAsk(ctx context.Context, b *pgx.Batch, askIDs []string, answers *map[string][]model.AskAnswer) {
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
	readerIssueAsksQueryAll         = ownerAsksStatement(`a.issue_key = $1`)
	ReaderIssueAsksQueryOpen        = ownerAsksStatement(`a.issue_key = $1 and ` + asks.NodeStateOf("a") + ` = 'open'`)
	readerIssueAsksQueryAnswered    = ownerAsksStatement(`a.issue_key = $1 and ` + asks.NodeStateOf("a") + ` = 'answered'`)
	readerArtifactAsksQueryAll      = ownerAsksStatement(`a.artifact_id = $1`)
	readerArtifactAsksQueryOpen     = ownerAsksStatement(`a.artifact_id = $1 and ` + asks.NodeStateOf("a") + ` = 'open'`)
	readerArtifactAsksQueryAnswered = ownerAsksStatement(`a.artifact_id = $1 and ` + asks.NodeStateOf("a") + ` = 'answered'`)
)

func ownerAsksStatement(where string) string {
	return `select ` + inboxsql.AskReadColumns + `, ` + AskReaderScopeColumn(2) + ` ` + inboxsql.AskReadFrom + `
		where ` + where + ` order by a.created_at, a.id`
}

func ownerAskRows(owner Owner, state string) (string, string, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		value = *owner.IssueKey
		switch state {
		case "open":
			query = ReaderIssueAsksQueryOpen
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
		return "", "", Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	return query, value, nil
}

func (s *Server) readOwnerAsks(ctx context.Context, q Queryer, who model.Actor, owner Owner, state string) ([]model.Ask, map[string]model.AskLastReply, error) {
	statement, value, err := ownerAskRows(owner, state)
	if err != nil {
		return nil, nil, err
	}
	rows, err := q.Query(ctx, statement, value, refs.VisibilityArg(who))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	asks, replies, err := ScanAskReads(rows)
	if err != nil {
		return nil, nil, err
	}
	if err := loadAskReadDetails(ctx, q, who, AskReadPointers(asks)); err != nil {
		return nil, nil, err
	}
	return asks, replies, nil
}

func (s *Server) ReadOwnerAskRows(ctx context.Context, who model.Actor, owner Owner, state string) ([]model.Ask, map[string]model.AskLastReply, error) {
	statement, value, err := ownerAskRows(owner, state)
	if err != nil {
		return nil, nil, err
	}
	var b pgx.Batch
	var asks []model.Ask
	var replies map[string]model.AskLastReply
	QueueAskReads(&b, &asks, &replies, statement, value, refs.VisibilityArg(who))
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		return nil, nil, err
	}
	return asks, replies, nil
}

func QueueAskReads(b *pgx.Batch, asks *[]model.Ask, replies *map[string]model.AskLastReply, statement string, args ...any) {
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		var err error
		*asks, *replies, err = ScanAskReads(rows)
		return err
	})
}

func ScanAskReads(rows pgx.Rows) ([]model.Ask, map[string]model.AskLastReply, error) {
	asks := []model.Ask{}
	replies := map[string]model.AskLastReply{}
	var scope *string
	for rows.Next() {
		ask, reply, err := ScanAskRead(rows, &scope)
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

func AskReadPointers(asks []model.Ask) []*model.Ask {
	pointers := make([]*model.Ask, len(asks))
	for index := range asks {
		pointers[index] = &asks[index]
	}
	return pointers
}

var (
	AskScopeColumn = refs.AskScopeColumn("a", "sp") + `::text`
	AskScopeJoin   = "\n\t" + refs.AskScopeJoin("a", "sp")
)

var (
	AskForTransitionSelect = `
		select ` + inboxsql.AskRowColumns + `,
			ba.id is not null, ba.slug, ba.name, ba_deletion.deleted_at, ba_deletion.deleted_by,
			pa.id is not null, pa.slug, pa.name, pa_deletion.deleted_at, pa_deletion.deleted_by,
			` + AskScopeColumn
	AskForTransitionFrom = `
		` + inboxsql.AskRowFrom + AskScopeJoin + `
		left join artifact_deletions ba_deletion on ba_deletion.artifact_id = ba.id
		left join artifact_deletions pa_deletion on pa_deletion.artifact_id = pa.id
		where a.id = $1
	`
)

func AskDocumentTargets(block, approval *AskDocument) []any {
	return append(block.targets(), approval.targets()...)
}

func DocumentOfAsk(ask model.Ask, block, approval *AskDocument) *AskDocument {
	switch {
	case ask.BlockArtifactID != nil:
		return block
	case ask.Approval != nil:
		return approval
	}
	return nil
}

func (s *Server) AttachOpenedEventIDs(
	ctx context.Context,
	q Queryer,
	asks []*model.Ask,
) error {
	askIDs := DistinctAskIDs(asks)
	if len(askIDs) == 0 {
		return nil
	}

	openedEventIDs, err := events.OpenedEventIDs(ctx, q, askIDs)
	if err != nil {
		return err
	}
	return applyOpenedEventIDs(asks, openedEventIDs)
}

func DistinctAskIDs(asks []*model.Ask) []string {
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
			return MissingAskOpenedEvent(ask.ID)
		}
		ask.OpenedEventID = &openedEventID
	}
	return nil
}

func MissingAskOpenedEvent(id string) error {
	return fmt.Errorf("ask %q has no event", id)
}

func ValidUrgency(value string) bool {
	switch value {
	case "low", "med", "high", "blocking":
		return true
	default:
		return false
	}
}
