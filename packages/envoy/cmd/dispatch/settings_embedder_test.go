package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_EMBEDDER": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Embedder.Place != embed.PlaceBedrock {
			t.Errorf("unset: Embedder.Place = %q, want bedrock", boot.Embedder.Place)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_EMBEDDER": "bedrock"}); boot.Embedder.Place != embed.PlaceBedrock {
			t.Errorf("bedrock: Embedder.Place = %q", boot.Embedder.Place)
		}
		refusedWith(t, map[string]string{"DISPATCH_EMBEDDER": "cohere"}, `DISPATCH_EMBEDDER="cohere" (expected bedrock or azure)`)
		// The place newEmbedder builds: Azure's client, named by the endpoint's host.
		if embedder := azureEmbedderFor(t, nil); !strings.HasPrefix(embedder.Identity(), "azure:") {
			t.Errorf("DISPATCH_EMBEDDER=azure built %s, want an Azure identity", embedder.Identity())
		}
	},
	"DISPATCH_AZURE_EMBED_ENDPOINT": func(t *testing.T) {
		boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": " https://Embed.Example/models/ "}))
		if boot.Embedder.AzureEndpoint != "https://Embed.Example/models/" {
			t.Errorf("AzureEndpoint = %q, want the trimmed URL", boot.Embedder.AzureEndpoint)
		}
		if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "https://Embed.Example/models/"}); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
			t.Errorf("Identity() = %q, want the endpoint's host", embedder.Identity())
		}
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": ""}), "DISPATCH_AZURE_EMBED_ENDPOINT is required")
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "http://embed.example/models"}), "DISPATCH_AZURE_EMBED_ENDPOINT=")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"}, "DISPATCH_AZURE_EMBED_ENDPOINT set, but DISPATCH_EMBEDDER is unset")
	},
	"DISPATCH_AZURE_EMBED_DEPLOYMENT": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(nil)); boot.Embedder.AzureDeployment != "embed-v-4-0" {
			t.Errorf("unset: AzureDeployment = %q, want embed-v-4-0", boot.Embedder.AzureDeployment)
		}
		if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_DEPLOYMENT": " cohere-embed "}); embedder.Identity() != "azure:embed.example/cohere-embed" {
			t.Errorf("Identity() = %q, want the trimmed deployment", embedder.Identity())
		}
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_DEPLOYMENT": "cohere-embed"}, "DISPATCH_AZURE_EMBED_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset")
	},
	"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": func(t *testing.T) {
		// Unset: no hedge client, so a query's second call goes to the primary's deployment.
		boot := resolveWith(t, azureEmbedEnvironment(nil))
		if hedge := newQueryHedge(boot.Embedder, azureEmbedderFor(t, nil)); boot.Embedder.AzureHedgeDeployment != "" || hedge != nil {
			t.Errorf("unset: AzureHedgeDeployment = %q and the hedge client %v, want none", boot.Embedder.AzureHedgeDeployment, hedge)
		}
		hedgedEnvironment := map[string]string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": " eval-embed-v-4-0 "}
		boot = resolveWith(t, azureEmbedEnvironment(hedgedEnvironment))
		if boot.Embedder.AzureHedgeDeployment != "eval-embed-v-4-0" {
			t.Errorf("AzureHedgeDeployment = %q, want the trimmed deployment", boot.Embedder.AzureHedgeDeployment)
		}
		primary := azureEmbedderFor(t, hedgedEnvironment)
		hedge := newQueryHedge(boot.Embedder, primary)
		if hedge == nil {
			t.Fatal("newQueryHedge built no hedge client with DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT set")
		}
		if hedge.Identity() != "azure:embed.example/eval-embed-v-4-0" || primary.Identity() != "azure:embed.example/embed-v-4-0" {
			t.Errorf("the primary names %q and the hedge client %q, want embed-v-4-0 and eval-embed-v-4-0 on the endpoint's host", primary.Identity(), hedge.Identity())
		}
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "eval-embed-v-4-0"}, "DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset")
		refusedWith(t, map[string]string{"DISPATCH_EMBEDDER": "bedrock", "DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "eval-embed-v-4-0"}, "DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT set, but DISPATCH_EMBEDDER is bedrock")
	},
	"DISPATCH_EMBED_KEEP_WARM_INTERVAL": func(t *testing.T) {
		for raw, want := range map[string]time.Duration{"": 0, " 0 ": 0, " 45s ": 45 * time.Second, "1s": time.Second} {
			if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_KEEP_WARM_INTERVAL": raw})); boot.Embedder.KeepWarmInterval != want {
				t.Errorf("%q: KeepWarmInterval = %s, want %s", raw, boot.Embedder.KeepWarmInterval, want)
			}
		}
		const shape = "(expected a Go duration of at least 1s, such as 45s, or 0 for no keep-warm)"
		for _, raw := range []string{"-1s", "45", "soon", "500ms"} {
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_KEEP_WARM_INTERVAL": raw}), `DISPATCH_EMBED_KEEP_WARM_INTERVAL="`+raw+`" `+shape)
		}
		// Off is off under every place; on needs the Azure embedder, whose client keeps the record of
		// its host's calls the keep-warm waits on.
		if boot := resolveWith(t, map[string]string{"DISPATCH_EMBED_KEEP_WARM_INTERVAL": "0"}); boot.Embedder.Place != embed.PlaceBedrock || boot.Embedder.KeepWarmInterval != 0 {
			t.Errorf("0 under bedrock: Embedder = %+v, want bedrock with no keep-warm", boot.Embedder)
		}
		refusedWith(t, map[string]string{"DISPATCH_EMBED_KEEP_WARM_INTERVAL": "45s"}, `DISPATCH_EMBED_KEEP_WARM_INTERVAL="45s", but DISPATCH_EMBEDDER is unset, which is bedrock: the keep-warm runs only with DISPATCH_EMBEDDER=azure`)
		refusedWith(t, map[string]string{"DISPATCH_EMBEDDER": "bedrock", "DISPATCH_EMBED_KEEP_WARM_INTERVAL": "45s"}, `DISPATCH_EMBED_KEEP_WARM_INTERVAL="45s", but DISPATCH_EMBEDDER is bedrock`)
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBED_KEEP_WARM_INTERVAL": "45s"})); err == nil ||
			!strings.Contains(err.Error(), `DISPATCH_EMBED_KEEP_WARM_INTERVAL="45s", but DISPATCH_DEV_EMBEDDER=1`) {
			t.Errorf("45s beside the dev embedder: err = %v, want a refusal naming the setting and the dev embedder", err)
		}
	},
	"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": func(t *testing.T) {
		hedged := map[string]string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "eval-embed-v-4-0", "DISPATCH_EMBED_KEEP_WARM_INTERVAL": "45s"}
		// target is the keep-warm's deployment as the boot resolves it, and the identity of the client
		// the keep-warm calls, "" for none, which runs no keep-warm.
		target := func(overrides map[string]string) (string, string) {
			t.Helper()
			overrides = withOverrides(hedged, overrides)
			boot := resolveWith(t, azureEmbedEnvironment(overrides))
			primary := azureEmbedderFor(t, overrides)
			client := newKeepWarmTarget(boot.Embedder, primary)
			if client == nil {
				return boot.Embedder.KeepWarmDeployment, ""
			}
			return boot.Embedder.KeepWarmDeployment, client.Identity()
		}
		// warm-same, unset or named: the primary's client.
		for _, named := range []string{"", " embed-v-4-0 "} {
			if deployment, client := target(map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": named}); deployment != "embed-v-4-0" || client != "azure:embed.example/embed-v-4-0" {
				t.Errorf("%q: the keep-warm calls %q through %q, want embed-v-4-0 through the primary", named, deployment, client)
			}
		}
		// warm-other: the hedge deployment's client.
		if deployment, client := target(map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "eval-embed-v-4-0"}); deployment != "eval-embed-v-4-0" || client != "azure:embed.example/eval-embed-v-4-0" {
			t.Errorf("warm-other: the keep-warm calls %q through %q, want eval-embed-v-4-0 through the hedge client", deployment, client)
		}
		// Off: the value is checked and unused.
		if deployment, client := target(map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "eval-embed-v-4-0", "DISPATCH_EMBED_KEEP_WARM_INTERVAL": ""}); deployment != "" || client != "" {
			t.Errorf("off: the keep-warm calls %q through %q, want nothing", deployment, client)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(hedged, map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "cohere-embed"})),
			`DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT="cohere-embed" names neither DISPATCH_AZURE_EMBED_DEPLOYMENT ("embed-v-4-0") nor DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT ("eval-embed-v-4-0")`)
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "eval-embed-v-4-0", "DISPATCH_EMBED_KEEP_WARM_INTERVAL": "45s"}),
			`DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT="eval-embed-v-4-0" names neither DISPATCH_AZURE_EMBED_DEPLOYMENT ("embed-v-4-0") nor DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT (unset)`)
		refusedWith(t, map[string]string{"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "embed-v-4-0"}, "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset, which is bedrock")
		refusedWith(t, map[string]string{"DISPATCH_EMBEDDER": "bedrock", "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "embed-v-4-0"}, "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT set, but DISPATCH_EMBEDDER is bedrock")
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "embed-v-4-0"})); err == nil ||
			!strings.Contains(err.Error(), "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT set, but DISPATCH_DEV_EMBEDDER=1") {
			t.Errorf("beside the dev embedder: err = %v, want a refusal naming the setting and the dev embedder", err)
		}
	},
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": func(t *testing.T) {
		if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": " 90000 "}); embedder.Limits().BackgroundTokensPerMinute != 60_000 {
			t.Errorf("BackgroundTokensPerMinute = %d, want two thirds of 90,000", embedder.Limits().BackgroundTokensPerMinute)
		}
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": ""}), "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required")
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "0"}), `DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="0"`)
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE set, but DISPATCH_EMBEDDER is unset")
	},
	"DISPATCH_AZURE_EMBED_KEY": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": " bare-key "})); boot.Embedder.AzureKey != "bare-key" {
			t.Errorf("bare: AzureKey = %q", boot.Embedder.AzureKey)
		}
		file := writeFile(t, "azure-key", "  file-key\n")
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file})); boot.Embedder.AzureKey != "file-key" {
			t.Errorf("both: AzureKey = %q, want the file's", boot.Embedder.AzureKey)
		}
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": "", "DISPATCH_AZURE_EMBED_KEY_FILE": file})); boot.Embedder.AzureKey != "file-key" {
			t.Errorf("file alone: AzureKey = %q, want the file's", boot.Embedder.AzureKey)
		}
		// An unreadable or blank file refuses, naming both variables and why, never the path,
		// rather than falling back to the bare key. A made-up seed pasted where the path goes
		// is named nowhere in the refusal.
		missing := filepath.Join(t.TempDir(), "missing")
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": missing}),
			"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place")
		const pastedSeed = "SUAMADEUPPASTEDSEEDSHAPE0123456789ABCDEFGHIJKLMNOPQRSTUV"
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": pastedSeed}),
			"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place")
		if _, err := resolveBootConfig(bootEnvironment(azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": pastedSeed}))); err == nil || strings.Contains(err.Error(), pastedSeed[:10]) {
			t.Errorf("a seed pasted as DISPATCH_AZURE_EMBED_KEY_FILE: err = %v, want a refusal holding none of it", err)
		}
		blank := writeFile(t, "blank", "\n")
		refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": blank}),
			"DISPATCH_AZURE_EMBED_KEY_FILE names a file that is empty, and DISPATCH_AZURE_EMBED_KEY is not read in its place")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY": "bare-key"}, "DISPATCH_AZURE_EMBED_KEY set, but DISPATCH_EMBEDDER is unset")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file}, "DISPATCH_AZURE_EMBED_KEY_FILE set, but DISPATCH_EMBEDDER is unset")
		if _, ok := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file}).(*embed.AzureClient); !ok {
			t.Error("the key form built no Azure client")
		}
	},
	"DISPATCH_AZURE_TENANT_ID": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))); boot.Embedder.AzureTenantID != "tenant" {
			t.Errorf("AzureTenantID = %q", boot.Embedder.AzureTenantID)
		}
		// The sign-in is shared: a Bedrock embedder beside an azure model group resolves, and the
		// three rows are read by the group.
		boot := resolveWith(t, azureGroup(rewriteDefineModel, map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))
		if boot.Embedder.Place != embed.PlaceBedrock || boot.Embedder.AzureTenantID != "" || boot.Writing.RewriteDefineModel.TenantID != "tenant" {
			t.Errorf("bedrock embedder beside an azure group: Embedder.Place = %q, Embedder.AzureTenantID = %q, the group's TenantID = %q",
				boot.Embedder.Place, boot.Embedder.AzureTenantID, boot.Writing.RewriteDefineModel.TenantID)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_TENANT_ID": ""})), "DISPATCH_AZURE_TENANT_ID missing")
		refusedWith(t, azureGroup(rewriteDefineModel, map[string]string{"DISPATCH_AZURE_TENANT_ID": ""}), "DISPATCH_AZURE_TENANT_ID missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant"}, "DISPATCH_AZURE_TENANT_ID set, but DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group")
		if embedder := azureEmbedderFor(t, azureKeyless); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
			t.Errorf("keyless: Identity() = %q", embedder.Identity())
		}
	},
	"DISPATCH_AZURE_CLIENT_ID": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "}))); boot.Embedder.AzureClientID != "client" {
			t.Errorf("AzureClientID = %q", boot.Embedder.AzureClientID)
		}
		if boot := resolveWith(t, azureGroup(rewriteDefineModel, map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "})); boot.Writing.RewriteDefineModel.ClientID != "client" {
			t.Errorf("the group's ClientID = %q", boot.Writing.RewriteDefineModel.ClientID)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": ""})), "DISPATCH_AZURE_CLIENT_ID missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client"}, "DISPATCH_AZURE_CLIENT_ID set, but DISPATCH_EMBEDDER is not azure")
	},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": func(t *testing.T) {
		// A path, read at each exchange, not at boot: a file that is not there yet boots.
		missing := filepath.Join(t.TempDir(), "token")
		if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "}))); boot.Embedder.AzureTokenFile != missing {
			t.Errorf("AzureTokenFile = %q, want %q", boot.Embedder.AzureTokenFile, missing)
		}
		if boot := resolveWith(t, azureGroup(rewriteDefineModel, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "})); boot.Writing.RewriteDefineModel.FederatedToken != missing {
			t.Errorf("the group's FederatedToken = %q, want %q", boot.Writing.RewriteDefineModel.FederatedToken, missing)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})), "DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": missing}, "DISPATCH_AZURE_FEDERATED_TOKEN_FILE set, but DISPATCH_EMBEDDER is not azure")
	},
})
