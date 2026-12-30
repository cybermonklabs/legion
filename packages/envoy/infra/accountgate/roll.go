package accountgate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natsproof"
	"github.com/sjawhar/envoy/topology"
)

const settleBound = time.Minute

var errSettleBound = errors.New("its controller has not observed its last change within a minute")

func (g gate) name() string {
	return fmt.Sprintf("the StatefulSet %s/%s", g.request.Namespace, g.request.StatefulSet)
}

func (g gate) hub(ctx context.Context) (*appsv1.StatefulSet, error) {
	hub, err := g.client.AppsV1().StatefulSets(g.request.Namespace).Get(ctx, g.request.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", g.name(), kubeclient.WithoutAddress(err))
	}
	return hub, nil
}

func (g gate) settled(ctx context.Context) (hub *appsv1.StatefulSet, err error) {
	bounded, cancel := g.clock.WithTimeoutCause(ctx, settleBound, fmt.Errorf("%s: %w", g.name(), errSettleBound))
	defer cancel()
	err = g.until(bounded, func() (_ bool, err error) {
		hub, err = g.hub(bounded)
		return err == nil && hub.Status.ObservedGeneration == hub.Generation, err
	})
	return hub, err
}

func passedOf(hub *appsv1.StatefulSet) Passed {
	return Passed{UID: string(hub.UID), Generation: hub.Generation}
}

type server struct {
	name          string
	held, returns bool
}

func (g gate) lacking(ctx context.Context, hub *appsv1.StatefulSet) ([]server, error) {
	var lacking []server
	first, count := kubeclient.DeclaredRange(hub)
	for i, name := range kubeclient.DeclaredServers(hub.Name, first, count) {
		pod, err := g.client.CoreV1().Pods(hub.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("the pod %s/%s: %w", hub.Namespace, name, kubeclient.WithoutAddress(err))
		}
		if err != nil || pod.Labels[appsv1.ControllerRevisionHashLabelKey] != hub.Status.UpdateRevision {
			lacking = append(lacking, server{name: name, held: i < g.request.RollPartition, returns: err != nil && getsTemplate(hub, i)})
		}
	}
	return lacking, nil
}

func getsTemplate(hub *appsv1.StatefulSet, place int) bool {
	if hub.Status.CurrentRevision == hub.Status.UpdateRevision {
		return true
	}
	rolling := hub.Spec.UpdateStrategy.RollingUpdate
	return rolling != nil && rolling.Partition != nil && place >= int(*rolling.Partition)
}

func (g gate) halted(ctx context.Context, hub *appsv1.StatefulSet, lacking []server) error {
	if err := withdraw(ctx, g.proofs); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	entry, err := g.entryStops(ctx, hub)
	if err != nil {
		return err
	}
	free := slices.DeleteFunc(slices.Clone(lacking), func(s server) bool { return s.held || entry })
	if len(free) > 0 {
		return fmt.Errorf("%s: %s lack its pod template, and neither the stack's setting of the roll nor an entry of the ConfigMap %s holds them, so their accounts cannot be compared", g.name(), namesOf(free), topology.LackingServers)
	}
	by := "The stack's setting of the roll"
	if slices.ContainsFunc(lacking, func(s server) bool { return !s.held }) {
		by = "An entry of the ConfigMap " + topology.LackingServers
	}
	g.say(fmt.Sprintf("%s holds these servers, which lack the pod template of %s: %s. So no accounts were compared, and the key "+natsproof.LayoutKey+" is gone until a later deploy finds the template on each server.", by, g.name(), namesOf(lacking)))
	return nil
}

func namesOf(servers []server) string {
	names := make([]string, len(servers))
	for i, server := range servers {
		names[i] = server.name
	}
	return strings.Join(names, ", ")
}

func (g gate) entryStops(ctx context.Context, hub *appsv1.StatefulSet) (bool, error) {
	held, err := g.client.CoreV1().ConfigMaps(hub.Namespace).Get(ctx, topology.LackingServers, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the ConfigMap %s/%s: %w", hub.Namespace, topology.LackingServers, kubeclient.WithoutAddress(err))
	}
	first, count := kubeclient.DeclaredRange(hub)
	reasons, unread := topology.StopsRestarts(held.Data, kubeclient.DeclaredServers(hub.Name, first, count))
	return len(reasons) > 0 || unread != nil, nil
}
