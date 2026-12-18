package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A role resolution judges its holder's record at the current time (roles.ResolveHolder,
// EntryState), and holderRecord takes the cached record only when Lookup, which judges at the
// current time too, reads it live. So a holder whose cached row read live when the copy's stale
// episode began, which the listing GET /v1/sessions makes (session.AtStaleEpisodeStart) still
// shows live, and has passed its live window since, is read from the session bucket, as every
// holder the cache does not show live at the current time is: a renewal the bucket holds makes it
// live, and a read lost with the connection is the resolution's read error, never a holder taken
// for lapsed on the cache's word alone. Control: a holder that registered during the episode reads
// live at the current time, and the resolution takes its cached record with no bucket read.
func TestARoleHolderLiveOnlyAtTheStaleEpisodesStartIsReadFromTheBucket(t *testing.T) {
	t.Parallel()
	const role, liveWindow = "stale-episode-holder", 10 * time.Second
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	clk := &listenerClock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1),
		session.WithSessionClock(clk.Now), session.WithSessionLiveWindow(liveWindow))
	if err != nil {
		t.Fatalf("open the session store: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	// The copy measures its stale episode on the test's clock, as the registry judges ages on it.
	replaceWatcher(t, sessions, "watcher", "session registry", unwrappedKV, kvwatch.WithNow(clk.Now))
	if err := sessions.WaitForCompleteRead(ctx); err != nil {
		t.Fatalf("complete the session copy's first read: %v", err)
	}

	register := func(sessionID string) {
		t.Helper()
		if err := sessions.Put(sessionID, session.SessionEntry{SessionID: sessionID, MachineID: "stale-episode"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		if _, state := sessions.Lookup(sessionID); state != session.Live {
			t.Fatalf("%s reads %s in the cache right after its registration, want live", sessionID, state)
		}
	}
	const renewed, lost, fresh = "ses_stale_episode_renewed", "ses_stale_episode_lost", "ses_stale_episode_fresh"
	register(renewed)
	register(lost)
	sessions.Disconnected()
	clk.Advance(liveWindow + 5*time.Second)
	if err := sessions.Servable(); err != nil {
		t.Fatalf("the copy is not served %s into its stale episode, so the episode's judged moment is not under test: %v", liveWindow+5*time.Second, err)
	}
	for _, holder := range []string{renewed, lost} {
		rows, err := sessions.ListByIDs([]string{holder}, session.IncludeUnresponsive(), session.AtStaleEpisodeStart())
		if err != nil || len(rows) != 1 || rows[0].State != session.Live || sessions.EntryState(rows[0].SessionEntry) == session.Live {
			t.Fatalf("%s is listed at the episode's start as %+v, %v; want one row, live then and not live at the current time: the row is not one that read live only when the episode began",
				holder, rows, err)
		}
	}
	register(fresh)

	for _, tc := range []struct {
		name, holder string
		read         func(context.Context, string) (session.SessionEntry, error)
		reads        int64
		want         roles.State
		wantReadErr  bool
	}{
		{
			name:   "the bucket holds the holder's renewal",
			holder: renewed,
			read: func(context.Context, string) (session.SessionEntry, error) {
				return session.SessionEntry{SessionID: renewed, MachineID: "stale-episode", UpdatedAt: clk.Now().UnixMilli()}, nil
			},
			reads: 1,
			want:  roles.Live,
		},
		{
			name:   "the bucket read is lost with the connection",
			holder: lost,
			read: func(context.Context, string) (session.SessionEntry, error) {
				return session.SessionEntry{}, bus.ErrRequestLostWithConnection
			},
			reads:       1,
			wantReadErr: true,
		},
		{
			name:   "control: the holder registered during the episode",
			holder: fresh,
			read: func(context.Context, string) (session.SessionEntry, error) {
				return session.SessionEntry{}, errors.New("the bucket was read for a holder the cache shows live at the current time")
			},
			reads: 0,
			want:  roles.Live,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int64
			lookup := stubbedHolderRead{SessionRegistry: sessions, read: func(ctx context.Context, sessionID string) (session.SessionEntry, error) {
				reads.Add(1)
				return tc.read(ctx, sessionID)
			}}
			got, err := roles.ResolveHolder(testwait.Context(t), heldRoleClaim(tc.holder), lookup, role)
			if n := reads.Load(); n != tc.reads {
				t.Errorf("the resolution read %s's record from the bucket %d times, want %d", tc.holder, n, tc.reads)
			}
			if tc.wantReadErr {
				var readErr *roles.ReadError
				if !errors.As(err, &readErr) || readErr.Step != roles.SessionRead {
					t.Fatalf("resolve role %s held by %s = %+v, %v; want the holder's session read error", role, tc.holder, got, err)
				}
				return
			}
			if err != nil || got.State != tc.want {
				t.Fatalf("resolve role %s held by %s = %s, %v; want %s", role, tc.holder, got.State, err, tc.want)
			}
		})
	}
}

// stubbedHolderRead is a role resolution's session side whose holder record comes from the
// listener's own holderRecord, with the bucket read it falls back to replaced by read.
type stubbedHolderRead struct {
	*session.SessionRegistry
	read func(context.Context, string) (session.SessionEntry, error)
}

func (s stubbedHolderRead) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	return holderRecord(ctx, clock.Real(), s.SessionRegistry, sessionID, s.read)
}

// heldRoleClaim is a role claim store whose every role is held by the session it names.
type heldRoleClaim string

func (h heldRoleClaim) RoleClaim(context.Context, string) (store.RoleClaim, error) {
	return store.RoleClaim{HolderSessionID: string(h)}, nil
}
