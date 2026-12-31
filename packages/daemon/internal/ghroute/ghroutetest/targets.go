package ghroutetest

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

func NoGitRepository[R any]() ([]R, error) { return nil, nil }

func EditedHelp(saved func([]string) (string, error), edits map[string][2]string) func([]string) (string, error) {
	return func(path []string) (string, error) {
		text, err := saved(path)
		if edit, ok := edits[strings.Join(path, " ")]; ok && err == nil {
			if !strings.Contains(text, edit[0]) {
				return "", fmt.Errorf("the saved help of %q holds no %q to edit", path, edit[0])
			}
			text = strings.Replace(text, edit[0], edit[1], 1)
		}
		return text, err
	}
}

var EditedHelps = map[string]map[string][2]string{
	"an extension and a nested alias": {
		"":   {"ALIAS COMMANDS\n", "EXTENSION COMMANDS\n  hello:         Extension hello\n\nALIAS COMMANDS\n"},
		"pr": {"\nFLAGS\n", "\nALIAS COMMANDS\n  pv2:           Alias for \"pr view -R sjawhar/legion\"\n\nFLAGS\n"},
	},
	"a repository option of pr view": {
		"pr view": {"\nINHERITED FLAGS\n", "      --mirror string    Read the pull request from this repository instead\n\nINHERITED FLAGS\n"},
	},
	"pr view's URL spelled <URL>": {
		"pr view": {"<url>", "<URL>"},
	},
}

type TargetCall struct {
	Argv     []string
	Env      map[string]string
	EditedAs string
	Owner    string
	Repo     string
	Err      string
}

func (c TargetCall) Help(saved func([]string) (string, error)) func([]string) (string, error) {
	if c.EditedAs == "" {
		return saved
	}
	edits, ok := EditedHelps[c.EditedAs]
	if !ok {
		panic(fmt.Sprintf("ghroutetest: a row is read under the edited help %q, which EditedHelps does not hold", c.EditedAs))
	}
	return EditedHelp(saved, edits)
}

var ghRepoAcme = map[string]string{"GH_REPO": "acme/widgets"}

var FailsClosedCalls = []TargetCall{
	{Argv: []string{"issue", "close", "3", "--duplicate-of", "https://github.com/sjawhar/legion/issues/5"}, Env: ghRepoAcme, Err: "more than one owner, acme (the GH_REPO value naming acme/widgets) and sjawhar"},
	{Argv: []string{"project", "link", "1", "--owner", "acme"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Err: "more than one owner"},
	{Argv: []string{"project", "unlink", "1", "--owner", "acme", "--team", "sjawhar/core"}, Err: "more than one owner"},
	{Argv: []string{"project", "link", "1", "--team", "core", "-R", "acme/widgets"}, Err: `a --team value names no owner`},
	{Argv: []string{"repo", "fork", "--org", "acme", "--", "sjawhar/legion"}, Err: "more than one owner"},
	{Argv: []string{"repo", "fork", "--", "sjawhar/legion", "--depth=1"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "clone", "--", "sjawhar/legion", "--depth=1", "--branch", "acme/w"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "clone", "--", "sjawhar/legion", "--depth=1", "-R", "acme/w"}, Err: "hands a git flag after -- to git clone"},
	{Argv: []string{"project", "unlink", "1", "--team", "sjawhar/core"}, Env: ghRepoAcme, Owner: "sjawhar"},
	{Argv: []string{"--version"}},
	{Argv: []string{"--version", "hello"}, EditedAs: "an extension and a nested alias", Err: `"--version" comes before the command's name`},
	{Argv: []string{"--version", "co"}, Err: `"--version" comes before the command's name`},
	{Argv: []string{"-R", "sjawhar/legion", "--version", "hello"}, EditedAs: "an extension and a nested alias", Err: `"--version" comes before the command's name`},
	{Argv: []string{"--help", "--version"}, Err: `"--version" comes before the command's name`},
	{Argv: []string{"stack", "view"}, Err: "the command's first word is no command gh's own help lists"},
	{Argv: []string{"ext", "exec", "hello"}, Err: "the command's first word is no command gh's own help lists"},
	{Argv: []string{"extension", "exec", "hello"}, Err: "`gh extension exec` runs another program"},
	{Argv: []string{"help", "extension", "exec"}, Err: "`gh extension exec` runs another program"},
	{Argv: []string{"issue", "edit", "1", "--add-blocked-by", "https://github.com/sjawhar/legion/issues/2", "-R", "acme/widgets"}, Err: "more than one owner"},
	{Argv: []string{"issue", "edit", "1", "--add-sub-issue", "2", "-R", "acme/widgets"}, Owner: "acme"},
	{Argv: []string{"issue", "create", "--title", "t", "--body", "b", "--parent", "https://github.com/sjawhar/legion/issues/1"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "sync", "acme/widgets", "--source", "sjawhar/legion"}, Err: "more than one owner"},
	{Argv: []string{"pr", "comment", "1", "--body", "https://github.com/sjawhar/legion/pull/2", "-R", "acme/widgets"}, Owner: "acme"},
	{Argv: []string{"pr", "comment", "1", "--body", "https://example.com/sjawhar/legion", "-R", "acme/widgets"}, Owner: "acme"},
	{Argv: []string{"repo", "edit", "acme/widgets", "--homepage", "https://github.com/sjawhar/legion"}, Owner: "acme"},
	{Argv: []string{"pr", "view", "1", "--mirror", "sjawhar/legion", "-R", "acme/widgets"}, EditedAs: "a repository option of pr view", Err: "names a repository, an owner, a team or a URL in a way this does not know"},
	{Argv: []string{"api", "graphql", "-F", "o=:owner", "-F", "r=:repo", "-f", "query=q"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"api", "repos/:owner/:repo/pulls"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"api", "graphql", "-f", "o=:owner", "-f", "query=q"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}},
	{Argv: []string{"api", "repos/{owner}/{repo}/commits/{branch}"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"agent-task", "view", "sjawhar/legion#1"}, Err: "`gh agent-task` sends the token to the Copilot API host"},
	{Argv: []string{"issue", "comment", "1", "-R", "acme/widgets", "-e"}, Err: `"--editor" runs an editor program`},
	{Argv: []string{"pr", "comment", "1", "-R", "acme/widgets", "--editor"}, Err: `"--editor" runs an editor program`},
	{Argv: []string{"secret", "set", "TOKEN", "-R", "acme/widgets", "-e", "production", "--body", "x"}, Owner: "acme"},
	{Argv: []string{"pr", "view", "sjawhar/legion#1", "-R", "acme/widgets"}, Owner: "acme"},
	{Argv: []string{"-R", "sjawhar/legion", "pr", "view", "1", "--json", "title"}, Owner: "sjawhar"},
	{Argv: []string{"--repo=sjawhar/legion", "pr", "view", "1", "--json", "title"}, Owner: "sjawhar"},
	{Argv: []string{"api", "--", "repos/sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "view", "--json", "title", "--", "https://github.com/sjawhar/legion/pull/1"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "deploy-key", "add", "key.pub", "-R", "sjawhar/legion", "--title", "-Racme/widgets"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "--json", "number", "view", "https://github.com/sjawhar/legion/pull/1"}, Err: "an option given before the command's name is refused"},
	{Argv: []string{"api", "repos/sjawhar/legion"}, Env: ghRepoAcme, Owner: "sjawhar"},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion", "--json", "title"}, Env: ghRepoAcme, Owner: "sjawhar"},
	{Argv: []string{"pr", "view", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets"}, Err: "more than one owner, acme (a -R value naming acme/widgets) and sjawhar (a URL argument naming sjawhar/legion)"},
	{Argv: []string{"repo", "view", "--json", "nameWithOwner", "sjawhar/legion"}, Env: ghRepoAcme, Owner: "sjawhar"},
	{Argv: []string{"api", "repos/sjawhar/legion", "--help=false"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=false"}, Owner: "sjawhar"},
	{Argv: []string{"--help", "pr", "view", "1", "-R", "sjawhar/legion", "--help=false"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "--help", "view", "1", "-R", "sjawhar/legion", "--help=0"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "--help"}},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=false", "-h"}},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion", "--help=maybe"}, Err: `"--help" has a value that is no boolean`},
	{Argv: []string{"--help=false", "api", "repos/sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "--org", "sjawhar", "--repos", "legion", "--body", "dummy", "-R", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "-o", "sjawhar", "-r", "legion,smoke", "--body", "dummy"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "--org", "sjawhar", "--repos", "legion,acme/widgets", "--body", "dummy"}, Err: "more than one owner"},
	{Argv: []string{"secret", "set", "TOKEN", "--user", "--repos", "legion", "--body", "dummy"}, Err: "no --org says whose"},
	{Argv: []string{"browse", "-c", "-R", "sjawhar/legion", "--no-browser"}, Owner: "sjawhar"},
	{Argv: []string{"browse", "-cnR", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"browse", "-c=abc", "-R", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"browse", "-c", "abc"}},
	{Argv: []string{"co", "https://github.com/sjawhar/legion/pull/1"}, Err: `"co" is a gh alias`},
	{Argv: []string{"pr", "pv2", "1"}, EditedAs: "an extension and a nested alias", Err: `"pv2" is a gh alias`},
	{Argv: []string{"hello", "-R", "sjawhar/legion"}, EditedAs: "an extension and a nested alias", Err: `"hello" is a gh extension`},
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion"}, EditedAs: "an extension and a nested alias", Owner: "sjawhar"},
	{Argv: []string{"pr", "ls", "-R", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"copilot"}, Err: "`gh copilot` runs another program"},
	{Argv: []string{"search", "issues", "repo:sjawhar/legion", "is:open"}, Owner: "sjawhar"},
	{Argv: []string{"search", "issues", "bug OR crash"}, Env: ghRepoAcme},
	{Argv: []string{"search", "issues", "(repo:sjawhar/legion)"}, Err: "a word of the search query is a search qualifier this cannot read for certain"},
	{Argv: []string{"search", "issues", "repo:sjawhar/legion is:open"}, Err: "is a search qualifier this cannot read for certain"},
	{Argv: []string{"search", "issues", `label:"help wanted"`}, Err: "is a search qualifier this cannot read for certain"},
	{Argv: []string{"search", "issues", "repo:sjawhar/legion", "OR", "bug"}, Err: "an OR, a NOT or a parenthesis of the search query joins the query's"},
	{Argv: []string{"search", "issues", "(", "repo:sjawhar/legion", ")"}, Err: "an OR, a NOT or a parenthesis of the search query joins the query's"},
	{Argv: []string{"search", "issues", "--", "bug", "-repo:acme/widgets"}, Err: "a -repo:, -owner:, -user: or -org: qualifier of the search query excludes an owner"},
	{Argv: []string{"search", "issues", "bug", "-repo:acme/widgets"}, Err: "a short option the command's help does not list is given to `gh search issues`"},
	{Argv: []string{"api", "search/issues?q=repo:sjawhar/legion+is:open"}, Owner: "sjawhar"},
	{Argv: []string{"api", "-X", "GET", "search/issues", "-f", "q=repo:sjawhar/legion is:open"}, Owner: "sjawhar"},
	{Argv: []string{"api", "search/issues?q=%28repo:sjawhar/legion%29"}, Err: "is a search qualifier this cannot read for certain"},
	{Argv: []string{"api", "-X", "GET", "search/issues", "-F", "q=@query.txt"}, Err: "reads the search query from a file"},
	{Argv: []string{"api", "repos/sjawhar/legion"}, Env: map[string]string{"GH_HOST": "ghe.example.com"}, Err: "GH_HOST names another host than github.com"},
	{Argv: []string{"api", "repos/sjawhar/legion"}, Env: map[string]string{"GH_HOST": "GitHub.com"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GH_TOKEN": "ghp_x"}, Err: "GH_TOKEN is set"},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GITHUB_TOKEN": "ghp_x"}, Err: "GITHUB_TOKEN is set"},
	{Argv: []string{"pr", "view", "https://github.com/sjawhar/legion/pull/1"}, EditedAs: "pr view's URL spelled <URL>", Err: "<URL>"},
	{Argv: []string{"pr", "view", "1"}, EditedAs: "pr view's URL spelled <URL>", Err: "<URL>"},
	{Argv: []string{"pr", "view", "1", "2"}, Err: "the 2nd argument has no place in `gh pr view`'s usage"},
	{Argv: []string{"pr", "list", "sjawhar/legion"}, Err: "the 1st argument has no place in `gh pr list`'s usage"},
	{Argv: []string{"api", "repos/acme/widgets", "repos/sjawhar/legion"}, Err: "the 2nd argument has no place in `gh api`'s usage"},
	{Argv: []string{"help"}},
	{Argv: []string{"help", "pr", "view"}},
	{Argv: []string{"help", "environment"}},
	{Argv: []string{"help", "co"}, Err: `"co" is a gh alias`},
	{Argv: []string{"help", "hello"}, EditedAs: "an extension and a nested alias", Err: `"hello" is a gh extension`},
	{Argv: []string{"help", "pr", "pv2"}, EditedAs: "an extension and a nested alias", Err: `"pv2" is a gh alias`},
	{Argv: []string{"-R", "acme/widgets", "help", "hello"}, EditedAs: "an extension and a nested alias", Err: `"hello" is a gh extension`},
	{Argv: []string{"help", "--bogus", "hello"}, Err: "an option given to gh help is refused: `gh help` takes only the names of commands"},
	{Argv: []string{"issue", "edit", "1", "2", "--title", "x", "-R", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/sjawhar/legion/issues/2", "--title", "x"}, Owner: "sjawhar"},
	{Argv: []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/1", "https://github.com/acme/widgets/issues/2", "--title", "x"}, Err: "more than one owner"},
	{Argv: []string{"pr", "view", "HTTPS://GITHUB.COM/sjawhar/legion/pull/1"}, Owner: "sjawhar"},
	{Argv: []string{"api", "HTTPS://API.GITHUB.COM/repos/sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"api", "HTTPS://UPLOADS.GITHUB.COM/repos/sjawhar/legion/releases/1/assets?name=x"}, Owner: "sjawhar"},
	{Argv: []string{"api", "REPOS/sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "list"}},
	{Argv: []string{"pr", "list"}, Env: ghRepoAcme, Owner: "acme"},
	{Argv: []string{"api", "graphql", "-f", "query=q", "-F", "owner=Sjawhar", "-F", "name=legion"}, Env: ghRepoAcme, Owner: "sjawhar"},
	{Argv: []string{"api", "graphql", "-f", "query=q", "-F", "o=sjawhar", "-F", "id=PRRT_x"}},
	{Argv: []string{"api", "user"}, Env: ghRepoAcme},
	{Argv: []string{"api", "graphql", "-f", "query={viewer{login}}"}, Env: ghRepoAcme},
	{Argv: []string{"pr"}},
	{Argv: nil},
	{Argv: []string{"--help"}},
	{Argv: []string{"pr", "view", "1", "--help"}},
	{Argv: []string{"pr", "view", "1", "-R", "acme/w", "-h"}},
	{Argv: []string{"api", "graphql", "-f", "query={viewer{login}}"}},
	{Argv: []string{"api", "graphql", "-F", "owner={owner}", "-f", "query=q"}, Env: ghRepoAcme, Owner: "acme"},
	{Argv: []string{"api", "repos/{owner}/{repo}/pulls"}},
	{Argv: []string{"api", "repos/{owner}/{repo}/pulls"}, Env: ghRepoAcme, Owner: "acme"},
	{Argv: []string{"auth", "status"}, Env: ghRepoAcme},
	{Argv: []string{"auth", "status", "-h", "github.com"}},
	{Argv: []string{"browse", "--commit"}},
	{Argv: []string{"search", "issues", "is:open"}, Env: ghRepoAcme},
	{Argv: []string{"api", "-X", "GET", "https://api.github.com/orgs/Acme/teams"}, Owner: "acme"},
	{Argv: []string{"pr", "-R", "sjawhar/legion", "view", "1"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "create", "--fill", "-R", "github.com/Acme/widgets"}, Owner: "acme"},
	{Argv: []string{"repo", "clone", "sjawhar/legion", "--", "--depth=1", "--branch", "acme/w"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "create", "sjawhar/new", "--private"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "create", "newrepo", "--private"}},
	{Argv: []string{"repo", "list", "Sjawhar"}, Owner: "sjawhar"},
	{Argv: []string{"search", "issues", "--owner", "acme", "bug"}, Owner: "acme"},
	{Argv: []string{"issue", "transfer", "3", "sjawhar/legion", "-R", "sjawhar/other"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "--org", "acme"}, Owner: "acme"},
	{Argv: []string{"pr", "view", "1", "-R", "Mona-Cat_Octo/widgets"}, Owner: "mona-cat_octo"},
	{Argv: []string{"pr", "view", "1", "--bogus"}, Err: "an option the command's help does not list is given to `gh pr view`"},
	{Argv: []string{"pr", "view", "1", "-Z"}, Err: "a short option the command's help does not list is given to `gh pr view`"},
	{Argv: []string{"pr", "nonexist"}, Err: "gh has no command `gh pr` and a subcommand its help does not list"},
	{Argv: []string{"nonexist"}, Err: "the command's first word is no command gh's own help lists"},
	{Argv: []string{"--bogus", "pr", "list"}, Err: "an option given before the command's name is refused"},
	{Argv: []string{"api", "repositories/12345"}, Err: "by its id"},
	{Argv: []string{"api", "https://ghe.example.com/api/v3/repos/acme/w"}, Err: "another host"},
	{Argv: []string{"api", "--hostname", "ghe.example.com", "repos/acme/w"}, Err: "another host"},
	{Argv: []string{"api", "http://api.github.com/repos/acme/w"}, Err: "is no https URL"},
	{Argv: []string{"api", "HTTP://API.GITHUB.COM/repos/acme/w"}, Err: "is no https URL"},
	{Argv: []string{"api", "ftp://api.github.com/repos/acme/w"}, Err: "is no https URL"},
	{Argv: []string{"api", "-X", "POST", "http://api.github.com/repos/acme/w/issues/1/comments"}, Err: "is no https URL"},
	{Argv: []string{"api", "https://github.com/repos/acme/widgets"}, Err: "another host"},
	{Argv: []string{"api", "https://gist.github.com/repos/acme/widgets"}, Err: "another host"},
	{Argv: []string{"api", "https://upload\u017f.github.com/repos/acme/widgets/releases/1/assets?name=x"}, Err: "the endpoint's host is another host than api.github.com or uploads.github.com"},
	{Argv: []string{"api", "http://uploads.github.com/repos/acme/widgets/releases/1/assets?name=x"}, Err: "is no https URL"},
	{Argv: []string{"pr", "view", "1", "-R", "g\u0130thub.com/acme/widgets"}, Err: "names another host than github.com"},
	{Argv: []string{"pr", "view", "https://g\u0130thub.com/acme/widgets/pull/1"}, Err: "names another host than github.com"},
	{Argv: []string{"api", "--hostname", "g\u0130thub.com", "repos/acme/w"}, Err: "names another host than github.com"},
	{Argv: []string{"api", "https://api.github.com/repos/Acme/w"}, Owner: "acme"},
	{Argv: []string{"api", "repos/../x/y"}, Err: "the endpoint names an owner that is not a GitHub login"},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GH_REPO": "../x/y"}, Err: `names another host`},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GH_REPO": "../y"}, Err: "the GH_REPO value names an owner that is not a GitHub login"},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GH_REPO": "widgets"}, Err: "names no owner"},
	{Argv: []string{"repo", "view", "widgets"}, Err: "names no owner"},
	{Argv: []string{"pr", "view", "1", "-R"}, Err: "has no value"},
	{Argv: []string{"pr", "view", "1", "-R="}, Err: "a -R value names no owner"},
	{Argv: []string{"search", "issues", "--owner", "acme", "repo:sjawhar/x"}, Err: "more than one owner"},
	{Argv: []string{"issue", "transfer", "3", "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"label", "clone", "acme/widgets", "-R", "sjawhar/legion"}, Err: "more than one owner"},
	{Argv: []string{"secret", "set", "TOKEN", "--org", "acme", "-R", "sjawhar/x"}, Err: "more than one owner"},
	{Argv: []string{"auth", "status", "-h", "ghe.example.com"}, Err: "another host"},
}

type WalkedCalls struct {
	Version string
	Calls   []TargetCall
}

const hBeforeTheCommand = `"-h" comes before the command's name, and only -R/--repo and --help may (gh can take the word after such a -h as its value`

var HBeforeTheCommandCalls = WalkedCalls{Version: "2.98.0", Calls: []TargetCall{
	{Argv: []string{"-h", "status", "config", "set", "-h", "github.com", "editor", "x"}, Err: hBeforeTheCommand},
	{Argv: []string{"-h", "status", "auth", "logout", "-h", "github.com"}, Err: hBeforeTheCommand},
	{Argv: []string{"-h", "status", "repo", "create", "acme/x", "--public"}, Err: hBeforeTheCommand},
	{Argv: []string{"auth", "-h", "status", "logout", "-h", "github.com"}, Err: hBeforeTheCommand},
	{Argv: []string{"repo", "-h", "view", "create", "acme/x", "--public"}, Err: hBeforeTheCommand},
	{Argv: []string{"-R", "acme/widgets", "-h", "pr", "view", "1"}, Err: hBeforeTheCommand},
	{Argv: []string{"-h", "pr", "view", "1", "-R", "acme/w"}, Err: hBeforeTheCommand},
	{Argv: []string{"-h", "status"}, Err: hBeforeTheCommand},
	{Argv: []string{"-R", "acme/widgets", "-h"}, Err: hBeforeTheCommand},
	{Argv: []string{"pr", "-h"}, Err: hBeforeTheCommand},
	{Argv: []string{"-h"}},
}}

var OneRepositoryCalls = []TargetCall{
	{Argv: []string{"pr", "view", "1", "-R", "sjawhar/legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"--repo=sjawhar/Legion", "pr", "view", "1"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"repo", "clone", "sjawhar/legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"repo", "clone", "github.com/sjawhar/legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"pr", "view", "https://github.com/sjawhar/legion/pull/2/files"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"search", "issues", "repo:sjawhar/legion", "is:open"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"api", "repos/sjawhar/legion/pulls/1/files"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"api", "REPOS/sjawhar/Legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"api", "https://uploads.github.com/repos/acme/widgets/releases/1/assets?name=x"}, Owner: "acme", Repo: "widgets"},
	{Argv: []string{"api", "search/issues?q=repo:sjawhar/legion+is:open"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"pr", "list"}, Env: map[string]string{"GH_REPO": "sjawhar/Legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"api", "repos/{owner}/{repo}/pulls"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Owner: "sjawhar", Repo: "legion"},
	{Argv: []string{"pr", "comment", "1", "--body", "https://github.com/acme/widgets/pull/9", "-R", "acme/widgets"}, Owner: "acme", Repo: "widgets"},
	{Argv: []string{"pr", "view", "https://github.com/sjawhar/Legion-Smoke/pull/7", "-R", "sjawhar/legion-smoke"}, Owner: "sjawhar", Repo: "legion-smoke"},
	{Argv: []string{"issue", "transfer", "3", "sjawhar/legion", "-R", "sjawhar/other"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "-o", "sjawhar", "-r", "legion,smoke", "--body", "dummy"}, Owner: "sjawhar"},
	{Argv: []string{"repo", "list", "Sjawhar"}, Owner: "sjawhar"},
	{Argv: []string{"api", "orgs/acme/teams"}, Owner: "acme"},
	{Argv: []string{"api", "users/sjawhar/repos"}, Owner: "sjawhar"},
	{Argv: []string{"search", "issues", "--owner", "acme", "bug"}, Owner: "acme"},
	{Argv: []string{"search", "issues", "org:sjawhar"}, Owner: "sjawhar"},
	{Argv: []string{"project", "link", "1", "--team", "sjawhar/core"}, Owner: "sjawhar"},
	{Argv: []string{"secret", "set", "TOKEN", "--org", "acme"}, Owner: "acme"},
	{Argv: []string{"api", "graphql", "-f", "query=q", "-F", "owner=Sjawhar", "-F", "name=legion"}, Owner: "sjawhar"},
	{Argv: []string{"api", "repos/sjawhar/{repo}/pulls"}, Env: map[string]string{"GH_REPO": "sjawhar/legion"}, Owner: "sjawhar"},
	{Argv: []string{"pr", "list"}},
	{Argv: []string{"api", "user"}},
}

var RefusalAdvice = map[string]string{
	"pr view 1 --bogus":              "pass -R <owner>/<repo>",
	"api repositories/12345":         "name it in the endpoint, repos/<owner>/<repo>/…",
	"pr --json n view 1":             "pass -R <owner>/<repo>",
	"co 1":                           "run the gh command it stands for, with -R <owner>/<repo>",
	"copilot":                        "run gh's own commands, with -R <owner>/<repo>",
	"search issues (repo:acme/w)":    "pass -R <owner>/<repo>",
	"api search/issues?q=(repo:a/b)": "name it in the endpoint",
}

func sentBy(steps ...func(*leakguard.GhSent)) *leakguard.GhSent {
	sent := &leakguard.GhSent{}
	for _, step := range steps {
		step(sent)
	}
	return sent
}

func sentNames(option, path, field string, use leakguard.StdinUse) func(*leakguard.GhSent) {
	return func(sent *leakguard.GhSent) { sent.Names(option, path, field, use) }
}

func sentUsesStdin(use leakguard.StdinUse) func(*leakguard.GhSent) {
	return func(sent *leakguard.GhSent) { sent.UsesStdin(use) }
}

type SentFileCall struct {
	Name string
	Argv []string
	Want *leakguard.GhSent
}

var SentFileCalls = []SentFileCall{
	{
		Name: "a short cluster whose last letter is the option",
		Argv: []string{"pr", "create", "-R", "acme/widgets", "-dF", "body.md"},
		Want: sentBy(sentNames("--body-file", "body.md", "", leakguard.StdinText)),
	},
	{
		Name: "a short option with its value attached by an equals sign",
		Argv: []string{"pr", "create", "-R", "acme/widgets", "-F=body.md"},
		Want: sentBy(sentNames("--body-file", "body.md", "", leakguard.StdinText)),
	},
	{
		Name: "a separate --body-file",
		Argv: []string{"pr", "comment", "1", "-R", "acme/widgets", "--body-file", "body.md"},
		Want: sentBy(sentNames("--body-file", "body.md", "", leakguard.StdinText)),
	},
	{
		Name: "gh api's field read from a file",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "--method", "PATCH", "-F", "body=@body.md"},
		Want: sentBy(sentNames("--field", "body.md", "body", leakguard.StdinField)),
	},
	{
		Name: "gh api's request body",
		Argv: []string{"api", "repos/acme/widgets/pulls", "--input", "request.json"},
		Want: sentBy(sentNames("--input", "request.json", "", leakguard.StdinRequestBody)),
	},
	{
		Name: "a raw field, which sends its value literally",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "-f", "body=@body.md"},
		Want: sentBy(),
	},
	{
		Name: "a field given a literal value",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "-F", "body=text"},
		Want: sentBy(),
	},
	{
		Name: "a body option whose value is standard input",
		Argv: []string{"pr", "comment", "1", "-R", "acme/widgets", "--body-file", "-"},
		Want: sentBy(sentNames("--body-file", "-", "", leakguard.StdinText)),
	},
	{
		Name: "a short option whose value is standard input",
		Argv: []string{"pr", "create", "-R", "acme/widgets", "-F", "-"},
		Want: sentBy(sentNames("--body-file", "-", "", leakguard.StdinText)),
	},
	{
		Name: "a field read from standard input",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "-F", "body=@-"},
		Want: sentBy(sentNames("--field", "-", "body", leakguard.StdinField)),
	},
	{
		Name: "a GraphQL query read from standard input",
		Argv: []string{"api", "graphql", "-F", "query=@-"},
		Want: sentBy(sentNames("--field", "-", "query", leakguard.StdinField)),
	},
	{
		Name: "a GraphQL query read from standard input beside a request body on it",
		Argv: []string{"api", "graphql", "--input", "-", "-F", "query=@-"},
		Want: sentBy(sentNames("--field", "-", "query", leakguard.StdinField),
			sentNames("--input", "-", "", leakguard.StdinRequestBody)),
	},
	{
		Name: "gh workflow run's field read from standard input",
		Argv: []string{"workflow", "run", "ci.yaml", "-R", "acme/widgets", "-F", "notes=@-"},
		Want: sentBy(sentNames("--field", "-", "notes", leakguard.StdinField)),
	},
	{
		Name: "gh api's request body on standard input",
		Argv: []string{"api", "repos/acme/widgets/pulls", "--input", "-"},
		Want: sentBy(sentNames("--input", "-", "", leakguard.StdinRequestBody)),
	},
	{
		Name: "gh workflow run's inputs as JSON on standard input",
		Argv: []string{"workflow", "run", "ci.yaml", "-R", "acme/widgets", "--json"},
		Want: sentBy(sentUsesStdin(leakguard.StdinRequestBody)),
	},
	{
		Name: "gh workflow run's --json=true, which sends standard input as its inputs",
		Argv: []string{"workflow", "run", "ci.yaml", "-R", "acme/widgets", "--json=true"},
		Want: sentBy(sentUsesStdin(leakguard.StdinRequestBody)),
	},
	{
		Name: "gh workflow run's --json whose last value is false",
		Argv: []string{"workflow", "run", "ci.yaml", "-R", "acme/widgets", "--json", "--json=false"},
		Want: sentBy(),
	},
	{
		Name: "gh workflow run's --json beside a field read from standard input",
		Argv: []string{"workflow", "run", "ci.yaml", "-R", "acme/widgets", "--json", "-F", "notes=@-"},
		Want: sentBy(sentNames("--field", "-", "notes", leakguard.StdinField),
			sentUsesStdin(leakguard.StdinRequestBody)),
	},
	{
		Name: "another command's --json, which names the fields to print",
		Argv: []string{"pr", "list", "-R", "acme/widgets", "--json", "number"},
		Want: sentBy(),
	},
	{
		Name: "two fields read from standard input",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "-F", "title=@-", "-F", "body=@-"},
		Want: sentBy(sentNames("--field", "-", "title", leakguard.StdinField),
			sentNames("--field", "-", "body", leakguard.StdinField)),
	},
	{
		Name: "two different options naming standard input",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "--input", "-", "-F", "body=@-"},
		Want: sentBy(sentNames("--field", "-", "body", leakguard.StdinField),
			sentNames("--input", "-", "", leakguard.StdinRequestBody)),
	},
	{
		Name: "the same file named twice",
		Argv: []string{"api", "repos/acme/widgets/pulls/1", "-F", "body=@body.md", "--input", "body.md"},
		Want: sentBy(sentNames("--field", "body.md", "body", leakguard.StdinField)),
	},
}

const OctocatNotServed = `the role's GitHub App is not installed on "octocat"`

func WriteRoutedBundle(t testing.TB) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "gh")
	expires := time.Now().Add(time.Hour)
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{
		Default: "acme",
		Dirs: map[string]ghconfig.Rendered{
			"acme":    ghconfig.Render("ghs_acme_write", "implement", expires),
			"sjawhar": ghconfig.Render("ghs_sjawhar_write", "implement", expires),
		},
		Pairs: []ghrepo.Rename{ghrepo.MustRename("octocat/moved", "sjawhar/moved"), ghrepo.MustRename("sjawhar/gone", "nobody/gone")},
	}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	return root
}

func RoutedPane(root string) map[string]string {
	return map[string]string{"GH_CONFIG_DIR": ghconfig.Dir(root, "acme"), "LEGION_GH_OWNERS_DIR": root}
}

type RoutedCall struct {
	Argv []string
	Env  map[string]string
	Dir  string
	Err  string
}

func RoutedCalls(root string) []RoutedCall {
	pane := RoutedPane(root)
	return []RoutedCall{
		{Argv: []string{"search", "issues", "owner:octocat", "org:hubot"}, Env: pane, Dir: pane["GH_CONFIG_DIR"]},
		{Argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", "org=hubot", "-f", "query=query($owner:String!,$org:String!){a:repositoryOwner(login:$owner){login} b:organization(login:$org){login}}"}, Env: pane, Dir: pane["GH_CONFIG_DIR"]},
		{Argv: []string{"api", "--allow-escape-sequences", "repos/octocat/hello/actions/jobs/1/logs"}, Env: pane, Dir: pane["GH_CONFIG_DIR"]},
		{Argv: []string{"repo", "view", "octocat/hello", "--json", "name"}, Err: OctocatNotServed},
		{Argv: []string{"issue", "create", "-R", "octocat/hello", "--title", "t", "--body", "b"}, Env: pane, Err: OctocatNotServed},
		{Argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", `query=mutation{addStar(input:{starrableId:"x"}){clientMutationId}}`}, Env: pane, Err: OctocatNotServed},
		{Argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", "org=sjawhar", "-f", "query={viewer{login}}"}, Env: pane, Err: OctocatNotServed},
		{Argv: []string{"repo", "view", "sjawhar/gone", "--json", "name"}, Env: pane, Err: "the configured rename sjawhar/gone -> nobody/gone"},
		{Argv: []string{"repo", "view", "octocat/moved", "--json", "name"}, Env: pane, Dir: ghconfig.Dir(root, "sjawhar")},
	}
}

var SelectorKindPane = map[string]string{"GH_CONFIG_DIR": "/owners/acme", "LEGION_GH_OWNERS_DIR": "/owners"}

func ServesAcmeAndSjawhar(owner, _ string) (string, error) {
	if owner == "acme" || owner == "sjawhar" {
		return ghconfig.Dir("/owners", owner), nil
	}
	return "", &leakguard.OwnerNotServedError{Owner: owner, OwnersDir: "/owners"}
}

var SelectorKindReleases = []string{"2.98.0", "2.104.0"}

type SelectorKindRead struct {
	Leaf, Kind string
	Argv       []string
	Env        map[string]string
	Refused    bool
}

func (r SelectorKindRead) Of(owner string) (argv []string, env map[string]string) {
	argv = make([]string, len(r.Argv))
	for i, word := range r.Argv {
		argv[i] = strings.ReplaceAll(word, "octocat", owner)
	}
	env = maps.Clone(SelectorKindPane)
	for key, value := range r.Env {
		env[key] = strings.ReplaceAll(value, "octocat", owner)
	}
	return argv, env
}

var SelectorKindReads = func() []SelectorKindRead {
	const viaRepo = "option --repo (repository)"
	reads := []SelectorKindRead{
		{Leaf: "pr view", Kind: "argument url", Argv: []string{"pr", "view", "https://github.com/octocat/hello/pull/1", "--json", "number"}},
		{Leaf: "pr view", Kind: viaRepo, Argv: []string{"pr", "view", "1", "-R", "octocat/hello", "--json", "number"}},
		{Leaf: "pr list", Kind: viaRepo, Argv: []string{"pr", "list", "-R", "octocat/hello"}},
		{Leaf: "pr diff", Kind: "argument url", Argv: []string{"pr", "diff", "https://github.com/octocat/hello/pull/1"}},
		{Leaf: "pr diff", Kind: viaRepo, Argv: []string{"pr", "diff", "1", "-R", "octocat/hello"}},
		{Leaf: "pr checks", Kind: "argument url", Argv: []string{"pr", "checks", "https://github.com/octocat/hello/pull/1"}},
		{Leaf: "pr checks", Kind: viaRepo, Argv: []string{"pr", "checks", "1", "-R", "octocat/hello"}},
		{Leaf: "pr status", Kind: viaRepo, Argv: []string{"pr", "status", "-R", "octocat/hello"}},
		{Leaf: "run view", Kind: viaRepo, Argv: []string{"run", "view", "1", "-R", "octocat/hello"}},
		{Leaf: "run list", Kind: viaRepo, Argv: []string{"run", "list", "-R", "octocat/hello"}},
		{Leaf: "issue view", Kind: "argument url", Argv: []string{"issue", "view", "https://github.com/octocat/hello/issues/1", "--json", "number"}},
		{Leaf: "issue view", Kind: viaRepo, Argv: []string{"issue", "view", "1", "-R", "octocat/hello"}},
		{Leaf: "issue list", Kind: viaRepo, Argv: []string{"issue", "list", "-R", "octocat/hello"}},
		{Leaf: "issue status", Kind: viaRepo, Argv: []string{"issue", "status", "-R", "octocat/hello"}},
		{Leaf: "repo view", Kind: "argument repository", Argv: []string{"repo", "view", "octocat/hello", "--json", "name"}},
		{Leaf: "repo list", Kind: "argument owner", Argv: []string{"repo", "list", "octocat", "--json", "name"}},
		{Leaf: "release view", Kind: viaRepo, Argv: []string{"release", "view", "v1", "-R", "octocat/hello"}},
		{Leaf: "release list", Kind: viaRepo, Argv: []string{"release", "list", "-R", "octocat/hello"}},
		{Leaf: "workflow view", Kind: viaRepo, Argv: []string{"workflow", "view", "ci.yml", "-R", "octocat/hello"}},
		{Leaf: "workflow list", Kind: viaRepo, Argv: []string{"workflow", "list", "-R", "octocat/hello"}},
		{Leaf: "label list", Kind: viaRepo, Argv: []string{"label", "list", "-R", "octocat/hello"}},
		{Leaf: "cache list", Kind: viaRepo, Argv: []string{"cache", "list", "-R", "octocat/hello"}},
		{Leaf: "search code", Kind: viaRepo, Argv: []string{"search", "code", "hello", "--repo", "octocat/hello"}},
		{Leaf: "search code", Kind: "option --owner (owner)", Argv: []string{"search", "code", "hello", "--owner", "octocat"}},
		{Leaf: "search commits", Kind: viaRepo, Argv: []string{"search", "commits", "fix", "--repo", "octocat/hello"}},
		{Leaf: "search commits", Kind: "option --owner (owner)", Argv: []string{"search", "commits", "fix", "--owner", "octocat"}},
		{Leaf: "search issues", Kind: viaRepo, Argv: []string{"search", "issues", "bug", "--repo", "octocat/hello"}},
		{Leaf: "search issues", Kind: "option --owner (owner)", Argv: []string{"search", "issues", "bug", "--owner", "octocat"}},
		{Leaf: "search issues", Kind: "option --project (owner/name)", Argv: []string{"search", "issues", "--project", "octocat/1", "--json", "number"}},
		{Leaf: "search prs", Kind: viaRepo, Argv: []string{"search", "prs", "fix", "--repo", "octocat/hello"}},
		{Leaf: "search prs", Kind: "option --owner (owner)", Argv: []string{"search", "prs", "fix", "--owner", "octocat"}},
		{Leaf: "search prs", Kind: "option --project (owner/name)", Argv: []string{"search", "prs", "--project", "octocat/1", "--json", "number"}},
		{Leaf: "search repos", Kind: "option --owner (owner)", Argv: []string{"search", "repos", "--owner", "octocat", "--json", "name"}},
		{Leaf: "api", Kind: "endpoint repos/<owner>/<repo>/…", Argv: []string{"api", "repos/octocat/hello/pulls"}},
		{Leaf: "api", Kind: "endpoint repos/<owner>/<repo>", Argv: []string{"api", "repos/octocat/hello"}},
		{Leaf: "api", Kind: "endpoint orgs/<owner>", Argv: []string{"api", "orgs/octocat"}},
		{Leaf: "api", Kind: "endpoint users/<owner>", Argv: []string{"api", "users/octocat"}},
		{Leaf: "api", Kind: "GraphQL variable owner", Argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", "query=query($owner: String!) { repositoryOwner(login: $owner) { login } }"}},
		{Leaf: "api", Kind: "GraphQL variable org", Argv: []string{"api", "graphql", "-f", "org=octocat", "-f", "query=query($org: String!) { organization(login: $org) { login } }"}},
		{Leaf: "api", Kind: "GraphQL variable organization", Argv: []string{"api", "graphql", "-f", "organization=octocat", "-f", "query=query($organization: String!) { organization(login: $organization) { login } }"}},
		{Leaf: "api", Kind: "GraphQL variable login", Argv: []string{"api", "graphql", "-f", "login=octocat", "-f", "query=query($login: String!) { user(login: $login) { login } }"}},
		{Leaf: "pr list", Kind: "GH_REPO", Argv: []string{"pr", "list"}, Env: map[string]string{"GH_REPO": "octocat/hello"}},
		{Leaf: "api", Kind: "endpoint https://api.github.com/…", Argv: []string{"api", "https://api.github.com/repos/octocat/hello"}, Refused: true},
		{Leaf: "api", Kind: "a search endpoint's q field", Argv: []string{"api", "search/issues", "-f", "q=repo:octocat/hello"}, Refused: true},
	}
	for _, qualifier := range []string{"repo:octocat/hello", "owner:octocat", "user:octocat", "org:octocat"} {
		for _, leaf := range []string{"search code", "search commits", "search issues", "search prs", "search repos"} {
			reads = append(reads, SelectorKindRead{Leaf: leaf, Kind: "argument query", Argv: append(strings.Fields(leaf), qualifier)})
		}
		reads = append(reads, SelectorKindRead{Leaf: "api", Kind: "endpoint search/<kind>?q=…", Argv: []string{"api", "search/issues?q=" + qualifier}})
	}
	return reads
}()

type LeafCommandCall struct {
	Argv, Command []string
}

var LeafCommandCalls = []LeafCommandCall{
	{[]string{"pr", "ls", "-R", "sjawhar/legion"}, []string{"pr", "list"}},
	{[]string{"-R", "sjawhar/legion", "pr", "view", "1", "--help"}, []string{"pr", "view"}},
	{[]string{"api", "repos/sjawhar/legion"}, []string{"api"}},
	{[]string{"help", "pr", "view"}, nil},
}

const MadeUpToken = "zqtoken0123"

type PrintedSelectorCall struct {
	Argv  []string
	Env   map[string]string
	Names string
}

var PrintedSelectorCalls = func() map[string]PrintedSelectorCall {
	at := "@"
	pane := map[string]string{"GH_CONFIG_DIR": "/owners/acme", "LEGION_GH_OWNERS_DIR": "/owners"}
	with := func(extra map[string]string) map[string]string {
		env := maps.Clone(pane)
		maps.Copy(env, extra)
		return env
	}
	tokenURL := func(host string) string {
		return "https://x-access-token:" + MadeUpToken + at + host + "/acme/widgets"
	}
	const kindWords = "holds an \"@\", a \":\", a \"?\" or a \"#\" where a GitHub repository's name holds none"
	schemeless := map[string]string{
		"a user name and a token":             "x-access-token:" + MadeUpToken + at + "ghe.example.com/acme/widgets",
		"a token as the user":                 MadeUpToken + at + "ghe.example.com/acme/widgets",
		"a token in the query":                "ghe.example.com/acme/widgets?t=" + MadeUpToken,
		"a token in the fragment":             "ghe.example.com/acme/widgets#" + MadeUpToken,
		"a user and password on www.github":   "x-access-token:" + MadeUpToken + at + "www.github.com/acme/widgets",
		"a user and password on github.com":   "x-access-token:" + MadeUpToken + at + "github.com/acme/widgets",
		"an scp-like token":                   MadeUpToken + at + "github.com:acme/widgets",
		"a space before the @, with a scheme": "https://x-access-token:zq tok0123" + at + "github.com/acme/widgets",
	}
	calls := map[string]PrintedSelectorCall{
		"GH_REPO with user info":      {[]string{"pr", "list"}, with(map[string]string{"GH_REPO": tokenURL("ghe.example.com")}), "the GH_REPO value holds a user name or a password"},
		"-R with user info":           {[]string{"pr", "list", "-R", tokenURL("ghe.example.com")}, with(nil), "a -R value holds a user name or a password"},
		"-R with user info on github": {[]string{"pr", "list", "-R", tokenURL("github.com")}, with(nil), "a -R value holds a user name or a password"},
		"-R on another host":          {[]string{"pr", "list", "-R", "https://ghe.example.com/" + MadeUpToken + "/widgets"}, with(nil), "a -R value names another host than github.com"},
		"GH_REPO on another host":     {[]string{"pr", "list"}, with(map[string]string{"GH_REPO": "ghe.example.com/" + MadeUpToken + "/widgets"}), "the GH_REPO value names another host than github.com"},
	}
	for shape, value := range schemeless {
		calls["-R, "+shape] = PrintedSelectorCall{[]string{"pr", "list", "-R", value}, with(nil), "a -R value " + kindWords}
		calls["GH_REPO, "+shape] = PrintedSelectorCall{[]string{"pr", "list"}, with(map[string]string{"GH_REPO": value}), "the GH_REPO value " + kindWords}
	}
	return calls
}()
