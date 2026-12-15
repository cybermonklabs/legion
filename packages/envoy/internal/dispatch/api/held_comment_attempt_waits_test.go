package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldCommentList is what another writer of the comment list of issue holds through its commit:
// the issue's owner lock, and the list's comment_watermarks row, which that writer's commit locks
// as its deferred trigger raises the watermark (migration 20261106020619). A writer of the list's
// attempts that holds no owner lock meets that row at its own commit, inside its transaction; one
// that holds the owner first waits for the owner, outside its transaction, on statement.
func heldCommentList(issue, statement string) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = $1 for update`, issue)
			return err
		},
		Statement: statement,
	}
}

// commentAttemptRig is a comment on an issue with one delivery attempt to session:s1, its claim
// as the row holds it (claimed, nil for an unclaimed attempt), and the server that wrote them.
type commentAttemptRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	issue    string
	comment  model.Comment
	claimed  *time.Time
}

// newCommentAttemptRig writes a comment on a fresh issue of project and its attempt 1 to
// session:s1, pending, claimed now where claimed says so and unclaimed otherwise.
func newCommentAttemptRig(t *testing.T, project string, claimed bool) commentAttemptRig {
	t.Helper()
	return newCommentAttemptRigOn(t, nil, project, claimed)
}

func newCommentAttemptRigOn(t *testing.T, database *store.Store, project string, claimed bool) commentAttemptRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, store: database})
	issue := createInteractionIssue(t, handler, project, "A comment's attempt behind its list", "A spec.\n")
	rig := commentAttemptRig{handler: handler, database: database, deps: deps, issue: issue.Key,
		comment: createThreadComment(t, handler, issue.Key, map[string]any{"body": "A comment a send waits on."}, "alice")}
	rig.claimed = rig.seedAttempt(t, rig.comment.ID, claimed)
	return rig
}

func (r commentAttemptRig) seedAttempt(t *testing.T, comment string, claimed bool) *time.Time {
	t.Helper()
	var at *time.Time
	if err := r.database.Pool.QueryRow(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, 'session:s1', 1, 'steer', 'pending', case when $2 then now() end)
		returning claimed_at
	`, comment, claimed).Scan(&at); err != nil {
		t.Fatalf("seed the attempt of comment %s: %v", comment, err)
	}
	return at
}

func (r commentAttemptRig) claim() attemptClaim {
	return attemptClaim{attempt: 1, claimedAt: *r.claimed}
}

func (r commentAttemptRig) key() mentionKey {
	return mentionKey{comment: r.comment.ID, target: "session:s1", attempt: 1}
}

func (r commentAttemptRig) mentionClaim() mentionClaim {
	return mentionClaim{key: r.key(), claimedAt: *r.claimed}
}

func (r commentAttemptRig) attempt(t *testing.T, comment string) (claimed *time.Time, session *string) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(), `
		select claimed_at, session_id from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment).Scan(&claimed, &session); err != nil {
		t.Fatalf("read the attempt of comment %s: %v", comment, err)
	}
	return claimed, session
}

// commentAttemptWriter is one writer of a comment's delivery attempt: whether the rig's attempt
// starts claimed, write, which runs the writer on served as its production caller does, on ctx -
// which no request marks - and answers whether it wrote, and wrote, which reads the attempt's row
// after it.
type commentAttemptWriter struct {
	name    string
	claimed bool
	write   func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool
	wrote   func(t *testing.T, rig commentAttemptRig)
}

// commentAttemptWriters are the callers of writeHoldingCommentOwners, each called as its production
// caller calls it, so a test that ranges over them holds every attempt writer to what that helper
// promises.
var commentAttemptWriters = []commentAttemptWriter{
	{
		name: "recordCommentDeliveryResolution", claimed: true,
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			s1 := "s1"
			_, _, held, err := served.recordCommentDeliveryResolution(ctx, rig.comment,
				ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: &s1}, rig.claim(), nil)
			if err != nil {
				t.Errorf("record the resolution: %v", err)
			}
			return held
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if _, session := rig.attempt(t, rig.comment.ID); session == nil || *session != "s1" {
				t.Fatalf("the attempt names session %v after the record, want s1", session)
			}
		},
	},
	{
		name: "holdCommentDeliveryClaim", claimed: true,
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			_, held, err := served.holdCommentDeliveryClaim(ctx, rig.comment, "session:s1", rig.claim())
			if err != nil {
				t.Errorf("re-check the claim: %v", err)
			}
			return held
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if claimed, _ := rig.attempt(t, rig.comment.ID); claimed == nil || !claimed.After(*rig.claimed) {
				t.Fatalf("the attempt is claimed at %v after the re-check, want after %v", claimed, *rig.claimed)
			}
		},
	},
	{
		name: "awaitMentionRoleHolder", claimed: true,
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			_, released, err := served.awaitMentionRoleHolder(ctx, rig.comment,
				model.CommentDelivery{CommentID: rig.comment.ID, Target: "session:s1"}, rig.claim())
			if err != nil {
				t.Errorf("give the claim back: %v", err)
			}
			return released
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if claimed, _ := rig.attempt(t, rig.comment.ID); claimed != nil {
				t.Fatalf("the attempt is claimed at %v after its claim was given back, want unclaimed", claimed)
			}
		},
	},
	{
		name: "claimQueuedMention",
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			_, mine, err := served.claimQueuedMention(ctx, rig.comment, rig.key())
			if err != nil {
				t.Errorf("claim the owed attempt: %v", err)
			}
			return mine
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if claimed, _ := rig.attempt(t, rig.comment.ID); claimed == nil {
				t.Fatal("the owed attempt is unclaimed after its claim")
			}
		},
	},
	{
		name: "releaseMentionClaims", claimed: true,
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			err := served.releaseMentionClaims(ctx, []mentionClaim{rig.mentionClaim()})
			if err != nil {
				t.Errorf("give the claims back: %v", err)
			}
			return err == nil
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if claimed, _ := rig.attempt(t, rig.comment.ID); claimed != nil {
				t.Fatalf("the attempt is claimed at %v after its claim was given back, want unclaimed", claimed)
			}
		},
	},
	{
		name: "refreshMentionClaims", claimed: true,
		write: func(t *testing.T, ctx context.Context, served *server, rig commentAttemptRig) bool {
			refreshed, err := served.refreshMentionClaims(ctx, []mentionClaim{rig.mentionClaim()})
			if err != nil {
				t.Errorf("refresh the claims: %v", err)
			}
			return len(refreshed) == 1
		},
		wrote: func(t *testing.T, rig commentAttemptRig) {
			if claimed, _ := rig.attempt(t, rig.comment.ID); claimed == nil || !claimed.After(*rig.claimed) {
				t.Fatalf("the attempt is claimed at %v after the refresh, want after %v", claimed, *rig.claimed)
			}
		},
	},
}

// TestCommentAttemptWritersWaitForTheirListsOwnerOutsideTheirTransactions holds, past
// storetest.HeldWaitSpan, what another writer of a comment's list holds through its commit
// (heldCommentList), while a writer of the comment's delivery attempt runs on a backend of its
// own (commentAttemptWriters). Each raises the list's watermark at its commit
// (comment_side_table_watermark), so each waits for the list's owner on the hold's statement with
// no transaction of its own older than storetest.HeldWaitTransactionBound, and once the lock is
// given back writes the attempt in another virtualtransaction than its waits. A refresh that names
// attempts of two issues' lists holds both owners, waiting on the held one's key.
func TestCommentAttemptWritersWaitForTheirListsOwnerOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a
	// hold longer than 5 s.
	for _, row := range commentAttemptWriters {
		t.Run(row.name, func(t *testing.T) {
			rig := newCommentAttemptRig(t, "LOCK", row.claimed)
			call, pid := oneConnectionServer(t, rig.deps)
			wrote, samples := storetest.HoldPastTries(t, rig.database, pid, heldCommentList(rig.issue, store.OwnerHoldStatement).Writing("comment_deliveries"),
				func() bool { return row.write(t, context.Background(), call, rig) })
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if !wrote {
				t.Fatal("the writer answered that it wrote nothing once the lock was given back")
			}
			row.wrote(t, rig)
		})
	}

	t.Run("refreshMentionClaims of two lists", func(t *testing.T) {
		rig := newCommentAttemptRig(t, "LOCK", true)
		other := decodeBody[model.Issue](t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "LOCK", "title": "A second list"}, "alice"))
		second := createThreadComment(t, rig.handler, other.Key, map[string]any{"body": "A second comment a send waits on."}, "alice")
		secondClaim := mentionClaim{key: mentionKey{comment: second.ID, target: "session:s1", attempt: 1},
			claimedAt: *rig.seedAttempt(t, second.ID, true)}
		call, pid := oneConnectionServer(t, rig.deps)
		refreshed, samples := storetest.HoldPastTries(t, rig.database, pid, heldCommentList(rig.issue, store.OwnerHashHoldStatement).Writing("comment_deliveries"),
			func() []mentionClaim {
				refreshed, err := call.refreshMentionClaims(context.Background(), []mentionClaim{rig.mentionClaim(), secondClaim})
				if err != nil {
					t.Errorf("refresh the claims: %v", err)
				}
				return refreshed
			})
		samples.RequireOutside(t, store.OwnerHashHoldStatement)
		if len(refreshed) != 2 {
			t.Fatalf("the refresh wrote %d claims once the lock was given back, want both", len(refreshed))
		}
		for comment, was := range map[string]time.Time{rig.comment.ID: *rig.claimed, second.ID: secondClaim.claimedAt} {
			if claimed, _ := rig.attempt(t, comment); claimed == nil || !claimed.After(was) {
				t.Fatalf("the attempt of comment %s is claimed at %v after the refresh, want after %v", comment, claimed, was)
			}
		}
	})
}

// A mention sender that writes a comment's attempt holding no owner lock holds the attempt row from
// its update to its commit, and its list's watermark row at its commit. Here a transaction holds
// one of those rows past storetest.HeldWaitSpan with no owner lock, while each writer of
// commentAttemptWriters runs on a backend of its own: each waits for the row on its wait statement
// (commentAttemptWait, commentWatermarkWait) with no transaction of its own older than
// storetest.HeldWaitTransactionBound, and once the row is let go writes the attempt, holding the
// list's owner, in another virtualtransaction than its waits.
func TestCommentAttemptWritersWaitForAnOwnerlessSendersRowsOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	for _, held := range []struct {
		name, statement string
		take            func(rig commentAttemptRig) func(context.Context, pgx.Tx) error
	}{
		{"attempt row", commentAttemptWait, func(rig commentAttemptRig) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1 for no key update`,
					rig.comment.ID)
				return err
			}
		}},
		{"watermark row", commentWatermarkWait, func(rig commentAttemptRig) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = $1 for update`, rig.issue)
				return err
			}
		}},
	} {
		for _, row := range commentAttemptWriters {
			t.Run(held.name+"/"+row.name, func(t *testing.T) {
				rig := newCommentAttemptRig(t, "ROWS", row.claimed)
				call, pid := oneConnectionServer(t, rig.deps)
				lock := storetest.HeldWaitLock{Take: held.take(rig), Statement: held.statement}.
					Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue))).Writing("comment_deliveries")
				wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return row.write(t, context.Background(), call, rig) })
				samples.RequireOutside(t, held.statement)
				if !wrote {
					t.Fatal("the writer answered that it wrote nothing once the row was let go")
				}
				row.wrote(t, rig)
			})
		}
	}
}

// The mention sender's refresh and its release at shutdown run on contexts of the sender's own
// lifetime, which no request marks. Beside a build before owner locks, which serialises an owner's
// writers on the owner's row, a held transaction's owner call tries that row and answers a busy
// only on a context the pool tracks (store.BusyOf); so each marks its own (store.
// WithTransactionTracking). Here the issue's row is held as that build's writer holds it, past
// storetest.HeldWaitSpan, and each, called on a bare context as the sender calls it, waits for the
// row on the outside row wait's statement (store.WaitForOwnerRows) with no transaction of its own
// older than storetest.HeldWaitTransactionBound, and once the row is let go writes its claims under
// the owner's lock in another virtualtransaction than its waits.
func TestTheMentionSendersRefreshAndReleaseWaitForAnEarlierBuildsOwnerRowOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	for _, row := range commentAttemptWriters {
		if row.name != "refreshMentionClaims" && row.name != "releaseMentionClaims" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			rig := newCommentAttemptRigOn(t, earlierBuildStore(t), "LEGACY", row.claimed)
			call, pid := oneConnectionServer(t, rig.deps)
			lock := heldEarlierBuildRow(t, rig.database, store.IssueOwner(rig.issue)).Writing("comment_deliveries")
			wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return row.write(t, context.Background(), call, rig) })
			samples.RequireOutside(t, lock.Statement)
			if !wrote {
				t.Fatal("the writer answered that it wrote nothing once the row was let go")
			}
			row.wrote(t, rig)
		})
	}
}

// dropWatermark leaves the rig's list with no watermark row, as a list stands that no write has
// raised since migration 20261106020619 made the table and filled no row. The guard refuses every
// delete, so the delete runs with it off, in a transaction that turns it back on for every session.
func (r commentAttemptRig) dropWatermark(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table comment_watermarks disable trigger comment_watermarks_guard`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from comment_watermarks where issue_key = $1`, r.issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table comment_watermarks enable always trigger comment_watermarks_guard`)
		return err
	}); err != nil {
		t.Fatalf("drop the watermark row of %s: %v", r.issue, err)
	}
}

// A list that no write has raised has no watermark row, and the first write of it inserts one at
// its commit. A mention sender that holds no owner lock can hold that insert uncommitted, and every
// other insert of the row waits for it. Here a transaction holds such an insert past
// storetest.HeldWaitSpan while each writer of commentAttemptWriters runs on a backend of its own:
// each waits for it where it makes the row before its transaction (commentWatermarkMade), with no
// transaction of its own older than storetest.HeldWaitTransactionBound, and once the insert is let
// go writes the attempt, holding the list's owner, in another virtualtransaction than its waits.
func TestCommentAttemptWritersWaitForAnOwnerlessSendersInsertOfTheirListsWatermarkOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	for _, row := range commentAttemptWriters {
		t.Run(row.name, func(t *testing.T) {
			rig := newCommentAttemptRig(t, "MADE", row.claimed)
			rig.dropWatermark(t)
			call, pid := oneConnectionServer(t, rig.deps)
			lock := storetest.HeldWaitLock{
				Take: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `insert into comment_watermarks (issue_key, seq) values ($1, 1)`, rig.issue)
					return err
				},
				Statement: commentWatermarkMade,
			}.Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue))).Writing("comment_deliveries")
			wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return row.write(t, context.Background(), call, rig) })
			samples.RequireOutside(t, commentWatermarkMade)
			if !wrote {
				t.Fatal("the writer answered that it wrote nothing once the insert was let go")
			}
			row.wrote(t, rig)
		})
	}
}

// A mention sender that holds no owner lock writes the claims of several attempts in one bulk
// update, which locks their rows in whatever order its plan reads them. Here a transaction locks the
// later of two attempt rows of one list and then, once a refresh of both claims waits for it, the
// earlier one: the reverse of the order the attempts sort in. While the refresh waits, its backend
// holds no lock on the earlier row: no transaction id of its own in pg_locks, which locking any row
// gives a backend, and no tuple lock on that row. So the holder takes the earlier row at once, and
// once the holder ends the refresh writes both claims. The holder's second lock waits less than
// deadlock_timeout, so a refresh that kept the earlier row would fail it with a lock timeout before
// Postgres could break the deadlock by ending either side.
func TestARefreshThatWaitsForOneAttemptRowHoldsNoOther(t *testing.T) {
	t.Parallel()
	rig := newCommentAttemptRig(t, "ORDER", true)
	second := createThreadComment(t, rig.handler, rig.issue, map[string]any{"body": "A second comment a send waits on."}, "alice")
	claims := []mentionClaim{rig.mentionClaim(),
		{key: mentionKey{comment: second.ID, target: "session:s1", attempt: 1}, claimedAt: *rig.seedAttempt(t, second.ID, true)}}
	earlier, later := rig.comment.ID, second.ID
	if later < earlier {
		earlier, later = later, earlier
	}
	call, pid := oneConnectionServer(t, rig.deps)
	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	lockAttempt := func(comment string) error {
		_, err := holder.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1 for no key update`, comment)
		return err
	}
	if err := lockAttempt(later); err != nil {
		t.Fatalf("lock the later attempt row: %v", err)
	}
	type refresh struct {
		claims []mentionClaim
		err    error
	}
	answered := make(chan refresh, 1)
	go func() {
		refreshed, err := call.refreshMentionClaims(ctx, claims)
		answered <- refresh{refreshed, err}
	}()
	if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredEarly {
		t.Fatalf("the refresh answered %d claims (%v) before it waited for the held row", len(early.claims), early.err)
	}
	var holderXID string
	if err := holder.QueryRow(ctx, `select (txid_current() % 4294967296)::text`).Scan(&holderXID); err != nil {
		t.Fatalf("read the holder's transaction id: %v", err)
	}
	var page, tuple int
	if err := holder.QueryRow(ctx, `
		select (ctid::text::point)[0]::int, (ctid::text::point)[1]::int from comment_deliveries
		where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, earlier).Scan(&page, &tuple); err != nil {
		t.Fatalf("find the earlier attempt row: %v", err)
	}
	// Both facts come from one read of pg_locks, one view of the lock table: that the backend waits
	// for the holder's transaction, which holds the later row, and which locks it holds then. A
	// waiter whose try ends at its bound and begins again is seen only within a try.
	type locksSeen struct {
		Waiting bool
		Holds   []string
	}
	seen := testwait.Until(t, fmt.Sprintf("one read of pg_locks to find backend %d waiting for the held row", pid), func() (locksSeen, bool) {
		var seen locksSeen
		if err := rig.database.Pool.QueryRow(ctx, `
			select coalesce(bool_or(not granted and locktype = 'transactionid' and transactionid::text = $4), false),
			       coalesce(array_agg(locktype || ' ' || mode) filter (where granted and (locktype = 'transactionid'
			           or (locktype = 'tuple' and relation = 'comment_deliveries'::regclass and page = $2 and tuple = $3))), '{}')
			from pg_locks where pid = $1
		`, pid, page, tuple, holderXID).Scan(&seen.Waiting, &seen.Holds); err != nil {
			t.Fatalf("read the waiting refresh's locks: %v", err)
		}
		return seen, seen.Waiting
	})
	if len(seen.Holds) > 0 {
		t.Fatalf("backend %d holds %v while it waits for the later row: it keeps the earlier one", pid, seen.Holds)
	}
	if _, err := holder.Exec(ctx, `select set_config('lock_timeout', '500ms', true)`); err != nil {
		t.Fatalf("bound the holder's second lock: %v", err)
	}
	if err := lockAttempt(earlier); err != nil {
		t.Fatalf("lock the earlier attempt row behind the waiting refresh: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the rows go: %v", err)
	}
	done := testwait.Receive(t, "the refresh to answer once the rows are let go", answered)
	if done.err != nil || len(done.claims) != 2 {
		t.Fatalf("the refresh wrote %d claims (%v) once the rows were let go, want both", len(done.claims), done.err)
	}
}

// commentAttemptWriterNames is the prefix of the application_name each writer of
// commentAttemptWriters shows under the test hooks.
var commentAttemptWriterNames = map[string]string{
	"recordCommentDeliveryResolution": CommentResolutionApplicationName,
	"holdCommentDeliveryClaim":        CommentClaimHoldApplicationName,
	"awaitMentionRoleHolder":          CommentRoleWaitApplicationName,
	"claimQueuedMention":              CommentClaimQueuedApplicationName,
	"releaseMentionClaims":            CommentClaimReleaseApplicationName,
	"refreshMentionClaims":            CommentClaimRefreshApplicationName,
}

// namedBoot is the boot id the naming tests give their servers (Deps.TestBootID).
const namedBoot = "boot-7a"

// invocationName matches the name one invocation of the writer prefix shows on a server whose boot
// id is boot: <prefix>:<boot>:<seq>.
func invocationName(prefix, boot string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `:` + regexp.QuoteMeta(boot) + `:[1-9][0-9]*$`)
}

// Under the test hooks each writer of commentAttemptWriters shows its invocation's name in
// pg_stat_activity on each wait of its hold and on its transaction - the writer's prefix, the
// server's boot id and the invocation's seq, one full name for both - so a reader tells its wait
// from another caller's of the same owner hold on a pooled connection; without the hooks neither
// shows anything but the connection's own name, which is back once the write ends. Here a
// transaction with no owner lock holds, in turn, each thing the hold waits for: the list's owner
// lock (the owner hold), its watermark row (a row wait, commentWatermarkWait) and, where the list
// has no such row, an uncommitted insert of it (commentWatermarkMade). The writer's backend is read
// while it queues behind the holder, and again inside its transaction, just before its COMMIT
// (store.WithBeforeCommit).
func TestCommentAttemptWritersNameTheirWaitsAndTransactionsOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	const ownName = "comment-attempt-connection"
	for _, held := range []struct {
		name string
		drop bool
		take func(ctx context.Context, tx pgx.Tx, issue string) error
	}{
		{"owner", false, func(ctx context.Context, tx pgx.Tx, issue string) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		}},
		{"watermark row", false, func(ctx context.Context, tx pgx.Tx, issue string) error {
			var one int
			return tx.QueryRow(ctx, `select 1 from comment_watermarks where issue_key = $1 for update`, issue).Scan(&one)
		}},
		{"watermark insert", true, func(ctx context.Context, tx pgx.Tx, issue string) error {
			_, err := tx.Exec(ctx, `insert into comment_watermarks (issue_key, seq) values ($1, 1)`, issue)
			return err
		}},
	} {
		for _, row := range commentAttemptWriters {
			for _, hooks := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/hooks=%t", held.name, row.name, hooks), func(t *testing.T) {
					t.Parallel()
					rig := newCommentAttemptRig(t, "NAMED", row.claimed)
					if held.drop {
						rig.dropWatermark(t)
					}
					deps := rig.deps
					deps.TestHooksEnabled, deps.TestBootID = hooks, namedBoot
					call, pid := oneConnectionServer(t, deps)
					ctx := context.Background()
					if _, err := call.deps.Store.Pool.Exec(ctx, `select set_config('application_name', $1, false)`, ownName); err != nil {
						t.Fatalf("set the connection's own application_name: %v", err)
					}
					named := regexp.MustCompile(`^` + regexp.QuoteMeta(ownName) + `$`)
					if hooks {
						named = invocationName(commentAttemptWriterNames[row.name], namedBoot)
					}
					nameOf := func() (name string, queued bool) {
						if err := rig.database.Pool.QueryRow(ctx, `
							select application_name, cardinality(pg_blocking_pids(pid)) > 0 from pg_stat_activity where pid = $1
						`, pid).Scan(&name, &queued); err != nil {
							t.Errorf("read backend %d's application_name: %v", pid, err)
						}
						return name, queued
					}

					holder, err := rig.database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the holder: %v", err)
					}
					defer holder.Rollback(ctx)
					if err := held.take(ctx, holder, rig.issue); err != nil {
						t.Fatalf("hold the list's %s: %v", held.name, err)
					}
					// The commit step reads on the test's own context: the refresh and the release
					// mark theirs tracked, and a tracked context refuses a second pool connection.
					var committing []string
					writeCtx := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
						name, _ := nameOf()
						committing = append(committing, name)
						return nil
					})
					answered := make(chan bool, 1)
					go func() { answered <- row.write(t, writeCtx, call, rig) }()
					if wrote, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
						t.Fatalf("the writer answered (wrote %t) before it queued behind the held %s", wrote, held.name)
					}
					waiting := testwait.Until(t, fmt.Sprintf("backend %d's name while it queues behind the held %s", pid, held.name), nameOf)
					if err := holder.Rollback(ctx); err != nil {
						t.Fatalf("let the %s go: %v", held.name, err)
					}
					if !testwait.Receive(t, "the write once the holder ends", answered) {
						t.Fatal("the writer answered that it wrote nothing once the holder ended")
					}
					if !named.MatchString(waiting) {
						t.Errorf("with TestHooksEnabled=%t, backend %d waits for the held %s as %q, want %s", hooks, pid, held.name, waiting, named)
					}
					if len(committing) == 0 {
						t.Fatal("the write committed no transaction under its context's commit step")
					}
					for _, name := range committing {
						if name != waiting {
							t.Errorf("with TestHooksEnabled=%t, backend %d's transaction commits as %q, want the name it waited as, %q", hooks, pid, name, waiting)
						}
					}
					var afterPID uint32
					var after string
					if err := call.deps.Store.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('application_name')`).Scan(&afterPID, &after); err != nil {
						t.Fatalf("read the connection after the write: %v", err)
					}
					if afterPID != pid || after != ownName {
						t.Fatalf("after the write, backend %d's connection is named %q, want backend %d named %q", afterPID, after, pid, ownName)
					}
				})
			}
		}
	}
}

// Each invocation of a writer takes a seq of its own, so two invocations of one writer on one
// pooled connection show two names: here two refreshes of one claim run one after the other on a
// server of one connection, and each one's transaction, read just before its COMMIT, shows the
// writer's prefix and the server's boot id with a seq the other's does not share.
func TestTwoInvocationsOfOneWriterOnOneConnectionShowTwoNames(t *testing.T) {
	t.Parallel()
	rig := newCommentAttemptRig(t, "TWICE", true)
	deps := rig.deps
	deps.TestHooksEnabled, deps.TestBootID = true, namedBoot
	call, pid := oneConnectionServer(t, deps)
	ctx := context.Background()
	var names []string
	writeCtx := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
		var name string
		if err := rig.database.Pool.QueryRow(ctx, `select application_name from pg_stat_activity where pid = $1`, pid).Scan(&name); err != nil {
			t.Errorf("read backend %d's application_name: %v", pid, err)
		}
		names = append(names, name)
		return nil
	})
	for range 2 {
		if _, err := call.refreshMentionClaims(writeCtx, []mentionClaim{rig.mentionClaim()}); err != nil {
			t.Fatalf("refresh the claim: %v", err)
		}
	}
	named := invocationName(CommentClaimRefreshApplicationName, namedBoot)
	if len(names) != 2 || !named.MatchString(names[0]) || !named.MatchString(names[1]) || names[0] == names[1] {
		t.Fatalf("two refreshes on backend %d committed as %q, want two names matching %s with different seqs", pid, names, named)
	}
}

// Every test-hook writer's name, with the longest boot id and the largest seq, keeps within the 63
// bytes of an application_name Postgres keeps.
func TestEveryTestHookNameFitsAnApplicationName(t *testing.T) {
	t.Parallel()
	prefixes := []string{IssuePatchApplicationName, docs.SettlementApplicationName}
	for _, prefix := range commentAttemptWriterNames {
		prefixes = append(prefixes, prefix)
	}
	for _, prefix := range prefixes {
		longest := prefix + ":" + strings.Repeat("b", store.TestHookBootMax) + ":18446744073709551615"
		if len(prefix) > store.TestHookPrefixMax || len(longest) > 63 {
			t.Errorf("the writer %s names an invocation in up to %d bytes, want at most 63", prefix, len(longest))
		}
	}
}
