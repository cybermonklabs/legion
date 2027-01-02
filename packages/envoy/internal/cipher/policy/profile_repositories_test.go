package policy_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
)

// A string must not turn a misspelled or obsolete scope into an installation-wide profile.
// If this test fails because it is brittle, delete it.
func TestGitHubRepositoriesRejectsStrings(t *testing.T) {
	for _, word := range []string{"project", "all", "Project", "projects", ""} {
		block := `{"accounts": ["example-org"], "repositories": "` + word + `", "permissions": {"contents": "read", "metadata": "read"}}`
		file := []byte(profilesFile(githubRead, githubWrite(block)))
		for reader, read := range map[string]func([]byte) (policy.Profiles, error){"ParseProfiles": policy.ParseProfiles, "DecodeProfiles": policy.DecodeProfiles} {
			_, err := read(file)
			if err == nil || !strings.Contains(err.Error(), "profiles.1.github.repositories") {
				t.Errorf("%s reading repositories %q = %v; want a refusal naming profiles.1.github.repositories", reader, word, err)
			}
		}
	}
}

// Omission and a fixed list stay distinct through parsing and JSON serialization.
// If this test fails because it is brittle, delete it.
func TestGitHubRepositoriesRoundTrip(t *testing.T) {
	for _, row := range []struct {
		name, block string
		want        []string
	}{
		{"installation", `{"accounts": ["example-org"], "permissions": {"contents": "write", "metadata": "read"}}`, nil},
		{"fixed list", `{"accounts": ["example-org"], "repositories": ["example-org/legion"], "permissions": {"contents": "write", "metadata": "read"}}`, []string{"example-org/legion"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := []byte(profilesFile(githubRead, githubWrite(row.block)))
			for reader, read := range map[string]func([]byte) (policy.Profiles, error){"ParseProfiles": policy.ParseProfiles, "DecodeProfiles": policy.DecodeProfiles} {
				profiles, err := read(file)
				if err != nil {
					t.Fatalf("%s: %v", reader, err)
				}
				block := profiles.Lookup("GITHUB_WRITE").GitHub
				if block == nil || !slices.Equal(block.Repositories, row.want) || (block.Repositories == nil) != (row.want == nil) {
					t.Fatalf("%s repositories = %+v; want %v", reader, block, row.want)
				}
				written, err := json.Marshal(block)
				if err != nil {
					t.Fatal(err)
				}
				again, err := policy.ParseProfiles([]byte(profilesFile(githubRead, githubWrite(string(written)))))
				if err != nil || !slices.Equal(again.Lookup("GITHUB_WRITE").GitHub.Repositories, row.want) {
					t.Fatalf("round trip %s = %v, %v; want %v", written, again, err, row.want)
				}
			}
		})
	}
}

// Existing grants keep their fingerprints when a profile uses either supported form.
// If this test fails because it is brittle, delete it.
func TestGitHubRepositoryProfilesKeepTheirDigests(t *testing.T) {
	for _, row := range []struct{ block, want string }{
		{`{"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}`, "1a0cb7810220f404e7c34c9dc59b5cff4222b275193b77e6335ad1cf8ea5873e"},
		{`{"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"contents": "write", "metadata": "read"}}`, "4e6f2ba9f71740bd83eaa49e8dd410ec8762d21c235b36bc865a0e41a758adf4"},
	} {
		profiles, err := policy.ParseProfiles([]byte(`{"profiles": [{"name": "GITHUB_TASK", "source": "TASK_APP", "github": ` + row.block + `}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := profiles.Digest("GITHUB_TASK"); got != row.want {
			t.Errorf("digest of %s = %s; want %s", row.block, got, row.want)
		}
	}
}
