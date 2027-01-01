package conversationkit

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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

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
		return core.Errorf(apicode.MentionInput, "mention target must be role:<name>, session:<id>, or person:<login>")
	}
	return nil
}

func commentPartiesOf(input core.CommentInput, body []text.Located) (threads.Parties, error) {
	parties := threads.Parties{Targets: make([]string, 0, len(input.Mentions)+len(body))}
	seen := make(map[string]struct{}, len(input.Mentions)+len(body))
	for _, mention := range input.Mentions {
		if err := checkMentionRoute(mention.Target); err != nil {
			return threads.Parties{}, err
		}
		if _, duplicate := seen[mention.Target]; duplicate {
			return threads.Parties{}, core.Errorf(apicode.MentionInput, "mentions must not repeat a target")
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

func ValidateCommentMentions(input core.CommentInput, body []text.Located) (string, threads.Parties, error) {
	parties, err := commentPartiesOf(input, body)
	if err != nil {
		return "", threads.Parties{}, err
	}
	if !parties.Named {
		if input.Delivery != nil {
			return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "delivery requires mentions")
		}
		return "", threads.Parties{}, nil
	}
	if len(parties.Targets) > contracts.MaxCommentMentions {
		return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "mentions allow at most %d targets", contracts.MaxCommentMentions)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !listenerwire.IsDeliveryMode(delivery) {
			return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, parties, nil
}

func CommentTurnRefusal(input core.CommentInput, askThread bool) error {
	if input.Turn == nil {
		return nil
	}
	if !askThread {
		refusal := core.Errorf(apicode.TurnRequiresAsk, "turn is only valid on a reply to an ask")
		if input.ReplyTo == nil && input.Anchor == nil && input.Suggestion == nil {
			refusal.Input = "ask_id"
		}
		return refusal
	}
	if *input.Turn != "human" && *input.Turn != "agent" {
		return core.Errorf(apicode.InvalidComment, "turn must be human or agent")
	}
	return nil
}

func CommentBodyRefusal(input core.CommentInput) error {
	if input.Suggestion == nil && strings.TrimSpace(input.Body) == "" {
		return core.Errorf(apicode.InvalidComment, "comment body is required")
	}
	return nil
}

func CommentClosedWrite(input core.CommentInput) core.ClosedWrite {
	// A suggestion is the one comment write a closed issue refuses (refuseClosed).
	if input.Suggestion != nil {
		return core.RefusedWhenClosed
	}
	return core.TakenWhenClosed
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
	ReplyBlock       *NamedBlock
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

func (s *Server) ReplayComment(w http.ResponseWriter, r *http.Request, point core.CommentRecovery, stored []byte) {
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
	s.WriteRefreshed(w, r, http.StatusCreated, stored, core.ReplayedComment{Comment: hydrated[0], JoinedThread: point.JoinedThread, Under: point.Under})
}

func (s *Server) NormalizeCommentThreadTarget(
	ctx context.Context,
	q core.Queryer,
	who model.Actor,
	owner core.Owner,
	input core.CommentInput,
) (CommentThreadTarget, refs.ItemRepair, error) {
	if input.ReplyTo != nil && input.AskID != nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to and ask_id cannot both be set")
	}
	if input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "replies cannot carry anchors")
	}
	if input.Suggestion != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "replies cannot carry suggestions")
	}
	if input.ReplyToBlock != nil && input.ReplyTo == nil && input.AskID == nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment,
			"reply_to_block requires reply_to, the comment whose block it names, or ask_id, the ask whose part it names")
	}
	if input.ReplyTo != nil {
		if strings.TrimSpace(*input.ReplyTo) == "" {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		if !isRowID(*input.ReplyTo) {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		parent, err := s.loadOwnedComment(ctx, q, owner, *input.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, err
		}
		if parent.DeletedAt != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.DeletedPostError(refs.ItemComment)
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
	ctx context.Context, q core.Queryer, who model.Actor, post AnsweredPost, blockID string,
	quote *string, occurrence *int,
) (refs.ItemRepair, *NamedBlock, error) {
	return s.PlanReplyBlock(ctx, q, who, post, blockID, "reply_to_block", apicode.InvalidComment, quote, occurrence)
}

func (s *Server) ThreadHeadOf(
	ctx context.Context, q core.Queryer, owner core.Owner, from model.Comment,
) (CommentThreadTarget, error) {
	target, err := s.threadHeadFrom(ctx, q, owner, from)
	if err != nil {
		return CommentThreadTarget{}, err
	}
	target.Answers = &from.ID
	return target, nil
}

func (s *Server) threadHeadFrom(
	ctx context.Context, q core.Queryer, owner core.Owner, from model.Comment,
) (CommentThreadTarget, error) {
	root := from
	for depth := 1; ; depth++ {
		if root.AskID != nil {
			return s.DescribeAsk(ctx, q, owner, root.AskID)
		}
		if root.ReplyTo == nil {
			return CommentThreadTarget{ReplyTo: &root.ID, ReplyRoot: &root}, nil
		}
		if depth >= core.ParentDepthCap {
			return CommentThreadTarget{}, core.Errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")
		}
		next, err := s.loadOwnedComment(ctx, q, owner, *root.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, err
		}
		root = next
	}
}

func (s *Server) DescribeAsk(
	ctx context.Context, q core.Queryer, owner core.Owner, askID *string,
) (CommentThreadTarget, error) {
	facts, err := asks.FactsUnchecked(ctx, q, *askID)
	on := store.OwnerOf(owner.IssueKey, owner.ArtifactID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (on == nil || facts.Owner() != *on) {
		return CommentThreadTarget{}, core.Errorf(apicode.InvalidComment, "ask_id must identify an ask on this owner")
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
	ctx context.Context, owner core.Owner, input core.CommentInput, targets []string, delivery string,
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

func (s *Server) readCommentRoutes(ctx context.Context, owner core.Owner, askID *string) (commentRoute, bool, error) {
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

func (s *Server) beginCommentWrite(
	ctx context.Context, owner core.Owner, resolved CommentResolution, write core.ClosedWrite, place func(context.Context, pgx.Tx) error,
) (commentWrite, error) {
	var lock store.OwnerLock
	var status *string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if lock, status, err = s.lockCommentOwner(ctx, tx, owner, resolved.route, write); err != nil {
			return err
		}
		return place(ctx, tx)
	})
	if err != nil {
		return commentWrite{}, err
	}
	return commentWrite{tx: tx, lock: lock, status: status, CommentResolution: resolved}, nil
}

type commentPlace struct {
	responds *respondsTo
	thread   CommentThreadTarget
	repair   refs.ItemRepair
}

func (s *Server) commentPlaceOf(ctx context.Context, tx pgx.Tx, actor, reader model.Actor, owner core.Owner, input core.CommentInput) (commentPlace, error) {
	under, responds, err := CommentTreePlace(ctx, tx, reader, owner, input)
	if err != nil {
		return commentPlace{}, err
	}
	place := commentPlace{responds: responds}
	if place.thread, place.repair, err = s.NormalizeCommentThreadTarget(ctx, tx, actor, owner, input); err != nil {
		return commentPlace{}, err
	}
	place.thread.Under = under
	if root := place.thread.ReplyRoot; root != nil {
		return place, core.ClaimCommented(tx, *root)
	}
	return place, s.claimAnchorDocument(ctx, tx, owner, input.Anchor, core.CommentMarkKind(input))
}

func (s *Server) lockCommentOwner(ctx context.Context, tx pgx.Tx, owner core.Owner, route commentRoute, write core.ClosedWrite) (store.OwnerLock, *string, error) {
	lock, status, err := core.HoldOwnerForWrite(ctx, tx, owner, write)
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
		return store.OwnerLock{}, nil, core.ErrStaleResolution
	}
	return lock, status, nil
}

func (s *Server) CreateCommentFor(w http.ResponseWriter, r *http.Request, owner core.Owner) {
	var input core.CommentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ValidateAndWriteComment(w, r, owner, input)
}

func (s *Server) ValidateAndWriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, input core.CommentInput) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.ValidateAndWriteComment(w, r, owner, input)
	}) {
		return
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Suggestion != nil {
		suggestion := *input.Suggestion
		suggestion.ReplaceWith = lineending.ToLF(suggestion.ReplaceWith)
		input.Suggestion = &suggestion
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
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
	if err := CommentBodyRefusal(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := CommentRespondsToInput(owner, input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input, err := CommentUnderInput(owner, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var reader model.Actor
	if input.Under != nil || input.RespondsTo != nil {
		if reader, ok = s.underReader(w, r); !ok {
			return
		}
		pool, err := s.ReadyPool()
		if err == nil {
			input, err = CommentRespondsTo(r.Context(), pool, reader, owner, input)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	bodyParties := pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins)
	delivery, parties, err := ValidateCommentMentions(input, bodyParties)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteComment(w, r, owner, ValidatedComment{Input: input, Actor: actor, Visibility: visibility, Delivery: delivery, Parties: parties, Reader: reader})
}

type ValidatedComment struct {
	Input      core.CommentInput `json:"-" dispatch:"private"`
	Actor      model.Actor       `json:"-" dispatch:"private"`
	Visibility string            `json:"-" dispatch:"private"`
	Delivery   string            `json:"-" dispatch:"private"`
	Parties    threads.Parties   `json:"-" dispatch:"private"`
	Reader     model.Actor       `json:"-" dispatch:"private"`
}

func (s *Server) WriteComment(w http.ResponseWriter, r *http.Request, owner core.Owner, validated ValidatedComment) {
	input, actor, visibility, delivery, parties := validated.Input, validated.Actor, validated.Visibility, validated.Delivery, validated.Parties
	mentionTargets := parties.Targets
	isSuggestion := input.Suggestion != nil
	write := CommentClosedWrite(input)
	if len(mentionTargets) > 0 {
		if err := s.RefuseOwnerBeforeLocking(r.Context(), owner, write); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if owner.IssueKey != nil {
		if err := s.RefuseMissingIssueOnPool(r.Context(), *owner.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var place commentPlace
	start, err := core.ResolveThenLock(r.Context(),
		func(ctx context.Context) (CommentResolution, error) {
			return s.resolveCommentDeliveries(ctx, owner, input, mentionTargets, delivery)
		},
		func(ctx context.Context, resolved CommentResolution) (commentWrite, error) {
			return s.beginCommentWrite(ctx, owner, resolved, write, func(ctx context.Context, tx pgx.Tx) (err error) {
				place, err = s.commentPlaceOf(ctx, tx, actor, validated.Reader, owner, input)
				return err
			})
		},
		core.Errorf(apicode.RouteChanged,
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
	responds, threadTarget, repair := place.responds, place.thread, place.repair
	if repair.Owed() {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			repair.Queue(b)
			return nil
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := CommentTurnRefusal(input, threadTarget.AskID != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input.ReplyTo = threadTarget.ReplyTo
	input.AskID = threadTarget.AskID
	replyRoot := threadTarget.ReplyRoot
	turn := threadTarget.ReplyTurn(actor, input.Turn)
	rowID := CommentRowID()
	joinedThread, err := joinedThreadBy(r.Context(), tx, actor, threadTarget, rowID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	markKind := core.CommentMarkKind(input)
	var advice *displaymodel.WriteAdvice
	if owner.IssueKey != nil && status != nil {
		appending := "comment.created"
		record := documentkit.IsCadenceRecord(input.Body)
		if record {
			appending = ""
		}
		advice = documentkit.Of(s.Server).WriteAdvice(
			r.Context(), tx, core.RouteName(r.Context()), *owner.IssueKey, actor, documentkit.AdviceAsks{}, *status, appending, false,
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
		ID: rowID, IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: actor, Body: input.Body, Anchor: anchor,
		ReplyTo: input.ReplyTo, Answers: threadTarget.Answers, AskID: input.AskID, Turn: turn, Suggestion: suggestion,
		Mentions: mentions, Deliveries: []model.CommentDelivery{}, RepliesToBlock: threadTarget.ReplyBlock.NodeID(),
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
	ranked, err := treeTuples(r.Context(), tx, actor, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, rowID, reads.createdAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored, err := QueueCommentRow(r.Context(), tx, ledger, &comment, visibility, projectionKind, reads,
		append(threadTarget.Under.tuples(graphstore.KindComment, rowID, actor, reads.createdAt), ranked...)...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return core.QueueRequestKeyRecovery(r.Context(), b, core.CommentRecovery{CommentID: rowID, JoinedThread: joinedThread, Under: threadTarget.Under.address()})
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
		ThreadID: core.CommentThread(comment), Kind: kind, ItemKind: "comment", IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID,
		ID: comment.ID, At: comment.CreatedAt, Author: actor, BodyPeople: parties.BodyPeople,
	}, parties.People, parties.Explicit, &people); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replyRoot != nil {
		root := *replyRoot
		if ReplyReopensRoot(root) {
			if err := QueueReopen(ledger, &root); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			reopenedRoot = &root
			s.RegisterCommentAnchor(ledger, root, actor)
			reopenedArtifactName, err = s.CommentArtifactName(r.Context(), tx, root)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if root.Anchor != nil {
			replies, err := s.LoadReplyChain(r.Context(), tx, core.EveryReader, "reply_to", root.ID)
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
	for index, mention := range resolvedMentions {
		if err := core.QueueExec(ledger, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, $2, $3, $4)
		`, comment.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := QueueMentionAttempt(ledger, comment.ID, mention, &attempts[index]); err != nil {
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
		snapshotEvent, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, owner, actor, anchor.ArtifactID, artifactName, *snapshot, nil)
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
		if err := QueueMentionIntents(ledger, comment, resolvedMentions, &intentIDs); err != nil {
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
	var keep func(context.Context, pgx.Tx) error
	if mutation := core.GoingMutation(r.Context()); mutation != nil {
		if comment.Suggestion == nil || comment.Anchor == nil || comment.IssueKey == nil ||
			mutation.Document == nil || mutation.Item != comment.Anchor.ArtifactID || mutation.DocumentIssue != *comment.IssueKey {
			s.WriteHandlerError(w, r, core.ErrGoingMutation)
			return
		}
		keep = func(ctx context.Context, tx pgx.Tx) error {
			mutation.AnswerBody = core.GoingValue(struct {
				ID string `json:"id"`
			}{comment.ID})
			return mutation.Keep(ctx, tx, &goingplan.Effect{
				Kind: "suggestion", Item: *comment.IssueKey, Artifact: comment.Anchor.ArtifactID,
				Comment: comment.ID, Fields: []string{"suggestion"},
			}, http.StatusCreated)
		}
	}
	err = s.Hooks.RunBeforeCommentCommit(r.Context(), ledger, tx, comment.ID, &intentIDs)
	if err == nil {
		err = ledger.CommitReading(r.Context(), keep)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), core.AppendedEvents(events...)...)
	if event.Payload.(model.CommentEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(r.Context(), comment.ID, input.Body)
	}
	comment.Deliveries = attempts
	core.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(CommentWriteResponse{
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

func joinedThreadBy(ctx context.Context, q core.Queryer, actor model.Actor, target CommentThreadTarget, rowID string) (string, error) {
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

type PreparedIssueComment struct {
	comment model.Comment
	reads   commentReads
	index   writequeue.Step
	changes model.ReferenceChanges
}

func (s *Server) QueueIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, author model.Actor, body string,
) (*model.Event, string, error) {
	prepared, err := s.PrepareIssueComment(queue.ReadContext(ctx), tx, owner, author, body)
	if err != nil {
		return nil, "", err
	}
	return s.QueuePreparedIssueComment(ctx, tx, queue, prepared)
}

func (s *Server) PrepareIssueComment(
	ctx context.Context, tx pgx.Tx, owner core.Owner, author model.Actor, body string,
) (*PreparedIssueComment, error) {
	body = lineending.ToLF(body)
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("the comment that %s leaves on %s%s has no body", author.ID, core.Deref(owner.IssueKey), core.Deref(owner.ArtifactID))
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	comment := model.Comment{
		ID: CommentRowID(), IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, Author: author, Body: body,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	comment.CreatedAt = reads.createdAt
	changes, index, err := s.PlanPendingItem(ctx, tx, author, refs.ItemComment, comment.ID, body,
		refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}, comment.CreatedAt, true, &reads.item)
	if err != nil {
		return nil, err
	}
	return &PreparedIssueComment{comment: comment, reads: reads, index: index, changes: changes}, nil
}

func (s *Server) QueuePreparedIssueComment(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, prepared *PreparedIssueComment,
) (*model.Event, string, error) {
	comment := prepared.comment
	stored, err := QueueCommentRow(ctx, tx, queue, &comment, graphstore.VisibilityProject, "", prepared.reads)
	if err != nil {
		return nil, "", err
	}
	if err := queue.Queue(prepared.index); err != nil {
		return nil, "", err
	}
	created, err := s.QueueCommentCreated(ctx, tx, queue, core.OwnerOf(comment.IssueKey, comment.ArtifactID), &comment, "",
		CommentThreadTarget{}, "", prepared.changes, CommentResolution{}, stored, prepared.reads)
	return created, comment.Body, err
}

func ReplyReopensRoot(root model.Comment) bool {
	decided := root.Suggestion != nil && root.Suggestion.Accepted != nil
	return root.Resolved && !decided
}

// QueueReopen queues on ledger the write that reopens comment, and reopens it in place.
func QueueReopen(ledger *docs.Ledger, comment *model.Comment) error {
	if err := core.QueueExec(ledger, `
		update comments
		set resolved = false, resolved_by = null, resolved_at = null
		where id = $1
	`, comment.ID); err != nil {
		return err
	}
	comment.Resolved, comment.ResolvedBy, comment.ResolvedAt = false, nil, nil
	return nil
}

func CommentRowID() string {
	return uuid.NewString()
}

type commentReads struct {
	createdAt time.Time
	project   string
	parties   []string
	item      core.ItemReads
	followers []model.AskFollower
}

func ReadNewComment(ctx context.Context, tx pgx.Tx, comment model.Comment) (commentReads, error) {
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
	refs.QueueHeldTargets(b, string(refs.ItemComment), comment.ID, &reads.item.Held)
	if comment.AskID != nil {
		asks.QueueFollowersUnchecked(b, *comment.AskID, &reads.followers)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return commentReads{}, err
	}
	if reads.item.Index, err = index.Index(ctx, tx); err != nil {
		return commentReads{}, err
	}
	return reads, nil
}

func QueueCommentRow(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, comment *model.Comment, visibility, suggestionKind string, reads commentReads,
	placed ...graphstore.Tuple,
) (CommentStoreWrite, error) {
	author, err := core.EncodeJSON(comment.Author)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	var anchor any
	if comment.Anchor != nil {
		if anchor, err = core.EncodeJSON(comment.Anchor); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	var suggestion any
	if comment.Suggestion != nil {
		if suggestion, err = core.EncodeJSON(storedSuggestion{Suggestion: *comment.Suggestion, Kind: suggestionKind}); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	comment.CreatedAt = reads.createdAt
	stored, err := CommentStored(ctx, tx, comment.ID, comment.Author, comment.CreatedAt, visibility, comment.Anchor, comment.ArtifactID, reads.project, reads.parties, placed...)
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
	if err := core.QueueExec(queue, `
		insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, ask_id, turn, suggestion, replies_to_block,
		                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	`, comment.ID, comment.IssueKey, comment.ArtifactID, author, comment.Body, anchor, comment.ReplyTo, comment.AskID, comment.Turn,
		suggestion, comment.RepliesToBlock, quote, occurrence, comment.Answers, nodeKind, nodeAddress, comment.CreatedAt); err != nil {
		return CommentStoreWrite{}, err
	}
	return stored, nil
}

func (s *Server) QueueCommentReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, comment model.Comment, reads commentReads) (model.ReferenceChanges, error) {
	pending := refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: comment.ReplyTo, AskID: comment.AskID}
	if comment.Anchor != nil {
		pending.AnchorArtifactID = &comment.Anchor.ArtifactID
	}
	return s.queueItemReferences(ctx, tx, queue, comment.Author, refs.ItemComment, comment.ID, comment.Body, pending, comment.CreatedAt, true, &reads.item)
}

func (s *Server) QueueCommentCreated(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, comment *model.Comment, artifactName string,
	thread CommentThreadTarget, waitingOn string, references model.ReferenceChanges, resolved CommentResolution,
	stored CommentStoreWrite, reads commentReads,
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
	event, err := s.QueueLoggedEvent(queue, model.CommentCreated.New(owner.Event(comment.Author), comment.Author, payload),
		events.ThreadLoginsOf(core.CommentThread(*comment)), "comment", comment.ID)
	if err != nil {
		return nil, err
	}
	if stored.Unprojected {
		return event, nil
	}
	return event, queue.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, stored.Written, graphstore.LatestEvent)
		return graphstore.QueueAuthored(b, graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, graphstore.LatestEvent)
	})
}

type CommentStoreWrite struct {
	Written     graphstore.Uncaused `json:"-" dispatch:"private"`
	Unprojected bool                `json:"-" dispatch:"private"`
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

func artifactAddresses(ctx context.Context, q core.Queryer, ids []string) (map[string]string, error) {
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
