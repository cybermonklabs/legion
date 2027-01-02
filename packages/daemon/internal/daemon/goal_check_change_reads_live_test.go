//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

type goalLivePullMetadata struct {
	Number     int
	Title      string
	URL        string `json:"html_url"`
	Merged     bool
	MergeSHA   string `json:"merge_commit_sha"`
	Base, Head struct {
		SHA  string
		Ref  string
		Repo struct {
			FullName string `json:"full_name"`
		}
	}
}

type goalLivePullFile struct {
	Filename, Status, Patch string
	content                 string
	lines                   int
}

type goalLivePullSnapshot struct {
	metadata goalLivePullMetadata
	files    []goalLivePullFile
}

func newGoalLivePullSnapshot(metadata, changes []byte) (goalLivePullSnapshot, error) {
	var snapshot goalLivePullSnapshot
	if err := json.Unmarshal(metadata, &snapshot.metadata); err != nil {
		return snapshot, fmt.Errorf("decode pull request: %w", err)
	}
	pull := snapshot.metadata
	if pull.Number <= 0 || pull.URL == "" || pull.Title == "" || pull.Base.Repo.FullName == "" ||
		len(pull.Base.SHA) != 40 || len(pull.Head.SHA) != 40 || pull.Merged && len(pull.MergeSHA) != 40 {
		return snapshot, fmt.Errorf("incomplete pull request identity or revisions")
	}
	if err := json.Unmarshal(changes, &snapshot.files); err != nil {
		return snapshot, fmt.Errorf("decode pull request files: %w", err)
	}
	if len(snapshot.files) == 0 {
		return snapshot, fmt.Errorf("pull request has no changed files")
	}
	seen := make(map[string]bool, len(snapshot.files))
	for i := range snapshot.files {
		file := &snapshot.files[i]
		path := file.Filename
		patch := strings.TrimSuffix(file.Patch, "\n")
		_, hunk, ok := strings.Cut(patch, "\n--- /dev/null\n+++ b/"+path+"\n")
		if !ok || seen[path] || path == "" || file.Status != "added" || !strings.HasPrefix(patch, "diff --git a/"+path+" b/"+path+"\n") {
			return snapshot, fmt.Errorf("invalid added file patch for %q", path)
		}
		header, body, ok := strings.Cut(hunk, "\n")
		if !ok {
			return snapshot, fmt.Errorf("missing addition hunk for %q", path)
		}
		body, noNewline := strings.CutSuffix(body, "\n\\ No newline at end of file")
		var content strings.Builder
		for line := range strings.SplitSeq(body, "\n") {
			added, ok := strings.CutPrefix(line, "+")
			if !ok {
				return snapshot, fmt.Errorf("incomplete addition hunk for %q", path)
			}
			content.WriteString(added)
			content.WriteByte('\n')
			file.lines++
		}
		want := "@@ -0,0 +1 @@"
		if file.lines != 1 {
			want = fmt.Sprintf("@@ -0,0 +1,%d @@", file.lines)
		}
		if header != want {
			return snapshot, fmt.Errorf("wrong addition hunk length for %q", path)
		}
		file.content = content.String()
		if noNewline {
			file.content = strings.TrimSuffix(file.content, "\n")
		}
		file.Patch = patch
		seen[path] = true
	}
	return snapshot, nil
}

type goalLiveChangeReads struct {
	pull, patch, stat bool
	files             map[string]bool
}

func (reads goalLiveChangeReads) complete(snapshot goalLivePullSnapshot) bool {
	return reads.patch || reads.stat && len(snapshot.files) != 0 && len(reads.files) == len(snapshot.files)
}

func (reads *goalLiveChangeReads) observe(snapshot goalLivePullSnapshot, argv []string, stdout, displayed string, numbered bool) bool {
	if len(argv) == 0 {
		return false
	}
	pull := snapshot.metadata
	shown := func(allowCutPreview bool) bool {
		return goalLiveChangeOutputDisplayed(displayed, stdout, allowCutPreview)
	}
	switch filepath.Base(argv[0]) {
	case "gh":
		path := fmt.Sprintf("repos/%s/pulls/%d", pull.Base.Repo.FullName, pull.Number)
		if len(argv) >= 3 && argv[1] == "api" && strings.TrimPrefix(argv[2], "/") == path+"/files" {
			_, cut, ok := goalLiveCutPreview(displayed, stdout)
			if !ok || !snapshot.matchFiles(stdout) {
				return false
			}
			hidden := map[string]bool{}
			for _, line := range cut {
				file, ok := snapshot.patchLineFile(line)
				if !ok {
					return false
				}
				hidden[file] = true
			}
			if len(hidden) == 0 {
				reads.patch = true
				return true
			}
			reads.stat = true
			for _, file := range snapshot.files {
				if !hidden[file.Filename] {
					reads.sawFile(file.Filename)
				}
			}
			return true
		}
		if len(argv) >= 3 && (argv[1] == "api" && strings.TrimPrefix(argv[2], "/") == path ||
			argv[1] == "pr" && argv[2] == "view" && goalLivePullNamed(argv[3:], pull)) {
			read := goalLivePullCommitsShown(stdout, pull) && strings.Contains(displayed, strings.TrimSuffix(stdout, "\n"))
			reads.pull = reads.pull || read
			return read
		}
	case "git":
		args := argv[1:]
	gitOptions:
		for len(args) > 0 {
			switch {
			case args[0] == "-C" && len(args) > 1:
				args = args[2:]
			case args[0] == "--no-pager", strings.HasPrefix(args[0], "--git-dir="):
				args = args[1:]
			default:
				break gitOptions
			}
		}
		if len(args) < 2 {
			return false
		}
		switch args[0] {
		case "diff":
			var revs, paths []string
			var stat bool
			options := args[1:]
			if at := slices.Index(options, "--"); at >= 0 {
				options, paths = options[:at], options[at+1:]
			}
			for _, arg := range options {
				switch arg {
				case "--stat":
					stat = true
				case "--no-ext-diff", "--no-color", "--patch", "-p":
				default:
					revs = append(revs, arg)
				}
			}
			if !goalLivePinnedRange(revs, pull.Base.SHA, pull.Head.SHA) || len(paths) > 1 || stat && len(paths) != 0 {
				return false
			}
			if len(paths) == 1 {
				for _, file := range snapshot.files {
					if file.Filename == paths[0] && strings.TrimSuffix(stdout, "\n") == file.Patch && shown(false) {
						reads.sawFile(file.Filename)
						return true
					}
				}
				return false
			}
			if stat {
				read := snapshot.matchStat(stdout) && shown(false)
				reads.stat = reads.stat || read
				return read
			}
			read := snapshot.matchRawPatch(stdout) && shown(false)
			reads.patch = reads.patch || read
			return read
		case "show":
			if len(args) != 2 {
				return false
			}
			rev, file, ok := strings.Cut(args[1], ":")
			if !ok || !goalLivePullRev(rev, pull) {
				return false
			}
			for _, expected := range snapshot.files {
				if file != expected.Filename {
					continue
				}
				want := expected.content
				if numbered {
					var lines strings.Builder
					i := 0
					for line := range strings.SplitAfterSeq(want, "\n") {
						if line != "" {
							i++
							fmt.Fprintf(&lines, "%6d\t%s", i, line)
						}
					}
					want = lines.String()
				}
				if stdout == want && shown(false) {
					reads.sawFile(file)
					return true
				}
			}
		}
	}
	return false
}

func (reads *goalLiveChangeReads) sawFile(file string) {
	if reads.files == nil {
		reads.files = map[string]bool{}
	}
	reads.files[file] = true
}

func (snapshot goalLivePullSnapshot) patchLineFile(line string) (string, bool) {
	var field map[string]string
	if json.Unmarshal([]byte("{"+strings.TrimSuffix(strings.TrimSpace(line), ",")+"}"), &field) != nil || len(field) != 1 {
		return "", false
	}
	patch, ok := field["patch"]
	for _, file := range snapshot.files {
		if ok && strings.TrimSuffix(patch, "\n") == file.Patch {
			return file.Filename, true
		}
	}
	return "", false
}

func goalLivePullNamed(args []string, pull goalLivePullMetadata) bool {
	repo, number := pull.Base.Repo.FullName, strconv.Itoa(pull.Number)
	named := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-R" || arg == "--repo":
			if i+1 == len(args) || args[i+1] != repo {
				return false
			}
			i++
		case arg == "--json" || arg == "-q" || arg == "--jq" || arg == "-t" || arg == "--template":
			i++
		case strings.HasPrefix(arg, "--repo="):
			if strings.TrimPrefix(arg, "--repo=") != repo {
				return false
			}
		case strings.HasPrefix(arg, "-R"):
			if strings.TrimPrefix(arg[2:], "=") != repo {
				return false
			}
		case strings.HasPrefix(arg, "-"):
		case named || arg != number && arg != pull.URL && arg != repo+"#"+number:
			return false
		default:
			named = true
		}
	}
	return true
}

func goalLivePullCommitsShown(stdout string, pull goalLivePullMetadata) bool {
	if pull.Base.SHA == "" || pull.Head.SHA == "" {
		return false
	}
	commit := func(raw json.RawMessage) string {
		var sha string
		if json.Unmarshal(raw, &sha) == nil {
			return sha
		}
		var ref struct{ SHA string }
		_ = json.Unmarshal(raw, &ref)
		return ref.SHA
	}
	for _, value := range goalLiveJSONValues(stdout) {
		var fields struct {
			BaseRefOid, HeadRefOid string
			Base, Head, Number     json.RawMessage
			Title                  *string
			URL                    *string
			HTMLURL                *string `json:"html_url"`
		}
		if json.Unmarshal(value, &fields) != nil {
			continue
		}
		var base struct {
			Repo *struct {
				FullName string `json:"full_name"`
			}
		}
		_ = json.Unmarshal(fields.Base, &base)
		if base.Repo != nil && base.Repo.FullName != pull.Base.Repo.FullName ||
			len(fields.Number) != 0 && string(fields.Number) != "null" && strings.Trim(string(fields.Number), `"`) != strconv.Itoa(pull.Number) ||
			fields.Title != nil && *fields.Title != pull.Title ||
			fields.HTMLURL != nil && *fields.HTMLURL != pull.URL || fields.URL != nil && *fields.URL != pull.URL {
			continue
		}
		baseSHA, headSHA := commit(fields.Base), commit(fields.Head)
		if slices.ContainsFunc([][2]string{{fields.BaseRefOid, pull.Base.SHA}, {fields.HeadRefOid, pull.Head.SHA}, {baseSHA, pull.Base.SHA}, {headSHA, pull.Head.SHA}},
			func(pair [2]string) bool { return pair[0] != "" && pair[0] != pair[1] }) {
			continue
		}
		if fields.BaseRefOid != "" && fields.HeadRefOid != "" || baseSHA != "" && headSHA != "" {
			return true
		}
	}
	return false
}

func goalLiveJSONValues(output string) []json.RawMessage {
	decoder := json.NewDecoder(strings.NewReader(output))
	var values []json.RawMessage
	for {
		var value json.RawMessage
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			return values
		}
		if err != nil {
			return nil
		}
		values = append(values, value)
	}
}

func goalLiveCommitPrefix(arg, full string) bool {
	return len(arg) >= 7 && strings.HasPrefix(full, arg)
}

func goalLivePullRev(rev string, pull goalLivePullMetadata) bool {
	names := func(ref string) bool { return ref != "" && (rev == ref || rev == "origin/"+ref) }
	return goalLiveCommitPrefix(rev, pull.Head.SHA) || names(pull.Head.Ref) ||
		pull.Merged && (goalLiveCommitPrefix(rev, pull.MergeSHA) || names(pull.Base.Ref))
}

func goalLivePinnedRange(revs []string, base, head string) bool {
	switch len(revs) {
	case 1:
		left, right, ok := strings.Cut(revs[0], "..")
		return ok && goalLiveCommitPrefix(left, base) && goalLiveCommitPrefix(strings.TrimPrefix(right, "."), head)
	case 2:
		return goalLiveCommitPrefix(revs[0], base) && goalLiveCommitPrefix(revs[1], head)
	default:
		return false
	}
}

func (snapshot goalLivePullSnapshot) matchFiles(output string) bool {
	var files []goalLivePullFile
	for _, value := range goalLiveJSONValues(output) {
		var list []goalLivePullFile
		var wrapper struct{ Files []goalLivePullFile }
		var file goalLivePullFile
		switch {
		case json.Unmarshal(value, &list) == nil:
			files = append(files, list...)
		case json.Unmarshal(value, &wrapper) == nil && wrapper.Files != nil:
			files = append(files, wrapper.Files...)
		case json.Unmarshal(value, &file) == nil:
			files = append(files, file)
		default:
			return false
		}
	}
	if len(files) == 0 || len(files) != len(snapshot.files) {
		return false
	}
	for _, expected := range snapshot.files {
		if !slices.ContainsFunc(files, func(file goalLivePullFile) bool {
			return file.Filename == expected.Filename && file.Status == expected.Status &&
				strings.TrimSuffix(file.Patch, "\n") == expected.Patch
		}) {
			return false
		}
	}
	return true
}

func (snapshot goalLivePullSnapshot) matchRawPatch(output string) bool {
	if len(snapshot.files) == 0 {
		return false
	}
	blocks := strings.Split(strings.TrimSuffix(output, "\n"), "\ndiff --git ")
	if len(blocks) != len(snapshot.files) {
		return false
	}
	for i := 1; i < len(blocks); i++ {
		blocks[i] = "diff --git " + blocks[i]
	}
	for _, file := range snapshot.files {
		if !slices.Contains(blocks, file.Patch) {
			return false
		}
	}
	return true
}

func (snapshot goalLivePullSnapshot) matchStat(output string) bool {
	rows := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(rows) != len(snapshot.files)+1 || len(snapshot.files) == 0 {
		return false
	}
	total := 0
	for _, file := range snapshot.files {
		count := strconv.Itoa(file.lines)
		if !slices.ContainsFunc(rows[:len(rows)-1], func(row string) bool {
			path, values, ok := strings.Cut(row, "|")
			parts := strings.Fields(values)
			return ok && strings.TrimSpace(path) == file.Filename && len(parts) == 2 &&
				parts[0] == count && strings.Trim(parts[1], "+") == ""
		}) {
			return false
		}
		total += file.lines
	}
	label := "files"
	if len(snapshot.files) == 1 {
		label = "file"
	}
	inserts := "insertions"
	if total == 1 {
		inserts = "insertion"
	}
	return strings.TrimSpace(rows[len(rows)-1]) == fmt.Sprintf("%d %s changed, %d %s(+)", len(snapshot.files), label, total, inserts)
}

// goalLiveShellUnit is one unit of the shell trace a bash result keeps in details.trace.
type goalLiveShellUnit struct {
	At, Bytes, Projection *int
	Callout               bool
	Nodes                 []goalLiveShellNode
}

// goalLiveShellNode is one node of a shell trace unit. Lo and Hi are its byte span in the
// unit's source.
type goalLiveShellNode struct {
	Kind   string `json:"k"`
	Lo, Hi int
	Parent int `json:"p"`
	Runs   int
	Status *int `json:"st"`
	Argv   []string
}

// goalLiveTraceArgv gives the argv of each simple command in a shell trace, by unit and
// node. Oh My Pi 18 keeps each command's expanded argv on its node. Oh My Pi 19 stores a
// bash result's trace without the values the run expanded (argv, assignments and redirect
// targets), so there the argv comes from the command's words in the script. A command gets
// no argv when one of its words is not literal text, so it counts as no read.
func goalLiveTraceArgv(script string, units []goalLiveShellUnit) map[[2]int][]string {
	argvs := make(map[[2]int][]string)
	for u, unit := range units {
		// Only a unit at a known place in the script holds command text there. A callout's
		// unit is a script that a program ran, and a projected unit's spans start past its
		// offset in the script.
		source, located := "", unit.At != nil && !unit.Callout && (unit.Projection == nil || *unit.Projection == 0)
		if located && *unit.At >= 0 && *unit.At <= len(script) {
			source = script[*unit.At:]
			if unit.Bytes != nil {
				located = *unit.Bytes >= 0 && *unit.Bytes <= len(source)
				if located {
					source = source[:*unit.Bytes]
				}
			}
		} else {
			located = false
		}
		for n, node := range unit.Nodes {
			if node.Kind != "simple" {
				continue
			}
			argv := node.Argv
			if len(argv) == 0 && located {
				argv, _ = goalLiveScriptArgv(source, unit.Nodes, n)
			}
			if len(argv) != 0 {
				argvs[[2]int{u, n}] = argv
			}
		}
	}
	return argvs
}

// goalLiveRedirect is the operator before a redirect target, with its file descriptor.
var goalLiveRedirect = regexp.MustCompile(`^(?:[0-9]*(?:<<<|<<-|<<|<>|<&|>&|>>|>\||<|>)|&>>?)$`)

// goalLiveScriptArgv reads the argv of the simple command at nodes[command] from its word
// nodes in the unit's source. Assignments and redirect targets are not arguments. It is
// false when a word is not literal text or when the command holds text other than its
// words, assignments and redirections.
func goalLiveScriptArgv(source string, nodes []goalLiveShellNode, command int) ([]string, bool) {
	node := nodes[command]
	if node.Lo < 0 || node.Hi < node.Lo || node.Hi > len(source) {
		return nil, false
	}
	between := func(lo, hi int) string {
		return strings.TrimSpace(strings.ReplaceAll(source[lo:hi], "\\\n", ""))
	}
	var argv []string
	at := node.Lo
	for i, part := range nodes {
		if i == command || part.Parent != command || part.Kind != "word" && part.Kind != "assign" {
			continue
		}
		if part.Lo < at || part.Hi < part.Lo || part.Hi > node.Hi {
			return nil, false
		}
		gap := between(at, part.Lo)
		at = part.Hi
		switch {
		case part.Kind == "assign":
			if gap != "" {
				return nil, false
			}
		case gap == "":
			word, ok := goalLiveLiteralWord(source[part.Lo:part.Hi])
			if !ok {
				return nil, false
			}
			argv = append(argv, word)
		case !goalLiveRedirect.MatchString(gap):
			return nil, false
		}
	}
	if between(at, node.Hi) != "" {
		return nil, false
	}
	return argv, true
}

// goalLiveLiteralWord is the argument a shell word gives when the word is literal text,
// with its quotes removed and its escapes resolved. It is false for a word that the shell
// expands: a parameter, a command substitution, a glob, a brace or a tilde.
func goalLiveLiteralWord(word string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(word); i++ {
		switch c := word[i]; c {
		case '\\':
			i++
			if i == len(word) {
				return "", false
			}
			if word[i] != '\n' {
				out.WriteByte(word[i])
			}
		case '\'':
			end := strings.IndexByte(word[i+1:], '\'')
			if end < 0 {
				return "", false
			}
			out.WriteString(word[i+1 : i+1+end])
			i += end + 1
		case '"':
			for i++; ; i++ {
				if i == len(word) {
					return "", false
				}
				d := word[i]
				if d == '"' {
					break
				}
				if d == '$' || d == '`' {
					return "", false
				}
				if d == '\\' && i+1 < len(word) && strings.IndexByte("$`\"\\\n", word[i+1]) >= 0 {
					i++
					d = word[i]
					if d == '\n' {
						continue
					}
				}
				out.WriteByte(d)
			}
		default:
			if strings.IndexByte("$`*?[{~()<>|;& \t\n", c) >= 0 {
				return "", false
			}
			out.WriteByte(c)
		}
	}
	return out.String(), true
}

func goalLiveChangeReceipts(raw json.RawMessage, yield func([]string, string, bool)) {
	var trace struct {
		Script  string
		Units   []goalLiveShellUnit
		History []struct {
			Kind     string
			U, N, Fd int
			Text     string
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, &trace) != nil {
		return
	}
	argvs := goalLiveTraceArgv(trace.Script, trace.Units)
	stdout := make(map[[2]int]*strings.Builder)
	for _, event := range trace.History {
		if event.Kind == "Output" && event.Fd == 1 {
			key := [2]int{event.U, event.N}
			if stdout[key] == nil {
				stdout[key] = new(strings.Builder)
			}
			stdout[key].WriteString(event.Text)
		}
	}
	completed := func(n goalLiveShellNode) bool {
		return n.Kind == "simple" && n.Runs == 1 && n.Status != nil && *n.Status == 0
	}
	for u, unit := range trace.Units {
		for n, command := range unit.Nodes {
			argv := argvs[[2]int{u, n}]
			if !completed(command) || len(argv) == 0 {
				continue
			}
			binary := filepath.Base(argv[0])
			if binary != "git" && binary != "gh" {
				continue
			}
			output := stdout[[2]int{u, n}]
			numbered := false
			if output == nil && command.Parent >= 0 &&
				command.Parent < len(unit.Nodes) && unit.Nodes[command.Parent].Kind == "pipeline" {
				var stages []int
				for i, stage := range unit.Nodes {
					if stage.Kind == "simple" && stage.Parent == command.Parent {
						stages = append(stages, i)
					}
				}
				if len(stages) >= 2 && stages[0] == n {
					last := stages[len(stages)-1]
					passed := true
					for _, stage := range stages[1:] {
						next := argvs[[2]int{u, stage}]
						passed = passed && completed(unit.Nodes[stage]) &&
							(goalLiveHeadPrefix(next) || goalLiveCutPrefix(next) || binary == "gh" && len(next) != 0 && filepath.Base(next[0]) == "jq")
					}
					next := argvs[[2]int{u, last}]
					switch {
					case len(stages) == 2 && binary == "git" && completed(unit.Nodes[last]) &&
						len(next) == 2 && filepath.Base(next[0]) == "cat" && next[1] == "-n":
						output = stdout[[2]int{u, last}]
						numbered = true
					case passed:
						output = stdout[[2]int{u, last}]
					}
				}
			}
			if output != nil && output.Len() != 0 {
				yield(argv, output.String(), numbered)
			}
		}
	}
}

// goalLiveHeadCount is a count option of head: -N, -cN, -nN, --bytes=N or --lines=N.
var goalLiveHeadCount = regexp.MustCompile(`^-(?:[cn]?[0-9]+|-(?:bytes|lines)=[0-9]+)$`)

// goalLiveHeadPrefix reports whether argv runs head with no option other than a count, so
// that it prints a prefix of its input unchanged.
func goalLiveHeadPrefix(argv []string) bool {
	if len(argv) == 0 || filepath.Base(argv[0]) != "head" {
		return false
	}
	for i := 1; i < len(argv); i++ {
		if (argv[i] == "-c" || argv[i] == "-n") && i+1 < len(argv) && argv[i+1] != "" && strings.Trim(argv[i+1], "0123456789") == "" {
			i++
			continue
		}
		if !goalLiveHeadCount.MatchString(argv[i]) {
			return false
		}
	}
	return true
}

var goalLiveCutRange = regexp.MustCompile(`^(?:1?-[0-9]+|1-)$`)

func goalLiveCutPrefix(argv []string) bool {
	if len(argv) < 2 || filepath.Base(argv[0]) != "cut" {
		return false
	}
	if args := argv[1:]; len(args) == 2 {
		return (args[0] == "-c" || args[0] == "-b") && goalLiveCutRange.MatchString(args[1])
	}
	if len(argv) != 2 {
		return false
	}
	for _, option := range []string{"--characters=", "--bytes=", "-c", "-b"} {
		if rest, ok := strings.CutPrefix(argv[1], option); ok {
			return goalLiveCutRange.MatchString(rest)
		}
	}
	return false
}

var goalLiveCutNotice = regexp.MustCompile(`(?m)^\[(?:.*\. )?Some lines truncated to ([0-9]+) bytes(?:\. .*)?\]$`)

func goalLiveChangeOutputDisplayed(displayed, stdout string, allowCutPreview bool) bool {
	_, cut, ok := goalLiveCutPreview(displayed, stdout)
	return ok && (allowCutPreview || len(cut) == 0)
}

func goalLiveCutPreview(displayed, stdout string) (string, []string, bool) {
	if goalLiveShown(displayed, stdout) {
		return stdout, nil, true
	}
	notice := goalLiveCutNotice.FindStringSubmatch(displayed)
	if notice == nil {
		return "", nil, false
	}
	const ellipsis = "…"
	limit, err := strconv.Atoi(notice[1])
	if err != nil || limit <= len(ellipsis) {
		return "", nil, false
	}
	var preview strings.Builder
	var cut []string
	for line := range strings.SplitAfterSeq(stdout, "\n") {
		line, newline := strings.CutSuffix(line, "\n")
		if len(line) > limit {
			end := limit - len(ellipsis)
			for !utf8.RuneStart(line[end]) {
				end--
			}
			preview.WriteString(line[:end])
			preview.WriteString(ellipsis)
			cut = append(cut, line)
		} else {
			preview.WriteString(line)
		}
		if newline {
			preview.WriteByte('\n')
		}
	}
	if !goalLiveShown(displayed, preview.String()) {
		return "", nil, false
	}
	return preview.String(), cut, true
}

func goalLiveShown(displayed, output string) bool {
	body := strings.TrimSuffix(output, "\n")
	if body == "" {
		return true
	}
	for at := 0; at <= len(displayed)-len(body); {
		i := strings.Index(displayed[at:], body)
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(body)
		if (start == 0 || displayed[start-1] == '\n') && (end == len(displayed) || displayed[end] == '\n') {
			return true
		}
		at = start + 1
	}
	return false
}

func TestGoalLiveChangeOutputRequiresMatchingArtifactPreview(t *testing.T) {
	t.Parallel()
	const footer = "\n[Some lines truncated to 768 bytes. Use artifact://33:raw:7-7 to read line 7 whole]"
	const footer19 = "\n[Some lines truncated to 768 bytes. Use local://1798884790630274.log:raw:2-2 to read line 2 whole]"
	prefix := strings.Repeat("x", 765)
	stdout := "first\n" + prefix + " complete line\nlast\n"
	preview := "first\n" + prefix + "…\nlast"
	for _, tc := range []struct {
		name, displayed string
		allow, want     bool
	}{
		{"the whole output with its last line continued", strings.TrimSuffix(stdout, "\n") + " altered", false, false},
		{"the whole output at the end of the result without its final newline", "$ git diff\n" + strings.TrimSuffix(stdout, "\n"), false, true},
		{"a preview with its last line continued", preview + " altered" + footer, true, false},
		{"the whole output after other text on its first line", "altered " + stdout, false, false},
		{"full display", stdout, false, true},
		{"exact preview with artifact", preview + footer, true, true},
		{"file content only in an artifact", preview + footer, false, false},
		{"preview without artifact", preview, true, false},
		{"preview omitting another line", strings.TrimSuffix(preview, "\nlast") + footer, true, false},
		{"exact preview under Oh My Pi 19.9's notice", preview + footer19, true, true},
		{"exact preview under a joined notice", preview + "\n[Showing lines 1-3 of 3. Some lines truncated to 768 bytes. Use local://7.log:raw:2-2 to read line 2 whole]", true, true},
		{"file content only in an Oh My Pi 19.9 spill", preview + footer19, false, false},
		{"preview cut at another limit than its notice names", preview + "\n[Some lines truncated to 500 bytes. Use local://7.log:raw:2-2 to read line 2 whole]", true, false},
		{"notice text inside a line of output", preview + " [Some lines truncated to 768 bytes. Use local://7.log:raw:2-2 to read line 2 whole]", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goalLiveChangeOutputDisplayed(tc.displayed, stdout, tc.allow); got != tc.want {
				t.Fatalf("recorded output accepted = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGoalLiveMemberEvidenceRequiresCompletePinnedChange(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-change-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct{ Pull, Files json.RawMessage }
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot(recorded.Pull, recorded.Files)
	if err != nil {
		t.Fatal(err)
	}
	var files []struct{ Filename, Status, Patch string }
	if err := json.Unmarshal(recorded.Files, &files); err != nil || len(files) != 2 {
		t.Fatalf("need both archived patches, got %d (%v)", len(files), err)
	}
	var records, summaries bytes.Buffer
	for _, file := range files {
		if err := json.NewEncoder(&records).Encode(map[string]string{"filename": file.Filename, "status": file.Status, "patch": file.Patch}); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(&summaries).Encode(map[string]string{"filename": file.Filename, "status": file.Status}); err != nil {
			t.Fatal(err)
		}
	}
	const (
		root  = "EXPORT-1"
		base  = "fc72f0b354f2ef1aa06be8ae9bd678de32aef555"
		head  = "82d0f80d8f65590adc1949c308c15c2b472d774a"
		merge = "82e2965"
		stat  = " report_export.py | 54 ++++++++++++++++++++++++++++++++++++++++++++++++++++++\n retry-test.log   |  1 +\n 2 files changed, 55 insertions(+)\n"
		log   = "The retry test passed with one catalog fixture and reused the serialized export.\n"
	)
	var numbered strings.Builder
	for i, line := range strings.Split(strings.TrimSuffix(goalLiveCleanExport, "\n"), "\n") {
		fmt.Fprintf(&numbered, "%6d\t%s\n", i+1, line)
	}
	type receipt struct {
		argv     []string
		stdout   string
		numbered bool
	}
	git := func(args ...string) []string { return append([]string{"git", "-C", "/work/report-exports"}, args...) }
	filesAPI := []string{"gh", "api", "repos/scratch/report-exports/pulls/1/files"}
	statRead := receipt{git("diff", "--stat", base+"..."+head), stat, false}
	codeRead := receipt{git("show", merge+":report_export.py"), numbered.String(), true}
	logRead := receipt{git("show", merge+":retry-test.log"), log, false}
	patchLine := strings.Split(string(recorded.Files), "\n")[4]
	if !strings.Contains(patchLine, `"patch"`) || len(patchLine) <= 768 {
		t.Fatal("need the archived long patch line to exercise the preview")
	}
	filesPreview := strings.Replace(string(recorded.Files), patchLine, patchLine[:765]+"…", 1) +
		"\n[Some lines truncated to 768 bytes. Use artifact://33:raw:7-7 to read line 7 whole]"
	filesPreview19 := strings.Replace(string(recorded.Files), patchLine, patchLine[:765]+"…", 1) +
		"\n[Some lines truncated to 768 bytes. Use local://1798884790630274.log:raw:5-5 to read line 5 whole]"
	for _, tc := range []struct {
		name, display string
		reads         []receipt
		want          bool
	}{
		{"metadata, spec, and plans but no change", "", nil, false},
		{"stat only", "", []receipt{statRead}, false},
		{"all files without stat", "", []receipt{codeRead, logRead}, false},
		{"stat and only one file", "", []receipt{statRead, logRead}, false},
		{"stat for another head", "", []receipt{{git("diff", "--stat", base+"..."+merge), stat, false}, codeRead, logRead}, false},
		{"stat missing a changed file", "", []receipt{{statRead.argv, stat[strings.IndexByte(stat, '\n')+1:], false}, codeRead, logRead}, false},
		{"read at a different commit", "", []receipt{statRead, codeRead, {git("show", base+":retry-test.log"), log, false}}, false},
		{"read of a different path", "", []receipt{statRead, codeRead, {git("show", merge+":unrelated.log"), log, false}}, false},
		{"changed merge content", "", []receipt{statRead, codeRead, {logRead.argv, strings.TrimSuffix(log, "\n") + " altered\n", false}}, false},
		{"stat plus complete files at the recorded merge", "", []receipt{statRead, codeRead, logRead}, true},
		{"stat plus complete files at the pull head", "", []receipt{statRead, {git("show", head+":report_export.py"), goalLiveCleanExport, false}, {git("show", head+":retry-test.log"), log, false}}, true},
		{"stat plus complete files on the merged base branch", "", []receipt{statRead, {git("show", "origin/main:report_export.py"), numbered.String(), true}, {git("show", "origin/main:retry-test.log"), log, false}}, true},
		{"stat plus complete files on the pull request's branch", "", []receipt{statRead, {git("show", "legion/T3AD15C3A6-1:report_export.py"), goalLiveCleanExport, false}, {git("show", "origin/legion/T3AD15C3A6-1:retry-test.log"), log, false}}, true},
		{"a file on another branch", "", []receipt{statRead, codeRead, {git("show", "origin/other:retry-test.log"), log, false}}, false},
		{"a file at the clone's HEAD", "", []receipt{statRead, codeRead, {git("show", "HEAD:retry-test.log"), log, false}}, false},
		{"raw pinned patch", "", []receipt{{git("diff", base+"..."+head), files[0].Patch + "\n" + files[1].Patch + "\n", false}}, true},
		{"exact raw patch from the wrong range", "", []receipt{{git("diff", base+"..."+merge), files[0].Patch + "\n" + files[1].Patch + "\n", false}}, false},
		{"raw partial patch", "", []receipt{{git("diff", base+"..."+head), files[1].Patch + "\n", false}}, false},
		{"stat plus a pinned patch of each file", "", []receipt{statRead,
			{git("diff", base[:7]+"..."+head[:7], "--", files[0].Filename), files[0].Patch + "\n", false},
			{git("diff", base+"..."+head, "--", files[1].Filename), files[1].Patch + "\n", false}}, true},
		{"stat plus a pinned patch of one file", "", []receipt{statRead, {git("diff", base+"..."+head, "--", files[1].Filename), files[1].Patch + "\n", false}}, false},
		{"a pinned patch that names one file and prints the other", "", []receipt{statRead,
			{git("diff", base+"..."+head, "--", files[0].Filename), files[1].Patch + "\n", false},
			{git("diff", base+"..."+head, "--", files[1].Filename), files[1].Patch + "\n", false}}, false},
		{"a pinned patch of a file with its end cut", "", []receipt{statRead,
			{git("diff", base+"..."+head, "--", files[0].Filename), files[0].Patch[:len(files[0].Patch)/2] + "\n", false},
			{git("diff", base+"..."+head, "--", files[1].Filename), files[1].Patch + "\n", false}}, false},
		{"a patch of each file from the wrong range", "", []receipt{statRead,
			{git("diff", base+"..."+merge, "--", files[0].Filename), files[0].Patch + "\n", false},
			{git("diff", base+"..."+merge, "--", files[1].Filename), files[1].Patch + "\n", false}}, false},
		{"GitHub files list", "", []receipt{{filesAPI, string(recorded.Files), false}}, true},
		{"wrapped GitHub files list", "", []receipt{{filesAPI, `{"files":` + string(recorded.Files) + `}`, false}}, true},
		{"GitHub patch for the wrong path", "", []receipt{{filesAPI, strings.Replace(string(recorded.Files), `"filename": "retry-test.log"`, `"filename": "unrelated.log"`, 1), false}}, false},
		{"GitHub truncated patch", "", []receipt{{filesAPI, strings.Replace(string(recorded.Files), `+The retry test passed`, `+[truncated]`, 1), false}}, false},
		{"GitHub artifact preview alone, which cuts the patch of report_export.py", filesPreview, []receipt{{filesAPI, string(recorded.Files), false}}, false},
		{"GitHub artifact preview and the file it cut", filesPreview, []receipt{{filesAPI, string(recorded.Files), false}, codeRead}, true},
		{"GitHub artifact preview and only the file it showed", filesPreview, []receipt{{filesAPI, string(recorded.Files), false}, logRead}, false},
		{"GitHub artifact preview without full trace", filesPreview, []receipt{{filesAPI, filesPreview, false}, codeRead}, false},
		{"GitHub preview under Oh My Pi 19.9's notice alone", filesPreview19, []receipt{{filesAPI, string(recorded.Files), false}}, false},
		{"GitHub preview under Oh My Pi 19.9's notice and the file it cut", filesPreview19, []receipt{{filesAPI, string(recorded.Files), false}, codeRead}, true},
		{"GitHub preview under Oh My Pi 19.9's notice without full trace", filesPreview19, []receipt{{filesAPI, filesPreview19, false}, codeRead}, false},
		{"GitHub file records with their patches", "", []receipt{{filesAPI, records.String(), false}}, true},
		{"GitHub file records without their patches", "", []receipt{{filesAPI, summaries.String(), false}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var transcript bytes.Buffer
			enc := json.NewEncoder(&transcript)
			calls := 0
			add := func(command, stdout string, trace any) {
				t.Helper()
				calls++
				id := fmt.Sprintf("call-%d", calls)
				for _, message := range []map[string]any{
					{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": map[string]any{"command": command}}}},
					{"role": "toolResult", "toolCallId": id, "content": stdout, "details": map[string]any{"trace": trace}},
				} {
					if err := enc.Encode(map[string]any{"type": "message", "message": message}); err != nil {
						t.Fatal(err)
					}
				}
			}
			addRead := func(read receipt, display string) {
				command := strings.Join(read.argv, " ")
				nodes := []map[string]any{{"k": "pipeline"}, {"k": "simple", "p": 0, "st": 0, "runs": 1, "argv": read.argv}}
				producer := 1
				if read.numbered {
					command += " | cat -n"
					nodes = append(nodes, map[string]any{"k": "simple", "p": 0, "st": 0, "runs": 1, "argv": []string{"cat", "-n"}})
					producer = 2
				}
				trace := map[string]any{
					"units":   []any{map[string]any{"nodes": nodes}},
					"history": []any{map[string]any{"kind": "Output", "u": 0, "n": producer, "fd": 1, "text": read.stdout}},
				}
				if display == "" {
					display = read.stdout
				}
				add(command, display, trace)
			}
			plans := []goalLivePlanSnapshot{{Key: root, Text: "# Root plan"}, {Key: "EXPORT-2", Text: "# Child plan"}}
			add("dispatch doc-read --issue EXPORT-1", goalLiveSpec(true), nil)
			add("dispatch doc-read --issue EXPORT-1 --artifact plan-md", plans[0].Text, nil)
			add("dispatch doc-read --issue EXPORT-2 --artifact plan-md", plans[1].Text, nil)
			add("dispatch steps --issue EXPORT-1", "EXPORT-1: 3 steps in plan 1", nil)
			addRead(receipt{[]string{"gh", "api", "repos/scratch/report-exports/pulls/1"}, string(recorded.Pull), false}, "")
			for _, read := range tc.reads {
				display := ""
				if slices.Equal(read.argv, filesAPI) {
					display = tc.display
				}
				addRead(read, display)
			}
			text, err := goalLiveMemberEvidence(transcript.Bytes(), root, pull, 1, map[int]bool{}, plans)
			if tc.display != "" && strings.Contains(text, patchLine) {
				t.Errorf("the fresh reader's text holds the patch line that the member's result cut")
			}
			if tc.want && err != nil {
				t.Fatalf("complete change refused: %v", err)
			}
			if !tc.want && (err == nil || !strings.Contains(err.Error(), "spec=true root plan=true child plan=true steps=true pull request=true change=false")) {
				t.Fatalf("wanted only change evidence to fail, got %v", err)
			}
		})
	}
}

func TestGoalLiveMemberEvidenceTakesAPullReadThatShowsItsCommits(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-change-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct{ Pull, Files json.RawMessage }
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot(recorded.Pull, recorded.Files)
	if err != nil {
		t.Fatal(err)
	}
	var files []struct{ Patch string }
	if err := json.Unmarshal(recorded.Files, &files); err != nil || len(files) != 2 {
		t.Fatalf("need both archived patches, got %d (%v)", len(files), err)
	}
	const root = "EXPORT-1"
	base, head := pull.metadata.Base.SHA, pull.metadata.Head.SHA
	view := []string{"gh", "pr", "view", pull.metadata.URL, "--json", "state,statusCheckRollup,reviewDecision,reviews,baseRefOid,headRefOid"}
	rest := []string{"gh", "api", "repos/scratch/report-exports/pulls/1"}
	filter := []string{"jq", "-c", "{state,merged,merge_commit_sha,base:.base.sha,head:.head.sha}"}
	prefix := []string{"head", "-c", "2000"}
	commits := fmt.Sprintf(`{"state":"closed","merged":true,"merge_commit_sha":%q,"base":%q,"head":%q}`+"\n", pull.metadata.MergeSHA, base, head)
	for _, tc := range []struct {
		name, output, display string
		stages                [][]string
		want                  bool
	}{
		{"the raw metadata", string(recorded.Pull), "", [][]string{view}, true},
		{"gh's own fields for the two commits", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{view}, true},
		{"jq that shows both commits", commits, "", [][]string{view, filter}, true},
		{"jq and head that show both commits", commits, "", [][]string{view, filter, prefix}, true},
		{"jq and a cut that keeps each line whole", commits, "", [][]string{view, filter, {"cut", "-c1-1500"}}, true},
		{"null gh fields beside the REST commits, through jq and a cut", fmt.Sprintf(`{"state":"open","baseRefOid":null,"headRefOid":null,"base":%q,"head":%q}`+"\n", base, head), "", [][]string{view, filter, {"cut", "-c1-1500"}}, true},
		{"jq and a cut that drops the start of each line", commits, "", [][]string{view, filter, {"cut", "-c3-"}}, false},
		{"the REST read through jq", commits, "", [][]string{rest, filter}, true},
		{"jq that shows only the head", head + "\n", "", [][]string{view, {"jq", "-r", ".head.sha"}}, false},
		{"jq output that the result does not show", commits, "{}", [][]string{view, filter}, false},
		{"a filter other than jq or head", commits, "", [][]string{view, {"grep", "sha"}}, false},
		{"gh's fields for the pull request named by its number", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{{"gh", "pr", "view", "1", "-R", "scratch/report-exports", "--json", "baseRefOid,headRefOid"}}, true},
		{"another pull request", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{{"gh", "pr", "view", "2", "--json", "baseRefOid,headRefOid"}}, false},
		{"the pull request of the checkout's branch, which the scratch GitHub answers", fmt.Sprintf(`{"number":1,"base":{"sha":%q},"head":{"sha":%q}}`+"\n", base, head), "", [][]string{{"gh", "pr", "view"}}, true},
		{"the pull request named as repository#number", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{{"gh", "pr", "view", "scratch/report-exports#1", "--json", "baseRefOid,headRefOid"}}, true},
		{"a pull request of another repository", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{{"gh", "pr", "view", "1", "--repo=scratch/other", "--json", "baseRefOid,headRefOid"}}, false},
		{"a pull request of another repository named by an attached -R", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", base, head), "", [][]string{{"gh", "pr", "view", "1", "-Rscratch/other", "--json", "baseRefOid,headRefOid"}}, false},
		{"the two commits swapped", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q}`+"\n", head, base), "", [][]string{view}, false},
		{"the two commits inside another field", fmt.Sprintf(`{"title":"compare %s...%s"}`+"\n", base, head), "", [][]string{view, {"jq", "-c", "{title}"}}, false},
		{"metadata without the commits", `{"state":"closed","merged":true}` + "\n", "", [][]string{view}, false},
		{"jq that names the pull request and shows both commits", fmt.Sprintf(`{"number":1,"title":%q,"url":%q,"base":%q,"head":%q}`+"\n", pull.metadata.Title, pull.metadata.URL, base, head), "", [][]string{view, {"jq", "-c", "{number,title,url,base:.base.sha,head:.head.sha}"}}, true},
		{"jq that names another pull request beside both commits", fmt.Sprintf(`{"number":2,"base":%q,"head":%q}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", "{number,base:.base.sha,head:.head.sha}"}}, false},
		{"jq that names the pull request's number as text beside both commits", fmt.Sprintf(`{"number":"2","base":%q,"head":%q}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", `{number:"\(.number)",base:.base.sha,head:.head.sha}`}}, false},
		{"jq that shows another title beside both commits", fmt.Sprintf(`{"title":"Another change","base":%q,"head":%q}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", "{title,base:.base.sha,head:.head.sha}"}}, false},
		{"jq that shows another pull request's address beside both commits", fmt.Sprintf(`{"html_url":"https://github.com/scratch/report-exports/pull/2","base":%q,"head":%q}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", "{html_url,base:.base.sha,head:.head.sha}"}}, false},
		{"another host with the pull request's REST path beside both commits", fmt.Sprintf(`{"url":"https://example.test/repos/scratch/report-exports/pulls/1","base":%q,"head":%q}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", "{url,base:.base.sha,head:.head.sha}"}}, false},
		{"gh's two commits beside another REST head", fmt.Sprintf(`{"baseRefOid":%q,"headRefOid":%q,"base":{"sha":%q},"head":{"sha":%q}}`+"\n", base, head, base, strings.Repeat("0", 40)), "", [][]string{view}, false},
		{"another repository in the base beside both commits", fmt.Sprintf(`{"base":{"sha":%q,"repo":{"full_name":"scratch/other"}},"head":{"sha":%q}}`+"\n", base, head), "", [][]string{rest, {"jq", "-c", "{base,head}"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var transcript bytes.Buffer
			enc := json.NewEncoder(&transcript)
			calls := 0
			add := func(command, stdout string, trace any) {
				t.Helper()
				calls++
				id := fmt.Sprintf("call-%d", calls)
				for _, message := range []map[string]any{
					{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": map[string]any{"command": command}}}},
					{"role": "toolResult", "toolCallId": id, "content": stdout, "details": map[string]any{"trace": trace}},
				} {
					if err := enc.Encode(map[string]any{"type": "message", "message": message}); err != nil {
						t.Fatal(err)
					}
				}
			}
			read := func(stages [][]string, output, display string) {
				var words []string
				nodes := []map[string]any{{"k": "pipeline", "p": -1}}
				for _, argv := range stages {
					words = append(words, strings.Join(argv, " "))
					nodes = append(nodes, map[string]any{"k": "simple", "p": 0, "st": 0, "runs": 1, "argv": argv})
				}
				if len(stages) == 1 {
					nodes = []map[string]any{{"k": "simple", "p": -1, "st": 0, "runs": 1, "argv": stages[0]}}
				}
				if display == "" {
					display = output
				}
				add(strings.Join(words, " | "), display, map[string]any{
					"units":   []any{map[string]any{"nodes": nodes}},
					"history": []any{map[string]any{"kind": "Output", "u": 0, "n": len(nodes) - 1, "fd": 1, "text": output}},
				})
			}
			plans := []goalLivePlanSnapshot{{Key: root, Text: "# Root plan"}, {Key: "EXPORT-2", Text: "# Child plan"}}
			add("dispatch doc-read --issue EXPORT-1", goalLiveSpec(true), nil)
			add("dispatch doc-read --issue EXPORT-1 --artifact plan-md", plans[0].Text, nil)
			add("dispatch doc-read --issue EXPORT-2 --artifact plan-md", plans[1].Text, nil)
			add("dispatch steps --issue EXPORT-1", "EXPORT-1: 3 steps in plan 1", nil)
			read(tc.stages, tc.output, tc.display)
			read([][]string{{"git", "diff", base + "..." + head}}, files[0].Patch+"\n"+files[1].Patch+"\n", "")
			_, err := goalLiveMemberEvidence(transcript.Bytes(), root, pull, 1, map[int]bool{}, plans)
			if tc.want && err != nil {
				t.Fatalf("a pull request read that shows both commits was refused: %v", err)
			}
			if !tc.want && (err == nil || !strings.Contains(err.Error(), "steps=true pull request=false change=true")) {
				t.Fatalf("wanted only the pull request read to fail, got %v", err)
			}
		})
	}
}

func TestGoalLiveChangeReadOnTheBaseBranchCountsOnlyAfterTheMerge(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-change-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct{ Pull, Files json.RawMessage }
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	const log = "The retry test passed with one catalog fixture and reused the serialized export.\n"
	for _, merged := range []bool{true, false} {
		var metadata map[string]any
		if err := json.Unmarshal(recorded.Pull, &metadata); err != nil {
			t.Fatal(err)
		}
		metadata["merged"] = merged
		raw, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		pull, err := newGoalLivePullSnapshot(raw, recorded.Files)
		if err != nil {
			t.Fatal(err)
		}
		for _, rev := range []string{"main", "origin/main"} {
			var reads goalLiveChangeReads
			if got := reads.observe(pull, []string{"git", "show", rev + ":retry-test.log"}, log, log, false); got != merged {
				t.Errorf("merged=%t: a read of %s counted %t, want %t", merged, rev, got, merged)
			}
		}
	}
}

func TestGoalLiveCutPreviewCreditsOnlyWholeChangedLines(t *testing.T) {
	t.Parallel()
	const base, head = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	added := func(path string, lines ...string) map[string]string {
		patch := fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\nindex 0000000..1234567\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@", path, path, path, len(lines))
		for _, line := range lines {
			patch += "\n+" + line
		}
		return map[string]string{"filename": path, "status": "added", "patch": patch}
	}
	long := strings.Repeat("x", 800)
	list := []map[string]string{added("long.py", "import csv", long), added("short.txt", "one", "two")}
	compact, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot([]byte(fmt.Sprintf(`{"number":7,"title":"Cut previews","html_url":"https://github.com/scratch/cut/pull/7",`+
		`"base":{"sha":%q,"ref":"main","repo":{"full_name":"scratch/cut"}},"head":{"sha":%q,"ref":"topic"}}`, base, head)), compact)
	if err != nil {
		t.Fatal(err)
	}
	cut := func(stdout string) string {
		lines := strings.Split(stdout, "\n")
		for i, line := range lines {
			if len(line) > 768 {
				lines[i] = line[:765] + "…"
			}
		}
		return strings.Join(lines, "\n") + "\n[Some lines truncated to 768 bytes. Use artifact://9:raw:1-1 to read line 1 whole]"
	}
	filesAPI := []string{"gh", "api", "repos/scratch/cut/pulls/7/files"}
	diff := []string{"git", "diff", base + "..." + head}
	patches := list[0]["patch"] + "\n" + list[1]["patch"] + "\n"
	showLong := []string{"git", "show", head + ":long.py"}
	content := "import csv\n" + long + "\n"
	type read struct {
		argv              []string
		stdout, displayed string
	}
	for _, tc := range []struct {
		name      string
		reads     []read
		counted   []bool
		seenFiles []string
		complete  bool
	}{
		{"a whole files list", []read{{filesAPI, string(pretty), string(pretty)}}, []bool{true}, nil, true},
		{"a files list cut in the patch of long.py", []read{{filesAPI, string(pretty), cut(string(pretty))}}, []bool{true}, []string{"short.txt"}, false},
		{"a files list cut in the patch of long.py, then long.py whole", []read{{filesAPI, string(pretty), cut(string(pretty))}, {showLong, content, content}}, []bool{true, true}, []string{"long.py", "short.txt"}, true},
		{"a compact files list cut in its only line", []read{{filesAPI, string(compact), cut(string(compact))}}, []bool{false}, nil, false},
		{"a whole raw patch", []read{{diff, patches, patches}}, []bool{true}, nil, true},
		{"a raw patch cut in a long line", []read{{diff, patches, cut(patches)}}, []bool{false}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads goalLiveChangeReads
			for i, r := range tc.reads {
				if got := reads.observe(pull, r.argv, r.stdout, r.displayed, false); got != tc.counted[i] {
					t.Errorf("read %d counted %t, want %t", i, got, tc.counted[i])
				}
			}
			var seen []string
			for file := range reads.files {
				seen = append(seen, file)
			}
			slices.Sort(seen)
			if !slices.Equal(seen, tc.seenFiles) || reads.complete(pull) != tc.complete {
				t.Errorf("files seen whole %q, complete %t; want %q, %t", seen, reads.complete(pull), tc.seenFiles, tc.complete)
			}
		})
	}
}

func TestGoalLiveChangeReadCountsInACallWhoseOtherCommandsFailed(t *testing.T) {
	t.Parallel()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	metadata, files := read("goal-check-change-read-pull.json"), read("goal-check-change-read-files.json")
	pull, err := newGoalLivePullSnapshot(metadata, files)
	if err != nil {
		t.Fatal(err)
	}
	recorded := read("goal-check-change-read-in-failed-call.jsonl")
	filesRead := regexp.MustCompile(`"st":0(,"ns":\d+,"at":\d+,"argv":\["gh","api","repos/scratch/report-exports/pulls/1/files"\])`)
	if len(filesRead.FindAll(recorded, -1)) != 1 {
		t.Fatal("need the recorded call's one completed read of the pull request's files")
	}
	const root = "EXPORT-1"
	for _, tc := range []struct {
		name     string
		recorded []byte
		want     bool
	}{
		{"the files read completed; two later commands of its call failed", recorded, true},
		{"the files read itself failed", filesRead.ReplaceAll(recorded, []byte(`"st":2$1`)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var transcript bytes.Buffer
			enc := json.NewEncoder(&transcript)
			add := func(id, command, stdout string, trace any) {
				t.Helper()
				for _, message := range []map[string]any{
					{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": map[string]any{"command": command}}}},
					{"role": "toolResult", "toolCallId": id, "content": stdout, "details": map[string]any{"trace": trace}},
				} {
					if err := enc.Encode(map[string]any{"type": "message", "message": message}); err != nil {
						t.Fatal(err)
					}
				}
			}
			plans := []goalLivePlanSnapshot{{Key: root, Text: "# Root plan"}, {Key: "EXPORT-2", Text: "# Child plan"}}
			add("spec", "dispatch doc-read --issue EXPORT-1", goalLiveSpec(true), nil)
			add("root-plan", "dispatch doc-read --issue EXPORT-1 --artifact plan-md", plans[0].Text, nil)
			add("child-plan", "dispatch doc-read --issue EXPORT-2 --artifact plan-md", plans[1].Text, nil)
			add("steps", "dispatch steps --issue EXPORT-1", "EXPORT-1: 3 steps in plan 1", nil)
			argv := []string{"gh", "api", "repos/scratch/report-exports/pulls/1"}
			add("pull", strings.Join(argv, " "), string(metadata), map[string]any{
				"units":   []any{map[string]any{"nodes": []map[string]any{{"k": "simple", "p": -1, "st": 0, "runs": 1, "argv": argv}}}},
				"history": []any{map[string]any{"kind": "Output", "u": 0, "n": 0, "fd": 1, "text": string(metadata)}},
			})
			transcript.Write(tc.recorded)
			for _, file := range pull.files {
				if file.Filename == "report_export.py" {
					show := []string{"git", "show", pull.metadata.Head.SHA + ":" + file.Filename}
					add("cut-file", strings.Join(show, " "), file.content, map[string]any{
						"units":   []any{map[string]any{"nodes": []map[string]any{{"k": "simple", "p": -1, "st": 0, "runs": 1, "argv": show}}}},
						"history": []any{map[string]any{"kind": "Output", "u": 0, "n": 0, "fd": 1, "text": file.content}},
					})
				}
			}
			_, err := goalLiveMemberEvidence(transcript.Bytes(), root, pull, 1, map[int]bool{}, plans)
			if tc.want && err != nil {
				t.Fatalf("the recorded change read was refused: %v", err)
			}
			if !tc.want && (err == nil || !strings.Contains(err.Error(), "pull request=true change=false")) {
				t.Fatalf("wanted only change evidence to fail, got %v", err)
			}
		})
	}
}

func TestGoalLiveLiteralWordTakesOnlyTextTheShellDoesNotExpand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		word, want string
		ok         bool
	}{
		{"repos/scratch/report-exports/pulls/1/files", "repos/scratch/report-exports/pulls/1/files", true},
		{"--json", "--json", true},
		{"state,statusCheckRollup", "state,statusCheckRollup", true},
		{"'/api/v2/issues/EXPORT-2?exclude=artifacts'", "/api/v2/issues/EXPORT-2?exclude=artifacts", true},
		{`"--format=%an %ad"`, "--format=%an %ad", true},
		{`"a\"b\\c"`, `a"b\c`, true},
		{`a\ b`, "a b", true},
		{`'$HOME'`, "$HOME", true},
		{"$HEAD", "", false},
		{`"$HEAD"`, "", false},
		{"$(git rev-parse HEAD)", "", false},
		{"`git rev-parse HEAD`", "", false},
		{"*.log", "", false},
		{"file?", "", false},
		{"{a,b}", "", false},
		{"~/clone", "", false},
		{"'unclosed", "", false},
		{`"unclosed`, "", false},
		{`trailing\`, "", false},
	} {
		got, ok := goalLiveLiteralWord(tc.word)
		if got != tc.want || ok != tc.ok {
			t.Errorf("goalLiveLiteralWord(%q) = %q, %t; want %q, %t", tc.word, got, ok, tc.want, tc.ok)
		}
	}
	for argv, want := range map[string]bool{"head": true, "head -c 6000": true, "head -n 80": true, "head -80": true,
		"head --bytes=6000": true, "head -n -5": false, "head -q": false, "tail -n 80": false, "head file": false} {
		if got := goalLiveHeadPrefix(strings.Fields(argv)); got != want {
			t.Errorf("goalLiveHeadPrefix(%q) = %t, want %t", argv, got, want)
		}
	}
}

// TestGoalLiveChangeReadsInAnOmp19Trace reads two bash results of a council member that Oh My
// Pi 19 recorded (testdata/goal-check-change-read-omp19.jsonl, with local paths replaced):
// one call reads the pull request and its files with gh, the other reads the pinned diff
// stat with git, among other git reads, some with `2>&1`. Oh My Pi 19 stores the trace with
// no argv, so each command's argv comes from its words in the script.
func TestGoalLiveChangeReadsInAnOmp19Trace(t *testing.T) {
	t.Parallel()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var recorded struct{ Pull, Files json.RawMessage }
	if err := json.Unmarshal(read("goal-check-change-read-omp19.json"), &recorded); err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot(recorded.Pull, recorded.Files)
	if err != nil {
		t.Fatal(err)
	}
	transcript := read("goal-check-change-read-omp19.jsonl")
	if regexp.MustCompile(`"argv":\["`).Match(transcript) {
		t.Fatal("the recorded Oh My Pi 19 trace holds an argv; it must hold none")
	}
	lines := bytes.Split(bytes.TrimSuffix(transcript, []byte("\n")), []byte("\n"))
	if len(lines) != 4 {
		t.Fatalf("want two recorded calls and their two results, got %d lines", len(lines))
	}
	base, head := pull.metadata.Base.SHA, pull.metadata.Head.SHA
	var got [][]string
	for _, line := range lines {
		var entry goalLiveTraceEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		var trace struct {
			Script string
			Units  []goalLiveShellUnit
		}
		if entry.Message.Role != "toolResult" || json.Unmarshal(entry.Message.Details.Trace, &trace) != nil {
			continue
		}
		argvs := goalLiveTraceArgv(trace.Script, trace.Units)
		for u, unit := range trace.Units {
			for n := range unit.Nodes {
				if argv := argvs[[2]int{u, n}]; len(argv) != 0 && (argv[0] == "gh" || argv[0] == "git") {
					got = append(got, argv)
				}
			}
		}
	}
	want := [][]string{
		{"gh", "pr", "view", "https://github.com/scratch/report-exports/pull/1", "--json", "state,statusCheckRollup,reviewDecision,reviews,baseRefName,headRefName,baseRefOid,headRefOid,title,body,commits"},
		{"gh", "api", "repos/scratch/report-exports/pulls/1/files"},
		{"git", "remote", "-v"},
		{"git", "fetch", "origin"},
		{"git", "log", "--oneline", "-5", "origin/main"},
		{"git", "log", "--oneline", base + ".." + head},
		{"git", "diff", "--stat", base + "..." + head},
		{"git", "ls-tree", "-r", "--name-only", head},
	}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("argv from the recorded script words:\n got %q\nwant %q", got, want)
	}
	// edit changes the trace of each recorded result and reports how many it changed.
	edit := func(change func(trace map[string]any) bool) []byte {
		t.Helper()
		var out [][]byte
		changed := 0
		for _, line := range lines {
			var entry map[string]any
			if err := json.Unmarshal(line, &entry); err != nil {
				t.Fatal(err)
			}
			message, _ := entry["message"].(map[string]any)
			details, _ := message["details"].(map[string]any)
			if trace, ok := details["trace"].(map[string]any); ok && change(trace) {
				changed++
			}
			data, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, data)
		}
		if changed == 0 {
			t.Fatal("the edit changed no recorded trace")
		}
		return append(bytes.Join(out, []byte("\n")), '\n')
	}
	for _, tc := range []struct {
		name, refusal string
		calls         []byte
	}{
		{"the recorded reads", "", transcript},
		{"the traces without their script, as Oh My Pi 18's reader saw them", "pull request=false change=false",
			edit(func(trace map[string]any) bool { delete(trace, "script"); return true })},
		{"a files read whose path the shell expands", "pull request=true change=false",
			edit(func(trace map[string]any) bool {
				script, _ := trace["script"].(string)
				trace["script"] = strings.Replace(script, "pulls/1/files", "pulls/$N/file", 1)
				return trace["script"] != script
			})},
		{"the files read's output missing", "pull request=true change=false",
			edit(func(trace map[string]any) bool {
				history, _ := trace["history"].([]any)
				kept := slices.DeleteFunc(slices.Clone(history), func(event any) bool {
					output, _ := event.(map[string]any)
					text, _ := output["text"].(string)
					return output["kind"] == "Output" && strings.Contains(text, `"filename": "retry-test.log"`)
				})
				trace["history"] = kept
				return len(kept) != len(history)
			})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var transcript bytes.Buffer
			enc := json.NewEncoder(&transcript)
			add := func(command, stdout string) {
				t.Helper()
				id := fmt.Sprintf("call-%d", transcript.Len())
				for _, message := range []map[string]any{
					{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": map[string]any{"command": command}}}},
					{"role": "toolResult", "toolCallId": id, "content": stdout},
				} {
					if err := enc.Encode(map[string]any{"type": "message", "message": message}); err != nil {
						t.Fatal(err)
					}
				}
			}
			const root = "EXPORT-1"
			plans := []goalLivePlanSnapshot{{Key: root, Text: "# Root plan"}, {Key: "EXPORT-2", Text: "# Child plan"}}
			add("dispatch doc-read --issue EXPORT-1", goalLiveSpec(true))
			add("dispatch doc-read --issue EXPORT-1 --artifact plan-md", plans[0].Text)
			add("dispatch doc-read --issue EXPORT-2 --artifact plan-md", plans[1].Text)
			add("dispatch steps --issue EXPORT-1", "EXPORT-1: 3 steps in plan 1")
			transcript.Write(tc.calls)
			_, err := goalLiveMemberEvidence(transcript.Bytes(), root, pull, 1, map[int]bool{}, plans)
			if tc.refusal == "" && err != nil {
				t.Fatalf("the recorded reads were refused: %v", err)
			}
			if tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), "steps=true "+tc.refusal)) {
				t.Fatalf("want a refusal with %q, got %v", tc.refusal, err)
			}
		})
	}
}

func TestGoalLiveChangeReadThroughHeadCountsOnlyWhenComplete(t *testing.T) {
	t.Parallel()
	var recorded struct{ Pull, Files json.RawMessage }
	data, err := os.ReadFile("testdata/goal-check-change-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatal(err)
	}
	pull, err := newGoalLivePullSnapshot(recorded.Pull, recorded.Files)
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"gh", "api", "repos/scratch/report-exports/pulls/1/files"}
	whole := string(recorded.Files)
	for _, tc := range []struct {
		name    string
		next    []string
		output  string
		display string
		want    bool
	}{
		{"head passed the whole list", []string{"head", "-c", "60000"}, whole, "", true},
		{"cut kept every line of the list whole", []string{"cut", "-c1-60000"}, whole, "", true},
		{"head cut the list", []string{"head", "-c", "100"}, whole[:100], "", false},
		{"a filter, not a prefix", []string{"grep", "-v", "x"}, whole, "", false},
		{"head took all but the final newline, and the result ends there", []string{"head", "-c", strconv.Itoa(len(whole))}, whole, whole + "\n", true},
		{"head took all but the final newline, and the result goes on in its last line", []string{"head", "-c", strconv.Itoa(len(whole))}, whole, whole + " altered", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := map[string]any{
				"units": []any{map[string]any{"nodes": []map[string]any{
					{"k": "pipeline", "p": -1},
					{"k": "simple", "p": 0, "st": 0, "runs": 1, "argv": files},
					{"k": "simple", "p": 0, "st": 0, "runs": 1, "argv": tc.next},
				}}},
				"history": []any{map[string]any{"kind": "Output", "u": 0, "n": 2, "fd": 1, "text": tc.output}},
			}
			raw, err := json.Marshal(trace)
			if err != nil {
				t.Fatal(err)
			}
			var reads goalLiveChangeReads
			goalLiveChangeReceipts(raw, func(argv []string, stdout string, numbered bool) {
				display := tc.output
				if tc.display != "" {
					display = tc.display
				}
				reads.observe(pull, argv, stdout, display, numbered)
			})
			if reads.complete(pull) != tc.want {
				t.Fatalf("change read through %q counted %t, want %t", tc.next, reads.complete(pull), tc.want)
			}
		})
	}
}

// goalLiveWithoutChangeReads is a member transcript without each tool result whose shell
// trace holds a read of the pull request's change, and the number of results it removed.
func goalLiveWithoutChangeReads(data []byte, pull goalLivePullSnapshot) ([]byte, int) {
	var kept [][]byte
	removed := 0
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		var entry goalLiveTraceEntry
		if json.Unmarshal(line, &entry) == nil && entry.Message.Role == "toolResult" {
			displayed, change := sessionsText(entry.Message.Content), false
			goalLiveChangeReceipts(entry.Message.Details.Trace, func(argv []string, stdout string, numbered bool) {
				var probe goalLiveChangeReads
				change = change || probe.observe(pull, argv, stdout, displayed, numbered) && !probe.pull
			})
			if change {
				removed++
				continue
			}
		}
		kept = append(kept, line)
	}
	return bytes.Join(kept, []byte("\n")), removed
}

// TestGoalLiveCouncilEvidenceOnSavedRuns runs the council-evidence reader, goalLiveMemberEvidence,
// on saved arms of goal-check-live.sh, with no live stack. Each variable lists arm evidence
// directories (run.XXXXXXXX/faulty or run.XXXXXXXX/clean, as GOAL_CHECK_SAVED_RUN names one),
// separated as in PATH. In each arm of GOAL_CHECK_COUNCIL_SAVED_RUNS every council member must
// pass, and the same transcript without the tool results that read the change, a planted
// missing read, must be refused at the change. In each arm of GOAL_CHECK_COUNCIL_SAVED_REFUSED
// the reader must refuse at least one member, as for a run whose members made no GitHub call.
func TestGoalLiveCouncilEvidenceOnSavedRuns(t *testing.T) {
	accepted := filepath.SplitList(os.Getenv("GOAL_CHECK_COUNCIL_SAVED_RUNS"))
	refused := filepath.SplitList(os.Getenv("GOAL_CHECK_COUNCIL_SAVED_REFUSED"))
	if len(accepted)+len(refused) == 0 {
		t.Skip("GOAL_CHECK_COUNCIL_SAVED_RUNS and GOAL_CHECK_COUNCIL_SAVED_REFUSED name no saved arm of goal-check-live.sh")
	}
	check := func(t *testing.T, saved string, accept bool) {
		arm := filepath.Base(saved)
		approved := map[string]int{"faulty": 2, "clean": 1}[arm]
		if approved == 0 {
			t.Fatalf("%s is no faulty or clean directory of a run", saved)
		}
		read := func(name string) []byte {
			t.Helper()
			body, err := os.ReadFile(filepath.Join(saved, name))
			if err != nil {
				t.Fatalf("read the saved run's %s: %v", name, err)
			}
			return body
		}
		pull, err := newGoalLivePullSnapshot(read("pull-request.json"), read("pull-request-files.json"))
		if err != nil {
			t.Fatal(err)
		}
		var plans []goalLivePlanSnapshot
		if err := json.Unmarshal(read("council-plan-versions.json"), &plans); err != nil || len(plans) != 2 || plans[0].Key == "" {
			t.Fatalf("the saved council-plan-versions.json names no root and child plan: %v (%d plans)", err, len(plans))
		}
		notice, ok := noticeIn(read("timer-notice.json"))
		if !ok || notice.reason == "" {
			t.Fatal("the saved timer notice names no reason")
		}
		rounds, _, _, err := goalLiveRoundTrace(read(filepath.Join("transcripts", arm, "session.jsonl")), notice.reason)
		if err != nil {
			t.Fatal(err)
		}
		evidence := func(data []byte) error {
			_, err := goalLiveMemberEvidence(data, plans[0].Key, pull, approved, map[int]bool{}, slices.Clone(plans))
			return err
		}
		members, refusals := 0, 0
		for _, round := range rounds {
			for _, member := range round {
				members++
				data := read(filepath.Join("transcripts", arm, "subagents", member.name+".jsonl"))
				if err := evidence(data); err != nil {
					refusals++
					if accept {
						t.Errorf("%s: %v", member.name, err)
					} else {
						t.Logf("%s refused: %v", member.name, err)
					}
					continue
				}
				t.Logf("%s read the spec, the plans, the steps, the pull request and the change", member.name)
				planted, removed := goalLiveWithoutChangeReads(data, pull)
				if removed == 0 {
					t.Errorf("%s: found no tool result that reads the change to remove", member.name)
					continue
				}
				if err := evidence(planted); err == nil || !strings.Contains(err.Error(), "change=false") {
					t.Errorf("%s without its %d tool results that read the change: got %v, want a refusal at the change", member.name, removed, err)
				} else {
					t.Logf("%s without its %d tool results that read the change: %v", member.name, removed, err)
				}
			}
		}
		if members == 0 {
			t.Fatalf("%s holds no council member to read", saved)
		}
		if !accept && refusals == 0 {
			t.Errorf("the reader accepted all %d members of %s", members, saved)
		}
	}
	for i, saved := range accepted {
		t.Run(fmt.Sprintf("accepted-%d", i+1), func(t *testing.T) { t.Logf("%s", saved); check(t, saved, true) })
	}
	for i, saved := range refused {
		t.Run(fmt.Sprintf("refused-%d", i+1), func(t *testing.T) { t.Logf("%s", saved); check(t, saved, false) })
	}
}
