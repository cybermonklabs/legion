package main

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_AZURE_RERANK_ENDPOINT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "http://example.com"}, "DISPATCH_AZURE_RERANK_ENDPOINT")
		rows := map[string]string{
			"DISPATCH_RERANKER": "azure", "DISPATCH_RERANK_TIMEOUT": "1s", "DISPATCH_AZURE_RERANK_DEPLOYMENT": "example-rerank",
			"DISPATCH_AZURE_TENANT_ID": "a1b2c3d4-aaaa-bbbb-cccc-112233445566", "DISPATCH_AZURE_CLIENT_ID": "a1b2c3d4-aaaa-bbbb-cccc-112233445577",
			"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/run/oidc/token",
		}
		// Plain HTTP reaches a Service by its name alone: an IP address, with or without a zone, is
		// refused, also where the zone ends in .svc.cluster.local.
		for _, endpoint := range []string{
			"http://[fe80::1%25x.svc.cluster.local]/",
			"http://[fd00::1]/",
			"http://10.0.0.7/",
			"http://10.0.0.7%25x.svc.cluster.local/",
		} {
			rows["DISPATCH_AZURE_RERANK_ENDPOINT"] = endpoint
			refusedWith(t, rows, "DISPATCH_AZURE_RERANK_ENDPOINT")
		}
		for _, endpoint := range []string{
			"http://rerank.ns.svc.cluster.local/",
			"https://example-rerank.services.ai.azure.com",
			"https://10.0.0.7/",
		} {
			rows["DISPATCH_AZURE_RERANK_ENDPOINT"] = endpoint
			if got := resolveWith(t, rows).Reranker; got.Client == nil {
				t.Errorf("DISPATCH_AZURE_RERANK_ENDPOINT=%s selects %+v, want the Azure reranker", endpoint, got)
			}
		}
	},
	"DISPATCH_AZURE_RERANK_DEPLOYMENT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com"}, "DISPATCH_AZURE_RERANK_DEPLOYMENT")
	},
	"DISPATCH_RERANK_TIMEOUT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANK_TIMEOUT": "500ms"}, "DISPATCH_RERANKER")
	},
	"DISPATCH_RERANK_EVERY_SEARCH": func(t *testing.T) {
		for _, value := range []string{"on", "off"} {
			refusedWith(t, map[string]string{"DISPATCH_RERANK_EVERY_SEARCH": value}, "DISPATCH_RERANKER is required when a reranker setting is set")
		}
		rows := map[string]string{
			"DISPATCH_RERANKER": "azure", "DISPATCH_RERANK_TIMEOUT": "1s",
			"DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com", "DISPATCH_AZURE_RERANK_DEPLOYMENT": "example-rerank",
			"DISPATCH_AZURE_TENANT_ID": "a1b2c3d4-aaaa-bbbb-cccc-112233445566", "DISPATCH_AZURE_CLIENT_ID": "a1b2c3d4-aaaa-bbbb-cccc-112233445577",
			"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/run/oidc/token",
		}
		for value, every := range map[string]bool{"": false, "off": false, "on": true} {
			rows["DISPATCH_RERANK_EVERY_SEARCH"] = value
			if got := resolveWith(t, rows).Reranker; got.Client == nil || got.EverySearch != every {
				t.Errorf("DISPATCH_RERANK_EVERY_SEARCH=%q selects %+v, want the Azure reranker with EverySearch %t", value, got, every)
			}
		}
		for _, value := range []string{"ON", " on", "1", "true", "yes"} {
			rows["DISPATCH_RERANK_EVERY_SEARCH"] = value
			refusedWith(t, rows, `DISPATCH_RERANK_EVERY_SEARCH="`+value+`" (expected on or off)`)
		}
	},
})

func TestRerankerSettingsAndCredentials(t *testing.T) {
	t.Parallel()
	if got := resolveWith(t, nil).Reranker; got.Client != nil || got.Timeout != 0 {
		t.Fatal("unset reranker must be disabled")
	}
	rows := map[string]string{
		"DISPATCH_RERANKER": "azure", "DISPATCH_RERANK_TIMEOUT": "500ms",
		"DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com", "DISPATCH_AZURE_RERANK_DEPLOYMENT": "example-rerank",
	}
	refusedWith(t, rows, "DISPATCH_RERANKER=azure needs the keyless Azure sign-in ("+azureKeylessNames+")")
	keyed := map[string]string{
		"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example.com",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000", "DISPATCH_AZURE_EMBED_KEY": "an-embedding-key",
	}
	if got := resolveWith(t, keyed).Embedder; got.Place != embed.PlaceAzure {
		t.Fatalf("control: the embedding key alone configures %+v, want the azure embedder", got)
	}
	maps.Copy(keyed, rows)
	refusedWith(t, keyed, "DISPATCH_RERANKER=azure needs the keyless Azure sign-in ("+azureKeylessNames+")")
	rows["DISPATCH_AZURE_TENANT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445566"
	refusedWith(t, rows, "DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
	rows["DISPATCH_AZURE_CLIENT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445577"
	rows["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"] = "/run/oidc/token"
	if got := resolveWith(t, rows).Reranker; got.Client == nil || got.Timeout != 500*time.Millisecond {
		t.Fatal("complete Azure reranker must select a client with its configured bound")
	}
}
