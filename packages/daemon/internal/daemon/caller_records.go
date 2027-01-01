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

// callerRecordsClient refuses two kinds of kubeconfig user. It reads the user from the kubeconfig
// file, not from the rest.Config, because client-go leaves exec and auth-provider out of the
// rest.Config for a server that is not https. An exec user runs a credential command, and
// client-go runs that command without the request's context, so a cancelled request stays blocked
// until the command exits, and a pass could outlive callerrecord's one-minute bound on a pass. An
// auth-provider user names an in-process plugin, and client-go does not make a plugin end its work
// when a request ends: its own oidc plugin refreshes a token with context.Background and an
// http.Client with no timeout.
func callerRecordsClient(cfg config.Config) (kubernetes.Interface, error) {
	if cfg.Runtime.Name != "kubernetes" {
		return nil, fmt.Errorf("%s is set, but the runtime %s tells the daemon no caller a record can list", callerRecordsKey, cfg.Runtime.Name)
	}
	block := *cfg.CallerRecords
	rc, user, err := restConfigOf(block.Kubeconfig, block.Context, callerRecordsKey)
	if err != nil {
		return nil, err
	}
	switch {
	case user != nil && user.Exec != nil:
		return nil, fmt.Errorf("%s.kubeconfig %s: its user is an exec user, which runs a credential command, and client-go does not end that command when a request ends, "+
			"so a request for the caller record could last longer than the one-minute limit of a pass", callerRecordsKey, block.Kubeconfig)
	case user != nil && user.AuthProvider != nil:
		return nil, fmt.Errorf("%s.kubeconfig %s: its user is an auth-provider user (%s), and client-go does not make an auth-provider plugin end its work when a request ends, "+
			"so a request for the caller record could last longer than the one-minute limit of a pass", callerRecordsKey, block.Kubeconfig, user.AuthProvider.Name)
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
