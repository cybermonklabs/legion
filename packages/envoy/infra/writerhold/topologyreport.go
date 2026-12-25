package writerhold

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// updateRun is a `streams update` that began changing the hub, in the topology record that
// ENVOY_TOPOLOGY_REPORT names (topologyrecord.Held).
type updateRun struct {
	record *topologyrecord.Held
	// report and err are what streams.Update answered, and changed what the held command's change did:
	// an error of the run that changed does not hold came after the update.
	report       streams.Report
	err, changed error
	keys         topologyrecord.HeldKeys
	outcome      topologyrecord.Outcome
}

// startRecord writes the start of the update in hold holdID to the record, before it changes the hub.
func (w *heldWord) startRecord(ctx context.Context, holdID string) error {
	w.updated = nil
	digest, err := topology.ListingDigest()
	if err != nil {
		return err
	}
	held, err := topologyrecord.StartHeld(ctx, w.op.Kube, w.target, digest, func(ctx context.Context) (bool, error) {
		row, err := w.records.Row(ctx)
		return row.Phase == natsgrant.OperatorPhaseHeld && row.HoldID == holdID, err
	})
	if err != nil && mutant.On("no-start") {
		w.updated = &updateRun{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("start the topology record %s: %w", w.target, err)
	}
	w.updated = &updateRun{record: held}
	return nil
}

// tookUpdate keeps what the update answered. The session age is the run's to record only where the
// update left the session bucket at its row.
func (w *heldWord) tookUpdate(r streams.Report, err, changed error) {
	w.updated.report, w.updated.err, w.updated.changed = r, err, changed
	w.updated.keys = topologyrecord.HeldKeys{Lanes: w.o.lanes || mutant.On("lanes-ungiven")}
	sessions := kvStreamPrefix + bus.SessionBucket
	if stream, ok := streamset.Find(w.declared, sessions); ok && (slices.Contains(r.Applied, sessions) || mutant.On("given-age")) {
		w.updated.keys.SessionMaxAge = stream.Config.MaxAge
	}
}

// endRecord writes how the update ended to the record, once the run of its held command answered ran:
// a postcheck or a done entry that failed after the update makes it a failed one. The hold still
// stands, since only a command after this one ends it.
func (w *heldWord) endRecord(ctx context.Context, ran error) error {
	u := w.updated
	after := u.err
	if u.changed == nil {
		after = errors.Join(after, ran)
	}
	u.outcome = u.report.Outcome(after)
	superseded, err := u.record.End(ctx, u.outcome, u.keys)
	if err != nil {
		return fmt.Errorf("write the update's end, %s, to the topology record %s: %w", u.outcome.Result(), w.target, err)
	}
	if superseded {
		fmt.Fprintf(w.stdout, "another run's id stands in the topology record %s, so this update wrote only the session age and the lanes it applied\n", w.target)
	}
	return nil
}
