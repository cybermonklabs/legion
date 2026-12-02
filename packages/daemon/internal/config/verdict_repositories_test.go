package config

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// verdict_repositories names the repositories the daemon writes `legion-verdict` on, each with its
// optional CI reviewer and side reviews, in file order; a file that names none writes it on none.
// A repeated repository, a name that is no repository and a CI reviewer that is no App's bot login
// are each refused naming the entry, and so is an entry of any other shape.
func TestVerdictRepositoriesAreRead(t *testing.T) {
	t.Run("the entries, in file order", func(t *testing.T) {
		cfg, err := Load(writeConfigFile(t, minimalFile+`verdict_repositories:
  - repository: acme/widgets
    side_reviews: true
  - repository: acme/infra
    ci_reviewer: example-ci-review[bot]
    side_reviews: false
  - repository: acme/scratch
`), noEnv)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []VerdictRepository{
			{Repository: ghrepo.MustParse("acme/widgets"), SideReviews: true},
			{Repository: ghrepo.MustParse("acme/infra"), CIReviewer: "example-ci-review[bot]"},
			{Repository: ghrepo.MustParse("acme/scratch")},
		}
		if !reflect.DeepEqual(cfg.VerdictRepositories, want) {
			t.Errorf("VerdictRepositories = %+v, want %+v", cfg.VerdictRepositories, want)
		}
		if len(cfg.Warnings) != 0 {
			t.Errorf("Warnings = %#v, want none", cfg.Warnings)
		}
	})
	t.Run("a file that names none", func(t *testing.T) {
		for _, body := range []string{minimalFile, minimalFile + "verdict_repositories: []\n", minimalFile + "verdict_repositories:\n"} {
			cfg, err := Load(writeConfigFile(t, body), noEnv)
			if err != nil || len(cfg.VerdictRepositories) != 0 {
				t.Errorf("Load of\n%s= %+v, %v; want no verdict repository", body, cfg.VerdictRepositories, err)
			}
		}
	})
	for _, tc := range []struct{ name, value, want string }{
		{
			name:  "a repeated repository",
			value: "[{repository: acme/widgets}, {repository: Acme/Widgets, side_reviews: true}]",
			want:  "verdict_repositories[1].repository names Acme/Widgets, as verdict_repositories[0] does: name each repository once",
		},
		{
			name:  "an invalid repository name",
			value: "[{repository: acme}]",
			want:  `verdict_repositories[0].repository must be "owner/name" (got "acme")`,
		},
		{
			name:  "a ci_reviewer without [bot]",
			value: "[{repository: acme/infra, ci_reviewer: example-ci-review}]",
			want:  `verdict_repositories[0].ci_reviewer "example-ci-review" must be a GitHub App's bot login: its slug, then [bot]`,
		},
		{
			name:  "a ci_reviewer that is [bot] alone",
			value: "[{repository: acme/infra, ci_reviewer: \"[bot]\"}]",
			want:  `verdict_repositories[0].ci_reviewer "[bot]" must be a GitHub App's bot login: its slug, then [bot]`,
		},
		{
			name:  "a ci_reviewer whose slug holds an underscore",
			value: "[{repository: acme/infra, ci_reviewer: \"bad_name[bot]\"}]",
			want:  `verdict_repositories[0].ci_reviewer "bad_name[bot]" must be a GitHub App's bot login: its slug, then [bot]`,
		},
		{
			name:  "a ci_reviewer whose slug begins with a hyphen",
			value: "[{repository: acme/infra, ci_reviewer: \"-reviewer[bot]\"}]",
			want:  `verdict_repositories[0].ci_reviewer "-reviewer[bot]" must be a GitHub App's bot login: its slug, then [bot]`,
		},
		{
			name:  "a ci_reviewer that names a team",
			value: "[{repository: acme/infra, ci_reviewer: \"acme/reviewers[bot]\"}]",
			want:  `verdict_repositories[0].ci_reviewer "acme/reviewers[bot]" must be a GitHub App's bot login: its slug, then [bot]`,
		},
		{
			name:  "a blank ci_reviewer",
			value: "[{repository: acme/infra, ci_reviewer: \"\"}]",
			want:  "verdict_repositories[0].ci_reviewer must not be empty",
		},
		{
			name:  "an entry with no repository",
			value: "[{side_reviews: true}]",
			want:  "verdict_repositories[0].repository is required: the repository the daemon writes legion-verdict on",
		},
		{
			name:  "side_reviews that is not true or false",
			value: "[{repository: acme/widgets, side_reviews: \"true\"}]",
			want:  "verdict_repositories[0].side_reviews must be true or false",
		},
		{
			name:  "a field no entry carries",
			value: "[{repository: acme/widgets, reviewer: example-ci-review}]",
			want:  "unknown key verdict_repositories[0].reviewer",
		},
		{
			name:  "an entry that is not a mapping",
			value: "[acme/widgets]",
			want:  "verdict_repositories[0] must be a mapping",
		},
		{
			name:  "a value that is not a list",
			value: "{repository: acme/widgets}",
			want:  "verdict_repositories must be an array",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+"verdict_repositories: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}
