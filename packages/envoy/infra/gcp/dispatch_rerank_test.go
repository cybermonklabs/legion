package gcp

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func TestDispatchRerankerRequiresFederationAndCompleteInputs(t *testing.T) {
	endpoint := pulumi.String("https://example.com")
	deployment := pulumi.String("example-rerank")
	timeout := "500ms"
	zero := "0s"
	for _, tc := range []struct {
		name string
		args DispatchArgs
		want string
	}{
		{"deployment without endpoint", DispatchArgs{AzureRerankDeployment: deployment}, "azureRerankEndpoint"},
		{"endpoint without deployment", DispatchArgs{AzureRerankEndpoint: endpoint}, "azureRerankDeployment"},
		{"endpoint without timeout", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment}, "rerankTimeout"},
		{"nonpositive timeout", DispatchArgs{AzureRerankEndpoint: endpoint, AzureRerankDeployment: deployment, RerankTimeout: &zero}, "rerankTimeout"},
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
