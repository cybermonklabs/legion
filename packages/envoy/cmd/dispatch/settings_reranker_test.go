package main

import (
	"testing"
	"time"
)

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_RERANKER": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "500ms", "DISPATCH_TEST_HOOKS": "1"}, "DISPATCH_RERANKER must be azure or unset")
	},
	"DISPATCH_AZURE_RERANK_ENDPOINT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "http://example.com"}, "DISPATCH_AZURE_RERANK_ENDPOINT")
	},
	"DISPATCH_AZURE_RERANK_DEPLOYMENT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com"}, "DISPATCH_AZURE_RERANK_DEPLOYMENT")
	},
	"DISPATCH_RERANK_TIMEOUT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANK_TIMEOUT": "500ms"}, "DISPATCH_RERANKER")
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
	rows["DISPATCH_AZURE_TENANT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445566"
	refusedWith(t, rows, "DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
	rows["DISPATCH_AZURE_CLIENT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445577"
	rows["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"] = "/run/oidc/token"
	if got := resolveWith(t, rows).Reranker; got.Client == nil || got.Timeout != 500*time.Millisecond {
		t.Fatal("complete Azure reranker must select a client with its configured bound")
	}
}
