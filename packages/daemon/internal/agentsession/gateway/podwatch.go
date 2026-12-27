package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/watch"
)

// PodFinalStateRecorder stores the final object of a deleted pod; only the fencer login may.
type PodFinalStateRecorder interface {
	RecordFinalState(context.Context, string, json.RawMessage) error
}

func recordPodEvent(ctx context.Context, recorder PodFinalStateRecorder, ev watch.Event) error {
	if ev.Type != watch.Deleted {
		return nil
	}
	pod, ok := ev.Object.(*corev1.Pod)
	if !ok || pod == nil || pod.UID == "" {
		return fmt.Errorf("deleted pod event has no pod UID")
	}
	body, err := json.Marshal(pod)
	if err != nil {
		return fmt.Errorf("encode deleted pod: %w", err)
	}
	return recorder.RecordFinalState(ctx, string(pod.UID), body)
}

func consumePodEvents(ctx context.Context, recorder PodFinalStateRecorder, events watch.Interface) error {
	defer events.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events.ResultChan():
			if !ok {
				return errors.New("pod watch closed")
			}
			if ev.Type == watch.Error {
				return fmt.Errorf("pod watch returned an error: %v", ev.Object)
			}
			if err := recordPodEvent(ctx, recorder, ev); err != nil {
				return err
			}
		}
	}
}

func consumePodWatch(ctx context.Context, recorder PodFinalStateRecorder, events watch.Interface, version string) (string, error) {
	defer events.Stop()
	for {
		select {
		case <-ctx.Done():
			return version, ctx.Err()
		case ev, ok := <-events.ResultChan():
			if !ok {
				return version, errors.New("pod watch closed")
			}
			if ev.Type == watch.Error {
				return version, apierrors.FromObject(ev.Object)
			}
			object, err := meta.Accessor(ev.Object)
			if err != nil || object.GetResourceVersion() == "" {
				return version, errors.New("pod watch event has no resource version")
			}
			if err := recordPodEvent(ctx, recorder, ev); err != nil {
				return version, err
			}
			version = object.GetResourceVersion()
		}
	}
}

// WatchPodDeletions records the final object of every pod this namespace deletes, so a later
// verify_pod_deleted has the evidence the log asks for. It only watches; it deletes nothing.
func WatchPodDeletions(ctx context.Context, open func(context.Context, string) (watch.Interface, error), recorder PodFinalStateRecorder, retry time.Duration) error {
	if retry <= 0 {
		return errors.New("pod watch retry must be positive")
	}
	var version string
	for {
		stream, err := open(ctx, version)
		if err == nil {
			version, err = consumePodWatch(ctx, recorder, stream, version)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
			return fmt.Errorf("pod watch resource version %q expired: %w", version, err)
		}
		slog.Warn("pod watch interrupted", "error", err)
		timer := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
