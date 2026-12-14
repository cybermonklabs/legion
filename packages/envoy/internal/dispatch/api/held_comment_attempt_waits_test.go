package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// starts claimed, write, which runs the writer on served as its production caller does - on a
// context no request marks - and answers whether it wrote, and wrote, which reads the attempt's
// row after it.
type commentAttemptWriter struct {
	name    string
	claimed bool
	write   func(t *testing.T, served *server, rig commentAttemptRig) bool
	wrote   func(t *testing.T, rig commentAttemptRig)
}

// commentAttemptWriters are the six writers of a comment's attempt that hold its list's owner
// (writeHoldingCommentOwners): the sender's record of its resolution, its re-check of its claim
// and its release of a role mention's claim, a keyed repeat's claim, and the mention sender's
// release and refresh.
var commentAttemptWriters = []commentAttemptWriter{
	{
		name: "recordCommentDeliveryResolution", claimed: true,
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			s1 := "s1"
			_, _, held, err := served.recordCommentDeliveryResolution(context.Background(), rig.comment,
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
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			_, held, err := served.holdCommentDeliveryClaim(context.Background(), rig.comment, "session:s1", rig.claim())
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
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			_, released, err := served.awaitMentionRoleHolder(context.Background(), rig.comment,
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
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			_, mine, err := served.claimQueuedMention(context.Background(), rig.comment, rig.key())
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
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			err := served.releaseMentionClaims(context.Background(), []mentionClaim{rig.mentionClaim()})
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
		write: func(t *testing.T, served *server, rig commentAttemptRig) bool {
			refreshed, err := served.refreshMentionClaims(context.Background(), []mentionClaim{rig.mentionClaim()})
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
			wrote, samples := storetest.HoldPastTries(t, rig.database, pid, heldCommentList(rig.issue, store.OwnerHoldStatement),
				func() bool { return row.write(t, call, rig) })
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
		refreshed, samples := storetest.HoldPastTries(t, rig.database, pid, heldCommentList(rig.issue, store.OwnerHashHoldStatement),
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

// A mention sender that writes a comment's attempt holding no owner - the release a rolling deploy
// replaces has one - holds the attempt row from its update to its commit, and its list's watermark
// row at its commit. Here a transaction holds one of those rows past storetest.HeldWaitSpan with no
// owner lock, while each writer of commentAttemptWriters runs on a backend of its own: each waits
// for the row on its wait statement (commentAttemptRows, commentWatermarkRows) with no
// transaction of its own older than storetest.HeldWaitTransactionBound, and once the row is let go
// writes the attempt, holding the list's owner, in another virtualtransaction than its waits.
func TestCommentAttemptWritersWaitForAnOwnerlessSendersRowsOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	for _, held := range []struct {
		name, statement string
		take            func(rig commentAttemptRig) func(context.Context, pgx.Tx) error
	}{
		{"attempt row", commentAttemptRows, func(rig commentAttemptRig) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1 for no key update`,
					rig.comment.ID)
				return err
			}
		}},
		{"watermark row", commentWatermarkRows, func(rig commentAttemptRig) func(context.Context, pgx.Tx) error {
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
					Under(storetest.OwnerWitnessKey(t, rig.database, store.IssueOwner(rig.issue)))
				wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return row.write(t, call, rig) })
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
			lock := heldEarlierBuildRow(t, rig.database, store.IssueOwner(rig.issue))
			wrote, samples := storetest.HoldPastTries(t, rig.database, pid, lock, func() bool { return row.write(t, call, rig) })
			samples.RequireOutside(t, lock.Statement)
			if !wrote {
				t.Fatal("the writer answered that it wrote nothing once the row was let go")
			}
			row.wrote(t, rig)
		})
	}
}
