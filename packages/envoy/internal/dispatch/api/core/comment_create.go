package core

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type CommentInput struct {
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
	Under      *string      `json:"under" description:"The dispatch:// address of the node of the issue's conversation tree the comment is written under: the issue itself, which writes it at the top of the tree, a requirement or a check of the issue, a rejected one included, or an ask or a comment of the issue, which makes it the reply to that ask or comment."`
	After      *string      `json:"after" description:"With under, the dispatch:// address of the node right above the comment's place among the nodes that stand right under under, or under's own address for the first place. The comment stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the comment stands after every node under under made before it."`
	RespondsTo *string      `json:"responds_to" description:"The dispatch:// address of an earlier ask or comment of the issue that stands right under the same node of the issue's conversation tree as this comment, dispatch://KEY/ask/<id> or dispatch://KEY/comment/<id>: the row this comment responds to. Without under the comment is written under that same node, and without after it stands after that row and the rows that respond to it."`
	Actor      *model.Actor `json:"actor"`
	Urgency    *string      `json:"-" dispatch:"private"`
}

type storedSuggestion struct {
	model.Suggestion
	Kind string `json:"kind,omitempty"`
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

func checkMentionRoute(target string) error {
	if login, person := strings.CutPrefix(target, "person:"); person && text.IsPersonLogin(login) {
		return nil
	}
	if _, err := model.ParseRoute(target); err != nil {
		return Errorf(apicode.MentionInput, "mention target must be role:<name>, session:<id>, or person:<login>")
	}
	return nil
}

func commentPartiesOf(input CommentInput, body []text.Located) (threads.Parties, error) {
	parties := threads.Parties{Targets: make([]string, 0, len(input.Mentions)+len(body))}
	seen := make(map[string]struct{}, len(input.Mentions)+len(body))
	for _, mention := range input.Mentions {
		if err := checkMentionRoute(mention.Target); err != nil {
			return threads.Parties{}, err
		}
		if _, duplicate := seen[mention.Target]; duplicate {
			return threads.Parties{}, Errorf(apicode.MentionInput, "mentions must not repeat a target")
		}
		seen[mention.Target] = struct{}{}
		if login, person := strings.CutPrefix(mention.Target, "person:"); person {
			parties.People = append(parties.People, login)
			parties.Explicit = append(parties.Explicit, login)
		} else {
			parties.Targets = append(parties.Targets, mention.Target)
		}
	}
	parties.Named = len(input.Mentions) > 0
	if firstUnroutable, unroutable := threads.ReadParties(&parties, seen, body); unroutable {
		return threads.Parties{}, checkMentionRoute(firstUnroutable)
	}
	return parties, nil
}

func MentionedInBody(ctx context.Context, body []text.Located) []text.Located {
	if !OnMessageRoute(ctx) {
		return body
	}
	return slices.DeleteFunc(body, func(located text.Located) bool { return located.Kind != "person" })
}

func ValidateCommentMentions(input CommentInput, body []text.Located) (string, threads.Parties, error) {
	parties, err := commentPartiesOf(input, body)
	if err != nil {
		return "", threads.Parties{}, err
	}
	if !parties.Named {
		if input.Delivery != nil {
			return "", threads.Parties{}, Errorf(apicode.MentionInput, "delivery requires mentions")
		}
		return "", threads.Parties{}, nil
	}
	if len(parties.Targets) > contracts.MaxCommentMentions {
		return "", threads.Parties{}, Errorf(apicode.MentionInput, "mentions allow at most %d targets", contracts.MaxCommentMentions)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !ValidDelivery(delivery) {
			return "", threads.Parties{}, Errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, parties, nil
}

func commentTurnRefusal(input CommentInput, askThread bool) error {
	if input.Turn == nil {
		return nil
	}
	if !askThread {
		refusal := Errorf(apicode.TurnRequiresAsk, "turn is only valid on a reply to an ask")
		if input.ReplyTo == nil && input.Anchor == nil && input.Suggestion == nil {
			refusal.Input = "ask_id"
		}
		return refusal
	}
	if *input.Turn != "human" && *input.Turn != "agent" {
		return Errorf(apicode.InvalidComment, "turn must be human or agent")
	}
	return nil
}

func commentBodyRefusal(input CommentInput) error {
	if input.Suggestion == nil && strings.TrimSpace(input.Body) == "" {
		return Errorf(apicode.InvalidComment, "comment body is required")
	}
	return nil
}

func commentClosedWrite(input CommentInput) closedWrite {
	// A suggestion is the one comment write a closed issue refuses (refuseClosed).
	if input.Suggestion != nil {
		return RefusedWhenClosed
	}
	return TakenWhenClosed
}

type CommentThreadTarget struct {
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
	Under            *underPlace
}

func (t CommentThreadTarget) openAsk() bool {
	return t.AskID != nil && t.AskOpen
}

func (t CommentThreadTarget) ReplyTurn(actor model.Actor, requested *string) *string {
	if !t.openAsk() {
		return nil
	}
	return new(askReplyTurn(actor, requested))
}

func (t CommentThreadTarget) WaitingOnAfter(turn *string) string {
	switch {
	case !t.openAsk():
		return ""
	case t.AskMoved:
		return "agent"
	default:
		return *turn
	}
}

func (t CommentThreadTarget) EventThread(waitingOn string) CommentEventThread {
	thread := CommentEventThread{AskQuestion: t.AskQuestion, AskState: t.AskState, AskWaitingOn: waitingOn}
	if t.ReplyTo != nil {
		thread.ThreadRootID = *t.ReplyTo
	}
	return thread
}

type commentRecovery struct {
	CommentID    string `json:"comment_id"`
	LiveView     bool   `json:"live_view,omitempty"`
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}

type replayedComment struct {
	displaymodel.ShapedComment `dispatch:"private"`
	JoinedThread               string `json:"joined_thread,omitempty"`
	Under                      string `json:"under,omitempty"`
}

func (s *Server) ReplayComment(w http.ResponseWriter, r *http.Request, point commentRecovery, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx, pool := r.Context(), s.Deps.Store.Pool
	comment, err := s.LoadComment(ctx, pool, point.CommentID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	hydrated, err := s.HydrateCommentSideTables(ctx, pool, who, []model.Comment{comment})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, replayedComment{
		ShapedComment: texttrees.NewShapedComment(hydrated[0], texttrees.Wanted(r)), JoinedThread: point.JoinedThread, Under: point.Under,
	})
}

func (s *Server) normalizeCommentThreadTarget(
	ctx context.Context,
	q Queryer,
	who model.Actor,
	owner Owner,
	input CommentInput,
) (CommentThreadTarget, refs.ItemRepair, error) {
	if input.ReplyTo != nil && input.AskID != nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment, "reply_to and ask_id cannot both be set")
	}
	if input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment, "replies cannot carry anchors")
	}
	if input.Suggestion != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment, "replies cannot carry suggestions")
	}
	if input.ReplyToBlock != nil && input.ReplyTo == nil && input.AskID == nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment,
			"reply_to_block requires reply_to, the comment whose block it names, or ask_id, the ask whose part it names")
	}
	if input.ReplyTo != nil {
		if strings.TrimSpace(*input.ReplyTo) == "" {
			return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		if !isRowID(*input.ReplyTo) {
			return CommentThreadTarget{}, refs.ItemRepair{}, Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		parent, err := s.loadOwnedComment(ctx, q, owner, *input.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, err
		}
		if owner.SessionID != nil {
			if sees, err := s.seesNamedDirectPost(ctx, q, parent.ID); err != nil || !sees {
				return CommentThreadTarget{}, refs.ItemRepair{}, cmp.Or(err, error(errReplyOutsideOwner))
			}
		}
		if parent.DeletedAt != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, DeletedPostError(refs.ItemComment)
		}
		target, err := s.ThreadHeadOf(ctx, q, owner, parent)
		if err != nil || input.ReplyToBlock == nil {
			return target, refs.ItemRepair{}, err
		}
		repair, block, err := s.namedReplyBlock(ctx, q, who, AnsweredComment(parent), *input.ReplyToBlock, input.Quote, input.Occurrence)
		if err != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, err
		}
		target.ReplyBlock = block
		return target, repair, nil
	}
	if input.AskID == nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, nil
	}
	askID, valid := asks.IDOf(*input.AskID)
	if !valid {
		return CommentThreadTarget{}, refs.ItemRepair{}, s.askIDInputForOwner(ctx, q, who, owner)
	}
	target, err := s.DescribeAsk(ctx, q, owner, &askID)
	if err != nil || input.ReplyToBlock == nil {
		return target, refs.ItemRepair{}, err
	}
	repair, block, err := s.namedReplyBlock(ctx, q, who, AnsweredAsk(askID), *input.ReplyToBlock, input.Quote, input.Occurrence)
	if err != nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, err
	}
	target.ReplyBlock = block
	return target, repair, nil
}

func (s *Server) namedReplyBlock(
	ctx context.Context, q Queryer, who model.Actor, post AnsweredPost, blockID string,
	quote *string, occurrence *int,
) (refs.ItemRepair, *namedBlock, error) {
	return s.PlanReplyBlock(ctx, q, who, post, blockID, "reply_to_block", apicode.InvalidComment, quote, occurrence)
}

func (s *Server) ThreadHeadOf(
	ctx context.Context, q Queryer, owner Owner, from model.Comment,
) (CommentThreadTarget, error) {
	target, err := s.threadHeadFrom(ctx, q, owner, from)
	if err != nil {
		return CommentThreadTarget{}, err
	}
	target.Answers = &from.ID
	return target, nil
}

func (s *Server) threadHeadFrom(
	ctx context.Context, q Queryer, owner Owner, from model.Comment,
) (CommentThreadTarget, error) {
	root := from
	for depth := 1; ; depth++ {
		if root.AskID != nil {
			return s.DescribeAsk(ctx, q, owner, root.AskID)
		}
		if root.ReplyTo == nil {
			return CommentThreadTarget{ReplyTo: &root.ID, ReplyRoot: &root}, nil
		}
		if depth >= ParentDepthCap {
			return CommentThreadTarget{}, errReplyOutsideOwner
		}
		next, err := s.loadOwnedComment(ctx, q, owner, *root.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, err
		}
		root = next
	}
}

func (s *Server) DescribeAsk(
	ctx context.Context, q Queryer, owner Owner, askID *string,
) (CommentThreadTarget, error) {
	facts, err := asks.FactsUnchecked(ctx, q, *askID)
	on := store.OwnerOf(owner.IssueKey, owner.ArtifactID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (on == nil || facts.Owner() != *on) {
		return CommentThreadTarget{}, Errorf(apicode.InvalidComment, "ask_id must identify an ask on this owner")
	}
	if err != nil {
		return CommentThreadTarget{}, err
	}
	return CommentThreadTarget{
		AskID: askID, AskQuestion: facts.Question, AskState: facts.State, AskOpen: facts.RowOpen, AskMoved: facts.Moved,
		AskAuthorSession: facts.Session,
	}, nil
}

func AskSessions(followers []model.AskFollower, author *string, replier model.Actor) []string {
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

type CommentResolution struct {
	Mentions      []model.Mention `json:"-" dispatch:"private"`
	route         commentRoute
	DecidesRoutes bool `json:"-" dispatch:"private"`
}

func (resolved CommentResolution) routeSuppression() (suppressed bool, suppressedRoute string, suppressedSessionID *string) {
	route := resolved.route.route
	if route == "" {
		return false, "", nil
	}
	for _, mention := range resolved.Mentions {
		if mention.Target == route {
			return true, route, mention.SessionID
		}
	}
	return false, "", nil
}

type commentWrite struct {
	tx                pgx.Tx
	lock              store.OwnerLock
	status            *string
	CommentResolution `dispatch:"private"`
}

func (s *Server) resolveCommentDeliveries(
	ctx context.Context, owner Owner, input CommentInput, targets []string, delivery string,
) (CommentResolution, error) {
	if len(targets) == 0 {
		return CommentResolution{}, nil
	}
	route, sessionRoutes, err := s.readCommentRoutes(ctx, owner, input.AskID)
	if err != nil {
		return CommentResolution{}, err
	}
	decidesRoutes := route.route != "" || sessionRoutes || input.ReplyTo != nil || input.Anchor != nil || owner.ArtifactID != nil
	resolved := CommentResolution{
		Mentions:      make([]model.Mention, len(targets)),
		route:         route,
		DecidesRoutes: decidesRoutes,
	}
	for index, target := range targets {
		resolved.Mentions[index] = MentionForTarget(target, delivery)
	}
	return resolved, nil
}

func (s *Server) readCommentRoutes(ctx context.Context, owner Owner, askID *string) (commentRoute, bool, error) {
	if owner.IssueKey == nil {
		return commentRoute{}, false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return commentRoute{}, false, err
	}
	var ask *string
	if askID != nil {
		if id, valid := asks.IDOf(*askID); valid {
			ask = &id
		}
	}
	var stored *string
	var sessionRoutes bool
	err = pool.QueryRow(ctx, `
		select i.route,
		       coalesce(i.claimed_by ->> 'kind' = 'session' and coalesce(i.claimed_by ->> 'id', '') <> '', false)
		       or exists (select 1 from `+askrows.FollowersUnchecked+` f where f.ask_id = $2::uuid)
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

func (s *Server) beginCommentWrite(ctx context.Context, owner Owner, resolved CommentResolution, write closedWrite) (commentWrite, error) {
	var lock store.OwnerLock
	var status *string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		lock, status, err = s.lockCommentOwner(ctx, tx, owner, resolved.route, write)
		return err
	})
	if err != nil {
		return commentWrite{}, err
	}
	return commentWrite{tx: tx, lock: lock, status: status, CommentResolution: resolved}, nil
}

func (s *Server) lockCommentOwner(ctx context.Context, tx pgx.Tx, owner Owner, route commentRoute, write closedWrite) (store.OwnerLock, *string, error) {
	lock, status, err := HoldOwnerForWrite(ctx, tx, owner, write)
	if err != nil {
		return store.OwnerLock{}, nil, err
	}
	if !route.checked {
		return lock, status, nil
	}
	var stored *string
	if err := tx.QueryRow(ctx, `select route from issues where key = $1`, *owner.IssueKey).Scan(&stored); err != nil {
		return store.OwnerLock{}, nil, err
	}
	locked := ""
	if stored != nil {
		locked = *stored
	}
	if locked != route.route {
		return store.OwnerLock{}, nil, ErrStaleResolution
	}
	return lock, status, nil
}

func (s *Server) CreateCommentFor(w http.ResponseWriter, r *http.Request, owner Owner) {
	var input CommentInput
	if err := DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ValidateAndWriteComment(w, r, owner, input, nil)
}

func (s *Server) ValidateAndWriteComment(w http.ResponseWriter, r *http.Request, owner Owner, input CommentInput, direct *DirectPost) {
	if !DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
			s.ValidateAndWriteComment(w, r, owner, input, direct)
		})
		return
	}
	actor := direct.author()
	if direct == nil {
		var ok bool
		if actor, ok = s.RequireActor(w, r, input.Actor); !ok {
			return
		}
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Suggestion != nil {
		suggestion := *input.Suggestion
		suggestion.ReplaceWith = lineending.ToLF(suggestion.ReplaceWith)
		input.Suggestion = &suggestion
	}
	visibility := graphstore.VisibilityProject
	if input.Visibility != "" {
		proving, ok := s.ActingReader(w, r)
		if !ok {
			return
		}
		var err error
		if visibility, err = graphstore.VisibilityFor(input.Visibility, proving); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := commentBodyRefusal(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := commentRespondsToInput(owner, input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input, err := commentUnderInput(owner, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reader model.Actor
	if input.Under != nil || input.RespondsTo != nil {
		var ok bool
		if reader, ok = s.underReader(w, r); !ok {
			return
		}
	}
	if input, err = s.commentRespondsTo(r.Context(), reader, owner, input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if direct == nil && actor.Kind == "user" && !OnMessageRoute(r.Context()) {
		if err := addressReply(r.Context(), s.Database(), owner, &input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	bodyParties := MentionedInBody(r.Context(), pmdoc.ReadBodyReferences(input.Body, s.Deps.Origins))
	delivery, parties, err := ValidateCommentMentions(input, bodyParties)
	if direct != nil {
		delivery, parties, err = direct.mentions(input)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteComment(w, r, owner, ValidatedComment{Input: input, Actor: actor, Visibility: visibility, Delivery: delivery, Parties: parties, Reader: reader, direct: direct})
}

// addressReply gives a person's reply on an issue the recipient of its thread (Comment.AddressedTo of
// the first post) where the request has no mentions, in the request's delivery where it gives one. A
// page of the build before release 1 sends such a reply, since it knows no addressed_to. A request
// with an empty mentions list reaches nobody but whom its text names, and so does a reply in an ask's
// thread and one written under a post in the issue's tree, whose page sends a line while its writer
// can still be writing it. A hidden issue's thread is not read, since the answer would tell whether it holds the post.
// The trigger name_recipient_of_older_reply finds the same recipient for a reply that build stores.
func addressReply(ctx context.Context, q Queryer, owner Owner, input *CommentInput) error {
	if owner.IssueKey == nil || input.ReplyTo == nil || input.Under != nil || input.AskID != nil || input.Anchor != nil ||
		input.Mentions != nil || access.HidesIssue(ctx, *owner.IssueKey) {
		return nil
	}
	target, delivery, err := ThreadDelivery(ctx, q, *owner.IssueKey, *input.ReplyTo, func(post string) string {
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

type ValidatedComment struct {
	Input      CommentInput    `json:"-" dispatch:"private"`
	Actor      model.Actor     `json:"-" dispatch:"private"`
	Visibility string          `json:"-" dispatch:"private"`
	Delivery   string          `json:"-" dispatch:"private"`
	Parties    threads.Parties `json:"-" dispatch:"private"`
	direct     *DirectPost
	Reader     model.Actor `json:"-" dispatch:"private"`
}

func (s *Server) WriteComment(w http.ResponseWriter, r *http.Request, owner Owner, validated ValidatedComment) {
	input, actor, visibility, delivery, parties := validated.Input, validated.Actor, validated.Visibility, validated.Delivery, validated.Parties
	direct, mentionTargets := validated.direct, parties.Targets
	isSuggestion := input.Suggestion != nil
	write := commentClosedWrite(input)
	if len(mentionTargets) > 0 {
		if err := s.refuseOwnerBeforeResolving(r.Context(), owner, write); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if owner.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	start, err := ResolveThenLock(r.Context(),
		func(ctx context.Context) (CommentResolution, error) {
			return s.resolveCommentDeliveries(ctx, owner, input, mentionTargets, delivery)
		},
		func(ctx context.Context, resolved CommentResolution) (commentWrite, error) {
			return s.beginCommentWrite(ctx, owner, resolved, write)
		},
		Errorf(apicode.RouteChanged,
			"the issue's delivery route changed while this comment was being written; post it again"),
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, status, resolvedMentions := start.tx, start.status, start.Mentions
	mentions := append([]model.Mention{}, resolvedMentions...)
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if !isSuggestion {
		documentCtx = docs.WithCommentMarks(documentCtx)
	}
	place, err := commentUnderPlace(r.Context(), tx, validated.Reader, Deref(owner.IssueKey), input.Under)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	responds, err := readRespondsTo(r.Context(), tx, validated.Reader, Deref(owner.IssueKey), input.RespondsTo, "the comment")
	if err == nil {
		err = responds.refuseUnder(Deref(input.Under))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	threadTarget, repair, err := s.normalizeCommentThreadTarget(r.Context(), LockedDirectPosts{Tx: tx}, actor, owner, input)
	if errors.Is(err, errReplyOutsideOwner) {
		_ = tx.Rollback(r.Context())
		err = s.replyOutsideOwner(r, owner, actor, *input.ReplyTo)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	threadTarget.Under = place
	if repair.Owed() {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			repair.Queue(b)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := commentTurnRefusal(input, threadTarget.AskID != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.ReplyTurn(actor, input.Turn)
	marksAgentRead := ownAgentReplyLogin(direct, actor, replyRoot)
	if marksAgentRead != "" {
		if err := LockPersonMarks(r.Context(), tx, marksAgentRead, MarksBesideTheInbox); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			queueOwnAgentReplyRootLock(b, replyRoot.ID)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	rowID := CommentRowID()
	joinedThread := ""
	if _, message := MessageRouteOf(r); !message {
		if joinedThread, err = joinedThreadBy(r.Context(), tx, actor, threadTarget, rowID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	markKind := docs.MarkComment
	if input.Suggestion != nil {
		markKind = docs.MarkSuggestion
	}
	var advice *displaymodel.WriteAdvice
	if owner.IssueKey != nil && status != nil {
		appending := "comment.created"
		record := isCadenceRecord(input.Body)
		if record {
			appending = ""
		}
		advice = s.WriteAdvice(
			r.Context(), tx, RouteName(r.Context()), *owner.IssueKey, actor, adviceAsks{}, *status, appending, false,
		)
		if record && advice != nil {
			advice.SessionWritesSinceHuman = nil
		}
	}
	anchor, artifactName, err := s.resolveAnchor(documentCtx, tx, owner, input.Anchor, markKind, rowID, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	snapshot, err := s.snapshotAnchor(documentCtx, anchor, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	projection := model.Comment{Anchor: anchor}
	if input.Suggestion != nil {
		projection.Suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	projectionKind, err := s.CommentProjectionKind(documentCtx, projection)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var suggestion *model.Suggestion
	if input.Suggestion != nil {
		suggestion = &model.Suggestion{ReplaceWith: input.Suggestion.ReplaceWith}
	}
	comment := model.Comment{
		ID: rowID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, DirectSessionID: owner.SessionID, Author: actor,
		Body: input.Body, Anchor: anchor, ReplyTo: input.ReplyTo, Answers: threadTarget.Answers, AskID: input.AskID, Turn: turn,
		Suggestion: suggestion, Mentions: mentions, Deliveries: []model.CommentDelivery{}, RepliesToBlock: threadTarget.ReplyBlock.NodeID(),
	}
	if threadTarget.ReplyBlock != nil {
		issueKey, project, slug, err := s.OwnerAddress(r.Context(), tx, owner)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		comment.ReplyBlock = threadTarget.ReplyBlock.ReplyBlock(issueKey, project, slug)
	}
	reads, err := ReadNewComment(r.Context(), tx, comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if owner.SessionID != nil {
		head := actor
		if threadTarget.ReplyRoot != nil {
			head = threadTarget.ReplyRoot.Author
		}
		reads.Project, reads.Parties = graphstore.CommentScope("", "", *owner.SessionID, head)
	}
	_, onMessageRoute := MessageRouteOf(r)
	keepsMessageMark := onMessageRoute && actor.Kind == "user" && owner.SessionID == nil
	var priorMark *time.Time
	if keepsMessageMark {
		if err := tx.QueryRow(r.Context(), ownMessageMarkPrior, actor.ID, CommentThread(comment)).Scan(&priorMark); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	ranked, err := treeTuples(r.Context(), tx, actor, Deref(owner.IssueKey), Deref(input.Under), input.After, responds,
		graphstore.KindComment, rowID, reads.CreatedAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored, err := QueueCommentRow(r.Context(), tx, ledger, &comment, visibility, projectionKind, reads,
		append(threadTarget.Under.tuples(graphstore.KindComment, rowID, actor, reads.CreatedAt), ranked...)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if direct != nil && direct.SendRequestKey != nil {
			b.Queue("", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1, $2)`, rowID, *direct.SendRequestKey)
		}
		var err error
		if onMessageRoute {
			point := MessageRecovery{CommentID: rowID, LiveView: direct != nil && direct.LiveView}
			if len(mentionTargets) > 0 {
				point.Delivery = delivery
			}
			err = QueueRequestKeyRecovery(r.Context(), b, point)
		} else {
			err = QueueRequestKeyRecovery(r.Context(), b, commentRecovery{CommentID: rowID, LiveView: direct != nil && direct.LiveView, JoinedThread: joinedThread, Under: threadTarget.Under.address()})
		}
		if err != nil {
			return err
		}
		if marksAgentRead != "" {
			b.Queue("mark the writer's Agent thread read", ownAgentReplyMarksRead, marksAgentRead, actor.ID, nil, replyRoot.ID)
		}
		if keepsMessageMark {
			b.Queue("keep the writer's read mark at the write's start", ownMessageMarkAtStart, actor.ID, CommentThread(comment), priorMark)
		}
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	waitingOn := threadTarget.WaitingOnAfter(turn)
	registered := comment
	if comment.Anchor != nil {
		ledger.RegisterPendingAnchor(docs.PendingAnchor{
			ID: comment.ID, Kind: markKind, Anchor: *comment.Anchor, Open: true, Writes: docs.RefreshWritesRow,
		})
		if err := s.Deps.Docs.ProjectMark(documentCtx, comment.Anchor.ArtifactID, comment.Anchor.MarkID, CommentMarkRecord(comment, nil, projectionKind), actor); err != nil {
			s.WriteHandlerError(w, r, err)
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
	if err := queuePersonMentions(r.Context(), tx, ledger, threads.Write{
		ThreadID: CommentThread(comment), Kind: kind, ItemKind: "comment", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: actor, BodyPeople: parties.BodyPeople,
	}, parties.People, parties.Explicit, &people); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replyRoot != nil {
		root := *replyRoot
		if replyReopensRoot(root) {
			if err := QueueExec(ledger, `
				update comments
				set resolved = false, resolved_by = null, resolved_at = null
				where id = $1
			`, root.ID); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			root.Resolved = false
			root.ResolvedBy = nil
			root.ResolvedAt = nil
			reopenedRoot = &root
			s.RegisterCommentAnchor(ledger, root, actor)
			reopenedArtifactName, err = s.CommentArtifactName(r.Context(), tx, root)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if root.Anchor != nil {
			replies, err := s.LoadReplyChain(r.Context(), tx, EveryReader, "reply_to", root.ID)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			replies = withReply(replies, comment)
			rootProjectionKind := ""
			kind, kindErr := s.CommentProjectionKind(documentCtx, root)
			if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
				s.WriteHandlerError(w, r, kindErr)
				return
			}
			if kindErr == nil {
				rootProjectionKind = kind
			}
			if err := s.Deps.Docs.ProjectMark(documentCtx, root.Anchor.ArtifactID, root.Anchor.MarkID, CommentMarkRecord(root, replies, rootProjectionKind), actor); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	attempts := make([]model.CommentDelivery, len(resolvedMentions))
	attemptOf := direct.attempt()
	if direct == nil {
		attemptOf.urgency = input.Urgency
	}
	asMessage := attemptOf
	asMessage.QueuesUnknownSession, asMessage.RequestedBy, asMessage.CreatedAt = true, &actor, &comment.CreatedAt
	sentTo := ""
	onIssueAlone := comment.IssueKey != nil && comment.AskID == nil && comment.Anchor == nil
	if direct == nil && actor.Kind == "user" && onIssueAlone && len(input.Mentions) == 1 && input.Delivery != nil {
		sentTo = input.Mentions[0].Target
	}
	for index, mention := range resolvedMentions {
		if err := QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt := attemptOf
		if onMessageRoute || mention.Target == sentTo {
			attempt = asMessage
		}
		if err := QueueMentionAttempt(ledger, comment.ID, mention, attempt, &attempts[index]); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	referenceChanges, err := s.QueueCommentReferences(r.Context(), tx, ledger, comment, reads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events := []*model.Event{}
	if snapshot != nil {
		snapshotEvent, err := s.CommitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, snapshotEvent)
	}
	if reopenedRoot != nil {
		payload, err := s.CommentEventPayload(r.Context(), tx, ledger, reopenedRoot, reopenedArtifactName, CommentEventThread{}, model.ReferenceChanges{})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		event, err := s.QueueEvent(ledger, model.CommentReopened.New(owner.Event(actor), actor, payload))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		events = append(events, event)
	}
	event, err := s.QueueCommentCreated(
		r.Context(), tx, ledger, owner, &comment, artifactName, threadTarget, waitingOn, referenceChanges, start.CommentResolution, stored, reads,
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events = append(events, event)
	comment.Anchor = AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	if comment.AskID != nil {
		following, err := asks.FollowAuthor(r.Context(), ledger.Asks, start.lock, *comment.AskID, actor, comment.CreatedAt)
		if err == nil {
			err = ledger.Queue(func(b *store.WriteBatch) error {
				following.QueueCaused(b, graphstore.LatestEvent)
				return nil
			})
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var intentIDs []string
	if len(resolvedMentions) > 0 {
		if err := QueueMentionIntents(ledger, comment, resolvedMentions, attemptOf, &intentIDs); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if registered.Anchor != nil {
		if refresh, refreshed := model.AnchorRefreshOf(*registered.Anchor, *comment.Anchor); refreshed {
			refreshEvent, err := s.queueCreatedCommentRefresh(r.Context(), tx, ledger, registered, refresh, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			events = append(events, refreshEvent)
		}
	}
	if s.BeforeDeliveryCommit != nil {
		if err := ledger.AfterWrites(func(*store.WriteBatch) error {
			return s.BeforeDeliveryCommit(r.Context(), tx, DeliveryWrite{
				PostKind:  model.IntentPostComment,
				PostID:    comment.ID,
				IntentIDs: intentIDs,
			})
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var keep func(context.Context, pgx.Tx) error
	if mutation := GoingMutation(r.Context()); mutation != nil {
		if comment.Suggestion == nil || comment.Anchor == nil || comment.IssueKey == nil ||
			mutation.document == nil || mutation.Item != comment.Anchor.ArtifactID || mutation.documentIssue != *comment.IssueKey {
			s.WriteHandlerError(w, r, ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.answerBody = GoingValue(struct {
				ID string `json:"id"`
			}{comment.ID})
			return mutation.Keep(ctx, tx, &goingplan.Effect{
				Kind: "suggestion", Item: *comment.IssueKey, Artifact: comment.Anchor.ArtifactID,
				Comment: comment.ID, Fields: []string{"suggestion"},
			}, http.StatusCreated)
		}
	}
	if err := ledger.CommitReading(r.Context(), keep); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), AppendedEvents(events...)...)
	if event.Payload.(model.CommentEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = attempts
	if direct != nil {
		if direct.ReturnPending {
			s.runAfterDeliveryCommit(r.Context(), DeliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intentIDs})
		} else {
			s.awaitOneAttemptSettled(r.Context(), &comment, intentIDs)
		}
		direct.noted(r.Context(), comment)
		AnswerPost(w, r, http.StatusCreated, texttrees.NewShapedComment(comment, texttrees.Wanted(r)))
		return
	}
	if _, message := MessageRouteOf(r); message {
		s.awaitOneAttemptSettled(r.Context(), &comment, intentIDs)
	}
	AnswerPost(w, r, http.StatusCreated, displaymodel.WithAdvice(CommentWriteResponse{
		ShapedComment: texttrees.NewShapedComment(comment, texttrees.Wanted(r)), AskWaitingOn: waitingOn, People: people,
		JoinedThread: joinedThread, Under: threadTarget.Under.address(),
	}, advice))
}

func (s *Server) queueCreatedCommentRefresh(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, refresh model.AnchorRefresh, actor model.Actor,
) (*model.Event, error) {
	build, err := s.CommentAnchorRefreshEvent(ctx, tx, comment, actor, false)
	if err != nil {
		return nil, err
	}
	event, err := build(refresh)
	if err != nil {
		return nil, err
	}
	return s.QueueEvent(ledger, event)
}

func joinedThreadBy(ctx context.Context, q Queryer, actor model.Actor, target CommentThreadTarget, rowID string) (string, error) {
	if actor.Kind != "session" || target.AskID != nil {
		return "", nil
	}
	if target.ReplyTo == nil {
		return rowID, nil
	}
	state, err := ReadThreadFollowState(ctx, q, *target.ReplyTo, actor.ID)
	if err != nil || state.Following() {
		return "", err
	}
	return *target.ReplyTo, nil
}

type IssueComment struct {
	Author model.Actor                     `json:"-" dispatch:"private"`
	Words  func(before model.Issue) string `json:"-" dispatch:"private"`
}

type PreparedIssueComment struct {
	comment model.Comment
	reads   CommentReads
	index   writequeue.Step
	changes model.ReferenceChanges
	people  []string
}

func (prepared *PreparedIssueComment) mention() threads.Write {
	comment := prepared.comment
	return threads.Write{
		ThreadID: comment.ID, Kind: "comment", ItemKind: "comment", IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: comment.Author,
	}
}

func (s *Server) QueueIssueComment(
	ctx context.Context, tx pgx.Tx, queue WriteQueue, owner Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	return s.QueueIssueCommentAs(ctx, tx, queue, CommentRowID(), owner, author, body)
}

func (s *Server) QueueIssueCommentAs(
	ctx context.Context, tx pgx.Tx, queue WriteQueue, id string, owner Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	prepared, err := s.prepareIssueCommentAs(queue.ReadContext(ctx), tx, id, owner, author, body)
	if err != nil {
		return nil, "", err
	}
	return s.QueuePreparedIssueComment(ctx, tx, queue, prepared)
}

func (s *Server) PrepareIssueComment(
	ctx context.Context, tx pgx.Tx, owner Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	return s.prepareIssueCommentAs(ctx, tx, CommentRowID(), owner, author, body)
}

// PrepareStateReason prepares the comment that the reason author gives for an issue's new state is
// stored as. The people whom its text names are recorded as those of a posted comment are.
func (s *Server) PrepareStateReason(
	ctx context.Context, tx pgx.Tx, key string, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	prepared, err := s.PrepareIssueComment(ctx, tx, IssueOwner(key), author, body)
	if err != nil {
		return nil, err
	}
	prepared.people, err = VisiblePersonMentions(ctx, tx, prepared.mention(), threads.PeopleIn(prepared.comment.Body, s.Deps.Origins), nil)
	if err != nil {
		return nil, err
	}
	return prepared, nil
}

func (s *Server) prepareIssueCommentAs(
	ctx context.Context, tx pgx.Tx, id string, owner Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, Deref(owner.IssueKey), Deref(owner.ArtifactID))
	}
	if err := BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	comment := model.Comment{
		ID: id, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	comment.CreatedAt = reads.CreatedAt
	changes, index, err := s.PlanPendingItem(ctx, tx, author, refs.ItemComment, comment.ID, body,
		refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}, comment.CreatedAt, true, &reads.Item)
	if err != nil {
		return nil, err
	}
	return &PreparedIssueComment{comment: comment, reads: reads, index: index, changes: changes}, nil
}

func (s *Server) QueuePreparedIssueComment(
	ctx context.Context, tx pgx.Tx, queue WriteQueue, prepared *PreparedIssueComment,
) (*model.Event, string, error) {
	comment := prepared.comment
	stored, err := QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", prepared.reads)
	if err != nil {
		return nil, "", err
	}
	if err := queue.Queue(func(b *store.WriteBatch) error {
		threads.Record(b, prepared.mention(), prepared.people, nil, mentionedPeople(&prepared.people))
		return nil
	}); err != nil {
		return nil, "", err
	}
	if err := queue.Queue(prepared.index); err != nil {
		return nil, "", err
	}
	created, err := s.QueueCommentCreated(ctx, tx, queue, OwnerOf(comment.IssueKey, comment.ArtifactID), &comment, "",
		CommentThreadTarget{}, "", prepared.changes, CommentResolution{}, stored, prepared.reads)
	return created, comment.Body, err
}

func replyReopensRoot(root model.Comment) bool {
	decided := root.Suggestion != nil && root.Suggestion.Accepted != nil
	return root.Resolved && !decided
}

func CommentRowID() string {
	return uuid.NewString()
}

type CommentReads struct {
	CreatedAt time.Time `json:"-" dispatch:"private"`
	Project   string    `json:"-" dispatch:"private"`
	Parties   []string  `json:"-" dispatch:"private"`
	Item      itemReads `json:"-" dispatch:"private"`
	followers []model.AskFollower
}

func ReadNewComment(ctx context.Context, tx pgx.Tx, comment model.Comment) (CommentReads, error) {
	var reads CommentReads
	b := &pgx.Batch{}
	b.Queue(`select clock_timestamp()`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&reads.CreatedAt)
	})
	graphstore.QueueScopeOf(b, comment.IssueKey, comment.ArtifactID, &reads.Project, &reads.Parties)
	index, err := refs.QueueItemIndex(b, refs.ItemComment, comment.ID)
	if err != nil {
		return CommentReads{}, err
	}
	refs.QueueHeldTargets(b, string(refs.ItemComment), comment.ID, &reads.Item.held)
	if comment.AskID != nil {
		asks.QueueFollowersUnchecked(b, *comment.AskID, &reads.followers)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return CommentReads{}, err
	}
	if reads.Item.Index, err = index.Index(ctx, tx); err != nil {
		return CommentReads{}, err
	}
	return reads, nil
}

func QueueCommentRow(
	ctx context.Context, tx pgx.Tx, queue WriteQueue, comment *model.Comment, visibility, suggestionKind string, reads CommentReads,
	placed ...graphstore.Tuple,
) (CommentStoreWrite, error) {
	author, err := EncodeJSON(comment.Author)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	var anchor any
	if comment.Anchor != nil {
		if anchor, err = EncodeJSON(comment.Anchor); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	var suggestion any
	if comment.Suggestion != nil {
		if suggestion, err = EncodeJSON(storedSuggestion{Suggestion: *comment.Suggestion, Kind: suggestionKind}); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	comment.CreatedAt = reads.CreatedAt
	stored, err := CommentStored(ctx, tx, comment.ID, comment.Author, comment.CreatedAt, visibility, comment.Anchor, comment.ArtifactID, reads.Project, reads.Parties, placed...)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	if !stored.Unprojected {
		if err := queue.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stored.Written)
			return nil
		}); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	nodeKind, nodeAddress := stored.RowNode()
	quote, occurrence := ReplyQuote(comment.ReplyBlock)
	if err := QueueExec(queue, `
		insert into comments (id, issue_key, artifact_id, direct_session_id, broadcast_id, broadcast_position, author, body, anchor, reply_to,
		                      ask_id, turn, suggestion, replies_to_block, replies_to_quote, replies_to_occurrence, answers, node_kind,
		                      node_address, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
	`, comment.ID, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, comment.BroadcastID, comment.BroadcastPosition, author,
		comment.Body, anchor, comment.ReplyTo, comment.AskID, comment.Turn, suggestion, comment.RepliesToBlock, quote, occurrence,
		comment.Answers, nodeKind, nodeAddress, comment.CreatedAt); err != nil {
		return CommentStoreWrite{}, err
	}
	return stored, nil
}

func (s *Server) QueueCommentReferences(ctx context.Context, tx pgx.Tx, queue WriteQueue, comment model.Comment, reads CommentReads) (model.ReferenceChanges, error) {
	pending := refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: comment.ReplyTo, AskID: comment.AskID}
	if comment.Anchor != nil {
		pending.AnchorArtifactID = &comment.Anchor.ArtifactID
	}
	return s.queueItemReferences(ctx, tx, queue, comment.Author, refs.ItemComment, comment.ID, comment.Body, pending, comment.CreatedAt, true, &reads.Item)
}

func (s *Server) QueueCommentCreated(
	ctx context.Context, tx pgx.Tx, queue WriteQueue, owner Owner, comment *model.Comment, artifactName string,
	thread CommentThreadTarget, waitingOn string, references model.ReferenceChanges, resolved CommentResolution,
	stored CommentStoreWrite, reads CommentReads,
) (*model.Event, error) {
	ledger, _ := queue.(*docs.Ledger)
	payload, err := s.CommentEventPayload(ctx, tx, ledger, comment, artifactName, thread.EventThread(waitingOn), references)
	if err != nil {
		return nil, err
	}
	payload.Under = thread.Under.address()
	payload.SuppressRoute, payload.SuppressedRoute, payload.SuppressedRouteSessionID = resolved.routeSuppression()
	payload.MentionsDecideRoutes = resolved.DecidesRoutes
	if comment.AskID != nil {
		payload.AskSessions = AskSessions(reads.followers, thread.AskAuthorSession, comment.Author)
	}
	logins := events.ThreadLoginsOf(CommentThread(*comment))
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		root := comment.Author
		if thread.ReplyRoot != nil {
			root = thread.ReplyRoot.Author
		}
		payload.ThreadLogins, logins = DirectThreadLogins(root), nil
	}
	event, err := s.QueueLoggedEvent(queue, model.CommentCreated.New(owner.Event(comment.Author), comment.Author, payload), logins, "comment", comment.ID)
	if err != nil {
		return nil, err
	}
	if stored.Unprojected {
		return event, nil
	}
	cause := stored.Cause
	if cause == 0 {
		cause = graphstore.LatestEvent
	}
	return event, queue.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, stored.Written, cause)
		return graphstore.QueueAuthored(b, graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, cause)
	})
}

type CommentStoreWrite struct {
	Written     graphstore.Uncaused `json:"-" dispatch:"private"`
	Unprojected bool                `json:"-" dispatch:"private"`
	Cause       int64               `json:"-" dispatch:"private"`
}

func CommentStored(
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
	placed ...graphstore.Tuple,
) (CommentStoreWrite, error) {
	var artifacts []string
	if anchor != nil {
		artifacts = append(artifacts, anchor.ArtifactID)
	}
	if ownerArtifactID != nil {
		artifacts = append(artifacts, *ownerArtifactID)
	}
	addresses, err := artifactAddresses(ctx, tx, artifacts)
	if err != nil {
		return CommentStoreWrite{}, err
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
			return CommentStoreWrite{}, err
		}
		return CommentStoreWrite{Unprojected: true}, nil
	}
	node, tuples := graphstore.CommentFacts(nil, rowID, author, at, graphstore.NoEvent, anchorAddress, ownerAddress, project, parties)
	node.Visibility = visibility
	return CommentStoreWrite{Written: graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(node)}, append(tuples, placed...))}, nil
}

func (w CommentStoreWrite) RowNode() (nodeKind, nodeAddress *string) {
	if w.Unprojected {
		return nil, nil
	}
	node := w.Written.Nodes[0]
	return &node.Kind, &node.ID
}

func artifactAddresses(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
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
