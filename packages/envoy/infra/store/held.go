package store

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/internal/restoreverify"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/topology"
)

// Commands of the store-recovery workflow. Their success completes recovery, not the hold.
const (
	CommandRestore        = "store restore"
	CommandRestoreRestart = "store restore-restart"
	CommandNewEpoch       = "store new-epoch"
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

// runHeldRestore stages and checks the selected complete run before preparing or setting any
// hold. One RunHeld command then preflights every target, restores every store, postchecks the
// whole change and writes one done record. A partial failure stops without starting later stores.
func runHeldRestore(ctx context.Context, h held, opts RestoreRunOptions, restart bool, deps Deps, stdout io.Writer) (err error) {
	storage, err := deps.Storage(ctx, ReadScope)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "envoy-store-restore-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	run, err := stageNewestRun(ctx, storage, opts, scratch)
	if err != nil {
		return err
	}
	var extra []string
	protected := streamset.HoldStreams()
	for _, store := range run.stores {
		if !slices.Contains(protected, store.entry.Store) {
			extra = append(extra, store.entry.Store)
		}
	}
	op, err := deps.Hold.Operator(ctx, h.hub)
	if err != nil {
		return err
	}
	var restored []Restored
	var verifiers []*restoreverify.Verifier
	command := CommandRestore
	if restart {
		command = CommandRestoreRestart
	}
	err = h.run(ctx, deps, op, writerhold.HeldCommand{
		Command:      command,
		ExtraStreams: extra,
		PrepareInputs: func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]string, error) {
			records, err := deps.Hold.Records(ctx, h.hub, true)
			if err != nil {
				return nil, err
			}
			d, _, err := records.Journal(ctx, holdID)
			if err != nil {
				return nil, err
			}
			if err := holdrecord.Decide(d, holdrecord.Request{Command: command}); err != nil {
				return nil, err
			}
			// A restart, including a pending ordinary restore's crash rerun, validates only
			// authority already in the journal. A later reading must never acquire a target.
			if restart || holdrecord.UnresolvedRestore(d.Ops) {
				run.owned, run.preflight = restoreIntentIDs(d)
			}
			inputs := run.inputs(opts.ReplaceEmpty)
			if err := run.preflightInputs(ctx, nc, opts.ReplaceEmpty, inputs); err != nil {
				return nil, err
			}
			return inputs, nil
		},
		Left: func() string { return restoredLeft(restored) },
		Change: func(ctx context.Context, nc *nats.Conn, holdID string) (map[string]writerhold.Change, map[string]string, error) {
			var err error
			restored, verifiers, err = restoreStores(ctx, nc, run, opts.ReplaceEmpty, op.RestartLimit, stdout)
			if err != nil {
				return nil, nil, err
			}
			return run.changes(restored, verifiers), run.outputs(restored), nil
		},
	}, stdout)
	if err != nil {
		return err
	}
	return printJSON(stdout, run.restoredRun(restored))
}

// restoreIntentIDs reads only durable restore-family intents, never a later live reading.
// Preflight identities stay separate because their authority also requires continued emptiness.
func restoreIntentIDs(d holdrecord.Done) (planned, preflight map[string][]string) {
	planned, preflight = map[string][]string{}, map[string][]string{}
	for _, op := range d.Ops {
		if op.State != holdrecord.StateIntent || (op.Command != CommandRestore && op.Command != CommandRestoreRestart) {
			continue
		}
		for key, id := range op.Inputs {
			if id == "" {
				continue
			}
			if store, ok := strings.CutPrefix(key, "planned_stream_id."); ok {
				planned[store] = append(planned[store], id)
			} else if store, ok := strings.CutPrefix(key, "preflight_empty_stream_id."); ok {
				preflight[store] = append(preflight[store], id)
			}
		}
	}
	return planned, preflight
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
