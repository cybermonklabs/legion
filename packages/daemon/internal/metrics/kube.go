package metrics

import (
	"context"
	"slices"
	"time"
)

type KubePurpose string
type KubeTrigger string

const (
	KubeLaunch           KubePurpose = "launch"
	KubeRelease          KubePurpose = "release"
	KubeReconcile        KubePurpose = "reconcile"
	KubeCredential       KubePurpose = "credential"
	KubeHello            KubePurpose = "hello"
	KubeProbe            KubePurpose = "probe"
	KubeTriggerLaunch    KubeTrigger = "launch"
	KubeTriggerPodChange KubeTrigger = "pod_change"
	KubeTriggerClock     KubeTrigger = "clock"
)

type kubeContextKey struct{}
type kubeContext struct {
	purpose KubePurpose
	trigger KubeTrigger
}

func WithKubePurpose(ctx context.Context, p KubePurpose, t KubeTrigger) context.Context {
	return context.WithValue(ctx, kubeContextKey{}, kubeContext{purpose: p, trigger: t})
}

func KubePurposeOf(ctx context.Context) (KubePurpose, KubeTrigger, bool) {
	v, ok := ctx.Value(kubeContextKey{}).(kubeContext)
	return v.purpose, v.trigger, ok
}

func (r *Registry) KubeRequest(p KubePurpose, t KubeTrigger, verb KubeVerb, resource KubeResource, code int, took time.Duration) {
	if r == nil || r.registry == nil {
		return
	}
	v := r.families["legion_kube_requests_total"]
	if !slices.Contains(v.family.Labels[0].Values, string(p)) {
		r.refuseLabel("purpose", string(p))
		return
	}
	if !slices.Contains(v.family.Labels[1].Values, string(verb)) {
		r.refuseLabel("verb", string(verb))
		return
	}
	if !slices.Contains(v.family.Labels[2].Values, string(t)) {
		r.refuseLabel("trigger", string(t))
		return
	}
	if !slices.Contains(v.family.Labels[3].Values, string(resource)) {
		resource = KubeOther
	}
	status := kubeStatus(code)
	v.counter.WithLabelValues(string(p), string(verb), string(t), string(resource), status).Inc()
	r.families["legion_kube_request_duration_seconds"].histogram.WithLabelValues(string(p), string(verb), string(resource)).Observe(took.Seconds())
}
