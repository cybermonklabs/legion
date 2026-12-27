package writerhold

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/infra/authreplicas"
	"github.com/sjawhar/envoy/infra/barrierread"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const countedAuthGrace = 240 * time.Second

type authRelease struct{ barrierread.Release }

func (r authRelease) Compare(ctx context.Context, base, head string) (authreplicas.CompareStatus, error) {
	status, err := r.Release.Compare(ctx, base, head)
	return authreplicas.CompareStatus(status), err
}

func openAuthBuilds(_ context.Context, h HubFlags, input string) (authreplicas.Reader, authreplicas.Release, error) {
	resolved, err := h.resolveAuthRoutes(input)
	if err != nil {
		return authreplicas.Reader{}, nil, err
	}
	return authreplicas.Reader{Deployments: resolved.deployments(input), MaxGrace: countedAuthGrace}, authRelease{barrierread.NewRelease()}, nil
}

func readBarrierDeny(ctx context.Context, h HubFlags, floor string) error {
	resolved, err := h.resolveAuthRoutes(authFloorInput, authServicesInput)
	if err != nil {
		return err
	}
	ordinary := resolved.targets[resolved.indices[authFloorInput][0]]
	if ordinary.Deployment == unreadableAuthService {
		return fmt.Errorf("wait:%s: --%s names the auth service whose pods no reader here reads, so no deny of %s is shown", unreadableAuthService, authDeploymentFlag, topology.NotificationsBarrier)
	}
	denied, err := AuthDenies{
		Deployments: resolved.deployments(authServicesInput),
		Parse:       natsgrant.ParseDeniedFamilies, Interval: natsgrant.DeniedFamiliesRecordInterval,
	}.Read(ctx)
	if err != nil {
		return err
	}
	if len(denied.Undenied([]string{topology.NotificationsBarrier})) > 0 {
		return fmt.Errorf("the auth services' denied families read %q, which does not show the deny of %s", denied, topology.NotificationsBarrier)
	}
	source, err := barrierread.OpenKubectl(ctx, routes.Target{Context: ordinary.Context, Namespace: h.Namespace, StatefulSet: h.StatefulSet, Kubectl: "kubectl"})
	if err != nil {
		return err
	}
	_, err = barrierread.Read(ctx, source, barrierread.NewRelease(), barrierread.Inputs{
		Namespace: h.Namespace, HubConfigMap: h.ConfigMap, HubStatefulSet: h.StatefulSet,
		AuthDeployment: h.AuthDeployment, AuthFloor: floor,
	})
	return err
}
