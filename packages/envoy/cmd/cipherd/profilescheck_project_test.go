package main

import (
	"strings"
	"testing"
)

// TestProfilesCheckReportsTheProjectForm: a github block whose repositories are the project form
// is reported in the file's own word, project, and never as a block of no repositories, whose
// token reaches every repository of the installation: a profile that moves from a list to the
// project form, and one that moves from the project form to no repositories, each print the
// change in those words.
func TestProfilesCheckReportsTheProjectForm(t *testing.T) {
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
	old := file(block(`"repositories": ["acme/widgets"], `), block(`"repositories": "project", `))
	now := file(block(`"repositories": "project", `), block(""))
	_, stdout, stderr := runCheck(t, now, "--against", old)
	for _, want := range []string{
		`profile "GITHUB_TASK_A": github.repositories acme/widgets → project`,
		`profile "GITHUB_TASK_B": github.repositories project → every repository the installation reaches`,
	} {
		if !strings.Contains(stdout, want+"\n") {
			t.Errorf("the report does not hold %q:\n%s\nstderr: %s", want, stdout, stderr)
		}
	}
}
