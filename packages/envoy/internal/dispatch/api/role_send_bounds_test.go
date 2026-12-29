package api

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARoleSendThatNeverLeavesRestoresItsUntriedWindow(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name          string
			start, wait   time.Duration
			connectedOnly bool
			tried         bool
			pending       bool
			hours         int
		}{
			{"before its first-day limit", 23 * time.Hour, time.Minute, false, false, true, 0},
			{"the first try crosses its first day", 23 * time.Hour, 2 * time.Hour, false, false, true, 0},
			{"the first try crosses its third day", 71 * time.Hour, 2 * time.Hour, false, false, false, 72},
			{"only for a running session", 23 * time.Hour, 2 * time.Hour, true, false, false, 24},
			{"an earlier try remains on record", 23 * time.Hour, 2 * time.Hour, false, true, false, 24},
		} {
			if row.connectedOnly && kind != listenerwire.DispatchPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				if row.connectedOnly {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update comment_deliveries set connected_only = $2 where comment_id = $1`,
						post.ID, model.ConnectedOnlyColumn(true)); err != nil {
						t.Fatalf("make the message only for a running session: %v", err)
					}
				}
				if row.tried {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
						t.Fatalf("record an earlier try: %v", err)
					}
				}
				intent := intentOfPost(t, rig.database, post.ID)
				fake := clocktest.New(intent.CreatedAt.Add(row.start))
				rig.server.deps.Clock = fake
				hold := time.Now().Add(4 * time.Hour)
				var answered int
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
				rig.sender.during = func(request rolesend.Request) {
					if request.Deadline == nil {
						t.Error("the post's send has no deadline")
					} else if left := time.Until(request.Deadline()); left < time.Hour-10*time.Second || left > time.Hour+10*time.Second {
						t.Errorf("the post's send has %s left, want the hour left on the database's clock", left)
					}
					fake.Advance(row.wait)
				}
				outcome, err := rig.server.relayIntent(t.Context(), intent, nil, model.Fence{
					Deadline: func() time.Time { return hold }, OnAnswered: func() { answered++ },
				})
				stored := intentOfPost(t, rig.database, post.ID)
				if row.tried {
					if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Errorf("the unsent try left first try %v, want the earlier %v", stored.FirstTriedAt, intent.FirstTriedAt)
					}
				} else if stored.FirstTriedAt != nil {
					t.Errorf("the unsent post keeps the first try %v, want none", stored.FirstTriedAt)
				}
				if stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post keeps %+v with %d answered tries, want no retry counted", stored, answered)
				}
				if !row.pending {
					want := "not sent: the relay could not send it within " + strconv.Itoa(row.hours) + " hours of its write"
					if row.tried {
						want = "delivery may already have been delivered; the relay could not settle it within 24 hours of its write"
					}
					if err != nil || !outcome.Settled || stored.State != model.IntentFailed || deref(stored.LastError) != want {
						t.Fatalf("past its bound the relay answered %+v (%v), storing %+v, want it ended with %q", outcome, err, stored, want)
					}
					comments := undeliveredComments(t, rig.database)
					if len(comments) != 1 || !strings.Contains(comments[0], "within "+strconv.Itoa(row.hours)+" hours") ||
						(!row.tried && !strings.Contains(comments[0], "It was never tried")) {
						t.Errorf("the post left the comments %q, want its %d-hour end with the right first-try account", comments, row.hours)
					}
					return
				}
				if row.wait < time.Hour {
					if !errors.Is(err, model.ErrFencePassed) || outcome != (model.IntentOutcome{}) {
						t.Errorf("before its send's bound the relay answered %+v (%v), want the hold's fence error", outcome, err)
					}
				} else if err != nil || !outcome.Retry || !outcome.AwaitsRoleService || outcome.Error == "" || outcome.Settled {
					t.Errorf("after only the post's bound the relay answered %+v (%v), want this post alone to wait", outcome, err)
				}
				if stored.State != model.IntentPending || stored.LastError != nil {
					t.Fatalf("inside its restored window the post is %+v, want it pending with no error recorded", stored)
				}
				if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != model.DeliveryStatePending || attempt.session != "" {
					t.Errorf("the unsent attempt is %+v, want it pending with its resolution undone", attempt)
				}
				rig.sender.during = nil
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
				if fake.Now().Before(intent.CreatedAt.Add(25 * time.Hour)) {
					fake.Set(intent.CreatedAt.Add(25 * time.Hour))
				}
				requireRelayed(t, rig.server, post.ID)
				if stored := intentOfPost(t, rig.database, post.ID); stored.State != model.IntentSent || stored.FirstTriedAt == nil {
					t.Errorf("in day two the never-tried post is %+v, want its first send inside its 72-hour window", stored)
				}
				if requests := rig.sender.requests(); len(requests) != 1 {
					t.Errorf("in day two the role service took %d requests, want one", len(requests))
				}
			})
		}
	}
}

func TestARoleSendThatNeverLeavesClearsOnlyItsOwnFirstTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		old  bool
	}{
		{"an earlier try", true},
		{"another writer's timestamp", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, listenerwire.DispatchPostComment)
			if row.old {
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
				requireRelayed(t, rig.server, post.ID)
			}
			before := intentOfPost(t, rig.database, post.ID)
			want := before.FirstTriedAt
			rig.sender.during = func(rolesend.Request) {
				if !row.old {
					if err := rig.database.Pool.QueryRow(t.Context(), `
						update delivery_intents set first_tried_at = first_tried_at + interval '1 second'
						where id = $1 returning first_tried_at
					`, before.ID).Scan(&want); err != nil {
						t.Fatalf("replace the first try with another writer's time: %v", err)
					}
				}
			}
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			if _, err := rig.server.relayIntent(t.Context(), before, nil, model.Fence{}); !errors.Is(err, model.ErrFencePassed) {
				t.Fatalf("the unsent try answered %v, want the fence error", err)
			}
			if got := intentOfPost(t, rig.database, post.ID).FirstTriedAt; got == nil || want == nil || !got.Equal(*want) {
				t.Errorf("the unsent try left the first try %v, want %v preserved", got, want)
			}
		})
	}
}

func TestANotSentRoleSendClearsItsFirstTryOnlyUnderItsPublisherHold(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, cancelled := range []bool{false, true} {
			name := "another process takes the publisher hold"
			if cancelled {
				name = "the lane is cancelled while the publisher hold stands"
			}
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.reads.set(holds(roleHolder, "steer"))
				const firstHolder = "00000000-0000-0000-0000-000000000001"
				const nextHolder = "00000000-0000-0000-0000-000000000002"
				if _, err := rig.database.Pool.Exec(t.Context(), `
					insert into duty_holds (name, holder, expires_at)
					values ('dispatch-outbox', $1, now() + interval '1 hour')
				`, firstHolder); err != nil {
					t.Fatalf("take the publisher hold: %v", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var firstTry *time.Time
				rig.sender.during = func(rolesend.Request) {
					firstTry = intentOfPost(t, rig.database, post.ID).FirstTriedAt
					if firstTry == nil {
						t.Fatal("the send began without its first try on record")
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt.session != roleHolder {
						t.Fatalf("the open send has attempt %+v, want the role holder recorded", attempt)
					}
					if cancelled {
						cancel()
					} else if _, err := rig.database.Pool.Exec(t.Context(), `
						update duty_holds set holder = $1, expires_at = now() + interval '1 hour'
						where name = 'dispatch-outbox'
					`, nextHolder); err != nil {
						t.Fatalf("give the publisher hold to the next process: %v", err)
					}
				}
				lostHold := errors.New("another process took the publisher hold")
				fence := model.Fence{Hold: func(ctx context.Context, tx pgx.Tx) error {
					var mine bool
					if err := tx.QueryRow(ctx, `
						select holder = $1::uuid and expires_at > now()
						from duty_holds where name = 'dispatch-outbox' for share
					`, firstHolder).Scan(&mine); err != nil {
						return err
					}
					if !mine {
						return lostHold
					}
					return nil
				}}
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
				outcome, err := rig.server.relayIntent(ctx, intentOfPost(t, rig.database, post.ID), nil, fence)
				wantError := lostHold
				if cancelled {
					wantError = model.ErrFencePassed
				}
				if !errors.Is(err, wantError) || outcome != (model.IntentOutcome{}) {
					t.Errorf("the unsent relay answered %+v (%v), want no outcome and %v", outcome, err, wantError)
				}
				stored := intentOfPost(t, rig.database, post.ID)
				if cancelled {
					if stored.FirstTriedAt != nil {
						t.Errorf("the cancelled, unsent try keeps first try %v, want none", stored.FirstTriedAt)
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt != (recordedAttempt{state: model.DeliveryStatePending}) {
						t.Errorf("the cancelled, unsent attempt is %+v, want its resolution undone", attempt)
					}
				} else if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*firstTry) {
					t.Errorf("the old holder left first try %v, want %v kept for the next holder", stored.FirstTriedAt, firstTry)
				}
				if stored.State != model.IntentPending || stored.AttemptCount != 0 || stored.LastError != nil {
					t.Errorf("the unsent relay left %+v, want the post pending with no retry counted", stored)
				}
			})
		}
	}
}

func TestARoleSendKeepsAnEarlierHoldDeadline(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	post := rig.seed(t, listenerwire.DispatchPostComment)
	hold := time.Now().Add(time.Minute)
	rig.sender.during = func(request rolesend.Request) {
		if request.Deadline == nil || !request.Deadline().Equal(hold) {
			t.Error("the post's send did not keep the earlier hold deadline")
		}
	}
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
	if outcome, err := rig.server.relayIntent(t.Context(), intentOfPost(t, rig.database, post.ID), nil, model.Fence{
		Deadline: func() time.Time { return hold },
	}); err != nil || !outcome.Settled {
		t.Errorf("the send answered %+v (%v), want it settled", outcome, err)
	}
}
