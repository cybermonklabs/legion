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

// releaseOneRows is one of each kind of post a base sender meets beside release 1: a direct post and
// a broadcast copy that release 1 wrote; and three messages of the base, each with its comment and a
// waiting attempt, which no intent names (carried), the message intent of a base Retry names
// (retried), or an intent of each build names (both).
type releaseOneRows struct {
	direct, broadcastCopy, carried, retried, both string
}

// seedMovedIntent writes the intent of kind that names attempt 1 of the carried post, due after wait.
func seedMovedIntent(t *testing.T, rig *directPostRig, post, kind, wait string) {
	t.Helper()
	seedExec(t, rig.database, "the "+kind+" intent of "+post, `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, next_attempt_at)
		values ($1, $2::uuid, $3, 1, null, $4, 0, $5, 'direct', 'steer', false, $2::uuid::text || ':steer', null, now() + $6::interval)`,
		kind, post, "session:"+directSession, "agent:"+directSession, directSession, wait)
}

func seedReleaseOneRows(t *testing.T, rig *directPostRig) releaseOneRows {
	t.Helper()
	rows := releaseOneRows{direct: rig.post(t, "v1", directSession, directText("A release-1 direct post"))}
	created := decodeBody[broadcastResponse](t, postBroadcast(t, rig.handler, map[string]any{
		"body": directText("A broadcast"), "delivery": "steer", "session_ids": []string{directSession},
	}, "alice"))
	rows.broadcastCopy = awaitBroadcastDeliveries(t, rig.handler, created.ID).Recipients[0].Message.ID
	waiting := func(what string) string {
		return rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, "pending", directText(what))
	}
	rows.carried, rows.retried, rows.both = waiting("A carried post"), waiting("One a base Retry reopened"), waiting("One each build retried")
	seedMovedIntent(t, rig, rows.retried, model.IntentPostMessage, "0")
	seedMovedIntent(t, rig, rows.both, model.IntentPostMessage, "0")
	seedMovedIntent(t, rig, rows.both, model.IntentPostComment, "0")
	return rows
}

// TestABaseSenderTakesNoReleaseOneAttempt: at each place where the pinned base skips the later
// release's rows (releaseonepin.GuardSkips), its own predicate leaves every attempt on the comment
// side, and every attempt and intent that release 1 wrote or that an intent of each build names. What
// it still takes is its own: the message side of a carried post's waiting attempt, and the attempt
// and the intent of its own Retry.
func TestABaseSenderTakesNoReleaseOneAttempt(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	rows := seedReleaseOneRows(t, rig)
	posts := []string{rows.direct, rows.broadcastCopy, rows.carried, rows.retried, rows.both}
	owned := map[string][]string{
		"comment_deliveries": {},
		"message_deliveries": {rows.carried, rows.retried},
		"delivery_intents":   {rows.retried},
	}
	post := map[string]string{"comment_deliveries": "comment_id", "message_deliveries": "message_id", "delivery_intents": "post_id"}
	for _, skip := range releaseonepin.GuardSkips {
		t.Run(skip.Site, func(t *testing.T) {
			var taken []string
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(d.`+post[skip.Table]+`::text), '{}') from `+skip.Table+` d
				where d.`+post[skip.Table]+` = any($1::uuid[]) and not (`+skip.Skips+`)`, posts).Scan(&taken); err != nil {
				t.Fatalf("run the base's predicate at %s: %v", skip.Site, err)
			}
			want := slices.Clone(owned[skip.Table])
			slices.Sort(want)
			slices.Sort(taken)
			if !slices.Equal(taken, want) {
				t.Errorf("the base's %s takes %v, want its own rows alone, %v of %+v", skip.Site, taken, want, rows)
			}
		})
	}
}

// messageTables names a statement that reads or writes a message table.
var messageTables = regexp.MustCompile(`\b(messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys)\b`)

// baseRecordedKeptAttempt writes a carried post of rig's issue to directRole whose attempt 1 is queued under the
// copy the listener kept for the role, and the record of that copy's end a base process's expiry
// pass writes for a post it tells apart, settling nothing. It answers the post's id.
func baseRecordedKeptAttempt(t *testing.T, rig *directPostRig) string {
	t.Helper()
	var post string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, $3) returning id::text`,
		rig.issue, directText("A post to the role a release-1 Retry sent"), "role:"+directRole).Scan(&post); err != nil {
		t.Fatalf("write a carried post to role %s: %v", directRole, err)
	}
	seedExec(t, rig.database, "the attempt the listener kept for the role", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
		values ($1, 1, 'steer', '', 'queued', 'the-kept-copy')`, post)
	seedExec(t, rig.database, "the base's record of the copy's end", `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('the-kept-copy', $1, 'comment', $2)`,
		directRole, post)
	return post
}

// TestReleaseOneTakesWhatEachGuardSkipLeaves: release 1 sends each kind of row that the pinned base
// leaves to it: its own direct post and broadcast copy, and a carried post's attempt that an intent
// of each build names, whose two intents its one send settles. Its Retry of a post whose waiting
// attempt a base Retry's intent names opens an attempt beside that one. Its settle of a kept copy's
// end reads the attempt still queued under an end that a base process recorded. And its sweep and
// its relay send no statement that names a message table.
func TestReleaseOneTakesWhatEachGuardSkipLeaves(t *testing.T) {
	t.Parallel()
	log := &statementLog{}
	rig := newDirectPostRigOn(t, testServerOptions{tracer: log})
	rows := seedReleaseOneRows(t, rig)
	for _, left := range []struct {
		what, post string
		kinds      []string
	}{
		{"its own direct post", rows.direct, []string{model.IntentPostComment}},
		{"its own broadcast copy", rows.broadcastCopy, []string{model.IntentPostComment}},
		{"an attempt an intent of each build names", rows.both, []string{model.IntentPostComment, model.IntentPostMessage}},
	} {
		t.Run(left.what, func(t *testing.T) {
			var kinds []string
			for _, intent := range awaitIntentsSettled(t, rig.database, left.post) {
				kinds = append(kinds, intent.PostKind)
				if intent.State != model.IntentSent {
					t.Errorf("release 1's relay left the %s intent %q, want it sent", intent.PostKind, intent.State)
				}
			}
			slices.Sort(kinds)
			if !slices.Equal(kinds, left.kinds) {
				t.Errorf("the post holds intents of kinds %v, want %v", kinds, left.kinds)
			}
		})
	}
	t.Run("a Retry beside the attempt a base Retry waits with", func(t *testing.T) {
		post := rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, "pending", directText("A post a base Retry waits with"))
		seedMovedIntent(t, rig, post, model.IntentPostMessage, "1 hour")
		if response := rig.retry(t, post, "steer", "alice"); response.Code != http.StatusCreated {
			t.Fatalf("release 1's Retry: status=%d body=%s", response.Code, response.Body.String())
		}
		var opened []string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select array_agg(post_kind || ' ' || attempt order by attempt) from delivery_intents where post_id = $1::uuid`, post).Scan(&opened); err != nil {
			t.Fatalf("read the post's intents: %v", err)
		}
		if want := []string{"message 1", "comment 2"}; !slices.Equal(opened, want) {
			t.Errorf("release 1's Retry left the intents %v, want %v: the waiting attempt's and its own", opened, want)
		}
	})
	t.Run("the end of a kept copy", func(t *testing.T) {
		post := baseRecordedKeptAttempt(t, rig)
		var read bool
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from kept_delivery_expiries k join comment_deliveries d on `+store.KeptAttemptQueuedSQL+` where k.post_id = $1::uuid)`,
			post).Scan(&read); err != nil {
			t.Fatalf("read the kept ends release 1 settles: %v", err)
		}
		if !read {
			t.Errorf("release 1's settle of a kept copy's end reads no queued attempt of %s", post)
		}
	})
	t.Run("the sweep and the relay", func(t *testing.T) {
		log.reset()
		if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		rig.post(t, "v1", directSession, directText("A direct post the relay sends"))
		for _, statement := range log.statements() {
			if messageTables.MatchString(statement.sql) {
				t.Errorf("release 1 sent a statement naming a message table: %s", strings.Join(strings.Fields(statement.sql), " "))
			}
		}
	})
}
