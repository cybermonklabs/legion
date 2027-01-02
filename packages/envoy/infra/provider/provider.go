package provider

import (
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/host"
)

var downloadURL = "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}"

func New() (p.Provider, error) {
	prov, err := infer.NewProviderBuilder().
		WithNamespace("sjawhar").
		WithDisplayName("Envoy infrastructure").
		WithRepository("https://github.com/cybermonklabs/legion").
		WithLicense("Apache-2.0").
		WithPluginDownloadURL(downloadURL).
		WithGoImportPath("github.com/sjawhar/envoy/infra/sdk/go/envoyinfra").
		WithComponents(
			infer.ComponentF(host.NewListener),
			infer.ComponentF(aws.NewNatsService),
			infer.ComponentF(aws.NewWebhookIntake),
			infer.ComponentF(aws.NewWebhookListener),
			infer.ComponentF(aws.NewDispatch),
			infer.ComponentF(aws.NewSecretsBroker),
			infer.ComponentF(aws.NewEventStore),
			infer.ComponentF(aws.NewRoleService),
			infer.ComponentF(aws.NewFanout),
			infer.ComponentF(aws.NewEnvoyLogin),
			infer.ComponentF(aws.NewReadService),
			infer.ComponentF(gcp.NewNatsHub),
			infer.ComponentF(gcp.NewClusteredNatsHub),
			infer.ComponentF(gcp.NewDispatch),
			infer.ComponentF(gcp.NewEventStore),
			infer.ComponentF(gcp.NewWebhookIntake),
			infer.ComponentF(gcp.NewFanout),
			infer.ComponentF(gcp.NewEnvoyLogin),
		).
		WithFunctions(
			infer.Function(&DeclaredGraphDigest{}),
		).
		WithResources(infer.Resource(&Gate{}), infer.Resource(&AccountGate{})).
		Build()
	if err != nil {
		return p.Provider{}, err
	}
	return refuseFractionalIntegers(spreadKnownLists(prov)), nil
}

func unechoed(failures []p.CheckFailure) []p.CheckFailure {
	for i := range failures {
		failures[i].Property = ""
	}
	return failures
}
