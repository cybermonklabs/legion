package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

type applyRun struct {
	program        string
	stdout, stderr io.Writer
	clock          waitClock
	placementWait  time.Duration
	wait           *grantWait
	pod            podInput
	configMap      func(configMapName) configMaps
}

func (a applyRun) run(ctx context.Context) int {
	var record *runRecord
	acting := false
	a.wait.take = func(held *attempt) error {
		if err := a.expectedGrant(held); err != nil {
			if acting {
				return fmt.Errorf("stops before another write: %w", err)
			}
			return fmt.Errorf("exits without acting: %w", err)
		}
		if !acting && a.pod.report != nil {
			started, err := a.startRecord(held.work)
			if err != nil {
				return fmt.Errorf("write the record %s: %w", a.pod.report, err)
			}
			record = started
		}
		acting = true
		return nil
	}
	changes, err := applyWhileMomentary(ctx, a.clock, a.stderr, a.placementWait, a.wait.apply)
	if !acting {
		printErrors(a.stderr, a.program, err)
		return 1
	}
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
		wrote, err := record.end(context.WithoutCancel(ctx), ended)
		switch {
		case err != nil:
			stderrf(a.stderr, "%s: write the result %s to the record %s: %v\n", a.program, ended.result(), a.pod.report, err)
			code = 1
		case !wrote:
			stderrf(a.stderr, "%s: another run's id stands in the record %s, so this run writes no result\n", a.program, a.pod.report)
		}
	}
	return code
}

func (a applyRun) expectedGrant(held *attempt) error {
	shown, evidence, err := probe(held.work, held, held.probed)
	if err != nil {
		return err
	}
	if !a.pod.expect.admits(shown) {
		return fmt.Errorf("the probe shows the %s (%s), and the pod input expects the %s", shown, evidence, a.pod.expect)
	}
	return nil
}

func (a applyRun) startRecord(ctx context.Context) (*runRecord, error) {
	record := &runRecord{maps: a.configMap(*a.pod.report), runID: newRunID()}
	digest, err := listingDigest()
	if err != nil {
		return nil, err
	}
	if err := record.start(ctx, digest, a.pod.holdValue); err != nil {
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
	var missing *reconcile.MissingBucket
	if errors.As(err, &missing) {
		stderrf(a.stderr, "%s: %v; %s\n", a.program, err, a.pod.repair)
		return
	}
	stderrf(a.stderr, "%s: %v\n", a.program, err)
}
