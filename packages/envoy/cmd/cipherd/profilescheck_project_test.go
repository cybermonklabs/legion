package main

import (
	"strings"
	"testing"
)

// The report distinguishes a fixed repository list from the whole installation in both directions.
// If this test fails because it is brittle, delete it.
func TestProfilesCheckReportsRepositoryScopeChanges(t *testing.T) {
	t.Parallel()
	block := func(repositories string) string {
		return `{"accounts": ["acme"], ` + repositories + `"permissions": {"contents": "write", "metadata": "read"}}`
	}
	file := func(blocks ...string) string {
		profiles := make([]string, len(blocks))
		for i, b := range blocks {
			profiles[i] = `{"name": "GITHUB_TASK_` + string(rune('A'+i)) + `", "source": "TASK_APP", "github": ` + b + `}`
		}
		return profilesFile(t, `{"profiles": [`+strings.Join(profiles, ",\n")+`]}`)
	}
	old := file(block(`"repositories": ["acme/widgets"], `), block(""))
	now := file(block(""), block(`"repositories": ["acme/widgets"], `))
	_, stdout, stderr := runCheck(t, now, "--against", old)
	for _, want := range []string{
		`profile "GITHUB_TASK_A": github.repositories acme/widgets → every repository the installation reaches`,
		`profile "GITHUB_TASK_B": github.repositories every repository the installation reaches → acme/widgets`,
	} {
		if !strings.Contains(stdout, want+"\n") {
			t.Errorf("the report does not hold %q:\n%s\nstderr: %s", want, stdout, stderr)
		}
	}
}
