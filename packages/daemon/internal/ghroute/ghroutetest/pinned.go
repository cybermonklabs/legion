package ghroutetest

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// PinnedCheckPortSHA256 is the digest of the public_leak_check.py ported here.
const PinnedCheckPortSHA256 = "60e49a675a7fdf5760be6c952f32e29f0c3e63c646309a7bea29a248b90c4599"

// PinnedCheckReads reports whether mode_gh treats the call as a read or
// clears a special case before its write checks.
// This argument-only oracle assumes no aliases, no GH_HOST, no internal callback
// markers and no named files or standard input. The cross-check harness runs the
// actual Python check to exercise its environment and file handling separately.
func PinnedCheckReads(argv []string) bool {
	if len(argv) == 0 || slices.Equal(argv, []string{"alias", "list"}) {
		return true
	}
	words, positions, options := pinnedArguments(argv)
	first, second := "", ""
	if len(words) > 0 {
		first = words[0]
	}
	if len(words) > 1 {
		second = words[1]
	}
	verbAt := len(argv)
	if positions[1] >= 0 {
		verbAt = positions[1]
	}
	group := pinnedCommandGroups[first]
	for _, option := range options {
		switch option.name {
		case "-R", "--repo", "--help":
			continue
		}
		if positions[0] >= 0 && option.position < positions[0] {
			return false
		}
		if group && positions[0] < option.position && option.position < verbAt {
			return false
		}
	}
	if first == "secret" {
		return true
	}
	read := first == "" || pinnedReadAll[first] || pinnedReadTwo[first+":"+second] ||
		first == "gist" && pinnedHelp(options)
	if first == "extension" && second == "exec" {
		return false
	}
	if !read && first != "api" {
		return false
	}
	// For these candidate reads, other_host uses all positional words after
	// the command name. Its selector-only path is for filing writes.
	return !pinnedOtherHost(words, options) && (read || pinnedAPIRead(argv, options, second))
}

var (
	pinnedReadAll = wordSet("auth browse completion config alias extension help licenses search status version --help -h --version")
	pinnedReadTwo = wordSet("pr:view pr:list issue:view issue:list run:view run:list repo:view repo:list " +
		"release:view release:list workflow:view workflow:list project:view project:list ruleset:view ruleset:list " +
		"release:download pr:status issue:status pr:checks pr:diff pr:checkout run:watch run:download repo:clone " +
		"repo:set-default ruleset:check variable:get cache:list label:list org:list gpg-key:list ssh-key:list " +
		"codespace:list variable:list attestation:verify attestation:download")
	pinnedValueOptions = wordSet("-R --repo --branch-repo -X --method -f --raw-field -F --field -H --header " +
		"-q --jq -t --template -p --preview --cache --input --hostname -b --body --body-file -T --title " +
		"-n --notes --notes-file -d --description -B --base --head -l --label -a --assignee -m --milestone -r --reviewer --json --subject")
	pinnedFieldOptions = wordSet("-f -F --field --raw-field")
	pinnedURLScheme    = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)
	pinnedGitHubHost   = regexp.MustCompile(`^(?:.+\.)?github\.com$`)
	pinnedHTTPPrefix   = regexp.MustCompile(`(?i)^https?://`)
	pinnedLiteral      = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)
)

// GH_COMMANDS minus GH_STANDALONE_COMMANDS. Standalone commands and
// extensions do not have a verb whose preceding options need this check.
var pinnedCommandGroups = wordSet("agent-task alias attestation auth cache codespace config discussion event " +
	"ext extension extensions gist gpg-key issue label org pr preview project release repo ruleset run search secret ssh-key variable workflow")

// The rows of GH_VALUE_OPTIONS for commands that can reach a read decision.
// Writes do not need their file, input or destination options in this oracle.
var pinnedReadValues = func() map[string]map[string]bool {
	table := make(map[string]map[string]bool)
	for row := range strings.SplitSeq(strings.TrimSpace(`
alias|
alias delete|
alias import|
alias list|
alias set|
api|--cache --field --header --hostname --input --jq --method --preview --raw-field --template -F -H -X -f -p -q -t
attestation|
attestation download|--digest-alg --hostname --limit --owner --predicate-type -L -d -o
attestation verify|--bundle --cert-identity --cert-identity-regex --cert-oidc-issuer --custom-trusted-root --digest-alg --format --hostname --jq --limit --owner --predicate-type --signer-digest --signer-repo --signer-workflow --source-digest --source-ref --template -L -b -d -i -o -q -t
auth|
auth login|--git-protocol --hostname --scopes -h -p -s
auth logout|--hostname --user -h -u
auth refresh|--hostname --remove-scopes --scopes -h -r -s
auth setup-git|--hostname -h
auth status|--hostname --jq --json --template -h
auth switch|--hostname --user -h -u
auth token|--hostname --user -h -u
browse|--branch --commit -b -c
cache|
cache list|--jq --json --key --limit --order --ref --sort --template -L -O -S -k -q -r -t
codespace|
codespace list|--jq --json --limit --org --template --user -L -o -q -t -u
completion|--shell -s
config|
config clear-cache|
config get|--host -h
config list|--host -h
config set|--host -h
extension|
extension browse|
extension create|--precompiled
extension exec|
extension install|--pin
extension list|
extension remove|
extension search|--jq --json --license --limit --order --owner --sort --template -L -q -t
extension upgrade|
gist|
gist clone|
gist create|--desc --filename -d -f
gist delete|
gist edit|--add --desc --filename --remove -a -d -f -r
gist list|--filter --limit -L
gist rename|
gist view|--filename -f
gpg-key|
gpg-key list|
help|
issue|
issue list|--app --assignee --author --jq --json --label --limit --mention --milestone --search --state --template --type -A -L -S -a -l -m -q -s -t
issue status|--jq --json --template -q -t
issue view|--jq --json --template -q -t
label|
label list|--jq --json --limit --order --search --sort --template -L -S -q -t
licenses|
org|
org list|--limit -L
pr|
pr checkout|--branch --worktree -b
pr checks|--interval --jq --json --template -i -q -t
pr diff|--color --exclude -e
pr list|--app --assignee --author --base --head --jq --json --label --limit --search --state --template -A -B -H -L -S -a -l -q -s -t
pr status|--jq --json --template -q -t
pr view|--jq --json --template -q -t
project|
project list|--format --jq --limit --owner --template -L -q -t
project view|--format --jq --owner --template -q -t
release|
release download|--archive --dir --output --pattern -A -D -O -p
release list|--jq --json --limit --order --template -L -O -q -t
release view|--jq --json --template -q -t
repo|
repo clone|--upstream-remote-name -u
repo list|--jq --json --language --limit --template --topic --visibility -L -l -q -t
repo set-default|
repo view|--branch --jq --json --template -b -q -t
ruleset|
ruleset check|
ruleset list|--limit --org -L -o
ruleset view|--org -o
run|
run download|--dir --name --pattern -D -n -p
run list|--branch --commit --created --event --jq --json --limit --status --template --user --workflow -L -b -c -e -q -s -t -u -w
run view|--attempt --job --jq --json --template -a -j -q -t
run watch|--interval -i
search|
search code|--extension --filename --jq --json --language --limit --match --owner --size --template -L -q -t
search commits|--author --author-date --author-email --author-name --committer --committer-date --committer-email --committer-name --hash --jq --json --limit --order --owner --parent --sort --template --tree --visibility -L -q -t
search issues|--app --assignee --author --closed --commenter --comments --created --interactions --involves --jq --json --label --language --limit --match --mentions --milestone --order --owner --project --reactions --search-type --sort --state --team-mentions --template --updated --visibility -L -q -t
search prs|--app --assignee --author --base --checks --closed --commenter --comments --created --head --interactions --involves --jq --json --label --language --limit --match --mentions --merged-at --milestone --order --owner --project --reactions --review --review-requested --reviewed-by --sort --state --team-mentions --template --updated --visibility -B -H -L -q -t
search repos|--created --followers --forks --good-first-issues --help-wanted-issues --include-forks --jq --json --language --license --limit --match --number-topics --order --owner --size --sort --stars --template --topic --updated --visibility -L -q -t
secret|
secret delete|--app --env --org -a -e -o
secret list|--app --env --jq --json --org --template -a -e -o -q -t
secret set|--app --body --env --env-file --org --repos --visibility -a -b -e -f -o -r -v
ssh-key|
ssh-key list|
status|--exclude --org -e -o
variable|
variable get|--env --jq --json --org --template -e -o -q -t
variable list|--env --jq --json --org --template -e -o -q -t
version|
workflow|
workflow list|--jq --json --limit --template -L -q -t
workflow view|--ref -r
`), "\n") {
		path, flags, _ := strings.Cut(row, "|")
		table[path] = wordSet(flags)
	}
	return table
}()

type pinnedOption struct {
	name, value string
	hasValue    bool
	position    int
}

// pinnedArguments mirrors gh_arguments. Option values do not become command
// words or options of their own. After the first -- every word is positional.
func pinnedArguments(argv []string) ([]string, [2]int, []pinnedOption) {
	words := make([]string, 0, len(argv))
	positions := [2]int{-1, -1}
	var options []pinnedOption
	positional := false
	for i := 0; i < len(argv); i++ {
		word := argv[i]
		switch {
		case !positional && word == "--":
			positional = true
		case positional || !strings.HasPrefix(word, "-") || word == "-":
			if len(words) < len(positions) {
				positions[len(words)] = i
			}
			words = append(words, word)
		case strings.HasPrefix(word, "--"):
			name, value, attached := strings.Cut(word, "=")
			if !attached && pinnedValueOption(words, name) && i+1 < len(argv) {
				i++
				value, attached = argv[i], true
			}
			options = append(options, pinnedOption{name, value, attached, i})
		default:
			for offset := 1; offset < len(word); offset++ {
				name, tail := "-"+word[offset:offset+1], word[offset+1:]
				if pinnedValueOption(words, name) {
					value, present := strings.TrimPrefix(tail, "="), tail != ""
					if !present && i+1 < len(argv) {
						i++
						value, present = argv[i], true
					}
					options = append(options, pinnedOption{name, value, present, i})
					break
				}
				value, attached := strings.CutPrefix(tail, "=")
				if !attached {
					value = ""
				}
				options = append(options, pinnedOption{name, value, attached, i})
				if attached {
					break
				}
			}
		}
	}
	return words, positions, options
}

func pinnedHelp(options []pinnedOption) bool {
	for _, option := range slices.Backward(options) {
		if option.name == "-h" || option.name == "--help" {
			switch option.value {
			case "1", "t", "T", "TRUE", "true", "True":
				return true
			default:
				return !option.hasValue
			}
		}
	}
	return false
}

func pinnedValueOption(words []string, option string) bool {
	if option == "-R" || option == "--repo" || option == "--branch-repo" || option == "--hostname" {
		return true
	}
	if len(words) == 0 {
		return pinnedValueOptions[option]
	}
	first := words[0]
	if len(words) >= 2 && pinnedCommandGroups[first] {
		second := words[1]
		// Only aliases of read-relevant rows matter here. The read tables
		// still see the raw spelling, as the Python mode does.
		switch {
		case second == "ls":
			second = "list"
		case first == "gist" && second == "new":
			second = "create"
		case first == "extension" && second == "uninstall":
			second = "remove"
		case first == "secret" && second == "remove":
			second = "delete"
		}
		if value := pinnedReadValues[first+" "+second]; value != nil {
			return value[option]
		}
	}
	if value := pinnedReadValues[first]; value != nil {
		return value[option]
	}
	return pinnedValueOptions[option]
}

func pinnedOtherHost(words []string, options []pinnedOption) bool {
	for _, option := range options {
		switch option.name {
		case "--hostname":
			if option.hasValue && !pinnedGitHubHost.MatchString(strings.ToLower(strings.TrimSpace(option.value))) {
				return true
			}
		case "-R", "--repo", "--branch-repo":
			parts := strings.FieldsFunc(pinnedHTTPPrefix.ReplaceAllString(option.value, ""), func(r rune) bool { return r == '/' })
			if len(parts) > 2 && !strings.EqualFold(parts[0], "github.com") && !strings.EqualFold(parts[0], "www.github.com") {
				return true
			}
		}
	}
	for i := 1; i < len(words); i++ {
		if !pinnedURLScheme.MatchString(words[i]) {
			continue
		}
		u, err := url.Parse(words[i])
		if err != nil {
			return true
		}
		switch strings.ToLower(u.Hostname()) {
		case "github.com", "www.github.com", "api.github.com", "uploads.github.com":
		default:
			return true
		}
	}
	return false
}

func pinnedAPIRead(argv []string, options []pinnedOption, endpoint string) bool {
	if endpoint == "graphql" {
		return !pinnedMutation(argv)
	}
	sends := false
	for _, option := range slices.Backward(options) {
		if (option.name == "-X" || option.name == "--method") && option.hasValue {
			return strings.EqualFold(option.value, "GET") || strings.EqualFold(option.value, "HEAD")
		}
		sends = sends || pinnedFieldOptions[option.name] || option.name == "--input"
	}
	return !sends
}

func pinnedMutation(argv []string) bool {
	for i, word := range argv {
		if hasMutation(word) {
			return true
		}
		var field string
		switch {
		case i > 0 && pinnedFieldOptions[argv[i-1]]:
			field = word
		case strings.HasPrefix(word, "--field=") || strings.HasPrefix(word, "--raw-field="):
			_, field, _ = strings.Cut(word, "=")
		case len(word) > 2 && pinnedFieldOptions[word[:2]]:
			field = word[2:]
		}
		_, value, ok := strings.Cut(field, "=")
		if !ok || strings.HasPrefix(value, "@") {
			continue
		}
		var document any
		if trimmed := strings.TrimSpace(value); (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Unmarshal([]byte(value), &document) == nil {
			if pinnedJSONMutation(document) {
				return true
			}
			continue
		}
		for _, literal := range pinnedLiteral.FindAllString(value, -1) {
			var decoded string
			if json.Unmarshal([]byte(literal), &decoded) == nil && hasMutation(decoded) {
				return true
			}
		}
	}
	return false
}

func pinnedJSONMutation(document any) bool {
	switch value := document.(type) {
	case string:
		return hasMutation(value)
	case []any:
		return slices.ContainsFunc(value, pinnedJSONMutation)
	case map[string]any:
		for key, child := range value {
			if hasMutation(key) || pinnedJSONMutation(child) {
				return true
			}
		}
	}
	return false
}

func hasMutation(text string) bool { return strings.Contains(strings.ToLower(text), "mutation") }

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}
