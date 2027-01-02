// Package settingstest holds the cases that a test of a setting of Dispatch runs.
package settingstest

import (
	"strings"
	"testing"
)

// RepositoryRule gives check each name of a repository and the name that a setting keeps of it, or ""
// where the setting refuses it.
func RepositoryRule(t *testing.T, check func(t *testing.T, repo, want string)) {
	t.Helper()
	owner := strings.Repeat("a", 39)
	name := strings.Repeat("b", 100)
	for _, row := range []struct{ label, repo, want string }{
		{"managed owner", "Mona-cat_octo/_Widgets", "mona-cat_octo/_widgets"},
		{"longest owner and name", owner + "/" + name, owner + "/" + name},
		{"longest suffixed name", "acme/" + name[:96] + ".GIT", "acme/" + name[:96] + ".git"},
		{"suffixed name too long", "acme/" + name + ".git", ""},
		{"owner too long", owner + "a/widgets", ""},
		{"leading dot", "acme/.github", ""},
		{"leading hyphen", "acme/-widgets", ""},
		{"empty after suffix trim", "acme/.GIT", ""},
		{"parent after suffix trim", "acme/...git", ""},
		{"extra path segment", "acme/widgets/extra", ""},
		{"ASCII after lowercasing", "acme/Kit", "acme/kit"},
	} {
		t.Run(row.label, func(t *testing.T) { check(t, row.repo, row.want) })
	}
}
