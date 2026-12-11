package metrics

import (
	"fmt"
	"testing"
)

func TestGitHubRateOmitsOtherAndUpdatesExactInstallations(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	for _, id := range []Installation{"1", "2", "3", "4"} {
		r.GitHubRate("implement", id, "core", 40, 100)
		r.GitHubRate("implement", id, "core", 7, 60)
		requireSamples(t, r,
			fmt.Sprintf(`legion_github_rate_used{app="implement",bucket="core",installation="%s",project="TEST"} 7`, id),
			fmt.Sprintf(`legion_github_rate_limit{app="implement",bucket="core",installation="%s",project="TEST"} 60`, id),
		)
	}
	r.GitHubRate("implement", "5", "core", 30, 80)
	families, err := r.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, family := range families {
		if family.GetName() != "legion_github_rate_used" && family.GetName() != "legion_github_rate_limit" {
			continue
		}
		seen[family.GetName()] = true
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "installation" && label.GetValue() == "other" {
					t.Errorf("%s published an other installation rate", family.GetName())
				}
			}
		}
	}
	if len(seen) != 2 {
		t.Fatalf("saw %d rate families, want two", len(seen))
	}
}
