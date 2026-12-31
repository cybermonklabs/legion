package daemon

import (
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

// The records client's rate and request bound, the Sandbox runtime's own: a release that replaces
// every pod wakes many passes in a row, which client-go's default of 5 requests a second would
// spread over minutes, and a request with no bound could hold the keeper's one goroutine for good.
const (
	callerRecordsQPS     = 50
	callerRecordsBurst   = 100
	callerRecordsTimeout = 30 * time.Second
)

// callerRecordClient reaches the cluster where the record lives.
type callerRecordClient func(config.CallerRecordsConfig) (kubernetes.Interface, error)

// callerRecordsRESTConfig reaches the record through kubeconfig and kubeContext, or through the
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

// callerRecordsClient reaches the record through the block's kubeconfig and context, or through the
// daemon's own in-cluster credentials where the block names no kubeconfig: the daemon runs in the
// cluster where the model gateway reads the record, while its pods may run in another cluster
// that runtime.kubernetes.kubeconfig names.
func callerRecordsClient(block config.CallerRecordsConfig) (kubernetes.Interface, error) {
	rc, err := callerRecordsRESTConfig(block.Kubeconfig, block.Context)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(rc)
}

// callerRecordsOf is the keeper of the caller record cfg configures, or nil where cfg configures
// none, so the daemon reads and writes no record. It decides by the block alone and by whether rt
// tells the daemon its callers (runtime.CallerSource), whichever runtime that is.
func callerRecordsOf(cfg config.Config, rt runtime.Runtime, classes callerrecord.Classes, client callerRecordClient, log *slog.Logger) (*callerrecord.Keeper, error) {
	if cfg.CallerRecords == nil {
		return nil, nil
	}
	block := *cfg.CallerRecords
	source, ok := rt.(runtime.CallerSource)
	if !ok {
		return nil, fmt.Errorf("%s is set, but the runtime %T tells the daemon no caller a record can list", callerRecordsKey, rt)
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
