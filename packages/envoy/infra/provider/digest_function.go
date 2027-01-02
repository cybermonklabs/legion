package provider

import (
	"context"
	"fmt"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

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
