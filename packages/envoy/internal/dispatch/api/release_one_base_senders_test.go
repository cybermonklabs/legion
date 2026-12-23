package api

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/releaseonepin"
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
// renewal, the pass timer, the publisher's event-intent destinations, and the message adoption's
// and message relay's skip of an attempt a comment-kind intent names.
var guardSkipSiteNames = []string{
	"settleUndeliverable", "settleSupersededMentions", "readOwedAttempts", "nextAdoptableAttemptSQL",
	"settleAbandoned", "loadDuePassIntents", "newerPendingIntentSQL", "earlierUnreadIntentSQL",
	"renewPendingIntentClaims", "nextIntentPass", "loadEventIntents", "selectEventDestinations",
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

// TestReleaseOneTakesWhatEachGuardSkipLeaves: at each comment-side site the guard's copy skips,
// release 1's own sender takes the direct post's row or intent, and release 1's whole outbox tick
// and sweep send no statement that names a message table. It fails while the pinned base carries
// no guard (guardSkipSites empty), with TestABaseSenderTakesNoReleaseOneAttempt.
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
			var skipped bool
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select not exists (select 1 from comment_deliveries d where d.comment_id = $1 and (`+site.predicate+`))`,
				rows.direct).Scan(&skipped); err != nil {
				t.Fatalf("run the guard's copy at %s: %v", site.name, err)
			}
			if !skipped {
				t.Errorf("the guard's copy at %s takes the direct post's attempt, want it left to release 1", site.name)
			}
			intents := awaitIntentsSettled(t, rig.database, rows.direct)
			if len(intents) != 1 || intents[0].State != model.IntentSent {
				t.Errorf("release 1's sender left the direct post's intent %+v at %s, which the guard's copy skips", intents, site.name)
			}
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
