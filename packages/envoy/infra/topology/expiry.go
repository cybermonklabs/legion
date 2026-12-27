package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
)

type grantRetirement struct {
	commandStarted time.Time
}

func (r grantRetirement) deadline() time.Time {
	return r.commandStarted.Add(natsgrant.UserLife + contracts.ClockSkewBound)
}

func livePodInput(ctx context.Context, conn *nats.Conn, pod podInput, families familyTable, configMap func(configMapName) configMaps, program string, stdout io.Writer) (podInput, error) {
	if !pod.denied.ownRelease {
		return pod, nil
	}
	if !conn.IsConnected() || conn.ConnectedServerVersion() == "" {
		return podInput{}, errors.New("own-release needs a live connection that shows whether the hub is clustered")
	}
	if conn.ConnectedClusterName() != "" {
		return podInput{}, errors.New("own-release is refused on a clustered hub; use the cluster's deny read-back")
	}
	pod.denied.families = families.deniedNames()
	read := &denyRead{table: families, pod: pod, configMap: configMap}
	if _, err := read.staticUsers(ctx); err != nil {
		return podInput{}, err
	}
	if err := read.layout(ctx); err != nil {
		return podInput{}, err
	}
	_, err := fmt.Fprintf(stdout, "%s: own-release setup=%s auth-conf=%s denied-families=%s\n", program, pod.setup, pod.authConfFile, strings.Join(pod.denied.families, ","))
	return pod, err
}

func (a applyRun) checkGrant(ctx context.Context, conn *nats.Conn, probed <-chan error) error {
	shown, evidence, err := probe(ctx, conn, probed)
	if err != nil {
		return err
	}
	if shown != a.pod.expect {
		return fmt.Errorf("the probe shows the %s (%s), and the pod input expects the %s", shown, evidence, a.pod.expect)
	}
	return nil
}

func (a *applyRun) awaitCaptureRetirement(ctx context.Context, conn **nats.Conn, probed <-chan error) error {
	added, err := reconcile.AddedCaptures(ctx, *conn, a.stores, reconcile.Options{Hold: a.pod.hold, BeforeCut: a.pod.expect == preCut})
	if err != nil {
		return err
	}
	read := &denyRead{table: a.families, pod: a.pod, configMap: a.configMap}
	if !slices.ContainsFunc(added, func(capture reconcile.Capture) bool {
		return len(gatedBy(capture.Subjects)) > 0 && read.admit(ctx, capture.Stream, capture.Subjects) == nil
	}) {
		return nil
	}
	return a.retireGrants(ctx, conn, probed)
}

func (a *applyRun) retireGrants(ctx context.Context, conn **nats.Conn, probed <-chan error) error {
	until := a.retirement.deadline()
	remaining := until.Sub(a.clock.Now())
	if remaining <= 0 {
		stderrf(a.stdout, "%s: old grants retired; retirement deadline %s\n", a.program, until.Format(time.RFC3339Nano))
		return nil
	}
	stderrf(a.stderr, "%s: waiting %s for old grants to expire before protected capture\n", a.program, remaining)
	stderrf(a.stderr, "%s: old-grant retirement deadline %s from the command's start\n", a.program, until.Format(time.RFC3339Nano))
	(*conn).Close()
	if err := a.clock.Sleep(ctx, remaining); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.clock.Now().Before(until) {
		return errors.New("the clock is before the old-grant retirement deadline after the wait")
	}
	fresh, pod, stores, err := a.redial(ctx)
	if err != nil {
		return fmt.Errorf("connect after old-grant retirement: %w", err)
	}
	*conn, a.pod, a.stores = fresh, pod, stores
	return a.checkGrant(ctx, fresh, probed)
}
