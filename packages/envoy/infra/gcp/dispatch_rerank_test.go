package gcp

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
)

func TestDispatchRerankerRequiresFederationAndCompleteInputs(t *testing.T) {
	endpoint := pulumi.String("https://example.com")
	deployment := pulumi.String("example-rerank")
	timeout := "500ms"
	zero, past := "0s", RerankTimeoutBound.String()
	for _, tc := range []struct {
		name string
		args DispatchArgs
		want string
	}{
		{"deployment without endpoint", DispatchArgs{AzureRerankDeployment: deployment}, "azureRerankEndpoint"},
		{"every search without endpoint", DispatchArgs{RerankEverySearch: pulumi.BoolRef(false)}, "azureRerankEndpoint is required when rerankEverySearch is set"},
		{"endpoint without deployment", DispatchArgs{AzureRerankEndpoint: endpoint}, "azureRerankDeployment"},
		{"endpoint without timeout", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment}, "rerankTimeout"},
		{"nonpositive timeout", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment, RerankTimeout: &zero}, "rerankTimeout"},
		{"timeout the server refuses at boot", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment, RerankTimeout: &past,
			AzureTenantId: pulumi.String("example-tenant"), AzureClientId: pulumi.String("example-client")}, "rerankTimeout"},
		{"no federation", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment, RerankTimeout: &timeout}, "azureTenantId"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := newDispatchAzure(&tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want refusal naming %s", err, tc.want)
			}
		})
	}
	args := DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment, RerankTimeout: &timeout,
		AzureTenantId: pulumi.String("example-tenant"), AzureClientId: pulumi.String("example-client")}
	azure, err := newDispatchAzure(&args)
	if err != nil || !azure.keyless || azure.embedder || azure.rerankTimeout.String() != timeout {
		t.Fatalf("reranker should use shared federation without enabling embedding: %+v, %v", azure, err)
	}
}

func TestTheRerankTimeoutBoundIsTheServersOwn(t *testing.T) {
	if RerankTimeoutBound != searchkit.SearchStatementBound {
		t.Fatalf("the component bounds rerankTimeout at %s and the server bounds DISPATCH_RERANK_TIMEOUT at %s: a stack this component takes would stop that server at boot",
			RerankTimeoutBound, searchkit.SearchStatementBound)
	}
}
