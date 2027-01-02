package workspace

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CommitTrailers names the agent whose commits get trailers.
type CommitTrailers struct {
	Session      string
	Role         claim.Role
	Issue        string
	Repositories []string
	Email        string
}

var commitEmail = regexp.MustCompile(`^[^\s\pC"'\\@]+@[^\s\pC"'\\]+$`)

// JJConfig returns the jj configuration that writes the trailers Omp-Session and Legion-Role into each
// commit that jj describes, reverts or duplicates. In a repository whose store is at or below one of
// Repositories, a commit that jj describes also gets the trailer Dispatch. It is empty when the session's
// ID is none.
func (c CommitTrailers) JJConfig() string {
	if !claim.SessionIDRule.MatchString(c.Session) {
		return ""
	}
	lines := []string{"Omp-Session: " + c.Session}
	if claim.IsRole(c.Role) || c.Role == claim.RoleController {
		lines = append(lines, "Legion-Role: "+string(c.Role))
	}
	legions := `trailers.any(|t| t.key() == "Legion-Role")`
	if commitEmail.MatchString(c.Email) {
		legions = "(" + legions + ` || author.email() == "` + c.Email + `")`
	}
	var config strings.Builder
	config.WriteString("[templates]\n" + commitTrailersLine(lines))
	config.WriteString("revert_description = '''\nconcat(\n" +
		`  'Revert "' ++ description.first_line() ++ '"' ++ "\n",` + "\n" +
		`  "\n",` + "\n" +
		`  "This reverts commit " ++ commit_id ++ ".\n",` + "\n" +
		`  "\n",` + "\n")
	for _, line := range lines {
		config.WriteString(`  "` + line + `\n",` + "\n")
	}
	config.WriteString(")\n'''\nduplicate_description = '''\nconcat(\n  description,\n  if(description && " + legions + ", concat(\n" +
		`    if(!trailers, "\n"),` + "\n")
	for _, line := range lines {
		key, value, _ := strings.Cut(line, ": ")
		config.WriteString(`    if(!trailers.any(|t| t.key() == "` + key + `" && t.value() == "` + value + `"), "` + line + `\n"),` + "\n")
	}
	config.WriteString("  )),\n)\n'''\n")
	if claim.IsIssueKey(c.Issue) && len(c.Repositories) > 0 {
		quoted := make([]string, len(c.Repositories))
		for i, repository := range c.Repositories {
			quoted[i] = TOMLString(repository)
		}
		config.WriteString("\n[[--scope]]\n--when.repositories = [" + strings.Join(quoted, ", ") + "]\n[--scope.templates]\n" +
			commitTrailersLine(append(lines, "Dispatch: "+c.Issue)))
	}
	return config.String()
}

func commitTrailersLine(lines []string) string {
	return `commit_trailers = '"` + strings.Join(lines, `\n`) + `"'` + "\n"
}

// JJStores returns the stores of the jj repositories that an agent in the workspace dir commits to: the
// one that dir/.jj names, and the one of the clone that dir belongs to in the layout of its state
// directory. Each is resolved as jj resolves the store that it matches --when.repositories against, and
// one that cannot be read is left out.
func JJStores(dir string) []string {
	var named []string
	if store, err := workspaceRepository(filepath.Join(dir, ".jj")); err == nil {
		named = append(named, store)
	}
	if located, err := layoutWorkspace(dir); err == nil {
		named = append(named, filepath.Join(located.Clone, ".jj", "repo"))
	}
	var stores []string
	for _, store := range named {
		if resolved, err := filepath.EvalSymlinks(store); err == nil && !slices.Contains(stores, resolved) {
			stores = append(stores, resolved)
		}
	}
	return stores
}
