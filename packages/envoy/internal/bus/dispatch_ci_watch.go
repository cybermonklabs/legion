package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const dispatchCIRecordKeys = "*.*.*.*"

// WatchDispatchCIRecords follows put records on one connection until it is replaced or ctx ends.
// Once the watch is attached it hands held each record the bucket holds, then calls attached.
func WatchDispatchCIRecords(ctx context.Context, client *Client, held func(string, []byte, uint64, time.Time) error,
	attached func(time.Duration) error, write func(string, []byte, uint64, time.Time) error) error {
	changed := client.ConnectionChanged()
	conn := client.Connection()
	if conn == nil || !conn.IsConnected() {
		return errors.New("the NATS client is not connected")
	}
	opening, cancel := context.WithTimeout(ctx, RequestTimeout)
	kv, err := OpenKeyValue(opening, conn, client.JS(), CIStateBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("open the CI bucket %s: %w", CIStateBucket, err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return fmt.Errorf("read the age limit of the CI bucket: %w", err)
	}
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(watching, dispatchCIRecordKeys, jetstream.UpdatesOnly(), jetstream.IgnoreDeletes())
	if err != nil {
		return fmt.Errorf("watch the CI records: %w", err)
	}
	defer func() {
		_ = watcher.Stop()
		go DrainWatcher(watcher)
	}()
	if err := readDispatchCIRecords(ctx, kv, held); err != nil {
		return err
	}
	if err := attached(state.MaxAge); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			changed = client.ConnectionChanged()
			if client.Connection() != conn {
				return nil
			}
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry != nil {
				if err := write(entry.Key(), entry.Value(), entry.Revision(), entry.Created()); err != nil {
					return err
				}
			}
		}
	}
}

func readDispatchCIRecords(ctx context.Context, kv KeyValue, held func(string, []byte, uint64, time.Time) error) error {
	reading, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(reading, dispatchCIRecordKeys, jetstream.IgnoreDeletes())
	if err != nil {
		return fmt.Errorf("read the CI records the bucket holds: %w", err)
	}
	defer func() {
		_ = watcher.Stop()
		go DrainWatcher(watcher)
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case entry, open := <-watcher.Updates():
			if !open {
				return errors.New("the read of the CI records the bucket holds ended before it had read every record")
			}
			if entry == nil {
				return nil
			}
			if err := held(entry.Key(), entry.Value(), entry.Revision(), entry.Created()); err != nil {
				return err
			}
		}
	}
}
