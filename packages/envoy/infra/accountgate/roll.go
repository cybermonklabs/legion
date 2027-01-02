package accountgate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	settleBound = time.Minute
	rollBound   = core.NATSDeploymentWait
	rollMinutes = int64(rollBound / time.Minute)

	refreshFirst = "Run `pulumi refresh --target` with the URN of this StatefulSet, which `pulumi stack --show-urns` lists, and then deploy again"
)

var (
	errSettleBound = errors.New("no look within a minute has found that its controller has observed its last change")
	errRollBound   = fmt.Errorf("in %d minutes, no look has found that its servers are those that it declares, each with its pod template, so no accounts were compared. The proof of them is gone, and the next deploy compares", rollMinutes)
	errNotAsGiven  = errors.New("is not as this deploy gave it")
)

func (g gate) name() string {
	return fmt.Sprintf("the StatefulSet %s/%s", g.request.Namespace, g.request.StatefulSet)
}

func (g gate) hub(ctx context.Context) (*appsv1.StatefulSet, error) {
	hub, err := kubeclient.StatefulSet(ctx, g.client, g.request.Namespace, g.request.StatefulSet)
	if err != nil {
		return nil, err
	}
	file, err := hubfile.ConfigMapOf(hub.Spec.Template.Spec)
	if err != nil {
		return nil, fmt.Errorf("the file of %s: %w", g.name(), err)
	}
	if file != g.request.FileConfigMap {
		return nil, fmt.Errorf("%s %w: its pod template names the ConfigMap %q, and this deploy's is %q. "+refreshFirst, g.name(), errNotAsGiven, file, g.request.FileConfigMap)
	}
	if values := hub.Annotations[ChartValuesAnnotation]; values != g.request.ChartValues {
		return nil, fmt.Errorf("%s %w: its annotation %s is %q, and this deploy's is %q. "+refreshFirst, g.name(), errNotAsGiven, ChartValuesAnnotation, values, g.request.ChartValues)
	}
	return hub, nil
}

func (g gate) settled(ctx context.Context) (hub *appsv1.StatefulSet, err error) {
	bounded, cancel := g.clock.WithTimeoutCause(ctx, settleBound, errSettleBound)
	defer cancel()
	err = g.until(bounded, func() (_ bool, err error) {
		hub, err = g.hub(bounded)
		return err == nil && hub.Status.ObservedGeneration == hub.Generation, err
	})
	if errors.Is(err, errSettleBound) {
		err = fmt.Errorf("%s: %w", g.name(), err)
	}
	return hub, err
}

func (g gate) passed(hub *appsv1.StatefulSet, run string) Passed {
	passed := Passed{UID: string(hub.UID), Generation: hub.Generation, Run: run}
	if g.request.Stores != nil {
		passed.Stores = *g.request.Stores
	}
	return passed
}

type lack int

const (
	comesBack lack = iota
	rolls
	reverts
	lags
)

type server struct {
	name  string
	place int
	lack  lack
}

func (s server) awaited() bool { return s.lack == comesBack || s.lack == rolls }

func (s server) onlyIfDue() bool { return s.lack == comesBack || s.lack == reverts }

func (g gate) lacking(ctx context.Context, hub *appsv1.StatefulSet) ([]server, error) {
	var lacking []server
	first, count := kubeclient.DeclaredRange(hub)
	for i, name := range kubeclient.DeclaredServers(hub.Name, first, count) {
		pod, err := g.client.CoreV1().Pods(hub.Namespace).Get(ctx, name, metav1.GetOptions{})
		away := apierrors.IsNotFound(err)
		if err != nil && !away {
			return nil, fmt.Errorf("the pod %s/%s: %w", hub.Namespace, name, kubeclient.WithoutAddress(err))
		}
		s := server{name: name, place: i}
		has := !away && pod.Labels[appsv1.ControllerRevisionHashLabelKey] == hub.Status.UpdateRevision
		switch gets := startsWithTemplate(hub, i); {
		case has && gets:
			continue
		case has:
			s.lack = reverts
		case gets && away:
			s.lack = comesBack
		case gets && (inRoll(hub, i) || pod.DeletionTimestamp != nil):
			s.lack = rolls
		default:
			s.lack = lags
		}
		lacking = append(lacking, s)
	}
	return lacking, nil
}

func startsWithTemplate(hub *appsv1.StatefulSet, place int) bool {
	return hub.Status.CurrentRevision == hub.Status.UpdateRevision || onDelete(hub) || inRoll(hub, place)
}

func inRoll(hub *appsv1.StatefulSet, place int) bool {
	rolling := hub.Spec.UpdateStrategy.RollingUpdate
	return !onDelete(hub) && (rolling == nil || rolling.Partition == nil || place >= int(*rolling.Partition))
}

func onDelete(hub *appsv1.StatefulSet) bool {
	return hub.Spec.UpdateStrategy.Type == appsv1.OnDeleteStatefulSetStrategyType
}

type look struct {
	hub                  *appsv1.StatefulSet
	awaited, held, stuck []server
	byEntry              bool
}

func (g gate) look(ctx context.Context) (l look, err error) {
	if l.hub, err = g.hub(ctx); err != nil {
		return look{}, err
	}
	lacking, err := g.lacking(ctx, l.hub)
	if err != nil {
		return look{}, err
	}
	for _, s := range lacking {
		switch {
		case s.awaited():
			l.awaited = append(l.awaited, s)
		case s.place < g.request.RollPartition:
			l.held = append(l.held, s)
		default:
			l.stuck = append(l.stuck, s)
		}
	}
	if len(l.stuck) == 0 {
		return l, nil
	}
	if l.byEntry, err = g.entryStops(ctx, l.hub); err != nil {
		return look{}, err
	}
	if l.byEntry {
		l.held, l.stuck = slices.Concat(l.held, l.stuck), nil
	}
	return l, nil
}

func (l look) waits() bool {
	switch {
	case l.hub.Status.ObservedGeneration != l.hub.Generation:
		return true
	case len(l.stuck) > 0:
		return false
	case len(l.awaited) > 0:
		return true
	}
	return len(l.held) == 0 && statusGap(l.hub) != ""
}

func (l look) problem() string {
	gap := statusGap(l.hub)
	if len(l.awaited)+len(l.stuck) == 0 {
		return gap
	}
	lack := namesOf(slices.Concat(l.stuck, l.awaited)) + " lack its pod template"
	if gap == "" {
		return lack
	}
	return lack + ", and " + gap
}

func (g gate) rolled(ctx context.Context) (hub *appsv1.StatefulSet, held bool, err error) {
	bounded, cancel := g.clock.WithTimeoutCause(ctx, rollBound, errRollBound)
	defer cancel()
	var last look
	problem := "no look at its servers has succeeded"
	var saidProblem, saidFailure sync.Once
	sayOnce := func(said *sync.Once, why string) {
		said.Do(func() {
			g.say(fmt.Sprintf("The deploy waits, %d minutes at most, for %s: %s.", rollMinutes, g.name(), why))
		})
	}
	err = g.until(bounded, func() (bool, error) {
		now, err := g.look(bounded)
		if err != nil {
			if passing(err) && bounded.Err() == nil {
				sayOnce(&saidFailure, "a look at its servers failed, and others follow: "+err.Error())
			}
			return false, err
		}
		if problem = now.problem(); problem != "" && now.waits() {
			sayOnce(&saidProblem, problem)
		}
		last = now
		return !now.waits(), nil
	})
	if errors.Is(err, errRollBound) {
		err = fmt.Errorf("%s: %s: %w", g.name(), problem, err)
	}
	if err != nil {
		return nil, false, err
	}
	if len(last.stuck) > 0 {
		return nil, false, fmt.Errorf("%s: %s lack its pod template, or would lose it in a restart, and neither the stack's setting of the roll nor an entry of the ConfigMap %s holds them, so their accounts cannot be compared", g.name(), namesOf(last.stuck), topology.LackingServers)
	}
	if len(last.held) == 0 {
		return last.hub, false, nil
	}
	by := "The stack's setting of the roll"
	if last.byEntry {
		by = "An entry of the ConfigMap " + topology.LackingServers
	}
	g.say(fmt.Sprintf("%s holds these servers, which lack the pod template of %s, or would lose it in a restart: %s. So no accounts were compared, and the key "+natsproof.LayoutKey+" is gone until a later deploy finds that each server has the template and keeps it in a restart.", by, g.name(), namesOf(last.held)))
	return nil, true, nil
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
