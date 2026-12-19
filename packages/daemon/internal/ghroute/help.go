package ghroute

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ghFlag is one option of a gh command as its help lists it: whether it takes a value, whether
// only after `=` (pflag's NoOptDefVal, `--commit string[="last"]`), whether its help cannot say
// (a placeholder that is itself an option, or a count), the placeholder naming its value, and what
// its value selects (ghOptionKinds).
type ghFlag struct {
	value, optional, uncertain bool
	placeholder, description   string
	selects                    string
}

// ghArg is one name of an argument a leaf's USAGE line names, with its ghArgKind, or none when
// ghArgKinds holds no such name.
type ghArg struct {
	name  string
	kind  ghArgKind
	known bool
}

// ghSlot is one argument a leaf's USAGE line names: the names it may take
// (`[<number> | <url> | <branch>]` is number, url and branch) and whether it takes more than one.
type ghSlot struct {
	args     []ghArg
	variadic bool
}

// ghCommand is what gh's help of one command says: its canonical path (an alias resolved) and the
// cobra aliases it lists for itself; for a group of subcommands, every subcommand and help topic it
// lists, the gh aliases and extensions among them, and whether it runs by itself where no
// subcommand it lists follows it (runs: `gh codespace ports`), which makes it a leaf as well; and,
// for a leaf, its options, its arguments, whether its USAGE passes on the arguments after `--`,
// and whether what it passes on are git clone's flags (`[-- <gitflags>...]`: repo clone, repo
// fork, gist clone), which cloneGitFlags judges.
type ghCommand struct {
	path                          []string
	aliases                       map[string]bool
	group, runs                   bool
	listed, ghAliases, extensions map[string]bool
	flags                         map[string]ghFlag
	shorts                        map[byte]string
	slots                         []ghSlot
	passthrough, passesGitFlags   bool
}

var (
	// ghFlagLine is one option line of gh's help: an optional shorthand, the long name, the
	// boolean marker `[=true|false]` gh 2.104.0 and later print right after a boolean option's
	// name, the placeholder naming its value when it takes one, with pflag's optional-value
	// marker, and the option's description.
	ghFlagLine = regexp.MustCompile(`^\s+(?:-([A-Za-z0-9]), )?--([A-Za-z0-9][A-Za-z0-9-]*)(\[=true\|false\])?(?: (\S+))?(?:\s{2,}(.*)|\s*)$`)
	// ghCommandWord is one word of a command path.
	ghCommandWord = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	// ghSlotName is a named argument of a USAGE line, `<name>`.
	ghSlotName = regexp.MustCompile(`<([^>]+)>`)
	// ghListedCommand is one entry of a help's COMMANDS or HELP TOPICS section,
	// `  <name>:  <description>`.
	ghListedCommand = regexp.MustCompile(`^\s+(\S+):(?:\s|$)`)
)

// ghRunsAnotherProgram are the commands that hand gh's token to a program gh does not hold, by
// their canonical paths: refused before their help is read.
var ghRunsAnotherProgram = map[string]bool{"copilot": true, "extension exec": true}

// readGhCommand reads gh's help of path and parses it (parseGhHelp). what is the command as a
// refusal names it: words gh's help listed as written, any other by its place (ghWalk.named).
func readGhCommand(path []string, what string, help func(path []string) (string, error)) (ghCommand, error) {
	text, err := help(path)
	if err != nil {
		return ghCommand{}, fmt.Errorf("cannot read %s: %w; run gh's own command, and pass -R <owner>/<repo> to name its repository", what, err)
	}
	return parseGhHelp(path, what, text)
}

// parseGhHelp reads gh's help of the command requested, gh's own for none, which a refusal names
// as what (readGhCommand). Its USAGE line names the command's canonical path, which is requested
// itself or a cobra alias of it the help's ALIASES section lists; a path that is a strict prefix
// of requested is gh's help of a parent, which gh prints for a subcommand it does not know, and
// any other path is the help of the command a gh alias stands for, whose expansion may carry
// arguments of its own: both are errors. A help with a `… COMMANDS` section, or a USAGE naming
// `<command>`, is a group's: its COMMANDS and HELP TOPICS sections list what may follow it, and its
// ALIAS COMMANDS and EXTENSION COMMANDS sections the gh aliases and extensions among them. A group
// whose USAGE names no subcommand after its path, only `[flags]`, and whose FLAGS section lists an
// option of its own runs by itself as well (runs), and its help is read as a leaf's too: `gh
// codespace ports [flags]`, which lists forward and visibility, and which gh 2.98.0 and 2.104.0
// run alone, reading its own -R, -c and --json. gh's help says no more of whether a command runs:
// its USAGE is cobra's UseLine, which names `[flags]` for any command with an option, the --help
// every command inherits among them. So `gh codespace [flags]` and `gh extension [flags]`, which
// run nothing and print their help, are told apart by the options they list, the inherited --help
// alone. A group that ran nothing and listed options of its own for its subcommands would be read
// as running, which routes its call as a leaf's rather than letting it run with GH_CONFIG_DIR's
// directory as a call gh only prints for does. A leaf's help must list its options, --help among
// them, every one in a form this reads; anything else is an error, since an option's arity
// decides which argument is a repository.
func parseGhHelp(requested []string, what, text string) (ghCommand, error) {
	spelled := strings.Join(append([]string{"gh"}, requested...), " ")
	lines := strings.Split(text, "\n")
	var usage, section string
	ownOptions := false
	cmd := ghCommand{
		aliases: map[string]bool{}, listed: map[string]bool{}, ghAliases: map[string]bool{}, extensions: map[string]bool{},
		flags: map[string]ghFlag{}, shorts: map[byte]string{},
	}
	for i, line := range lines {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			entry := strings.TrimSpace(line)
			switch {
			case entry == "":
			case section == "FLAGS" || section == "INHERITED FLAGS":
				// Every line of an options section lists one option: a line that does not, such
				// as the continuation of a description gh wrapped, is refused rather than skipped,
				// since a later gh might write an option there in a form this does not know.
				if !strings.HasPrefix(entry, "-") {
					return ghCommand{}, fmt.Errorf("cannot read the options of %s: a line %q of its %s names no option; pass -R <owner>/<repo>", what, entry, section)
				}
				if err := cmd.addFlag(line); err != nil {
					return ghCommand{}, fmt.Errorf("cannot read the options of %s: %w; pass -R <owner>/<repo>", what, err)
				}
				if section == "FLAGS" {
					ownOptions = true
				}
			case section == "ALIASES":
				for _, alias := range strings.Split(entry, ",") {
					cmd.aliases[strings.TrimSpace(alias)] = true
				}
			case strings.HasSuffix(section, "COMMANDS") || section == "HELP TOPICS":
				listed := ghListedCommand.FindStringSubmatch(line)
				if listed == nil {
					return ghCommand{}, fmt.Errorf("cannot read %s's %s: %q; run gh's own commands, with -R <owner>/<repo>", what, section, entry)
				}
				cmd.listed[listed[1]] = true
				switch section {
				case "ALIAS COMMANDS":
					cmd.ghAliases[listed[1]] = true
				case "EXTENSION COMMANDS":
					cmd.extensions[listed[1]] = true
				}
			}
			continue
		}
		// An option at the margin of an options section would otherwise be read as the heading of
		// the next section, and its option never listed.
		if (section == "FLAGS" || section == "INHERITED FLAGS") && strings.HasPrefix(line, "-") {
			return ghCommand{}, fmt.Errorf("cannot read the options of %s: a line %q at the margin of its %s; pass -R <owner>/<repo>", what, strings.TrimSpace(line), section)
		}
		section = strings.TrimSpace(line)
		if strings.HasSuffix(section, "COMMANDS") {
			cmd.group = true
		}
		if section == "USAGE" && usage == "" {
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) != "" {
					usage = strings.TrimSpace(next)
					break
				}
			}
		}
	}
	words := strings.Fields(usage)
	if len(words) == 0 || words[0] != "gh" {
		return ghCommand{}, fmt.Errorf("cannot read %s: its help names no usage; run gh's own command, and pass -R <owner>/<repo> to name its repository", what)
	}
	n := 1
	for n < len(words) && ghCommandWord.MatchString(words[n]) {
		n++
	}
	cmd.path = words[1:n]
	switch {
	case len(cmd.path) < len(requested) && slices.Equal(cmd.path, requested[:len(cmd.path)]):
		return ghCommand{}, fmt.Errorf("gh has no command %s, so it sends no token; pass -R <owner>/<repo>", what)
	case !slices.Equal(cmd.path, requested) && !cmd.aliases[spelled]:
		return ghCommand{}, fmt.Errorf("cannot tell which repository the command targets: %s prints the help of `gh %s`, which lists no such alias, so it is a gh alias, whose expansion may name a repository of its own, and it sends no token; run the gh command it stands for, with -R <owner>/<repo>", what, strings.Join(cmd.path, " "))
	}
	args := strings.Join(words[n:], " ")
	switch {
	case ghUsageNamesSubcommands(args):
		cmd.group = true
	case cmd.group && ownOptions:
		cmd.runs = true
	}
	if cmd.group && !cmd.runs {
		return cmd, nil
	}
	if _, ok := cmd.flags["help"]; !ok {
		return ghCommand{}, fmt.Errorf("cannot read the options of %s: its help lists no --help, so it is no command's whole help; pass -R <owner>/<repo>", what)
	}
	for name, flag := range cmd.flags {
		flag.selects = ghOptionKind(cmd.path, name, flag)
		cmd.flags[name] = flag
	}
	cmd.slots, cmd.passthrough = ghSlots(cmd.path, args)
	if cmd.passthrough {
		placeholder := ""
		if match := ghPassedOnRule.FindStringSubmatch(args); match != nil {
			placeholder = match[1]
		}
		gitFlags, known := ghPassedOnPlaceholders[placeholder]
		leaf := strings.Join(cmd.path, " ")
		switch {
		case ghCloneLeaves[leaf]:
			cmd.passesGitFlags = true
		case !known:
			return ghCommand{}, fmt.Errorf("%s passes %q on after `--`, which is none this command reads (%s), so it cannot tell what gh hands on; it sends nothing", what, placeholder, strings.Join(slices.Sorted(maps.Keys(ghPassedOnPlaceholders)), ", "))
		default:
			cmd.passesGitFlags = gitFlags
		}
	}
	return cmd, nil
}

// ghPassedOnRule finds what a passthrough usage passes on after `--`, the first `<…>` after
// `[--`, in a nested group or not: `<gitflags>` in `[-- <gitflags>...]`, `<scp flags>` in `[--
// [<scp flags>...]]`.
var ghPassedOnRule = regexp.MustCompile(`\[--[\s\[]+(<[^>]*>)`)

// ghPassedOnPlaceholders are what a passthrough leaf of gh 2.98.0's and 2.104.0's may pass on
// after `--`, with whether it is git clone's flags, which cloneGitFlags judges: `<gitflags>`
// (repo clone, repo fork, gist clone), `<ssh-flags>` (codespace ssh) and `<scp flags>` (codespace
// cp). A leaf whose help names any other, or none, is refused, so a later gh that renames
// `<gitflags>` cannot make a clone's flags pass unread.
var ghPassedOnPlaceholders = map[string]bool{"<gitflags>": true, "<ssh-flags>": false, "<scp flags>": false}

// ghCloneLeaves are the leaves that hand git clone what they pass on, whatever their help calls
// it (cli/cli v2.104.0 pkg/cmd/repo/clone/clone.go, repo/fork/fork.go, gist/clone/clone.go): a
// later gh's help that renames `<gitflags>` keeps them judged by cloneGitFlags.
var ghCloneLeaves = map[string]bool{"repo clone": true, "repo fork": true, "gist clone": true}

// ghUsageNamesSubcommands says whether the arguments of a USAGE line, after the command's path,
// are a group's: its subcommand first.
func ghUsageNamesSubcommands(args string) bool {
	return strings.HasPrefix(args, "<command>") || strings.HasPrefix(args, "[subcommand]") || strings.HasPrefix(args, "<subcommand>")
}

// ghHelpTarget reads the words of `gh help <words>` as the path of the command whose help it asks
// for, refusing what TargetOf refuses running it directly (ghWalk.check): gh runs `gh help
// <extension>` as `gh <extension> --help`, which runs the extension on gh's token. gh's own help, a
// command's and a help topic's, sends nothing, and is not named. A word past a leaf, or past a
// group that runs by itself (ghCommand.runs) where it lists no such subcommand, is that leaf's
// argument, which gh's help ignores; an option, which `gh help` takes none of, is an error.
func ghHelpTarget(words []string, help func(path []string) (string, error)) error {
	walk := ghWalk{help: help}
	for i, word := range words {
		if strings.HasPrefix(word, "-") {
			return cannotPlace(Shown(word, "an option given to gh help"), "is refused: `gh help` takes only the names of commands", false)
		}
		if err := walk.check(word); err != nil {
			return err
		}
		if i == len(words)-1 {
			return nil
		}
		read, err := walk.read(word)
		if err != nil || !read.group || (read.runs && !read.listed[words[i+1]]) {
			return err
		}
	}
	return nil
}

// ghWalk walks a command path down gh's own help (help), gh's for the first word: each word is
// checked against its parent's help before its own is read (check), since reading the help of a
// gh alias or an extension the parent lists runs it, then read as the command after the path so
// far (read), a group the parent of the next word.
type ghWalk struct {
	help   func(path []string) (string, error)
	parent *ghCommand
	path   []string
}

// check refuses word, reading gh's own help for the first: a command that runs another program
// (ghRunsAnotherProgram), a gh alias or an extension its parent lists (mayRead), and a first word
// gh's own help does not list, whose help gh may answer by installing an extension for it (gh's
// official-extension stubs, `gh stack` and the like).
func (w *ghWalk) check(word string) error {
	if w.parent == nil {
		gh, err := readGhCommand(nil, "`gh`", w.help)
		if err != nil {
			return err
		}
		w.parent = &gh
	}
	if path := strings.Join(append(slices.Clone(w.path), word), " "); ghRunsAnotherProgram[path] {
		return fmt.Errorf("cannot tell which repository the command targets: `gh %s` runs another program, which reads gh's token itself, so it sends no token; run gh's own commands, with -R <owner>/<repo>", path)
	}
	if err := w.parent.mayRead(word); err != nil {
		return err
	}
	if len(w.path) == 0 && !w.parent.listed[word] {
		return fmt.Errorf("cannot tell which repository the command targets: %s is no command gh's own help lists, and gh may answer it by installing an extension, so it sends no token; run gh's own commands, with -R <owner>/<repo>",
			Shown(word, "the command's first word"))
	}
	return nil
}

// read reads word's help as the command after the walk's path, which becomes the command's
// canonical one, and a group the parent of the next word.
func (w *ghWalk) read(word string) (ghCommand, error) {
	cmd, err := readGhCommand(append(slices.Clone(w.path), word), w.named(word), w.help)
	if err != nil {
		return ghCommand{}, err
	}
	w.path = cmd.path
	if cmd.group {
		w.parent = &cmd
	}
	return cmd, nil
}

// named is the command read reads next, the walk's path and word, as a refusal names it: the path
// as gh's help spelled it, and word, a subcommand's slot, quoted only where the help of the path
// lists it, which no credential is. A word that help does not list, a cobra alias of a subcommand
// among them, is named by its place (Shown), and so is every word when gh's help could not be
// read.
func (w *ghWalk) named(word string) string {
	path := "`" + strings.Join(append([]string{"gh"}, w.path...), " ") + "`"
	if w.parent.listed[word] {
		return path + " and " + strconv.Quote(word)
	}
	return path + " and " + Shown(word, "a subcommand its help does not list")
}

// mayRead refuses word as a subcommand of the group c when c's help lists it as a gh alias, whose
// expansion may name a repository of its own, or an extension, which reads gh's token itself:
// reading the help of either runs it, a shell alias or an extension with whatever it holds. The
// word is quoted as c's help lists it, which is what each refusal is of.
func (c *ghCommand) mayRead(word string) error {
	switch {
	case c.ghAliases[word]:
		return fmt.Errorf("cannot tell which repository the command targets: %q is a gh alias, whose expansion may name a repository of its own, so it sends no token; run the gh command it stands for, with -R <owner>/<repo>", word)
	case c.extensions[word]:
		return fmt.Errorf("cannot tell which repository the command targets: %q is a gh extension, which reads gh's token itself, so it sends no token; run gh's own commands, with -R <owner>/<repo>", word)
	}
	return nil
}

// addFlag records one option line of a FLAGS section, refusing one this cannot read: a line of no
// form gh prints, a placeholder that is pflag's optional-value marker alone (`--web [=true]`,
// which pflag never prints apart from a type), and an option or a shorthand the help already
// listed, which would otherwise replace the first silently. A boolean option takes no value of
// its own after it, only after `=`, which the argument reader takes of every option that takes
// none (`--help=false`), so `--web[=true|false]`, as gh 2.104.0 prints it, is the `--web` gh
// 2.98.0 prints; a line marking an option boolean that also names a value is no form gh prints,
// and is refused.
func (c *ghCommand) addFlag(line string) error {
	match := ghFlagLine.FindStringSubmatch(line)
	if match == nil {
		return fmt.Errorf("an option line %q", strings.TrimSpace(line))
	}
	if match[3] != "" && match[4] != "" {
		return fmt.Errorf("an option line %q, which marks its option boolean and names a value", strings.TrimSpace(line))
	}
	if strings.HasPrefix(match[4], "[=") {
		return fmt.Errorf("an option line %q, whose optional-value marker names no type", strings.TrimSpace(line))
	}
	if _, repeated := c.flags[match[2]]; repeated {
		return fmt.Errorf("an option line %q, which lists --%s again", strings.TrimSpace(line), match[2])
	}
	if match[1] != "" {
		if prior, repeated := c.shorts[match[1][0]]; repeated {
			return fmt.Errorf("an option line %q, whose -%s the help already gives --%s", strings.TrimSpace(line), match[1], prior)
		}
	}
	flag := ghFlag{placeholder: match[4], description: match[5]}
	if flag.placeholder != "" {
		flag.value = true
		if before, _, found := strings.Cut(flag.placeholder, "[="); found && before != "" {
			flag.optional, flag.placeholder = true, before
		}
		// pflag names a count's type, which takes no value, as it names a value's.
		if strings.HasPrefix(flag.placeholder, "-") || flag.placeholder == "count" {
			flag.uncertain = true
		}
	}
	c.flags[match[2]] = flag
	if match[1] != "" {
		c.shorts[match[1][0]] = match[2]
	}
	return nil
}

// ghSlots reads the arguments of the leaf path's USAGE line after the command's path: each
// `<name>`, `[…]` or `{…}` group naming arguments is a slot; `[flags]`, an option a usage names
// (`[--owner | --repo]`, `-s <shell>`) and a `[-- <gitflags>...]` passthrough are not, and the
// last marks passthrough. A group spelled with `...`, or one of whose alternatives names arguments
// in turn (`{<issue> <artifact-number> | <artifact-url>}`), takes more than one argument.
func ghSlots(path []string, args string) (slots []ghSlot, passthrough bool) {
	var groups []string
	depth, start := 0, -1
	for i, r := range args {
		switch {
		case r == '[' || r == '{':
			if depth == 0 {
				start = i
			}
			depth++
		case r == ']' || r == '}':
			depth--
			if depth == 0 && start >= 0 {
				groups = append(groups, args[start:i+1])
				start = -1
			}
		case r == ' ' && depth == 0:
			if start >= 0 {
				groups = append(groups, args[start:i])
				start = -1
			}
		default:
			if depth == 0 && start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		groups = append(groups, args[start:])
	}
	for _, group := range groups {
		inner := strings.Trim(group, "[]{}")
		switch {
		case group == "[flags]":
		case strings.HasPrefix(inner, "-- ") || inner == "--":
			passthrough = true
		case strings.HasPrefix(inner, "-"):
		default:
			var names []string
			for _, m := range ghSlotName.FindAllStringSubmatch(group, -1) {
				names = append(names, m[1])
			}
			if len(names) == 0 {
				names = strings.Fields(strings.ReplaceAll(inner, "|", " "))
			}
			slot := ghSlot{variadic: strings.Contains(group, "...") || ghNamesInTurn(inner)}
			for _, name := range names {
				kind, known := ghArgKindOf(path, name)
				slot.args = append(slot.args, ghArg{name: name, kind: kind, known: known})
			}
			slots = append(slots, slot)
		}
	}
	return slots, passthrough
}

// ghNamesInTurn says whether one of the alternatives of a group's inner text, split at `|`, names
// more than one argument in turn: two of its words name one each (`<issue> <artifact-number>`).
func ghNamesInTurn(inner string) bool {
	for _, alternative := range strings.Split(inner, "|") {
		named := 0
		for _, word := range strings.Fields(alternative) {
			if strings.Contains(word, "<") {
				named++
			}
		}
		if named > 1 {
			return true
		}
	}
	return false
}

// ghArgKind is what one argument name of gh's usages selects — a repository, another repository a
// command acts on beside its own, an owner, a URL that may name a repository, a search query, the
// repository a command creates (OWNER/NAME, or a name alone, which names none), an issue or pull
// request number, which names none (a pr leaf reads OWNER/REPO#N as a branch of its own
// repository, and `gh agent-task`, whose view read it as a repository, is refused whole), a file
// the command uploads ("upload"), which fromCommand refuses, or nothing ("") — and whether it
// stands for one or more arguments, as a plural name does with no `...` (`gh issue edit
// {<numbers> | <urls>}` edits one or more issues).
type ghArgKind struct {
	kind string
	many bool
}

// ghSlotKinds is the ghArgKind of each argument name gh's usages spell, every command of the
// references of gh 2.65.0, 2.98.0, 2.104.0 and 2.107.0; a leaf's quirk (ghLeafQuirks) may give one
// of its own names another. A name neither holds is one this cannot read: an argument filling it
// is refused, never read as naming nothing.
var ghSlotKinds = map[string]ghArgKind{
	"repository":             {kind: "repository"},
	"destination-repo":       {kind: "second-repository"},
	"destination-repository": {kind: "second-repository"},
	"source-repository":      {kind: "second-repository"},
	"owner":                  {kind: "owner"},
	"url":                    {kind: "url"},
	"urls":                   {kind: "url", many: true},
	"pr-url":                 {kind: "url"},
	"discussion-url":         {kind: "url"},
	"comment-url":            {kind: "url"},
	"query":                  {kind: "query", many: true},
	"number":                 {kind: "number"},
	"numbers":                {kind: "number", many: true},
	"pr-number":              {kind: "number"},
	// `gh issue artifact`'s (gh 2.104.0 and later): its issue by number or by URL, `<issue>` being
	// either, as its help says, and its artifact by number or by the URL of its page, which names
	// the artifact's repository (cli/cli v2.107.0 pkg/cmd/issue/artifact/shared/shared.go,
	// parseArtifactURL).
	"issue":           {kind: "url"},
	"issue-number":    {kind: "number"},
	"issue-url":       {kind: "url"},
	"artifact-number": {kind: "number"},
	"artifact-url":    {kind: "url"},
	// Arguments naming no repository, several of them in one slot.
	"files": {many: true}, "sources": {many: true},
	// Arguments naming no repository, one to a slot. A discussion's comment-id may be a node id of
	// a discussion in any repository, which, as a GraphQL query's node id, names none gh could
	// resolve.
	"alias": {}, "asset-name": {}, "branch": {}, "cache-id": {}, "cache-key": {}, "comment-id": {},
	"commit-sha": {}, "commit-SHA": {}, "dest": {}, "directory": {}, "expansion": {}, "file-path": {},
	"filename": {}, "flag": {}, "gist": {}, "id": {}, "image-uri": {}, "key": {}, "key-file": {},
	"key-id": {}, "keyPrefix": {}, "license-key": {}, "local-port": {}, "name": {}, "new-filename": {},
	"newFilename": {}, "new-name": {}, "old-filename": {}, "oldFilename": {}, "path": {}, "pattern": {},
	"pr-branch": {}, "prompt": {}, "remote-port": {}, "ruleset-id": {}, "run-id": {}, "secret-name": {},
	"session-id": {}, "shell": {}, "skill": {}, "skill[@version]": {}, "spdx-id": {}, "SPDX-ID": {},
	"tag": {}, "task description": {}, "template": {}, "type": {}, "urlTemplate": {}, "value": {},
	"variable-name": {}, "workflow-id": {}, "workflow-name": {},
}

// ghLeafQuirk is where gh, for one leaf, departs from what its help says, in what the leaf reads
// as its repository: GH_REPO for its own repository though its -R is a plain string
// (readsGHRepo); every remote's network whatever names its repository (readsAllRemotes); a URL as
// naming its pull request, and so its repository, only at /OWNER/REPO/pull/N, any other as the
// name of a branch of its own repository (pullRequestFinder); an option naming its target in place
// of its own repository (targetOption); and argument names of its own kind (slotKinds).
type ghLeafQuirk struct {
	readsGHRepo, readsAllRemotes, pullRequestFinder bool
	targetOption                                    string
	slotKinds                                       map[string]ghArgKind
}

// ghLeafQuirks are the quirks of gh 2.65.0 through 2.107.0, by leaf path, read from gh's source:
// project link and unlink call gh's repository override with -R a plain string, and act on --team
// when it is given; repo set-default resolves every remote's network before it reads its argument;
// every pr leaf reads a URL through the pr finder (quirkOf); repo create's <name> is the repository
// it creates; and issue artifact create's <file> is a file whose text it uploads as an artifact's
// content, which the leak guard does not read.
var ghLeafQuirks = map[string]ghLeafQuirk{
	"project link":          {readsGHRepo: true, targetOption: "team"},
	"project unlink":        {readsGHRepo: true, targetOption: "team"},
	"repo set-default":      {readsAllRemotes: true},
	"repo create":           {slotKinds: map[string]ghArgKind{"name": {kind: "new-repository"}}},
	"issue artifact create": {slotKinds: map[string]ghArgKind{"file": {kind: "upload"}}},
}

// quirkOf is the leaf path's ghLeafQuirk, every pr leaf reading a URL through gh's pr finder.
func quirkOf(path []string) ghLeafQuirk {
	quirk := ghLeafQuirks[strings.Join(path, " ")]
	if len(path) > 0 && path[0] == "pr" {
		quirk.pullRequestFinder = true
	}
	return quirk
}

// ghArgKindOf is the ghArgKind of the argument name in the usage of the leaf path, its quirk's or
// ghSlotKinds', and whether either holds it.
func ghArgKindOf(path []string, name string) (ghArgKind, bool) {
	if kind, ok := quirkOf(path).slotKinds[name]; ok {
		return kind, true
	}
	kind, ok := ghSlotKinds[name]
	return kind, ok
}

// ghKindRank orders the kinds of a slot's names: the slot is of its most specific name's kind
// (`[<number> | <url> | <branch>]` is a URL's when the argument is one), and of an upload's
// wherever one of its names is a file gh uploads, since any argument filling it may be that file.
var ghKindRank = map[string]int{"": 0, "number": 1, "new-repository": 2, "url": 3, "query": 4, "owner": 5, "second-repository": 6, "repository": 7, "upload": 8}

// kind is what a slot's argument selects, its most specific name's kind, or the first of its names
// that neither table holds or whose kind ghKindRank does not rank, which makes it a slot this
// cannot read.
func (s ghSlot) kind() (kind, unknown string) {
	if len(s.args) == 0 {
		return "", "an argument with no name"
	}
	for _, arg := range s.args {
		rank, ranked := ghKindRank[arg.kind.kind]
		if !arg.known || !ranked {
			return "", arg.name
		}
		if rank > ghKindRank[kind] {
			kind = arg.kind.kind
		}
	}
	return kind, ""
}

// takes says whether one of the slot's names is of kind, whatever the slot's most specific name
// is: `[<repository>] [-- <gitflags>...]`'s first slot takes a repository.
func (s ghSlot) takes(kind string) bool {
	return slices.ContainsFunc(s.args, func(arg ghArg) bool { return arg.kind.kind == kind })
}

// takesMany says whether the slot takes one or more arguments: spelled with `...`, or naming one
// the tables take as several (a plural name, a search query's words).
func (s ghSlot) takesMany() bool {
	return s.variadic || slices.ContainsFunc(s.args, func(arg ghArg) bool { return arg.kind.many })
}

// slotsFor is the slot each of n positional arguments fills, in order, as gh's usage places them
// (slotIndexes).
func (c *ghCommand) slotsFor(n int) ([]ghSlot, bool) {
	indexes, ok := c.slotIndexes(n)
	placed := make([]ghSlot, len(indexes))
	for i, index := range indexes {
		placed[i] = c.slots[index]
	}
	return placed, ok
}

// slotIndexes is the index in c.slots of the slot each of n positional arguments fills, in order,
// as gh's usage places them: the first slot taking more than one takes every argument the slots
// after it leave (`gh codespace cp <sources>... <dest>`), and a usage with none takes no more
// arguments than it has slots.
func (c *ghCommand) slotIndexes(n int) ([]int, bool) {
	many := slices.IndexFunc(c.slots, ghSlot.takesMany)
	if many < 0 && n > len(c.slots) {
		return nil, false
	}
	after := len(c.slots) - many - 1
	indexes := make([]int, n)
	for i := range indexes {
		switch {
		case many < 0 || i < many:
			indexes[i] = i
		case i >= max(n-after, many+1):
			indexes[i] = len(c.slots) - (n - i)
		default:
			indexes[i] = many
		}
	}
	return indexes, true
}

// readsOwnRepository says whether gh resolves the leaf's own repository, from GH_REPO or the
// working directory, when n positional arguments are given and nothing else names it: a leaf that
// reads GH_REPO (readsGHRepo), and one whose usage has a slot for a repository the n arguments
// leave empty (`gh repo view [<repository>]`, `gh repo fork [<repository>]`, `gh repo sync
// [<destination-repository>]`), where gh takes the working directory's.
func (c *ghCommand) readsOwnRepository(n int) bool {
	if c.readsGHRepo() {
		return true
	}
	indexes, _ := c.slotIndexes(n)
	for index, slot := range c.slots {
		if (slot.takes("repository") || slot.takes("second-repository")) && !slices.Contains(indexes, index) {
			return true
		}
	}
	return false
}

// ghOptionKinds is what the value of each option of gh's helps that names a repository, an owner,
// an organization, a team or a URL selects, keyed `--<name> <placeholder>`, or `<path> --<name>
// <placeholder>` for one whose meaning is one command's own: a repository, the repositories of the
// command's --org ("org-repositories", a name alone that organization's), an owner, an owner and
// a name of its own that is no repository ("owner/name": a team, a project), a host, a URL
// that may name a repository ("url": an issue or pull request by number or URL), or nothing
// ("nothing"). It holds every such option of the references of gh 2.65.0, 2.98.0, 2.104.0 and
// 2.107.0: an option whose help mentions one that it does not hold is one this cannot read,
// refused when it is given. An option that mentions none is no selector: gh reads its value as
// text (a body, a title), never as a repository to act on.
var ghOptionKinds = map[string]string{
	"--repo [HOST/]OWNER/REPO":     "repository",
	"--repo OWNER/REPO":            "repository",
	"--repo string":                "repository",
	"--repo strings":               "repository",
	"--branch-repo string":         "repository",
	"--template repository":        "repository",
	"--project owner/number":       "owner/name", // the project's owner owns it; its number is no repository
	"repo sync --source string":    "repository",
	"--repos repositories":         "org-repositories",
	"--owner string":               "owner",
	"--owner strings":              "owner",
	"--org string":                 "owner",
	"--org organization":           "owner",
	"--org login":                  "owner",
	"--repo-owner string":          "owner",
	"--source-owner string":        "owner",
	"--target-owner string":        "owner",
	"--hostname string":            "host",
	"--url string":                 "url",
	"--resource string":            "url", // the pull request whose events `gh event` subscribes to; gh sends the token to its URL's host
	"--add-blocked-by number":      "url",
	"--add-blocking number":        "url",
	"--remove-blocked-by number":   "url",
	"--remove-blocking number":     "url",
	"--add-sub-issue number":       "url",
	"--remove-sub-issue number":    "url",
	"--parent number":              "url",
	"--duplicate-of string":        "url",
	"--blocked-by numbers":         "url",
	"--blocking numbers":           "url",
	"project link --team string":   "owner/name", // OWNER/TEAM: the team's organization owns it
	"project unlink --team string": "owner/name", // likewise
	"--team-mentions string":       "nothing",    // a search filter, not a repository gh acts on
	"--reviewer handle":            "nothing",    // a user or team of the pull request's own repository
	"--review-requested user":      "nothing",    // a search filter, likewise
	"--signer-repo string":         "nothing",    // matched against an attestation, never requested
	"--signer-workflow string":     "nothing",    // likewise
	"--source-digest string":       "nothing",    // likewise
	"--source-ref string":          "nothing",    // likewise
	"--tuf-url string":             "nothing",    // a TUF mirror, not GitHub
	"--exclude strings":            "nothing",    // repositories left out of `gh status`
	"--head string":                "nothing",    // a branch
	"--branch string":              "nothing",    // a branch
	"--homepage URL":               "nothing",    // the new repository's home page
	"--team name":                  "nothing",    // a team of the new repository's organization
	"repo create --source string":  "nothing",    // a local directory
	"--hash-algorithm string":      "nothing",    // the git object hash of the repository gh creates, sha1 or sha256
	"--body string":                "nothing",    // text gh posts, a link artifact's URL among it, never a repository it acts on
	"--fork-name string":           "nothing",
	"--remote string":              "nothing",
	"--description string":         "nothing",
	"--gitignore string":           "nothing",
	"--license string":             "nothing",
	"--default-branch name":        "nothing",
	"--add-topic strings":          "nothing",
	"--remove-topic strings":       "nothing",
	"--visibility string":          "nothing",
	"--visibility strings":         "nothing",
	"--limit int":                  "nothing",
	"--order string":               "nothing",
	"--sort string":                "nothing",
	"--match strings":              "nothing",
	"--include-forks string":       "nothing",
	"--user username":              "nothing", // a user of the --org, which names the owner
}

// ghMentionsSelector is an option's description or placeholder that mentions a repository, an
// owner, an organization, a team or URLs.
var ghMentionsSelector = regexp.MustCompile(`(?i)repositor|owner|organi[sz]ation|\borg\b|\burls?\b|\brepo\b|\bteams?\b`)

// ghOptionKind is what the value of the leaf path's option name selects: its ghOptionKinds kind,
// "unknown" for one whose help mentions a repository, an owner, an organization, a team or URLs
// that the table does not hold, and "" for any other, which selects nothing. An option taking no
// value selects nothing.
func ghOptionKind(path []string, name string, flag ghFlag) string {
	if !flag.value {
		return "nothing"
	}
	key := "--" + name + " " + flag.placeholder
	if kind, ok := ghOptionKinds[strings.Join(path, " ")+" "+key]; ok {
		return kind
	}
	if kind, ok := ghOptionKinds[key]; ok {
		return kind
	}
	if ghMentionsSelector.MatchString(flag.description) || ghMentionsSelector.MatchString(flag.placeholder) {
		return "unknown"
	}
	return ""
}

// readsGHRepo says whether the leaf reads GH_REPO for its own repository: it takes the inherited
// -R, or its quirk says it does.
func (c *ghCommand) readsGHRepo() bool {
	return c.flags["repo"].placeholder == "[HOST/]OWNER/REPO" || quirkOf(c.path).readsGHRepo
}

// ghDefaultMarkerGroups are the top-level groups gh builds with its repoResolvingCmdFactory,
// whose commands resolve their own repository through gh's default marker, a remote's
// gh-resolved setting (cli/cli pkg/cmd/root/root.go, `repoResolvingCmdFactory.BaseRepo =
// factory.SmartBaseRepoFunc(f)`, gh 2.65.0 through 2.104.0; 2.65.0 has neither agent-task nor
// discussion). Every other group keeps gh's BaseRepoFunc, which takes the first of gh's sorted
// remotes and never reads the marker.
var ghDefaultMarkerGroups = map[string]bool{
	"agent-task": true, "browse": true, "discussion": true, "pr": true, "org": true, "issue": true, "release": true,
	"repo": true, "ruleset": true, "run": true, "workflow": true, "label": true, "cache": true, "api": true,
}

// honoursDefaultMarker says whether gh takes the leaf's own repository from its default marker
// where one is set (ghDefaultMarkerGroups) and reads no other remote's: not repo set-default,
// which reads every remote's network (readsAllRemotes), unless its --view or --unset is true,
// where gh returns before it reads a network (cli/cli pkg/cmd/repo/setdefault/setdefault.go).
func (c *ghCommand) honoursDefaultMarker(parsed ghArgs) bool {
	if !ghDefaultMarkerGroups[c.path[0]] {
		return false
	}
	if !quirkOf(c.path).readsAllRemotes {
		return true
	}
	return slices.Equal(c.path, []string{"repo", "set-default"}) && (parsed.booleans["view"] || parsed.booleans["unset"])
}

// isAPI says whether the leaf is gh api, whose argument is an endpoint and which has no -R.
func (c *ghCommand) isAPI() bool { return slices.Equal(c.path, []string{"api"}) }

// quoted is the leaf as a refusal names it, `gh <path>`.
func (c *ghCommand) quoted() string { return "`gh " + strings.Join(c.path, " ") + "`" }
