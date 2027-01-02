package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/workers"
)

const actorWorkersKey = "runtime.actors.workers"

type actorWorkers struct {
	kube         kubernetes.Interface
	namespaces   []string
	subscription string
	proof        workers.Proof
	pubsub       []option.ClientOption
}

func readActorWorkers(block *config.ActorWorkers) (*actorWorkers, error) {
	if block == nil {
		return nil, nil
	}
	rc, _, err := restConfigOf(block.Kubeconfig, block.Context, actorWorkersKey)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: the client of its cluster: %w", actorWorkersKey, err)
	}
	return &actorWorkers{
		kube: kube, namespaces: slices.Clone(block.Namespaces), subscription: block.CrashSubscription,
		proof: workers.Proof{Kube: kube, Instances: workers.ComputeInstances()},
	}, nil
}

func (w *actorWorkers) run(ctx context.Context, events workers.Events, log *slog.Logger) {
	go func() {
		if err := workers.Watch(ctx, w.kube, w.namespaces, events, log); err != nil {
			log.Error("actor workers: the watch of the worker pods and nodes did not start", "error", err)
		}
	}()
	if w.subscription == "" {
		return
	}
	go func() {
		service, err := pubsub.NewService(ctx, w.pubsub...)
		if err != nil {
			log.Error("actor workers: the Pub/Sub client of the crash events could not be made", "subscription", w.subscription, "error", err)
			return
		}
		workers.ReadCrashes(ctx, service, w.subscription, events, log)
	}()
}
