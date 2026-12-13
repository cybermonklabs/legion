package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// keptAttempt is attempt 1 of a post's delivery to a role as the sender of its send leaves it
// before its settle: pending, claimed, with no envelope and no session.
type keptAttempt struct {
	post listenerwire.DispatchPost
	// settle is the sender's settle transaction (completeCommentDelivery,
	// completeMessageDelivery), called with what its send reported, and answers the state it
	// settled the attempt in.
	settle func(outcome sendOutcome) (string, error)
	// read is the attempt as the settle left it - its state, its error and its envelope - and the
	// receipts it has, as commentDeliveryReceipts and messageDeliveryReceipts render them.
	read func() (state string, failure, envelope *string, receipts string)
}

// seedKeptAttempt writes a post of kind on issue, a person's comment that mentions target or a
// message to it, and its attempt 1 as a sender that claimed it just now leaves it.
func seedKeptAttempt(t *testing.T, s *server, database *store.Store, issue, kind, target string) keptAttempt {
	t.Helper()
	ctx := context.Background()
	actor := model.Actor{Kind: "user", ID: "alice"}
	var id string
	var claimed time.Time
	if kind == listenerwire.DispatchPostComment {
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'For the role.') returning id::text
		`, issue).Scan(&id); err != nil {
			t.Fatalf("create the comment: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, id, target); err != nil {
			t.Fatalf("mention %s in comment %s: %v", target, id, err)
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, $2, 1, 'steer', 'pending', now()) returning claimed_at
		`, id, target).Scan(&claimed); err != nil {
			t.Fatalf("claim attempt 1 of comment %s: %v", id, err)
		}
		comment, err := s.loadComment(ctx, database.Pool, id)
		if err != nil {
			t.Fatalf("load comment %s: %v", id, err)
		}
		return keptAttempt{
			post: listenerwire.DispatchPost{Kind: kind, ID: id},
			settle: func(outcome sendOutcome) (string, error) {
				settled, err := s.completeCommentDelivery(ctx, comment,
					model.CommentDelivery{CommentID: id, Target: target, Attempt: 1, Delivery: "steer"},
					actor, attemptClaim{attempt: 1, claimedAt: claimed}, outcome)
				return settled.State, err
			},
			read: func() (string, *string, *string, string) {
				var state string
				var failure, envelope *string
				if err := database.Pool.QueryRow(ctx, `
					select state, error, envelope_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
				`, id, target).Scan(&state, &failure, &envelope); err != nil {
					t.Fatalf("read comment %s's attempt: %v", id, err)
				}
				return state, failure, envelope, commentDeliveryReceipts(t, database, id, target, 1)
			},
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', 'For the role.', $2)
		returning id::text
	`, issue, target).Scan(&id); err != nil {
		t.Fatalf("create the message: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
		values ($1, 1, 'steer', '', 'pending', now(), '{"kind":"user","id":"alice"}') returning claimed_at
	`, id).Scan(&claimed); err != nil {
		t.Fatalf("claim attempt 1 of message %s: %v", id, err)
	}
	message, err := s.loadMessage(ctx, database.Pool, "", id)
	if err != nil {
		t.Fatalf("load message %s: %v", id, err)
	}
	return keptAttempt{
		post: listenerwire.DispatchPost{Kind: kind, ID: id},
		settle: func(outcome sendOutcome) (string, error) {
			settled, err := s.completeMessageDelivery(ctx, message, actor, pendingMessageDelivery{
				attemptClaim: attemptClaim{attempt: 1, claimedAt: claimed},
				resolved:     ResolvedMention{Target: target, Delivery: "steer"},
			}, outcome)
			return settled.State, err
		},
		read: func() (string, *string, *string, string) {
			var state string
			var failure, envelope *string
			if err := database.Pool.QueryRow(ctx, `
				select state, error, envelope_id from message_deliveries where message_id = $1 and attempt = 1
			`, id).Scan(&state, &failure, &envelope); err != nil {
				t.Fatalf("read message %s's attempt: %v", id, err)
			}
			return state, failure, envelope, messageDeliveryReceipts(t, database, id, 1)
		},
	}
}

// keptReceipts is the one receipt of an attempt of a post of kind that ended in state with failure,
// as commentDeliveryReceipts and messageDeliveryReceipts render it.
func keptReceipts(kind, state, failure string) string {
	if kind == listenerwire.DispatchPostComment {
		return state + "/" + failure + "//"
	}
	return state + "/" + failure
}

// TestAKeptDeliverysAttemptSettledAfterTheNoticeOfItsCopyWasReadEndsFailed covers a notice of a
// kept copy's end read before the API records the attempt queued: the send's report waits on a
// transaction of its own, so the attempt is still pending and the notice settles nothing.
// The outbox records the end of the copy under the post's
// owner lock, and the API's settle, which takes the same lock, reads it before it writes queued
// (settleDeliveryAttempt, keptDeliveryEnded) and settles the attempt failed instead, with the
// error that says why the copy ended - its forward may have reached the role's holder, or the
// cause the outbox recorded from the listener's notice, the end of the hour for a record with no
// cause - its envelope cleared and its receipt saying the same, so the attempt ends settled in
// either order, for a comment and for a message alike. A delivery mode drop that recorded no mode
// names the attempt's own (steer here). Each attempt failed so, whatever the cause - the end of
// the hour, an earlier listener's notice with no cause, a delivery mode drop with or without a
// mode, a key conflict, or a forward that may have reached the holder - keeps the copy's envelope
// in kept_expiry_envelope_id. A confirmed forward of that copy, stored later on the stream and
// read by the outbox, then settles it sent to the confirming session under the copy's envelope,
// with no error, no kept_expiry_envelope_id and a second receipt that says so. A notice that names
// another role's copy, or another copy, is no record of this attempt's, and the attempt is queued
// as ever, with no kept_expiry_envelope_id. With the check taken away, every row ends queued, and
// every row that expects the attempt failed fails.
func TestAKeptDeliverysAttemptSettledAfterTheNoticeOfItsCopyWasReadEndsFailed(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A delivery kept for a role", "before")
	s := directServer(deps)
	_, url := testnats.Start(t)
	copies, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	const (
		role     = "legion-kept-planner"
		another  = "legion-kept-other"
		envelope = "kept-copy-envelope"
	)
	hourEnded := "The listener deferred the message for one hour, and no live session was the holder of role:" + role + " in that time."
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, tc := range []struct {
			name string
			// recordRole and recordEnvelope name the end of a copy the outbox recorded before the
			// settle, none where recordRole is empty; end is what was recorded of it.
			recordRole, recordEnvelope string
			end                        store.KeptDeliveryEnd
			// want is the error the settle ends the attempt failed with, empty where the attempt
			// stays queued.
			want string
		}{
			{"the outbox has read no notice", "", "", store.KeptDeliveryEnd{}, ""},
			{"the outbox read the notice that the copy's hour ended", role, envelope,
				store.KeptDeliveryEnd{Cause: "expired"}, hourEnded},
			{"the outbox read a notice of an earlier listener, with no cause", role, envelope,
				store.KeptDeliveryEnd{}, hourEnded},
			{"the outbox read the notice that the holder does not advertise the mode", role, envelope,
				store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside"},
				"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode aside."},
			{"the outbox read a delivery mode notice that names no mode", role, envelope,
				store.KeptDeliveryEnd{Cause: "delivery_mode"},
				"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer."},
			{"the outbox read the notice of a key conflict", role, envelope,
				store.KeptDeliveryEnd{Cause: "key_conflict"},
				"The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."},
			{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope,
				store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired"},
				"The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause},
			{"the notice is another role's", another, envelope, store.KeptDeliveryEnd{ForwardUnconfirmed: true}, ""},
			{"the notice is another copy's", role, "another-envelope", store.KeptDeliveryEnd{ForwardUnconfirmed: true}, ""},
		} {
			t.Run(kind+", "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				attempt := seedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
				if tc.recordRole != "" {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the outbox's record: %v", err)
					}
					defer tx.Rollback(ctx)
					end := store.KeptDeliveryCopy{EnvelopeID: tc.recordEnvelope, Role: tc.recordRole, PostKind: kind, PostID: attempt.post.ID}
					if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, tc.end); err != nil {
						t.Fatalf("record the end of the copy: %v", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the outbox's record: %v", err)
					}
				}
				reported := envelope
				settledAs, err := attempt.settle(sendOutcome{envelopeID: &reported, queued: true})
				if err != nil {
					t.Fatalf("settle the attempt: %v", err)
				}
				state, failure, kept, receipts := attempt.read()
				provenance := keptAttemptExpiryEnvelope(t, database, attempt.post)
				if tc.want != "" {
					if provenance == nil || *provenance != envelope {
						t.Fatalf("the expiry failure's private copy is %v, want %q for a later confirmed forward", provenance, envelope)
					}
				} else if provenance != nil {
					t.Fatalf("an attempt not failed by expiry records private expiry copy %q", *provenance)
				}
				if tc.want != "" {
					want := tc.want
					if settledAs != model.DeliveryStateFailed || state != model.DeliveryStateFailed || failure == nil || *failure != want ||
						kept != nil || receipts != keptReceipts(kind, model.DeliveryStateFailed, want) {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
							settledAs, state, failure, kept, receipts, want)
					}
					forwardExpiredKeptAttempt(t, deps, copies, attempt, role, envelope)
					state, failure, kept, receipts = attempt.read()
					wantReceipts := keptReceipts(kind, model.DeliveryStateFailed, want) + " | " + keptReceipts(kind, model.DeliveryStateSent, "")
					if kind == listenerwire.DispatchPostComment {
						wantReceipts += "ses_later_confirmed_holder"
					}
					if state != model.DeliveryStateSent || failure != nil || kept == nil || *kept != envelope ||
						keptAttemptSession(t, database, attempt.post) != "ses_later_confirmed_holder" || receipts != wantReceipts {
						t.Fatalf("after confirmation the attempt is %q with error %v and envelope %v, receipts %q; want sent to the confirmed holder under %q, receipts %q",
							state, failure, kept, receipts, envelope, wantReceipts)
					}
					if provenance := keptAttemptExpiryEnvelope(t, database, attempt.post); provenance != nil {
						t.Fatalf("the recovered attempt retains private expiry copy %q", *provenance)
					}
					return
				}
				if settledAs != model.DeliveryStateQueued || state != model.DeliveryStateQueued || failure != nil ||
					kept == nil || *kept != envelope || receipts != keptReceipts(kind, model.DeliveryStateQueued, "") {
					t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it queued under %q",
						settledAs, state, failure, kept, receipts, envelope)
				}
			})
		}
	}
}

// keptAttemptSession is the session attempt 1 of post names, empty for none.
func keptAttemptSession(t *testing.T, database *store.Store, post listenerwire.DispatchPost) string {
	t.Helper()
	query := `select coalesce(session_id, '') from comment_deliveries where comment_id = $1 and attempt = 1`
	if post.Kind == listenerwire.DispatchPostMessage {
		query = `select session_id from message_deliveries where message_id = $1 and attempt = 1`
	}
	var session string
	if err := database.Pool.QueryRow(context.Background(), query, post.ID).Scan(&session); err != nil {
		t.Fatalf("read %s %s's attempt's session: %v", post.Kind, post.ID, err)
	}
	return session
}

// keptAttemptExpiryEnvelope is the kept_expiry_envelope_id attempt 1 of post holds, nil for none.
func keptAttemptExpiryEnvelope(t *testing.T, database *store.Store, post listenerwire.DispatchPost) *string {
	t.Helper()
	query := `select kept_expiry_envelope_id from comment_deliveries where comment_id = $1 and attempt = 1`
	if post.Kind == listenerwire.DispatchPostMessage {
		query = `select kept_expiry_envelope_id from message_deliveries where message_id = $1 and attempt = 1`
	}
	var envelope *string
	if err := database.Pool.QueryRow(context.Background(), query, post.ID).Scan(&envelope); err != nil {
		t.Fatalf("read %s %s's private expiry copy: %v", post.Kind, post.ID, err)
	}
	return envelope
}

// forwardExpiredKeptAttempt stores on client's stream the copy of attempt's post that the
// listener kept for role under envelope, and the notice that a listener's walk forwarded it to
// ses_later_confirmed_holder, then runs Dispatch's outbox over deps' store until the attempt reads
// sent. client is one stream for the whole test: the outbox's cursors, in deps' store, move past
// each row's notice, so the next row's outbox reads only its own.
func forwardExpiredKeptAttempt(t *testing.T, deps Deps, client *bus.Client, attempt keptAttempt, role, envelope string) {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role."},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+attempt.post.ID)
	item.EventID, item.SourceEventID = envelope, bus.DispatchPostEventID(attempt.post)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := client.JS().Publish(bus.KeptRoleSubject(role), data, natsgo.MsgId(bus.KeptMsgID(item.DedupeKey, role)))
	if err != nil {
		t.Fatalf("store the copy that later reached the holder: %v", err)
	}
	stored, err := client.NextStoredMessage(t.Context(), bus.KeptRoleSubject(role), ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored copy: %v", err)
	}
	if err := client.PublishKeptCopyForwarded(t.Context(), bus.KeptCopyForwarded{
		NoticedCopy: bus.NoticedCopy{
			EventID: envelope, SourceEventID: item.SourceEventID, Role: role, DedupeKey: item.DedupeKey,
			Sequence: stored.Sequence, KeptAt: stored.Time.UnixMilli(),
		},
		Session: "ses_later_confirmed_holder", ForwardedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("store the confirmed forward notice: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: client, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, KeptLanes: client,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the confirming outbox to stop", stopped)
	}()
	testwait.Eventually(t, "the API's expiry failure to recover through the outbox", func() bool {
		state, _, _, _ := attempt.read()
		return state == model.DeliveryStateSent
	})
}

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy reached the role's session is read, and the notice can be read before the
// API records the attempt queued: the role's holder can claim the role and take the copy while the
// send's report waits on a transaction of its own. The outbox records the forward under the post's
// owner lock, and the API's settle, which takes the same lock, reads it before it writes queued
// (settleDeliveryAttempt, keptDeliveryEnded) and settles the attempt sent to that session instead,
// its envelope kept, its receipt saying the same and the session a node of the graph store, so the
// attempt ends delivered in either order, for a comment and for a message alike. A copy recorded
// as forwarded and as ended is the session's. A forward of another role's copy, or of another copy,
// is no record of this attempt's, and the attempt is queued as ever. With the check taken away,
// every row ends queued, and the two rows that expect the attempt sent fail.
func TestAKeptDeliverysAttemptSettledAfterItsForwardNoticeWasReadEndsSent(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A delivery kept for a role and forwarded", "before")
	s := directServer(deps)
	const (
		role     = "legion-forwarded-planner"
		another  = "legion-forwarded-other"
		envelope = "kept-forwarded-envelope"
		holder   = "ses_forwarded_holder"
	)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, tc := range []struct {
			name string
			// forwardRole and forwardEnvelope name the forward of a copy the outbox recorded before
			// the settle, none where forwardRole is empty; ended records the copy's end beside it.
			forwardRole, forwardEnvelope string
			ended                        bool
			// sent is whether the settle ends the attempt sent to holder.
			sent bool
		}{
			{"the outbox read the notice that the copy reached the holder", role, envelope, false, true},
			{"the outbox read that notice and the copy's end", role, envelope, true, true},
			{"the notice is another role's", another, envelope, false, false},
			{"the notice is another copy's", role, "another-envelope", false, false},
		} {
			t.Run(kind+", "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				attempt := seedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the outbox's record: %v", err)
				}
				defer tx.Rollback(ctx)
				forwarded := store.KeptDeliveryCopy{EnvelopeID: tc.forwardEnvelope, Role: tc.forwardRole, PostKind: kind, PostID: attempt.post.ID}
				if err := store.RecordKeptDeliveryForward(ctx, tx, forwarded, holder); err != nil {
					t.Fatalf("record the forward of the copy: %v", err)
				}
				if tc.ended {
					if err := store.RecordKeptDeliveryExpiry(ctx, tx, forwarded, store.KeptDeliveryEnd{ForwardUnconfirmed: true}); err != nil {
						t.Fatalf("record the end of the copy: %v", err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the outbox's record: %v", err)
				}
				reported := envelope
				settledAs, err := attempt.settle(sendOutcome{envelopeID: &reported, queued: true})
				if err != nil {
					t.Fatalf("settle the attempt: %v", err)
				}
				state, failure, kept, receipts := attempt.read()
				if provenance := keptAttemptExpiryEnvelope(t, database, attempt.post); provenance != nil {
					t.Fatalf("an attempt not failed by expiry records private expiry copy %q", *provenance)
				}
				session := keptAttemptSession(t, database, attempt.post)
				if !tc.sent {
					if settledAs != model.DeliveryStateQueued || state != model.DeliveryStateQueued || session != "" || failure != nil ||
						kept == nil || *kept != envelope || receipts != keptReceipts(kind, model.DeliveryStateQueued, "") {
						t.Fatalf("the attempt settled %q, is %q for session %q with error %v and envelope %v, receipts %q; want it queued under %q for no session",
							settledAs, state, session, failure, kept, receipts, envelope)
					}
					return
				}
				wantReceipts := keptReceipts(kind, model.DeliveryStateSent, "")
				if kind == listenerwire.DispatchPostComment {
					wantReceipts += holder
				}
				if settledAs != model.DeliveryStateSent || state != model.DeliveryStateSent || session != holder || failure != nil ||
					kept == nil || *kept != envelope || receipts != wantReceipts {
					t.Fatalf("the attempt settled %q, is %q for session %q with error %v and envelope %v, receipts %q; want it sent to %s under %q, receipts %q",
						settledAs, state, session, failure, kept, receipts, holder, envelope, wantReceipts)
				}
				var nodes int
				if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`,
					graphstore.KindSession, holder).Scan(&nodes); err != nil || nodes != 1 {
					t.Fatalf("the graph store holds %d nodes of session %s (%v), want the one a sent attempt reached", nodes, holder, err)
				}
			})
		}
	}
}
