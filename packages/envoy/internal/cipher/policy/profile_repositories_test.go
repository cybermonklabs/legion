package policy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// projectWrite is a github block whose repositories are the project form: whichever repositories
// a request names of the projects its credential names.
const projectWrite = `{"accounts": ["example-org"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}}`

// TestAGitHubBlocksRepositoriesTakeTheProjectForm: github.repositories takes the string "project"
// in place of a list. ParseProfiles and DecodeProfiles both read it into a field of its own, with
// no list beside it, and a block marshals it back as that string, which ParseProfiles reads again
// as the same profile. A block of a list reads as a list, and not as the project form.
func TestAGitHubBlocksRepositoriesTakeTheProjectForm(t *testing.T) {
	file := []byte(profilesFile(githubRead, githubWrite(projectWrite)))
	parsed, err := policy.ParseProfiles(file)
	if err != nil {
		t.Fatalf("ParseProfiles of a github block whose repositories are %q: %v", "project", err)
	}
	decoded, err := policy.DecodeProfiles(file)
	if err != nil {
		t.Fatalf("DecodeProfiles of a github block whose repositories are %q: %v", "project", err)
	}
	for reader, profiles := range map[string]policy.Profiles{"ParseProfiles": parsed, "DecodeProfiles": decoded} {
		block := profiles.Lookup("GITHUB_WRITE").GitHub
		if block == nil || !block.ProjectRepositories() || block.Repositories != nil {
			t.Fatalf("%s read GITHUB_WRITE's github block as %+v; want the project form and no list", reader, block)
		}
	}

	written, err := json.Marshal(parsed.Lookup("GITHUB_WRITE").GitHub)
	if err != nil {
		t.Fatalf("marshal the project form: %v", err)
	}
	if !strings.Contains(string(written), `"repositories":"project"`) {
		t.Fatalf("the project form marshals to %s; want \"repositories\":\"project\"", written)
	}
	again, err := policy.ParseProfiles([]byte(profilesFile(githubRead, githubWrite(string(written)))))
	if err != nil {
		t.Fatalf("ParseProfiles of the marshalled block %s: %v", written, err)
	}
	if block := again.Lookup("GITHUB_WRITE").GitHub; !block.ProjectRepositories() || again.Digest("GITHUB_WRITE") != parsed.Digest("GITHUB_WRITE") {
		t.Fatalf("the marshalled block %s reads back as %+v with digest %s; want the project form and digest %s", written, block, again.Digest("GITHUB_WRITE"), parsed.Digest("GITHUB_WRITE"))
	}

	listed, err := policy.ParseProfiles([]byte(profilesFile(githubRead, githubWrite(`{"accounts": ["example-org"], "repositories": ["example-org/legion"], "permissions": {"contents": "write", "metadata": "read"}}`))))
	if err != nil {
		t.Fatal(err)
	}
	if block := listed.Lookup("GITHUB_WRITE").GitHub; block.ProjectRepositories() {
		t.Fatalf("a block of a list reads as the project form: %+v", block)
	}
}

// TestParseProfilesRefusesEveryOtherRepositoriesString: the project form is the one string
// github.repositories takes. Any other string, the same word in another case and the empty string
// among them, is refused by both readers, naming the field and the form it takes; and the project
// form beside the value app is refused as a list there is, since the App's JSON Web Token is the
// whole App's.
func TestParseProfilesRefusesEveryOtherRepositoriesString(t *testing.T) {
	for _, word := range []string{"all", "Project", "projects", ""} {
		block := `{"accounts": ["example-org"], "repositories": "` + word + `", "permissions": {"contents": "read", "metadata": "read"}}`
		file := []byte(profilesFile(githubRead, githubWrite(block)))
		for reader, read := range map[string]func([]byte) (policy.Profiles, error){"ParseProfiles": policy.ParseProfiles, "DecodeProfiles": policy.DecodeProfiles} {
			_, err := read(file)
			if err == nil {
				t.Fatalf("%s read github.repositories %q", reader, word)
			}
			for _, want := range []string{"profiles.1.github.repositories", `"project"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s's refusal of github.repositories %q is %q; want it to say %s", reader, word, err, want)
				}
			}
		}
	}
	_, err := policy.ParseProfiles([]byte(profilesFile(githubRead, githubWrite(`{"accounts": ["example-org"], "repositories": "project", "permissions": {"metadata": "read"}, "value": "app"}`))))
	if err == nil {
		t.Fatal("ParseProfiles served the project form beside the value app")
	}
	for _, want := range []string{"profiles[1]", "github.repositories", "value app"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal of the project form beside the value app is %q; want it to say %s", err, want)
		}
	}
}

// TestTheProjectFormMovesTheProfilesDigest: the profile's fingerprint covers the project form, so
// a profile that takes it, or drops it, ends the grants made under the other entry; two spellings
// of it fingerprint alike. A block of no repositories and one of a list keep the fingerprints
// they had before the form existed, read off the broker of that time, so no grant made under them
// ends with this release.
func TestTheProjectFormMovesTheProfilesDigest(t *testing.T) {
	digest := func(block string) string {
		t.Helper()
		profiles, err := policy.ParseProfiles([]byte(`{"profiles": [{"name": "GITHUB_TASK", "source": "TASK_APP", "github": ` + block + `}]}`))
		if err != nil {
			t.Fatalf("ParseProfiles(%s): %v", block, err)
		}
		return profiles.Digest("GITHUB_TASK")
	}
	none := digest(`{"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}`)
	listed := digest(`{"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"contents": "write", "metadata": "read"}}`)
	project := digest(`{"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}}`)
	respelled := digest(`{"permissions": {"metadata": "read", "contents": "write"}, "Repositories": "project", "accounts": ["ACME"]}`)
	if none != "1a0cb7810220f404e7c34c9dc59b5cff4222b275193b77e6335ad1cf8ea5873e" {
		t.Errorf("a block of no repositories fingerprints %s; want the fingerprint it had before the project form", none)
	}
	if listed != "4e6f2ba9f71740bd83eaa49e8dd410ec8762d21c235b36bc865a0e41a758adf4" {
		t.Errorf("a block of a list fingerprints %s; want the fingerprint it had before the project form", listed)
	}
	if project == none || project == listed {
		t.Errorf("the project form fingerprints %s, as a block of no repositories (%s) or of a list (%s) does; want a fingerprint of its own", project, none, listed)
	}
	if respelled != project {
		t.Errorf("a second spelling of the project form fingerprints %s; want %s", respelled, project)
	}
}

// TestTheProjectFormIsRefusedOnAGitHubInstallationsSource: a github-installations secret holds
// tokens a minter made ahead of any request, which cannot be cut to the repositories a request
// names, so a profile of one in the project form is refused at the load as a block that does not
// fit its source. The same profile of a github-app source, and of a github-app-kms source, which
// mints on request as a github-app source does, is served. Named revert: refuse the form on every
// source but github-app, and KMS_TASK is refused.
func TestTheProjectFormIsRefusedOnAGitHubInstallationsSource(t *testing.T) {
	const github = `"github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "read", "metadata": "read"}}`
	kmsSource := policytest.TypeSecret("LEGION_KMS_APP", appOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	cur, _ := profiled(t, []memory.Secret{tokensSource(), appSource(), kmsSource},
		`{"name": "TOKENS_TASK", "source": "`+tokensSourceName+`", `+github+`}`,
		`{"name": "APP_TASK", "source": "`+appSourceName+`", `+github+`}`,
		`{"name": "KMS_TASK", "source": "LEGION_KMS_APP", `+github+`}`,
	)
	set := cur.Get()
	refusal := refusedProfile(t, set, "TOKENS_TASK", policy.ReasonProfileBlockMismatch)
	for _, want := range []string{"github.repositories project", policy.TypeGitHubInstallations} {
		if !strings.Contains(refusal.Detail, want) {
			t.Errorf("TOKENS_TASK's refusal = %+v; want its detail to name %q", refusal, want)
		}
	}
	for _, name := range []string{"APP_TASK", "KMS_TASK"} {
		if served := servedProfile(t, set, name); !served.Profile.GitHub.ProjectRepositories() {
			t.Errorf("%s is served as %+v; want the project form", name, served.Profile.GitHub)
		}
	}
}
