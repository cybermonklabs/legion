package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/releaseonepin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// statementLog records every statement run on the pool it traces (testServerOptions.tracer), with
// the arguments it was given.
type statementLog struct {
	mutex sync.Mutex
	ran   []sentStatement
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.ran = append(l.ran, sentStatement{sql: data.SQL, args: slices.Clone(data.Args)})
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// reset drops what the log holds, so the statements after it are one pass's own.
func (l *statementLog) reset() {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.ran = nil
}

// statements is every statement the log has recorded, in the order they started.
func (l *statementLog) statements() []sentStatement {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	return slices.Clone(l.ran)
}

// guardSkipSite is one site at which the guard's merge makes the base's senders leave a
// release-1 row alone, as the base at the pinned commit (releaseonepin.BaseSendersCommit) has it:
// its name, the table its row is read from, and the base's predicate there, copied from that
// commit, over the row named d, true where the base sender takes the row. messageSender marks the
// base's message senders, which take a carried post's pending attempt on the message side, once.
type guardSkipSite struct {
	name          string
	table         string
	predicate     string
	messageSender bool
}

// guardSkipSiteNames is every skip site of the guard, as the guard names them: the sweep's settle
// passes, the adoption, settleAbandoned, the relay's due read and its lane rules, the claim
// renewal, the pass timer, the publisher's event-intent destinations, the comment Retry's read of
// pending attempts, the kept-role expiry pass, and the message adoption's and message relay's skip
// of an attempt a comment-kind intent names.
var guardSkipSiteNames = []string{
	"settleUndeliverable", "settleSupersededMentions", "readOwedAttempts", "nextAdoptableAttemptSQL",
	"settleAbandoned", "loadDuePassIntents", "newerPendingIntentSQL", "earlierUnreadIntentSQL",
	"renewPendingIntentClaims", "nextIntentPass", "loadEventIntents", "selectEventDestinations",
	"claimCommentDeliveryAttempt", "keptCommentAttempts",
	"the message adoption", "the message relay",
}

// guardSkipSites holds each of guardSkipSiteNames with the base's predicate at the pin. It is empty
// while the pinned base carries no guard: its predicates are copied here when the guard's merge
// moves the pin.
var guardSkipSites []guardSkipSite

// requireTheGuardOnThePin fails t unless guardSkipSites holds every site the guard names.
func requireTheGuardOnThePin(t *testing.T) {
	t.Helper()
	var missing []string
	for _, name := range guardSkipSiteNames {
		if !slices.ContainsFunc(guardSkipSites, func(site guardSkipSite) bool { return site.name == name }) {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("the base at %s carries no guard: guardSkipSites holds no copy of the guard's skip at %v, "+
			"so nothing shows the base leaving release 1's rows alone", releaseonepin.BaseSendersCommit, missing)
	}
}

// releaseOneRows is one of each kind of release-1 row a base sender meets: a direct post's attempt
// and intent, a broadcast copy's, a carried post's pending attempt with no intent, and the comment
// side of an attempt a base message Retry opened on a moved post, which a message-kind intent
// names.
type releaseOneRows struct {
	direct, broadcastCopy, carried, retriedMoved string
}

func seedReleaseOneRows(t *testing.T, rig *directPostRig) releaseOneRows {
	t.Helper()
	rows := releaseOneRows{direct: rig.post(t, "v1", directSession, directText("A release-1 direct post"))}
	created := decodeBody[broadcastResponse](t, postBroadcast(t, rig.handler, map[string]any{
		"body": directText("A broadcast"), "delivery": "steer", "session_ids": []string{directSession},
	}, "alice"))
	rows.broadcastCopy = awaitBroadcastDeliveries(t, rig.handler, created.ID).Recipients[0].Message.ID
	rows.carried = rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, "", "pending", directText("A carried post"))
	rows.retriedMoved = rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, "pending", directText("A moved post a base Retry reopened"))
	seedExec(t, rig.database, "the base Retry's message-kind intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		values ('message', $1, $2, 1, null, $3, 0, $4, 'direct', 'steer', false, $1::text || ':steer', now())`,
		rows.retriedMoved, "session:"+directSession, "agent:"+directSession, directSession)
	return rows
}

// TestABaseSenderTakesNoReleaseOneAttempt: each base sender's predicate, as the base at the pin
// has it once the guard is merged, selects none of release 1's rows - a direct post's attempt and
// intent, a broadcast copy's, a carried pending attempt, the comment side of an attempt a base
// message Retry opened - but the base's message senders, which take a carried post's pending
// attempt on the message side once, so a base process beside release 1 neither fails nor doubles
// a post. It fails while the pinned base carries no guard (guardSkipSites empty).
func TestABaseSenderTakesNoReleaseOneAttempt(t *testing.T) {
	t.Parallel()
	requireTheGuardOnThePin(t)
	rig := newDirectPostRig(t)
	rows := seedReleaseOneRows(t, rig)
	ids := []string{rows.direct, rows.broadcastCopy, rows.carried, rows.retriedMoved}
	for _, site := range guardSkipSites {
		t.Run(site.name, func(t *testing.T) {
			column := map[string]string{"comment_deliveries": "comment_id", "message_deliveries": "message_id", "delivery_intents": "post_id"}[site.table]
			var taken []string
			query := `select ` + column + `::text from ` + site.table + ` d where ` + column + ` = any($1::uuid[]) and (` + site.predicate + `)`
			collected, err := rig.database.Pool.Query(context.Background(), query, ids)
			if err == nil {
				taken, err = pgx.CollectRows(collected, pgx.RowTo[string])
			}
			if err != nil {
				t.Fatalf("run the base's predicate at %s: %v", site.name, err)
			}
			want := []string{}
			if site.messageSender {
				want = []string{rows.carried}
			}
			if !slices.Equal(taken, want) {
				t.Errorf("the base's %s takes %v of release 1's rows, want %v", site.name, taken, want)
			}
		})
	}
}

// messageTables names a statement that reads or writes a message table.
var messageTables = regexp.MustCompile(`\b(messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys)\b`)

// heldMovedAttempt writes a carried post to S whose pending attempt 1 a base message Retry's
// message-kind intent names, that intent waiting out an hour's back-off, so no relay sends the
// attempt before a Retry meets it. It answers the post's id.
func heldMovedAttempt(t *testing.T, rig *directPostRig) string {
	t.Helper()
	post := rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, "pending", directText("A moved post a base Retry reopened"))
	seedExec(t, rig.database, "the base Retry's message-kind intent, backed off", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, next_attempt_at)
		values ('message', $1, $2, 1, null, $3, 0, $4, 'direct', 'steer', false, $1::text || ':steer', now(), now() + interval '1 hour')`,
		post, "session:"+directSession, "agent:"+directSession, directSession)
	return post
}

// baseRecordedKeptAttempt writes a carried post to directRole whose attempt 1 is queued under the
// copy the listener kept for the role, and the record of that copy's end a base process's expiry
// pass writes for a post it tells apart, settling nothing. It answers the post's id.
func baseRecordedKeptAttempt(t *testing.T, rig *directPostRig) string {
	t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		directText("A post to the role a release-1 Retry sent"), "role:"+directRole).Scan(&post); err != nil {
		t.Fatalf("write a carried post to role %s: %v", directRole, err)
	}
	seedAttempts(t, rig.database, "the attempt the listener kept for the role", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
		values ($1, 1, 'steer', '', 'queued', 'the-kept-copy')`, post)
	seedExec(t, rig.database, "the base's record of the copy's end", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('the-kept-copy', $1, 'comment', $2)`,
		directRole, post)
	return post
}

// TestReleaseOneTakesWhatEachGuardSkipLeaves: at each comment-side site the guard's copy skips,
// release 1's own sender takes the row the guard's copy leaves: the direct post's row or intent,
// which release 1's sender sends; at the comment Retry's read of pending attempts, the attempt a
// base message Retry's intent names, which release 1's Retry takes once no base process is live;
// and at the kept-role expiry pass, the attempt still queued under the end of a kept copy a base
// process recorded, which release 1's settle of such an end reads (store.KeptAttemptQueuedSQL). And
// release 1's whole outbox tick and sweep send no statement that names a message table. It fails
// while the pinned base carries no guard (guardSkipSites empty), with
// TestABaseSenderTakesNoReleaseOneAttempt.
func TestReleaseOneTakesWhatEachGuardSkipLeaves(t *testing.T) {
	t.Parallel()
	requireTheGuardOnThePin(t)
	log := &statementLog{}
	rig := newDirectPostRigOn(t, testServerOptions{tracer: log})
	rows := seedReleaseOneRows(t, rig)
	for _, site := range guardSkipSites {
		if site.messageSender || site.table != "comment_deliveries" {
			continue
		}
		t.Run(site.name, func(t *testing.T) {
			left, takes := rows.direct, func(t *testing.T) {
				intents := awaitIntentsSettled(t, rig.database, rows.direct)
				if len(intents) != 1 || intents[0].State != model.IntentSent {
					t.Errorf("release 1's sender left the direct post's intent %+v at %s, which the guard's copy skips", intents, site.name)
				}
			}
			switch site.name {
			case "claimCommentDeliveryAttempt":
				left = heldMovedAttempt(t, rig)
				takes = func(t *testing.T) {
					if response := rig.retry(t, left, "steer", "alice"); response.Code != http.StatusCreated {
						t.Fatalf("release 1's Retry: status=%d body=%s", response.Code, response.Body.String())
					}
					var kinds []string
					for _, intent := range intentsOf(t, rig.database, left) {
						kinds = append(kinds, intent.PostKind)
					}
					slices.Sort(kinds)
					if want := []string{model.IntentPostComment, model.IntentPostMessage}; !slices.Equal(kinds, want) {
						t.Errorf("release 1's Retry left the attempt with intents %v, want %v: with no base process live it takes the attempt", kinds, want)
					}
					var attempts int
					if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from comment_deliveries where comment_id = $1`, left).Scan(&attempts); err != nil {
						t.Fatalf("count the attempts: %v", err)
					}
					if attempts != 1 {
						t.Errorf("release 1's Retry left %d attempts, want the one it took", attempts)
					}
				}
			case "keptCommentAttempts":
				left = baseRecordedKeptAttempt(t, rig)
				takes = func(t *testing.T) {
					var read bool
					if err := rig.database.Pool.QueryRow(context.Background(), `
						select exists (select 1 from kept_delivery_expiries k join comment_deliveries d on `+store.KeptAttemptQueuedSQL+`
						               where k.post_kind = 'comment' and k.post_id = $1)`, left).Scan(&read); err != nil {
						t.Fatalf("read the kept ends release 1 settles: %v", err)
					}
					if !read {
						t.Errorf("release 1's settle of a kept copy's end reads no queued attempt of %s, which the guard's copy leaves", left)
					}
				}
			}
			var skipped bool
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select not exists (select 1 from comment_deliveries d where d.comment_id = $1 and (`+site.predicate+`))`,
				left).Scan(&skipped); err != nil {
				t.Fatalf("run the guard's copy at %s: %v", site.name, err)
			}
			if !skipped {
				t.Errorf("the guard's copy at %s takes release 1's row of %s, want it left to release 1", site.name, left)
			}
			takes(t)
		})
	}
	t.Run("release 1's outbox tick and sweep", func(t *testing.T) {
		log.reset()
		if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		awaitIntentsSettled(t, rig.database, rows.carried)
		for _, statement := range log.statements() {
			if messageTables.MatchString(statement.sql) {
				t.Errorf("release 1 sent a statement naming a message table: %s", strings.Join(strings.Fields(statement.sql), " "))
			}
		}
	})
}
