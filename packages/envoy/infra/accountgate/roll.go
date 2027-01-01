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

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	settleBound = time.Minute
	rollBound   = 10 * time.Minute
)

var (
	errSettleBound = errors.New("its controller has not observed its last change within a minute")
	errRollBound   = errors.New("after ten minutes, no look has found that its servers are those that it declares, each with its pod template, so no accounts were compared. The proofs of them are gone, and the next deploy compares")
	errAnotherFile = errors.New("has another file than this deploy gave it")
)

func (g gate) name() string {
	return fmt.Sprintf("the StatefulSet %s/%s", g.request.Namespace, g.request.StatefulSet)
}

func (g gate) hub(ctx context.Context) (*appsv1.StatefulSet, error) {
	hub, err := g.client.AppsV1().StatefulSets(g.request.Namespace).Get(ctx, g.request.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", g.name(), kubeclient.WithoutAddress(err))
	}
	file, err := hubfile.ConfigMapOf(hub.Spec.Template.Spec)
	if err != nil {
		return nil, fmt.Errorf("the file of %s: %w", g.name(), err)
	}
	if file != g.request.FileConfigMap {
		return nil, fmt.Errorf("%s %w: its pod template names the ConfigMap %q, and this deploy's is %q. Run `pulumi refresh --target` with the URN of this StatefulSet, which `pulumi stack --show-urns` lists, and then deploy again", g.name(), errAnotherFile, file, g.request.FileConfigMap)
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

func (g gate) passed(hub *appsv1.StatefulSet) Passed {
	passed := Passed{UID: string(hub.UID), Generation: hub.Generation}
	if g.request.Stores != nil {
		passed.Stores = *g.request.Stores
	}
	return passed
}

type server struct {
	name                  string
	held, gets, onlyIfDue bool
}

func (g gate) lacking(ctx context.Context, hub *appsv1.StatefulSet) ([]server, error) {
	var lacking []server
	first, count := kubeclient.DeclaredRange(hub)
	for i, name := range kubeclient.DeclaredServers(hub.Name, first, count) {
		pod, err := g.client.CoreV1().Pods(hub.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("the pod %s/%s: %w", hub.Namespace, name, kubeclient.WithoutAddress(err))
		}
		away, gets := err != nil, getsTemplate(hub, i)
		has := !away && pod.Labels[appsv1.ControllerRevisionHashLabelKey] == hub.Status.UpdateRevision
		if !has || !gets {
			lacking = append(lacking, server{name: name, held: i < g.request.RollPartition, gets: gets, onlyIfDue: has || away && gets})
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

type look struct {
	hub           *appsv1.StatefulSet
	lacking, free []server
}

func (g gate) look(ctx context.Context) (l look, err error) {
	if l.hub, err = g.hub(ctx); err != nil {
		return look{}, err
	}
	if l.lacking, err = g.lacking(ctx, l.hub); err != nil {
		return look{}, err
	}
	free := slices.DeleteFunc(slices.Clone(l.lacking), func(s server) bool { return s.held })
	if len(free) == 0 {
		return l, nil
	}
	entry, err := g.entryStops(ctx, l.hub)
	if err != nil {
		return look{}, err
	}
	if !entry {
		l.free = free
	}
	return l, nil
}

func (l look) waits() bool {
	switch {
	case l.hub.Status.ObservedGeneration != l.hub.Generation:
		return true
	case len(l.free) > 0:
		return len(l.stuck()) == 0
	}
	return len(l.lacking) == 0 && statusGap(l.hub) != ""
}

func (l look) problem() string {
	gap := statusGap(l.hub)
	if len(l.free) == 0 {
		return gap
	}
	lack := namesOf(l.free) + " lack its pod template"
	if gap == "" {
		return lack
	}
	return lack + ", and " + gap
}

func (l look) stuck() []server {
	return slices.DeleteFunc(slices.Clone(l.free), func(s server) bool { return s.gets })
}

func (g gate) rolled(ctx context.Context) (hub *appsv1.StatefulSet, held bool, err error) {
	bounded, cancel := g.clock.WithTimeoutCause(ctx, rollBound, errRollBound)
	defer cancel()
	var last look
	var refused error
	problem, said := "no look at its servers has succeeded", false
	err = g.until(bounded, func() (bool, error) {
		now, err := g.look(bounded)
		if bounded.Err() == nil {
			refused = err
		}
		if err != nil {
			return false, err
		}
		if problem = now.problem(); problem != "" && now.waits() && !said {
			said = true
			g.say(fmt.Sprintf("The deploy waits, ten minutes at most, for %s: %s.", g.name(), problem))
		}
		last = now
		return !now.waits(), nil
	})
	if errors.Is(err, errRollBound) {
		if refused != nil {
			problem += ". The last look failed: " + refused.Error()
		}
		return nil, false, fmt.Errorf("%s: %w: %s", g.name(), err, problem)
	}
	if err != nil {
		return nil, false, err
	}
	if len(last.free) > 0 {
		return nil, false, fmt.Errorf("%s: %s lack its pod template, or would lose it in a restart, and neither the stack's setting of the roll nor an entry of the ConfigMap %s holds them, so their accounts cannot be compared", g.name(), namesOf(last.stuck()), topology.LackingServers)
	}
	if len(last.lacking) == 0 {
		return last.hub, false, nil
	}
	by := "The stack's setting of the roll"
	if slices.ContainsFunc(last.lacking, func(s server) bool { return !s.held }) {
		by = "An entry of the ConfigMap " + topology.LackingServers
	}
	g.say(fmt.Sprintf("%s holds these servers, which lack the pod template of %s, or would lose it in a restart: %s. So no accounts were compared, and the key "+natsproof.LayoutKey+" is gone until a later deploy finds the template on each server.", by, g.name(), namesOf(last.lacking)))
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
