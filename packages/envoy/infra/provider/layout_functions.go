package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/pulumi/pulumi-go-provider/infer"
	"k8s.io/apimachinery/pkg/api/validate/content"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/infra/layoutstep"
	"github.com/sjawhar/envoy/natslayout"
)

type ReadLayoutStep struct{}

type ReadLayoutStepArgs struct {
	Kubeconfig      string `pulumi:"kubeconfig" provider:"secret"`
	Namespace       string `pulumi:"namespace"`
	StatefulSetName string `pulumi:"statefulSetName"`
	HoldID          string `pulumi:"holdId,optional"`
	LastAppliedStep string `pulumi:"lastAppliedStep,optional"`
}

type ReadLayoutStepResult struct {
	Step string `pulumi:"step"`
}

func (*ReadLayoutStep) Annotate(a infer.Annotator) {
	a.SetToken("index", "readLayoutStep")
}

func (*ReadLayoutStep) Invoke(ctx context.Context, req infer.FunctionRequest[ReadLayoutStepArgs]) (infer.FunctionResponse[ReadLayoutStepResult], error) {
	input := req.Input
	if len(content.IsDNS1123Label(input.Namespace)) != 0 {
		return infer.FunctionResponse[ReadLayoutStepResult]{}, errors.New("namespace must be a Kubernetes namespace name")
	}
	if len(content.IsDNS1123Subdomain(input.StatefulSetName)) != 0 {
		return infer.FunctionResponse[ReadLayoutStepResult]{}, errors.New("statefulSetName must be a Kubernetes StatefulSet name")
	}
	if _, err := layoutstep.ParseStep(input.LastAppliedStep); err != nil {
		return infer.FunctionResponse[ReadLayoutStepResult]{}, fmt.Errorf("lastAppliedStep: %w", err)
	}
	client, err := kubeclient.Open(input.Kubeconfig)
	if err != nil {
		return infer.FunctionResponse[ReadLayoutStepResult]{}, err
	}
	step, err := layoutstep.Read(ctx, client, input.Namespace, input.StatefulSetName, input.HoldID, input.LastAppliedStep)
	if err != nil {
		return infer.FunctionResponse[ReadLayoutStepResult]{}, err
	}
	name := string(step)
	if step == natslayout.StepNone {
		name = "none"
	}
	return infer.FunctionResponse[ReadLayoutStepResult]{Output: ReadLayoutStepResult{Step: name}}, nil
}

type DeclaredGraphDigest struct{}

type DeclaredGraphDigestArgs struct {
	AuthConf string `pulumi:"authConf" provider:"secret"`
}

type DeclaredGraphDigestResult struct {
	Digest string `pulumi:"digest"`
}

func (*DeclaredGraphDigest) Annotate(a infer.Annotator) {
	a.SetToken("index", "declaredGraphDigest")
}

func (*DeclaredGraphDigest) Invoke(_ context.Context, req infer.FunctionRequest[DeclaredGraphDigestArgs]) (infer.FunctionResponse[DeclaredGraphDigestResult], error) {
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(req.Input.AuthConf))
	if err != nil {
		return infer.FunctionResponse[DeclaredGraphDigestResult]{}, fmt.Errorf("authConf: %w", err)
	}
	return infer.FunctionResponse[DeclaredGraphDigestResult]{Output: DeclaredGraphDigestResult{Digest: digest}}, nil
}
