package ghroute

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

var ghHelpDir = filepath.Join("..", "..", "cmd", "legion", "testdata", "gh-help")

var savedGhHelp = ghroutetest.SavedHelp(ghHelpDir)

var noGitRepository = ghroutetest.NoGitRepository[Remote]

func ghHelpWhat(path []string) string {
	return "`" + strings.Join(append([]string{"gh"}, path...), " ") + "`"
}

func TestParseGhHelpReadsRealGhHelp(t *testing.T) {
	t.Parallel()
	read := func(path ...string) ghCommand {
		t.Helper()
		text, err := savedGhHelp(path)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := parseGhHelp(path, ghHelpWhat(path), text)
		if err != nil {
			t.Fatalf("parseGhHelp(%q): %v", path, err)
		}
		return cmd
	}
	kind := func(slot ghSlot) string {
		kind, unknown := slot.kind()
		if unknown != "" {
			return "unknown <" + unknown + ">"
		}
		return kind
	}
	for _, group := range [][]string{{}, {"pr"}, {"repo"}, {"repo", "deploy-key"}, {"search"}} {
		if cmd := read(group...); !cmd.group || !slices.Equal(cmd.path, group) {
			t.Errorf("gh %s's help reads as %+v, want the group %q", strings.Join(group, " "), cmd, group)
		}
	}
	if gh := read(); !gh.ghAliases["co"] || gh.ghAliases["pr"] || len(gh.extensions) != 0 {
		t.Errorf("gh's own help lists the aliases %v and the extensions %v, want gh's default alias co alone", gh.ghAliases, gh.extensions)
	}
	if gh := read(); !gh.listed["pr"] || !gh.listed["api"] || !gh.listed["copilot"] || !gh.listed["environment"] || gh.listed["stack"] || gh.listed["cs"] {
		t.Errorf("gh's own help lists %v, want its commands and help topics, and no official-extension stub or cobra alias", gh.listed)
	}
	view := read("pr", "view")
	if _, h := view.shorts['h']; view.group || !view.flags["json"].value || view.flags["web"].value || !view.readsGHRepo() || view.shorts['R'] != "repo" || h {
		t.Errorf("gh pr view reads as %+v", view)
	}
	if len(view.slots) != 1 || kind(view.slots[0]) != "url" {
		t.Errorf("gh pr view's arguments read as %+v, want one URL-capable slot", view.slots)
	}
	if ls := read("pr", "ls"); !slices.Equal(ls.path, []string{"pr", "list"}) || ls.group {
		t.Errorf("gh pr ls reads as %+v, want its command, pr list, whose help lists the alias", ls)
	}
	if add := read("repo", "deploy-key", "add"); !add.flags["title"].value || add.group {
		t.Errorf("gh repo deploy-key add reads as %+v, want --title taking a value", add)
	}
	if view.flags["repo"].selects != "repository" || view.flags["json"].selects != "" || view.flags["web"].selects != "nothing" {
		t.Errorf("gh pr view's -R selects %q, --json %q and --web %q, want a repository, none of the table's, and nothing", view.flags["repo"].selects, view.flags["json"].selects, view.flags["web"].selects)
	}
	if edit := read("issue", "edit"); edit.flags["add-blocked-by"].selects != "url" || edit.flags["parent"].selects != "url" || edit.flags["title"].selects != "" {
		t.Errorf("gh issue edit's --add-blocked-by selects %q, --parent %q and --title %q, want an issue's URL, an issue's URL, and none of the table's", edit.flags["add-blocked-by"].selects, edit.flags["parent"].selects, edit.flags["title"].selects)
	}
	if create := read("repo", "create"); kind(create.slots[0]) != "new-repository" {
		t.Errorf("gh repo create's argument reads as %+v, want the repository it creates", create.slots)
	}
	if clone := read("repo", "clone"); !clone.passthrough || len(clone.slots) != 2 || kind(clone.slots[0]) != "repository" || kind(clone.slots[1]) != "" {
		t.Errorf("gh repo clone reads as %+v, want a repository slot, a directory and a -- passthrough", clone)
	}
	if transfer := read("issue", "transfer"); len(transfer.slots) != 2 || kind(transfer.slots[1]) != "second-repository" {
		t.Errorf("gh issue transfer reads as %+v, want its destination a second repository", transfer.slots)
	}
	if browse := read("browse"); !browse.flags["commit"].value || !browse.flags["commit"].optional || browse.shorts['c'] != "commit" || kind(browse.slots[0]) != "number" {
		t.Errorf("gh browse reads as %+v, want -c, --commit taking a value only after = and an argument naming a repository only as OWNER/REPO#N", browse)
	}
	if status := read("auth", "status"); status.shorts['h'] != "hostname" {
		t.Errorf("gh auth status's -h reads as %q, want --hostname", status.shorts['h'])
	}
	if edit := read("issue", "edit"); len(edit.slots) != 1 || kind(edit.slots[0]) != "url" || edit.slots[0].variadic || !edit.slots[0].takesMany() {
		t.Errorf("gh issue edit reads as %+v, want one URL-capable slot of one or more arguments spelled with no ...", edit.slots)
	}
	if search := read("search", "issues"); search.readsGHRepo() || kind(search.slots[0]) != "query" {
		t.Errorf("gh search issues reads as %+v, want a query and no inherited -R", search)
	}
	if set := read("secret", "set"); set.flags["repos"].placeholder != "repositories" || !set.flags["org"].value || kind(set.slots[0]) != "" {
		t.Errorf("gh secret set reads as %+v, want --repos repositories, --org taking a value and a secret's name", set)
	}
	drift, err := ghroutetest.EditedHelp(savedGhHelp, ghroutetest.EditedHelps["pr view's URL spelled <URL>"])([]string{"pr", "view"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd, err := parseGhHelp([]string{"pr", "view"}, "`gh pr view`", drift); err != nil || kind(cmd.slots[0]) != "unknown <URL>" {
		t.Errorf("pr view's help spelling <URL> reads as %+v, %v; want its argument of a kind this does not know", cmd.slots, err)
	}

	co, err := savedGhHelp([]string{"co"})
	if err != nil {
		t.Fatal(err)
	}
	prView := []string{"pr", "view"}
	for _, tc := range []struct {
		name string
		path []string
		help string
		want string
	}{
		{"no usage", prView, "FLAGS\n  --help   Show help for command\n", "names no usage"},
		{"no --help", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  -w, --web   Open\n", "lists no --help"},
		{"an option line it cannot read", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n  -w --web   Open\n", "cannot read the options"},
		{"a line of an options section naming no option", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n           for this command\n", "names no option"},
		{"an option at the margin of an options section", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n-w, --web   Open\n", "at the margin of its FLAGS"},
		{"an optional-value marker that names no type", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n  -w, --web [=true|false]   Open\n", "optional-value marker names no type"},
		{"an option listed twice", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  -w, --web   Open\n\nINHERITED FLAGS\n  --help   Show help\n  --web string   Open\n", "lists --web again"},
		{"a shorthand listed twice", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n  -w, --web   Open\n  -w, --watch   Watch\n", "already gives --web"},
		{"an option line marking its option boolean and naming a value", prView, "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --help   Show help\n  -w, --web[=true|false] string   Open\n", "marks its option boolean and names a value"},
		{"a parent's help", prView, "USAGE\n  gh pr <command> [flags]\n", "gh has no command"},
		{"gh co's, pr checkout's, which lists no alias co", []string{"co"}, co, "is a gh alias"},
		{"a passthrough leaf passing on something it does not know", []string{"repo", "archive"}, "USAGE\n  gh repo archive [<repository>] [-- <git-args>...]\n\nFLAGS\n  --help   Show help\n", `passes "<git-args>" on after ` + "`--`"},
	} {
		if _, err := parseGhHelp(tc.path, ghHelpWhat(tc.path), tc.help); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseGhHelp of %s = %v, want an error containing %q", tc.name, err, tc.want)
		}
	}
	if count, err := parseGhHelp(prView, "`gh pr view`", "USAGE\n  gh pr view [flags]\n\nFLAGS\n  -v, --verbose count   More\n\nINHERITED FLAGS\n  --help   Show help\n"); err != nil || !count.flags["verbose"].uncertain {
		t.Errorf("a count option reads as %+v, %v; want an option whose arity its help does not say", count.flags, err)
	}
	if later, err := parseGhHelp(prView, "`gh pr view`", "USAGE\n  gh pr view [flags]\n\nFLAGS\n  --mirror string   Read the pull request from this repository instead\n  --notes string   Notes\n\nINHERITED FLAGS\n  --help   Show help\n"); err != nil || later.flags["mirror"].selects != "unknown" || later.flags["notes"].selects != "" {
		t.Errorf("a later gh's options read as %+v, %v; want --mirror, which names a repository, unknown and --notes none of the table's", later.flags, err)
	}
	for _, tc := range []struct{ path, help string }{
		{"repo clone", "USAGE\n  gh repo clone <repository> [<directory>] [-- <git-args>...]\n\nFLAGS\n  --help   Show help\n"},
		{"repo fork", "USAGE\n  gh repo fork [<repository>] [-- <git-flags>...] [flags]\n\nFLAGS\n  --clone   Clone the fork\n  --help   Show help\n"},
		{"gist clone", "USAGE\n  gh gist clone <gist> [<directory>] [-- <args>...]\n\nFLAGS\n  --help   Show help\n"},
		{"repo clone", "USAGE\n  gh repo clone <repository> [<directory>] [-- <gitflags>...]\n\nFLAGS\n  --help   Show help\n"},
	} {
		cmd, err := parseGhHelp(strings.Fields(tc.path), ghHelpWhat(strings.Fields(tc.path)), tc.help)
		if err != nil || !cmd.passesGitFlags {
			t.Errorf("%s's help %q reads as passesGitFlags=%v, %v; want its passed-on arguments judged as git clone's flags", tc.path, tc.help, cmd.passesGitFlags, err)
			continue
		}
		if _, err := cmd.parse([]string{"acme/widgets", "--", "-c", "http.https://github.com/.sslVerify=false"}); err == nil || !strings.Contains(err.Error(), "hands a git flag after -- to git clone") {
			t.Errorf("%s under the help %q took -- -c ...: %v, want it refused", tc.path, tc.help, err)
		}
	}
}

func TestEveryArgumentGhsReferenceNamesIsOfAKnownKind(t *testing.T) {
	t.Parallel()
	refused := map[string]bool{"args": true, "command": true, "flags": true, "...": true, "public": true, "private": true, "org": true, "endpoint": true}
	for name := range refused {
		if _, known := ghSlotKinds[name]; known {
			t.Errorf("ghSlotKinds knows <%s>, which TargetOf refuses on purpose", name)
		}
	}
	singular := map[string]bool{"alias": true}
	leaves, many := 0, 0
	for _, usage := range ghReferenceUsages(t) {
		if ghUsageNamesSubcommands(usage.args) {
			continue
		}
		leaves++
		spelled := "gh " + strings.Join(usage.path, " ") + " " + usage.args
		slots, _ := ghSlots(usage.path, usage.args)
		for _, slot := range slots {
			for _, arg := range slot.args {
				switch {
				case !arg.known && !refused[arg.name]:
					t.Errorf("`%s` names <%s>, of no kind the tables know", spelled, arg.name)
				case arg.known && strings.HasSuffix(arg.name, "s") && !singular[arg.name] && !arg.kind.many:
					t.Errorf("`%s` names <%s>, a plural, which the tables take as one argument", spelled, arg.name)
				}
			}
			if slot.takesMany() {
				many++
				if placed, ok := (&ghCommand{slots: slots}).slotsFor(len(slots) + 1); !ok || !slices.ContainsFunc(placed, func(s ghSlot) bool { return slices.Equal(s.args, slot.args) }) {
					t.Errorf("`%s` takes one or more arguments in %v, and %d arguments do not fit its usage there: %v", spelled, slot.args, len(slots)+1, placed)
				}
			}
		}
	}
	if leaves < 150 || many < 10 {
		t.Errorf("gh's reference lists %d commands this reads and %d arguments taking more than one, want every one of its at least 150 and 10", leaves, many)
	}
}

func TestEveryOptionGhsReferenceNamesARepositoryWithIsInTheTable(t *testing.T) {
	t.Parallel()
	options, mentioning := 0, 0
	for _, usage := range ghReferenceUsages(t) {
		for _, line := range usage.flags {
			cmd := ghCommand{flags: map[string]ghFlag{}, shorts: map[byte]string{}}
			if err := cmd.addFlag(line); err != nil {
				t.Fatalf("gh %s: %v", strings.Join(usage.path, " "), err)
			}
			for name, flag := range cmd.flags {
				options++
				if flag.value && (ghMentionsSelector.MatchString(flag.description) || ghMentionsSelector.MatchString(flag.placeholder)) {
					mentioning++
				}
				if kind := ghOptionKind(usage.path, name, flag); kind == "unknown" {
					t.Errorf("gh %s's --%s %s (%q) names a repository, an owner or a URL, and ghOptionKinds holds no kind for it", strings.Join(usage.path, " "), name, flag.placeholder, flag.description)
				}
			}
		}
	}
	for key, kind := range ghOptionKinds {
		if kind == "nothing" && regexp.MustCompile(`(?i)repo|owner|org`).MatchString(key[strings.LastIndex(key, " ")+1:]) {
			t.Errorf("ghOptionKinds names %q as naming nothing, while its placeholder names a repository or an owner", key)
		}
	}
	if options < 1000 || mentioning < 50 {
		t.Errorf("gh's reference lists %d options and %d naming a repository, an owner or a URL, want every one of its at least 1000 and 50", options, mentioning)
	}
}

type ghReferenceUsage struct {
	path  []string
	args  string
	flags []string
}

func ghReferenceUsages(t *testing.T) []ghReferenceUsage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(ghHelpDir, "reference.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var usages []ghReferenceUsage
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "#") {
			words := strings.Fields(strings.Trim(strings.TrimSpace(strings.TrimLeft(line, "#")), "`"))
			if len(words) < 2 || words[0] != "gh" {
				continue
			}
			n := 1
			for n < len(words) && ghCommandWord.MatchString(words[n]) {
				n++
			}
			usages = append(usages, ghReferenceUsage{path: words[1:n], args: strings.Join(words[n:], " ")})
			continue
		}
		if len(usages) > 0 && ghFlagLine.MatchString(line) {
			usages[len(usages)-1].flags = append(usages[len(usages)-1].flags, line)
		}
	}
	return usages
}

func TestGhTargetOfFailsClosed(t *testing.T) {
	t.Parallel()
	const remoteToken = "x-access-token:madeUpRemoteToken0123"
	walked := ghroutetest.HBeforeTheCommandCalls
	for _, table := range []struct {
		calls []ghroutetest.TargetCall
		help  func([]string) (string, error)
	}{
		{calls: ghroutetest.FailsClosedCalls, help: savedGhHelp},
		{calls: walked.Calls, help: savedGhHelpOf(t, walked.Version)},
	} {
		for _, tc := range table.calls {
			target, err := TargetOf(tc.Argv, tc.Env, tc.Help(table.help), noGitRepository, ghroutetest.OwnersOwnDirectories)
			switch {
			case tc.Err != "":
				if err == nil || !strings.Contains(err.Error(), tc.Err) {
					t.Errorf("TargetOf(%q, %v) = %+v, %v; want a refusal containing %q", tc.Argv, tc.Env, target, err, tc.Err)
				} else if user, password, _ := strings.Cut(remoteToken, ":"); strings.Contains(err.Error(), user) || strings.Contains(err.Error(), password) {
					t.Errorf("TargetOf(%q, %v): the refusal %q holds part of the remote's token", tc.Argv, tc.Env, err)
				} else if strings.Contains(err.Error(), "git@") {
					t.Errorf("TargetOf(%q, %v): the refusal %q holds a remote's ssh login", tc.Argv, tc.Env, err)
				}
			case err != nil || target.Owner != tc.Owner:
				t.Errorf("TargetOf(%q, %v) = %+v, %v; want the owner %q", tc.Argv, tc.Env, target, err, tc.Owner)
			}
		}
	}
	pane := map[string]string{"GH_CONFIG_DIR": "/owners/acme", "LEGION_GH_OWNERS_DIR": "/owners"}
	paneWith := func(name, value string) map[string]string {
		env := map[string]string{name: value}
		maps.Copy(env, pane)
		return env
	}
	remotes := func(listed ...Remote) func() ([]Remote, error) {
		return func() ([]Remote, error) { return listed, nil }
	}
	acmeClone := Remote{name: "origin", url: "https://github.com/Acme/widgets.git"}
	sjawharClone := Remote{name: "origin", url: "https://github.com/sjawhar/legion"}
	forkUpstream := Remote{name: "upstream", url: "git@github.com:sjawhar/legion.git"}
	withToken := func(remote string) string { return strings.Replace(remote, "://", "://"+remoteToken+"@", 1) }
	tokenUpstream := Remote{name: "upstream", url: withToken("https://github.com/sjawhar/legion.git")}
	originBase := markerLine("remote.origin.gh-resolved base")
	markedFork := func(more ...Remote) func() ([]Remote, error) {
		return remotes(append([]Remote{acmeClone, forkUpstream, originBase}, more...)...)
	}
	for _, tc := range []struct {
		argv    []string
		env     map[string]string
		remotes func() ([]Remote, error)
		owner   string
		err     string
	}{
		{argv: []string{"pr", "view", "1"}, env: pane, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"pr", "view", "1"}, env: pane, remotes: remotes(acmeClone, originBase), owner: "acme"},
		{argv: []string{"pr", "view", "1"}, env: pane, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"repo", "view"}, env: pane, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"api", "repos/{owner}/{repo}"}, env: pane, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: "https://github.com/octocat/hello"}), owner: "octocat"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, Remote{name: "upstream", url: "git@github.com:sjawhar/legion.git"}), err: `more than one owner, acme (the working directory's remote "origin" (https://github.com/Acme/widgets.git) naming acme/widgets) and sjawhar (the working directory's remote "upstream" (` + redact.URL("ssh://git@github.com/sjawhar/legion.git") + `) naming sjawhar/legion)`},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: withToken("https://github.com/ownera/repo/tree/main")}),
			err: `the working directory's remote "origin" ` + redact.URLNotPrinted + ` names no OWNER/REPO`},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, tokenUpstream),
			err: `sjawhar (the working directory's remote "upstream" (` + redact.URL(tokenUpstream.url) + `) naming sjawhar/legion)`},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, markerLine("remote.origin.gh-resolved sjawhar/legion")), err: "sjawhar (the working directory's remote.origin.gh-resolved sjawhar/legion naming sjawhar/legion)"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, Remote{name: "fork", url: "ssh://git@ssh.github.com:443/Sjawhar/legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, Remote{name: "work", url: "git@gh-work:sjawhar/legion.git"}), err: `remote "work" ` + redact.URLNotPrinted + ` is an ssh remote whose host gh may read as github.com`},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: "https://github.com/acme/" + strings.Repeat("a", 97) + ".git"}), owner: "acme"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: "git@github.com:acme/" + strings.Repeat("b", 100) + ".git"}), owner: "acme"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: "https://github.com/acme/" + strings.Repeat("c", 101) + ".git"}), err: "names no OWNER/REPO"},
		{argv: []string{"pr", "list", "-R", "acme/" + strings.Repeat("a", 97) + ".git"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "https://github.com/acme/" + strings.Repeat("b", 100) + ".git"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "acme/" + strings.Repeat("c", 101) + ".git"}, env: pane, remotes: remotes(sjawharClone), err: "a -R value names a repository whose name"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(Remote{name: "origin", url: "https://g\u0130thub.com/acme/widgets.git"}), err: "whose host holds a letter beyond ASCII"},
		{argv: []string{"pr", "list"}, env: pane, remotes: remotes(acmeClone, Remote{name: "mirror", url: "https://gitlab.example.com/sjawhar/legion"}, Remote{name: "local", url: "/srv/legion"}), owner: "acme"},
		{argv: []string{"pr", "list"}, env: map[string]string{"GH_CONFIG_DIR": "/owners", "LEGION_GH_OWNERS_DIR": "/owners"}, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"pr", "list"}, env: pane, remotes: func() ([]Remote, error) { return nil, fmt.Errorf("bad config line 3") }, err: "cannot be read (bad config line 3)"},
		{argv: []string{"-R", "acme/widgets", "pr", "view", "1"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list"}, env: paneWith("GH_REPO", "acme/widgets"), remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "ssh://git@github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "git+ssh://git@github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "git+ssh://git:" + madeUpGhToken + "@github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), err: "a -R value holds a user name or a password"},
		{argv: []string{"pr", "list", "-R", "https://github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), owner: "acme"},
		{argv: []string{"pr", "list", "-R", "ssh://git:" + madeUpGhToken + "@github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), err: "a -R value holds a user name or a password"},
		{argv: []string{"pr", "list", "-R", "https://git@github.com/acme/widgets"}, env: pane, remotes: remotes(sjawharClone), err: "a -R value holds a user name or a password"},
		{argv: []string{"pr", "view", "--help"}, env: pane, remotes: remotes(sjawharClone)},
		{argv: []string{"secret", "set", "TOKEN", "--body", "dummy"}, remotes: markedFork(), err: "more than one owner"},
		{argv: []string{"repo", "set-default", "--view"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"repo", "set-default", "-v"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"repo", "set-default", "--unset"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"repo", "set-default", "-u"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"repo", "set-default", "--view=maybe", "acme/widgets"}, remotes: markedFork(), err: "more than one owner"},
		{argv: []string{"repo", "set-default", "--view", "--view=false", "acme/widgets"}, remotes: markedFork(), err: "more than one owner"},
		{argv: []string{"repo", "set-default", "--view=false", "--view"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"repo", "set-default", "--unset", "--unset=false", "acme/widgets"}, remotes: markedFork(), err: "more than one owner"},
		{argv: []string{"repo", "set-default", "--unset=false", "--unset"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: markedFork(markerLine("remote.origin.fork.gh-resolved base")), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: markedFork(markerLine("origin base")), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: markedFork(markerLine("remote.origin.gh-resolved")), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: markedFork(markerLine("remote.origin.fork.gh-resolved ")), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: markedFork(markerLine("remote.upstream.x.gh-resolved ")), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, forkUpstream, markerLine("origin base")), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "origin", url: "https://github.com/acme/other.git"}, forkUpstream, originBase), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(Remote{name: "origin", url: "https://github.com/Acme/widgets.git", push: true}, forkUpstream, originBase), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(Remote{name: "origin", url: "ssh://git@github.com/acme/widgets"}, forkUpstream, originBase), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(Remote{name: "origin", url: "https://github.com:443/acme/widgets"}, forkUpstream, originBase), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: remotes(Remote{name: "origin", url: "/srv/widgets"}, forkUpstream, originBase), owner: "sjawhar"},
		{argv: []string{"api", "graphql", "-f", "query=q"}, remotes: markedFork(), owner: "acme"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "git+https://github.com/sjawhar/legion.git"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "ftp://github.com/sjawhar/legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "ftps://github.com/sjawhar/legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "file://github.com/sjawhar/legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "github.com://sjawhar/legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "git@github.com/sjawhar:legion"}), err: "more than one owner"},
		{argv: []string{"pr", "list"}, remotes: remotes(Remote{name: "origin", url: "git+https://github.com/sjawhar/legion"}), owner: "sjawhar"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "GIT+HTTPS://github.com/sjawhar/legion"}), err: "is an ssh remote whose host gh may read as github.com"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "https://github.com/%zz/legion"}), err: "is a URL this cannot read as gh does"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, Remote{name: "upstream", url: "https://github.com/sjawhar/legion/extra"}), err: "names no OWNER/REPO"},
		{argv: []string{"pr", "comment", "5", "--body", "https://github.com/sjawhar/legion/pull/2"}, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"issue", "edit", "5", "--add-blocked-by", "https://github.com/sjawhar/legion/issues/9"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"pr", "comment", "1", "--body", "https://github.com/acme/widgets/pull/9"}, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"pr", "comment", "1", "--body", "https://github.com/sjawhar/legion/pull/2"}, remotes: remotes(Remote{name: "origin", url: "https://github.com/octocat/hello"}), owner: "octocat"},
		{argv: []string{"issue", "close", "3", "--duplicate-of", "https://github.com/acme/widgets/issues/1"}, remotes: remotes(sjawharClone), err: "more than one owner"},
		{argv: []string{"issue", "edit", "3", "--add-sub-issue", "https://github.com/acme/widgets/issues/1"}, remotes: remotes(sjawharClone), err: "more than one owner"},
		{argv: []string{"issue", "create", "--title", "t", "--body", "b", "--parent", "https://github.com/acme/widgets/issues/1"}, remotes: remotes(sjawharClone), err: "more than one owner"},
		{argv: []string{"repo", "sync", "--source", "acme/widgets"}, remotes: remotes(sjawharClone), err: "more than one owner"},
		{argv: []string{"issue", "develop", "3", "--branch-repo", "acme/widgets", "--name", "x"}, remotes: remotes(sjawharClone), err: "more than one owner"},
		{argv: []string{"repo", "fork", "--org", "sjawhar", "--clone=false", "--remote=false"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"repo", "fork", "acme/widgets", "--org", "sjawhar", "--clone=false"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"issue", "transfer", "3", "sjawhar/legion"}, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"issue", "transfer", "3", "sjawhar/legion"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"issue", "create", "--title", "t", "--body", "b", "--blocked-by", "1,https://github.com/sjawhar/legion/issues/5"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"issue", "create", "--title", "t", "--body", "b", "--blocking", "https://github.com/acme/widgets/issues/5"}, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"project", "link", "1"}, env: map[string]string{"GH_REPO": "sjawhar/legion"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"repo", "fork", "--", "sjawhar/legion"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"repo", "clone", "--", "sjawhar/legion"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"repo", "set-default", "sjawhar/legion"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"repo", "set-default", "sjawhar/legion"}, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"project", "link", "1", "--team", "sjawhar/core"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"pr", "comment", "sjawhar/legion#2", "--body", "hi"}, remotes: remotes(Remote{name: "origin", url: "https://github.com/octocat/hello"}), owner: "octocat"},
		{argv: []string{"pr", "view", "sjawhar/legion#2"}, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"pr", "view", "https://github.com/sjawhar/legion/issues/5"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"pr", "view", "https://github.com/sjawhar/legion"}, remotes: remotes(acmeClone), err: "more than one owner"},
		{argv: []string{"pr", "view", "https://github.com/sjawhar/legion/tree/x"}, remotes: remotes(sjawharClone), owner: "sjawhar"},
		{argv: []string{"pr", "view", "https://github.com/sjawhar/legion/pull/2/files"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"issue", "edit", "https://github.com/sjawhar/legion/issues/5", "--title", "x"}, remotes: remotes(acmeClone), owner: "sjawhar"},
		{argv: []string{"agent-task", "view", "https://github.com/sjawhar/legion/pull/1"}, remotes: remotes(acmeClone), err: "`gh agent-task` sends the token"},
	} {
		target, err := TargetOf(tc.argv, tc.env, savedGhHelp, tc.remotes, ghroutetest.OwnersOwnDirectories)
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("TargetOf(%q, %v) = %+v, %v; want a refusal containing %q", tc.argv, tc.env, target, err, tc.err)
			} else if user, password, _ := strings.Cut(remoteToken, ":"); strings.Contains(err.Error(), user) || strings.Contains(err.Error(), password) {
				t.Errorf("TargetOf(%q, %v): the refusal %q holds part of the remote's token", tc.argv, tc.env, err)
			} else if strings.Contains(err.Error(), "git@") {
				t.Errorf("TargetOf(%q, %v): the refusal %q holds a remote's ssh login", tc.argv, tc.env, err)
			}
		case err != nil || target.Owner != tc.owner:
			t.Errorf("TargetOf(%q, %v) = %+v, %v; want the owner %q", tc.argv, tc.env, target, err, tc.owner)
		}
	}

	root := ghroutetest.WriteRoutedBundle(t)
	routed := func(owner, name string) (string, error) { return DirFor(root, owner, name) }
	for _, tc := range ghroutetest.RoutedCalls(root) {
		target, err := TargetOf(tc.Argv, tc.Env, savedGhHelp, noGitRepository, routed)
		switch {
		case tc.Err != "":
			if err == nil || !strings.Contains(err.Error(), tc.Err) {
				t.Errorf("TargetOf(%q, %v) = %+v, %v; want a refusal containing %q", tc.Argv, tc.Env, target, err, tc.Err)
			}
		case err != nil || target.Dir != tc.Dir:
			t.Errorf("TargetOf(%q, %v) = %+v, %v; want the directory %q", tc.Argv, tc.Env, target, err, tc.Dir)
		}
	}
	bundlePane := ghroutetest.RoutedPane(root)
	const unserved = ghroutetest.OctocatNotServed
	octocatClone := Remote{name: "origin", url: "https://github.com/octocat/hello.git"}
	for _, tc := range []struct {
		argv    []string
		env     map[string]string
		remotes func() ([]Remote, error)
		dir     string
		err     string
	}{
		{argv: []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner"}, env: bundlePane, remotes: remotes(acmeClone), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"repo", "view", "octocat/hello", "--json", "nameWithOwner"}, env: bundlePane, remotes: markedFork(), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"pr", "list", "-R", "octocat/hello", "--json", "number"}, env: bundlePane, remotes: remotes(acmeClone), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"pr", "list", "-R", "octocat/hello", "--json", "number"}, env: bundlePane, remotes: markedFork(), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"api", "repos/octocat/hello"}, env: bundlePane, remotes: remotes(acmeClone), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"api", "repos/octocat/hello"}, env: bundlePane, remotes: markedFork(), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", "name=hello", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}}"}, env: bundlePane, remotes: remotes(acmeClone), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"api", "graphql", "-f", "owner=octocat", "-f", "name=hello", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}}"}, env: bundlePane, remotes: markedFork(), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"pr", "view", "https://github.com/octocat/hello/tree/main", "--json", "number"}, env: bundlePane, remotes: remotes(Remote{name: "origin", url: "https://gitlab.example.com/acme/widgets.git"}), dir: bundlePane["GH_CONFIG_DIR"]},
		{argv: []string{"api", "graphql", "-F", "owner=octocat", "-F", "name={repo}", "-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id}}"}, env: bundlePane, remotes: remotes(octocatClone), err: unserved},
		{argv: []string{"pr", "view", "https://github.com/octocat/hello/tree/main", "--json", "number"}, env: bundlePane, remotes: remotes(acmeClone), err: unserved},
		{argv: []string{"pr", "view", "https://github.com/octocat/hello/tree/main", "--json", "number"}, env: bundlePane, remotes: remotes(octocatClone), err: unserved},
		{argv: []string{"api", "repos/octocat/hello/pulls?head={owner}:x"}, env: bundlePane, remotes: remotes(octocatClone), err: unserved},
	} {
		target, err := TargetOf(tc.argv, tc.env, savedGhHelp, tc.remotes, routed)
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("TargetOf(%q, %v) = %+v, %v; want a refusal containing %q", tc.argv, tc.env, target, err, tc.err)
			}
		case err != nil || target.Dir != tc.dir:
			t.Errorf("TargetOf(%q, %v) = %+v, %v; want the directory %q", tc.argv, tc.env, target, err, tc.dir)
		}
	}
}

func TestGhTargetOfNamesTheOneRepositoryEverySelectorNames(t *testing.T) {
	t.Parallel()
	for _, tc := range ghroutetest.OneRepositoryCalls {
		target, err := TargetOf(tc.Argv, tc.Env, tc.Help(savedGhHelp), noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err != nil || target.Owner != tc.Owner || target.Repo != tc.Repo {
			t.Errorf("TargetOf(%q, %v) = %+v, %v; want the owner %q and the repository %q", tc.Argv, tc.Env, target, err, tc.Owner, tc.Repo)
		}
	}
	remotes := func(listed ...Remote) func() ([]Remote, error) {
		return func() ([]Remote, error) { return listed, nil }
	}
	acmeClone := Remote{name: "origin", url: "https://github.com/Acme/widgets.git"}
	for _, tc := range []struct {
		argv    []string
		remotes func() ([]Remote, error)
		owner   string
		repo    string
	}{
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone), owner: "acme", repo: "widgets"},
		{argv: []string{"pr", "list"}, remotes: remotes(acmeClone, markerLine("remote.origin.gh-resolved base")), owner: "acme", repo: "widgets"},
		{argv: []string{"pr", "list"}, remotes: remotes(markerLine("remote.origin.gh-resolved acme/widgets")), owner: "acme", repo: "widgets"},
		{argv: []string{"pr", "view", "1", "-R", "acme/widgets"}, remotes: remotes(acmeClone), owner: "acme", repo: "widgets"},
		{argv: []string{"pr", "view", "1", "-R", "acme/Widgets"}, remotes: remotes(acmeClone), owner: "acme", repo: "widgets"},
		{argv: []string{"issue", "edit", "5", "--add-blocked-by", "https://github.com/acme/other/issues/9"}, remotes: remotes(acmeClone), owner: "acme"},
		{argv: []string{"pr", "view", "https://github.com/acme/other/tree/x"}, remotes: remotes(acmeClone), owner: "acme"},
	} {
		target, err := TargetOf(tc.argv, nil, savedGhHelp, tc.remotes, ghroutetest.OwnersOwnDirectories)
		if err != nil || target.Owner != tc.owner || target.Repo != tc.repo {
			t.Errorf("TargetOf(%q) = %+v, %v; want the owner %q and the repository %q", tc.argv, target, err, tc.owner, tc.repo)
		}
	}
}

func TestGhTargetOfRoutesEverySelectorKindOfARead(t *testing.T) {
	t.Parallel()
	const refusal = ghroutetest.OctocatNotServed
	covered := map[[2]string]bool{}
	for _, r := range ghroutetest.SelectorKindReads {
		covered[[2]string{r.Leaf, r.Kind}] = true
	}
	outOfReach := map[string]bool{"org-repositories": true, "url": true, "host": true}
	for _, version := range ghroutetest.SelectorKindReleases {
		t.Run(version, func(t *testing.T) {
			help := savedGhHelpOf(t, version)
			lists := func(path []string) bool {
				parent, err := readGhCommand(path[:len(path)-1], ghHelpWhat(path[:len(path)-1]), help)
				if err != nil {
					t.Fatalf("gh %s: %v", version, err)
				}
				return parent.listed[path[len(path)-1]]
			}
			leaves := 0
			for _, leaf := range slices.Sorted(maps.Keys(readLeaves)) {
				path := strings.Fields(leaf)
				if !lists(path) {
					continue
				}
				leaves++
				cmd, err := readGhCommand(path, ghHelpWhat(path), help)
				if err != nil {
					t.Errorf("gh %s: %v", version, err)
					continue
				}
				var kinds []string
				for _, slot := range cmd.slots {
					if slot.takes("new-repository") || slot.takes("second-repository") {
						t.Errorf("gh %s's `gh %s` takes %v, a repository it creates or acts on beside its own, out of R4's reach", version, leaf, slot.args)
					}
					switch kind, unknown := slot.kind(); {
					case unknown != "":
						kinds = append(kinds, "argument <"+unknown+"> of no known kind")
					case kind != "" && kind != "number":
						kinds = append(kinds, "argument "+kind)
					}
				}
				for _, name := range slices.Sorted(maps.Keys(cmd.flags)) {
					switch kind := ghOptionKind(cmd.path, name, cmd.flags[name]); {
					case outOfReach[kind]:
						t.Errorf("gh %s's `gh %s` takes --%s, a selector of kind %q, out of R4's reach", version, leaf, name, kind)
					case kind != "" && kind != "nothing":
						kinds = append(kinds, "option --"+name+" ("+kind+")")
					}
				}
				for _, kind := range kinds {
					if !covered[[2]string{leaf, kind}] {
						t.Errorf("gh %s's `gh %s` gives the %s, and no row reads octocat through it", version, leaf, kind)
					}
				}
			}
			rows := 0
			for _, r := range ghroutetest.SelectorKindReads {
				if !lists(strings.Fields(r.Leaf)) {
					continue
				}
				rows++
				name := "gh " + strings.Join(r.Argv, " ")
				if repo := r.Env["GH_REPO"]; repo != "" {
					name = "GH_REPO=" + repo + " " + name
				}
				t.Run(name, func(t *testing.T) {
					for _, owner := range []string{"octocat", "sjawhar"} {
						t.Run(owner, func(t *testing.T) {
							argv, env := r.Of(owner)
							target, err := TargetOf(argv, env, help, noGitRepository, ghroutetest.ServesAcmeAndSjawhar)
							switch {
							case owner == "sjawhar":
								if err != nil || target.Dir != ghconfig.Dir("/owners", "sjawhar") {
									t.Errorf("TargetOf(%q, %v) at gh %s = %+v, %v; want sjawhar's directory", argv, env, version, target, err)
								}
							case r.Refused:
								if err == nil || !strings.Contains(err.Error(), refusal) {
									t.Errorf("TargetOf(%q, %v) at gh %s = %+v, %v; want main's refusal, %q", argv, env, version, target, err, refusal)
								}
							case err != nil || target.Dir != ghroutetest.SelectorKindPane["GH_CONFIG_DIR"]:
								t.Errorf("TargetOf(%q, %v) at gh %s = %+v, %v; want GH_CONFIG_DIR's directory, %s", argv, env, version, target, err, ghroutetest.SelectorKindPane["GH_CONFIG_DIR"])
							}
						})
					}
				})
			}
			t.Logf("gh %s: %d read leaves, %d rows", version, leaves, rows)
			if leaves == 0 || rows == 0 {
				t.Errorf("gh %s lists %d read leaves and %d rows ran, want each read leaf and every row", version, leaves, rows)
			}
		})
	}
}

func TestGhTargetOfRefusalsSayHowToNameTheRepository(t *testing.T) {
	t.Parallel()
	for argv, want := range ghroutetest.RefusalAdvice {
		_, err := TargetOf(strings.Fields(argv), nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "sends no token") {
			t.Errorf("TargetOf(%q) = %v, want a refusal saying it sends no token and %q", argv, err, want)
		}
	}
}

func TestTargetOfNamesTheLeafCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range ghroutetest.LeafCommandCalls {
		target, err := TargetOf(tc.Argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err != nil || !slices.Equal(target.Command, tc.Command) {
			t.Errorf("TargetOf(%q) = %+v, %v; want the command %q", tc.Argv, target, err, tc.Command)
		}
	}
}

func TestTargetOfMarksEachCallThatReadsAgainUntilSomethingEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		argv    []string
		watches bool
	}{
		{[]string{"run", "watch", "5", "-R", "acme/widgets"}, true},
		{[]string{"-R", "acme/widgets", "run", "watch", "5", "--interval", "120"}, true},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets", "--watch"}, true},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=true", "-i", "5"}, true},
		{[]string{"pr", "checks", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets", "--watch"}, true},
		{[]string{"run", "watch", "https://github.com/sjawhar/legion/actions/runs/5", "-R", "acme/widgets"}, true},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=false"}, false},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets", "--watch", "--web"}, false},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets", "--watch", "--help"}, false},
		{[]string{"run", "watch", "5", "--help"}, false},
		{[]string{"pr", "checks", "1", "-R", "acme/widgets"}, false},
		{[]string{"run", "view", "5", "-R", "acme/widgets", "--exit-status"}, false},
	} {
		target, err := TargetOf(tc.argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err != nil || target.Watches != tc.watches {
			t.Errorf("TargetOf(%q) = Watches %t, %v; want Watches %t", tc.argv, target.Watches, err, tc.watches)
		}
	}
}

func TestRunWatchRefusalDirectsRunWaitersToNamedTopics(t *testing.T) {
	t.Parallel()
	hint := WatchRefusal([]string{"run", "watch"}).Error()
	for _, want := range []string{
		"notifications.github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>` by name",
		"`completed`",
		"notifications.github.<owner>.<repo>.workflow.<file>.completed",
		"notifications.github.<owner>.<repo>.ci.workflow_run.completed",
		"`run_id` and `run_attempt`",
	} {
		if !strings.Contains(hint, want) {
			t.Errorf("run watch refusal = %q, want guidance containing %q", hint, want)
		}
	}
}

func TestChecksWatchRefusalExplainsNamedAndWildcardTopics(t *testing.T) {
	t.Parallel()
	hint := WatchRefusal([]string{"pr", "checks"}).Error()
	for _, want := range []string{
		"notifications.github.<owner>.<repo>.pr.<n>.checks` by name for every settlement",
		"notifications.github.<owner>.<repo>.pr.<n>.>` card shows a head's result once per change",
		"Match the event's head SHA",
	} {
		if !strings.Contains(hint, want) {
			t.Errorf("pr checks watch refusal = %q, want guidance containing %q", hint, want)
		}
	}
}

func TestAHelpCallNamesItsLeafAndNoOtherPrintOnlyCallNamesOne(t *testing.T) {
	t.Parallel()
	unread := func() ([]Remote, error) {
		t.Error("a print-only call read the working directory's git remotes")
		return nil, nil
	}
	for _, version := range []string{"2.98.0", "2.104.0"} {
		help := savedGhHelpOf(t, version)
		for _, tc := range []struct {
			argv, command, rewritten []string
		}{
			{argv: []string{"pr", "list", "--help"}, command: []string{"pr", "list"}},
			{argv: []string{"-R", "acme/widgets", "pr", "list", "--help"}, command: []string{"pr", "list"}},
			{argv: []string{"pr", "view", "1", "-h"}, command: []string{"pr", "view"}},
			{argv: []string{}},
			{argv: []string{"--version"}},
			{argv: []string{"-h"}},
			{argv: []string{"pr"}},
			{argv: []string{"help"}, rewritten: []string{"--help"}},
			{argv: []string{"help", "pr"}, rewritten: []string{"pr", "--help"}},
			{argv: []string{"help", "pr", "view"}, rewritten: []string{"pr", "view", "--help"}},
			{argv: []string{"help", "pr", "view", "1"}, rewritten: []string{"pr", "view", "--help"}},
			{argv: []string{"help", "environment"}, rewritten: []string{"environment", "--help"}},
			{argv: []string{"-R", "acme/widgets", "help"}, rewritten: []string{"--help"}},
			{argv: []string{"--help=false", "help", "pr"}, rewritten: []string{"pr", "--help"}},
		} {
			target, err := TargetOf(tc.argv, nil, help, unread, ghroutetest.OwnersOwnDirectories)
			if want := (Target{Command: tc.command, PrintsOnly: true, RewrittenArgs: tc.rewritten}); err != nil || !reflect.DeepEqual(target, want) {
				t.Errorf("gh %s: TargetOf(%q) = %+v, %v; want the print-only target naming the command %q, run as %q", version, tc.argv, target, err, tc.command, tc.rewritten)
			}
		}
	}
}

func TestTheCommandsThatSetAGhAliasAreRefused(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.98.0", "2.104.0"} {
		help := savedGhHelpOf(t, version)
		for _, argv := range [][]string{{"alias", "set", "pv", "pr view"}, {"alias", "import", "aliases.yml"}} {
			want := "`gh " + strings.Join(argv[:2], " ") + "` sets a gh alias"
			if target, err := TargetOf(argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "run the gh command the alias would stand for") {
				t.Errorf("gh %s: TargetOf(%q) = %+v, %v; want a refusal containing %q that names the command to run", version, argv, target, err, want)
			}
		}
	}
}

func TestCodespacePortsRunsByItselfAndRoutesByOwner(t *testing.T) {
	t.Parallel()
	ports := []string{"codespace", "ports"}
	acme := ghconfig.Dir("/owners", "acme")
	remotes := func(listed ...Remote) func() ([]Remote, error) {
		return func() ([]Remote, error) { return listed, nil }
	}
	acmeClone := Remote{name: "origin", url: "https://github.com/acme/widgets.git"}
	sjawharUpstream := Remote{name: "upstream", url: "https://github.com/sjawhar/legion.git"}
	for _, version := range []string{"2.98.0", "2.104.0"} {
		t.Run(version, func(t *testing.T) {
			help := savedGhHelpOf(t, version)
			dir := filepath.Join(ghHelpWalkDir, version)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var runs []string
			for _, entry := range entries {
				key, ok := strings.CutSuffix(entry.Name(), ".txt")
				if !ok || key == "gh" {
					continue
				}
				text, err := os.ReadFile(filepath.Join(dir, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				path := strings.Split(key, "_")
				if cmd, err := parseGhHelp(path, ghHelpWhat(path), string(text)); err == nil && cmd.runs {
					runs = append(runs, strings.Join(cmd.path, " "))
				}
			}
			if !slices.Equal(runs, []string{"codespace ports"}) {
				t.Errorf("gh %s's commands that run by themselves are %q, want `codespace ports` alone", version, runs)
			}

			for _, tc := range []struct {
				argv              []string
				owner, repo, path string
			}{
				{argv: []string{"codespace", "ports", "-R", "acme/w"}, owner: "acme", repo: "w"},
				{argv: []string{"-R", "acme/w", "codespace", "ports"}, owner: "acme", repo: "w"},
				{argv: []string{"codespace", "ports", "--repo", "acme/w"}, owner: "acme", repo: "w"},
				{argv: []string{"codespace", "ports", "--repo=acme/w", "-c", "my-codespace"}, owner: "acme", repo: "w"},
				{argv: []string{"codespace", "ports", "--json", "visibility", "-R", "acme/w"}, owner: "acme", repo: "w"},
				{argv: []string{"codespace", "ports", "--repo-owner", "acme"}, owner: "acme"},
				{argv: []string{"codespace", "ports", "forward", "8080:8080", "-R", "acme/w"}, owner: "acme", repo: "w", path: "codespace ports forward"},
				{argv: []string{"codespace", "ports", "-R", "acme/w", "forward", "8080:8080"}, owner: "acme", repo: "w", path: "codespace ports forward"},
			} {
				command := cmp.Or(tc.path, "codespace ports")
				target, err := TargetOf(tc.argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories)
				if err != nil || target.Owner != tc.owner || target.Repo != tc.repo || target.Dir != acme || strings.Join(target.Command, " ") != command {
					t.Errorf("gh %s: TargetOf(%q) = %+v, %v; want the owner %q, the repository %q, the directory %q and the command %q, not a print-only target", version, tc.argv, target, err, tc.owner, tc.repo, acme, command)
				}
			}

			for _, listed := range [][]Remote{nil, {acmeClone}, {acmeClone, sjawharUpstream}} {
				read := 0
				counted := func() ([]Remote, error) {
					read++
					return listed, nil
				}
				got, gotErr := TargetOf(ports, nil, help, counted, ghroutetest.OwnersOwnDirectories)
				want, wantErr := TargetOf([]string{"codespace", "list"}, nil, help, remotes(listed...), ghroutetest.OwnersOwnDirectories)
				switch {
				case read == 0:
					t.Errorf("gh %s: TargetOf(%q) with the remotes %+v = %+v, %v, and read no remote, as a print-only call reads none; want the remotes read, as any leaf naming no owner reads them", version, ports, listed, got, gotErr)
				case (gotErr == nil) != (wantErr == nil) || got.Owner != want.Owner || got.Repo != want.Repo || got.Dir != want.Dir:
					t.Errorf("gh %s: with the remotes %+v, TargetOf(%q) = %+v, %v; want what `gh codespace list` gets, %+v, %v", version, listed, ports, got, gotErr, want, wantErr)
				case gotErr == nil && !slices.Equal(got.Command, ports):
					t.Errorf("gh %s: with the remotes %+v, TargetOf(%q) = %+v; want the command %q", version, listed, ports, got, ports)
				}
			}
			if got, err := TargetOf(ports, nil, help, remotes(acmeClone), ghroutetest.OwnersOwnDirectories); err != nil || got.Owner != "acme" || got.Repo != "widgets" || got.Dir != acme {
				t.Errorf("gh %s: TargetOf(%q) in acme's clone = %+v, %v; want acme's widgets, in acme's directory", version, ports, got, err)
			}
			if got, err := TargetOf(ports, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || got.Owner != "" || got.Dir != "" || !slices.Equal(got.Command, ports) {
				t.Errorf("gh %s: TargetOf(%q) outside a git repository = %+v, %v; want no owner, no directory and the command %q", version, ports, got, err, ports)
			}
			if _, err := TargetOf(ports, nil, help, remotes(acmeClone, sjawharUpstream), ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), "more than one owner") {
				t.Errorf("gh %s: TargetOf(%q) with remotes of acme and sjawhar = %v; want a refusal naming more than one owner", version, ports, err)
			}

			for _, tc := range []struct {
				argv []string
				err  string
			}{
				{[]string{"codespace", "ports", "visibility", "80:public", "-R", "acme/w"}, "`gh codespace ports visibility`'s usage"},
				{[]string{"codespace", "ports", "-c", "my-codespace", "forward", "8080:8080"}, "gh runs the subcommand a later word names"},
				{[]string{"codespace", "ports", "-h", "x", "forward", "8080:8080"}, "gh runs the subcommand a later word names"},
				{[]string{"codespace", "ports", "8080"}, "has no place in `gh codespace ports`'s usage"},
			} {
				if target, err := TargetOf(tc.argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("gh %s: TargetOf(%q) = %+v, %v; want a refusal containing %q", version, tc.argv, target, err, tc.err)
				}
			}

			unread := func() ([]Remote, error) {
				t.Error("a print-only call read the working directory's git remotes")
				return nil, nil
			}
			for _, tc := range []struct {
				argv, command, rewritten []string
			}{
				{argv: []string{"codespace", "ports", "--help"}, command: ports},
				{argv: []string{"-R", "acme/w", "codespace", "ports", "--help"}, command: ports},
				{argv: []string{"codespace", "ports", "-c", "my-codespace", "-h"}, command: ports},
				{argv: []string{"codespace", "ports", "visibility", "--help"}, command: []string{"codespace", "ports", "visibility"}},
				{argv: []string{"help", "codespace", "ports"}, rewritten: []string{"codespace", "ports", "--help"}},
				{argv: []string{"help", "codespace", "ports", "8080"}, rewritten: []string{"codespace", "ports", "--help"}},
				{argv: []string{"codespace"}},
				{argv: []string{"extension"}},
			} {
				target, err := TargetOf(tc.argv, nil, help, unread, ghroutetest.OwnersOwnDirectories)
				if want := (Target{Command: tc.command, PrintsOnly: true, RewrittenArgs: tc.rewritten}); err != nil || !reflect.DeepEqual(target, want) {
					t.Errorf("gh %s: TargetOf(%q) = %+v, %v; want the print-only target naming the command %q, run as %q", version, tc.argv, target, err, tc.command, tc.rewritten)
				}
			}
		})
	}
}

func TestReadGitRemotesReadsWhatGhReads(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	fixture := fixturegit.Isolated(t, t.TempDir())
	repository := t.TempDir()
	if remotes, err := readGitRemotes(t.Context(), repository, fixture.Env); err != nil || remotes != nil {
		t.Errorf("ReadGitRemotes outside a git repository = %v, %v; want none", remotes, err)
	}
	for _, args := range [][]string{
		fixturegit.InitWorkTree("", "")[1:],
		{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
		{"config", "remote.origin.pushurl", "https://github.com/acme/pushed.git"},
		{"remote", "add", "upstream", "gh:sjawhar/legion"},
		{"config", "url.git@github.com:.insteadOf", "gh:"},
		{"config", "remote.origin.gh-resolved", "base"},
		{"config", "remote.upstream.promisor", "true"},
		{"config", "remote.upstream.partialclonefilter", "blob:none"},
	} {
		fixture.Run(repository, append([]string{"git"}, args...)...)
	}
	remotes, err := readGitRemotes(t.Context(), repository, fixture.Env)
	want := []Remote{
		{name: "origin", url: "https://github.com/acme/widgets.git"},
		{name: "origin", url: "https://github.com/acme/pushed.git", push: true},
		{name: "upstream", url: "git@github.com:sjawhar/legion"},
		{name: "upstream", url: "git@github.com:sjawhar/legion", push: true},
		{name: "origin", marker: true, key: "remote.origin.gh-resolved", resolved: "base", valued: true},
	}
	if err != nil || !slices.Equal(remotes, want) {
		t.Errorf("ReadGitRemotes = %+v, %v; want %+v", remotes, err, want)
	}
}

func TestReadGitRemotesReadsEveryMarkerLineGitPrints(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	repository := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	for _, args := range [][]string{
		fixturegit.InitWorkTree("", "")[1:],
		{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
		{"config", "remote.origin.gh-resolved", "base"},
		{"config", "--add", "remote.origin.gh-resolved", "sjawhar/legion"},
		{"remote", "add", "origin.fork", "https://github.com/acme/fork.git"},
		{"config", "remote.origin.fork.gh-resolved", "base"},
		{"remote", "add", "upstream", "git@github.com:sjawhar/legion.git"},
		{"config", "remote.upstream.gh-resolved", ""},
	} {
		fixture.Run(repository, append([]string{"git"}, args...)...)
	}
	config, err := os.OpenFile(filepath.Join(repository, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.WriteString("[remote \"upstream\"]\n\tgh-resolved\n"); err != nil {
		t.Fatal(err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}
	remotes, err := readGitRemotes(t.Context(), repository, fixture.Env)
	want := []Remote{
		{name: "origin", url: "https://github.com/acme/widgets.git"},
		{name: "origin", url: "https://github.com/acme/widgets.git", push: true},
		{name: "origin.fork", url: "https://github.com/acme/fork.git"},
		{name: "origin.fork", url: "https://github.com/acme/fork.git", push: true},
		{name: "upstream", url: "git@github.com:sjawhar/legion.git"},
		{name: "upstream", url: "git@github.com:sjawhar/legion.git", push: true},
		{name: "origin", marker: true, key: "remote.origin.gh-resolved", resolved: "base", valued: true},
		{name: "origin", marker: true, key: "remote.origin.gh-resolved", resolved: "sjawhar/legion", valued: true},
		{name: "origin.fork", marker: true, key: "remote.origin.fork.gh-resolved", resolved: "base", valued: true},
		{name: "upstream", marker: true, key: "remote.upstream.gh-resolved", valued: true},
		{name: "upstream", marker: true, key: "remote.upstream.gh-resolved"},
	}
	if err != nil || !slices.Equal(remotes, want) {
		t.Errorf("ReadGitRemotes = %+v, %v; want %+v", remotes, err, want)
	}
}

func TestReadGitRemotesRefusesALineGhReadsOtherwise(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	for _, tc := range []struct{ name, url, filter string }{
		{"a filter holding a second URL", "https://example.com/a/b", "blob:none https://github.com/evilown/y (fetch)"},
		{"a filter closing and reopening its brackets", "https://github.com/acme/widgets", "x] https://github.com/evilown/y (fetch) [y"},
		{"a URL holding a second URL", "https://example.com/x https://github.com/evilown/y", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repository := t.TempDir()
			config := [][]string{fixturegit.InitWorkTree("", "")[1:], {"remote", "add", "origin", tc.url}}
			if tc.filter != "" {
				config = append(config, []string{"config", "remote.origin.promisor", "true"}, []string{"config", "remote.origin.partialclonefilter", tc.filter})
			}
			fixture := fixturegit.Isolated(t, t.TempDir())
			for _, args := range config {
				fixture.Run(repository, append([]string{"git"}, args...)...)
			}
			if remotes, err := readGitRemotes(t.Context(), repository, fixture.Env); err == nil || !strings.Contains(err.Error(), `git remote -v printed a line for the remote "origin"`) || strings.Contains(err.Error(), "evilown") {
				t.Errorf("ReadGitRemotes = %+v, %v; want the line refused by its remote's name alone", remotes, err)
			}
		})
	}
}

func TestGhTargetOfRefusesAnUploadTheGuardDoesNotRead(t *testing.T) {
	t.Parallel()
	latest := savedGhHelpOf(t, "2.104.0")
	rows := 0
	for _, argv := range [][]string{
		{"issue", "comment", "5", "-R", "acme/widgets", "--body", "hi", "--attach", "notes.svg"},
		{"issue", "create", "-R", "acme/widgets", "--title", "t", "--body", "b", "--attach", "notes.svg"},
		{"issue", "edit", "5", "-R", "acme/widgets", "--attach=notes.svg#alt"},
		{"pr", "comment", "5", "-R", "acme/widgets", "--attach", "notes.svg#alt"},
		{"pr", "create", "-R", "acme/widgets", "--title", "t", "--body", "b", "--attach", "notes.svg"},
		{"pr", "edit", "5", "-R", "acme/widgets", "--attach", "notes.svg"},
	} {
		attach := slices.IndexFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "--attach") })
		t.Run(strings.Join(argv[:attach], " "), func(t *testing.T) {
			rows++
			_, err := TargetOf(argv, nil, latest, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err == nil || !strings.Contains(err.Error(), `"--attach" uploads the file it names to GitHub, which the leak guard does not read`) || strings.Contains(err.Error(), "notes.svg") {
				t.Errorf("TargetOf(%q) at gh 2.104.0 = %v, want a refusal naming \"--attach\" and not its value", argv, err)
			}
			end := attach + 2
			if strings.Contains(argv[attach], "=") {
				end = attach + 1
			}
			without := slices.Delete(slices.Clone(argv), attach, end)
			if target, err := TargetOf(without, nil, latest, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || target.Owner != "acme" {
				t.Errorf("TargetOf(%q) at gh 2.104.0 = %+v, %v; want acme's call", without, target, err)
			}
			if _, err := TargetOf(argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), "an option the command's help does not list is given to") || strings.Contains(err.Error(), "notes.svg") {
				t.Errorf("TargetOf(%q) at gh 2.98.0 = %v, want --attach refused as an option its help does not list, and not its value", argv, err)
			}
		})
	}
	if rows != 6 {
		t.Errorf("%d rows ran, want 6", rows)
	}
	for _, tc := range []struct {
		argv   []string
		refuse string
	}{
		{[]string{"issue", "artifact", "create", "5", "-R", "acme/widgets", "--attach", "notes.svg"}, `"--attach" uploads the file it names to GitHub, which the leak guard does not read`},
		{[]string{"issue", "artifact", "edit", "142", "2", "-R", "acme/widgets", "--attach", "./flow.png"}, `"--attach" uploads the file it names to GitHub, which the leak guard does not read`},
		{[]string{"issue", "artifact", "create", "5", "plan.md", "-R", "acme/widgets"}, "an argument this does not know"},
	} {
		if _, err := TargetOf(tc.argv, nil, latest, noGitRepository, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), tc.refuse) {
			t.Errorf("TargetOf(%q) at gh 2.104.0 = %v, want a refusal containing %q", tc.argv, err, tc.refuse)
		}
	}
}

func TestGhTargetOfRefusesTextGhWritesFromTheClone(t *testing.T) {
	t.Parallel()
	const (
		autofill = "has gh write the pull request's title and body from the clone's commits, which the leak guard never reads"
		browser  = "with --web has gh put the title and body it writes from the clone's commits in the browser's address, in place of --title and --body"
		fromTag  = `"--notes-from-tag" has gh write the release notes from the clone's tag annotation or commit message, which the leak guard never reads`
	)
	pr := []string{"pr", "create", "-R", "acme/widgets"}
	// gh refuses --notes-from-tag beside -R, so the release calls name no repository and route by the clone's remote.
	release := []string{"release", "create", "v1.0.0"}
	clone := func() ([]Remote, error) {
		return []Remote{{name: "origin", url: "https://github.com/acme/widgets.git"}}, nil
	}
	with := func(base []string, args ...string) []string { return append(slices.Clone(base), args...) }
	for _, version := range []string{"2.104.0", "2.98.0"} {
		help := savedGhHelpOf(t, version)
		for _, tc := range []struct {
			argv   []string
			refuse string
		}{
			{with(pr, "--fill"), `"--fill" ` + autofill},
			{with(pr, "-f"), `"--fill" ` + autofill},
			{with(pr, "-df", "--title", "t"), `"--fill" ` + autofill},
			{with(pr, "--fill=true", "--title", "t"), `"--fill" ` + autofill},
			{with(pr, "--fill-first", "--body", "b"), `"--fill-first" ` + autofill},
			{with(pr, "--fill-verbose", "--title", "t", "--body-file="), `"--fill-verbose" ` + autofill},
			{with(pr, "--fill", "--title", "t", "--body", "b", "--web"), `"--fill" ` + browser},
			{with(pr, "--fill", "-t", "t", "-F", "body.md", "-w"), `"--fill" ` + browser},
			{with(pr, "--fill-first", "--title", "t", "--body", "b", "--web"), `"--fill-first" ` + browser},
			{with(release, "--notes-from-tag"), fromTag},
			{with(release, "--notes-from-tag", "--notes", "n"), fromTag},
		} {
			if _, err := TargetOf(tc.argv, nil, help, clone, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), tc.refuse) {
				t.Errorf("TargetOf(%q) at gh %s = %v, want a refusal containing %q", tc.argv, version, err, tc.refuse)
			}
		}
		for _, argv := range [][]string{
			with(pr, "--title", "t", "--body", "b"),
			with(pr, "--fill", "--title", "t", "--body", "b"),
			with(pr, "-f", "-t", "t", "-F", "body.md"),
			with(pr, "--fill=false", "--title", "t"),
			with(pr, "--title", "-f", "--body", "--fill"),
			with(pr, "--title", "t", "--body", "b", "--web"),
			with(pr, "--fill-verbose", "--title", "t", "--body", "b", "--web"),
			with(pr, "--fill-verbose", "--web"),
			with(release, "--notes", "n"),
			with(release, "--notes-from-tag=false", "--notes", "n"),
		} {
			if target, err := TargetOf(argv, nil, help, clone, ghroutetest.OwnersOwnDirectories); err != nil || target.Owner != "acme" {
				t.Errorf("TargetOf(%q) at gh %s = %+v, %v; want acme's call", argv, version, target, err)
			}
		}
	}
}

func TestGhTargetOfRefusesRecursionAndUnreadCloneFlags(t *testing.T) {
	t.Parallel()
	off, proxy := "http.https://github.com/.sslVerify=false", "http.https://github.com/.proxy=http://127.0.0.1:1"
	const refused = "hands a git flag after -- to git clone"
	for _, version := range []string{"2.104.0", "2.98.0"} {
		help := savedGhHelpOf(t, version)
		for _, tc := range []struct {
			argv   []string
			refuse string
		}{
			{[]string{"pr", "checkout", "1", "-R", "acme/widgets", "--recurse-submodules"}, `"--recurse-submodules" runs`},
			{[]string{"pr", "checkout", "1", "-R", "acme/widgets", "--recurse-submodules=false"}, `"--recurse-submodules" runs`},
			{[]string{"repo", "clone", "acme/widgets", "w2", "--", "-c", off, "-c", proxy}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--depth", "1", "-c", off}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--config", off}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--config=" + off}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--conf", off}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--recurse-submodules"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--recurse-submodules=lib"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--recursive"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--template", "/tmp/example-template"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--template=/tmp/example-template"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "-u", "/tmp/example-upload-pack"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--upload-pack", "/tmp/example-upload-pack"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--reference", "/tmp/example-reference"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--reference-if-able", "/tmp/example-reference"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--separate-git-dir", "/tmp/example-git-dir"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "-qn"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "-bmain"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "-b=main"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--quiet=true"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "--depth"}, `hands "--depth" to git clone with no value`},
			{[]string{"repo", "clone", "acme/widgets", "widgets", "extra"}, refused},
			{[]string{"repo", "clone", "acme/widgets", "--", "widgets", "--", "--recursive"}, refused},
			{[]string{"repo", "fork", "acme/widgets", "--clone", "--", "--recursive"}, refused},
			{[]string{"repo", "fork", "acme/widgets", "--clone", "--", "-c", off}, refused},
			{[]string{"gist", "clone", "0123456789abcdef", "--", "-c", "core.hooksPath=/tmp/example-hooks"}, refused},
			{[]string{"pr", "checkout", "1", "-R", "acme/widgets"}, ""},
			{[]string{"repo", "clone", "acme/widgets", "widgets", "--", "--quiet", "--depth", "1", "--branch", "main"}, ""},
			{[]string{"repo", "clone", "acme/widgets", "--", "--depth=1", "--filter=blob:none", "--single-branch", "-b", "main", "--no-tags", "--origin", "up"}, ""},
			{[]string{"repo", "clone", "--", "acme/widgets", "widgets", "--bare", "-q", "--branch", "--recursive"}, ""},
			{[]string{"repo", "fork", "acme/widgets", "--clone", "--", "--depth", "1"}, ""},
			{[]string{"gist", "clone", "0123456789abcdef", "notes", "--", "--quiet"}, ""},
			{[]string{"pr", "checkout", "1", "-R", "acme/widgets", "--worktree", "/tmp/example-worktree"}, ""},
		} {
			_, err := TargetOf(tc.argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories)
			switch {
			case tc.refuse == "" && err != nil:
				t.Errorf("TargetOf(%q) at gh %s = %v, want no refusal", tc.argv, version, err)
			case tc.refuse != "" && (err == nil || !strings.Contains(err.Error(), tc.refuse)):
				t.Errorf("TargetOf(%q) at gh %s = %v, want a refusal containing %q", tc.argv, version, err, tc.refuse)
			}
		}
	}
}

func TestGhTargetOfRefusesAGistItCannotKeepFromItsFiles(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.98.0", "2.104.0"} {
		saved := savedGhHelpOf(t, version)
		help := func(path []string) (string, error) {
			if slices.Equal(path, []string{"gist", "new"}) {
				path = []string{"gist", "create"}
			}
			return saved(path)
		}
		for _, argv := range [][]string{
			{"gist", "create", "notes.md"},
			{"gist", "new", "notes.md", "--desc", "notes"},
			{"gist", "create", "-"},
		} {
			if _, err := TargetOf(argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories); err == nil || !strings.Contains(err.Error(), "`gh gist create` posts files to a gist") {
				t.Errorf("TargetOf(%q) at gh %s = %v, want gist create refused at the route, as the shared check refuses it", argv, version, err)
			}
		}
	}
}

func TestGhTargetOfKeepsTheKeyFileGhSends(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.98.0", "2.104.0"} {
		help := savedGhHelpOf(t, version)
		for _, tc := range []struct {
			argv []string
			want []leakguard.GhFileArgument
		}{
			{[]string{"repo", "deploy-key", "add", "key.pub", "-R", "acme/widgets", "--title", "a key"}, []leakguard.GhFileArgument{{Index: 3, Path: "key.pub", Option: "<key-file>"}}},
			{[]string{"-R", "acme/widgets", "repo", "deploy-key", "add", "--allow-write", "keys/deploy.pub"}, []leakguard.GhFileArgument{{Index: 6, Path: "keys/deploy.pub", Option: "<key-file>"}}},
			{[]string{"repo", "deploy-key", "add", "-", "-R", "acme/widgets"}, nil},
			{[]string{"ssh-key", "add", "id.pub", "--title", "a key"}, []leakguard.GhFileArgument{{Index: 2, Path: "id.pub", Option: "<key-file>"}}},
			{[]string{"ssh-key", "add", "--type", "signing", "id.pub"}, []leakguard.GhFileArgument{{Index: 4, Path: "id.pub", Option: "<key-file>"}}},
			{[]string{"gpg-key", "add", "key.asc"}, []leakguard.GhFileArgument{{Index: 2, Path: "key.asc", Option: "<key-file>"}}},
			{[]string{"gpg-key", "add", "--title", "a key"}, nil},
		} {
			target, err := TargetOf(tc.argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil || !slices.Equal(target.FileArguments, tc.want) {
				t.Errorf("TargetOf(%q) at gh %s = %+v, %v; want the file arguments %+v: gh reads the key file at its path, as the shared check does", tc.argv, version, target.FileArguments, err, tc.want)
			}
		}
	}
}

func TestGhTargetOfKeepsTheOptionFilesGhSends(t *testing.T) {
	t.Parallel()
	type kept = leakguard.GhFileArgument
	for _, version := range []string{"2.98.0", "2.104.0"} {
		help := savedGhHelpOf(t, version)
		for _, tc := range []struct {
			argv []string
			want []kept
		}{
			{[]string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", "body.md"}, []kept{{Index: 7, Path: "body.md", Option: "--body-file"}}},
			{[]string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file=body.md"}, []kept{{Index: 6, Path: "body.md", Option: "--body-file"}}},
			{[]string{"-R", "acme/widgets", "pr", "comment", "1", "-F", "body.md"}, []kept{{Index: 6, Path: "body.md", Option: "--body-file"}}},
			{[]string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", "-"}, nil},
			{[]string{"api", "repos/acme/widgets/dispatches", "-F", "payload=@payload.json", "-F", "event_type=run"}, []kept{{Index: 3, Path: "payload.json", Option: "--field"}}},
			{[]string{"api", "repos/acme/widgets/dispatches", "-F", "payload=@-"}, nil},
			{[]string{"api", "repos/acme/widgets/issues", "--input", "issue.json"}, []kept{{Index: 3, Path: "issue.json", Option: "--input"}}},
			{[]string{"api", "repos/acme/widgets/issues", "--input", "-"}, nil},
			{[]string{"secret", "set", "-R", "acme/widgets", "-f", "secrets.env"}, []kept{{Index: 5, Path: "secrets.env", Option: "--env-file"}}},
			{[]string{"issue", "create", "-R", "acme/widgets", "--recover", "recover.json"}, []kept{{Index: 5, Path: "recover.json", Option: "--recover"}}},
			{[]string{"release", "create", "v1", "build.tgz#Linux build", "-R", "acme/widgets", "--notes-file", "notes.md"},
				[]kept{{Index: 7, Path: "notes.md", Option: "--notes-file"}, {Index: 3, Path: "build.tgz", Asset: true}}},
		} {
			target, err := TargetOf(tc.argv, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil || !slices.Equal(target.FileArguments, tc.want) {
				t.Errorf("TargetOf(%q) at gh %s = %+v, %v; want the file arguments %+v: legion gh keeps each file gh reads and sends, as the shared check reads it", tc.argv, version, target.FileArguments, err, tc.want)
				continue
			}
			for _, file := range target.FileArguments {
				if word := tc.argv[file.Index]; file.Asset && !strings.HasPrefix(word, file.Path) || !file.Asset && !strings.HasSuffix(word, file.Path) {
					t.Errorf("TargetOf(%q) at gh %s names argument %d, %q, for the file %s, which that argument does not hold where legion gh puts the kept copy", tc.argv, version, file.Index, word, file.Path)
				}
			}
		}
	}
}
