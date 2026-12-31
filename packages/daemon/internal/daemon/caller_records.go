package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const callerRecordsKey = "caller_records"

// The records client's rate and request bound, the Sandbox runtime's own: the first pass after the
// setting is turned on, and a release that replaces every pod, send a few requests for each pod,
// which client-go's default of 5 a second would spread over minutes, and a request with no bound
// could hold the keeper's one goroutine for good.
const (
	callerRecordsQPS     = 50
	callerRecordsBurst   = 100
	callerRecordsTimeout = 30 * time.Second
)

// callerRecordsSweepBound bounds the boot's one sweep of the project's records where caller_records
// is unset.
const callerRecordsSweepBound = 30 * time.Second

// The lines of the boot's sweep, one for each sweep: what it deleted, or why it deleted nothing.
const (
	sweptLine           = "caller records: caller_records is unset, so the boot deleted the records the project left"
	sweepUnreachedLine  = "caller records: caller_records is unset, and the boot could not reach the records with the daemon's in-cluster credentials, so it swept none; delete any the project left by hand (docs/kubernetes/configuration.md, Caller records)"
	sweepUndeployedLine = "caller records: caller_records is unset, and the records are not deployed for this daemon (no records namespace, or no grant), so there is no record to sweep"
	sweepFailedLine     = "caller records: caller_records is unset, and the boot's one sweep of the records the project left failed; it does not try again, so delete any that remain by hand (docs/kubernetes/configuration.md, Caller records)"
)

// callerRecordClient reaches the cluster where the records live.
type callerRecordClient func(config.CallerRecordsConfig) (kubernetes.Interface, error)

// callerRecordsRESTConfig reaches the records through kubeconfig and kubeContext, or through the
// daemon's own in-cluster credentials where kubeconfig is empty, at the records client's rate and
// request bound.
func callerRecordsRESTConfig(kubeconfig, kubeContext string) (*rest.Config, error) {
	rc, err := restConfigOf(kubeconfig, kubeContext, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	rc.QPS, rc.Burst, rc.Timeout = callerRecordsQPS, callerRecordsBurst, callerRecordsTimeout
	return rc, nil
}

// callerRecordsClient reaches the records through the block's kubeconfig and context, or through the
// daemon's own in-cluster credentials where the block names no kubeconfig: the daemon runs in the
// cluster where the model gateway reads the records, while its pods may run in another cluster
// that runtime.kubernetes.kubeconfig names.
func callerRecordsClient(block config.CallerRecordsConfig) (kubernetes.Interface, error) {
	rc, err := callerRecordsRESTConfig(block.Kubeconfig, block.Context)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(rc)
}

// inClusterCallerRecordsClient reaches the records with the daemon's own in-cluster credentials, the
// identity that wrote them unless the block named a kubeconfig.
func inClusterCallerRecordsClient() (kubernetes.Interface, error) {
	return callerRecordsClient(config.CallerRecordsConfig{})
}

// callerRecordsOf is the keeper of the caller records cfg configures, or nil where cfg configures
// none, so the daemon writes no record. It decides by the block alone and by whether rt tells the
// daemon its callers (runtime.CallerSource), whichever runtime that is.
func callerRecordsOf(cfg config.Config, rt runtime.Runtime, classes callerrecord.Classes, client callerRecordClient, log *slog.Logger) (*callerrecord.Keeper, error) {
	if cfg.CallerRecords == nil {
		return nil, nil
	}
	block := *cfg.CallerRecords
	source, ok := rt.(runtime.CallerSource)
	if !ok {
		return nil, fmt.Errorf("%s is set, but the runtime %T tells the daemon no caller a record can name", callerRecordsKey, rt)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	kube, err := client(block)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", callerRecordsKey, err)
	}
	writer, err := callerrecord.NewWriter(kube, project)
	if err != nil {
		return nil, err
	}
	return callerrecord.New(callerrecord.Options{Writer: writer, Source: source, Classes: classes, Log: log})
}

// sweepCallerRecordsAtBoot deletes, once and in the background, the records the project left where
// cfg sets no caller_records block and rt is a runtime whose callers get records. A daemon that
// wrote records and then lost the setting would otherwise leave them in place, and the gateway
// reads a record before the mark, so a pod whose issue left P0 would keep its high class until the
// pod ended. The sweep reaches the records with client, within callerRecordsSweepBound, and logs one
// Info line: the count it deleted, or why it could not sweep; it never tries again, and a sweep that
// finds no record logs nothing. It returns a channel closed once the sweep has ended, or nil where
// it runs none.
func sweepCallerRecordsAtBoot(ctx context.Context, cfg config.Config, rt runtime.Runtime, client func() (kubernetes.Interface, error), log *slog.Logger) <-chan struct{} {
	if cfg.CallerRecords != nil {
		return nil
	}
	if _, ok := rt.(runtime.CallerSource); !ok {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sweeping, cancel := context.WithTimeout(ctx, callerRecordsSweepBound)
		defer cancel()
		sweepCallerRecords(sweeping, cfg.Project, client, log)
	}()
	return done
}

func sweepCallerRecords(ctx context.Context, dispatchProject string, client func() (kubernetes.Interface, error), log *slog.Logger) {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		log.Info(sweepFailedLine, "project", dispatchProject, "error", err)
		return
	}
	kube, err := client()
	if err != nil {
		log.Info(sweepUnreachedLine, "project", project, "error", err)
		return
	}
	writer, err := callerrecord.NewWriter(kube, project)
	if err != nil {
		log.Info(sweepFailedLine, "project", project, "error", err)
		return
	}
	deleted, err := writer.Sweep(ctx)
	switch {
	case err != nil && callerrecord.NotDeployed(err):
		log.Info(sweepUndeployedLine, "project", project, "namespace", callerrecord.Namespace, "error", err)
	case err != nil:
		log.Info(sweepFailedLine, "project", project, "namespace", callerrecord.Namespace, "deleted", deleted, "error", err)
	case deleted > 0:
		log.Info(sweptLine, "project", project, "namespace", callerrecord.Namespace, "deleted", deleted)
	}
}
