package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/topologyrecord"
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
	configMap      func(topologyrecord.Name) topologyrecord.ConfigMap
	families       familyTable
}

func (a applyRun) run(ctx context.Context, conn *nats.Conn, probed <-chan error) int {
	shown, evidence, err := probe(ctx, conn, probed)
	if err != nil {
		stderrf(a.stderr, "%s: exits without acting: %v\n", a.program, err)
		return 1
	}
	if shown != a.pod.expect {
		stderrf(a.stderr, "%s: exits without acting: the probe shows the %s (%s), and the pod input expects the %s\n", a.program, shown, evidence, a.pod.expect)
		return 1
	}
	var record *topologyrecord.Run
	var noGenerations error
	if a.pod.report != nil {
		run := topologyrecord.NewRun(a.configMap(*a.pod.report))
		record = &run
		var hold *topologyrecord.JobHold
		switch {
		case len(a.pod.generations) > 0:
			hold = &topologyrecord.JobHold{Hold: a.pod.holdValue, RunID: record.ID, Generations: map[string]int64{}}
			for _, each := range a.pod.generations {
				hold.Generations[each.deployment] = each.value
			}
		case a.pod.generationsDue:
			noGenerations = fmt.Errorf("%s names no auth-service Deployment, so the run writes no %s", generationsEnv, topologyrecord.JobHoldKey)
		}
		digest, err := ListingDigest()
		if err == nil {
			err = record.Start(ctx, digest, hold)
		}
		if err != nil {
			stderrf(a.stderr, "%s: write the record %s: %v\n", a.program, a.pod.report, err)
			return 1
		}
	}
	read := &denyRead{table: a.families, pod: a.pod, configMap: a.configMap}
	options := reconcile.Options{Hold: a.pod.hold, BeforeCut: a.pod.expect == preCut, Admit: read.admit}
	changes, err := applyWhileMomentary(ctx, a.clock, a.stderr, a.placementWait, func(ctx context.Context) ([]reconcile.Change, error) {
		return reconcile.Apply(ctx, conn, a.stores, options)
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
	ended := topologyrecord.OutcomeOf(changes, err)
	if noGenerations != nil {
		stderrf(a.stderr, "%s: %v\n", a.program, noGenerations)
		ended.Failures = append(ended.Failures, noGenerations)
	}
	code := 0
	if len(ended.Failures) > 0 || len(ended.MissingBuckets) > 0 || ended.Denied || len(ended.Refused) > 0 && !a.pod.hold {
		code = 1
	}
	if record != nil {
		superseded, err := record.End(context.WithoutCancel(ctx), ended)
		switch {
		case err != nil:
			stderrf(a.stderr, "%s: write the result %s to the record %s: %v\n", a.program, ended.Result(), a.pod.report, err)
			code = 1
		case superseded:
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
