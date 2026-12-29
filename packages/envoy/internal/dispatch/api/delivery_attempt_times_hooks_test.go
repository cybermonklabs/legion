//go:build testhooks

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAFirstTryThatWaitsPastItsWindowMakesNoSend(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		for _, row := range []struct {
			name, session string
			start, end    time.Duration
			connectedOnly bool
			hours         int
		}{
			{"a live session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"an unknown session at the first day's end", "s-gone", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"a live session at the third day's end", "s-takes", 71 * time.Hour, 73 * time.Hour, false, 72},
			{"only a running session at the first day's end", "s-takes", 23 * time.Hour, 25 * time.Hour, true, 24},
		} {
			if row.connectedOnly && kind != model.IntentPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
					"s-takes": {title: "takes", capabilities: []string{"steer"}},
				}, nil)
				fake, stamp, queued := newFixedStartFake(), storetest.NewStatementGate(), NewAgentPublishRecorder()
				options := testServerOptions{clock: fake, tracer: stamp}
				options.agentPublisher = queued
				rig := newIntentRig(t, "WAIT", listener, nil, options)
				var post string
				if kind == model.IntentPostComment {
					post, _ = rig.mention(t, t.Name(), "session:"+row.session)
				} else {
					post = rig.issueMessage(t, t.Name(), "session:"+row.session)
					if row.connectedOnly {
						if _, err := rig.database.Pool.Exec(t.Context(),
							`update message_deliveries set connected_only = $2 where message_id = $1`,
							post, model.ConnectedOnlyColumn(true)); err != nil {
							t.Fatalf("make the message only for a running session: %v", err)
						}
					}
				}
				intent := intentOfPost(t, rig.database, post)
				before := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if intent.EventID == nil {
					t.Fatal("the post has no event to publish before its relay")
				}
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
					t.Fatalf("publish the event before relaying its intent: %v", err)
				}
				fake.Set(intent.CreatedAt.Add(row.start))
				var stamped bool
				stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
					stamped = true
					fake.Set(intent.CreatedAt.Add(row.end))
				})
				var answered int
				outcome, err := rig.served.relayIntent(t.Context(), intent, nil, model.Fence{
					OnAnswered: func() { answered++ },
				})
				if !stamped {
					t.Fatal("the relay did not reach the first-try write")
				}
				if sends := rig.listened.sendsOf(t.Name()); len(sends) != 0 {
					t.Errorf("the listener took %v after the original send limit, want no send", sends)
				}
				if envelopes := queued.Published(); len(envelopes) != 0 {
					t.Errorf("the queue took %+v after the original send limit, want nothing", envelopes)
				}
				if !outcome.Unsent {
					t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
				}
				stored := intentOfPost(t, rig.database, post)
				if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post left %+v with %d answered tries, want no first try or retry counted", stored, answered)
				}
				if row.hours == 0 {
					if err != nil || !outcome.Retry || !outcome.AwaitsRoleService || outcome.Settled || outcome.Error == "" ||
						stored.State != model.IntentPending || stored.LastError != nil {
						t.Errorf("the never-tried post answered %+v (%v), storing %+v, want it pending in its 72-hour window", outcome, err, stored)
					}
				} else {
					want := fmt.Sprintf("not sent: the relay could not send it within %d hours of its write", row.hours)
					if err != nil || !outcome.Settled || outcome.State != model.IntentFailed ||
						stored.State != model.IntentFailed || deref(stored.LastError) != want {
						t.Errorf("the unsent post answered %+v (%v), storing %+v, want it failed with %q", outcome, err, stored, want)
					}
				}
				attempt := attemptOfPost(t, rig.database, listenerwire.DispatchPost{Kind: kind, ID: post}, 1)
				if row.hours == 0 && attempt != before {
					t.Errorf("the unsent attempt is %+v, want its earlier resolution %+v", attempt, before)
				}
			})
		}
	}
}
