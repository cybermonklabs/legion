package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/topology"
)

// The commands of the store-recovery workflow (holdrecord.WorkflowStoreRecovery), as the hold's
// table names them: restore and new-epoch run --as operator, each final, the restore repeatable.
const (
	CommandRestore  = "store restore"
	CommandNewEpoch = "store new-epoch"
)

// Deps are what the store commands reach outside the process: the writer hold's (Hold), through
// which restore and new-epoch run --as operator inside a store-recovery hold, and Cloud Storage
// (Storage), which backup writes and restore reads.
type Deps struct {
	Hold writerhold.Deps
	// Storage opens Cloud Storage for scope, WriteScope or ReadScope.
	Storage func(ctx context.Context, scope string) (*Storage, error)
}

// RealDeps are a real run's Deps: hold, the writer hold's Deps cmd/envoy-infra runs every held
// command on (writerhold.RealDeps), and Cloud Storage on Application Default Credentials
// (NewStorage): the backup Job's workload identity, or the operator's own Google sign-in for a
// restore.
func RealDeps(hold writerhold.Deps) Deps {
	return Deps{Hold: hold, Storage: NewStorage}
}

// held are a held run's flags: the hold's (writerhold.HubFlags), the hold to run in, empty for
// one RunHeld prepares and sets, and why, as the hold records it.
type held struct {
	hub    writerhold.HubFlags
	holdID string
	reason string
}

// command is c as a held command of the store-recovery workflow: every protected stream may be
// absent (streamset.HoldStreams, and c's ExtraStreams), since a lost store or region loses them all
// and the restores bring them back one at a time, so neither the hold's preflight nor the
// command's own reading stops on one. An extra stream is the command's own reading's alone, under
// the held grant: RunHeld gives the preflight, under the prepare grant, none of them.
func (h held) command(c writerhold.HeldCommand) writerhold.HeldCommand {
	c.Workflow, c.HoldID, c.Reason = holdrecord.WorkflowStoreRecovery, h.holdID, h.reason
	c.Absent = append(streamset.HoldStreams(), c.ExtraStreams...)
	return c
}

// run runs c inside its hold (writerhold.RunHeld), as the hold's operator, which reaches the hub
// as `envoy-infra hold` does (Deps.Hold.Operator, with the hold's flags), and writes its journal
// through the broker's hold routes (Deps.Hold.Records).
func (h held) run(ctx context.Context, deps Deps, op *writerhold.Operator, c writerhold.HeldCommand, stdout io.Writer) error {
	records, err := deps.Hold.Records(ctx, h.hub, true)
	if err != nil {
		return err
	}
	_, err = writerhold.RunHeld(ctx, records, op, h.command(c), stdout)
	return err
}

// runHeldRestore is restore --as operator. It downloads and checks the archive first
// (fetchArchive), so a hold is set only for a whole archive of a store the table marks for backup
// (BackedUpStores), and then runs the restore inside a store-recovery hold: its intent names the
// store and the archive, the protected streams are read, the store is restored on the operator's
// connection under the held grant (restoreUnpacked, its placement sent again within the hold's
// restart limit), the postcheck reads the restored stream at the archive's state, and the done
// entry names the stream ids and the state. A store outside the streams the hold's preflight reads
// (streamset.HoldStreams), the CI events stream (topology.CIEventsStream) among them, is the
// command's extra stream (writerhold.HeldCommand.ExtraStreams): its STREAM.INFO is the held
// grant's alone, so the preflight under the prepare grant never reads it, and the command's own
// reading before the restore and the postcheck after it read it under the held grant. A restore
// that fails after its intent writes a stop naming what it left (writerhold.Left).
func runHeldRestore(ctx context.Context, h held, opts RestoreOptions, deps Deps, stdout io.Writer) (err error) {
	storage, err := deps.Storage(ctx, ReadScope)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "envoy-store-restore-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	archive, err := fetchArchive(ctx, storage, opts.Archive, scratch)
	if err != nil {
		return err
	}
	store := archive.meta.Store
	if !slices.Contains(BackedUpStores(), store) {
		return fmt.Errorf("refusing to restore %s as the hold's operator: the archive gs://%s/%s#%s is of a store the topology table does not mark for backup",
			store, opts.Archive.Bucket, opts.Archive.Object, opts.Archive.Generation)
	}
	var extra []string
	if !slices.Contains(streamset.HoldStreams(), store) {
		extra = []string{store}
	}
	op, err := deps.Hold.Operator(ctx, h.hub)
	if err != nil {
		return err
	}
	opts.PlacementBound = op.RestartLimit
	ref := opts.Archive
	return h.run(ctx, deps, op, writerhold.HeldCommand{
		Command:      CommandRestore,
		ExtraStreams: extra,
		Inputs: map[string]string{"store": store, "bucket": ref.Bucket, "object": ref.Object, "generation": ref.Generation,
			"replace_empty": strconv.FormatBool(opts.ReplaceEmpty)},
		Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]writerhold.Change, map[string]string, error) {
			restored, err := restoreUnpacked(ctx, nc, archive, opts, stdout)
			if err != nil {
				return nil, nil, err
			}
			change := writerhold.Change{Kind: writerhold.ChangeRestored,
				Archive:  writerhold.ArchiveState{LastSeq: archive.meta.LastSeq, Messages: archive.meta.Messages},
				Restored: writerhold.ArchiveState{LastSeq: restored.LastSeq, Messages: restored.Messages}}
			return map[string]writerhold.Change{store: change}, map[string]string{"store": store,
				"previous_stream_id": restored.PreviousStreamID, "stream_id": restored.StreamID,
				"messages": strconv.FormatUint(restored.Messages, 10), "last_seq": strconv.FormatUint(restored.LastSeq, 10)}, nil
		},
	}, stdout)
}

// runHeldNewEpoch is new-epoch --as operator: NewEpoch on the notification stream inside a
// store-recovery hold, on the operator's connection under the held grant, which holds that
// stream's update. Its done entry names both stream ids. The update keeps the stream's created,
// sequences and messages, which the postcheck reads unchanged.
func runHeldNewEpoch(ctx context.Context, h held, deps Deps, stdout io.Writer) error {
	op, err := deps.Hold.Operator(ctx, h.hub)
	if err != nil {
		return err
	}
	return h.run(ctx, deps, op, writerhold.HeldCommand{
		Command: CommandNewEpoch,
		Inputs:  map[string]string{"store": topology.Stream},
		Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]writerhold.Change, map[string]string, error) {
			js, err := nc.JetStream()
			if err != nil {
				return nil, nil, err
			}
			epoch, err := NewEpoch(ctx, js, topology.Stream)
			if err != nil {
				return nil, nil, err
			}
			if err := printJSON(stdout, epoch); err != nil {
				return nil, nil, &writerhold.Left{What: topology.Stream + " carries the new stream id " + epoch.StreamID, Err: err}
			}
			return map[string]writerhold.Change{topology.Stream: {Kind: writerhold.ChangeKept}},
				map[string]string{"store": topology.Stream, "previous_stream_id": epoch.PreviousStreamID, "stream_id": epoch.StreamID}, nil
		},
	}, stdout)
}
