package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each lock a request writer of this package takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (store.ExecLockWait,
// store.WriteBatch.QueueLockWait, and the owner lock's own, lockIssueOwners through
// store.LockOwnersAndRead): the write ahead holds it through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault). A shared wait waits behind an exclusive hold.
// The row locks take the rows of one message of a conversation, the caller's Inbox rows of its
// thread, an attempt of that message and an attempt of a mention on a conversation's file, which
// the test writes first.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheRequestWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const login = "marks@example.test"
	message := seedConversationMessage(t, database, model.Actor{Kind: "user", ID: login}, "Held.", "session:ses_lock_waits")
	if _, err := database.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, read_through) values ($1, $2::uuid, 'message', 'WAIT', now())
	`, login, message); err != nil {
		t.Fatalf("write the caller's Inbox row of the message's thread: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ($1, $2::uuid, now())
	`, login, message); err != nil {
		t.Fatalf("write the caller's dismissal of the message's thread: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'steer', 'ses_lock_waits', 'queued')
	`, message); err != nil {
		t.Fatalf("write an attempt of the message: %v", err)
	}
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		with artifact as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_lock_waits', 'held-png', 'held.png', 'image', '{"kind":"user","id":"alice"}')
			returning id
		), comment as (
			insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', 'Held.' from artifact
			returning id
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select id, 'role:reviewer', 1, 'aside', 'ses_lock_waits', 'failed' from comment
		returning comment_id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write an attempt of a mention: %v", err)
	}
	marks := func(mode personMarksLock) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return lockPersonMarks(ctx, tx, login, mode) }
	}
	agentArtifacts := func(ctx context.Context, tx pgx.Tx) error { return lockAgentArtifacts(ctx, tx, "ses_lock_waits") }
	projectDependencies := func(ctx context.Context, tx pgx.Tx) error { return lockProjectIssueDependencies(ctx, tx, "WAIT") }
	specTerms := func(ctx context.Context, tx pgx.Tx) error { return lockSpecTerms(ctx, tx, "WAIT-1") }
	delivered := func(ctx context.Context, tx pgx.Tx) error { return lockDeliveredMessage(ctx, tx, message) }
	withdrawn := func(ctx context.Context, tx pgx.Tx) error { return lockWithdrawnMessages(ctx, tx, []string{message}) }
	replyParent := func(ctx context.Context, tx pgx.Tx) error { return lockReplyParentMessage(ctx, tx, message) }
	messageAttempt := func(ctx context.Context, tx pgx.Tx) error { return lockMessageAttemptTx(ctx, tx, message, 1) }
	commentAttempt := func(ctx context.Context, tx pgx.Tx) error {
		return lockCommentAttemptTx(ctx, tx, comment, "role:reviewer", 1)
	}
	agentRoots := func(ctx context.Context, tx pgx.Tx) error { return lockInboxAgentRoots(ctx, tx, []string{message}) }
	agentThreads := func(ctx context.Context, tx pgx.Tx) error {
		return lockInboxAgentThreads(ctx, tx, login, []string{message})
	}
	threads := func(ctx context.Context, tx pgx.Tx) error { return lockInboxThreads(ctx, tx, login, []string{message}) }
	agentRoot := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueOwnAgentReplyRootLock(b, message)
			return nil
		})
	}
	sessionMoves := func(ctx context.Context, tx pgx.Tx) error { return lockSessionMoves(ctx, tx, "ses_lock_waits") }
	externalCreate := func(ctx context.Context, tx pgx.Tx) error {
		return lockExternalIssueCreation(ctx, tx, "acme/widgets#47")
	}
	provenSessions := func(ctx context.Context, tx pgx.Tx) error { return lockProvenSessions(ctx, tx, "WAIT") }
	provenSessionsShared := func(ctx context.Context, tx pgx.Tx) error { return lockProvenSessionsShared(ctx, tx, "WAIT") }
	githubLink := func(ctx context.Context, tx pgx.Tx) error {
		return lockGitHubIssueLinks(ctx, tx, []string{"acme/widgets#1"})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a conversation's artifacts (lockAgentArtifacts)", Hold: agentArtifacts, Wait: agentArtifacts},
		{Name: "a project's issue dependencies (lockProjectIssueDependencies)", Hold: projectDependencies, Wait: projectDependencies},
		{Name: "the deployment's issue dependencies (lockDeploymentIssueDependencies)", Hold: lockDeploymentIssueDependencies, Wait: lockDeploymentIssueDependencies},
		{Name: "a GitHub issue link (lockGitHubIssueLinks)", Hold: githubLink, Wait: githubLink},
		{Name: "a root's spec terms (lockSpecTerms)", Hold: specTerms, Wait: specTerms},
		{Name: "a person's marks, exclusive (lockPersonMarks)", Hold: marks(marksAlone), Wait: marks(marksAlone)},
		{Name: "a person's marks, shared beside the Inbox (lockPersonMarks)", Hold: marks(marksAlone), Wait: marks(marksBesideTheInbox)},
		{Name: "a delivered message's row (lockDeliveredMessage)", Hold: delivered, Wait: delivered},
		{Name: "a stop's withdrawn messages (lockWithdrawnMessages)", Hold: withdrawn, Wait: withdrawn},
		{Name: "a reply's parent message (lockReplyParentMessage)", Hold: replyParent, Wait: replyParent},
		{Name: "a message attempt's row (lockMessageAttemptTx)", Hold: messageAttempt, Wait: messageAttempt},
		{Name: "a mention attempt's row (lockCommentAttemptTx)", Hold: commentAttempt, Wait: commentAttempt},
		{Name: "the root of the Agent thread a person's own reply marks read (queueOwnAgentReplyRootLock)", Hold: agentRoot, Wait: agentRoot},
		{Name: "the Agent threads' roots (lockInboxAgentRoots)", Hold: agentRoots, Wait: agentRoots},
		{Name: "the caller's Agent thread dismissals (lockInboxAgentThreads)", Hold: agentThreads, Wait: agentThreads},
		{Name: "the caller's Inbox threads (lockInboxThreads)", Hold: threads, Wait: threads},
		{Name: "a session's moves (lockSessionMoves)", Hold: sessionMoves, Wait: sessionMoves},
		{Name: "a GitHub reference during issue creation (lockExternalIssueCreation)", Hold: externalCreate, Wait: externalCreate},
		{Name: "a project's proven-sessions setting, exclusive (lockProvenSessions)", Hold: provenSessions, Wait: provenSessions},
		{Name: "a project's proven-sessions setting, shared behind its writer (lockProvenSessionsShared)", Hold: provenSessions, Wait: provenSessionsShared},
		{
			Name: "an issue's owner and the issues a PATCH names (lockIssueOwners)",
			Hold: func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner("WAIT-2"))
			},
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				_, err := lockIssueOwners(ctx, tx, "WAIT-1", "WAIT-2")
				return err
			},
		},
	})
}

//nolint:paralleltest // it runs the move's wait under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestASessionMovesLockSentWithAPlainExecIsCutAtTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	const session = "ses_moves_control"
	const plainLock = `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	acquire := func(who string, statements func(context.Context, pgx.Tx) error) *pgxpool.Conn {
		connection, err := slow.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take the %s's connection: %v", who, err)
		}
		t.Cleanup(connection.Release)
		testdb.Warm(t, connection, statements)
		return connection
	}
	holding := acquire("holder", func(ctx context.Context, tx pgx.Tx) error { return lockSessionMoves(ctx, tx, session) })
	connection := acquire("waiter", func(ctx context.Context, tx pgx.Tx) error {
		storetest.StatementTimeoutIn(t, tx, "in the waiter's warm-up")
		_, err := tx.Exec(ctx, plainLock, session)
		return err
	})
	holder, err := holding.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := lockSessionMoves(ctx, holder, session); err != nil {
		t.Fatalf("hold the session's moves lock: %v", err)
	}
	waiter, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's transaction: %v", err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	if before := storetest.StatementTimeoutIn(t, waiter, "in the waiter's transaction before the wait"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s", before, storetest.LockWaitRoleDefault)
	}
	_, err = waiter.Exec(ctx, plainLock, session)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Fatalf("a plain Exec of the session's moves lock behind its holder answered %v, want SQLSTATE 57014 at the role's default of %s", err, storetest.LockWaitRoleDefault)
	}
}

// The Inbox's mark-all transaction bounds every statement at inboxReadStatementTimeout
// (boundInboxStatements), its owner-lock waits included (store.QueueLockWait,
// store.LiftDefaultStatementTimeout): the helper lifts only the role's default and keeps a bound
// the transaction set of its own. With the test server's inboxStatementBound well below the role's
// default, a held issue owner lock ends the mark-all's request with SQLSTATE 57014 at that bound
// while the holder still holds the lock, and a holder let go before a longer bound lets the same
// request succeed and mark the thread. The test records, inside public.owner_lock, the
// statement_timeout that request's owner lock runs under, and wants exactly the Inbox's own.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault), and each statement of the mark-all that is to succeed has to end inside longerBound, two thirds of the role's 30 s (store.RoleStatementTimeout), a wall-clock bound parallel tests' load could push past.
func TestTheInboxsLockWaitsKeepItsOwnBound(t *testing.T) {
	ctx := context.Background()
	const (
		shortBound  = 200 * time.Millisecond
		longerBound = store.RoleStatementTimeout * 2 / 3
	)
	t.Run("an owner wait outlasts the statement bound and stores the mark once", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{
			settle: time.Hour, inboxStatementBound: shortBound,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox waits", "A spec")
		thread := seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still unread?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		bounds := storetest.RecordStatementTimeouts(t, database, "user_threads", "update")
		holder := beginGateHold(t, database, "the marked issue")
		if err := store.LockOwner(ctx, holder.tx, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}
		answered := serveRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read",
			map[string]any{"read_through": through}, "alice")
		awaitMarkTurnPlaces(t, database, holder.tx, 1, 0, answered)
		began := time.Now()
		testwait.Quiet(t, "the mark's answer while its owner is held past the statement bound", answered, shortBound*2,
			"the queue wait has no length limit; only waiting longer than the statement bound can show it does not end the request")
		t.Logf("the owner stayed held for %s after the writer queued, longer than the %s statement bound", time.Since(began), shortBound)
		holder.release()
		response := awaitResponse(t, answered)
		if response.Code != http.StatusOK || markedBy(t, response) != 1 {
			t.Fatalf("the mark after the owner was released answered %d %s, want 200 marking one thread", response.Code, response.Body.String())
		}
		if got, _ := readThrough(t, database, thread); got.IsZero() {
			t.Fatal("the mark was not stored")
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{shortBound}) {
			t.Fatalf("the stored mark's updates ran under statement_timeout %v, want once at %s", ran, shortBound)
		}
	})
	t.Run("a SQL statement waiting for a table ends at the Inbox bound", func(t *testing.T) {
		trace := &statementTrace{}
		handler, database, _ := newTestServer(t, testServerOptions{
			settle: time.Hour, inboxStatementBound: shortBound, tracer: trace,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox statement bound", "A spec")
		thread := seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still bounded?")
		before, _ := readThrough(t, database, thread)
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		holder := holdGateThread(t, database)
		logged := captureLog(t)
		began := time.Now()
		response := postInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		elapsed := time.Since(began)
		if response.Code != http.StatusInternalServerError || !strings.Contains(logged.String(), "error.sqlstate=57014") {
			t.Fatalf("mark-all answered %d %s after %s, want 500 from SQLSTATE 57014 at its %s statement bound:\n%s",
				response.Code, response.Body.String(), elapsed, shortBound, logged.String())
		}
		if elapsed < shortBound {
			t.Fatalf("mark-all failed after %s, before its %s statement bound", elapsed, shortBound)
		}
		holder.release()
		if after, _ := readThrough(t, database, thread); !after.Equal(before) {
			t.Fatalf("the failed statement moved the mark from %s to %s", before, after)
		}
	})
	t.Run("succeeds when the table holder lets go before the bound", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{
			settle: time.Hour, inboxStatementBound: longerBound,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox released", "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Released in time?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
		bounds := storetest.RecordStatementTimeouts(t, database, "user_threads", "update")
		holder := holdGateThread(t, database)
		answered := serveRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/read",
			map[string]any{"read_through": through}, "alice")
		storetest.WaitForStatementBehind(t, database, holder.tx, inboxReadLockThreads+" nowait")
		holder.release()
		if response := awaitResponse(t, answered); response.Code != http.StatusOK || markedBy(t, response) != 1 {
			t.Fatalf("mark-all once the table holder let go: status=%d body=%s, want 200 marking one thread",
				response.Code, response.Body.String())
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{longerBound}) {
			t.Fatalf("the mark-all's update ran under statement_timeout %v, want once at %s", ran, longerBound)
		}
	})
}
