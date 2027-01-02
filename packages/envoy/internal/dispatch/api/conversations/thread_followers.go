package conversations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ThreadRootless(commentID string) error {
	return core.Errorf(apicode.ThreadRootless,
		"comment %s's thread has no root comment within %d replies above it", commentID, recipients.MaxDepth)
}

func linkThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool, at time.Time, command model.Event) error {
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) (err error) {
		store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
			err = graphstore.QueueSessionRecorded(b, sessionID, command.Actor, at, command.ID)
		})
		graphstore.QueueWrite(b, nil, []graphstore.Tuple{
			graphstore.FollowedBy(graphstore.KindComment, root, sessionID, follow, command.Actor, at, command.ID),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("link session %s to the thread of comment %s: %w", sessionID, root, err)
	}
	return nil
}

type CommentThreadFollower struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title" description:"The newest title the session stamped on anything it wrote; empty where it stamped none, or where the caller may not see the session."`
	How       string `json:"how" enum:"explicit,writer,document,spec" description:"Why the thread reaches the session: explicit, it followed the thread (PUT /api/v2/comments/{id}/followers/{session_id}); writer, it wrote a comment in the thread; document, the thread's document credits it and nothing else names it; spec, the spec of the comment's issue credits it and nothing else names it, listed only while that issue has no route and no session claimant."`
}

type commentThreadFollowers struct {
	Followers []CommentThreadFollower `json:"followers" nullable:"false"`
}

func (s *Server) listCommentThreadFollowers(w http.ResponseWriter, r *http.Request) {
	if !s.AdmitsDirectPostRead(w, r) {
		return
	}
	ctx, pool, id := r.Context(), s.Deps.Store.Pool, r.PathValue("id")
	missing := core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, missing)
		return
	}
	direct, _, opening, _, err := core.DirectPostOwner(ctx, pool, id)
	if err == nil && direct {
		err = s.RefuseUnreadDirectPost(ctx, pool, opening, missing)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !direct && !s.ReadsProjectOf(w, r, s.ProjectOfComment, missing) {
		return
	}
	root, askID, err := conversationkit.ThreadRootOf(ctx, pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if askID != "" {
		core.WriteError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, whose followers the ask's own route lists: GET /api/v1/asks/%s/followers",
			id, askID, askID))
		return
	}
	if root == "" {
		s.WriteHandlerError(w, r, ThreadRootless(id))
		return
	}
	followers, err := s.ReadCommentThreadFollowers(ctx, pool, root)
	if err == nil && direct {
		var after context.Context
		after, followers, err = s.seenFollowers(ctx, w, followers)
		if err == nil && after != ctx {
			err = s.RefuseUnreadDirectPost(after, pool, opening, missing)
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, commentThreadFollowers{Followers: followers})
}

func (s *Server) seenFollowers(ctx context.Context, w http.ResponseWriter, followers []CommentThreadFollower) (context.Context, []CommentThreadFollower, error) {
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, followingSessions(followers), nil)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, slices.DeleteFunc(followers, func(follower CommentThreadFollower) bool { return !visibility.Seen[follower.SessionID] }), nil
}

func followingSessions(followers []CommentThreadFollower) []string {
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	return sessions
}

func issueReachQuery(key string) string {
	return `
	select i.key, i.route, ` + recipients.IssueSessionClaimantSQL + `
	from issues i
	where i.key = ` + key
}

var (
	reachOfIssueQuery     = issueReachQuery("$1")
	reachOfCommentQuery   = issueReachQuery("(select issue_key from comments where id = $1)")
	threadRecipientsQuery = recipients.Recipients("$1::uuid[]")
	threadLeavesQuery     = recipients.Leaves("$1::uuid[]")
	specCreditsQuery      = recipients.PrimaryDocumentAuthors("$1::text[]")

	requestThreadRecipientsQuery = recipients.RequestRecipients("$1::uuid[]")
	requestSpecCreditsQuery      = recipients.RequestPrimaryDocumentAuthors("$1::text[]")
)

// ReadCommentThreadFollowers reads the sessions that a person's reply in the thread of root reaches, of those that the
// caller of ctx sees.
func (s *Server) ReadCommentThreadFollowers(ctx context.Context, q core.Queryer, root string) ([]CommentThreadFollower, error) {
	followers, err := s.ThreadFollowersUnchecked(ctx, q, root)
	if err != nil {
		return nil, err
	}
	sessions := followingSessions(followers)
	hidden, err := s.SessionHidden(ctx, q, sessions)
	if err != nil {
		return nil, fmt.Errorf("read which followers of the thread of comment %s the caller sees: %w", root, err)
	}
	titles, err := delivery.ResolveSessionTitles(ctx, q, slices.DeleteFunc(sessions, hidden))
	if err != nil {
		return nil, fmt.Errorf("read the titles of the followers of the thread of comment %s: %w", root, err)
	}
	followers = slices.DeleteFunc(followers, func(follower CommentThreadFollower) bool { return hidden(follower.SessionID) })
	for index := range followers {
		followers[index].Title = titles[followers[index].SessionID]
	}
	return followers, nil
}

// ReadCommentThreadFollower reads how session follows the thread of root, also where the caller of ctx does not see the
// session. Its title is empty then. It fails for a session that the thread does not reach.
func (s *Server) ReadCommentThreadFollower(ctx context.Context, q core.Queryer, root, session string) (CommentThreadFollower, error) {
	followers, err := s.ThreadFollowersUnchecked(ctx, q, root)
	if err != nil {
		return CommentThreadFollower{}, err
	}
	index := slices.IndexFunc(followers, func(follower CommentThreadFollower) bool { return follower.SessionID == session })
	if index < 0 {
		return CommentThreadFollower{}, fmt.Errorf("session %s follows the thread of comment %s, and the read of its followers finds no such session", session, root)
	}
	titles, err := s.SeenSessionTitles(ctx, q, []string{session})
	if err != nil {
		return CommentThreadFollower{}, fmt.Errorf("read the title of session %s: %w", session, err)
	}
	followers[index].Title = titles[session]
	return followers[index], nil
}

// ThreadFollowersUnchecked reads the sessions that a person's reply in the thread of root reaches, also those that the
// caller of ctx does not see.
func (s *Server) ThreadFollowersUnchecked(ctx context.Context, q core.Queryer, root string) ([]CommentThreadFollower, error) {
	followers := []CommentThreadFollower{}
	left := map[string]bool{}
	var issueKey, claimant string
	var route *string
	thread := []string{root}
	batch := &pgx.Batch{}
	recipientsQuery, creditsQuery := threadRecipientsQuery, specCreditsQuery
	if s.StoreOf(ctx).Pool.IsRequest() {
		recipientsQuery, creditsQuery = requestThreadRecipientsQuery, requestSpecCreditsQuery
	}
	batch.Queue(recipientsQuery, thread).Query(func(rows pgx.Rows) error {
		var follower CommentThreadFollower
		_, err := pgx.ForEachRow(rows, []any{nil, &follower.SessionID, &follower.How}, func() error {
			followers = append(followers, follower)
			return nil
		})
		return err
	})
	batch.Queue(threadLeavesQuery, thread).Query(func(rows pgx.Rows) error {
		var sessionID string
		_, err := pgx.ForEachRow(rows, []any{nil, &sessionID}, func() error {
			left[sessionID] = true
			return nil
		})
		return err
	})
	batch.Queue(reachOfCommentQuery, root).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&issueKey, &route, &claimant); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("read who follows the thread of comment %s: %w", root, err)
	}
	if issueKey != "" && recipients.ReachesSpecCredits(route, claimant) {
		var err error
		if followers, err = specCredits(ctx, q, creditsQuery, issueKey, followers); err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(followers, func(follower CommentThreadFollower) bool { return left[follower.SessionID] }), nil
}

// SpecReach lists the sessions that a person's words on an issue reach for no other reason than that the issue's
// spec credits them: none while the issue has a route, or a session that claims it. q can be under the row policies.
func SpecReach(ctx context.Context, q core.Queryer, issueKey string) ([]string, error) {
	var key, claimant string
	var route *string
	err := q.QueryRow(ctx, reachOfIssueQuery, issueKey).Scan(&key, &route, &claimant)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !recipients.ReachesSpecCredits(route, claimant) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read whom %s reaches: %w", issueKey, err)
	}
	credited, err := specCredits(ctx, q, requestSpecCreditsQuery, issueKey, nil)
	sessions := make([]string, len(credited))
	for index, follower := range credited {
		sessions[index] = follower.SessionID
	}
	return sessions, err
}

func specCredits(ctx context.Context, q core.Queryer, statement, issueKey string, followers []CommentThreadFollower) ([]CommentThreadFollower, error) {
	listed := make(map[string]bool, len(followers))
	for _, follower := range followers {
		listed[follower.SessionID] = true
	}
	rows, err := q.Query(ctx, statement, []string{issueKey})
	if err != nil {
		return nil, fmt.Errorf("read the sessions the spec of %s credits: %w", issueKey, err)
	}
	var sessionID string
	if _, err := pgx.ForEachRow(rows, []any{nil, &sessionID}, func() error {
		if !listed[sessionID] {
			listed[sessionID] = true
			followers = append(followers, CommentThreadFollower{SessionID: sessionID, How: recipients.HowSpec})
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the sessions the spec of %s credits: %w", issueKey, err)
	}
	return followers, nil
}

func (s *Server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, true)
}

func (s *Server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, false)
}

func (s *Server) changeThreadFollowerV1(w http.ResponseWriter, r *http.Request, follow bool) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	if (&Server{Server: s.Server}).RefusedDirectPostWrite(w, r) {
		return
	}
	sessionID, actor, ok := apiasks.Of(s.Server).AskRoutes().Follower(w, r, follow)
	if ok && s.ChangeThreadFollower(w, r, sessionID, actor, follow, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

type ThreadFollowRead func(ctx context.Context, tx pgx.Tx, root, sessionID, stamped string) error

func titleStoredAtCommit(actor model.Actor, sessionID string) string {
	if actor.Kind != "session" || actor.ID != sessionID || actor.Origin == nil {
		return ""
	}
	return actor.Origin.SessionTitle
}

func (s *Server) ChangeThreadFollower(w http.ResponseWriter, r *http.Request, sessionID string, actor model.Actor, follow bool, read ThreadFollowRead) bool {
	method := http.MethodDelete
	if follow {
		method = http.MethodPut
	}
	ofAsk := func(askID string) string {
		return fmt.Sprintf("%s %s/asks/%s/followers/%s", method, core.VersionPrefix(core.RequestAPIVersion(r)), askID, sessionID)
	}
	err := s.SetThreadFollower(r.Context(), r.PathValue("id"), sessionID, actor, follow, ofAsk, read)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

// SetThreadFollower makes a session follow the thread that a comment is in, or leave it, as actor asks. read reads back
// what the write left, before the commit. ofAsk words the request that does the same for an ask, which the refusal of a
// comment in an ask's thread names.
func (s *Server) SetThreadFollower(ctx context.Context, commentID, sessionID string, actor model.Actor, follow bool, ofAsk func(askID string) string, read ThreadFollowRead) error {
	var comment model.Comment
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, commentID); err != nil {
			return err
		}
		own = core.OwnerOf(comment.IssueKey, comment.ArtifactID)
		return s.Deps.Events.LockOwners(ctx, tx, own.Event(actor))
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	root, err := FollowableThread(ctx, tx, comment.ID, follow, ofAsk)
	if err != nil {
		return err
	}
	if follow {
		if err := apiasks.RefuseUnreachedFollower(ctx, tx, sessionID, core.StepPath{"id": comment.ID}, s.ProjectOfComment); err != nil {
			return err
		}
	}
	state, err := conversationkit.ReadThreadFollowState(ctx, tx, root, sessionID)
	if err != nil {
		return err
	}
	if !state.Changes(follow) {
		if read == nil {
			return nil
		}
		return read(ctx, tx, root, sessionID, "")
	}
	kind := model.ThreadFollowerRemoved
	if follow {
		kind = model.ThreadFollowerAdded
	}
	event, err := s.AppendEvent(ctx, tx, kind.New(own.Event(actor), actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err == nil {
		err = linkThreadFollow(ctx, tx, root, sessionID, follow, state.At, event)
	}
	if err == nil && read != nil {
		err = read(ctx, tx, root, sessionID, titleStoredAtCommit(actor, sessionID))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	s.Publish(ctx, event)
	return nil
}

func FollowableThread(ctx context.Context, q core.Queryer, commentID string, follow bool, ofAsk func(askID string) string) (string, error) {
	root, askID, err := conversationkit.ThreadRootOf(ctx, q, commentID)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		return "", core.Errorf(apicode.AskThread,
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s)",
			commentID, askID, verb, askID, ofAsk(askID))
	case root == "":
		return "", ThreadRootless(commentID)
	}
	return root, nil
}
