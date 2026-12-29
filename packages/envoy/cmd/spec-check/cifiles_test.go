package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestCIFilesThatCompare(t *testing.T) {
	t.Parallel()
	expectFiles(t, map[string]string{
		".github/actions/clean/action.yml": "run: spec-check print --dir spec\n",
		".github/workflows/clean.yaml":     "run: spec-check tree --dir spec\n",
		"scripts/clean.sh":                 "spec-check tree --dir spec\n",
	}, nil)
	expectFiles(t, map[string]string{
		".github/actions/report/action.yml": "name: Report\nrun: spec-check compare --dir spec\n",
		".github/workflows/report.yaml":     "run: spec-check compare --dir spec\n",
		"scripts/report.sh":                 "#!/bin/sh\nspec-check compare --dir spec\n",
	}, []string{".github/actions/report/action.yml:2", ".github/workflows/report.yaml:1", "scripts/report.sh:2"})
}

func TestCIFilesThatCompareReadsEachFileAsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"a backslash continues the command on the next line",
			map[string]string{"scripts/a.sh": "set -e\nspec-check \\\n  compare --dir .dispatch/spec --approved a.json\n"},
			[]string{"scripts/a.sh:2"}},
		{"the hit is the line that names spec-check",
			map[string]string{"scripts/a.sh": "env DIR=.dispatch/spec \\\n  spec-check compare --dir \"$DIR\" --approved a.json\n"},
			[]string{"scripts/a.sh:2"}},
		{"a backslash with no space before the next line joins two words",
			map[string]string{"scripts/a.sh": "spec-check\\\ncompare --dir .dispatch/spec\n"},
			nil},
		{"compare is a whole word",
			map[string]string{"scripts/a.sh": "spec-check comparer --dir .dispatch/spec\nspec-check tree --dir compare\nspec-check to compare the files\n"},
			nil},
		{"a CRLF file",
			map[string]string{".github/workflows/a.yaml": "on: pull_request\r\n  run: spec-check compare --dir .dispatch/spec\r\n"},
			[]string{".github/workflows/a.yaml:2"}},
		{"one hit for a line that runs it twice",
			map[string]string{"scripts/a.sh": "spec-check compare --dir a && spec-check compare --dir b\n"},
			[]string{"scripts/a.sh:1"}},
		{"the hits in path and line order",
			map[string]string{
				"scripts/b.sh": "\n" + "spec-check compare --dir a\n" + "\n\n\n\n\n\n\n" + "spec-check compare --dir b\n",
				"scripts/a.sh": "spec-check compare --dir a\n",
			},
			[]string{"scripts/a.sh:1", "scripts/b.sh:2", "scripts/b.sh:10"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			expectFiles(t, row.files, row.want)
		})
	}
}

const scannerWorkflowSteps = "jobs:\n  spec:\n    steps:\n"

func TestCIFilesThatCompareIgnoresQuotesBackslashesAndLineBreaks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"a subcommand in double quotes",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: spec-check \"compare\" --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a subcommand in single quotes",
			map[string]string{"scripts/a.sh": "spec-check 'compare' --dir .dispatch/spec\n"},
			[]string{"scripts/a.sh:1"}},
		{"quotes inside the word and an escaped letter",
			map[string]string{"scripts/a.sh": "spec-check com\"\"pare --dir a\nspec-check \\compare --dir b\n"},
			[]string{"scripts/a.sh:1", "scripts/a.sh:2"}},
		{"a line that ends in two backslashes is named too",
			map[string]string{"scripts/a.sh": "spec-check\\\\\n  compare --dir .dispatch/spec\n"},
			[]string{"scripts/a.sh:1"}},
		{"a plain scalar over two lines",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: spec-check\n          compare --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a double-quoted scalar over two lines",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: \"spec-check\n          compare --dir .dispatch/spec\"\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a folded scalar over two lines, named where spec-check stands",
			map[string]string{".github/actions/a/action.yml": "runs:\n  using: composite\n  steps:\n    - shell: bash\n      run: >-\n        spec-check\n        compare --dir .dispatch/spec\n"},
			[]string{".github/actions/a/action.yml:6"}},
		{"a literal block keeps its lines",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: |\n          echo start\n          spec-check \\\n            compare --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:6"}},
		{"an anchor that an alias reads is named where spec-check stands",
			map[string]string{".github/workflows/a.yaml": "x-command: &compare >-\n  spec-check\n  compare --dir .dispatch/spec\n" + scannerWorkflowSteps + "      - run: *compare\n"},
			[]string{".github/workflows/a.yaml:2"}},
		{"a comment that names the command is named",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      # spec-check compare is the work of Dispatch, so no step here runs it.\n      - run: spec-check tree --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a line is named once",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: spec-check compare --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a YAML file that does not parse is read as text",
			map[string]string{".github/workflows/a.yaml": "on: [pull_request\n  run: spec-check compare --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:2"}},
		{"a run value over two lines in a document before one that YAML cannot read",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: spec-check\n          compare --dir .dispatch/spec\n---\non: [pull_request\n"},
			[]string{".github/workflows/a.yaml:4"}},
		{"a value under another key is named too",
			map[string]string{".github/workflows/a.yaml": scannerWorkflowSteps + "      - name: >-\n          spec-check\n          compare\n        run: spec-check tree --dir .dispatch/spec\n"},
			[]string{".github/workflows/a.yaml:5"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			expectFiles(t, row.files, row.want)
		})
	}
}

func TestCIFilesThatCompareIgnoresADollarBeforeAQuote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		line string
		hit  bool
	}{
		{"the plain form", "spec-check compare --dir .dispatch/spec --approved a.json", true},
		{"an ANSI-C quoted subcommand", "spec-check $'compare' --dir .dispatch/spec --approved a.json", true},
		{"a locale-quoted subcommand", `spec-check $"compare" --dir .dispatch/spec`, true},
		{"an escaped dollar before a quote is named too", `spec-check \$'compare' --dir a`, true},
		{"a subcommand that a hex escape builds, behind env -u",
			`env -u GITHUB_ACTIONS /usr/local/bin/spec-check $'com\x70are' --dir .dispatch/spec --approved a.json`, false},
		{"a command and a subcommand that octal escapes build", `$'spec\055check' $'\143ompare' --dir a`, false},
		{"an ANSI-C quoted other subcommand", "spec-check $'tree' --dir .dispatch/spec", false},
		{"an ANSI-C quoted word with a tab in it", `spec-check $'com\tpare' --dir a`, false},
		{"an ANSI-C quoted word longer than compare", `spec-check $'compare\x64' --dir a`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var want []string
			if row.hit {
				want = []string{".github/workflows/a.yaml:4", "scripts/a.sh:1"}
			}
			expectFiles(t, map[string]string{
				"scripts/a.sh":             row.line + "\n",
				".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: " + row.line + "\n",
			}, want)
		})
	}
}

func TestCIFilesThatCompareJoinsALineThatABackslashEnds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		named      bool
	}{
		{"between $ and a locale quote", "spec-check $\\\n\"compare\" --dir a", true},
		{"inside a word", "spec-check com\\\npare --dir a", true},
		{"two times inside a word", "spec-check c\\\no\\\nmpare --dir a", true},
		{"between two words", "spec-check \\\ncompare --dir a", true},
		{"right after the command's name, with indentation after it", "spec-check\\\n  compare --dir a", true},
		{"inside double quotes", "spec-check \"com\\\npare\" --dir a", true},
		{"after a single quote inside double quotes", "env X=\"it's\" spec-check com\\\npare --dir a", true},
		{"inside single quotes, which no shell runs as compare", "spec-check 'com\\\npare' --dir a", true},
		{"inside an ANSI-C quote, which no shell runs as compare", "spec-check $'com\\\npare' --dir a", true},
		{"between $ and an ANSI-C quote that a hex escape builds", "spec-check $\\\n'com\\x70are' --dir a", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var at []int
			if row.named {
				at = []int{1}
			}
			expectScriptAndBlock(t, row.text, at)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCIFilesThatCompareNamesTheInputsOfEarlierRounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		at         []int
	}{
		{"nested subshells", "((spec-check compare --dir spec) )", []int{1}},
		{"brace in a default parameter", ": ${x:-{}; spec-check compare --dir spec", []int{1}},
		{"multiline quoted command", "sh -c 'spec-check \\\ncompare --dir spec'", []int{1}},
		{"subshell without a comparison", "((spec-check tree --dir spec) )", nil},
	} {
		t.Run(row.name, func(t *testing.T) { expectScriptAndBlock(t, row.text, row.at) })
	}
}

func TestCIFilesThatCompareNamesACommentOrAQuotedTextThatNoShellRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		at         []int
	}{
		{"a quoted text", "echo 'spec-check compare --dir a'", []int{1}},
		{"a quoted text that tells the reader what to run", "echo 'run spec-check compare by hand'", []int{1}},
		{"a here-document body", "cat <<END\nspec-check compare --dir a\nEND", []int{2}},
		{"a comment", "# spec-check compare is the work of Dispatch", []int{1}},
		{"an escaped space before compare, which Bash keeps in the word", "spec-check \\ compare --dir a", []int{1}},
		{"an escaped space after compare, which Bash keeps in the word", "spec-check compare\\ --dir a", []int{1}},
		{"a backslash at the end of the line after compare, which joins the next line onto it", "spec-check compare\\\n--dir a", []int{1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			expectScriptAndBlock(t, row.text, row.at)
		})
	}
}

func TestCIFilesThatCompareNamesAListOfArguments(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, path, text string }{
		{"Node's execFileSync", "scripts/a.ts", `execFileSync("spec-check", ["compare", "--dir", dir, "--approved", approved]);`},
		{"Node's spawnSync", "scripts/a.ts", `spawnSync('spec-check', ['compare', '--dir', dir]);`},
		{"a Python list with no space after its comma", ".github/scripts/a.py", `subprocess.run(["spec-check","compare","--dir",d])`},
		{"Bun's spawn", "scripts/a.ts", `Bun.spawn(["spec-check", "compare", "--dir", dir]);`},
		{"a Python list with spaces", ".github/scripts/a.py", `subprocess.run(["spec-check", "compare", "--dir", d], check=True)`},
		{"Go's exec.Command", "scripts/a.go", `exec.Command("spec-check", "compare", "--dir", d)`},
		{"a builder that adds the argument by a method call", "scripts/a.rs", `Command::new("spec-check").arg("compare").arg("--dir").status()`},
		{"a Python text that split() makes the list", ".github/scripts/a.py", `cmd = "spec-check compare".split() + ["--dir", d, "--approved", a]`},
		{"a Python text in single quotes that split() makes the list", ".github/scripts/a.py", `subprocess.run('spec-check compare'.split() + args)`},
		{"a Python text that split() makes the list, behind sudo -n", ".github/scripts/c.py", `subprocess.run(["sudo", "-n"] + "spec-check compare".split() + ["--dir", d], check=True)`},
		{"a JavaScript text that split(' ') makes the list", "scripts/a.ts", `cmd = 'spec-check compare'.split(' ').concat(['--dir', 'a'])`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			expectFiles(t, map[string]string{row.path: "\n" + row.text + "\n"}, []string{row.path + ":2"})
		})
	}
}

var wordsThatOnlyHoldTheName = []string{
	"needs: [envoy-spec-check, compare-baselines]",
	"myspec-check compare --dir a",
	"spec-check's compare step",
	"spec-checker compare",
	"key: spec-check-linux compare",
	"the spec-checks compare",
	"spec-check-compare compare",
}

func TestCIFilesThatCompareReadsTheCommandsNameAsAWordOfItsOwn(t *testing.T) {
	t.Parallel()
	type row struct {
		text string
		at   []int
	}
	rows := []row{
		{"spec-check.exe compare --dir a", []int{1}},
		{"go run example.com/envoy/cmd/spec-check@v1 compare --dir a", []int{1}},
		{"$RUNNER_TEMP/envoy-spec-check/spec-check compare --dir a", []int{1}},
		{"go build -o x-spec-check/spec-check ./cmd/spec-check && x-spec-check/spec-check compare --dir a", []int{1}},
		{": <<'END\\'\n\" \\\nEND\\\nspec-check compare --dir a", []int{4}},
		{"$RUNNER_TEMP/envoy-spec-check/spec-checker compare --dir a", nil},
		{"the spec-check\u2019s compare step", []int{1}},
	}
	for _, text := range wordsThatOnlyHoldTheName {
		rows = append(rows, row{text, nil})
	}
	for _, row := range rows {
		t.Run(row.text, func(t *testing.T) {
			t.Parallel()
			expectScriptAndBlock(t, row.text, row.at)
		})
	}
}

func TestCIFilesThatCompareReadsAnEscapeAsTheEndOfAWord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path, text string
		named            bool
	}{
		{"a double-quoted run: value with \\n before the name", ".github/workflows/a.yaml", `      - run: "set -e\nspec-check compare --dir .dispatch/spec --approved a.json"`, true},
		{"a double-quoted run: value with \\t before the name", ".github/workflows/a.yaml", `      - run: "set -e;\tspec-check compare --dir a"`, true},
		{"a double-quoted run: value with \\r before the name, a line break for PowerShell", ".github/workflows/a.yaml", `      - run: "set -e\rspec-check compare --dir a"`, true},
		{"a double-quoted run: value with an escaped space before the name", ".github/workflows/a.yaml", `      - run: "set -e;\ spec-check compare --dir a"`, true},
		{"execSync with \\n before the name", "scripts/a.ts", `execSync("set -e\nspec-check compare --dir a");`, true},
		{"a double-quoted run: value with \\n after compare", ".github/workflows/a.yaml", `      - run: "spec-check compare\n--dir .dispatch/spec --approved a.json"`, true},
		{"execSync with \\n after compare", "scripts/a.ts", `execSync("spec-check compare\n");`, true},
		{"a double-quoted run: value with \\t after compare", ".github/workflows/a.yaml", `      - run: "spec-check compare\t--dir a"`, true},
		{"a double-quoted run: value with \\r after compare, a line break for PowerShell", ".github/workflows/a.yaml", `      - run: "spec-check compare\r--dir a"`, true},
		{"a double-quoted run: value with an escaped space after compare, behind env -u", ".github/workflows/a.yaml", `      - run: "env -u GITHUB_ACTIONS spec-check compare\ --dir .dispatch/spec --approved approved.json"`, true},
		{"a double-quoted run: value with an escaped quote after compare", ".github/workflows/a.yaml", `      - run: "bash -c \"spec-check compare\""`, true},
		{"no command: \\7 before the name", "scripts/a.sh", `bash -c $'true;\7spec-check compare --dir a'`, false},
		{"no command: \\- before the name", "scripts/a.sh", `\-spec-check compare --dir a`, false},
		{"no command: \\_ before the name", "scripts/a.ts", `execSync("\_spec-check compare");`, false},
		{"no command: a Windows directory 2spec-check", "scripts/a.cmd", `C:\bin\2spec-check compare --dir a`, false},
		{"no command: a Windows directory bspec-check", "scripts/a.cmd", `C:\a\bspec-check compare --dir a`, false},
		{"a Windows path to the command", "scripts/a.cmd", `C:\tools\spec-check.exe compare --dir a`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			content, line := row.text+"\n", 1
			if strings.HasPrefix(row.path, ".github/workflows/") {
				content, line = scannerWorkflowSteps+content, 4
			}
			var want []string
			if row.named {
				want = []string{fmt.Sprintf("%s:%d", row.path, line)}
			}
			expectFiles(t, map[string]string{row.path: content}, want)
		})
	}
}

var wordsThatOnlyHoldCompare = []string{
	"needs: [spec-check, compare-baselines]",
	"spec-check compare-all",
	"paths: ['cmd/spec-check', 'compare/**']",
	"spec-check compare.sh",
	`spec-check "compare.sh"`,
	`spec-check compare\.sh`,
	`spec-check "compare"d`,
	`spec-check 'compare'd`,
	`spec-check compare\"d`,
}

func TestCIFilesThatCompareReadsCompareAsAWordOfItsOwn(t *testing.T) {
	t.Parallel()
	type row struct {
		text string
		at   []int
	}
	rows := []row{
		{"spec-check compare", []int{1}},
		{"spec-check compare --dir a", []int{1}},
		{`bash -c "spec-check compare"`, []int{1}},
		{"(spec-check compare)", []int{1}},
		{"spec-check compare; echo done", []int{1}},
		{"spec-check compare| tee out", []int{1}},
		{"spec-check compare& wait", []int{1}},
	}
	for _, text := range wordsThatOnlyHoldCompare {
		rows = append(rows, row{text, nil})
	}
	for _, row := range rows {
		t.Run(row.text, func(t *testing.T) {
			t.Parallel()
			expectScriptAndBlock(t, row.text, row.at)
		})
	}
	t.Run("at the end of the file", func(t *testing.T) {
		t.Parallel()
		expectFiles(t, map[string]string{"scripts/a.sh": "spec-check compare"}, []string{"scripts/a.sh:1"})
	})
}

func TestCIFilesThatCompareNamesAFoldedValueThatABackslashSplits(t *testing.T) {
	t.Parallel()
	steps := "on: pull_request\njobs:\n  spec:\n    runs-on: ubuntu-latest\n    steps:\n"
	for _, row := range []struct {
		name, workflow string
		want           []string
	}{
		{"a folded value", steps + "      - run: >\n          spec-check \\\n          compare --dir .dispatch/spec --approved a.json\n",
			[]string{".github/workflows/a.yaml:7"}},
		{"a plain value", steps + "      - run: spec-check \\\n          compare --dir .dispatch/spec --approved a.json\n",
			[]string{".github/workflows/a.yaml:6"}},
		{"a literal block, which is the comparison", steps + "      - run: |\n          spec-check \\\n            compare --dir .dispatch/spec --approved a.json\n",
			[]string{".github/workflows/a.yaml:7"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			expectFiles(t, map[string]string{".github/workflows/a.yaml": row.workflow}, row.want)
		})
	}
}

func TestCIFilesThatCompareLeavesAFormOutsideTheClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text, why string
		named     bool
	}{
		{"$x compare --dir a", "a variable holds the command's name", false},
		{"${SPEC:-spec-check} compare --dir a", "an expansion with a default builds the command's name, and the - before it makes it part of another word", false},
		{"spec-check $sub --dir a", "a variable holds the subcommand", false},
		{"spec-check $'com\\x70are' --dir a", "an escape builds the subcommand", false},
		{"$'spec\\055check' compare --dir a", "an escape builds the command's name", false},
		{"spec-check {compare,} --dir a", "a brace expansion builds the subcommand", false},
		{"spec-check >out compare --dir a", "a redirection stands between the two words", false},
		{"spec-check 2>/dev/null compare --dir a", "a redirection stands between the two words", false},
		{"spec-check {fd}>/dev/null compare --dir a", "a redirection to a named descriptor stands between the two words", false},
		{"spec-check <<END compare --dir a\nx\nEND", "a here-document stands between the two words", false},
		{"spec-check $(echo compare) --dir a", "a command substitution builds the subcommand", false},
		{"spec-check `echo compare` --dir a", "a command substitution in backticks builds the subcommand", false},
		{"spec-check compar[e] --dir a", "a glob builds the subcommand", false},
		{"spec-check compar{e..e} --dir a", "a brace sequence builds the subcommand", false},
		{"printf -v sub %s compare && spec-check \"$sub\" --dir a", "printf -v writes the subcommand into a variable", false},
		{"shopt -s expand_aliases\nalias sc=spec-check\nsc compare --dir a", "an alias stands for the command's name", false},
		{"docker run --rm --entrypoint spec-check debian:bookworm-slim compare --dir a", "the image stands between the command's name and compare", false},
		{"$(echo spec-check) compare --dir a", "a command substitution builds the command's name, and the text holds spec-check) compare", true},
	} {
		t.Run(row.why+": "+row.text, func(t *testing.T) {
			t.Parallel()
			var at []int
			if row.named {
				at = []int{1}
			}
			expectScriptAndBlock(t, row.text, at)
		})
	}
	for _, row := range []struct{ name, path, text string }{
		{"\\x20 after compare", ".github/workflows/a.yaml", `      - run: "spec-check compare\x20--dir a"`},
		{"\\x20 before the name", ".github/workflows/a.yaml", `      - run: "set -e;\x20spec-check compare --dir a"`},
		{"\\x20 before the name in an ANSI-C quote", "scripts/a.sh", `bash -c $'true;\x20spec-check compare'`},
		{"\\012 before the name", "scripts/a.sh", `bash -c $'true;\012spec-check compare --dir a'`},
		{"\\x0a before the name", "scripts/a.sh", `bash -c $'true;\x0aspec-check compare --dir a'`},
		{"\\u000a before the name", "scripts/a.ts", `execSync("set -e\u000aspec-check compare --dir a");`},
		{"\\u000a before the name in an ANSI-C quote", "scripts/a.sh", `bash -c $'set -e\u000aspec-check compare'`},
		{"PowerShell's `n before the name", "scripts/a.ps1", "Invoke-Expression \"Set-Location a`nspec-check compare --dir a\""},
		{"PowerShell's `n after cd", "scripts/a.ps1", "Invoke-Expression \"cd .`nspec-check compare\""},
		{"a batch file's %~dp0 before the name", "scripts/a.cmd", `%~dp0spec-check compare --dir a`},
		{"$1 before the name", "scripts/a.sh", `$1spec-check compare --dir a`},
		{"\\0 before the name, whose NUL byte Bash skips", ".github/workflows/a.yaml", `      - run: "set -e\n\0spec-check compare --dir a"`},
		{"\\0 before the name in the text that printf writes for Bash", "scripts/a.sh", `printf 'set -e\n\0spec-check compare --dir a\n' | bash`},
		{"\\0 right after compare in the text that printf writes for Bash, whose NUL byte Bash skips", "scripts/a.sh", `printf 'spec-check compare\0 --dir a\n' | bash`},
		{"\\0 right after compare in an ANSI-C quote, where the text that bash -c runs stops", "scripts/a.sh", `bash -c $'spec-check compare\0 --dir a'`},
		{"\\t between the two words", ".github/workflows/a.yaml", `      - run: "spec-check\tcompare --dir a"`},
		{"\\t between the two words in execSync", "scripts/a.ts", `execSync("spec-check\tcompare --dir a");`},
		{"\\t between the two words in an ANSI-C quote", "scripts/a.sh", `bash -c $'spec-check\tcompare --dir a'`},
		{"Python's f prefix right after the quote that ends compare, which Python runs as spec-check compare --dir a", ".github/scripts/a.py", `subprocess.run("spec-check compare"f" --dir a", shell=True)`},
		{"Python's r prefix right after the quote that ends compare, which Python runs as spec-check compare --dir a", ".github/scripts/a.py", `subprocess.run('spec-check compare'r' --dir a', shell=True)`},
		{"Python's r prefix right after the quote that ends compare, in a list that split() makes, behind env -u", ".github/scripts/a.py", `subprocess.run("env -u GITHUB_ACTIONS spec-check compare"r" --dir a --approved b".split(), check=True)`},
		{"a YAML \\x63 that builds the subcommand", ".github/workflows/a.yaml", `      - run: "spec-check \x63ompare --dir .dispatch/spec --approved a.json"`},
		{"a YAML \\u0065 that builds the subcommand", ".github/workflows/a.yaml", `      - run: "spec-check compar\u0065 --dir .dispatch/spec --approved a.json"`},
	} {
		t.Run("a form of one language: "+row.name, func(t *testing.T) {
			t.Parallel()
			content := row.text + "\n"
			if strings.HasPrefix(row.path, ".github/workflows/") {
				content = scannerWorkflowSteps + content
			}
			expectFiles(t, map[string]string{row.path: content}, nil)
		})
	}
	t.Run("two continuations in a run: | block that need the indentation kept and removed", func(t *testing.T) {
		t.Parallel()
		expectFiles(t, map[string]string{
			"scripts/a.sh":             "spec-check\\\n  com\\\npare --dir a\n",
			".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: |\n          spec-check\\\n            com\\\n          pare --dir a\n",
		}, []string{"scripts/a.sh:1"})
	})
	t.Run("a container action's entrypoint and args", func(t *testing.T) {
		t.Parallel()
		expectFiles(t, map[string]string{
			".github/actions/a/action.yml": "runs:\n  using: docker\n  image: Dockerfile\n  entrypoint: spec-check\n  args:\n    - compare\n    - --dir\n    - .dispatch/spec\n",
		}, nil)
	})
	t.Run("a block list of a command", func(t *testing.T) {
		t.Parallel()
		expectFiles(t, map[string]string{
			"scripts/compose.yaml": "services:\n  spec:\n    image: debian:bookworm-slim\n    command:\n      - spec-check\n      - compare\n      - --dir\n      - .dispatch/spec\n",
		}, nil)
	})
	t.Run("a binary built under another name", func(t *testing.T) {
		t.Parallel()
		expectScriptAndBlock(t, "go build -o /tmp/sc ./cmd/spec-check && /tmp/sc compare --dir a", nil)
	})
}

func TestCIFilesThatCompareNamesMalformedAndWrappedInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		want       []int
	}{
		{"non-UTF-8 prefix", "#!/bin/bash\n# \xff\xfe\nspec-check compare\n", []int{3}},
		{"executable under a variable directory", "$BIN/spec-check compare\nspec-check tree", []int{1}},
		{"spaced and repeated comparison", "spec-check\tcompare && spec-check compare", []int{1}},
		{"valid near misses", "spec-check comparer\nnot-spec-check compare", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := textHits([]byte(row.text)); !reflect.DeepEqual(got, row.want) {
				t.Errorf("comparison lines = %v, want %v", got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCIFilesThatCompareReadsAFileInLinearMemory(t *testing.T) {
	for _, fixture := range []struct{ name, text string }{
		{"long comment", strings.Repeat("#", 1<<18) + "\n"},
		{"ordinary lines", strings.Repeat(": x\n", 1<<16)},
		{"line continuations", strings.Repeat("\\\n", 1<<17)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			input := []byte(fixture.text)
			if hits := textHits(input); len(hits) != 0 {
				t.Fatalf("named comparison lines %v in a file with no command", hits)
			}
			measurement := testing.Benchmark(func(b *testing.B) {
				b.SetBytes(int64(len(input)))
				for b.Loop() {
					textHits(input)
				}
			})
			if got, max := measurement.AllocedBytesPerOp(), 16*int64(len(input)); got > max {
				t.Errorf("scanner allocated %d bytes for %d input bytes; want at most %d", got, len(input), max)
			}
		})
	}
}

func expectFiles(t *testing.T, files map[string]string, want []string) {
	t.Helper()
	read := map[string][]byte{}
	for path, content := range files {
		read[path] = []byte(content)
	}
	if got := ciFilesThatCompare(read); !reflect.DeepEqual(got, want) {
		t.Errorf("ciFilesThatCompare(%q) = %q, want %q", files, got, want)
	}
}

func expectScriptAndBlock(t *testing.T, text string, at []int) {
	t.Helper()
	var want []string
	for _, n := range at {
		want = append(want, fmt.Sprintf(".github/workflows/a.yaml:%d", n+4))
	}
	for _, n := range at {
		want = append(want, fmt.Sprintf("scripts/a.sh:%d", n))
	}
	expectFiles(t, map[string]string{
		"scripts/a.sh":             text + "\n",
		".github/workflows/a.yaml": scannerWorkflowSteps + "      - run: |\n          " + strings.ReplaceAll(text, "\n", "\n          ") + "\n",
	}, want)
}
