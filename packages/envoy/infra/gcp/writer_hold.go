package gcp

import (
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const skipAwaitAnnotation = "pulumi.com/skipAwait"

var heldReplacementStrategy = dispatchStrategy{strategyType: dispatchStrategyRecreate}

func heldReplacement(meta *metav1.ObjectMetaArgs) dispatchStrategy {
	meta.Annotations = pulumi.StringMap{skipAwaitAnnotation: pulumi.String("true")}
	return heldReplacementStrategy
}
