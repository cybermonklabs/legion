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

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	var deployID int64
	if err := database.Pool.QueryRow(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
		values ('example/wait', 'renderer', '0123456789abcdef0123456789abcdef01234567', now(), 'route', '{"kind":"user","id":"alice"}')
		returning id`).Scan(&deployID); err != nil {
		t.Fatalf("write the deployment whose row the closing transaction pins: %v", err)
	}
	deployRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select id from deploys where id = $1 for no key update`, deployID)
		return err
	}
	closeDeploy := &closeCheckRead{deploys: map[string]closeDeployRead{
		"example/wait": {before: []displaymodel.Deploy{{ID: deployID}}, programs: []string{"renderer"}},
	}}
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
	githubLink := func(ctx context.Context, tx pgx.Tx) error {
		return lockGitHubIssueLinks(ctx, tx, []string{"acme/widgets#1"})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a conversation's artifacts (lockAgentArtifacts)", Hold: agentArtifacts, Wait: agentArtifacts},
		{Name: "a project's issue dependencies (lockProjectIssueDependencies)", Hold: projectDependencies, Wait: projectDependencies},
		{Name: "the deployment's issue dependencies (lockDeploymentIssueDependencies)", Hold: lockDeploymentIssueDependencies, Wait: lockDeploymentIssueDependencies},
		{Name: "an issue close waiting for its observed deployment row (lockDeployInputs)", Hold: deployRow, Wait: closeDeploy.lockDeployInputs},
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

func TestClosingWithAnUnannouncedDeploymentWakesFanOutAfterCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, "listen "+delivery.DeployFanOutChannel); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := database.Pool.QueryRow(ctx, `
		insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by, fanned_out_at)
		values ('example/wait', 'renderer', '0123456789abcdef0123456789abcdef01234567', now(), 'route', '{"kind":"user","id":"alice"}', null)
		returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	read := &closeCheckRead{deploys: map[string]closeDeployRead{
		"example/wait": {before: []displaymodel.Deploy{{ID: id}}, programs: []string{"renderer"}},
	}}
	if err := read.lockDeployInputs(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	n, err := listener.Conn().WaitForNotification(wait)
	if err != nil || n.Channel != delivery.DeployFanOutChannel {
		t.Fatalf("fan-out did not wake after a close held its unannounced deployment: %+v, %v", n, err)
	}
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
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault), and each statement of the mark-all that is to succeed has to end inside the 5 s longerBound, a wall-clock bound parallel tests' load could push past.
func TestTheInboxsLockWaitsKeepItsOwnBound(t *testing.T) {
	ctx := context.Background()
	const (
		shortBound  = 200 * time.Millisecond
		longerBound = 5 * time.Second
	)
	t.Run("ends at the Inbox's own bound while the owner lock is held", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{
			settle:              time.Hour,
			inboxStatementBound: shortBound,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox kept bound", "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Still bounded?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		request := newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": through}, "alice")
		response := httptest.NewRecorder()
		logged := captureLog(t)
		began := time.Now()
		handler.ServeHTTP(response, request.WithContext(testwait.Context(t)))
		elapsed := time.Since(began)
		logText := logged.String()
		if response.Code != http.StatusInternalServerError ||
			!strings.Contains(logText, "error.sqlstate=57014") || !strings.Contains(logText, "site=api.(*server).markInboxReadUnder:") {
			t.Fatalf("mark-all answered %d %s after %s, want 500 from SQLSTATE 57014 at its own %s bound:\n%s",
				response.Code, response.Body.String(), elapsed, shortBound, logText)
		}
		if elapsed < shortBound {
			t.Fatalf("mark-all failed after %s, before its own %s bound:\n%s", elapsed, shortBound, logText)
		}
	})
	t.Run("succeeds when the holder lets go before the bound", func(t *testing.T) {
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			create table shared_owner_locks (keys text[] not null);
			alter function public.owner_lock(text, integer, text[], double precision, double precision) rename to owner_lock_itself;
			create function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
				legacy_window_secs double precision, mark_window_secs double precision)
			returns table (locked_key text, legacy_fleet boolean) language plpgsql as $$
			begin
				if lock_mode = 'shared' then
					insert into shared_owner_locks (keys) values (lock_keys);
				end if;
				return query select * from public.owner_lock_itself(lock_mode, lock_namespace, lock_keys, legacy_window_secs, mark_window_secs);
			end $$
		`); err != nil {
			t.Fatalf("record each shared owner lock where it is taken: %v", err)
		}
		bounds := storetest.RecordStatementTimeouts(t, database, "shared_owner_locks", "insert")
		handler, _, _ := newTestServer(t, testServerOptions{
			store:               database,
			settle:              time.Hour,
			inboxStatementBound: longerBound,
		})
		issue := createInteractionIssue(t, handler, "INBX", "Inbox released", "A spec")
		seedUnreadThread(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "Released in time?")
		through := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)

		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold %s's owner lock: %v", issue.Key, err)
		}

		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- postInboxRead(t, handler, "alice", map[string]any{"read_through": through})
		}()
		if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, database, "the Mark all read", answered); answeredEarly {
			t.Fatalf("mark-all answered %d %s while this test held %s's owner lock", early.Code, early.Body.String(), issue.Key)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("let %s's owner lock go: %v", issue.Key, err)
		}
		if response := awaitResponse(t, answered); response.Code != http.StatusOK || markedBy(t, response) != 1 {
			t.Fatalf("mark-all once the holder let go: status=%d body=%s, want 200 marking the 1 thread",
				response.Code, response.Body.String())
		}
		if ran := bounds(database.Pool); !slices.Equal(ran, []time.Duration{longerBound}) {
			t.Fatalf("the mark-all's shared owner locks ran under statement_timeout %v, want one at the Inbox's own %s", ran, longerBound)
		}
	})
}
