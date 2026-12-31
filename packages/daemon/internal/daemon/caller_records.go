package daemon

import (
	"fmt"
	"log/slog"

	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const callerRecordsKey = "runtime.kubernetes.caller_records"

// callerRecordClient reaches the cluster where the records live.
type callerRecordClient func(config.CallerRecordsConfig) (kubernetes.Interface, error)

// callerRecordsClient reaches the records through the block's kubeconfig and context, or through the
// daemon's own in-cluster credentials where the block names no kubeconfig: the daemon runs in the
// cluster where the model gateway reads the records, while its pods may run in another cluster
// that runtime.kubernetes.kubeconfig names.
func callerRecordsClient(block config.CallerRecordsConfig) (kubernetes.Interface, error) {
	rc, err := restConfigOf(block.Kubeconfig, block.Context, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(rc)
}

// callerRecordsOf is the keeper of the caller records cfg configures, or nil where cfg configures
// none, so the daemon writes no record and runs as it did before records.
func callerRecordsOf(cfg config.Config, rt runtime.Runtime, classes callerrecord.Classes, client callerRecordClient, log *slog.Logger) (*callerrecord.Keeper, error) {
	if cfg.Runtime.Name != "kubernetes" || cfg.Runtime.Kubernetes == nil || cfg.Runtime.Kubernetes.CallerRecords == nil {
		return nil, nil
	}
	block := *cfg.Runtime.Kubernetes.CallerRecords
	source, ok := rt.(runtime.CallerSource)
	if !ok {
		return nil, fmt.Errorf("%s is set, but the runtime %T tells no caller a record can name", callerRecordsKey, rt)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	kube, err := client(block)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", callerRecordsKey, err)
	}
	writer, err := callerrecord.NewWriter(kube, block.Namespace, project)
	if err != nil {
		return nil, err
	}
	return callerrecord.New(callerrecord.Options{Writer: writer, Source: source, Classes: classes, Log: log})
}
