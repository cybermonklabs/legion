package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type commentInput struct {
	Body         string             `json:"body"`
	Anchor       *model.AnchorInput `json:"anchor"`
	ReplyTo      *string            `json:"reply_to"`
	ReplyToBlock *string            `json:"reply_to_block"`
	Quote        *string            `json:"quote"`
	Occurrence   *int               `json:"occurrence"`
	AskID        *string            `json:"ask_id"`
	Mentions     []struct {
		Target string `json:"target" required:"true"`
	} `json:"mentions"`
	Delivery   *string `json:"delivery"`
	Turn       *string `json:"turn"`
	Suggestion *struct {
		ReplaceWith string `json:"replace_with"`
	} `json:"suggestion"`
	Visibility string       `json:"visibility" enum:"project,author"`
	Actor      *model.Actor `json:"actor"`
	urgency    *string
}

type storedSuggestion struct {
	model.Suggestion
	Kind string `json:"kind,omitempty"`
}

func loadStoredSuggestion(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var kind string
	err := tx.QueryRow(ctx, `
		select coalesce(suggestion->>'kind', '') from comments where id = $1
	`, id).Scan(&kind)
	return kind, err
}

func askReplyTurn(actor model.Actor, requested *string) string {
	if actor.Kind == "user" {
		return "agent"
	}
	if requested != nil {
		return *requested
	}
	return "human"
}

type commentParties struct {
	targets    []string
	people     []string
	explicit   []string
	bodyPeople []string
	named      bool
}

func partyTarget(ref text.Ref) string {
	switch ref.Kind {
	case "session":
		return "session:" + ref.ID
	case "role":
		return "role:" + ref.ID
	}
	return ""
}

func checkMentionRoute(target string) error {
	if login, person := strings.CutPrefix(target, "person:"); person && text.IsPersonLogin(login) {
		return nil
	}
	if _, err := model.ParseRoute(target); err != nil {
		return errorf(apicode.MentionInput, "mention target must be role:<name>, session:<id>, or person:<login>")
	}
	return nil
}

func commentPartiesOf(input commentInput, body []text.Located) (commentParties, error) {
	parties := commentParties{targets: make([]string, 0, len(input.Mentions)+len(body))}
	seen := make(map[string]struct{}, len(input.Mentions)+len(body))
	for _, mention := range input.Mentions {
		if err := checkMentionRoute(mention.Target); err != nil {
			return commentParties{}, err
		}
		if _, duplicate := seen[mention.Target]; duplicate {
			return commentParties{}, errorf(apicode.MentionInput, "mentions must not repeat a target")
		}
		seen[mention.Target] = struct{}{}
		if login, person := strings.CutPrefix(mention.Target, "person:"); person {
			parties.people = append(parties.people, login)
			parties.explicit = append(parties.explicit, login)
		} else {
			parties.targets = append(parties.targets, mention.Target)
		}
	}
	parties.named = len(input.Mentions) > 0
	if firstUnroutable, unroutable := readBodyParties(&parties, seen, body); unroutable {
		return commentParties{}, checkMentionRoute(firstUnroutable)
	}
	return parties, nil
}

func mentionedInBody(ctx context.Context, body []text.Located) []text.Located {
	if !onMessageRoute(ctx) {
		return body
	}
	return slices.DeleteFunc(body, func(located text.Located) bool { return located.Kind != "person" })
}

func readBodyParties(parties *commentParties, seen map[string]struct{}, body []text.Located) (firstUnroutable string, unroutable bool) {
	for _, located := range body {
		if located.InCode || !located.IsParty() {
			continue
		}
		parties.named = true
		if located.Kind == "person" {
			if !located.PersonMention {
				continue
			}
			parties.bodyPeople = append(parties.bodyPeople, located.ID)
			key := "person:" + located.ID
			if _, repeated := seen[key]; !repeated {
				seen[key] = struct{}{}
				parties.people = append(parties.people, located.ID)
			}
			continue
		}
		target := partyTarget(located.Ref)
		if _, err := model.ParseRoute(target); err != nil {
			if !unroutable {
				firstUnroutable, unroutable = target, true
			}
			continue
		}
		if _, repeated := seen[target]; repeated {
			continue
		}
		seen[target] = struct{}{}
		parties.targets = append(parties.targets, target)
	}
	return firstUnroutable, unroutable
}

const maxCommentMentions = contracts.MaxCommentMentions

func validateCommentMentions(input commentInput, body []text.Located) (string, commentParties, error) {
	parties, err := commentPartiesOf(input, body)
	if err != nil {
		return "", commentParties{}, err
	}
	if !parties.named {
		if input.Delivery != nil {
			return "", commentParties{}, errorf(apicode.MentionInput, "delivery requires mentions")
		}
		return "", commentParties{}, nil
	}
	if len(parties.targets) > contracts.MaxCommentMentions {
		return "", commentParties{}, errorf(apicode.MentionInput, "mentions allow at most %d targets", contracts.MaxCommentMentions)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !validDelivery(delivery) {
			return "", commentParties{}, errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, parties, nil
}

type commentThreadTarget struct {
	ReplyTo          *string
	Answers          *string
	AskID            *string
	ReplyRoot        *model.Comment
	AskQuestion      string
	AskState         string
	AskOpen          bool
	AskMoved         bool
	AskAuthorSession *string
	ReplyBlock       *namedBlock
}

func (t commentThreadTarget) openAsk() bool {
	return t.AskID != nil && t.AskOpen
}

func (t commentThreadTarget) replyTurn(actor model.Actor, requested *string) *string {
	if !t.openAsk() {
		return nil
	}
	return new(askReplyTurn(actor, requested))
}

func (t commentThreadTarget) waitingOnAfter(turn *string) string {
	switch {
	case !t.openAsk():
		return ""
	case t.AskMoved:
		return "agent"
	default:
		return *turn
	}
}

func (t commentThreadTarget) eventThread(waitingOn string) commentEventThread {
	thread := commentEventThread{AskQuestion: t.AskQuestion, AskState: t.AskState, AskWaitingOn: waitingOn}
	if t.ReplyTo != nil {
		thread.ThreadRootID = *t.ReplyTo
	}
	return thread
}

func (s *server) createComment(w http.ResponseWriter, r *http.Request) {
	s.createCommentFor(w, r, issueOwner(r.PathValue("key")))
}

type commentRecovery struct {
	CommentID    string `json:"comment_id"`
	LiveView     bool   `json:"live_view,omitempty"`
	JoinedThread string `json:"joined_thread,omitempty"`
}

type replayedComment struct {
	shapedComment
	JoinedThread string `json:"joined_thread,omitempty"`
}

func (s *server) replayComment(w http.ResponseWriter, r *http.Request, point commentRecovery, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	comment, err := s.loadComment(ctx, pool, point.CommentID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hydrated, err := s.hydrateCommentSideTables(ctx, pool, who, []model.Comment{comment})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if comment.DirectSessionID != nil {
		accesslog.NoteDirectMessage(ctx, comment.ID, point.LiveView && hasLiveViewMessageSource(r))
	}
	s.writeRefreshed(w, r, http.StatusCreated, stored, replayedComment{
		shapedComment: newShapedComment(hydrated[0], wantsDisplayTrees(r)), JoinedThread: point.JoinedThread,
	})
}

func (s *server) normalizeCommentThreadTarget(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	who model.Actor,
	owner owner,
	input commentInput,
) (commentThreadTarget, error) {
	if input.ReplyTo != nil && input.AskID != nil {
		return commentThreadTarget{}, errorf(apicode.InvalidComment, "reply_to and ask_id cannot both be set")
	}
	if input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return commentThreadTarget{}, errorf(apicode.InvalidComment, "replies cannot carry anchors")
	}
	if input.Suggestion != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return commentThreadTarget{}, errorf(apicode.InvalidComment, "replies cannot carry suggestions")
	}
	if input.ReplyToBlock != nil && input.ReplyTo == nil && input.AskID == nil {
		return commentThreadTarget{}, errorf(apicode.InvalidComment,
			"reply_to_block requires reply_to, the comment whose block it names, or ask_id, the ask whose part it names")
	}
	if input.ReplyTo != nil {
		if strings.TrimSpace(*input.ReplyTo) == "" {
			return commentThreadTarget{}, errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		if _, err := uuid.Parse(*input.ReplyTo); err != nil {
			return commentThreadTarget{}, errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		parent, err := s.loadOwnedComment(ctx, tx, owner, *input.ReplyTo)
		if err != nil {
			return commentThreadTarget{}, err
		}
		if parent.DeletedAt != nil {
			return commentThreadTarget{}, deletedPostError(refs.ItemComment)
		}
		target, err := s.threadHeadOf(ctx, tx, owner, parent)
		if err != nil || input.ReplyToBlock == nil {
			return target, err
		}
		target.ReplyBlock, err = s.namedReplyBlock(ctx, tx, ledger, who, refs.ItemComment, parent.ID, *input.ReplyToBlock, input.Quote, input.Occurrence)
		if err != nil {
			return commentThreadTarget{}, err
		}
		return target, nil
	}
	if input.AskID == nil {
		return commentThreadTarget{}, nil
	}
	if strings.TrimSpace(*input.AskID) == "" {
		return commentThreadTarget{}, s.askIDInputForOwner(ctx, tx, who, owner)
	}
	if _, err := uuid.Parse(*input.AskID); err != nil {
		return commentThreadTarget{}, s.askIDInputForOwner(ctx, tx, who, owner)
	}
	target, err := s.describeAsk(ctx, tx, owner, input.AskID)
	if err != nil || input.ReplyToBlock == nil {
		return target, err
	}
	target.ReplyBlock, err = s.namedReplyBlock(ctx, tx, ledger, who, refs.ItemAsk, *input.AskID, *input.ReplyToBlock, input.Quote, input.Occurrence)
	if err != nil {
		return commentThreadTarget{}, err
	}
	return target, nil
}

func (s *server) namedReplyBlock(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, who model.Actor, kind refs.ItemKind, itemID, blockID string,
	quote *string, occurrence *int,
) (*namedBlock, error) {
	repair, block, err := s.planReplyBlock(ctx, tx, who, kind, itemID, blockID, "reply_to_block", apicode.InvalidComment, quote, occurrence)
	if err != nil {
		return nil, err
	}
	if !repair.Owed() {
		return block, nil
	}
	return block, ledger.Queue(func(b *store.WriteBatch) error {
		repair.Queue(b)
		return nil
	})
}

func (s *server) threadHeadOf(
	ctx context.Context, tx pgx.Tx, owner owner, from model.Comment,
) (commentThreadTarget, error) {
	target, err := s.threadHeadFrom(ctx, tx, owner, from)
	if err != nil {
		return commentThreadTarget{}, err
	}
	target.Answers = &from.ID
	return target, nil
}

func (s *server) threadHeadFrom(
	ctx context.Context, tx pgx.Tx, owner owner, from model.Comment,
) (commentThreadTarget, error) {
	root := from
	for depth := 1; ; depth++ {
		if root.AskID != nil {
			return s.describeAsk(ctx, tx, owner, root.AskID)
		}
		if root.ReplyTo == nil {
			return commentThreadTarget{ReplyTo: &root.ID, ReplyRoot: &root}, nil
		}
		if depth >= parentDepthCap {
			return commentThreadTarget{}, errReplyOutsideOwner
		}
		next, err := s.loadOwnedComment(ctx, tx, owner, *root.ReplyTo)
		if err != nil {
			return commentThreadTarget{}, err
		}
		root = next
	}
}

func (s *server) describeAsk(
	ctx context.Context, q queryer, owner owner, askID *string,
) (commentThreadTarget, error) {
	target := commentThreadTarget{AskID: askID}
	err := q.QueryRow(ctx, `
		select a.question, `+asks.NodeStateOf("a")+`, a.state = '`+asks.StateOpen+`', `+inboxsql.ApprovalMoved+`,
		       case when a.author->>'kind' = 'session' then a.author->>'id' end
		from asks a
		where a.id = $1
		  and a.issue_key is not distinct from $2
		  and a.artifact_id is not distinct from $3
	`, *askID, owner.IssueKey, owner.ArtifactID).Scan(&target.AskQuestion, &target.AskState, &target.AskOpen, &target.AskMoved, &target.AskAuthorSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return commentThreadTarget{}, errorf(apicode.InvalidComment, "ask_id must identify an ask on this owner")
	}
	return target, err
}

func askSessions(followers []model.AskFollower, author *string, replier model.Actor) []string {
	sessions := make([]string, 0, len(followers)+2)
	if author != nil {
		sessions = append(sessions, *author)
	}
	for _, follower := range followers {
		if author == nil || follower.SessionID != *author {
			sessions = append(sessions, follower.SessionID)
		}
	}
	if replier.Kind == "session" && replier.ID != "" && !slices.Contains(sessions, replier.ID) {
		sessions = append(sessions, replier.ID)
	}
	return sessions
}

type commentRoute struct {
	checked bool
	route   string
}

type commentResolution struct {
	mentions      []model.Mention
	route         commentRoute
	decidesRoutes bool
}

func (resolved commentResolution) routeSuppression() (suppressed bool, suppressedRoute string, suppressedSessionID *string) {
	route := resolved.route.route
	if route == "" {
		return false, "", nil
	}
	for _, mention := range resolved.mentions {
		if mention.Target == route {
			return true, route, mention.SessionID
		}
	}
	return false, "", nil
}

type commentWrite struct {
	tx     pgx.Tx
	status *string
	commentResolution
}

func (s *server) resolveCommentDeliveries(
	ctx context.Context, owner owner, input commentInput, targets []string, delivery string,
) (commentResolution, error) {
	if len(targets) == 0 {
		return commentResolution{}, nil
	}
	route, sessionRoutes, err := s.readCommentRoutes(ctx, owner, input.AskID)
	if err != nil {
		return commentResolution{}, err
	}
	decidesRoutes := route.route != "" || sessionRoutes || input.ReplyTo != nil || input.Anchor != nil || owner.ArtifactID != nil
	resolved := commentResolution{
		mentions:      make([]model.Mention, len(targets)),
		route:         route,
		decidesRoutes: decidesRoutes,
	}
	for index, target := range targets {
		resolved.mentions[index] = mentionForTarget(target, delivery)
	}
	return resolved, nil
}

func (s *server) readCommentRoutes(ctx context.Context, owner owner, askID *string) (commentRoute, bool, error) {
	if owner.IssueKey == nil {
		return commentRoute{}, false, nil
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return commentRoute{}, false, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	var ask *string
	if askID != nil {
		if _, err := uuid.Parse(*askID); err == nil {
			ask = askID
		}
	}
	var stored *string
	var sessionRoutes bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select i.route,
		       coalesce(i.claimed_by ->> 'kind' = 'session' and coalesce(i.claimed_by ->> 'id', '') <> '', false)
		       or exists (select 1 from ask_followers f where f.ask_id = $2::uuid)
		       or exists (
		           select 1
		           from artifacts a
		           where a.issue_key = i.key and a.is_primary and a.kind = 'doc'
		             and (a.created_by ->> 'kind' = 'session' and coalesce(a.created_by ->> 'id', '') <> ''
		                  or exists (
		                      select 1
		                      from artifact_versions v
		                      cross join lateral jsonb_array_elements(nullif(v.authors, 'null'::jsonb)) as credit(author)
		                      where v.artifact_id = a.id
		                        and credit.author ->> 'kind' = 'session' and coalesce(credit.author ->> 'id', '') <> ''
		                  ))
		       )
		from issues i
		where i.key = $1
	`, *owner.IssueKey, ask).Scan(&stored, &sessionRoutes)
	if errors.Is(err, pgx.ErrNoRows) {
		return commentRoute{}, false, nil
	}
	if err != nil {
		return commentRoute{}, false, err
	}
	route := commentRoute{checked: true}
	if stored != nil {
		route.route = *stored
	}
	return route, sessionRoutes, nil
}

func (s *server) beginCommentWrite(ctx context.Context, owner owner, resolved commentResolution, write closedWrite) (commentWrite, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return commentWrite{}, err
	}
	status, err := s.lockCommentOwner(ctx, tx, owner, resolved.route, write)
	if err != nil {
		_ = tx.Rollback(ctx)
		return commentWrite{}, err
	}
	return commentWrite{tx: tx, status: status, commentResolution: resolved}, nil
}

// on a closed issue, which is what write says (refuseClosed).
func (s *server) lockCommentOwner(ctx context.Context, tx pgx.Tx, owner owner, route commentRoute, write closedWrite) (*string, error) {
	status, err := s.lockOwnerForWrite(ctx, tx, owner, write)
	if err != nil {
		return nil, err
	}
	if !route.checked {
		return status, nil
	}
	var stored *string
	if err := tx.QueryRow(ctx, `select route from issues where key = $1`, *owner.IssueKey).Scan(&stored); err != nil {
		return nil, err
	}
	locked := ""
	if stored != nil {
		locked = *stored
	}
	if locked != route.route {
		return nil, errStaleResolution
	}
	return status, nil
}

func (s *server) createCommentFor(w http.ResponseWriter, r *http.Request, owner owner) {
	var input commentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.validateAndWriteComment(w, r, owner, input, nil)
}

func (s *server) validateAndWriteComment(w http.ResponseWriter, r *http.Request, owner owner, input commentInput, direct *directPost) {
	actor := direct.author()
	if direct == nil {
		var ok bool
		if actor, ok = s.requireActor(w, r, input.Actor); !ok {
			return
		}
		if actor.Kind == "user" && !onMessageRoute(r.Context()) {
			if err := s.addressReply(r.Context(), owner, &input); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Suggestion != nil {
		input.Suggestion.ReplaceWith = lineending.ToLF(input.Suggestion.ReplaceWith)
	}
	visibility := graphstore.VisibilityProject
	if input.Visibility != "" {
		proving, ok := s.actingReader(w, r)
		if !ok {
			return
		}
		var err error
		if visibility, err = graphstore.VisibilityFor(input.Visibility, proving); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if input.Suggestion == nil && strings.TrimSpace(input.Body) == "" {
		writeError(w, r, apicode.InvalidComment, "comment body is required")
		return
	}
	if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := replyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	bodyParties := mentionedInBody(r.Context(), pmdoc.ReadBodyReferences(input.Body, s.deps.Origins))
	delivery, parties, err := validateCommentMentions(input, bodyParties)
	if direct != nil {
		delivery, parties, err = direct.mentions(input)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeComment(w, r, owner, validatedComment{input: input, actor: actor, visibility: visibility, delivery: delivery, parties: parties, direct: direct})
}

const replyRecipientDescription = "A person's reply with no mentions goes to its thread's addressed_to, in delivery's mode or else that of the newest delivery between the two; an empty mentions list leaves that recipient out. "

// addressReply gives a person's reply on an issue the recipient of its thread (Comment.AddressedTo of
// the first post) where the request has no mentions, in the request's delivery where it gives one. A
// page of the build before release 1 sends such a reply, since it knows no addressed_to. A request
// with an empty mentions list reaches nobody but whom its text names, and so does a reply in an ask's
// thread. A hidden issue's thread is not read, since the answer would tell whether it holds the post.
func (s *server) addressReply(ctx context.Context, owner owner, input *commentInput) error {
	if owner.IssueKey == nil || input.ReplyTo == nil || input.AskID != nil || input.Anchor != nil ||
		input.Mentions != nil || hidesIssue(ctx, *owner.IssueKey) {
		return nil
	}
	target, delivery, err := s.threadDelivery(ctx, *owner.IssueKey, *input.ReplyTo, func(post string) string {
		return `(select ` + addressedToSQL("first.id") + ` from comments first where first.id = ` + post + ` and first.ask_id is null)`
	})
	if err != nil || target == nil {
		return err
	}
	input.Mentions = append(input.Mentions, struct {
		Target string `json:"target" required:"true"`
	}{*target})
	if input.Delivery == nil {
		input.Delivery = &delivery
	}
	return nil
}

type validatedComment struct {
	input      commentInput
	actor      model.Actor
	visibility string
	delivery   string
	parties    commentParties
	direct     *directPost
}

func (s *server) writeComment(w http.ResponseWriter, r *http.Request, owner owner, validated validatedComment) {
	input, actor, visibility, delivery, parties := validated.input, validated.actor, validated.visibility, validated.delivery, validated.parties
	direct, mentionTargets := validated.direct, parties.targets
	isSuggestion := input.Suggestion != nil
	// A suggestion is the one comment write a closed issue refuses (refuseClosed).
	write := takenWhenClosed
	if isSuggestion {
		write = refusedWhenClosed
	}
	if len(mentionTargets) > 0 {
		if err := s.refuseOwnerBeforeResolving(r.Context(), owner, write); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if owner.IssueKey != nil {
		if err := s.refuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	start, err := resolveThenLock(r.Context(),
		func(ctx context.Context) (commentResolution, error) {
			return s.resolveCommentDeliveries(ctx, owner, input, mentionTargets, delivery)
		},
		func(ctx context.Context, resolved commentResolution) (commentWrite, error) {
			return s.beginCommentWrite(ctx, owner, resolved, write)
		},
		errorf(apicode.RouteChanged,
			"the issue's delivery route changed while this comment was being written; post it again"),
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, status, resolvedMentions := start.tx, start.status, start.mentions
	mentions := append([]model.Mention{}, resolvedMentions...)
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if !isSuggestion {
		documentCtx = docs.WithCommentMarks(documentCtx)
	}
	threadTarget, err := s.normalizeCommentThreadTarget(r.Context(), tx, ledger, actor, owner, input)
	if errors.Is(err, errReplyOutsideOwner) {
		_ = tx.Rollback(r.Context())
		err = s.replyOutsideOwner(r, owner, actor, *input.ReplyTo)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Turn != nil {
		if threadTarget.AskID == nil {
			writeError(w, r, apicode.TurnRequiresAsk, "turn is only valid on a reply to an ask")
			return
		}
		if *input.Turn != "human" && *input.Turn != "agent" {
			writeError(w, r, apicode.InvalidComment, "turn must be human or agent")
			return
		}
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.replyTurn(actor, input.Turn)
	marksAgentRead := ownAgentReplyLogin(direct, actor, replyRoot)
	if marksAgentRead != "" {
		if err := lockPersonMarks(r.Context(), tx, marksAgentRead, marksBesideTheInbox); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			queueOwnAgentReplyRootLock(b, replyRoot.ID)
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	rowID := commentRowID()
	joinedThread := ""
	if _, message := messageRouteOf(r); !message {
		if joinedThread, err = joinedThreadBy(r.Context(), tx, actor, threadTarget, rowID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	markKind := docs.MarkComment
	if input.Suggestion != nil {
		markKind = docs.MarkSuggestion
	}
	var advice *writeAdvice
	if owner.IssueKey != nil && status != nil {
		appending := "comment.created"
		record := isCadenceRecord(input.Body)
		if record {
			appending = ""
		}
		advice = s.writeAdvice(
			r.Context(), tx, routeName(r.Context()), *owner.IssueKey, actor, adviceAsks{}, *status, appending, false,
		)
		if record && advice != nil {
			advice.SessionWritesSinceHuman = nil
		}
	}
	anchor, artifactName, snapshot, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, markKind, rowID, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	projection := model.Comment{Anchor: anchor}
	if input.Suggestion != nil {
		projection.Suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	projectionKind, err := s.commentProjectionKind(documentCtx, projection)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var suggestion *model.Suggestion
	if input.Suggestion != nil {
		suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	comment := model.Comment{
		ID: rowID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, DirectSessionID: owner.SessionID, Author: actor,
		Body: input.Body, Anchor: anchor, ReplyTo: input.ReplyTo, Answers: threadTarget.Answers, AskID: input.AskID, Turn: turn,
		Suggestion: suggestion, Mentions: mentions, Deliveries: []model.CommentDelivery{}, RepliesToBlock: threadTarget.ReplyBlock.nodeID(),
	}
	if threadTarget.ReplyBlock != nil {
		issueKey, project, slug, err := s.ownerAddress(r.Context(), tx, owner)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		comment.ReplyBlock = threadTarget.ReplyBlock.replyBlock(issueKey, project, slug)
	}
	reads, err := readNewComment(r.Context(), tx, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if owner.SessionID != nil {
		head := actor
		if threadTarget.ReplyRoot != nil {
			head = threadTarget.ReplyRoot.Author
		}
		reads.project, reads.parties = graphstore.CommentScope("", "", *owner.SessionID, head)
	}
	_, onMessageRoute := messageRouteOf(r)
	keepsMessageMark := onMessageRoute && actor.Kind == "user" && owner.SessionID == nil
	var priorMark *time.Time
	if keepsMessageMark {
		if err := tx.QueryRow(r.Context(), ownMessageMarkPrior, actor.ID, commentThread(comment)).Scan(&priorMark); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	stored, err := queueCommentRow(r.Context(), tx, ledger, &comment, visibility, projectionKind, reads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if direct != nil && direct.sendRequestKey != nil {
			b.Queue("", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1, $2)`, rowID, *direct.sendRequestKey)
		}
		var err error
		if onMessageRoute {
			point := messageRecovery{CommentID: rowID, LiveView: direct != nil && direct.liveView}
			if len(mentionTargets) > 0 {
				point.Delivery = delivery
			}
			err = queueRequestKeyRecovery(r.Context(), b, point)
		} else {
			err = queueRequestKeyRecovery(r.Context(), b, commentRecovery{CommentID: rowID, LiveView: direct != nil && direct.liveView, JoinedThread: joinedThread})
		}
		if err != nil {
			return err
		}
		if marksAgentRead != "" {
			b.Queue("mark the writer's Agent thread read", ownAgentReplyMarksRead, marksAgentRead, actor.ID, nil, replyRoot.ID)
		}
		if keepsMessageMark {
			b.Queue("keep the writer's read mark at the write's start", ownMessageMarkAtStart, actor.ID, commentThread(comment), priorMark)
		}
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	waitingOn := threadTarget.waitingOnAfter(turn)
	if comment.Anchor != nil {
		s.registerCommentAnchor(ledger, comment, actor, false)
		if err := s.deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, commentMarkRecord(comment, nil, projectionKind), actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var reopenedRoot *model.Comment
	var reopenedArtifactName string
	var people []string
	kind := "comment"
	if comment.AskID != nil {
		kind = "ask"
	}
	if err := queuePersonMentions(r.Context(), tx, ledger, inbox.MentionWrite{
		ThreadID: commentThread(comment), Kind: kind, ItemKind: "comment", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: actor, BodyPeople: parties.bodyPeople,
	}, parties.people, parties.explicit, &people); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if replyRoot != nil {
		root := *replyRoot
		decided := root.Suggestion != nil && root.Suggestion.Accepted != nil
		if root.Resolved && !decided {
			if err := queueExec(ledger, `
				update comments
				set resolved = false, resolved_by = null, resolved_at = null
				where id = $1
			`, root.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			root.Resolved = false
			root.ResolvedBy = nil
			root.ResolvedAt = nil
			reopenedRoot = &root
			s.registerCommentAnchor(ledger, root, actor, true)
			reopenedArtifactName, err = s.commentArtifactName(r.Context(), tx, root)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if root.Anchor != nil {
			replies, err := s.loadReplyChain(r.Context(), tx, everyReader, "reply_to", root.ID)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			replies = withReply(replies, comment)
			rootProjectionKind := ""
			kind, kindErr := s.commentProjectionKind(documentCtx, root)
			if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
				s.writeHandlerError(w, r, kindErr)
				return
			}
			if kindErr == nil {
				rootProjectionKind = kind
			}
			if err := s.deps.Docs.ProjectMark(documentCtx, root.Anchor.ArtifactID, root.Anchor.MarkID, commentMarkRecord(root, replies, rootProjectionKind), actor); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	attempts := make([]model.CommentDelivery, len(resolvedMentions))
	attemptOf := direct.attempt()
	if direct == nil {
		attemptOf.urgency = input.urgency
	}
	asMessage := attemptOf
	asMessage.queuesUnknownSession, asMessage.requestedBy, asMessage.createdAt = true, &actor, &comment.CreatedAt
	sentTo := ""
	onIssueAlone := comment.IssueKey != nil && comment.AskID == nil && comment.Anchor == nil
	if direct == nil && actor.Kind == "user" && onIssueAlone && len(input.Mentions) == 1 && input.Delivery != nil {
		sentTo = input.Mentions[0].Target
	}
	for index, mention := range resolvedMentions {
		if err := queueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		attempt := attemptOf
		if onMessageRoute || mention.Target == sentTo {
			attempt = asMessage
		}
		if err := queueMentionAttempt(ledger, comment.ID, mention, attempt, &attempts[index]); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	referenceChanges, err := s.queueCommentReferences(r.Context(), tx, ledger, comment, reads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events := []*model.Event{}
	if snapshot != nil {
		snapshotEvent, err := s.commitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, snapshotEvent)
	}
	if reopenedRoot != nil {
		payload, err := s.commentEventPayload(r.Context(), tx, reopenedRoot, reopenedArtifactName, commentEventThread{}, model.ReferenceChanges{})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		event, err := s.queueEvent(ledger, owner.event(
			"comment.reopened",
			actor,
			payload,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	event, err := s.queueCommentCreated(
		r.Context(), tx, ledger, owner, &comment, artifactName, threadTarget, waitingOn, referenceChanges, start.commentResolution, stored, reads,
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	var intentIDs []string
	if len(resolvedMentions) > 0 {
		if err := queueMentionIntents(ledger, comment, resolvedMentions, attemptOf, &intentIDs); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if s.beforeDeliveryCommit != nil {
		if err := ledger.AfterWrites(func(*store.WriteBatch) error {
			return s.beforeDeliveryCommit(r.Context(), tx, deliveryWrite{
				PostKind:  model.IntentPostComment,
				PostID:    comment.ID,
				IntentIDs: intentIDs,
			})
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation := goingMutation(r.Context()); mutation != nil {
		if comment.Suggestion == nil || comment.Anchor == nil || comment.IssueKey == nil ||
			mutation.document == nil || mutation.item != comment.Anchor.ArtifactID || mutation.documentIssue != *comment.IssueKey {
			s.writeHandlerError(w, r, errGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.answerBody = goingValue(struct {
				ID string `json:"id"`
			}{comment.ID})
			return mutation.keep(ctx, tx, &goingplan.Effect{
				Kind: "suggestion", Item: *comment.IssueKey, Artifact: comment.Anchor.ArtifactID,
				Comment: comment.ID, Fields: []string{"suggestion"},
			}, http.StatusCreated)
		}
	}
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), appendedEvents(events...)...)
	if event.Payload.(model.CommentEventPayload).BodyTruncated {
		s.storeBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = attempts
	if direct != nil {
		if direct.returnPending {
			s.runAfterDeliveryCommit(r.Context(), deliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intentIDs})
		} else {
			s.awaitOneAttemptSettled(r.Context(), &comment, intentIDs)
		}
		direct.noted(r.Context(), comment)
		answerPost(w, r, http.StatusCreated, newShapedComment(comment, wantsDisplayTrees(r)))
		return
	}
	if _, message := messageRouteOf(r); message {
		s.awaitOneAttemptSettled(r.Context(), &comment, intentIDs)
	}
	answerPost(w, r, http.StatusCreated, withAdvice(commentWriteResponse{
		shapedComment: newShapedComment(comment, wantsDisplayTrees(r)), AskWaitingOn: waitingOn, People: people,
		JoinedThread: joinedThread,
	}, advice))
}

func joinedThreadBy(ctx context.Context, q queryer, actor model.Actor, target commentThreadTarget, rowID string) (string, error) {
	if actor.Kind != "session" || target.AskID != nil {
		return "", nil
	}
	if target.ReplyTo == nil {
		return rowID, nil
	}
	state, err := readThreadFollowState(ctx, q, *target.ReplyTo, actor.ID)
	if err != nil || state.following() {
		return "", err
	}
	return *target.ReplyTo, nil
}

type issueComment struct {
	author model.Actor
	words  func(before model.Issue) string
}

func (s *server) queueIssueComment(
	ctx context.Context, tx pgx.Tx, queue writeQueue, owner owner, author model.Actor, body string,
) (*model.Event, string, error) {
	return s.queueIssueCommentAs(ctx, tx, queue, commentRowID(), owner, author, body)
}

func (s *server) queueIssueCommentAs(
	ctx context.Context, tx pgx.Tx, queue writeQueue, id string, owner owner, author model.Actor, body string,
) (*model.Event, string, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, "", fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, deref(owner.IssueKey), deref(owner.ArtifactID))
	}
	if err := blockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, "", err
	}
	comment := model.Comment{
		ID: id, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := readNewComment(ctx, tx, comment)
	if err != nil {
		return nil, "", err
	}
	stored, err := queueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return nil, "", err
	}
	references, err := s.queueCommentReferences(ctx, tx, queue, comment, reads)
	if err != nil {
		return nil, "", err
	}
	created, err := s.queueCommentCreated(ctx, tx, queue, owner, &comment, "", commentThreadTarget{}, "", references, commentResolution{}, stored, reads)
	return created, body, err
}

func commentRowID() string {
	return uuid.NewString()
}

type commentReads struct {
	createdAt time.Time
	project   string
	parties   []string
	item      itemReads
	followers []model.AskFollower
}

func readNewComment(ctx context.Context, tx pgx.Tx, comment model.Comment) (commentReads, error) {
	var reads commentReads
	b := &pgx.Batch{}
	b.Queue(`select clock_timestamp()`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&reads.createdAt)
	})
	graphstore.QueueScopeOf(b, comment.IssueKey, comment.ArtifactID, &reads.project, &reads.parties)
	index, err := refs.QueueItemIndex(b, refs.ItemComment, comment.ID)
	if err != nil {
		return commentReads{}, err
	}
	refs.QueueHeldTargets(b, string(refs.ItemComment), comment.ID, &reads.item.held)
	if comment.AskID != nil {
		asks.QueueFollowers(b, *comment.AskID, &reads.followers)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return commentReads{}, err
	}
	if reads.item.index, err = index.Index(ctx, tx); err != nil {
		return commentReads{}, err
	}
	return reads, nil
}

func queueCommentRow(
	ctx context.Context, tx pgx.Tx, queue writeQueue, comment *model.Comment, visibility, suggestionKind string, reads commentReads,
) (commentStoreWrite, error) {
	author, err := encodeJSON(comment.Author)
	if err != nil {
		return commentStoreWrite{}, err
	}
	var anchor any
	if comment.Anchor != nil {
		if anchor, err = encodeJSON(comment.Anchor); err != nil {
			return commentStoreWrite{}, err
		}
	}
	var suggestion any
	if comment.Suggestion != nil {
		if suggestion, err = encodeJSON(storedSuggestion{Suggestion: *comment.Suggestion, Kind: suggestionKind}); err != nil {
			return commentStoreWrite{}, err
		}
	}
	comment.CreatedAt = reads.createdAt
	stored, err := commentStored(ctx, tx, comment.ID, comment.Author, comment.CreatedAt, visibility, comment.Anchor, comment.ArtifactID, reads.project, reads.parties)
	if err != nil {
		return commentStoreWrite{}, err
	}
	if !stored.unprojected {
		if err := queue.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stored.written)
			return nil
		}); err != nil {
			return commentStoreWrite{}, err
		}
	}
	nodeKind, nodeAddress := stored.rowNode()
	quote, occurrence := replyQuote(comment.ReplyBlock)
	if err := queueExec(queue, `
		insert into comments (id, issue_key, artifact_id, direct_session_id, broadcast_id, broadcast_position, author, body, anchor, reply_to,
		                      ask_id, turn, suggestion, replies_to_block, replies_to_quote, replies_to_occurrence, answers, node_kind,
		                      node_address, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
	`, comment.ID, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, comment.BroadcastID, comment.BroadcastPosition, author,
		comment.Body, anchor, comment.ReplyTo, comment.AskID, comment.Turn, suggestion, comment.RepliesToBlock, quote, occurrence,
		comment.Answers, nodeKind, nodeAddress, comment.CreatedAt); err != nil {
		return commentStoreWrite{}, err
	}
	return stored, nil
}

func (s *server) queueCommentReferences(ctx context.Context, tx pgx.Tx, queue writeQueue, comment model.Comment, reads commentReads) (model.ReferenceChanges, error) {
	pending := refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: comment.ReplyTo, AskID: comment.AskID}
	if comment.Anchor != nil {
		pending.AnchorArtifactID = &comment.Anchor.ArtifactID
	}
	return s.queueItemReferences(ctx, tx, queue, comment.Author, refs.ItemComment, comment.ID, comment.Body, pending, comment.CreatedAt, true, &reads.item)
}

func (s *server) queueCommentCreated(
	ctx context.Context, tx pgx.Tx, queue writeQueue, owner owner, comment *model.Comment, artifactName string,
	thread commentThreadTarget, waitingOn string, references model.ReferenceChanges, resolved commentResolution,
	stored commentStoreWrite, reads commentReads,
) (*model.Event, error) {
	payload, err := s.commentEventPayload(ctx, tx, comment, artifactName, thread.eventThread(waitingOn), references)
	if err != nil {
		return nil, err
	}
	payload.SuppressRoute, payload.SuppressedRoute, payload.SuppressedRouteSessionID = resolved.routeSuppression()
	payload.MentionsDecideRoutes = resolved.decidesRoutes
	if comment.AskID != nil {
		payload.AskSessions = askSessions(reads.followers, thread.AskAuthorSession, comment.Author)
	}
	logins := events.ThreadLoginsOf(commentThread(*comment))
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		root := comment.Author
		if thread.ReplyRoot != nil {
			root = thread.ReplyRoot.Author
		}
		payload.ThreadLogins, logins = directThreadLogins(root), nil
	}
	event, err := s.queueLoggedEvent(queue, owner.event("comment.created", comment.Author, payload), logins, "comment", comment.ID)
	if err != nil {
		return nil, err
	}
	var follow asks.PlannedFollow
	if comment.AskID != nil {
		if follow, err = asks.PlanFollowAuthor(ctx, tx, *comment.AskID, comment.Author, comment.CreatedAt); err != nil {
			return nil, err
		}
	}
	cause := stored.cause
	if cause == 0 {
		cause = graphstore.LatestEvent
	}
	if err := queue.Queue(func(b *store.WriteBatch) error {
		if !stored.unprojected {
			graphstore.QueueCaused(b, stored.written, cause)
			if err := graphstore.QueueAuthored(b, graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, cause); err != nil {
				return err
			}
		}
		if comment.AskID != nil {
			if _, err := follow.Queue(b, graphstore.LatestEvent); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return event, nil
}

type commentStoreWrite struct {
	written     graphstore.Uncaused
	unprojected bool
	cause       int64
}

func commentStored(
	ctx context.Context,
	tx pgx.Tx,
	rowID string,
	author model.Actor,
	at time.Time,
	visibility string,
	anchor *model.Anchor,
	ownerArtifactID *string,
	project string,
	parties []string,
) (commentStoreWrite, error) {
	var artifacts []string
	if anchor != nil {
		artifacts = append(artifacts, anchor.ArtifactID)
	}
	if ownerArtifactID != nil {
		artifacts = append(artifacts, *ownerArtifactID)
	}
	addresses, err := artifactAddresses(ctx, tx, artifacts)
	if err != nil {
		return commentStoreWrite{}, err
	}
	anchorAddress, ownerAddress := "", ""
	if anchor != nil {
		anchorAddress = addresses[anchor.ArtifactID]
	}
	if ownerArtifactID != nil {
		ownerAddress = addresses[*ownerArtifactID]
	}
	if (anchorAddress != "" && !graphstore.AddressFits(anchorAddress)) ||
		(ownerAddress != "" && !graphstore.AddressFits(ownerAddress)) {
		if err := graphstore.CheckVisibilityAdmitted(graphstore.KindComment, rowID, visibility); err != nil {
			return commentStoreWrite{}, err
		}
		return commentStoreWrite{unprojected: true}, nil
	}
	node, tuples := graphstore.CommentFacts(nil, rowID, author, at, graphstore.NoEvent, anchorAddress, ownerAddress, project, parties)
	node.Visibility = visibility
	return commentStoreWrite{written: graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(node)}, tuples)}, nil
}

func (w commentStoreWrite) rowNode() (nodeKind, nodeAddress *string) {
	if w.unprojected {
		return nil, nil
	}
	node := w.written.Nodes[0]
	return &node.Kind, &node.ID
}

func artifactAddresses(ctx context.Context, q queryer, ids []string) (map[string]string, error) {
	addresses := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return addresses, nil
	}
	rows, err := q.Query(ctx, `select id::text, ref_key from artifacts where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the addresses of %d artifact: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, refKey string
		if err := rows.Scan(&id, &refKey); err != nil {
			return nil, fmt.Errorf("read an artifact's address: %w", err)
		}
		addresses[id] = refKey
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the addresses of %d artifact: %w", len(ids), err)
	}
	return addresses, nil
}
