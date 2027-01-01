package topology

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type applyRun struct {
	program        string
	stdout, stderr io.Writer
	clock          waitClock
	placementWait  time.Duration
	wait           *grantWait
	set            string
	// others are the stores of the other set of servers.
	others    []topology.Store
	pod       podInput
	configMap func(configMapName) configMaps
}

func (a applyRun) run(ctx context.Context) int {
	var record *runRecord
	var lost *lostRun
	acting := false
	a.wait.start = func(ctx context.Context) error {
		if a.pod.report != nil {
			started, err := a.startRecord(ctx)
			if err != nil {
				return fmt.Errorf("write the record %s: %w", a.pod.report, err)
			}
			record = started
			if record.created.Word != "" && !record.created.Done {
				lost = &lostRun{word: a.pod.word, stores: a.wait.stores, record: record, conn: func() *attempt { return a.wait.held }}
				a.wait.options.Lost = lost.lost()
			}
		}
		acting = true
		return nil
	}
	changes, err := applyWhileMomentary(ctx, a.clock, a.stderr, a.placementWait, a.wait.apply)
	if !acting {
		printErrors(a.stderr, a.program, err)
		return 1
	}
	inTableOrder(a.wait.stores, changes)
	var printErr error
	for _, change := range changes {
		if _, printErr = fmt.Fprintln(a.stdout, change.String()); printErr != nil {
			break
		}
	}
	printOutputError(a.stderr, a.program, "the changes it made", printErr)
	a.printFindings(err)
	ended := outcomeOf(changes, err)
	code := 0
	if len(ended.failure) > 0 || len(ended.missing) > 0 || len(ended.refused) > 0 && !a.pod.hold {
		code = 1
	}
	if record != nil {
		wrote, err := record.end(context.WithoutCancel(ctx), ended, lost != nil && lost.done(ended))
		switch {
		case err != nil:
			stderrf(a.stderr, "%s: write the result %s to the record %s: %v\n", a.program, ended.result(), a.pod.report, err)
			code = 1
		case !wrote:
			stderrf(a.stderr, "%s: another run's id stands in the record %s, so this run writes no result\n", a.program, a.pod.report)
		}
	}
	if code == 0 {
		nameStrays(a.wait.held.work, a.wait.held, a.set, a.others, a.program, a.stdout, a.stderr)
	}
	return code
}

// inTableOrder puts changes in the order of stores. reconcile.Apply takes a stream whose limit it may lower
// ahead of its place in the table, so where the hub's answer ends a run at that stream, the changes of the
// next run come after it.
func inTableOrder(stores []topology.Store, changes []reconcile.Change) {
	place := make(map[string]int, len(stores))
	for i, store := range stores {
		place[store.Name()] = i
	}
	slices.SortStableFunc(changes, func(a, b reconcile.Change) int { return cmp.Compare(place[a.Stream], place[b.Stream]) })
}

const missingStreamRepair = "follow Recovery of the hub in the hub's manual, packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub; where nobody can bring it back, a run with ENVOY_COPIED_BUCKET_REPAIR=create:<name> makes it again, empty, once for each value of the variable; on a hub whose stores may start empty, a run with create makes it"

func (a applyRun) startRecord(ctx context.Context) (*runRecord, error) {
	record := &runRecord{maps: a.configMap(*a.pod.report), runID: newRunID()}
	digest, err := listingDigest(a.set)
	if err != nil {
		return nil, err
	}
	if err := record.start(ctx, digest, a.pod.word); err != nil {
		return nil, err
	}
	return record, nil
}

func (a applyRun) printFindings(err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			a.printFindings(child)
		}
		return
	}
	if err == nil {
		return
	}
	var missing *reconcile.MissingStore
	if errors.As(err, &missing) {
		repair := missingStreamRepair
		if missing.Bucket != "" {
			repair = a.pod.repair.String()
		}
		stderrf(a.stderr, "%s: %v; %s\n", a.program, err, repair)
		return
	}
	stderrf(a.stderr, "%s: %v\n", a.program, err)
}
