package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type applyRun struct {
	program        string
	stdout, stderr io.Writer
	clock          waitClock
	placementWait  time.Duration
	stores         []topology.Store
	pod            podInput
	configMap      func(configMapName) configMaps
	families       familyTable
	retirement     grantRetirement
	redial         func(context.Context) (*nats.Conn, podInput, []topology.Store, error)
}

func (a applyRun) run(ctx context.Context, conn *nats.Conn, probed <-chan error) int {
	defer func() { conn.Close() }()
	if err := a.checkGrant(ctx, conn, probed); err != nil {
		stderrf(a.stderr, "%s: exits without acting: %v\n", a.program, err)
		return 1
	}
	if _, err := applyWhileMomentary(ctx, a.clock, a.stderr, a.placementWait, func(ctx context.Context) ([]reconcile.Change, error) {
		return nil, a.awaitCaptureRetirement(ctx, &conn, probed)
	}); err != nil {
		stderrf(a.stderr, "%s: exits without acting: %v\n", a.program, err)
		return 1
	}
	var record *runRecord
	var noGenerations error
	if a.pod.report != nil {
		record = &runRecord{maps: a.configMap(*a.pod.report), runID: newRunID()}
		var hold *jobHold
		switch {
		case len(a.pod.generations) > 0:
			hold = &jobHold{Hold: a.pod.holdValue, RunID: record.runID, Generations: map[string]int64{}}
			for _, each := range a.pod.generations {
				hold.Generations[each.deployment] = each.value
			}
		case a.pod.generationsDue:
			noGenerations = fmt.Errorf("%s names no auth-service Deployment, so the run writes no %s", generationsEnv, jobHoldKey)
		}
		digest, err := listingDigest()
		if err == nil {
			err = record.start(ctx, digest, hold)
		}
		if err != nil {
			stderrf(a.stderr, "%s: write the record %s: %v\n", a.program, a.pod.report, err)
			return 1
		}
	}
	var read *denyRead
	options := reconcile.Options{Hold: a.pod.hold, BeforeCut: a.pod.expect == preCut}
	pending := false
	options.Admit = func(ctx context.Context, stream string, captures []string) error {
		if err := read.admit(ctx, stream, captures); err != nil {
			return err
		}
		if len(gatedBy(captures)) == 0 {
			return nil
		}
		until := a.retirement.deadline()
		if a.clock.Now().Before(until) {
			pending = true
			return fmt.Errorf("old grants can remain connected until %s: %w", until.Format(time.RFC3339Nano), reconcile.ErrAdmissionWaits)
		}
		return nil
	}
	changes, err := applyWhileMomentary(ctx, a.clock, a.stderr, a.placementWait, func(ctx context.Context) ([]reconcile.Change, error) {
		var accumulated []reconcile.Change
		for {
			read = &denyRead{table: a.families, pod: a.pod, configMap: a.configMap}
			pending = false
			made, err := reconcile.Apply(ctx, conn, a.stores, options)
			if !pending {
				return append(accumulated, made...), err
			}
			if failed := outcomeOf(nil, err); len(failed.failure) > 0 {
				return append(accumulated, made...), err
			}
			made = slices.DeleteFunc(made, func(change reconcile.Change) bool {
				return change.Owed != "" || change.Held
			})
			accumulated = append(accumulated, made...)
			if err := a.retireGrants(ctx, &conn, probed); err != nil {
				return accumulated, err
			}
		}
	})
	var printErr error
	for _, change := range changes {
		if _, printErr = fmt.Fprintln(a.stdout, change.String()); printErr != nil {
			break
		}
	}
	printOutputError(a.stderr, a.program, "the changes it made", printErr)
	for _, change := range changes {
		if change.Owing == reconcile.OwedAdmissionRefused {
			stderrf(a.stderr, "%s: makes nothing of stream %s: %s\n", a.program, change.Stream, change.Owed)
		}
	}
	err = requestError(ctx, err)
	a.printFindings(err)
	ended := outcomeOf(changes, err)
	if noGenerations != nil {
		stderrf(a.stderr, "%s: %v\n", a.program, noGenerations)
		ended.failure = append(ended.failure, noGenerations)
	}
	code := 0
	if len(ended.failure) > 0 || len(ended.missing) > 0 || ended.denied || len(ended.refused) > 0 && !a.pod.hold {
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
		stderrf(a.stderr, "%s: %v; %s\n", a.program, err, copiedRepair(a.pod.repair, missing.Bucket))
		return
	}
	stderrf(a.stderr, "%s: %v\n", a.program, err)
}

func copiedRepair(repair, bucket string) string {
	switch {
	case repair == "":
		return bus.CopiedBucketRepair
	case bucket == topology.RoleClaimBucket:
		return "make it again, empty, with the held `envoy-infra buckets recreate envoy_roles`, inside its writer hold"
	case repair == "create":
		return "make it with plain `envoy-infra buckets create`, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets"
	}
	return "restore it from a backup with the held `envoy-infra buckets restore`, inside its writer hold: no plain create makes a copied bucket on this hub"
}
