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

func indexFailedTargetOutputs(dir string) map[string][]string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	byLabel := make(map[string][]string)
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
		byLabel[label] = append(byLabel[label], filepath.Join(dir, stem))
	}
	return byLabel
}

func readTargetFailureRecords(stems []string, workspace, label string, rule failedRule) (records, paths []string) {
	remaining := int64(failedTargetLogLimit)
	for _, stem := range stems {
		info, err := os.Lstat(stem + ".log")
		if err != nil || !info.Mode().IsRegular() || info.Size() > remaining {
			return nil, nil
		}
		remaining -= info.Size()
		fromLog, named := readFailureRecords(stem, workspace, label, rule)
		if len(fromLog) == 0 {
			return nil, nil
		}
		records = append(records, fromLog...)
		paths = append(paths, named...)
	}
	slices.Sort(paths)
	return records, slices.Compact(paths)
}

const runnerPathChar = `[^/:=,;|&(){}\[\]<>[:space:]"']`

// bazelWorkspaceName is one path segment of the characters Bazel allows in a repository name
// (A-Z, a-z, 0-9, '-', '_', '.' and '+'), which is what names the execution root's own
// directory: `_main` under Bzlmod, and the WORKSPACE name otherwise.
const bazelWorkspaceName = `[A-Za-z0-9_.+-]+`

// runnerWork is what an Actions runner's work directory holds: the job's checkout, under
// <owner>/<repository>, or its temporary files.
const runnerWork = `(?:_temp/|` + runnerPathChar + `+/` + runnerPathChar + `+/)`

var (
	executionRoot = regexp.MustCompile(`/(?:` + runnerPathChar + `+/)*execroot/` + bazelWorkspaceName + `/`)
	// A GitHub-hosted runner's work directory is /home/runner/work; a self-hosted runner's is
	// _work under the directory its service runs from, wherever the operator installed it.
	runnerRoot = regexp.MustCompile(`(?:/home/runner` + runnerPathChar + `*/work/|/(?:` + runnerPathChar + `+/)*_work/)` + runnerWork)
)

func readFailureRecords(stem, workspace, label string, rule failedRule) (records, paths []string) {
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
	lines := unframeBazelLog(label, strings.Split(strings.TrimSuffix(text, "\n"), "\n"))
	marked := hasGoTestFrame(lines)
	switch {
	case label == "//:gazelle_test":
		records, paths = gazelleFailureRecords(lines)
	case slices.Contains(rule.tags, biomeOutputTag):
		records, paths = biomeFailureRecords(lines)
	case rule.class == "go_test" || marked:
		records = goFailureRecords(lines, marked)
	default:
		if body := strings.Join(lines, "\n"); strings.TrimSpace(body) != "" {
			records = []string{body}
		}
	}
	slices.Sort(paths)
	return records, slices.Compact(paths)
}

var omittedBazelConsoleLog = regexp.MustCompile(`^Test log too large \([0-9]+ > [0-9]+\), skipping\.\.\.$`)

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

const biomeOutputTag = "biome-output"

var (
	biomeDiagnostic = regexp.MustCompile(`^(.+?) [[:alpha:]][-_/[:alnum:]]*(?:  [A-Z]+)*$`)
	biomeBody       = regexp.MustCompile(`^(?:|  |  [i×!] .*|  - .*|  [0-9]+ more lines? truncated| +(?:> +)?[0-9]+(?: +[0-9]+)? +│(?: .*)?| +│(?: .*)?| +·+ │(?: .*)?| +\.\.\.)$`)
	biomeMessage    = regexp.MustCompile(`^  [i×!] \S`)
	biomeWrapped    = regexp.MustCompile(`^ {4,}\S`)
	biomeClosing    = regexp.MustCompile(`^(?:|  |  × Some (?:errors|warnings|infos) were emitted while running checks\.)$`)
	biomeLocation   = regexp.MustCompile(`:[0-9]+:[0-9]+$`)
	biomeChecked    = regexp.MustCompile(`^Checked [0-9]+ files? in [0-9]+(?:\.[0-9]+)?(?:ns|µs|ms|s|m)\. (?:No fixes applied|Fixed [0-9]+ files?)\.$`)
	biomeFound      = regexp.MustCompile(`^Found ([0-9]+) (?:errors?|warnings?|infos?)\.$`)
)

func biomeHeader(line string) (string, bool) {
	head := strings.TrimRight(line, "━")
	if head == line || strings.HasPrefix(head, " ") {
		return "", false
	}
	return strings.TrimRight(head, " "), true
}

func biomeFailureRecords(lines []string) (records, paths []string) {
	var record []string
	bare := false
	end := func() {
		for len(record) > 1 && strings.TrimSpace(record[len(record)-1]) == "" {
			record = record[:len(record)-1]
		}
		if record != nil {
			bare = bare || !slices.ContainsFunc(record[1:], biomeMessage.MatchString)
			records = append(records, strings.Join(record, "\n"))
		}
		record = nil
	}
	checked, closing, terminal, found, message := false, false, false, 0, false
	for _, line := range lines {
		if biomeChecked.MatchString(line) {
			checked = true
			continue
		}
		if groups := biomeFound.FindStringSubmatch(line); groups != nil {
			n, err := strconv.Atoi(groups[1])
			if err != nil {
				return nil, nil
			}
			found += n
			continue
		}
		if closing {
			if !biomeClosing.MatchString(line) {
				return nil, nil
			}
			terminal = terminal || strings.HasPrefix(line, "  × ")
			continue
		}
		if head, ok := biomeHeader(line); ok && head == "check" {
			end()
			closing = true
		} else if ok {
			groups := biomeDiagnostic.FindStringSubmatch(head)
			if groups == nil {
				return nil, nil
			}
			file := biomeLocation.ReplaceAllLiteralString(groups[1], "")
			if !namedFailurePath(file) {
				return nil, nil
			}
			end()
			record, message = []string{head}, false
			paths = append(paths, file)
		} else if record != nil && biomeBody.MatchString(line) {
			record, message = append(record, line), biomeMessage.MatchString(line)
		} else if record != nil && message && biomeWrapped.MatchString(line) {
			record = append(record, line)
		} else if line != "" {
			return nil, nil
		}
	}
	end()
	if bare || !checked || !terminal || len(records) == 0 || found != len(records) {
		return nil, nil
	}
	return records, paths
}

var (
	goProgress       = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME)[[:blank:]]+(\S*)[[:blank:]]*$`)
	goResult         = regexp.MustCompile(`^[[:blank:]]*--- (PASS|FAIL|SKIP): (\S+) \([0-9.]+s\)$`)
	goPackageSummary = regexp.MustCompile(`^FAIL\t[-._/[:alnum:]]+\t[0-9]+(?:\.[0-9]+)?s$`)
)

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
