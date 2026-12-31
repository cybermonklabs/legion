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

const callerRecordsKey = "caller_records"

func callerRecordsClient(cfg config.Config) (kubernetes.Interface, error) {
	if cfg.Runtime.Name != "kubernetes" {
		return nil, fmt.Errorf("%s is set, but the runtime %s tells the daemon no caller a record can list", callerRecordsKey, cfg.Runtime.Name)
	}
	block := *cfg.CallerRecords
	rc, err := restConfigOf(block.Kubeconfig, block.Context, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", callerRecordsKey, err)
	}
	return kube, nil
}

func callerRecordsOf(cfg config.Config, rt runtime.Runtime, classes callerrecord.Classes, kube kubernetes.Interface, log *slog.Logger) (*callerrecord.Keeper, error) {
	if cfg.CallerRecords == nil {
		return nil, nil
	}
	source, ok := rt.(runtime.CallerSource)
	if !ok {
		return nil, fmt.Errorf("%s is set, but the runtime %T tells the daemon no caller a record can list", callerRecordsKey, rt)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	writer, err := callerrecord.NewWriter(kube, project)
	if err != nil {
		return nil, err
	}
	return callerrecord.New(callerrecord.Options{Writer: writer, Source: source, Issuer: cfg.CallerRecords.Issuer, Classes: classes, Log: log})
}
