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
	Watches             bool
	budgetCheckout      bool
	budgetInput         bool
}

type TargetOptions struct {
	PrivateNames bool
	ReadBranch   func() (string, error)
}

// BudgetRefusal refuses final commands whose native child lifetime is not qualified for a cooperative budget.
func BudgetRefusal(target Target) error {
	if target.PrintsOnly {
		return nil
	}
	if !slices.Equal(target.Command, []string{"api"}) {
		return fmt.Errorf("`gh %s` has no deadline-aware native-git or credential-helper lifetime interface for the caller's cooperative budget, so the final gh and its native children were not started", strings.Join(target.Command, " "))
	}
	if target.budgetCheckout {
		return errors.New("the gh API call can expand checkout placeholders through native git, which has no deadline-aware child lifetime interface for the caller's cooperative budget, so the final gh was not started; name the owner, repository and branch explicitly")
	}
	if target.budgetInput {
		return errors.New("the gh API call reads stdin or a file through an input interface not qualified for the caller's cooperative deadline, so the final gh was not started; use inline fields")
	}
	return nil
}

func apiCheckout(parsed ghArgs) bool {
	if len(parsed.positionals) != 0 && (readsBaseRepository(parsed.positionals[0]) || ghBranchPlaceholder.MatchString(parsed.positionals[0])) {
		return true
	}
	for _, field := range parsed.values["field"] {
		_, value, _ := strings.Cut(field, "=")
		if !strings.HasPrefix(value, "@") && (readsBaseRepository(value) || ghBranchPlaceholder.MatchString(value)) {
			return true
		}
	}
	return false
}

func apiInput(parsed ghArgs) bool {
	if lastOption(parsed, "input") != "" {
		return true
	}
	for _, field := range parsed.values["field"] {
		_, value, _ := strings.Cut(field, "=")
		if strings.HasPrefix(value, "@") {
			return true
		}
	}
	return false
}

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

func CallerToken(env map[string]string) string {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if env[name] != "" {
			return name
		}
	}
	return ""
}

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
	budgetCheckout := cmd.isAPI() && apiCheckout(parsed)
	budgetInput := cmd.isAPI() && apiInput(parsed)
	if err := refusedCommand(cmd.path); err != nil {
		return Target{}, err
	}
	watches := slices.Equal(cmd.path, []string{"run", "watch"}) || parsed.booleans["watch"] && !parsed.booleans["web"]
	unrouted := func(err error) (Target, error) {
		if watches {
			return Target{Command: cmd.path, Sent: &leakguard.GhSent{}, Watches: true}, nil
		}
		return Target{}, err
	}
	sel := selectors{api: cmd.isAPI()}
	if err := sel.fromCommand(cmd, parsed); err != nil {
		return unrouted(err)
	}
	if err := sel.fromOwnRepository(cmd, parsed, env, remotes); err != nil {
		return unrouted(err)
	}
	reads := writesNothing(argv, cmd.path)
	graphQLRead := !reads && graphQLQueryRead(argv)
	fallback := ""
	if reads || graphQLRead {
		fallback = env["GH_CONFIG_DIR"]
	}
	dir, err := sel.dir(dirFor, fallback)
	if err != nil {
		return unrouted(err)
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
		RewrittenArgs: rewritten, Watches: watches, budgetCheckout: budgetCheckout, budgetInput: budgetInput,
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

func ReadHelp(ctx context.Context, gh string, env, path []string) (string, error) {
	return readHelp(ctx, gh, env, path, programbound.Of(&helpTimeout))
}

func readHelp(ctx context.Context, gh string, env, path []string, bound time.Duration) (string, error) {
	argv := append(slices.Clone(path), "--help")
	childEnv := append(slices.Clone(env), leakguard.RunByRealGhVar+"="+gh)
	var stdout, stderr bytes.Buffer
	if IsCooperative(ctx) {
		cmd := exec.Command(gh, argv...)
		cmd.Env = childEnv
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.WaitDelay = procgroup.WaitDelayNow()
		if err := RunWaited(ctx, "gh's help read", cmd); err != nil {
			if errors.As(err, new(*NotStarted)) {
				return "", err
			}
			return "", helpFailure(gh, err, stderr.Bytes())
		}
	} else {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		cmd := exec.CommandContext(bounded, gh, argv...)
		killed := procgroup.Configure(cmd)
		cmd.Env = childEnv
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			switch {
			case killed() && errors.Is(bounded.Err(), context.DeadlineExceeded):
				return "", fmt.Errorf("gh did not answer its help within %s, and its process group was stopped", bound)
			case killed():
				return "", fmt.Errorf("gh's help read was stopped, with its process group: %v", context.Cause(bounded))
			case errors.Is(err, context.DeadlineExceeded):
				return "", fmt.Errorf("gh did not answer its help within %s: the time passed before gh started", bound)
			case bounded.Err() != nil && errors.Is(err, bounded.Err()):
				return "", fmt.Errorf("gh's help read was stopped before gh started: %v", context.Cause(bounded))
			}
			return "", helpFailure(gh, err, stderr.Bytes())
		}
	}
	if stdout.Len() == 0 {
		return "", errors.New("gh printed no help")
	}
	return stdout.String(), nil
}

func helpFailure(gh string, err error, stderr []byte) error {
	reentry := ReentryRefusal(gh)
	var printed bytes.Buffer
	PrintRefusal(&printed, reentry)
	if bytes.Contains(stderr, printed.Bytes()) {
		return reentry
	}
	return fmt.Errorf("gh answered its help with %v; its error output is not printed, since it can quote the command's words", err)
}

func ReentryRefusal(real string) error {
	return fmt.Errorf("the real gh %s ran `legion gh` again, so it is no real gh but a wrapper or shim that leads back to this one; set LEGION_GH_PATH to the real gh's install path", real)
}

// WatchRefusal refuses a call that reads GitHub again and again until a run or a head's checks
// finish: Envoy's GitHub topics announce that end, so a session waits on one of them and reads once.
func WatchRefusal(command []string) error {
	if slices.Equal(command, []string{"pr", "checks"}) {
		return errors.New("`gh pr checks --watch` reads the checks from GitHub again and again until they finish, so it sends nothing. " +
			"Wait on Envoy instead: subscribe to notifications.github.<owner>.<repo>.pr.<n>.checks, which fires once a head's checks have all finished, and match the event's head SHA " +
			"(write each dot in the owner and the repository as _), then read the checks once with `gh pr checks <n> -R <owner>/<repo>`")
	}
	return errors.New("`gh run watch` reads the run and its jobs from GitHub again and again until the run ends, so it sends nothing. " +
		"Wait on Envoy instead: subscribe to notifications.github.<owner>.<repo>.workflow.<file>.completed for a run with no pull request, " +
		"or, where the listener publishes CI copies, to notifications.github.<owner>.<repo>.ci.workflow_run.completed for any run, and match the event's run id and attempt; " +
		"for a pull request's run with neither, notifications.github.<owner>.<repo>.pr.<n>.checks fires once the head's checks have all finished " +
		"(write each dot in the owner, the repository and the file name as _), then read the run once with `gh run view <run_id> --attempt <attempt> -R <owner>/<repo>`")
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
