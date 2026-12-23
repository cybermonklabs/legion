// Package ghroute reads which repositories a gh command acts on, as gh itself resolves them, and
// routes them to the one gh directory of a Legion credential bundle that answers for them all
// (DirFor), so the caller runs gh with that directory and no other, as `legion gh`, the gh every
// pane and pod runs, does. DirFor is also the pick `legion git-credential` answers git with, and
// ForkDir its pick for a fork whose owner the bundle holds no directory for. The package also
// says whether the command writes nothing, by a rule proven against the shared leak check the
// worker image pins (Target.WritesNothing, ReadsProvenCheckSHA256).
package ghroute

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// Target is what TargetOf reads off a gh command: Dir, the gh directory every selector of the
// command is routed to (selectors.dir), and "" for a command naming no owner, whose token stays
// the one GH_CONFIG_DIR already names; Owner, the lowercased owner of the repository it acts on,
// "" where the selectors named no owner or two; Repo, that repository's name keyed as gh reads a
// name of it (ghconfig.RepositoryName) where every selector of the command named that one
// repository of that owner, and "" where they named more than one, where one named the owner
// alone, and where none named a repository at all; Command, the path of the leaf command it runs
// as gh's own help names it (`pr list` for `pr ls`), and for a leaf's help, by `--help` or by a
// `-h` no option of the leaf takes, the leaf whose help gh prints, by which a caller refuses or
// logs the call; nil for every other call gh only prints for (printsOnly: `gh`, a group alone,
// `gh help` with a command or without, `gh --version`, `gh -h`); Sent, what the command would
// send to GitHub beside its argv (sentFiles), the leak guard's to read: the files it sends as
// content, the use it makes of standard input, leakguard.StdinUnknown where no option names it (a
// file option's `-`, a field's `@-`, `gh workflow run --json`) or two name it with different uses,
// and whether any of them names it, so that the command sends its standard input as content as
// well. TargetOf answers it for every command, so a caller's guard reads none of it out of the
// argv again (leakguard.GhRequest.Sent), and a command that only prints gets the zero GhSent,
// which names nothing (printsOnly); it is nil only in a Target a caller builds without TargetOf,
// as `legion gh` builds the targets of its two exact reads, which it hands no guard (cmd/legion's
// runGh); and WritesNothing, whether the call is in a read grammar (writesNothing), false for a
// help call, so that under the shared check that rule was proven against (ReadsProvenCheckSHA256)
// a caller's guard runs that check alone for it (leakguard.GhRequest.WritesNothing). Such a call
// sends no file: no grammar names an option of sentFileOptions
// (TestGhReadGrammarNamesEachOptionAsItsHelpDoes).
// PrintsOnly is whether gh only prints for the call (printsOnly), true in no other target, by
// which a caller leaves a print-only call's arguments as given: no other field tells such a call
// apart, since a leaf's help call names that leaf as its Command and a leaf naming no owner,
// outside a git repository, has no Dir and no Owner either, so cmd/legion's runGh reads it to add
// no interval to a help call of `run watch` (ghRunWatchArgs).
type Target struct {
	Dir                 string
	Owner               string
	Repo                string
	Command             []string
	Sent                *leakguard.GhSent
	WritesNothing       bool
	PrivateNames        bool
	PrivateNamesGraphQL bool
	FileArguments       []FileArgument
	RewrittenArgs       []string
	PrintsOnly          bool
}

// TargetOptions are worker-only checks; the daemon's GitHub tool does not use them.
type TargetOptions struct {
	PrivateNames bool
	ReadBranch   func() (string, error)
}

// FileArgument names a file path at the end of an argument in the original argv.
type FileArgument struct {
	Index int
	Path  string
}

func printsOnly(command []string) Target {
	return Target{Command: command, Sent: &leakguard.GhSent{}, PrintsOnly: true}
}

var sentFileOptions = map[string]leakguard.StdinUse{
	"body-file":  leakguard.StdinText,
	"notes-file": leakguard.StdinText,
	"input":      leakguard.StdinRequestBody,
	"from-file":  leakguard.StdinText,
	"field":      leakguard.StdinField,
}

func sentFiles(command []string, parsed ghArgs, privateNames bool) *leakguard.GhSent {
	sent := &leakguard.GhSent{}
	for _, name := range slices.Sorted(maps.Keys(sentFileOptions)) {
		use, option := sentFileOptions[name], "--"+name
		for _, value := range parsed.values[name] {
			path, field := sentFileValue(value, use)
			if privateNames && path != "" && path != "-" {
				file := leakguard.GhFile{Option: option, Path: path, Field: field}
				if !slices.Contains(sent.Files, file) {
					sent.Files = append(sent.Files, file)
				}
			} else {
				sent.Names(option, path, field, use)
			}
		}
	}
	if parsed.booleans["json"] && slices.Equal(command, []string{"workflow", "run"}) {
		sent.UsesStdin(leakguard.StdinRequestBody)
	}
	return sent
}

func sentFileValue(value string, use leakguard.StdinUse) (path, field string) {
	if use != leakguard.StdinField {
		return value, ""
	}
	field, path, ok := strings.Cut(value, "=")
	if !ok {
		return "", ""
	}
	if path, ok = strings.CutPrefix(path, "@"); !ok {
		return "", ""
	}
	return path, field
}

// CallerToken is the first of GH_TOKEN and GITHUB_TOKEN that env sets, in gh's own order, and
// "" where env sets neither. gh sends that token in place of any gh directory's token, so
// TargetOf refuses a call under it, and `legion gh` runs only the guard's own visibility read
// under it (cmd/legion's runGh).
func CallerToken(env map[string]string) string {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if env[name] != "" {
			return name
		}
	}
	return ""
}

// TargetOf reads the Target of the gh command argv (gh's arguments, without `gh`): the gh
// directory it runs with, the repository it acts on, the leaf command it runs, what it sends
// beside its argv (Sent, never nil) and whether the call writes nothing (writesNothing, over argv
// as typed and the leaf's path). A command naming no owner gets a target with no owner, no
// repository and no directory. It fails closed: whenever it cannot be certain which gh directory
// the command needs it is an error, which names the argument it could not place, and nothing is
// sent. `gh --version` and `gh -h` alone, and a command whose last --help is true, name no owner
// and send nothing, since gh only prints (printsOnly); a leaf's help names that leaf as its
// command.
//
// It reads the command as gh does, from gh's own help of each command on the way (help): the
// path of subcommands down to the leaf the arguments run, every option's arity, and the arguments
// the leaf's USAGE line names. A group that runs by itself (ghCommand.runs: `gh codespace ports`)
// is that leaf unless the word after it, past the -R/--repo and --help that may come there, names
// a subcommand it lists, which the walk goes on into: anything else there, an option of its own
// or an argument, is the group's, read and routed as any leaf's arguments are, but for an option
// after which gh still finds a subcommand it lists (findsSubcommand: `gh codespace ports -c x
// forward 1:2` runs forward), which is refused, since only -R/--repo and --help may come before a
// subcommand. A first word gh's own help does not list, a command that runs another program (`gh
// copilot`, `gh extension exec`), and a word its parent's help lists as a gh alias, whose
// expansion may name a repository of its own, or as an extension, which reads gh's token itself,
// are errors before its help is read, since reading it could run them (ghWalk); so is such a word
// as the target of `gh help`, which for an extension gh runs (ghHelpTarget), and a word whose help
// is another command's that lists no such alias of its own. Before the leaf only the inherited
// -R/--repo and --help may come, read with the leaf's own options, and a -h only as the whole argv
// (`gh -h`; the walk's -h case says why); anything else there, a subcommand gh does not know, help
// that lists an option incompletely or not at all, an option the leaf's help does not list or
// names a selector of in a way this does not know, and an argument its USAGE has no place for or
// names in a way this does not know (ghSlotKinds) are errors. The leaf's options are read with
// pflag's rules, and after `--` the rest are its arguments, unless its USAGE passes them on (`gh
// repo clone <repository> [<directory>] [-- <gitflags>...]`).
//
// Every selector the leaf's help names counts: a `<repository>` (or another repository) argument,
// before `--` or, for a leaf passing the rest on, the first after it; an `<owner>`; a URL argument
// that is a github.com URL (through gh's pr finder, which reads any other URL, and OWNER/REPO#N,
// as a branch of the command's own repository: only a pull request's URL names its repository); a
// search `<query>`'s repo:/owner:/user:/org: qualifiers; `gh api`'s
// endpoint (repos/<owner>/<repo>/…, repos/<owner>/, orgs/<owner>/, users/<owner>/, a search
// endpoint's q) and a GraphQL query's owner variable (`-F owner=<login>`); and the options naming
// a repository, an owner, a team or an issue by URL (ghOptionKinds). So does the command's own
// repository when gh resolves it, because no argument names it and the leaf reads one, or
// whatever names it for a leaf that reads every remote (fromOwnRepository): GH_REPO for a leaf
// that reads it, gh api's :owner and {repo} placeholders among them, and otherwise the working
// directory's git remotes (remotes), read as gh reads them: origin's fetch URL alone where the
// leaf honours gh's default marker (honoursDefaultMarker) and `remote.origin.gh-resolved base`
// makes origin's repository gh's own, and every github.com repository they name otherwise
// (fromWorkingDirectory); a command naming no owner at all counts those too. Every repository
// they name, and every owner one names alone — `orgs/<owner>/`, an owner:/org:/user: qualifier,
// an `<owner>` argument, a team, a project, an owner option, since such a command reaches
// whatever else of that owner's gh resolves — is routed through dirFor, the bundle's own pick
// (DirFor), and they must all route to one directory; two are an error (selectors.dir). A call
// that writes nothing (writesNothing, or a GraphQL query graphQLQueryRead admits), whose every
// item is an owner the bundle holds no directory for, which names no repository a configured
// rename moves (dirFor answers one with the pair's own refusal, or routes it to the `to` owner's
// directory) and whose working directory's remotes named no github.com repository for it, runs
// with GH_CONFIG_DIR's directory, the one a command naming no owner runs with, rather than being
// refused (R4 of dispatch://INFRA-3399); every other call is routed and refused by the rule
// above. The target's WritesNothing stays writesNothing's alone, which a caller's guard reads the
// call by. The target's repository is the one repository they all name, which is none where a
// selector names an owner alone. A GraphQL query naming its repository otherwise, by a node id or
// in the query text, names none gh could resolve. GH_HOST naming another host than github.com,
// where gh would send no token of the bundle's, and a GH_TOKEN or GITHUB_TOKEN, which gh sends in
// place of any directory's token, are errors, and so is a command of refusedCommands and an
// option of refusedOptions on any leaf.
func TargetOf(argv []string, env map[string]string, help func(path []string) (string, error), remotes func() ([]Remote, error), dirFor func(owner, name string) (string, error), options ...TargetOptions) (Target, error) {
	if host := env["GH_HOST"]; host != "" && !strings.EqualFold(host, "github.com") {
		return Target{}, fmt.Errorf("GH_HOST names %s, so it sends no token; unset GH_HOST", Shown(host, "another host than github.com"))
	}
	if name := CallerToken(env); name != "" {
		return Target{}, fmt.Errorf("%s is set, and gh sends it in place of the token of the owner the command targets, so it sends no token; unset %s", name, name)
	}
	if len(argv) == 1 && (argv[0] == "--version" || argv[0] == "-h") {
		return printsOnly(nil), nil
	}
	walk := ghWalk{help: help}
	var rest []string
	var cmd, runs *ghCommand
	for i := 0; i < len(argv) && cmd == nil; i++ {
		arg := argv[i]
		switch {
		case len(walk.path) == 0 && arg == "help":
			if err := ghHelpTarget(argv[i+1:], help); err != nil {
				return Target{}, err
			}
			return printsOnly(nil), nil
		case arg == "-R" || arg == "--repo":
			if i+1 == len(argv) {
				return Target{}, cannotPlace("-R/--repo", "has no value", false)
			}
			rest = append(rest, arg, argv[i+1])
			i++
		case strings.HasPrefix(arg, "--repo=") || (strings.HasPrefix(arg, "-R") && len(arg) > 2) ||
			arg == "--help" || strings.HasPrefix(arg, "--help="):
			rest = append(rest, arg)
		case runs != nil && !runs.listed[arg]:
			if runs.findsSubcommand(argv[i:]) {
				return Target{}, cannotPlace("an option given before the subcommand's name", "is refused: gh runs the subcommand a later word names, and only -R/--repo and --help may come before it", false)
			}
			cmd = runs
			rest = append(rest, argv[i:]...)
		case strings.HasPrefix(arg, "-"):
			switch {
			case len(walk.path) == 0 && arg == "--version":
				return Target{}, cannotPlace(`"--version"`, "comes before the command's name, and only -R/--repo and --help may (gh's version is `gh --version` alone)", false)
			case arg == "-h":
				return Target{}, cannotPlace(`"-h"`, "comes before the command's name, and only -R/--repo and --help may (gh can take the word after such a -h as its value and run another command; ask for help with --help)", false)
			}
			return Target{}, cannotPlace(Shown(arg, "an option given before the command's name"), "is refused: only -R/--repo and --help may come there", false)
		default:
			if err := walk.check(arg); err != nil {
				return Target{}, err
			}
			read, err := walk.read(arg)
			if err != nil {
				return Target{}, err
			}
			switch {
			case !read.group:
				cmd = &read
				rest = append(rest, argv[i+1:]...)
			case read.runs:
				runs = &read
			default:
				runs = nil
			}
		}
	}
	if cmd == nil {
		cmd = runs
	}
	if cmd == nil {
		return printsOnly(nil), nil
	}
	parsed, err := cmd.parse(rest)
	if err != nil {
		return Target{}, err
	}
	if parsed.help {
		return printsOnly(cmd.path), nil
	}
	if err := refusedCommand(cmd.path); err != nil {
		return Target{}, err
	}
	sel := selectors{api: cmd.isAPI()}
	if err := sel.fromCommand(cmd, parsed); err != nil {
		return Target{}, err
	}
	if err := sel.fromOwnRepository(cmd, parsed, env, remotes); err != nil {
		return Target{}, err
	}
	reads := writesNothing(argv, cmd.path)
	graphQLRead := !reads && graphQLQueryRead(argv)
	fallback := ""
	if reads || graphQLRead {
		fallback = env["GH_CONFIG_DIR"]
	}
	dir, err := sel.dir(dirFor, fallback)
	if err != nil {
		return Target{}, err
	}
	var privateNames, graphQL bool
	var content leakguard.GhAPIContent
	var expandedEndpoint string
	if len(options) != 0 && options[0].PrivateNames {
		if cmd.isAPI() && env["GH_REPO"] == "" {
			expandedEndpoint, err = privateNamesBranchEndpoint(parsed, options[0].ReadBranch)
			if err != nil {
				return Target{}, err
			}
			if expandedEndpoint != "" {
				parsed.positionals[0] = expandedEndpoint
			}
		}
		privateNames, content, err = privateNamesWrite(cmd, parsed, sel.named)
		if err != nil {
			return Target{}, err
		}
		graphQL = privateNamesGraphQLCandidate(cmd, parsed, graphQLRead)
	}
	sent := sentFiles(cmd.path, parsed, privateNames || graphQL)
	if cmd.isAPI() && (graphQL || content != "") {
		sent.API = &leakguard.GhAPIRequest{
			Endpoint:    parsed.positionals[0],
			Input:       lastOption(parsed, "input"),
			Method:      privateNamesAPIMethod(parsed),
			Content:     content,
			RawFields:   parsed.values["raw-field"],
			TypedFields: parsed.values["field"],
		}
	}
	if privateNames || graphQL {
		sent.AttachedText = parsed.attachedText
		for i := range parsed.files {
			parsed.files[i].Index += len(argv) - len(rest)
		}
	} else {
		parsed.files = nil
	}
	var rewritten []string
	if expandedEndpoint != "" {
		rewritten = slices.Clone(argv)
		rewritten[parsed.firstPositional+len(argv)-len(rest)] = expandedEndpoint
	}
	return Target{
		Dir: dir, Owner: sel.onlyOwner(), Repo: sel.onlyRepository(), Command: cmd.path,
		Sent: sent, WritesNothing: reads, PrivateNames: privateNames, PrivateNamesGraphQL: graphQL, FileArguments: parsed.files,
		RewrittenArgs: rewritten,
	}, nil
}

func cannotPlace(name, why string, api bool) error {
	advice := "pass -R <owner>/<repo>"
	if api {
		advice = "name it in the endpoint, repos/<owner>/<repo>/…"
	}
	return fmt.Errorf("cannot tell which repository the command targets: %s %s, so it sends no token; %s", name, why, advice)
}

func ordinalArgument(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("the %d%s argument", n, suffix)
}

func (c *ghCommand) findsSubcommand(args []string) bool {
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		name := ""
		switch {
		case arg == "--":
			return false
		case strings.HasPrefix(arg, "--") && !strings.Contains(arg, "="):
			name = arg[2:]
		case len(arg) == 2 && arg[0] == '-' && arg[1] != '=':
			name = c.shorts[arg[1]]
		case arg != "" && !strings.HasPrefix(arg, "-"):
			return c.listed[arg]
		default:
			continue
		}
		if flag, ok := c.flags[name]; ok && (!flag.value || flag.optional) {
			continue
		}
		if len(args) <= 1 {
			return false
		}
		args = args[1:]
	}
	return false
}

type ghArgs struct {
	positionals     []string
	firstPositional int
	values          map[string][]string
	files           []FileArgument
	attachedText    []string
	booleans        map[string]bool
	help            bool
}

func (c *ghCommand) parse(args []string) (ghArgs, error) {
	api, leaf := c.isAPI(), c.quoted()
	parsed := ghArgs{values: map[string][]string{}, booleans: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		at := i
		arg := args[i]
		switch {
		case arg == "--":
			rest := args[i+1:]
			if c.passesGitFlags {
				if err := cloneGitFlags(leaf, passedOn(append(slices.Clone(parsed.positionals), rest...))); err != nil {
					return ghArgs{}, err
				}
			}
			if c.passthrough && len(parsed.positionals) > 0 {
				rest = nil
			} else if c.passthrough && len(rest) > 1 {
				rest = rest[:1]
			}
			if len(parsed.positionals) == 0 && len(rest) > 0 {
				parsed.firstPositional = i + 1
			}
			parsed.positionals = append(parsed.positionals, rest...)
			return parsed, nil
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			flag, ok := c.flags[name]
			if !ok {
				return ghArgs{}, cannotPlace(Shown(arg, "an option the command's help does not list"), "is given to "+leaf, api)
			}
			if flag.uncertain {
				return ghArgs{}, cannotPlace(strconv.Quote("--"+name), "is an option whose help does not say whether it takes a value", api)
			}
			if !hasValue {
				switch {
				case !flag.value:
					value, hasValue = "true", true
				case flag.optional:
				case i+1 == len(args):
					return ghArgs{}, cannotPlace(strconv.Quote("--"+name), "has no value", api)
				default:
					i++
					value, hasValue = args[i], true
				}
			}
			if hasValue {
				if err := parsed.set(name, flag, value, arg, api); err != nil {
					return ghArgs{}, err
				}
				parsed.recordContentOption(name, value, i, i == at)
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			for shorts := arg[1:]; shorts != ""; {
				short, rest := shorts[0], shorts[1:]
				name, ok := c.shorts[short]
				if !ok {
					if short == 'h' {
						parsed.help = true
						return parsed, nil
					}
					return ghArgs{}, cannotPlace(Shown(arg, "a short option the command's help does not list"), "is given to "+leaf, api)
				}
				flag := c.flags[name]
				if flag.uncertain {
					return ghArgs{}, cannotPlace(strconv.Quote("--"+name), "is an option whose help does not say whether it takes a value", api)
				}
				value, hasValue := "", true
				switch {
				case len(rest) > 1 && rest[0] == '=':
					value, rest = rest[1:], ""
				case !flag.value:
					value = "true"
				case flag.optional:
					hasValue = false
				case rest != "":
					value, rest = rest, ""
				case i+1 < len(args):
					i++
					value = args[i]
				default:
					return ghArgs{}, cannotPlace(strconv.Quote("--"+name), "has no value", api)
				}
				if hasValue {
					if err := parsed.set(name, flag, value, arg, api); err != nil {
						return ghArgs{}, err
					}
					parsed.recordContentOption(name, value, i, i == at)
				}
				shorts = rest
			}
		default:
			if len(parsed.positionals) == 0 {
				parsed.firstPositional = i
			}
			parsed.positionals = append(parsed.positionals, arg)
		}
	}
	if c.passesGitFlags {
		if err := cloneGitFlags(leaf, passedOn(parsed.positionals)); err != nil {
			return ghArgs{}, err
		}
	}
	return parsed, nil
}

func passedOn(positionals []string) []string {
	if len(positionals) == 0 {
		return nil
	}
	return positionals[1:]
}

var cloneGitFlagTakes = map[string]bool{
	"--quiet": false, "-q": false, "--verbose": false, "-v": false, "--progress": false, "--no-progress": false,
	"--single-branch": false, "--no-single-branch": false, "--no-tags": false, "--sparse": false,
	"--no-checkout": false, "-n": false, "--bare": false, "--mirror": false,
	"--depth": true, "--shallow-since": true, "--shallow-exclude": true,
	"--branch": true, "-b": true, "--origin": true, "-o": true, "--filter": true,
}

func cloneGitFlags(leaf string, passed []string) error {
	i := 0
	if len(passed) > 0 && !strings.HasPrefix(passed[0], "-") {
		i = 1
	}
	for ; i < len(passed); i++ {
		arg := passed[i]
		name, _, joined := strings.Cut(arg, "=")
		takes, known := cloneGitFlagTakes[name]
		switch {
		case !known, joined && (!takes || !strings.HasPrefix(name, "--")):
			return fmt.Errorf("%s hands %s to git clone, which takes only %s from a call: its other flags set the clone's configuration (--config), its hooks (--template), its submodules (--recurse-submodules) or where its objects come from (--reference), and git takes an abbreviation of any of them, so it sends nothing; clone without it, then run git in the clone", leaf, Shown(arg, "a git flag after --"), cloneGitFlagList())
		case takes && !joined:
			if i+1 == len(passed) {
				return fmt.Errorf("%s hands %q to git clone with no value, so it sends nothing", leaf, name)
			}
			i++
		}
	}
	return nil
}

func cloneGitFlagList() string {
	return strings.Join(slices.Sorted(maps.Keys(cloneGitFlagTakes)), ", ")
}

func (p *ghArgs) set(name string, flag ghFlag, value, arg string, api bool) error {
	if why, refused := refusedOptions[name]; refused {
		return fmt.Errorf("%q %s, so it sends nothing", "--"+name, why)
	}
	switch {
	case name == "help":
		help, err := strconv.ParseBool(value)
		if err != nil {
			return cannotPlace(`"--help"`, "has a value that is no boolean", api)
		}
		p.help = help
	case flag.value:
		p.values[name] = append(p.values[name], value)
	default:
		if on, err := strconv.ParseBool(value); err == nil {
			p.booleans[name] = on
		}
	}
	return nil
}

var refusedOptions = map[string]string{
	"editor":             "runs an editor program after the leak guard has read the call and posts the text that program wrote, which the guard never read; write the text in --body or --body-file, which it reads",
	"attach":             "uploads the file it names to GitHub, which the leak guard does not read; write the text in --body or --body-file, which the guard reads",
	"recurse-submodules": "runs `git submodule update --init --recursive`, which fetches each submodule with the submodule's own git configuration, which `legion gh` does not read; check out without it, then run `git submodule update` yourself",
}

var helpTimeout = 30 * time.Second

func init() {
	programbound.Register(&helpTimeout)
}

// ReadHelp is the real gh's help of the command path, `gh <path> --help` (`gh --help` for
// gh's own), run with env (`legion gh`'s allowlisted environment of the caller's GH_CONFIG_DIR,
// cmd/legion's ghChildEnviron) and refused when gh answers it with an error. `legion gh` reads it
// through its keep of the helps gh printed (cmd/legion's ghHelpKeep), which keeps what gh printed
// for the calls after, and never a read that ctx ended. gh runs in a process group of its own,
// which is stopped whole when the read outlives helpTimeout or ctx ends (procgroup.Configure): a
// stop that killed gh alone would leave whatever gh started running, reparented and unwaited for.
// That group is not the terminal's, so none of the terminal's signals reach it, and ctx is how
// they do: `legion gh`'s, which cmd/legion's main cancels on a SIGINT or a SIGTERM and
// cmd/legion's hangupCancels on a SIGHUP. A timeout or an end of ctx that came before gh started,
// which exec then never starts, is said as such, and never as an answer of gh's. gh's error
// output is not printed: it can quote the command's words, which the walk names by their place
// where gh's help lists none of them (ghWalk.named). It runs under leakguard.RunByRealGhVar, so a
// gh that leads back to `legion gh` is refused there, and that refusal, which `legion gh` wrote
// itself and which names only LEGION_GH_PATH, is the one text of gh's error output read back
// (ReentryRefusal): the read fails with it when the output holds it whole.
func ReadHelp(ctx context.Context, gh string, env, path []string) (string, error) {
	bound := programbound.Of(&helpTimeout)
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, append(slices.Clone(path), "--help")...)
	killed := procgroup.Configure(cmd)
	cmd.Env = append(slices.Clone(env), leakguard.RunByRealGhVar+"="+gh)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		switch {
		case killed() && errors.Is(ctx.Err(), context.DeadlineExceeded):
			return "", fmt.Errorf("gh did not answer its help within %s, and its process group was stopped", bound)
		case killed():
			return "", fmt.Errorf("gh's help read was stopped, with its process group: %v", context.Cause(ctx))
		case errors.Is(err, context.DeadlineExceeded):
			return "", fmt.Errorf("gh did not answer its help within %s: the time passed before gh started", bound)
		case ctx.Err() != nil && errors.Is(err, ctx.Err()):
			return "", fmt.Errorf("gh's help read was stopped before gh started: %v", context.Cause(ctx))
		}
		reentry := ReentryRefusal(gh)
		var printed bytes.Buffer
		PrintRefusal(&printed, reentry)
		if bytes.Contains(stderr.Bytes(), printed.Bytes()) {
			return "", reentry
		}
		return "", fmt.Errorf("gh answered its help with %v; its error output is not printed, since it can quote the command's words", err)
	}
	if stdout.Len() == 0 {
		return "", errors.New("gh printed no help")
	}
	return stdout.String(), nil
}

// ReentryRefusal is the refusal of a `legion gh` run under leakguard.RunByRealGhVar, which names
// real, the real gh that ran it: that gh leads back to `legion gh`, as a wrapper or a shim does.
func ReentryRefusal(real string) error {
	return fmt.Errorf("the real gh %s ran `legion gh` again, so it is no real gh but a wrapper or shim that leads back to this one; set LEGION_GH_PATH to the real gh's install path", real)
}

var refusedCommands = map[string]string{
	"agent-task":     "sends the token to the Copilot API host GitHub names, not to GitHub's own API",
	"auth login":     "writes a token into the gh directory, which the daemon alone writes",
	"auth logout":    "removes the token from the gh directory, which the daemon alone writes",
	"auth refresh":   "writes a new token into the gh directory, which the daemon alone writes",
	"auth switch":    "makes another account's token the one the gh directory sends, which the daemon alone decides",
	"auth setup-git": "writes git's global configuration, which the git `legion gh` runs never reads; a pane's git authenticates through `legion git-credential`, which the runtime sets",
	"config set":     "writes the gh directory's configuration, where api_host or http_unix_socket would send the token's requests somewhere other than github.com and any other key is written all the same; the daemon writes that directory, and no Legion role runs this command",
	"gist edit":      "opens an editor program and posts the text it wrote, which the leak guard never read",
}

func refusedCommand(path []string) error {
	for n := len(path); n > 0; n-- {
		refused := strings.Join(path[:n], " ")
		if why, ok := refusedCommands[refused]; ok {
			return fmt.Errorf("`gh %s` %s, so it sends nothing", refused, why)
		}
	}
	return nil
}
