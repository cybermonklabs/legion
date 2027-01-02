package conversations

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ThreadRootless(commentID string) error {
	return core.Errorf(apicode.ThreadRootless,
		"comment %s's thread has no root comment within %d replies above it", commentID, recipients.MaxDepth)
}

// SetThreadFollow stores that a session follows a thread, or left it, and answers whether it did. It
// stores nothing where that is so already, with the comments of the session counted: a session that
// wrote in the thread follows it with no link, and a comment after a leave ends the leave. The
// trigger comment_thread_follows_link turns the stored row into the session's next link, and takes
// who and why from the session's last event in the thread. So the caller appends that event, and then
// runs linkThreadFollow: at the commit the link would come too late for a read of the followers in
// the same transaction.
func SetThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool) (bool, error) {
	state, err := conversationkit.ReadThreadFollowState(ctx, tx, root, sessionID)
	if err != nil {
		return false, err
	}
	if follow && state.Following() || !follow && state.LeaveStands() {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since)
		values ($1, $2, $3, clock_timestamp())
		on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
	`, root, sessionID, follow); err != nil {
		return false, fmt.Errorf("record session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	return true, nil
}

func linkThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string) error {
	if _, err := tx.Exec(ctx, `set constraints comment_thread_follows_link immediate`); err != nil {
		return fmt.Errorf("link session %s to the thread of comment %s: %w", sessionID, root, err)
	}
	return nil
}

type CommentThreadFollower struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title" description:"The newest title the session stamped on anything it wrote; empty where it stamped none."`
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

const commentIssueReachQuery = `
	select i.key, i.route, ` + recipients.IssueSessionClaimantSQL + `
	from comments c
	join issues i on i.key = c.issue_key
	where c.id = $1
`

var (
	threadRecipientsQuery = recipients.Recipients("$1::uuid[]")
	threadLeavesQuery     = recipients.Leaves("$1::uuid[]")
	specCreditsQuery      = recipients.PrimaryDocumentAuthors("$1::text[]")

	threadRecipientsQueryUnderPolicies = recipients.UnderPolicies(threadRecipientsQuery)
	specCreditsQueryUnderPolicies      = recipients.UnderPolicies(specCreditsQuery)
)

func (s *Server) ReadCommentThreadFollowers(ctx context.Context, q core.Queryer, root string) ([]CommentThreadFollower, error) {
	followers := []CommentThreadFollower{}
	left := map[string]bool{}
	var issueKey, claimant string
	var route *string
	thread := []string{root}
	recipientsQuery := threadRecipientsQuery
	if store.SendsAsRequest(q) {
		recipientsQuery = threadRecipientsQueryUnderPolicies
	}
	batch := &pgx.Batch{}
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
	batch.Queue(commentIssueReachQuery, root).QueryRow(func(row pgx.Row) error {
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
		if followers, err = specCredits(ctx, q, issueKey, followers); err != nil {
			return nil, err
		}
	}
	followers = slices.DeleteFunc(followers, func(follower CommentThreadFollower) bool { return left[follower.SessionID] })
	titles, err := s.SeenSessionTitles(ctx, q, followingSessions(followers))
	if err != nil {
		return nil, fmt.Errorf("read the titles of the followers of the thread of comment %s: %w", root, err)
	}
	for index := range followers {
		followers[index].Title = titles[followers[index].SessionID]
	}
	return followers, nil
}

func specCredits(ctx context.Context, q core.Queryer, issueKey string, followers []CommentThreadFollower) ([]CommentThreadFollower, error) {
	listed := make(map[string]bool, len(followers))
	for _, follower := range followers {
		listed[follower.SessionID] = true
	}
	creditsQuery := specCreditsQuery
	if store.SendsAsRequest(q) {
		creditsQuery = specCreditsQueryUnderPolicies
	}
	rows, err := q.Query(ctx, creditsQuery, []string{issueKey})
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
	ctx := r.Context()
	var comment model.Comment
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		own = core.OwnerOf(comment.IssueKey, comment.ArtifactID)
		return s.Deps.Events.LockOwners(ctx, tx, own.Event(actor))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	root, err := FollowableThread(ctx, tx, core.RequestAPIVersion(r), comment.ID, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if follow {
		if err := apiasks.RefuseUnreachedFollower(r, tx, sessionID, s.ProjectOfComment); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	}
	changed, err := SetThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !changed {
		if read != nil {
			if err := read(ctx, tx, root, sessionID, ""); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
		}
		return true
	}
	kind := model.ThreadFollowerRemoved
	if follow {
		kind = model.ThreadFollowerAdded
	}
	event, err := s.AppendEvent(ctx, tx, kind.New(own.Event(actor), actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err == nil {
		err = linkThreadFollow(ctx, tx, root, sessionID)
	}
	if err == nil && read != nil {
		err = read(ctx, tx, root, sessionID, titleStoredAtCommit(actor, sessionID))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(ctx, event)
	return true
}

func FollowableThread(ctx context.Context, q core.Queryer, version core.ApiVersion, commentID, sessionID string, follow bool) (string, error) {
	root, askID, err := conversationkit.ThreadRootOf(ctx, q, commentID)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		verb, method := "unfollow", http.MethodDelete
		if follow {
			verb, method = "follow", http.MethodPut
		}
		return "", core.Errorf(apicode.AskThread,
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s %s/asks/%s/followers/%s)",
			commentID, askID, verb, askID, method, core.VersionPrefix(version), askID, sessionID)
	case root == "":
		return "", ThreadRootless(commentID)
	}
	return root, nil
}
