package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const dispatchSnapshotPollInterval = 50 * time.Millisecond

func (s *source) snapshotForDispatch(ctx context.Context) (api.State, error) {
	if err := ctx.Err(); err != nil {
		return api.State{}, err
	}
	if s == nil || s.store == nil || s.store.Pool() == nil || s.records == nil || s.stateRun == "" {
		return api.State{}, errors.New("the daemon's observed state or state publisher is unavailable")
	}
	if pg.CommitScoped(ctx) {
		return api.State{}, errors.New("the Dispatch snapshot needs its own transaction")
	}
	queued := false
	for {
		snapshot, err := s.captureDispatchSnapshot(ctx)
		if err != nil {
			return api.State{}, err
		}
		publication, err := s.waitForDispatchSnapshotPublication(ctx, snapshot.Daemon)
		if err != nil {
			return api.State{}, err
		}
		switch publication {
		case dispatchSnapshotConfirmed:
			return snapshot, nil
		case dispatchSnapshotUnpublished:
			if queued {
				return api.State{}, fmt.Errorf("no confirmed publication for %s's state sequence %d after queuing a fresh position", s.project, *snapshot.Daemon.StateSeq)
			}
			queued, err = s.queueDispatchSnapshotPosition(ctx, snapshot)
			if err != nil {
				return api.State{}, fmt.Errorf("queue a fresh Dispatch snapshot position for %s: %w", s.project, err)
			}
		}
	}
}

func (s *source) captureDispatchSnapshot(ctx context.Context) (api.State, error) {
	for range 3 {
		version := s.StateSnapshotVersion()
		var snapshot api.State
		if err := store.TransactWith(ctx, s.store.Pool(), pgx.TxOptions{
			IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			snapshot, err = s.ObservedState(ctx, tx)
			return err
		}); err != nil {
			return api.State{}, fmt.Errorf("capture the observed state of %s for Dispatch: %w", s.project, err)
		}
		if version != s.StateSnapshotVersion() {
			continue
		}
		id, err := uuid.Parse(snapshot.Daemon.StateID)
		if err != nil || id == uuid.Nil || snapshot.Daemon.StateSeq == nil || *snapshot.Daemon.StateSeq <= 0 {
			return api.State{}, fmt.Errorf("the observed state of %s has no usable store ID or sequence", s.project)
		}
		return snapshot, nil
	}
	return api.State{}, fmt.Errorf("the observed state of %s changed while capturing it for Dispatch", s.project)
}

type dispatchSnapshotPublication uint8

const (
	dispatchSnapshotAdvanced dispatchSnapshotPublication = iota
	dispatchSnapshotConfirmed
	dispatchSnapshotUnpublished
)

func (s *source) waitForDispatchSnapshotPublication(ctx context.Context, snapshot api.DaemonInfo) (dispatchSnapshotPublication, error) {
	target := *snapshot.StateSeq
	ticks := time.NewTicker(dispatchSnapshotPollInterval)
	defer ticks.Stop()
	for {
		var committed, published int64
		var pending bool
		err := store.TransactWith(ctx, s.store.Pool(), pgx.TxOptions{
			IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		}, func(ctx context.Context, tx pgx.Tx) error {
			current, err := s.records.StatePublication(ctx, tx, s.project)
			if err != nil {
				return err
			}
			if current.StateID != snapshot.StateID || current.Seq < target {
				return errors.New("the state store or its sequence changed")
			}
			committed = current.Seq
			published, err = s.records.PublishedStateSeq(ctx, tx, s.project)
			if err != nil {
				return err
			}
			if published > committed {
				return fmt.Errorf("published sequence %d exceeds committed sequence %d", published, committed)
			}
			if published >= target {
				return nil
			}
			return tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and state_seq >= $2)`,
				s.project, target).Scan(&pending)
		})
		if ctx.Err() != nil {
			return dispatchSnapshotAdvanced, ctx.Err()
		}
		if err != nil {
			return dispatchSnapshotAdvanced, fmt.Errorf("wait for %s's state sequence %d to publish: %w", s.project, target, err)
		}
		switch {
		case published == target:
			return dispatchSnapshotConfirmed, nil
		case published > target || !pending && committed > target:
			return dispatchSnapshotAdvanced, nil
		case !pending:
			return dispatchSnapshotUnpublished, nil
		}
		select {
		case <-ctx.Done():
			return dispatchSnapshotAdvanced, ctx.Err()
		case <-ticks.C:
		}
	}
}

func (s *source) queueDispatchSnapshotPosition(ctx context.Context, snapshot api.State) (bool, error) {
	settings, err := json.Marshal(snapshot.Settings)
	if err != nil {
		return false, err
	}
	row, err := record.NewOutboxRow(s.project, record.StateBoot{
		Project: s.project, Run: snapshot.Daemon.StateRun, Settings: settings, SchemaVersion: int64(snapshot.Daemon.SchemaVersion),
	}, time.Now().UTC())
	if err != nil {
		return false, err
	}
	queued := false
	err = store.Transact(ctx, s.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var stateID string
		var seq int64
		if err := tx.QueryRow(ctx, `select store_id::text, last_seq from state_publication where project = $1 for no key update`,
			s.project).Scan(&stateID, &seq); err != nil {
			return err
		}
		if stateID != snapshot.Daemon.StateID || seq < *snapshot.Daemon.StateSeq {
			return errors.New("the state store or its sequence changed")
		}
		if seq != *snapshot.Daemon.StateSeq {
			return nil
		}
		if err := s.records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
		queued = true
		return nil
	})
	return queued, err
}
