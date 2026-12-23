// Package provider builds the envoy-infra plugin: its schema metadata and the components it serves.
package provider

import (
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/host"
)

var downloadURL = "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}"

// New returns the envoy-infra provider serving every component the plugin registers, refusing a
// fractional number in any integer input before a component decodes it (refuseFractionalIntegers).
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
			infer.ComponentF(aws.NewWebhookListener),
			infer.ComponentF(aws.NewDispatch),
			infer.ComponentF(aws.NewSecretsBroker),
			infer.ComponentF(aws.NewEventStore),
			infer.ComponentF(gcp.NewNatsHub),
			infer.ComponentF(gcp.NewClusteredNatsHub),
			infer.ComponentF(gcp.NewDispatch),
			infer.ComponentF(gcp.NewEventStore),
		).
		Build()
	if err != nil {
		return p.Provider{}, err
	}
	return refuseFractionalIntegers(prov), nil
}
