//go:build unix

package envoybus_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func TestSixtyLostCommittedEntriesContinueWithoutTheNormalInterval(t *testing.T) {
	t.Parallel()
	testSixtyLostEntries(t, nil)
}

func testSixtyLostEntries(t *testing.T, whileLocked func(*privateprojects.Writer)) {
	t.Helper()
	locked := whileLocked != nil
	hub := startPrivateProjectsHub(t, true)
	database := storetest.Open(t)
	ctx := testnats.Context(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: "owner@example.com"}
	_, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, by.ID)
	require.NoError(t, err)
	require.NoError(t, pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for i := range 60 {
			key := fmt.Sprintf("P%02d", i)
			if _, _, err := access.CreateProject(ctx, tx, broker, access.NewProject{Key: key, Name: key, DefaultAssignee: by.ID}, by); err != nil {
				return err
			}
			if _, _, err := access.SetVisibility(ctx, tx, broker, key, model.ProjectPrivate, by); err != nil {
				return err
			}
			var revision int64
			if err := tx.QueryRow(ctx, `select max(revision) from project_privacy_preparations where project_key = $1`, key).Scan(&revision); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into project_privacy_acks values ($1, $2, 'fixture', 'held', now())`, key, revision); err != nil {
				return err
			}
			finished, err := access.FinishSwitch(ctx, tx, key, revision, access.SwitchConditions{
				Events: broker, Stores: []string{"fixture"},
				Checks:  []access.SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) { return "", nil }},
				Confirm: func(context.Context) error { return nil },
			})
			if err != nil {
				return err
			}
			if !finished.Finished {
				return fmt.Errorf("fixture %s did not finish: %v", key, finished.Missing)
			}
		}
		_, _, err := access.CreateProject(ctx, tx, broker, access.NewProject{Key: "RESTORE", Name: "RESTORE", DefaultAssignee: by.ID}, by)
		return err
	}))
	var holder pgx.Tx
	if locked {
		_, err := hub.bucket(t).Put("RESTORE", []byte("private"))
		require.NoError(t, err)
		holder, err = database.Pool.Begin(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(ctx)) })
		require.NoError(t, storetest.LetSitIdle(ctx, holder))
		require.NoError(t, store.LockOwner(ctx, holder, store.ProjectOwner("P00")))
	}
	proxy := testnats.StartProxy(t, hub.server.URL(), testnats.ProxyClock(hub.clock))
	bucket := hub.writerOn(t, "sixty-missing", proxy.URL(), hub.clock)
	proxy.SetLatency(300 * time.Millisecond)
	first := "P00"
	if locked {
		first = "P01"
	}
	held := proxy.Withhold("$KV.envoy_private_projects."+first, "")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	writer := &privateprojects.Writer{
		Bucket: bucket, DB: database.Pool, Events: broker, Admins: []string{by.ID},
		Count: privateprojects.NewCount(privateprojects.CountConfig{Bucket: bucket, DB: database.Pool, Events: broker, Logger: logger}),
		Clock: hub.clock, Interval: time.Hour, Logger: logger,
	}
	if locked {
		whileLocked(writer)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	start := hub.clock.Now()
	go func() {
		defer close(done)
		writer.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		held.Release()
		testwait.Receive(t, "the fake-clock writer to stop", done)
	})
	advance := func() {
		hub.clock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			for _, at := range armed {
				if at.After(start.Add(5 * time.Minute)) {
					continue
				}
				if at.After(now.Add(time.Second)) {
					continue
				}
				return at, true
			}
			return now, false
		})
	}
	testwait.Until(t, "the first entry write after every unlocked row restarted", func() (int, bool) {
		waiting := 0
		if locked {
			waiting, _ = storetest.OwnerLockWaiters(t, database)
		}
		select {
		case <-held.Held():
			return 0, true
		default:
			require.Zero(t, waiting, "the pass waits for P00's held lock before it writes any unlocked project's key")
			advance()
			return hub.clock.Arms(), false
		}
	})
	var preparing int
	require.NoError(t, database.Pool.QueryRow(ctx, `select count(*) from projects p
		join lateral (select state from project_privacy_preparations where project_key = p.key order by revision desc limit 1) newest on true
		where p.key ~ '^P[0-9]{2}$' and newest.state = 'preparing'`).Scan(&preparing))
	want := 60
	if locked {
		want--
	}
	require.Equal(t, want, preparing, "an entry was written while another unlocked project still said Private")
	held.Release()
	reading := testwait.ReadingContext(t)
	if locked {
		testwait.Until(t, "the restore beside unfinished keys to be repaired", func() (string, bool) {
			advance()
			var visibility string
			err := database.Pool.QueryRow(reading, `select visibility from projects where key = 'RESTORE'`).Scan(&visibility)
			if err == nil && visibility == model.ProjectPrivate {
				require.LessOrEqual(t, hub.clock.Now().Sub(start), 10*time.Second, "the restore waited more than ten seconds beside unfinished key writes")
				require.NoError(t, pgx.BeginFunc(reading, database.Pool, func(tx pgx.Tx) error {
					acquired, err := store.TryLockOwners(reading, tx, store.ProjectOwner("P00"))
					require.Empty(t, acquired, "P00's lock was released before the restore")
					return err
				}))
				keys := hub.keys(t)
				require.NotContains(t, keys, "P00")
				written := 0
				for _, key := range keys {
					if key != "RESTORE" {
						written++
					}
				}
				require.Less(t, written, 59, "all unlocked key writes finished before the restore")
			}
			return fmt.Sprintf("%s (%v)", visibility, err), err == nil && visibility == model.ProjectPrivate
		})
	}
	want = 60
	testwait.Until(t, "every unlocked missing key without the one-hour interval", func() ([]string, bool) {
		advance()
		keys := hub.keys(t)
		if locked {
			require.NotContains(t, keys, "P00")
		}
		if len(keys) < want {
			_, err := hub.bucket(t).Get(bus.PrivateProjectsSyncedKey)
			require.ErrorIs(t, err, nats.ErrKeyNotFound, "synced preceded unfinished keys")
		}
		return keys, len(keys) == want
	})
	if locked {
		require.NoError(t, holder.Rollback(ctx))
	}
	testwait.Until(t, "the final entry and completion marker after every key", func() ([]string, bool) {
		advance()
		keys := hub.keys(t)
		marker, err := hub.bucket(t).Get(bus.PrivateProjectsSyncedKey)
		if err != nil {
			return keys, false
		}
		want := 60
		if locked {
			want++
		}
		if len(keys) != want {
			return keys, false
		}
		for _, key := range keys {
			entry, err := hub.bucket(t).Get(key)
			if err != nil || entry.Revision() >= marker.Revision() {
				return keys, false
			}
		}
		return keys, true
	})
	require.Less(t, hub.clock.Now().Sub(start), 5*time.Minute, "the loop waited for its one-hour interval")
	if locked {
		require.Contains(t, hub.keys(t), "RESTORE")
	}
	result, err := database.Pool.Query(ctx, `select p.key from projects p join lateral
		(select state from project_privacy_preparations where project_key = p.key order by revision desc limit 1) newest on true
		where p.key ~ '^P[0-9]{2}$' and newest.state = 'preparing' order by p.key`)
	require.NoError(t, err)
	rows, err := pgx.CollectRows(result, pgx.RowTo[string])
	require.NoError(t, err)
	require.Len(t, rows, 60)
	cancel()
	testwait.Receive(t, "the completed writer", done)
}
