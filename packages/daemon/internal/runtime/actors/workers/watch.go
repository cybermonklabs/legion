package workers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	listersv1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
)

// Events is the part of the actor runtime that Watch and ReadCrashes tell.
type Events interface {
	WorkerGone(ctx context.Context, loss actors.WorkerLoss) error
	SweepWorkers(ctx context.Context, look func(actors.Worker) (actors.WorkerLoss, bool)) error
	ActorCrashed(ctx context.Context, uid, reason string, at time.Time) error
}

// Watch tells events of each worker pod in namespaces that ends, once the kubelet reports each of
// its containers terminated, or is deleted, and of each node that is deleted, until ctx ends. A pod
// loss carries the pod's UID and, when its object shows each container terminated, when the last
// finished; a node loss carries the node's name and UID. Watch lists and watches the pods and the
// nodes, and calls WorkerGone for each event apart from the watch, so a slow recovery holds up no
// other event. Once its caches hold each pod and node, it calls SweepWorkers once, with a look
// that answers from those caches whether a recorded worker's pod or node went.
func Watch(ctx context.Context, kube kubernetes.Interface, namespaces []string, events Events, log *slog.Logger) error {
	if len(namespaces) == 0 {
		return errors.New("the watch names no worker namespace")
	}
	var calls sync.WaitGroup
	gone := func(loss actors.WorkerLoss) {
		calls.Go(func() {
			if err := events.WorkerGone(ctx, loss); err != nil && ctx.Err() == nil {
				log.Warn("actor workers: the recovery after the loss of a worker failed", "pod", loss.PodUID, "node", loss.Node, "nodeUID", loss.NodeUID, "error", err)
			}
		})
	}
	podLoss := func(pod *corev1.Pod) actors.WorkerLoss {
		loss := actors.WorkerLoss{PodUID: string(pod.UID)}
		if finished, ended := Terminated(pod); ended {
			loss.Finished = finished
		}
		return loss
	}
	factories := make([]informers.SharedInformerFactory, 0, len(namespaces)+1)
	pods := map[string]listersv1.PodLister{}
	var synced []cache.InformerSynced
	for _, namespace := range namespaces {
		factory := informers.NewSharedInformerFactoryWithOptions(kube, 0, informers.WithNamespace(namespace))
		informer := factory.Core().V1().Pods()
		if _, err := informer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
			UpdateFunc: func(before, after any) {
				pod, ok := after.(*corev1.Pod)
				if !ok {
					return
				}
				if _, ended := Terminated(pod); !ended {
					return
				}
				if old, ok := before.(*corev1.Pod); ok {
					if _, was := Terminated(old); was {
						return
					}
				}
				gone(podLoss(pod))
			},
			DeleteFunc: func(obj any) {
				if pod, ok := tombstone(obj).(*corev1.Pod); ok {
					gone(podLoss(pod))
				}
			},
		}); err != nil {
			return fmt.Errorf("watch the worker pods of %s: %w", namespace, err)
		}
		pods[namespace] = informer.Lister()
		synced = append(synced, informer.Informer().HasSynced)
		factories = append(factories, factory)
	}
	nodeFactory := informers.NewSharedInformerFactory(kube, 0)
	nodeInformer := nodeFactory.Core().V1().Nodes()
	if _, err := nodeInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			if node, ok := tombstone(obj).(*corev1.Node); ok {
				gone(actors.WorkerLoss{Node: node.Name, NodeUID: string(node.UID)})
			}
		},
	}); err != nil {
		return fmt.Errorf("watch the nodes: %w", err)
	}
	nodes := nodeInformer.Lister()
	synced = append(synced, nodeInformer.Informer().HasSynced)
	factories = append(factories, nodeFactory)
	for _, factory := range factories {
		factory.Start(ctx.Done())
	}
	calls.Go(func() {
		if !cache.WaitForCacheSync(ctx.Done(), synced...) {
			return
		}
		look := func(worker actors.Worker) (actors.WorkerLoss, bool) {
			return lookGone(pods, nodes, worker)
		}
		if err := events.SweepWorkers(ctx, look); err != nil && ctx.Err() == nil {
			log.Warn("actor workers: the sweep of the workers that went while no daemon watched them failed", "error", err)
		}
	})
	<-ctx.Done()
	for _, factory := range factories {
		factory.Shutdown()
	}
	calls.Wait()
	return nil
}

func lookGone(pods map[string]listersv1.PodLister, nodes listersv1.NodeLister, worker actors.Worker) (actors.WorkerLoss, bool) {
	if lister, watched := pods[worker.Namespace]; watched && worker.Pod != "" && worker.PodUID != "" {
		pod, err := lister.Pods(worker.Namespace).Get(worker.Pod)
		switch {
		case apierrors.IsNotFound(err) || err == nil && string(pod.UID) != worker.PodUID:
			return actors.WorkerLoss{PodUID: worker.PodUID}, true
		case err == nil:
			if finished, ended := Terminated(pod); ended {
				return actors.WorkerLoss{PodUID: worker.PodUID, Finished: finished}, true
			}
		}
	}
	if worker.Node != "" && worker.NodeUID != "" {
		node, err := nodes.Get(worker.Node)
		if apierrors.IsNotFound(err) || err == nil && string(node.UID) != worker.NodeUID {
			return actors.WorkerLoss{Node: worker.Node, NodeUID: worker.NodeUID}, true
		}
	}
	return actors.WorkerLoss{}, false
}

func tombstone(obj any) any {
	if gone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		return gone.Obj
	}
	return obj
}
