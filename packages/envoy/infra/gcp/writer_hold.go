package gcp

import (
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// skipAwaitAnnotation is pulumi-kubernetes' annotation that makes an apply register an object
// without waiting for it to become ready.
const skipAwaitAnnotation = "pulumi.com/skipAwait"

// heldReplacement is the update rule of a Deployment whose pods create JetStream consumers (the
// clustered hub's session listener, and Dispatch's app and listener) while the component's
// replaceUnderHold input is set, for the replacement an operator runs under the writer hold, which
// refuses every NATS client but its own: the Recreate strategy, at any replica count, so every old
// pod has stopped before a new one starts, where a rolling update would keep an old pod serving
// beside a new one that cannot become ready under the hold; and skipAwaitAnnotation on the
// Deployment's own metadata, so the apply does not wait for that readiness, and the operator's
// check of the running pods, not the apply, shows the replacement. It preserves meta's existing
// annotations, including the app's timeoutSecondsAnnotation. The pod template is untouched, so
// the rule rolls no pod by itself.
// meta.Annotations must be nil or a caller-owned pulumi.StringMap; the map is updated in place.
func heldReplacement(meta *metav1.ObjectMetaArgs) dispatchStrategy {
	annotations, ok := meta.Annotations.(pulumi.StringMap)
	if !ok && meta.Annotations != nil {
		panic("heldReplacement requires nil annotations or a caller-owned pulumi.StringMap")
	}
	if annotations == nil {
		annotations = pulumi.StringMap{}
	}
	annotations[skipAwaitAnnotation] = pulumi.String("true")
	meta.Annotations = annotations
	return dispatchStrategy{strategyType: dispatchStrategyRecreate}
}
