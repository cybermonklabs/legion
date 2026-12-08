package main

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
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
		// The sign-in is shared: a Bedrock embedder beside an Azure answerer resolves, and the
		// three rows are read by the answerer.
		boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))
		if boot.Embedder.Place != embed.PlaceBedrock || boot.Embedder.AzureTenantID != "" || boot.Answerer.TenantID != "tenant" {
			t.Errorf("bedrock embedder beside an azure answerer: Embedder.Place = %q, Embedder.AzureTenantID = %q, Answerer.TenantID = %q",
				boot.Embedder.Place, boot.Embedder.AzureTenantID, boot.Answerer.TenantID)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_TENANT_ID": ""})), "DISPATCH_AZURE_TENANT_ID missing")
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_TENANT_ID": ""}), "DISPATCH_AZURE_TENANT_ID missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant"}, "DISPATCH_AZURE_TENANT_ID set, but none of DISPATCH_EMBEDDER, DISPATCH_NEXT_EMBEDDER and DISPATCH_ANSWERER is azure and no model group's kind is azure: the shared Azure sign-in is read by each embedder and the answerer that is azure, and by each azure model group")
		// A next Azure embedder reads the three beside a Bedrock embedder.
		if boot := resolveWith(t, withOverrides(nextAzureEmbedder, withOverrides(azureFederated, map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))); boot.NextEmbedder == nil || boot.NextEmbedder.AzureTenantID != "tenant" {
			t.Errorf("a next Azure embedder beside a Bedrock one: NextEmbedder = %+v, want the tenant", boot.NextEmbedder)
		}
		if embedder := azureEmbedderFor(t, azureKeyless); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
			t.Errorf("keyless: Identity() = %q", embedder.Identity())
		}
	},
	"DISPATCH_AZURE_CLIENT_ID": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "}))); boot.Embedder.AzureClientID != "client" {
			t.Errorf("AzureClientID = %q", boot.Embedder.AzureClientID)
		}
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "})); boot.Answerer.ClientID != "client" {
			t.Errorf("the answerer's ClientID = %q", boot.Answerer.ClientID)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": ""})), "DISPATCH_AZURE_CLIENT_ID missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client"}, "DISPATCH_AZURE_CLIENT_ID set, but none of DISPATCH_EMBEDDER, DISPATCH_NEXT_EMBEDDER and DISPATCH_ANSWERER is azure")
	},
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": func(t *testing.T) {
		// A path, read at each exchange, not at boot: a file that is not there yet boots.
		missing := filepath.Join(t.TempDir(), "token")
		if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "}))); boot.Embedder.AzureTokenFile != missing {
			t.Errorf("AzureTokenFile = %q, want %q", boot.Embedder.AzureTokenFile, missing)
		}
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "})); boot.Answerer.FederatedToken != missing {
			t.Errorf("the answerer's FederatedToken = %q, want %q", boot.Answerer.FederatedToken, missing)
		}
		refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})), "DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": missing}, "DISPATCH_AZURE_FEDERATED_TOKEN_FILE set, but none of DISPATCH_EMBEDDER, DISPATCH_NEXT_EMBEDDER and DISPATCH_ANSWERER is azure")
	},
	"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(nil)); boot.Embedder.AzureQueryDeployment != "" {
			t.Errorf("unset: AzureQueryDeployment = %q, want none, so queries use the deployment", boot.Embedder.AzureQueryDeployment)
		}
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": " embed-v-5-fast "})); boot.Embedder.AzureQueryDeployment != "embed-v-5-fast" {
			t.Errorf("AzureQueryDeployment = %q, want the trimmed deployment", boot.Embedder.AzureQueryDeployment)
		}
		// The identity stays the passage deployment's; what each query is sent to is embed's
		// TestAQueryDeploymentEmbedsQueriesUnderThePassageIdentity.
		if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-fast"}); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
			t.Errorf("Identity() = %q, want the passage deployment's", embedder.Identity())
		}
		refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-fast"}, "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset")
	},
	"DISPATCH_EMBED_SIZE": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Embedder.Size != 1536 {
			t.Errorf("unset: Size = %d, want 1536", boot.Embedder.Size)
		}
		boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_SIZE": " 1024 "}))
		embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_EMBED_SIZE": "1024"})
		if key := vectorSetKey(boot.Embedder, embedder); key.Dimension != 1024 {
			t.Errorf("the vector set key's Dimension = %d, want 1024", key.Dimension)
		}
		// The dev embedder hashes into vectors of the size too.
		dev, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBED_SIZE": "768"}))
		if err != nil {
			t.Fatalf("resolveBootConfig under dev sign-in: %v", err)
		}
		client, err := newEmbedder(context.Background(), dev.Embedder)
		if err != nil {
			t.Fatalf("newEmbedder: %v", err)
		}
		if vectors, err := client.Embed(context.Background(), []string{"a window"}, embed.InputDocument); err != nil || len(vectors) != 1 || len(vectors[0]) != 768 {
			t.Errorf("the dev embedder at DISPATCH_EMBED_SIZE=768 answered %d vectors, %v; want one 768 wide", len(vectors), err)
		}
		for _, size := range []string{"0", "2001", "-1", "1.5", "large"} {
			refusedWith(t, map[string]string{"DISPATCH_EMBED_SIZE": size}, `DISPATCH_EMBED_SIZE="`+size+`" (expected an integer from 1 to 2000, the size of the embedder's vectors)`)
		}
		// Bedrock's model answers four sizes alone (bedrockEmbedSizes): each of them boots,
		// and any other size inside the bound above is refused there, since a Bedrock
		// embedder asked for it fills no row of its set. A next embedder is azure, whose
		// sizes are its deployment's (resolveNextEmbedder), so this refusal is the current
		// embedder's; the dev embedder above takes 768, and so does Azure.
		for _, size := range bedrockEmbedSizes {
			if boot := resolveWith(t, map[string]string{"DISPATCH_EMBED_SIZE": strconv.Itoa(size)}); boot.Embedder.Size != size {
				t.Errorf("DISPATCH_EMBED_SIZE=%d with no place set, which is bedrock: Size = %d, want %d", size, boot.Embedder.Size, size)
			}
		}
		for _, size := range []string{"768", "1023", "2000"} {
			refusedWith(t, map[string]string{"DISPATCH_EMBED_SIZE": size},
				`DISPATCH_EMBED_SIZE="`+size+`", where Bedrock's Cohere Embed v4 answers 256, 512, 1024 or 1536: give it one of those sizes, or another place (DISPATCH_EMBEDDER)`)
		}
	},
	"DISPATCH_EMBED_TEXT_VERSION": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Embedder.TextVersion != itemblocks.TextOne {
			t.Errorf("unset: TextVersion = %d, want 1", boot.Embedder.TextVersion.Number())
		}
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_TEXT_VERSION": "2"})); boot.Embedder.TextVersion != itemblocks.TextTwo {
			t.Errorf("TextVersion = %d, want 2", boot.Embedder.TextVersion.Number())
		}
		// Each other value is TestATextVersionOtherThanOneOrTwoIsRefused's.
		refusedWith(t, map[string]string{"DISPATCH_EMBED_TEXT_VERSION": "3"}, `DISPATCH_EMBED_TEXT_VERSION="3"`)
	},
	"DISPATCH_EMBED_FLOOR": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Embedder.Floor != 0.25 {
			t.Errorf("unset: Floor = %v, want 0.25", boot.Embedder.Floor)
		}
		boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_FLOOR": " 0.31 "}))
		if key := vectorSetKey(boot.Embedder, azureEmbedderFor(t, nil)); key.Floor != 0.31 {
			t.Errorf("the vector set key's Floor = %v, want 0.31", key.Floor)
		}
		for _, floor := range []string{"1.5", "-0.1", "NaN", "low"} {
			refusedWith(t, map[string]string{"DISPATCH_EMBED_FLOOR": floor}, `DISPATCH_EMBED_FLOOR="`+floor+`" (expected a number from 0 to 1, the lowest cosine similarity a meaning row is ranked at)`)
		}
	},
	"DISPATCH_NEXT_EMBEDDER": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(nil)); boot.NextEmbedder != nil {
			t.Errorf("unset: NextEmbedder = %+v, want none", boot.NextEmbedder)
		}
		if boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBEDDER": " azure "})); boot.NextEmbedder == nil || boot.NextEmbedder.Place != embed.PlaceAzure {
			t.Errorf("azure: NextEmbedder = %+v, want an Azure embedder", boot.NextEmbedder)
		}
		if _, ok := nextEmbedderFor(t, nil).(*embed.AzureClient); !ok {
			t.Error("DISPATCH_NEXT_EMBEDDER=azure built no Azure client")
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBEDDER": "bedrock"}), `DISPATCH_NEXT_EMBEDDER="bedrock" (expected azure)`)
	},
	"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": func(t *testing.T) {
		if boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": " https://Next.Example/models "})); boot.NextEmbedder.AzureEndpoint != "https://Next.Example/models" {
			t.Errorf("AzureEndpoint = %q, want the trimmed URL", boot.NextEmbedder.AzureEndpoint)
		}
		if embedder := nextEmbedderFor(t, map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": "https://Next.Example/models"}); embedder.Identity() != "azure:next.example/embed-v-5-pro" {
			t.Errorf("Identity() = %q, want the endpoint's host", embedder.Identity())
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": ""}), "DISPATCH_NEXT_AZURE_EMBED_ENDPOINT is required when DISPATCH_NEXT_EMBEDDER is azure")
		refusedWith(t, map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": "https://next.example/models"}, "DISPATCH_NEXT_AZURE_EMBED_ENDPOINT set, but DISPATCH_NEXT_EMBEDDER is unset")
	},
	"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT": func(t *testing.T) {
		if embedder := nextEmbedderFor(t, map[string]string{"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT": " embed-v-5-large "}); embedder.Identity() != "azure:next-embed.example/embed-v-5-large" {
			t.Errorf("Identity() = %q, want the trimmed deployment", embedder.Identity())
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT": ""}), "DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT is required when DISPATCH_NEXT_EMBEDDER is azure")
	},
	"DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT": func(t *testing.T) {
		if boot := resolveWith(t, nextAzureEmbedEnvironment(nil)); boot.NextEmbedder.AzureQueryDeployment != "" {
			t.Errorf("unset: AzureQueryDeployment = %q, want none", boot.NextEmbedder.AzureQueryDeployment)
		}
		if boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT": " embed-v-5-fast "})); boot.NextEmbedder.AzureQueryDeployment != "embed-v-5-fast" {
			t.Errorf("AzureQueryDeployment = %q, want the trimmed deployment", boot.NextEmbedder.AzureQueryDeployment)
		}
		if embedder := nextEmbedderFor(t, map[string]string{"DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-fast"}); embedder.Identity() != "azure:next-embed.example/embed-v-5-pro" {
			t.Errorf("Identity() = %q, want the passage deployment's", embedder.Identity())
		}
	},
	"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": func(t *testing.T) {
		if embedder := nextEmbedderFor(t, map[string]string{"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": " 90000 "}); embedder.Limits().BackgroundTokensPerMinute != 60_000 {
			t.Errorf("BackgroundTokensPerMinute = %d, want two thirds of 90,000", embedder.Limits().BackgroundTokensPerMinute)
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": ""}), "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_NEXT_EMBEDDER is azure")
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "0"}), `DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE="0"`)
	},
	"DISPATCH_NEXT_EMBED_SIZE": func(t *testing.T) {
		if boot := resolveWith(t, nextAzureEmbedEnvironment(nil)); boot.NextEmbedder.Size != 1536 {
			t.Errorf("unset: Size = %d, want 1536", boot.NextEmbedder.Size)
		}
		boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_SIZE": "768"}))
		if key := vectorSetKey(*boot.NextEmbedder, nextEmbedderFor(t, nil)); key.Dimension != 768 || boot.Embedder.Size != 1536 {
			t.Errorf("the next key's Dimension = %d and the current embedder's Size %d, want 768 and 1536", key.Dimension, boot.Embedder.Size)
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_SIZE": "0"}), `DISPATCH_NEXT_EMBED_SIZE="0" (expected an integer from 1 to 2000`)
	},
	"DISPATCH_NEXT_EMBED_TEXT_VERSION": func(t *testing.T) {
		if boot := resolveWith(t, nextAzureEmbedEnvironment(nil)); boot.NextEmbedder.TextVersion != itemblocks.TextOne {
			t.Errorf("unset: TextVersion = %d, want 1", boot.NextEmbedder.TextVersion.Number())
		}
		if boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TEXT_VERSION": "2"})); boot.NextEmbedder.TextVersion != itemblocks.TextTwo || boot.Embedder.TextVersion != itemblocks.TextOne {
			t.Errorf("TextVersion = %d, the current embedder's %d; want 2 and 1", boot.NextEmbedder.TextVersion.Number(), boot.Embedder.TextVersion.Number())
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TEXT_VERSION": "3"}), `DISPATCH_NEXT_EMBED_TEXT_VERSION="3"`)
	},
	"DISPATCH_NEXT_EMBED_FLOOR": func(t *testing.T) {
		if boot := resolveWith(t, nextAzureEmbedEnvironment(nil)); boot.NextEmbedder.Floor != 0.25 {
			t.Errorf("unset: Floor = %v, want 0.25", boot.NextEmbedder.Floor)
		}
		boot := resolveWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_FLOOR": "0.29"}))
		if key := vectorSetKey(*boot.NextEmbedder, nextEmbedderFor(t, nil)); key.Floor != 0.29 || boot.Embedder.Floor != 0.25 {
			t.Errorf("the next key's Floor = %v and the current embedder's %v, want 0.29 and 0.25", key.Floor, boot.Embedder.Floor)
		}
		refusedWith(t, nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_FLOOR": "2"}), `DISPATCH_NEXT_EMBED_FLOOR="2" (expected a number from 0 to 1`)
	},
})

// dispatchHasAVertexClient names whether this build of Dispatch has a Vertex AI embedder client,
// embed/vertex.go for a publisher model or embed/vertex_endpoint.go for a Model Garden endpoint.
// The spec's table of settings (dispatch://INFRA-5538, spec v31, Design, "The settings") has its
// Vertex AI rows only where this issue adds such a client, and the chosen model decides whether it
// does: the plan's task 7 adds the client only when the harness comparison chooses a model on
// Vertex AI, and sets this true in that change. Until then it is false, and the Vertex AI rows
// must not be settings: a row that no client reads would configure nothing.
const dispatchHasAVertexClient = false

// specEmbedderSettings are the rows of the spec's table of settings that are always there (RC5):
// the current embedder's, then the next embedder's. The Azure sign-in of the next embedder is the
// current embedder's rows, so it has none of its own; and the vertex and vertex-endpoint values of
// the two kind rows are values, which the embedder's own tests read, not rows.
var specEmbedderSettings = []string{
	// The current embedder.
	"DISPATCH_EMBEDDER",
	"DISPATCH_AZURE_EMBED_ENDPOINT",
	"DISPATCH_AZURE_EMBED_DEPLOYMENT",
	"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT",
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE",
	"DISPATCH_AZURE_EMBED_KEY",
	"DISPATCH_AZURE_TENANT_ID",
	"DISPATCH_AZURE_CLIENT_ID",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE",
	"DISPATCH_EMBED_SIZE",
	"DISPATCH_EMBED_TEXT_VERSION",
	"DISPATCH_EMBED_FLOOR",
	// The next embedder.
	"DISPATCH_NEXT_EMBEDDER",
	"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT",
	"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT",
	"DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT",
	"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE",
	"DISPATCH_NEXT_EMBED_SIZE",
	"DISPATCH_NEXT_EMBED_TEXT_VERSION",
	"DISPATCH_NEXT_EMBED_FLOOR",
}

// specVertexEmbedderSettings are the Vertex AI rows of the spec's table of settings, which exist
// only where a Vertex AI client is added (dispatchHasAVertexClient): the current embedder's, then
// the next embedder's, whose tokens a minute is DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE, a row that
// is always there.
var specVertexEmbedderSettings = []string{
	// The current embedder.
	"DISPATCH_VERTEX_LOCATION",
	"DISPATCH_VERTEX_MODEL",
	"DISPATCH_VERTEX_ENDPOINT_ID",
	"DISPATCH_VERTEX_ENDPOINT_HOST",
	"DISPATCH_VERTEX_ENDPOINT_CALLS",
	"DISPATCH_VERTEX_EMBED_TOKENS_PER_MINUTE",
	// The next embedder.
	"DISPATCH_NEXT_VERTEX_LOCATION",
	"DISPATCH_NEXT_VERTEX_MODEL",
	"DISPATCH_NEXT_VERTEX_ENDPOINT_ID",
	"DISPATCH_NEXT_VERTEX_ENDPOINT_HOST",
	"DISPATCH_NEXT_VERTEX_ENDPOINT_CALLS",
}

// TestEveryEmbedderRowOfTheSpecTableIsASetting holds the settings table to the spec's table of
// settings (dispatch://INFRA-5538, spec v31, Design, "The settings"; RC5), row by row: each row
// that is always there (specEmbedderSettings), and each Vertex AI row where this build has a
// Vertex AI client (specVertexEmbedderSettings, dispatchHasAVertexClient), is a row of the
// settings table; where this build has no Vertex AI client, no Vertex AI row is. It reads names
// alone: TestEverySettingReachesItsReader fails for a row of the table with no case that hands it
// to its reader, and what the next embedder's rows configure is embedder_test.go's.
func TestEveryEmbedderRowOfTheSpecTableIsASetting(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{}
	for _, row := range settings() {
		rows[row.Name] = true
	}
	for _, name := range specEmbedderSettings {
		if !rows[name] {
			t.Errorf("%s, a row of the spec's table of settings, has no row of the settings table (settings_embedder.go)", name)
		}
	}
	for _, name := range specVertexEmbedderSettings {
		switch {
		case dispatchHasAVertexClient && !rows[name]:
			t.Errorf("%s, a Vertex AI row of the spec's table of settings, has no row of the settings table (settings_embedder.go)", name)
		case !dispatchHasAVertexClient && rows[name]:
			t.Errorf("%s is a row of the settings table, and this build has no Vertex AI client (dispatchHasAVertexClient) to read it: a Vertex AI row exists only where that client does", name)
		}
	}
}
