package daemon

import (
	"fmt"
	"log/slog"

	"k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/packages/daemon/internal/callerrecord"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const callerRecordsKey = "caller_records"

// callerRecordsClient refuses a kubeconfig user that runs a credential command (exec or
// auth-provider): client-go runs that command without the request's context, so a cancelled
// request stays blocked until the command exits, and a pass could outlive callerrecord's
// one-minute bound on a pass.
func callerRecordsClient(cfg config.Config) (kubernetes.Interface, error) {
	if cfg.Runtime.Name != "kubernetes" {
		return nil, fmt.Errorf("%s is set, but the runtime %s tells the daemon no caller a record can list", callerRecordsKey, cfg.Runtime.Name)
	}
	block := *cfg.CallerRecords
	rc, err := restConfigOf(block.Kubeconfig, block.Context, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	command := ""
	switch {
	case rc.ExecProvider != nil:
		command = "exec"
	case rc.AuthProvider != nil:
		command = "auth-provider"
	}
	if command != "" {
		return nil, fmt.Errorf("%s.kubeconfig %s: its user runs a credential command (%s), and client-go does not end that command when a request ends, "+
			"so a request for the caller record could last longer than the one-minute limit of a pass; "+
			"the user must give a token, a token file or a client certificate", callerRecordsKey, block.Kubeconfig, command)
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
