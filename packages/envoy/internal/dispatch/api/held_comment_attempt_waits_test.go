package api

import (
	"context"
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
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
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

func (r commentAttemptRig) attempt(t *testing.T, comment string) (claimed *time.Time, session *string) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(), `
		select claimed_at, session_id from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment).Scan(&claimed, &session); err != nil {
		t.Fatalf("read the attempt of comment %s: %v", comment, err)
	}
	return claimed, session
}

// commentAttemptWriterNames is the prefix of the application_name each comment attempt writer
// shows under the test hooks.
var commentAttemptWriterNames = map[string]string{
	"recordCommentDeliveryResolution": CommentResolutionApplicationName,
	"holdCommentDeliveryClaim":        CommentClaimHoldApplicationName,
	"awaitMentionRoleHolder":          CommentRoleWaitApplicationName,
	"claimQueuedMention":              CommentClaimQueuedApplicationName,
	"releaseMentionClaims":            CommentClaimReleaseApplicationName,
	"refreshMentionClaims":            CommentClaimRefreshApplicationName,
}

const namedBoot = "boot-7a"

func invocationName(prefix, boot string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `:` + regexp.QuoteMeta(boot) + `:[1-9][0-9]*$`)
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
