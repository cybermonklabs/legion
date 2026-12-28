//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	shown := func(allowArtifactPreview bool) bool {
		return goalLiveChangeOutputDisplayed(displayed, stdout, allowArtifactPreview)
	}
	switch filepath.Base(argv[0]) {
	case "gh":
		path := fmt.Sprintf("repos/%s/pulls/%d", pull.Base.Repo.FullName, pull.Number)
		if len(argv) >= 3 && argv[1] == "api" && strings.TrimPrefix(argv[2], "/") == path+"/files" {
			read := snapshot.matchFiles(stdout) && shown(true)
			reads.patch = reads.patch || read
			return read
		}
		if len(argv) >= 3 && (argv[1] == "api" && strings.TrimPrefix(argv[2], "/") == path || argv[1] == "pr" && argv[2] == "view") {
			var got goalLivePullMetadata
			read := json.Unmarshal([]byte(stdout), &got) == nil && got == pull && shown(false)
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
			var revs []string
			var stat bool
			for i, arg := range args[1:] {
				switch arg {
				case "--stat":
					stat = true
				case "--no-ext-diff", "--no-color", "--patch", "-p":
				case "--":
					if i+2 != len(args) {
						return false
					}
				default:
					revs = append(revs, arg)
				}
			}
			if !goalLivePinnedRange(revs, pull.Base.SHA, pull.Head.SHA) {
				return false
			}
			if stat {
				read := snapshot.matchStat(stdout) && shown(false)
				reads.stat = reads.stat || read
				return read
			}
			read := snapshot.matchRawPatch(stdout) && shown(true)
			reads.patch = reads.patch || read
			return read
		case "show":
			if len(args) != 2 {
				return false
			}
			rev, file, ok := strings.Cut(args[1], ":")
			if !ok || !goalLiveCommitPrefix(rev, pull.Head.SHA) &&
				!(pull.Merged && goalLiveCommitPrefix(rev, pull.MergeSHA)) {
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
					if reads.files == nil {
						reads.files = make(map[string]bool, len(snapshot.files))
					}
					reads.files[file] = true
					return true
				}
			}
		}
	}
	return false
}

func goalLiveCommitPrefix(arg, full string) bool {
	return len(arg) >= 7 && strings.HasPrefix(full, arg)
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
	if json.Unmarshal([]byte(output), &files) != nil {
		var wrapper struct{ Files []goalLivePullFile }
		if json.Unmarshal([]byte(output), &wrapper) != nil {
			return false
		}
		files = wrapper.Files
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

func goalLiveChangeReceipts(raw json.RawMessage, yield func([]string, string, bool)) {
	type node struct {
		Kind   string `json:"k"`
		Parent int    `json:"p"`
		Runs   int
		Status *int `json:"st"`
		Argv   []string
	}
	var trace struct {
		Units   []struct{ Nodes []node }
		History []struct {
			Kind     string
			U, N, Fd int
			Text     string
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, &trace) != nil {
		return
	}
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
	completed := func(n node) bool { return n.Kind == "simple" && n.Runs == 1 && n.Status != nil && *n.Status == 0 }
	for u, unit := range trace.Units {
		for n, command := range unit.Nodes {
			if !completed(command) || len(command.Argv) == 0 {
				continue
			}
			binary := filepath.Base(command.Argv[0])
			if binary != "git" && binary != "gh" {
				continue
			}
			output := stdout[[2]int{u, n}]
			numbered := false
			if output == nil && binary == "git" && command.Parent >= 0 &&
				command.Parent < len(unit.Nodes) && unit.Nodes[command.Parent].Kind == "pipeline" {
				var stages []int
				for i, stage := range unit.Nodes {
					if stage.Kind == "simple" && stage.Parent == command.Parent {
						stages = append(stages, i)
					}
				}
				if len(stages) == 2 && stages[0] == n {
					cat := unit.Nodes[stages[1]]
					if completed(cat) && len(cat.Argv) == 2 && filepath.Base(cat.Argv[0]) == "cat" && cat.Argv[1] == "-n" {
						output = stdout[[2]int{u, stages[1]}]
						numbered = true
					}
				}
			}
			if output != nil && output.Len() != 0 {
				yield(command.Argv, output.String(), numbered)
			}
		}
	}
}

func goalLiveChangeOutputDisplayed(displayed, stdout string, allowArtifactPreview bool) bool {
	if strings.Contains(displayed, strings.TrimSuffix(stdout, "\n")) {
		return true
	}
	const footer = "\n[Some lines truncated to 768 bytes. Use artifact://"
	if !allowArtifactPreview || !strings.Contains(displayed, footer) {
		return false
	}
	const limit, ellipsis = 768, "…"
	var preview strings.Builder
	for line := range strings.SplitAfterSeq(stdout, "\n") {
		line, newline := strings.CutSuffix(line, "\n")
		if len(line) > limit {
			end := limit - len(ellipsis)
			for !utf8.RuneStart(line[end]) {
				end--
			}
			preview.WriteString(line[:end])
			preview.WriteString(ellipsis)
		} else {
			preview.WriteString(line)
		}
		if newline {
			preview.WriteByte('\n')
		}
	}
	return strings.Contains(displayed, strings.TrimSuffix(preview.String(), "\n"))
}

func TestGoalLiveChangeOutputRequiresMatchingArtifactPreview(t *testing.T) {
	t.Parallel()
	const footer = "\n[Some lines truncated to 768 bytes. Use artifact://33:raw:7-7 to read line 7 whole]"
	prefix := strings.Repeat("x", 765)
	stdout := "first\n" + prefix + " complete line\nlast\n"
	preview := "first\n" + prefix + "…\nlast"
	for _, tc := range []struct {
		name, displayed string
		allow, want     bool
	}{
		{"full display", stdout, false, true},
		{"exact preview with artifact", preview + footer, true, true},
		{"file content only in an artifact", preview + footer, false, false},
		{"preview without artifact", preview, true, false},
		{"preview omitting another line", strings.TrimSuffix(preview, "\nlast") + footer, true, false},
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
	var files []struct{ Patch string }
	if err := json.Unmarshal(recorded.Files, &files); err != nil || len(files) != 2 {
		t.Fatalf("need both archived patches, got %d (%v)", len(files), err)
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
		{"raw pinned patch", "", []receipt{{git("diff", base+"..."+head), files[0].Patch + "\n" + files[1].Patch + "\n", false}}, true},
		{"exact raw patch from the wrong range", "", []receipt{{git("diff", base+"..."+merge), files[0].Patch + "\n" + files[1].Patch + "\n", false}}, false},
		{"raw partial patch", "", []receipt{{git("diff", base+"..."+head), files[1].Patch + "\n", false}}, false},
		{"GitHub files list", "", []receipt{{filesAPI, string(recorded.Files), false}}, true},
		{"wrapped GitHub files list", "", []receipt{{filesAPI, `{"files":` + string(recorded.Files) + `}`, false}}, true},
		{"GitHub patch for the wrong path", "", []receipt{{filesAPI, strings.Replace(string(recorded.Files), `"filename": "retry-test.log"`, `"filename": "unrelated.log"`, 1), false}}, false},
		{"GitHub truncated patch", "", []receipt{{filesAPI, strings.Replace(string(recorded.Files), `+The retry test passed`, `+[truncated]`, 1), false}}, false},
		{"GitHub artifact preview with full trace", filesPreview, []receipt{{filesAPI, string(recorded.Files), false}}, true},
		{"GitHub artifact preview without full trace", filesPreview, []receipt{{filesAPI, filesPreview, false}}, false},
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
				addRead(read, tc.display)
			}
			_, err := goalLiveMemberEvidence(transcript.Bytes(), root, pull, 1, map[int]bool{}, plans)
			if tc.want && err != nil {
				t.Fatalf("complete change refused: %v", err)
			}
			if !tc.want && (err == nil || !strings.Contains(err.Error(), "spec=true root plan=true child plan=true steps=true pull request=true change=false")) {
				t.Fatalf("wanted only change evidence to fail, got %v", err)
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
