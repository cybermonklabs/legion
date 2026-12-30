package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) createAsk(w http.ResponseWriter, r *http.Request) {
	s.CreateAskFor(w, r, core.IssueOwner(r.PathValue("key")))
}

type editAskInput struct {
	Question    *string            `json:"question"`
	Options     *[]model.AskOption `json:"options"`
	Multiple    *bool              `json:"multiple"`
	Urgency     *string            `json:"urgency"`
	Actor       *model.Actor       `json:"actor"`
	DeleteCount *int64             `json:"delete_count" minimum:"0" description:"For an ask held in a document's block, the document's count of deletes (the delete_count its text read answers) the reword was made at; absent is 0. A reword made at another count is refused 409 and stores nothing."`
}

func (input editAskInput) lineFed() editAskInput {
	if input.Question != nil {
		question := pmdoc.LineFeeds(*input.Question)
		input.Question = &question
	}
	if input.Options != nil {
		options := core.AskLineFed(*input.Options)
		input.Options = &options
	}
	return input
}

func (input editAskInput) wording(urgency string) askWording {
	wording := askWording{Question: input.Question, Options: input.Options, Multiple: input.Multiple}
	if input.Urgency != nil {
		wording.Urgency = &urgency
	}
	return wording
}

func (s *server) editAsk(w http.ResponseWriter, r *http.Request) {
	var input editAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ask, ok := s.rewordAsk(w, r, input, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(r.Context(), ask, core.WantsDisplayTrees(r)))
}

func (s *server) rewordAsk(w http.ResponseWriter, r *http.Request, input editAskInput, readBack core.AskReadBack) (model.Ask, bool) {
	if err := rewordInputRefusal(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	input = input.lineFed()
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return model.Ask{}, false
	}
	if input.Question != nil {
		if err := core.ValidateAskQuestion(*input.Question); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	if input.Options != nil {
		if err := core.ValidateAskOptions(*input.Options); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	var requestedUrgency string
	if input.Urgency != nil {
		var err error
		requestedUrgency, err = core.NormalizeAskUrgency(*input.Urgency)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Ask{}, false
		}
	}
	holdsPerson := s.CallerHoldsScope(r, model.ScopePerson)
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

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	unlockedAsk, err := s.loadAsk(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if unlockedAsk.BlockID != nil {
		if document, err := blockArtifactOf(unlockedAsk); err == nil {
			s.PauseContentWrite(r.Context(), document)
		}
	}
	if err := s.RequireOpenOwner(documentCtx, tx, core.OwnerOf(unlockedAsk.IssueKey, unlockedAsk.ArtifactID)); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, document, scope, err := s.readAskForTransition(documentCtx, tx, unlockedAsk.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := document.DeletedError(); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if actor, err = rewordRefusal(ask, actor, holdsPerson, asThePerson); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}

	wording := input.wording(requestedUrgency)
	edited := wording.applyTo(ask)
	if err := core.ValidateAskWording(edited.Question, edited.Options); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, previous, event, err := s.writeAskEdit(documentCtx, tx, ledger, ask, scope, wording, actor, nil, input.DeleteCount)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := readBack.Commit(r.Context(), ledger, ask.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.Publish(r.Context(), *event)
	s.StoreDisplayTrees(r.Context(), ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, ask.Question, ask.Options), previous.Question, previous.Options)...)
	return ask, true
}

func rewordInputRefusal(input editAskInput) error {
	if input.Question == nil && input.Options == nil && input.Multiple == nil && input.Urgency == nil {
		return core.InputErrorf("question", apicode.InvalidAsk, "ask edit requires at least one field")
	}
	return nil
}

func rewordRefusal(ask model.Ask, actor model.Actor, holdsPerson bool, asThePerson *model.Actor) (model.Actor, error) {
	if ask.State != "open" {
		return model.Actor{}, core.Errorf(apicode.AskNotOpen, "only open asks may be edited")
	}
	if ask.Kind == "approval" {
		return model.Actor{}, core.Errorf(apicode.AskKindFixed, "an approval ask's question and options are fixed; revise its document, then, once the human has agreed to every point in it, hand the request back with `dispatch request-approval`")
	}
	if actor.Kind == "session" && !ask.Author.SameAs(actor) {
		if !holdsPerson {
			return model.Actor{}, core.Errorf(apicode.NotAuthor,
				"only the asking session, or a credential holding the person scope, may edit an ask")
		}
		if asThePerson != nil {
			return *asThePerson, nil
		}
	}
	return actor, nil
}

func actsAsPerson(r *http.Request) bool {
	caller, _, ok := core.AdmittedCallerOf(r)
	return ok && caller.Credential.IsPerson()
}

func (s *server) personWithAgent(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return s.ActSessionFromBody(w, r, person, supplied)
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
		stored, err := s.Deps.Docs.SetAskBlockText(ctx, blockArtifact, *ask.BlockID, edit, actor, core.DocumentPrecondition(nil, deleteCount))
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
	options, err := core.EncodeJSON(ask.Options)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	editedAt, err := ledger.Now(ctx)
	if err != nil {
		return model.Ask{}, previous, nil, err
	}
	if err := core.QueueExec(ledger, `
		update asks
		set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6
		where id = $1
	`, ask.ID, ask.Question, options, ask.Multiple, ask.Urgency, editedAt); err != nil {
		return model.Ask{}, previous, nil, err
	}
	ask.EditedAt = core.TimestampPtr(&editedAt)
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
	askChanges, err = s.QueueAskParts(ctx, ledger, ask, indexed, nil, editedAt, true, askChanges)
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
	event, err := s.QueueStampedEvent(ledger, core.OwnerOf(ask.IssueKey, ask.ArtifactID).Event("ask.edited", actor, payload), "ask", ask.ID)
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

func askWordsChanged(previous model.AskEditPrevious, ask model.Ask) bool {
	return previous.Question != ask.Question || !slices.EqualFunc(previous.Options, ask.Options, func(was, now model.AskOption) bool {
		return was.Label == now.Label && was.Description == now.Description
	})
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
	Owner            core.OpenAskOwner        `json:"owner"`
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
	scope := inboxsql.InboxAskVisible(core.InboxViewer) + `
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
				a.approval, a.asked_of, a.handed_back_reply_id, a.node_kind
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
		core.WriteError(w, r, apicode.AuthorSessionOrProjectRequired, "exactly one of author_session or project is required")
		return
	}
	if sessionID != "" && project != "" {
		core.WriteError(w, r, apicode.AuthorSessionOrProjectConflict, "author_session and project are mutually exclusive; supply exactly one")
		return
	}
	var since *time.Time
	if values, ok := r.URL.Query()["since"]; ok {
		if len(values) != 1 {
			core.WriteError(w, r, apicode.InvalidSince, "since must be one RFC3339 timestamp")
			return
		}
		value, err := time.Parse(time.RFC3339, values[0])
		if err != nil {
			core.WriteError(w, r, apicode.InvalidSince, "since must be an RFC3339 timestamp")
			return
		}
		since = &value
	}

	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	err = s.Deps.Store.Pool.QueryRow(r.Context(), openAsksStatement(atCut), args...).Scan(&asOf, &openedSince, &rawAsks)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	asks := []openAsk{}
	if err := json.Unmarshal(rawAsks, &asks); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("decode open asks: %w", err))
		return
	}
	response := openAsksResponse{
		SessionID:   sessionID,
		AsOf:        core.TimestampValue(asOf),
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
			s.WriteHandlerError(w, r, fmt.Errorf("open ask %q has invalid waiting_on %q", ask.ID, ask.WaitingOn))
			return
		}
	}
	response.Count = len(response.Asks)
	openAsksAtTheCut(r.Context(), asks)
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	for index := range asks {
		reader.Text(&asks[index].QuestionTree, asks[index].Question)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, response)
}

// no page (refuseThreadPageAtCut), and its rows leave out what queueListedAsksAtTheCut names.
func (s *server) listIssueAsks(w http.ResponseWriter, r *http.Request) {
	if core.RefuseThreadPageAtCut(w, r) {
		return
	}
	state, err := core.ParseAskListState(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	withThread, err := parseAskListThread(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page, err := core.ParseThreadPage(r.URL.Query())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	document := r.URL.Query()["document"]
	if len(document) > 0 && (len(document) != 1 || !canonicalUUID(document[0]) || page != nil) {
		core.WriteError(w, r, apicode.InvalidQuery, "document must be one full document ID without thread pagination")
		return
	}
	open := r.URL.Query()["include_issue_open"]
	if len(open) > 0 && (len(open) != 1 || open[0] != "1" || len(document) != 1 || state != "all") {
		core.WriteError(w, r, apicode.InvalidQuery, "include_issue_open=1 requires document and state=all")
		return
	}
	if page != nil {
		result, err := s.readAskThreadPage(r.Context(), who, r.PathValue("key"), state, *page, withThread, core.WantsDisplayTrees(r))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
		return
	}
	rows, _, err := core.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) ([]core.IssueAskRow, error) {
		return s.readIssueAskRows(ctx, who, r.PathValue("key"), document, state, len(open) == 1, withThread, core.WantsDisplayTrees(r))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, rows)
}

func (s *server) readIssueAskRows(ctx context.Context, who model.Actor, key string, document []string, state string, withOpen, withThread, trees bool) ([]core.IssueAskRow, error) {
	var asks []model.Ask
	var lastReplies map[string]model.AskLastReply
	var err error
	if len(document) == 1 {
		asks, lastReplies, err = s.readDocumentIssueAskRows(ctx, who, key, document[0], state, withOpen)
	} else {
		asks, lastReplies, err = s.ReadOwnerAskRows(ctx, who, core.IssueOwner(key), state)
	}
	if err != nil {
		return nil, err
	}
	var threads *core.ListedAskThreadRows
	if withThread {
		threads = &core.ListedAskThreadRows{IncludeAnswers: true}
	}
	if err := s.ReadAskListDetails(ctx, nil, who, core.AskReadPointers(asks), threads, trees); err != nil {
		return nil, err
	}
	return s.shapeIssueAskRows(ctx, asks, lastReplies, threads, trees), nil
}

func (s *server) readDocumentIssueAskRows(ctx context.Context, who model.Actor, key, document, state string, withOpen bool) ([]model.Ask, map[string]model.AskLastReply, error) {
	q := s.Deps.Store.Pool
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
	core.QueueAskReads(&b, &listed, &replies, `
		select `+inboxsql.AskReadColumns+`, `+core.AskReaderScopeColumn(6)+` `+inboxsql.AskReadFrom+`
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

func parseAskListThread(r *http.Request) (bool, error) {
	thread := r.URL.Query().Get("thread")
	if thread == "" {
		return false, nil
	}
	if thread != "1" {
		return false, core.Errorf(apicode.InvalidAskThread, "thread must be 1 or absent")
	}
	return true, nil
}

func (s *server) getAsk(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	answer, _, err := core.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (core.AskRead, error) {
		return s.readAsk(ctx, who, r.PathValue("id"), core.WantsDisplayTrees(r))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readAsk(ctx context.Context, who model.Actor, id string, trees bool) (core.AskRead, error) {
	if core.HidesID(ctx, id) {
		return core.AskRead{}, pgx.ErrNoRows
	}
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
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return core.AskRead{}, err
	}
	ask.Scope = model.ScopeNamed(scope)
	if err := applyFields([]*model.Ask{&ask}); err != nil {
		return core.AskRead{}, err
	}
	ask.Rewrite = thread.rewrite
	if !core.AnchorAtTheCut(ctx, ask.Anchor, "/ask", applyCut(&ask)) {
		position, err := s.AnchorBlock(ctx, ask.Anchor)
		if err != nil {
			return core.AskRead{}, err
		}
		ask.AnchorPosition = position
	}
	if err := s.completeSingleAskThread(ctx, who, ask.ID, &thread, trees); err != nil {
		return core.AskRead{}, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	read := core.AskRead{AskThread: thread.shape(ask.ID, reader)}
	read.Ask.Ask = ask
	read.Ask.Shape(reader)
	reader.Resolve()
	return read, nil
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
	return askRowSelect + events.AskOpenedEventIDSQL(ctx) + `, ` + core.AskReaderScopeColumn(2) + askRowWhere
}

func scanAskRowRead(row pgx.Row, extra ...any) (model.Ask, error) {
	var openedEventID *int64
	ask, _, err := core.ScanAskRead(row, append([]any{&openedEventID}, extra...)...)
	if err != nil {
		return model.Ask{}, err
	}
	if openedEventID == nil {
		return model.Ask{}, core.MissingAskOpenedEvent(ask.ID)
	}
	ask.OpenedEventID = openedEventID
	return ask, nil
}

func (s *server) loadAsk(ctx context.Context, q core.Queryer, id string) (model.Ask, error) {
	if core.HidesID(ctx, id) {
		return model.Ask{}, pgx.ErrNoRows
	}
	return scanAskRowRead(q.QueryRow(ctx, askRowSelect+events.AskOpenedEventIDSQL(ctx)+askRowWhere, id))
}

func (s *server) readAskForTransition(ctx context.Context, q core.Queryer, id string) (model.Ask, *core.AskDocument, string, error) {
	var block, approval core.AskDocument
	var scope *string
	ask, err := core.ScanAskRow(q.QueryRow(ctx, core.AskForTransitionSelect+core.AskForTransitionFrom, id),
		append(core.AskDocumentTargets(&block, &approval), &scope)...)
	if err != nil {
		return model.Ask{}, nil, "", err
	}
	if err := s.AttachOpenedEventIDs(ctx, q, []*model.Ask{&ask}); err != nil {
		return model.Ask{}, nil, "", err
	}
	return ask, core.DocumentOfAsk(ask, &block, &approval), core.Deref(scope), nil
}
