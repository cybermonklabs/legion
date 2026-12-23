package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
	"gopkg.in/yaml.v3"
)

const workflowSteps = "jobs:\n  spec:\n    steps:\n"

var (
	bashNames    = []string{"spec-check", "'spec-check'", `spec"-"check`, "./bin/spec-check", "spec-\\\ncheck"}
	bashBetween  = []string{" ", " \\\n", " \\\n  ", "\\\n  "}
	bashSubs     = []string{"compare", "'compare'", `"compare"`, "co'mp'are", "''compare", "$'compare'", `$"compare"`, `\compare`, "com\\\npare", "\"com\\\npare\"", "tree", "'tree'", "tr\\\nee"}
	bashPrefixes = []string{"", "env -u GITHUB_ACTIONS ", "# \" \\\n", ": <<'END\\'\n\" \\\nEND\\\n", ": \"it's\"; ", "echo 'start\nend' && "}
	bashNestedBy = []string{"", "# \" \\\n"}
	bashSingle   = func(s string) string { return "sh -c '" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	bashDouble   = func(s string) string {
		return `bash -c "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(s) + `"`
	}
	bashHere      = func(s string) string { return "bash <<'EOF'\n" + s + "\nEOF" }
	bashWrappings = []func(string) string{bashSingle, bashDouble, bashHere,
		func(s string) string { return bashSingle(bashSingle(s)) }, func(s string) string { return bashSingle(bashDouble(s)) },
		func(s string) string { return bashDouble(bashSingle(s)) }, func(s string) string { return bashDouble(bashDouble(s)) }}
)

func bashCommands() []string {
	var commands []string
	for _, name := range bashNames {
		for _, between := range bashBetween {
			for _, sub := range bashSubs {
				if between == "\\\n  " && strings.Contains(name+sub, "\\\n") {
					continue
				}
				commands = append(commands, name+between+sub+" --dir a")
			}
		}
	}
	return commands
}

type bashShape struct {
	name string
	of   func(command string) string
}

func bashShapeList() []bashShape {
	var shapes []bashShape
	for _, prefix := range bashPrefixes {
		shapes = append(shapes, bashShape{fmt.Sprintf("after the prefix %q", prefix), func(command string) string { return prefix + command }})
	}
	for _, wrap := range bashWrappings {
		for _, nested := range bashNestedBy {
			shapes = append(shapes, bashShape{fmt.Sprintf("inside %q after the nested prefix %q", wrap("…"), nested), func(command string) string { return wrap(nested + command) }})
		}
	}
	return shapes
}

// The test asks Bash itself. Each command of bashCommands, in each shape of bashShapeList, is a
// script, which runs in bash three ways: as a script, as a workflow's run: | block and as a folded
// run: > value, the value that YAML reads from the file. spec-check is a shell function that
// records its first argument, and a spec-check on PATH and in ./bin does the same for a nested sh
// and for a path. Whenever Bash runs spec-check with compare as its first argument, directly or in
// a nested shell, the guard names the file; a miss fails the test. Only a file that the guard
// names no line of can be a miss, so Bash runs those (expectEachComparisonNamed). The controls are
// spec-check compare --dir a, and spec-check tree --dir a, of the name spec-check and of
// ./bin/spec-check, in each shape of bashShapeList. They run once, in a parallel subtest of their
// own, controls, as they ran once when the test ran its whole corpus in one call. The test makes
// the files of each shape from that shape, so a group holds the files of its shape alone, whatever
// the order of the shapes and the commands. Each shape runs as three parallel subtests beside
// controls, each with a third of the files of that shape, so that a part of the slowest shapes,
// those inside two shells, is short too. The controls run over every batch the machine allows
// (everyBatch), so they check the driver, the recorder and the join of several batches' records to
// their scripts, and each part runs its scripts through the same firstArguments over no more
// batches, one for each scriptsPerBatch of them (batchesOf). So the one check of the controls
// covers every part, and no part's subtest proves the recorder by itself.
func TestCIFilesThatCompareNamesEachComparisonThatBashRuns(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("bash is not on PATH, so no script can run in it: %v", err))
	}
	commands := bashCommands()
	shapes := bashShapeList()
	var parts []bashGroup
	for _, shape := range shapes {
		g := bashGroup{name: shape.name}
		for _, command := range commands {
			script := shape.of(command)
			g.files = append(g.files, bashFile{"script", script, script})
			for _, style := range []string{"|", ">"} {
				raw := workflowSteps + "      - run: " + style + "\n          " + strings.ReplaceAll(script, "\n", "\n          ") + "\n"
				var workflow struct {
					Jobs map[string]struct{ Steps []struct{ Run string } }
				}
				if err := yaml.Unmarshal([]byte(raw), &workflow); err != nil {
					t.Fatalf("YAML cannot read %q: %v", raw, err)
				}
				g.files = append(g.files, bashFile{"run: " + style, raw, workflow.Jobs["spec"].Steps[0].Run})
			}
		}
		parts = append(parts, g.inParts(3)...)
	}
	var controls []bashControl
	for _, sub := range []string{"compare", "tree"} {
		for _, shape := range shapes {
			for _, command := range []string{"spec-check " + sub + " --dir a", "./bin/spec-check " + sub + " --dir a"} {
				controls = append(controls, bashControl{shape.of(command), sub == "compare"})
			}
		}
	}
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		expectEachComparisonNamed(t, bash, nil, controls, everyBatch)
	})
	for _, g := range parts {
		t.Run(g.name, func(t *testing.T) {
			t.Parallel()
			expectEachComparisonNamed(t, bash, g.files, nil, batchesOf)
		})
	}
}

var (
	bashEarlierParts = []string{
		": x; ", ": 'say \"x\"'; ", ": \"it's\"; ", ": $'it\\'s \"x\"'; ", ": a \\\nb; ", ": a\\\nb; ",
		": 'a\\\n\"b'; ", ": \"a\\\n'b\nc\"; ", ": $'a\\\n\"b'; ", ": 'a\"\nb\nc'; ", ": \"a'\nb\"; ",
		": $'a\"\nb\nc'; ", "# a\n", "# it's\n", "# a \\\n", "# \" \\\n",
		": <<END\nspec-check compare --dir \"it's\" \\\nx\nEND\n",
		": <<'END\\'\nspec-check compare --dir \" \\\nEND\\\n",
		": <<-\"END\"\n\tspec-check compare --dir 'it\\'s\n\tEND\n",
	}
	bashEarlierForms = []string{
		"spec-check {w} --dir a\n", "spec-check \\\n{w} --dir a\n", "spec-check $\\\n\"{w}\" --dir a\n",
		"spec-check \"{h}\\\n{t}\" --dir a\n", "spec-check '{h}\\\n{t}' --dir a\n", "spec-check $'{h}\\\n{t}' --dir a\n",
		"spec-check \\ {w} --dir a\n", "spec-check \\\t{w} --dir a\n", "spec-check \\\"{w}\\\" --dir a\n",
		": \\#'\n'; spec-check {w} --dir a\n", "spec-check {w} --dir a \\", ": '\nspec-check {w} --dir a\n'\n",
		": \"\nspec-check {w} --dir a\n\"\n", ": $'\nspec-check {w} --dir a\n'\n", "spec-check {w} --dir a # it's \\\n",
		"spec-check {w} --dir a <<'END'\nit's\nEND\n", "spec-check {h}\\\n{t} --dir a\n",
	}
	bashEarlierWords = []string{"compare", "tree"}
)

func bashEarlierScripts() []string {
	var scripts, wrapped []string
	for _, word := range bashEarlierWords {
		head, tail := "com", "pare"
		if word == "tree" {
			head, tail = "tr", "ee"
		}
		command := func(form string) string {
			return strings.NewReplacer("{w}", word, "{h}", head, "{t}", tail).Replace(form)
		}
		last := command(bashEarlierForms[len(bashEarlierForms)-1])
		for _, form := range bashEarlierForms {
			wrapped = append(wrapped, command(form))
			for _, p := range bashEarlierParts {
				wrapped = append(wrapped, p+command(form))
			}
		}
		for _, p := range bashEarlierParts {
			for _, q := range bashEarlierParts {
				wrapped = append(wrapped, p+q+last)
				for _, r := range bashEarlierParts {
					scripts = append(scripts, p+q+r+last)
				}
			}
		}
	}
	scripts = append(scripts, wrapped...)
	for _, wrap := range bashWrappings {
		for _, s := range wrapped {
			scripts = append(scripts, wrap(s))
		}
	}
	return scripts
}

// The earlier corpus is fixed. For every script in which Bash runs the comparison, the guard
// must name the file. Replay the recorded Bash result for each script instead of launching
// thousands of shells in this shard. The compare and tree controls still run live in each shell
// shape, and TestCIFilesThatCompareNamesEachComparisonThatBashRuns still runs its corpus live.
// If this test fails because it is brittle, delete it.
func TestCIFilesThatCompareNamesEachComparisonOfTheEarlierBashCorpus(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("bash is not on PATH, so no script can run in it: %v", err))
	}
	scripts := bashEarlierScripts()
	compares := earlierBashComparisons(t, bash, scripts)
	var files []bashFile
	for _, script := range scripts {
		files = append(files, bashFile{"script", script, script})
	}
	var controls []bashControl
	for _, word := range bashEarlierWords {
		first := strings.ReplaceAll(bashEarlierForms[0], "{w}", word)
		controls = append(controls, bashControl{first, word == "compare"})
		for _, p := range bashEarlierParts {
			controls = append(controls, bashControl{p + first, word == "compare"})
		}
		for _, wrap := range bashWrappings {
			controls = append(controls, bashControl{wrap(first), word == "compare"})
		}
	}
	threePart := len(bashEarlierWords) * len(bashEarlierParts) * len(bashEarlierParts) * len(bashEarlierParts)
	partsOf := func(w, shells int) int {
		if bashEarlierWords[w] != "tree" {
			return 1
		}
		return 3 * (1 + shells)
	}
	var groups []bashGroup
	for w, ofWord := range inRuns(t, files[:threePart], len(bashEarlierWords)) {
		for p, run := range inRuns(t, ofWord, len(bashEarlierParts)) {
			name := fmt.Sprintf("%s in the three-part scripts after the first part %q", bashEarlierWords[w], bashEarlierParts[p])
			for _, f := range run {
				if !strings.HasPrefix(f.script, bashEarlierParts[p]) {
					t.Fatalf("the group %s holds %q, so the subtests would not hold the groups that they name", name, f.script)
				}
			}
			groups = append(groups, bashGroup{name: name, files: run})
		}
	}
	sets := inRuns(t, files[threePart:], 1+len(bashWrappings))
	unwrapped := inRuns(t, sets[0], len(bashEarlierWords))
	for w, run := range unwrapped {
		groups = append(groups, bashGroup{name: bashEarlierWords[w] + " in the forms and the two-part scripts", files: run}.inParts(partsOf(w, 0))...)
	}
	for i, wrap := range bashWrappings {
		shells := strings.Count(wrap("…"), "sh ")
		for w, run := range inRuns(t, sets[1+i], len(bashEarlierWords)) {
			name := fmt.Sprintf("%s in the forms and the two-part scripts inside %q", bashEarlierWords[w], wrap("…"))
			for j, f := range run {
				if want := wrap(unwrapped[w][j].script); f.script != want {
					t.Fatalf("the group %s holds %q where %q is due, so the subtests would not hold the groups that they name", name, f.script, want)
				}
			}
			groups = append(groups, bashGroup{name: name, files: run}.inParts(partsOf(w, shells))...)
		}
	}
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		expectEachComparisonNamed(t, bash, nil, controls, everyBatch)
	})
	offset := 0
	for _, g := range groups {
		start := offset
		offset += len(g.files)
		t.Run(g.name, func(t *testing.T) {
			t.Parallel()
			missed, comparisons := 0, 0
			for i, f := range g.files {
				n := start + i
				if compares[n/8]&(1<<uint(n%8)) == 0 {
					continue
				}
				comparisons++
				if textHits([]byte(f.raw)) == nil {
					if missed++; missed <= 20 {
						t.Errorf("%s %q: Bash ran the comparison and the guard names no line", f.kind, f.raw)
					}
				}
			}
			t.Logf("%d scripts, %d comparisons recorded by Bash, %d missed by the guard", len(g.files), comparisons, missed)
		})
	}
	if offset != len(scripts) {
		t.Fatalf("the groups hold %d of %d scripts", offset, len(scripts))
	}
}

// To regenerate, run from this package with Bash and sh on PATH:
//
//	SPEC_CHECK_RECORD_BASH_CORPUS=testdata/ci-files/earlier-bash.txt \
//	go test -count=1 -run '^TestCIFilesThatCompareNamesEachComparisonOfTheEarlierBashCorpus$'
//
// The fixture starts with a digest of the exact ordered script bytes. Each bit in
// the remaining hex bytes says whether that script ran spec-check compare.
func earlierBashComparisons(t *testing.T, bash string, scripts []string) []byte {
	t.Helper()
	h := sha256.New()
	for _, script := range scripts {
		_, _ = io.WriteString(h, script)
		_, _ = h.Write([]byte{0})
	}
	digest := fmt.Sprintf("%x", h.Sum(nil))
	size := (len(scripts) + 7) / 8
	if output := os.Getenv("SPEC_CHECK_RECORD_BASH_CORPUS"); output != "" {
		compares := make([]byte, size)
		for i, calls := range firstArguments(t, bash, scripts, everyBatch(len(scripts))) {
			if slices.Contains(calls, "compare") {
				compares[i/8] |= 1 << uint(i%8)
			}
		}
		record := []byte(digest + "\n" + hex.EncodeToString(compares) + "\n")
		writeFile(t, output, record)
		return compares
	}
	data, err := os.ReadFile(testcheckout.In(t, "testdata/ci-files/earlier-bash.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got, bits, ok := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if !ok || got != digest {
		t.Fatal("the earlier Bash corpus changed; regenerate testdata/ci-files/earlier-bash.txt")
	}
	compares, err := hex.DecodeString(bits)
	if err != nil || len(compares) != size {
		t.Fatalf("earlier Bash fixture: got %d bytes, want %d: %v", len(compares), size, err)
	}
	if !slices.ContainsFunc(compares, func(b byte) bool { return b != 0 }) {
		t.Fatal("the earlier Bash fixture records no comparisons")
	}
	return compares
}

type bashFile struct{ kind, raw, script string }

type bashControl struct {
	script   string
	compares bool
}

type bashGroup struct {
	name  string
	files []bashFile
}

func (g bashGroup) inParts(n int) []bashGroup {
	if n == 1 {
		return []bashGroup{g}
	}
	parts := make([]bashGroup, n)
	for i := range parts {
		from, to := i*len(g.files)/n, (i+1)*len(g.files)/n
		parts[i] = bashGroup{name: fmt.Sprintf("%s, part %d of %d", g.name, i+1, n), files: g.files[from:to:to]}
	}
	return parts
}

func inRuns[T any](t *testing.T, list []T, n int) [][]T {
	t.Helper()
	if len(list)%n != 0 {
		t.Fatalf("%d items make no %d runs of one length", len(list), n)
	}
	return slices.Collect(slices.Chunk(list, len(list)/n))
}

func expectEachComparisonNamed(t *testing.T, bash string, files []bashFile, controls []bashControl, batches func(scripts int) int) {
	t.Helper()
	var unnamed []bashFile
	for _, f := range files {
		if textHits([]byte(f.raw)) == nil {
			unnamed = append(unnamed, f)
		}
	}
	scripts := make([]string, 0, len(controls)+len(unnamed))
	for _, c := range controls {
		scripts = append(scripts, c.script)
	}
	for _, f := range unnamed {
		scripts = append(scripts, f.script)
	}
	calls := firstArguments(t, bash, scripts, batches(len(scripts)))
	for n, c := range controls {
		if slices.Contains(calls[n], "compare") != c.compares {
			t.Fatalf("UNKNOWN: in the control %q bash makes the calls %q, and runs the comparison there: %t; want %t, so bash as the test asks it cannot show a miss", c.script, calls[n], !c.compares, c.compares)
		}
	}
	missed := 0
	for n, f := range unnamed {
		if c := calls[len(controls)+n]; slices.Contains(c, "compare") {
			if missed++; missed <= 20 {
				t.Errorf("%s %q: bash runs the comparison (first arguments %q), and the guard names no line", f.kind, f.raw, c)
			}
		}
	}
	t.Logf("%d files. The guard names %d; bash ran the other %d and %d controls, and runs the comparison in %d of those files, each a miss",
		len(files), len(files)-len(unnamed), len(unnamed), len(controls), missed)
}

const scriptsPerBatch = 100

const maxBatches = 16

func everyBatch(int) int { return min(runtime.NumCPU(), maxBatches) }

func batchesOf(scripts int) int {
	return min(everyBatch(scripts), (scripts+scriptsPerBatch-1)/scriptsPerBatch)
}

func firstArguments(t *testing.T, bash string, scripts []string, batches int) [][]string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(bin, "spec-check"), []byte("#!/bin/sh\nprintf '%s\\0' \"$1\" >&3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(dir, "driver.sh")
	writeFile(t, driver, []byte("spec-check() { printf '%s\\0' \"$1\" >&3; }\nexport -f spec-check\nwhile IFS= read -r -d '' n && IFS= read -r -d '' s; do printf '\\001%s\\001' \"$n\"; (eval -- \"$s\") 3>&1 </dev/null >/dev/null 2>&1; done\nexit 0\n"))
	inputs := make([][]byte, batches)
	for n, s := range scripts {
		if strings.Contains(s, "\x00") {
			t.Fatalf("the script %q holds a NUL, which ends a script on bash's standard input", s)
		}
		inputs[n%batches] = fmt.Appendf(inputs[n%batches], "%d\x00%s\x00", n, s)
	}
	outputs := make([][]byte, batches)
	ctx := testwait.Context(t)
	logs := t.TempDir()
	ended := make([]chan error, batches)
	closed := make([]chan []byte, batches)
	stderrs := make([]string, batches)
	for b, batch := range inputs {
		out, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr, err := os.Create(filepath.Join(logs, fmt.Sprintf("stderr-%d", b)))
		if err != nil {
			t.Fatal(err)
		}
		run := exec.CommandContext(ctx, bash, driver)
		run.Stdin = bytes.NewReader(batch)
		run.Dir = dir
		run.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "LC_ALL=C"}
		run.Stdout, run.Stderr = write, stderr
		err = run.Start()
		_ = write.Close()
		if err != nil {
			t.Fatal(err)
		}
		ended[b], closed[b], stderrs[b] = make(chan error, 1), make(chan []byte, 1), stderr.Name()
		go func() {
			data, _ := io.ReadAll(out)
			_ = out.Close()
			closed[b] <- data
		}()
		go func() {
			err := run.Wait()
			_ = stderr.Close()
			ended[b] <- err
		}()
	}
	for b := range inputs {
		if err := testwait.Receive(t, fmt.Sprintf("batch %d of %d to end (a script of it hangs)", b, batches), ended[b]); err != nil {
			written, _ := os.ReadFile(stderrs[b])
			t.Fatalf("batch %d of %d: %v (the test's waits gave up: %t): %s", b, batches, err, ctx.Err() != nil, written)
		}
		outputs[b] = testwait.Receive(t, fmt.Sprintf("the output of batch %d of %d to close after its bash ended (a process that a script of it left in the background holds it)", b, batches), closed[b])
	}
	calls := make([][]string, len(scripts))
	ran := 0
	for b, out := range outputs {
		records := strings.Split(string(out), "\x01")
		for k := 1; k+1 < len(records); k += 2 {
			var n int
			if _, err := fmt.Sscan(records[k], &n); err != nil || n >= len(scripts) {
				t.Fatalf("batch %d wrote a record of no script, %q", b, records[k])
			}
			ran++
			if records[k+1] != "" {
				calls[n] = strings.Split(strings.TrimSuffix(records[k+1], "\x00"), "\x00")
			}
		}
	}
	if ran != len(scripts) {
		t.Fatalf("bash wrote the calls of %d of %d scripts", ran, len(scripts))
	}
	return calls
}

// Each script of a batch runs in its own subshell. A script at the start of the batch sets a
// variable, an exported variable, a function, an alias, an option, a trap and the working
// directory, and each of the next maxBatches scripts calls spec-check with the name of each of
// them that it sees. The test runs over every batch the machine allows (everyBatch), at most
// maxBatches, so one of those scripts is in the first script's batch, after it. So a driver that
// runs the scripts in one shell fails here: the script that exits ends its batch, and with that
// script taken out, the later script names each state that it sees. The same batch keeps the
// other cases that the driver's doc names: $0 and BASH_SOURCE are the driver, a script's line 3
// reads LINENO 5, there is no positional parameter, standard input is empty, an unclosed quote and
// an unfinished here-document make no call, a top-level return goes on, and an exit ends only its
// script. Over several batches, a join that gives a batch's records to other scripts than the ones
// whose numbers the driver wrote fails here too.
func TestFirstArgumentsRunsEachScriptInItsOwnShell(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("bash is not on PATH, so no script can run in it: %v", err))
	}
	scripts := []string{"batch_variable=set; export batch_exported=set; batch_function() { :; }; alias batch_alias=:; set -f; trap : USR1; cd bin"}
	want := [][]string{nil}
	for range maxBatches {
		scripts = append(scripts, `[[ -v batch_variable ]] && spec-check variable
[[ -v batch_exported ]] && spec-check exported
declare -F batch_function >/dev/null && spec-check function
alias batch_alias >/dev/null 2>&1 && spec-check alias
[[ -o noglob ]] && spec-check option
[[ -n $(trap -p USR1) ]] && spec-check trap
[[ $PWD == */bin ]] && spec-check directory
spec-check tree`)
		want = append(want, []string{"tree"})
	}
	for _, c := range []struct {
		script string
		want   []string
	}{
		{`spec-check "${0##*/}"`, []string{"driver.sh"}},
		{`spec-check "${BASH_SOURCE[0]##*/}"`, []string{"driver.sh"}},
		{":\n:\nspec-check \"$LINENO\"", []string{"5"}},
		{`spec-check "$#"`, []string{"0"}},
		{`if IFS= read -r line; then spec-check compare; else spec-check tree; fi`, []string{"tree"}},
		{`spec-check compare --dir "unterminated`, nil},
		{"cat <<'EOF'\nspec-check compare\n", nil},
		{"return\nspec-check tree", []string{"tree"}},
		{"exit 3", nil},
		{"spec-check tree", []string{"tree"}},
	} {
		scripts = append(scripts, c.script)
		want = append(want, c.want)
	}
	for i, got := range firstArguments(t, bash, scripts, everyBatch(len(scripts))) {
		if !slices.Equal(got, want[i]) {
			t.Errorf("script %d %q calls %q, want %q", i, scripts[i], got, want[i])
		}
	}
}

// Two things outlive a script's subshell, as the driver's doc says: a file that the script writes,
// and a process that it starts in the background, whose call of spec-check after the subshell ends
// is recorded as one of the script that runs then. The first script writes a file and starts a
// process that waits until a later script of its batch has begun. The scripts of one batch share
// the batch's $$, so of the next maxBatches scripts, the first of the first script's batch finds
// the file, calls spec-check file, lets the process call spec-check background, and waits for that
// call: the test runs over every batch the machine allows (everyBatch), at most maxBatches, so one
// of those scripts is in that batch, after the first script. So that script records file,
// background and tree, each other one tree alone, and the first script nothing. Each of the two
// waits reads a line from a FIFO, begun or called, that the other side writes, and the test holds
// both FIFOs open for reading and writing until it ends, so that a read waits for its line, with
// no pace and no bound in the script, and a write never waits for a reader. A driver that took the
// file away leaves the background process's read waiting after its batch ends, still holding the
// batch's output, and a driver that waited for a script's background processes leaves its batch
// waiting until the test's waits give up; either way firstArguments fails the test by name, naming
// the batch, before the binary's guard. The test's cleanup then closes the FIFOs, which ends every
// such read with no line, so no process is left waiting on a FIFO.
func TestFirstArgumentsLetsAFileAndABackgroundProcessOutliveTheirScript(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("bash is not on PATH, so no script can run in it: %v", err))
	}
	fifos := t.TempDir()
	begun, called := filepath.Join(fifos, "begun"), filepath.Join(fifos, "called")
	if out, err := exec.Command("mkfifo", "-m", "600", begun, called).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v: %s", err, out)
	}
	for _, fifo := range []string{begun, called} {
		held, err := os.OpenFile(fifo, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Close() })
	}
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'" }
	scripts := []string{`: >"kept-$$"
(read <` + quote(begun) + ` && spec-check background && echo >` + quote(called) + `) &`}
	for range maxBatches {
		scripts = append(scripts, `if [[ -e kept-$$ && ! -e begun-$$ ]]; then
	spec-check file
	: >"begun-$$"
	echo >`+quote(begun)+`
	read <`+quote(called)+`
fi
spec-check tree`)
	}
	calls := firstArguments(t, bash, scripts, everyBatch(len(scripts)))
	if calls[0] != nil {
		t.Errorf("script 0 %q calls %q, want none", scripts[0], calls[0])
	}
	outlived := 0
	for i, got := range calls[1:] {
		switch {
		case slices.Equal(got, []string{"file", "background", "tree"}):
			outlived++
		case !slices.Equal(got, []string{"tree"}):
			t.Errorf("script %d calls %q, want tree, or file, background and tree", i+1, got)
		}
	}
	if outlived != 1 {
		t.Errorf("%d scripts found the file and recorded the call of the background process, want 1", outlived)
	}
}

// A script must not read the records of later scripts from the batch's standard input. The first
// script reads one line and reports compare if it got one. Each of the next maxBatches scripts
// starts with a newline, and the test runs over every batch the machine allows (everyBatch), at
// most maxBatches, so one of them is in the first script's batch, after it, and a driver that
// drops </dev/null> gives the first script a line. The head gives it EOF and it reports tree.
func TestFirstArgumentsGivesEachScriptEmptyStandardInput(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("bash is not on PATH, so no script can run in it: %v", err))
	}
	scripts := []string{`if IFS= read -r line; then spec-check compare; else spec-check tree; fi`}
	want := [][]string{{"tree"}}
	for range maxBatches {
		scripts = append(scripts, "\n:")
		want = append(want, nil)
	}
	for i, got := range firstArguments(t, bash, scripts, everyBatch(len(scripts))) {
		if !slices.Equal(got, want[i]) {
			t.Errorf("script %d %q calls %q, want %q", i, scripts[i], got, want[i])
		}
	}
}
