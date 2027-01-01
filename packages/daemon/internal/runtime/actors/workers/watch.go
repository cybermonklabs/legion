package workers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// Events is the part of the actor runtime that Watch and ReadCrashes tell.
type Events interface {
	WorkerGone(ctx context.Context, podUID, node string) error
	ActorCrashed(ctx context.Context, uid, reason string, at time.Time) error
}

// Watch tells events of each worker pod in namespaces that ends, once the kubelet reports each of
// its containers terminated, or is deleted, and of each node that is deleted, until ctx ends. It
// lists and watches the pods and the nodes, and calls WorkerGone for each event apart from the
// watch, so a slow recovery holds up no other event.
func Watch(ctx context.Context, kube kubernetes.Interface, namespaces []string, events Events, log *slog.Logger) error {
	if len(namespaces) == 0 {
		return errors.New("the watch names no worker namespace")
	}
	var calls sync.WaitGroup
	gone := func(podUID, node string) {
		calls.Go(func() {
			if err := events.WorkerGone(ctx, podUID, node); err != nil && ctx.Err() == nil {
				log.Warn("actor workers: the recovery after the loss of a worker failed", "pod", podUID, "node", node, "error", err)
			}
		})
	}
	factories := make([]informers.SharedInformerFactory, 0, len(namespaces)+1)
	for _, namespace := range namespaces {
		factory := informers.NewSharedInformerFactoryWithOptions(kube, 0, informers.WithNamespace(namespace))
		if _, err := factory.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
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
				gone(string(pod.UID), "")
			},
			DeleteFunc: func(obj any) {
				if pod, ok := tombstone(obj).(*corev1.Pod); ok {
					gone(string(pod.UID), "")
				}
			},
		}); err != nil {
			return fmt.Errorf("watch the worker pods of %s: %w", namespace, err)
		}
		factories = append(factories, factory)
	}
	nodes := informers.NewSharedInformerFactory(kube, 0)
	if _, err := nodes.Core().V1().Nodes().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			if node, ok := tombstone(obj).(*corev1.Node); ok {
				gone("", node.Name)
			}
		},
	}); err != nil {
		return fmt.Errorf("watch the nodes: %w", err)
	}
	factories = append(factories, nodes)
	for _, factory := range factories {
		factory.Start(ctx.Done())
	}
	<-ctx.Done()
	for _, factory := range factories {
		factory.Shutdown()
	}
	calls.Wait()
	return nil
}

func tombstone(obj any) any {
	if gone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		return gone.Obj
	}
	return obj
}
