package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const executedInputsSummary = "Writes ci-executed.json: the checkout's files and Bazel tools that a build-service part's command runs outside Bazel."

const executedInputsDescription = executedInputsSummary + `
failed-targets reads the file as --executed: a change to one of these files reaches each failed
target of the part, since the command ran it outside Bazel's sandbox.
Each --entry is a file of the checkout that the command runs. From each one the command follows
the scripts it names by text: a path from the checkout's root under .github/, bazel/, scripts/,
tools/ or packages/, a script named beside the file (also as ./name, $dir/name or
$(...)/name), and a Python module imported beside the file. A path that continues another path,
such as /elsewhere/bazel/x.sh, is not the checkout's. Files lists each entry and each script it
reached; a link that leaves the checkout is listed and not read. Data lists the other files
under .github/ that a reached file names. Tools lists each label, with its repository, that a
reached file passes to bazel run; failed-targets then needs --tools, the query of their inputs.
Comment lines and message lines are not read. A named file that is missing is left out; a
missing entry is an error. The scan reads text, not a run, so it can list a script that a run
skips; failed-targets reads the Bazel files of the checkout's root (MODULE.bazel, .bazelrc and
the like) on its own.
Exit status: 0 the file is written, 1 a file could not be read or written, 2 invalid arguments.`

type executedInventory struct {
	Files []string
	Data  []string
	Tools []string
}

var (
	executedRepoPath      = regexp.MustCompile(`(?:\.github|bazel|scripts|tools|packages)/[\w./@-]*[\w-]`)
	executedSibling       = regexp.MustCompile(`[\w-]+(?:\.[\w-]+)*\.(?:sh|bash|py|js|mjs|ts)`)
	executedVariableEnd   = regexp.MustCompile(`(?:\$\{?\w+\}?|\}\}|\))/$`)
	executedMessageLine   = regexp.MustCompile(`^\s*(?:(?:\|\||&&|then|else|do)\s+)?(?:echo|printf|fail|die|error|warn|note|log)\b|::(?:error|warning|notice)`)
	executedInlineComment = regexp.MustCompile(`\s#\s.*$`)
	executedBazelRun      = regexp.MustCompile(`(?:^|[^\w/.-])(?:bazel|\$\{?BAZEL\}?)["']?(?:\s+[^\s;|&]+)*?\s+run\s+([^;|&\n]*)`)
	executedBazelLabel    = regexp.MustCompile(`(?:@@?[\w.~+-]*)?//(?:[\w./+~-]+(?::[\w.+~/-]+)?|:[\w.+~/-]+)`)
)

func runExecutedInputs(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("executed-inputs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: merge-bot-check executed-inputs [flags]\n\n%s\n\nFlags:\n", executedInputsDescription)
		flags.PrintDefaults()
	}
	var workspace, out string
	var entries []string
	flags.StringVar(&workspace, "workspace", os.Getenv("BUILD_WORKSPACE_DIRECTORY"), "the checkout's root")
	flags.Func("entry", "a file the command runs, relative to the checkout's root; repeat it for each such file", func(entry string) error {
		if !filepath.IsLocal(entry) || path.Clean(entry) != entry {
			return fmt.Errorf("%q is not a clean path inside the checkout", entry)
		}
		entries = append(entries, entry)
		return nil
	})
	flags.StringVar(&out, "out", "", "the ci-executed.json to write")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || workspace == "" || len(entries) == 0 || out == "" {
		_, _ = fmt.Fprintln(stderr, "executed-inputs requires --workspace, at least one --entry and --out, and takes no argument")
		return 2
	}
	inventory, err := executedByCommand(workspace, entries)
	if err == nil {
		var b []byte
		b, err = json.Marshal(inventory)
		if err == nil {
			err = os.WriteFile(out, append(b, '\n'), 0o600)
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "executed-inputs: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "ci-executed.json %s: %d files, %d data files, %d tools\n", out, len(inventory.Files), len(inventory.Data), len(inventory.Tools))
	return 0
}

func executedByCommand(workspace string, entries []string) (executedInventory, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return executedInventory{}, err
	}
	defer func() { _ = root.Close() }()
	for _, entry := range entries {
		info, err := root.Stat(entry)
		if err != nil {
			return executedInventory{}, fmt.Errorf("entry %s: %w", entry, err)
		}
		if !info.Mode().IsRegular() {
			return executedInventory{}, fmt.Errorf("entry %s is not a regular file", entry)
		}
	}
	files, data, tools := map[string]bool{}, map[string]bool{}, map[string]bool{}
	queue := slices.Clone(entries)
	for len(queue) > 0 {
		file := path.Clean(queue[len(queue)-1])
		queue = queue[:len(queue)-1]
		if files[file] || !filepath.IsLocal(file) {
			continue
		}
		info, err := root.Stat(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			if executedLinkOut(root, file) {
				files[file] = true
				continue
			}
			return executedInventory{}, fmt.Errorf("stat %s: %w", file, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		text, err := root.ReadFile(file)
		if err != nil {
			return executedInventory{}, fmt.Errorf("read %s: %w", file, err)
		}
		files[file] = true
		here, ext := path.Dir(file), path.Ext(file)
		lines := executedShellCode(string(text))
		if ext == ".py" {
			lines = executedPythonCode(string(text))
		}
		for _, line := range lines {
			for _, loc := range executedRepoPath.FindAllStringIndex(line, -1) {
				if !executedNameEnd(line, loc[1]) || !executedPathStart(line, loc[0]) {
					continue
				}
				candidate := path.Clean(line[loc[0]:loc[1]])
				if executedScript(candidate) {
					queue = append(queue, candidate)
				}
				if strings.HasPrefix(candidate, ".github/") && !strings.HasPrefix(candidate, ".github/workflows/") && !executedScript(candidate) && !executedTest(candidate) {
					info, err := root.Stat(candidate)
					if err == nil && info.Mode().IsRegular() || err != nil && !errors.Is(err, fs.ErrNotExist) && executedLinkOut(root, candidate) {
						data[candidate] = true
					} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
						return executedInventory{}, fmt.Errorf("stat %s: %w", candidate, err)
					}
				}
			}
			for _, loc := range executedSibling.FindAllStringIndex(line, -1) {
				if !executedNameEnd(line, loc[1]) || !executedPathStart(line, loc[0]) {
					continue
				}
				if candidate := path.Join(here, line[loc[0]:loc[1]]); executedScript(candidate) {
					queue = append(queue, candidate)
				}
			}
			if ext == ".py" && strings.HasPrefix(line, "import ") {
				module, _, _ := strings.Cut(strings.TrimPrefix(line, "import "), ".")
				queue = append(queue, path.Join(here, module+".py"))
			}
		}
		joined := strings.ReplaceAll(strings.Join(lines, "\n"), "\\\n", " ")
		for _, match := range executedBazelRun.FindAllStringSubmatch(joined, -1) {
			if label := executedBazelLabel.FindString(match[1]); label != "" {
				tools[label] = true
			}
		}
	}
	for file := range files {
		delete(data, file)
	}
	return executedInventory{Files: executedSorted(files), Data: executedSorted(data), Tools: executedSorted(tools)}, nil
}

func executedSorted(set map[string]bool) []string {
	return append([]string{}, slices.Sorted(maps.Keys(set))...)
}

func executedTest(file string) bool {
	name := path.Base(file)
	return strings.Contains(name, ".test.") || strings.HasSuffix(name, "_test.py") || strings.Contains("/"+file+"/", "/testdata/")
}

func executedScript(file string) bool {
	if executedTest(file) {
		return false
	}
	switch path.Ext(file) {
	case ".sh", ".bash", ".py", ".js", ".mjs", ".ts":
		return true
	}
	return false
}

func executedNameEnd(line string, end int) bool {
	if end == len(line) {
		return true
	}
	c := line[end]
	if c == '\'' {
		return !strings.HasPrefix(line[end:], "'s") || end+2 != len(line) && executedWord(line[end+2])
	}
	return strings.ContainsRune(" \t\r\n\"`)];|&}>", rune(c))
}

func executedWord(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func executedPathStart(line string, start int) bool {
	before := line[:start]
	if rest, ok := strings.CutSuffix(before, "./"); ok {
		return rest == "" || executedBoundary(rest[len(rest)-1])
	}
	return before == "" || executedBoundary(before[len(before)-1]) || executedVariableEnd.MatchString(before)
}

func executedBoundary(c byte) bool {
	return !executedWord(c) && !strings.ContainsRune("/.$-", rune(c))
}

func executedLinkOut(root *os.Root, name string) bool {
	info, err := root.Lstat(name)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func executedShellCode(text string) []string {
	lines := []string{}
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && !executedMessageLine.MatchString(line) {
			lines = append(lines, executedInlineComment.ReplaceAllString(line, ""))
		}
	}
	return lines
}

func executedPythonCode(text string) []string {
	lines := []string{}
	tokens := []string{}
	depth := 0
	flush := func() {
		lines = append(lines, executedPythonImports(tokens)...)
		tokens = tokens[:0]
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			continue
		case c == '\\' && i+1 < len(text) && text[i+1] == '\n':
			i += 2
			continue
		case c == '\\' && i+2 < len(text) && text[i+1] == '\r' && text[i+2] == '\n':
			i += 3
			continue
		case c == '\n' || c == ';':
			if depth == 0 {
				flush()
			}
			i++
			continue
		case c == '\'' || c == '"':
			prefixStart := i
			for prefixStart > 0 && executedWord(text[prefixStart-1]) {
				prefixStart--
			}
			prefix := strings.ToLower(text[prefixStart:i])
			triple := i+2 < len(text) && text[i+1] == c && text[i+2] == c
			width := 1
			if triple {
				width = 3
			}
			start := i + width
			i = start
			for i < len(text) {
				if text[i] == '\\' && i+1 < len(text) {
					i += 2
					continue
				}
				if text[i] == c && (!triple || i+2 < len(text) && text[i+1] == c && text[i+2] == c) {
					break
				}
				i++
			}
			value := text[start:i]
			if !strings.Contains(prefix, "b") && !strings.ContainsFunc(value, unicode.IsSpace) {
				if !strings.Contains(prefix, "r") {
					if decoded, err := strconv.Unquote("\"" + strings.ReplaceAll(value, "\"", "\\\"") + "\""); err == nil {
						value = decoded
					}
				}
				if !strings.ContainsFunc(value, unicode.IsSpace) {
					lines = append(lines, value)
				}
			}
			if i < len(text) {
				i += width
			}
			tokens = append(tokens, "<string>")
			continue
		case executedWord(c) && !(c >= '0' && c <= '9'):
			start := i
			for i < len(text) && executedWord(text[i]) {
				i++
			}
			tokens = append(tokens, text[start:i])
			continue
		case c == '(' || c == '[' || c == '{':
			depth++
		case (c == ')' || c == ']' || c == '}') && depth > 0:
			depth--
		}
		if !unicode.IsSpace(rune(c)) {
			tokens = append(tokens, string(c))
		}
		i++
	}
	flush()
	return lines
}

func executedPythonImports(tokens []string) []string {
	imports := []string{}
	for start := range tokens {
		if tokens[start] != "import" && tokens[start] != "from" {
			continue
		}
		if start > 0 && tokens[start-1] != ":" {
			continue
		}
		if tokens[start] == "import" {
			return append(imports, executedImportedNames(tokens[start+1:])...)
		}
		i := start + 1
		relative := false
		for i < len(tokens) && tokens[i] == "." {
			relative = true
			i++
		}
		bareRelative := relative && i < len(tokens) && tokens[i] == "import"
		if i < len(tokens) && tokens[i] != "import" {
			imports = append(imports, "import "+tokens[i])
			for i < len(tokens) && tokens[i] != "import" {
				i++
			}
		} else if !relative {
			return imports
		}
		if i >= len(tokens) {
			return imports
		}
		if bareRelative {
			imports = append(imports, executedImportedNames(tokens[i+1:])...)
		}
		return imports
	}
	return imports
}

func executedImportedNames(tokens []string) []string {
	imports := []string{}
	wantName := true
	for _, token := range tokens {
		switch {
		case token == "(" || token == ")":
		case token == ",":
			wantName = true
		case wantName && token != "" && executedWord(token[0]) && !(token[0] >= '0' && token[0] <= '9'):
			imports = append(imports, "import "+token)
			wantName = false
		}
	}
	return imports
}
