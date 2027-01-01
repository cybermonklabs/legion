package topology

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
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
				lost = &lostRun{word: a.pod.word, stores: a.wait.stores, record: record, stood: record.created.Stood}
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
	if len(ended.failure) > 0 || len(ended.unmade) > 0 || len(ended.refused) > 0 && !a.pod.hold {
		code = 1
	}
	if record != nil {
		ended.lanes = a.logLanes()
		if lost != nil {
			record.created = lost.after(ended)
		}
		wrote, err := record.end(context.WithoutCancel(ctx), ended)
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
		clearLeftover(a.wait.held.work, a.wait.held, a.wait.stores, true, a.program, a.stdout, a.stderr)
	}
	return code
}

// logLanes is the log's captures under laneRoot once the run has ended. It is nil where the run's set has no
// log, the hub holds none, or the run cannot read it.
func (a applyRun) logLanes() []string {
	held := a.wait.held
	if held == nil || !slices.ContainsFunc(a.wait.stores, func(store topology.Store) bool { return store.Name() == topology.Stream }) {
		return nil
	}
	captures, err := reconcile.Captures(held.work, held, topology.Stream)
	if err != nil {
		stderrf(a.stderr, "%s: the record %s names no lanes: %v\n", a.program, a.pod.report, requestError(held.work, err))
	}
	if captures == nil {
		return nil
	}
	return append([]string{}, slices.DeleteFunc(captures, func(subject string) bool { return !strings.HasPrefix(subject, laneRoot) })...)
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
		stderrf(a.stderr, "%s: %v; %s\n", a.program, err, missingRepair(a.wait.stores, missing.Stream))
		return
	}
	stderrf(a.stderr, "%s: %v\n", a.program, err)
}
