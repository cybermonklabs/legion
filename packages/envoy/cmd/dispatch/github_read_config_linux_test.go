package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testopen"
)

func TestAServingBootReadsNoTokenFileBesideARefusedBrokerAddress(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, url, refused string
		reads              bool
	}{
		{name: "refused address", url: "https://broker.example/path", refused: "DISPATCH_AGENT_SECRETS_URL="},
		{name: "accepted address", url: "https://broker.example", refused: "configure the broker-backed GitHub comparison reader: ", reads: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tokenFile := filepath.Join(t.TempDir(), "projected-token")
			if err := os.WriteFile(tokenFile, []byte("pod-hostname"), 0o600); err != nil {
				t.Fatalf("write the token file: %v", err)
			}
			watch := testopen.Watch(t, tokenFile)
			opened := func() bool {
				t.Helper()
				seen, err := watch.Opened()
				if err != nil {
					t.Fatalf("the watch of the token file went blind: %v", err)
				}
				return seen
			}
			_, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
				"DISPATCH_GITHUB_READ_REPOSITORY":           comparisonTestRepo,
				"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
				"DISPATCH_AGENT_SECRETS_URL":                row.url,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
			}))
			if err == nil || !strings.HasPrefix(err.Error(), row.refused) {
				t.Errorf("serving boot refused with %v, want the refusal that starts %q", err, row.refused)
			}
			switch read := opened(); {
			case read && !row.reads:
				t.Error("the serving boot read the token file after it refused the broker's address")
			case !read && row.reads:
				t.Error("the serving boot read no token file beside an accepted address")
			}
			f, err := os.Open(tokenFile)
			if err != nil {
				t.Fatalf("control: open the token file: %v", err)
			}
			_ = f.Close()
			if !opened() {
				t.Fatal("control: the watch saw no open of the token file after one; it cannot see the boot's either")
			}
		})
	}
}
