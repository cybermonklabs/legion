package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const failedTargetLogLimit = 8 << 20

func readWholeTreeLabels(name string) map[string]bool {
	if name == "" {
		return nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	labels := make(map[string]bool)
	for line := range strings.Lines(string(data)) {
		if label := ruleLabel(strings.TrimSpace(line)); label != "" {
			labels[label] = true
		}
	}
	return labels
}

// Map labels to the stem of their log files. Two files claiming the same label are ambiguous.
func indexFailedTargetOutputs(dir string) map[string]string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	byLabel := make(map[string]string)
	for _, entry := range entries {
		stem, ok := strings.CutSuffix(entry.Name(), ".label")
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		label := ruleLabel(strings.TrimSpace(string(data)))
		if label == "" || strings.ContainsAny(label, "\r\n") {
			continue
		}
		if _, found := byLabel[label]; found {
			byLabel[label] = ""
		} else {
			byLabel[label] = filepath.Join(dir, stem)
		}
	}
	return byLabel
}

// Do not let a path prefix cross a delimiter into the next absolute path in
// a PATH list, error message or source line.
const runnerPathChar = `[^/:=,;|&(){}\[\]<>[:space:]"']`

var (
	// Preserve the path within the checkout or execution root, not the local disk layout.
	executionRoot = regexp.MustCompile(`/(?:` + runnerPathChar + `+/)*execroot/(?:_main|legion)/`)
	runnerRoot    = regexp.MustCompile(`/home/runner` + runnerPathChar + `*/work/(?:_temp/|` + runnerPathChar + `+/` + runnerPathChar + `+/)`)
)

func readFailureRecords(stem, workspace, label, class string) (records, paths []string) {
	if stem == "" {
		return nil, nil
	}
	if _, err := os.Lstat(stem + ".cut"); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if info, err := os.Lstat(stem + ".log"); err != nil || !info.Mode().IsRegular() || info.Size() > failedTargetLogLimit {
		return nil, nil
	}
	f, err := os.Open(stem + ".log")
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, failedTargetLogLimit+1))
	if err != nil || len(data) > failedTargetLogLimit || !utf8.Valid(data) {
		return nil, nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = executionRoot.ReplaceAllLiteralString(text, "<execroot>/")
	if filepath.IsAbs(workspace) && workspace != "/" {
		text = strings.ReplaceAll(text, filepath.Clean(workspace)+"/", "<workspace>/")
	}
	text = runnerRoot.ReplaceAllLiteralString(text, "<runner>/")
	// Remove the final line terminator before splitting, not after removing a
	// console footer whose preceding newline already marks the log boundary.
	lines := unframeBazelLog(label, strings.Split(strings.TrimSuffix(text, "\n"), "\n"))
	switch {
	case label == "//:gazelle_test":
		records, paths = gazelleFailureRecords(lines)
	case label == "//.github/scripts:check_biome_tree":
		records, paths = biomeFailureRecords(lines)
	default:
		marked := hasGoTestFrame(lines)
		if class == "go_test" || marked {
			records = goFailureRecords(lines, marked)
		} else if body := strings.Join(lines, "\n"); strings.TrimSpace(body) != "" {
			records = []string{body}
		}
	}
	slices.Sort(paths)
	return records, slices.Compact(paths)
}

var omittedBazelConsoleLog = regexp.MustCompile(`^Test log too large \([0-9]+ > [0-9]+\), skipping\.\.\.$`)

// A test.log has Bazel's pager preamble; the same log shown in a job has the Test output frame.
func unframeBazelLog(label string, lines []string) []string {
	const pager = `exec ${PAGER:-/usr/bin/less} "$0" || exit 1`
	const rule = "-----------------------------------------------------------------------------"
	const console = "==================== Test output for "
	const end = "================================================================================"
	for len(lines) > 0 {
		switch {
		case lines[0] == pager:
			if len(lines) < 3 || lines[2] != rule {
				return nil
			}
			target, ok := strings.CutPrefix(lines[1], "Executing tests from ")
			if !ok || ruleLabel(target) != label {
				return nil
			}
			lines = lines[3:]
		case strings.HasPrefix(lines[0], console):
			if lines[0] != console+label+":" {
				return nil
			}
			lines = lines[1:]
			for len(lines) > 0 && lines[len(lines)-1] == "" {
				lines = lines[:len(lines)-1]
			}
			if len(lines) == 0 || lines[len(lines)-1] != end {
				return nil
			}
			lines = lines[:len(lines)-1]
			// This is Bazel's message in place of the log, not test output.
			if len(lines) == 1 && omittedBazelConsoleLog.MatchString(lines[0]) {
				return nil
			}
		default:
			return lines
		}
	}
	return nil
}

func namedFailurePath(name string) bool {
	return name != "" && name != "." && name != ".." && !path.IsAbs(name) && path.Clean(name) == name &&
		!strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\x00\r\n\t\\") &&
		!strings.Contains(name, "<workspace>/") && !strings.Contains(name, "<execroot>/") && !strings.Contains(name, "<runner>/")
}

var gazelleHunkHeader = regexp.MustCompile(`^@@ -[0-9]+(?:,([0-9]+))? \+[0-9]+(?:,([0-9]+))? @@(?: .*)?$`)

// Gazelle emits unified diff parts. Validate both line counts so a partial hunk or a stray line
// cannot stand for an existing failure. Keep the file and coordinates in every record.
func gazelleFailureRecords(lines []string) (records, paths []string) {
	file, fileHadHunk := "", false
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case line == "":
			i++
		case strings.HasPrefix(line, "--- "):
			if (file != "" && !fileHadHunk) || i+1 == len(lines) {
				return nil, nil
			}
			old, _, _ := strings.Cut(line[4:], "\t")
			newHeader, ok := strings.CutPrefix(lines[i+1], "+++ ")
			newName, _, _ := strings.Cut(newHeader, "\t")
			if !ok || (old != newName && old != "/dev/null") || !namedFailurePath(newName) {
				return nil, nil
			}
			file, fileHadHunk = newName, false
			i += 2
		case file != "" && strings.HasPrefix(line, "@@ "):
			end, ok := gazelleHunkEnd(lines, i)
			if !ok {
				return nil, nil
			}
			records = append(records, file+"\n"+strings.Join(lines[i:end], "\n"))
			if !fileHadHunk {
				paths = append(paths, file)
				fileHadHunk = true
			}
			i = end
		default:
			return nil, nil
		}
	}
	if !fileHadHunk {
		return nil, nil
	}
	return records, paths
}

func gazelleHunkEnd(lines []string, start int) (int, bool) {
	groups := gazelleHunkHeader.FindStringSubmatch(lines[start])
	if groups == nil {
		return 0, false
	}
	counts := [2]int{1, 1}
	for i, group := range groups[1:] {
		if group != "" {
			count, err := strconv.Atoi(group)
			if err != nil {
				return 0, false
			}
			counts[i] = count
		}
	}
	i := start + 1
	for counts[0] != 0 || counts[1] != 0 {
		if i >= len(lines) || lines[i] == "" {
			return 0, false
		}
		switch lines[i][0] {
		case ' ':
			counts[0]--
			counts[1]--
		case '-':
			counts[0]--
		case '+':
			counts[1]--
		default:
			return 0, false
		}
		if counts[0] < 0 || counts[1] < 0 {
			return 0, false
		}
		i++
		if i < len(lines) && lines[i] == `\ No newline at end of file` {
			i++
		}
	}
	return i, i > start+1
}

var (
	biomeHeading  = regexp.MustCompile(`^(.+?)[[:blank:]]+━+[[:blank:]]*$`)
	biomeLocation = regexp.MustCompile(`^(.+?):[0-9]+:[0-9]+[[:blank:]]+[^[:blank:]]+(?:[[:blank:]]+FIXABLE)?$`)
	biomeFile     = regexp.MustCompile(`^(.+?)[[:blank:]]+(?:format|check|parse|lint/[^[:blank:]]+|assist/[^[:blank:]]+)(?:[[:blank:]]+FIXABLE)?$`)
	biomeChecked  = regexp.MustCompile(`^Checked [0-9]+ files? in [0-9.]+(?:ns|µs|ms|s|m)\.(?: No fixes applied\.| Fixed [0-9]+ files?\.)?$`)
	biomeFound    = regexp.MustCompile(`^Found ([0-9]+) (errors?|warnings?|infos?)\.$`)
	biomeMessage  = regexp.MustCompile(`^  [i!×] \S`)
	biomeGutter   = regexp.MustCompile(`^ {2,}(?:> +)?(?:(?:[0-9]+ +){0,2}|·+ +)│(?:[[:blank:]].*)?$`)
)

func biomeFailureRecords(lines []string) (records, paths []string) {
	const footerMessage = "  × Some errors were emitted while running checks."
	start, total := -1, 0
	var header string
	var message, checked, footer, footerDone bool
	seenKinds := make(map[string]bool)
	finish := func(end int) bool {
		if start < 0 {
			return true
		}
		if !message {
			return false
		}
		for end > start+1 && strings.TrimSpace(lines[end-1]) == "" {
			end--
		}
		records = append(records, header+"\n"+strings.Join(lines[start+1:end], "\n"))
		start, message = -1, false
		return true
	}
	for i, line := range lines {
		switch {
		case strings.TrimSpace(line) == "":
		case strings.HasPrefix(line, "  "):
			switch {
			case footer && !footerDone && line == footerMessage:
				footerDone = true
			case start >= 0 && biomeMessage.MatchString(line):
				message = true
			case start >= 0 && message && biomeGutter.MatchString(line):
			default:
				return nil, nil
			}
		case !finish(i):
			return nil, nil
		case biomeChecked.MatchString(line):
			if checked {
				return nil, nil
			}
			checked = true
		case strings.HasPrefix(line, "Found "):
			fields := biomeFound.FindStringSubmatch(line)
			if fields == nil {
				return nil, nil
			}
			kind := strings.TrimSuffix(fields[2], "s")
			count, err := strconv.Atoi(fields[1])
			if err != nil || count > len(lines)-total || seenKinds[kind] {
				return nil, nil
			}
			seenKinds[kind] = true
			total += count
		default:
			match := biomeHeading.FindStringSubmatch(line)
			if match == nil || footer {
				return nil, nil
			}
			header = match[1]
			if header == "check" {
				footer = true
				continue
			}
			loc := biomeLocation.FindStringSubmatch(header)
			if loc == nil {
				loc = biomeFile.FindStringSubmatch(header)
			}
			if loc == nil || !namedFailurePath(loc[1]) {
				return nil, nil
			}
			paths = append(paths, loc[1])
			start = i
		}
	}
	if !finish(len(lines)) || !checked || (footer && !footerDone) || total != len(records) {
		return nil, nil
	}
	return records, paths
}

var (
	goProgress       = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME)[[:blank:]]+(\S*)[[:blank:]]*$`)
	goResult         = regexp.MustCompile(`^[[:blank:]]*--- (PASS|FAIL|SKIP): (\S+) \([0-9.]+s\)$`)
	goPackageSummary = regexp.MustCompile(`^FAIL\t[-._/[:alnum:]]+\t[0-9]+(?:\.[0-9]+)?s$`)
)

// Legion wraps some Go tests in a shell or service rule. The Go runtime's
// test2json frame identifies their output even when the rule class is not go_test.
func hasGoTestFrame(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			return strings.HasPrefix(line, "\x16=== ")
		}
	}
	return false
}

func goFailureRecords(lines []string, marked bool) (records []string) {
	logs := make(map[string][]string)
	active, failed, inError, summary := "", false, false, false
	for _, line := range lines {
		frame := !marked
		if marked {
			// -test.v=test2json marks harness events with ^V. Go 1.27 also surrounds
			// T.Error output with ^O and ^N, which can span multiple lines.
			line, frame = strings.CutPrefix(line, "\x16")
			if frame && inError {
				return nil
			}
			if strings.HasPrefix(line, "\x0f") {
				if frame || inError {
					return nil
				}
				line, inError = line[1:], true
			}
			if strings.HasSuffix(line, "\x0e") {
				if !inError {
					return nil
				}
				line, inError = line[:len(line)-1], false
			}
			if strings.ContainsAny(line, "\x16\x0f\x0e\x1b") {
				return nil
			}
		}
		switch {
		case strings.TrimSpace(line) == "":
		case frame && !failed && line == "FAIL":
			failed = true
		case failed && !summary && goPackageSummary.MatchString(line):
			// The go test driver can append its package summary after the test binary's FAIL.
			summary = true
		case frame && strings.HasPrefix(line, "=== ") && !failed:
			m := goProgress.FindStringSubmatch(line)
			if m == nil {
				return nil
			}
			name := m[2]
			switch m[1] {
			case "RUN":
				if name == "" {
					return nil
				}
				logs[name] = nil
				active = name
			case "NAME", "CONT":
				active = name
			case "PAUSE":
				active = ""
			}
		case !failed:
			if m := goResult.FindStringSubmatch(line); frame && m != nil {
				name := m[2]
				body, seen := logs[name]
				if !seen {
					return nil
				}
				if m[1] == "FAIL" {
					records = append(records, strings.Join(append([]string{name}, body...), "\n"))
				}
				delete(logs, name)
				if active == name {
					active = ""
				}
			} else if body, seen := logs[active]; seen && strings.HasPrefix(line, "    ") {
				logs[active] = append(body, line)
			} else {
				return nil
			}
		default:
			return nil
		}
	}
	if !failed || inError || len(logs) != 0 {
		return nil
	}
	return records
}
