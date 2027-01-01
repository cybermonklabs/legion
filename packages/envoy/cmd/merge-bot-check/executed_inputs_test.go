package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeCheckout(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func linkOut(t *testing.T, root, name string, dir bool) {
	t.Helper()
	outside := t.TempDir()
	script := filepath.Join(outside, "outside.sh")
	if dir {
		script = filepath.Join(outside, "x.sh")
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\nbash scripts/outside-only.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := script
	if dir {
		target = outside
	}
	if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(name))); err != nil {
		t.Fatal(err)
	}
}

func runExecuted(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"executed-inputs"}, args...), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestExecutedInputsFollowsWhatThePartCommandRuns(t *testing.T) {
	root := writeCheckout(t, map[string]string{
		"bazel/stage.py": `import json
import helper
import subprocess
from . import rel
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
subprocess.run(f"{ROOT}/scripts/fstring.sh")
subprocess.run("bash scripts/spaced.sh", shell=True)
subprocess.run(["bazel", "run", "//tools/py:tool"])
# A comment that quotes "bazel/commented.sh" runs nothing.
args = ["bash", HERE / "change-base.sh", "--list-blobs"]
table = ".github/data/table.json"
missing = HERE / "gone.sh"
`,
		"bazel/helper.py": "def helper():\n    return 1\n",
		"bazel/change-base.sh": `#!/usr/bin/env bash
here=$(dirname "$0")
echo "bazel/message-only.sh is not run"
bazel run //tools/digest:digest -- "$1"
bash "$here/change-base-archive.sh" "$2"
bash ./dot-sibling.sh
bash /elsewhere/bazel/outside.sh
bash scripts/root-helper.sh
"$(dirname "$0")/subst.sh"
"$BAZEL" run @tools_repo//pkg:tool
bash bazel/link.sh
bash bazel/linkdir/x.sh
# bash bazel/shell-commented.sh
true  # bash bazel/inline-commented.sh
bash bazel/thing.test.sh
cat .github/workflows/ci.yaml .github/data/rows.test.json
cat .github/data/gone.json
`,
		"bazel/change-base-archive.sh": "#!/usr/bin/env bash\ntar -cf \"$1.tar\" \"$1\"\n",
		"bazel/commented.sh":           "#!/bin/sh\n",
		"bazel/message-only.sh":        "#!/bin/sh\n",
		"bazel/unrelated.sh":           "#!/bin/sh\n",
		"dot-sibling.sh":               "#!/bin/sh\n",
		"bazel/outside.sh":             "#!/bin/sh\n",
		"bazel/subst.sh":               "#!/bin/sh\n",
		"scripts/root-helper.sh":       "#!/bin/sh\n",
		"scripts/fstring.sh":           "#!/bin/sh\n",
		"scripts/spaced.sh":            "#!/bin/sh\n",
		"scripts/outside-only.sh":      "#!/bin/sh\n",
		"bazel/rel.py":                 "X = 1\n",
		"bazel/shell-commented.sh":     "#!/bin/sh\n",
		"bazel/inline-commented.sh":    "#!/bin/sh\n",
		"bazel/thing.test.sh":          "#!/bin/sh\n",
		".github/workflows/ci.yaml":    "on: push\n",
		".github/data/rows.test.json":  "{}\n",
		".github/data/table.json":      "{}\n",
	})
	linkOut(t, root, "bazel/link.sh", false)
	linkOut(t, root, "bazel/linkdir", true)
	out := filepath.Join(t.TempDir(), "ci-executed.json")
	code, text := runExecuted(t, "--workspace", root, "--entry", "bazel/stage.py", "--out", out)
	if code != 0 {
		t.Fatalf("executed-inputs exit %d, want 0: %s", code, text)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Files, Data, Tools, Missing []string }
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("ci-executed.json is not JSON: %v\n%s", err, b)
	}
	want := struct{ Files, Data, Tools []string }{
		Files: []string{
			"bazel/change-base-archive.sh", "bazel/change-base.sh", "bazel/helper.py",
			"bazel/link.sh", "bazel/linkdir/x.sh", "bazel/rel.py", "bazel/stage.py", "bazel/subst.sh",
			"dot-sibling.sh", "scripts/fstring.sh", "scripts/root-helper.sh", "scripts/spaced.sh",
		},
		Data:  []string{".github/data/table.json"},
		Tools: []string{"//tools/digest:digest", "//tools/py:tool", "@tools_repo//pkg:tool"},
	}
	if !slices.Equal(got.Files, want.Files) || !slices.Equal(got.Data, want.Data) || !slices.Equal(got.Tools, want.Tools) {
		t.Fatalf("ci-executed.json = %+v, want %+v", got, want)
	}
	for _, name := range []string{"bazel/gone.sh", "gone.sh", ".github/data/gone.json"} {
		if !slices.Contains(got.Missing, name) {
			t.Errorf("Missing %v lacks %s, which a reached file names and the checkout does not hold", got.Missing, name)
		}
	}
	for _, name := range got.Missing {
		if slices.Contains(got.Files, name) || slices.Contains(got.Data, name) {
			t.Errorf("Missing %v holds %s, which the checkout holds", got.Missing, name)
		}
	}

	if _, _, err := executedInputs(out, ""); err == nil || !strings.Contains(err.Error(), "lists tools, and no query names their inputs") {
		t.Fatalf("failed-targets read a file that lists tools with no tools query: err %v", err)
	}
	tools := filepath.Join(t.TempDir(), "tools.txt")
	if err := os.WriteFile(tools, []byte("//tools/digest:main.go\n//tools/digest:BUILD.bazel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared, unfound, err := executedInputs(out, tools)
	if err != nil {
		t.Fatalf("failed-targets cannot read the file executed-inputs wrote: %v", err)
	}
	if !slices.Equal(unfound, got.Missing) {
		t.Errorf("failed-targets read the missing names %v, want %v", unfound, got.Missing)
	}
	for _, name := range append(slices.Clone(want.Files), ".github/data/table.json", "tools/digest/main.go", "tools/digest/BUILD.bazel") {
		if !slices.Contains(shared, name) {
			t.Errorf("failed-targets' shared inputs %v lack %s", shared, name)
		}
	}

	code, text = runExecuted(t, "--workspace", root, "--entry", "bazel/change-base-archive.sh", "--out", out)
	if b, err := os.ReadFile(out); code != 0 || err != nil || string(b) != `{"Files":["bazel/change-base-archive.sh"],"Data":[],"Tools":[],"Missing":[]}`+"\n" {
		t.Fatalf("an entry that runs nothing else: exit %d, %s, file %q (err %v)", code, text, b, err)
	}
}

func TestExecutedInputsRefusesWhatItCannotInventory(t *testing.T) {
	root := writeCheckout(t, map[string]string{"bazel/stage.py": "print(1)\n"})
	linkOut(t, root, "bazel/link.sh", false)
	linkOut(t, root, "bazel/linkdir", true)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"no_entry", []string{"--workspace", root}, 2},
		{"parent_entry", []string{"--workspace", root, "--entry", "../stage.py"}, 2},
		{"absolute_entry", []string{"--workspace", root, "--entry", filepath.Join(root, "bazel/stage.py")}, 2},
		{"unclean_entry", []string{"--workspace", root, "--entry", "bazel/../bazel/stage.py"}, 2},
		{"missing_entry", []string{"--workspace", root, "--entry", "bazel/gone.py"}, 1},
		{"directory_entry", []string{"--workspace", root, "--entry", "bazel"}, 1},
		{"entry_links_out", []string{"--workspace", root, "--entry", "bazel/link.sh"}, 1},
		{"entry_under_a_directory_that_links_out", []string{"--workspace", root, "--entry", "bazel/linkdir/x.sh"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "ci-executed.json")
			code, text := runExecuted(t, append(tc.args, "--out", out)...)
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, text)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("a refused run wrote %s (stat err %v)", out, err)
			}
		})
	}
}

type inventoryFile struct{ Files, Data, Tools []string }

func inventory(t *testing.T, root string, entries ...string) inventoryFile {
	t.Helper()
	out := filepath.Join(t.TempDir(), "ci-executed.json")
	args := []string{"--workspace", root, "--out", out}
	for _, entry := range entries {
		args = append(args, "--entry", entry)
	}
	if code, text := runExecuted(t, args...); code != 0 {
		t.Fatalf("executed-inputs exit %d, want 0: %s", code, text)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got inventoryFile
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("ci-executed.json is not JSON: %v\n%s", err, b)
	}
	return got
}

func TestExecutedInputsFollowsTheScriptALinkRuns(t *testing.T) {
	root := writeCheckout(t, map[string]string{
		"scripts/moved/stage.py": `from pathlib import Path

HERE = Path(__file__).resolve().parent
args = ["bash", HERE / "change-base.sh"]
archive = ["bash", HERE / "change-base-archive.sh"]
`,
		"scripts/moved/change-base.sh":         "#!/bin/sh\n",
		"scripts/moved/change-base-archive.sh": "#!/bin/sh\n",
	})
	if err := os.MkdirAll(filepath.Join(root, "bazel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../scripts/moved/stage.py", filepath.Join(root, "bazel", "stage.py")); err != nil {
		t.Fatal(err)
	}
	got := inventory(t, root, "bazel/stage.py")
	for _, name := range []string{"bazel/stage.py", "scripts/moved/stage.py", "scripts/moved/change-base.sh", "scripts/moved/change-base-archive.sh"} {
		if !slices.Contains(got.Files, name) {
			t.Errorf("Files %v lack %s, which the linked script runs", got.Files, name)
		}
	}
}

func TestExecutedInputsResolvesShellPathsFromTheWorkingDirectory(t *testing.T) {
	root := writeCheckout(t, map[string]string{
		"bazel/steps.sh": `#!/usr/bin/env bash
bash ./root-sibling.sh
bash ./nested/step.sh
bash "$(dirname "$0")/../scripts/moved/sub.sh"
bazel version
run //does-not-exist:phantom
`,
		"root-sibling.sh":       "#!/bin/sh\n",
		"bazel/root-sibling.sh": "#!/bin/sh\nbazel run //does-not-exist:decoy\n",
		"nested/step.sh":        "#!/bin/sh\n",
		"scripts/moved/sub.sh":  "#!/bin/sh\n",
	})
	got := inventory(t, root, "bazel/steps.sh")
	for _, name := range []string{"bazel/steps.sh", "root-sibling.sh", "nested/step.sh", "scripts/moved/sub.sh"} {
		if !slices.Contains(got.Files, name) {
			t.Errorf("Files %v lack %s, which the script runs from the checkout's root", got.Files, name)
		}
	}
	if slices.Contains(got.Files, "bazel/root-sibling.sh") {
		t.Errorf("Files %v hold bazel/root-sibling.sh: ./root-sibling.sh runs from the checkout's root", got.Files)
	}
	if len(got.Tools) != 0 {
		t.Errorf("Tools = %v: a shell function call run //x:y on a line after bazel version is no bazel run, and the unrun bazel/root-sibling.sh adds none", got.Tools)
	}
}

func TestExecutedInputsResolvesALinkBeforeItsParentStep(t *testing.T) {
	root := writeCheckout(t, map[string]string{
		"scripts/stage-change-base.py": `from pathlib import Path

HERE = Path(__file__).resolve().parent
args = ["bash", HERE / "change-base.sh"]
archive = ["bash", HERE / "change-base-archive.sh"]
`,
		"scripts/change-base.sh":         "#!/bin/sh\n",
		"scripts/change-base-archive.sh": "#!/bin/sh\n",
		"scripts/nested/keep":            "",
		"links/stage-change-base.py":     "print('a decoy at the path a lexical .. would reach')\n",
	})
	for name, target := range map[string]string{
		"links/alias":                "../scripts/nested",
		"bazel/stage-change-base.py": "../links/alias/../stage-change-base.py",
	} {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Fatal(err)
		}
	}
	got := inventory(t, root, "bazel/stage-change-base.py")
	for _, name := range []string{"bazel/stage-change-base.py", "scripts/stage-change-base.py", "scripts/change-base.sh", "scripts/change-base-archive.sh"} {
		if !slices.Contains(got.Files, name) {
			t.Errorf("Files %v lack %s, which the command runs through links/alias", got.Files, name)
		}
	}
	if slices.Contains(got.Files, "links/stage-change-base.py") {
		t.Errorf("Files %v hold links/stage-change-base.py, which no link names once links/alias resolves", got.Files)
	}
}

type executedLookups struct {
	root  *os.Root
	limit int
	calls []string
}

func (l *executedLookups) record(op, name string) error {
	l.calls = append(l.calls, op+" "+name)
	if l.limit > 0 && len(l.calls) > l.limit {
		return fmt.Errorf("more than %d lookups", l.limit)
	}
	return nil
}

func (l *executedLookups) Lstat(name string) (fs.FileInfo, error) {
	if err := l.record("Lstat", name); err != nil {
		return nil, err
	}
	return l.root.Lstat(name)
}

func (l *executedLookups) Readlink(name string) (string, error) {
	if err := l.record("Readlink", name); err != nil {
		return "", err
	}
	return l.root.Readlink(name)
}

func (l *executedLookups) ReadFile(name string) ([]byte, error) {
	if err := l.record("ReadFile", name); err != nil {
		return nil, err
	}
	return l.root.ReadFile(name)
}

// An entry, a script or a .github data file reaches the checkout one link at a time: no lookup
// names a path whose parent is a link, which a runtime whose rooted lookups follow a link out of
// the workspace (gVisor's) would follow. The test records each lookup the command makes, so it
// fails on any kernel. A link out of the workspace is still named in the inventory and refused as
// an entry, a link inside it is still followed, and an ordinary file is still read.
func TestExecutedInputsLooksUpNoNamePastALink(t *testing.T) {
	t.Parallel()
	root := writeCheckout(t, map[string]string{
		"bazel/stage.sh":            "#!/bin/sh\nbash bazel/linkdir/x.sh\nbash bazel/indir/inside.sh\ncat .github/ext/rows.json\nbash scripts/plain.sh\n",
		"scripts/inside.sh":         "#!/bin/sh\n",
		"scripts/plain.sh":          "#!/bin/sh\n",
		".github/workflows/ci.yaml": "on: push\n",
	})
	linkOut(t, root, "bazel/linkdir", true)
	linkOut(t, root, ".github/ext", true)
	if err := os.Symlink("../scripts", filepath.Join(root, "bazel", "indir")); err != nil {
		t.Fatal(err)
	}
	pastLink := func(name string) string {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
				return dir
			}
		}
		return ""
	}
	if got := pastLink("bazel/linkdir/x.sh"); got != "bazel/linkdir" {
		t.Fatalf("control: bazel/linkdir/x.sh is past the link %q, want bazel/linkdir", got)
	}
	for _, tc := range []struct {
		name, entry string
		files, data []string
		refused     bool
	}{
		{"an entry under a directory that links out", "bazel/linkdir/x.sh", nil, nil, true},
		{"scripts and data under links", "bazel/stage.sh",
			[]string{"bazel/indir/inside.sh", "bazel/linkdir/x.sh", "bazel/stage.sh", "scripts/inside.sh", "scripts/plain.sh"}, []string{".github/ext/rows.json"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close() }()
			lookups := &executedLookups{root: r}
			got, err := executedInventoryOf(lookups, []string{tc.entry})
			if (err != nil) != tc.refused || !tc.refused && (!slices.Equal(got.Files, tc.files) || !slices.Equal(got.Data, tc.data)) {
				t.Fatalf("inventory %+v, err %v; want Files %v, Data %v, refused %t", got, err, tc.files, tc.data, tc.refused)
			}
			if !tc.refused && !slices.Contains(lookups.calls, "ReadFile scripts/plain.sh") {
				t.Fatalf("control: lookups %q never read the ordinary scripts/plain.sh", lookups.calls)
			}
			for _, call := range lookups.calls {
				_, name, _ := strings.Cut(call, " ")
				if link := pastLink(name); link != "" {
					t.Errorf("%s goes past the link %s", call, link)
				}
			}
		})
	}
}

// A name the system cannot reach is missing, as the system finds it: a name below a regular file,
// also through a link to one, and a link whose target passes through a regular file (plain/../x).
// Such a name is left out where a script names it and refused as an entry, and the rest of the
// inventory is still written. Two links to their own directory, which a script names together,
// cannot make the scan go on: a file is read once for each resolved directory and extension it is
// reached with. An entry that is an absolute link is refused with the link's name, also when its
// target is inside the checkout.
func TestExecutedInputsSkipsWhatTheSystemCannotReach(t *testing.T) {
	t.Parallel()
	root := writeCheckout(t, map[string]string{
		"bazel/below.sh":          "#!/bin/sh\nbash scripts/plain.sh/inner.sh\nbash bazel/filelink/inner.sh\ncat .github/plain.json/rows.json\nbash scripts/plain.sh\n",
		"bazel/calls-through.sh":  "#!/bin/sh\nbash bazel/through.sh\nbash scripts/plain.sh\n",
		"bazel/loop.sh":           "#!/bin/sh\nbash a/loop.sh b/loop.sh\n",
		"bazel/plain":             "not a directory\n",
		"bazel/payload.sh":        "#!/bin/sh\nbash scripts/payload-only.sh\n",
		"scripts/plain.sh":        "#!/bin/sh\n",
		"scripts/payload-only.sh": "#!/bin/sh\n",
		".github/plain.json":      "{}\n",
	})
	for name, target := range map[string]string{
		"bazel/filelink":   "../scripts/plain.sh",
		"bazel/through.sh": "plain/../payload.sh",
		"bazel/a":          ".",
		"bazel/b":          ".",
		"bazel/abs.sh":     filepath.Join(root, "bazel", "payload.sh"),
	} {
		if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, entry string
		files       []string
		refused     string
	}{
		{"names below a regular file", "bazel/below.sh", []string{"bazel/below.sh", "scripts/plain.sh"}, ""},
		{"a script link through a regular file", "bazel/calls-through.sh", []string{"bazel/calls-through.sh", "scripts/plain.sh"}, ""},
		{"an entry link through a regular file", "bazel/through.sh", nil, "not a directory"},
		{"two links to their own directory", "bazel/loop.sh", []string{"bazel/a/loop.sh", "bazel/b/loop.sh", "bazel/loop.sh"}, ""},
		{"an absolute link inside the checkout", "bazel/abs.sh", nil, "bazel/abs.sh is an absolute link"},
		{"control: the file the links name", "bazel/payload.sh", []string{"bazel/payload.sh", "scripts/payload-only.sh"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close() }()
			lookups := &executedLookups{root: r, limit: 1000}
			got, err := executedInventoryOf(lookups, []string{tc.entry})
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("inventory %+v, err %v; want a refusal that says %q", got, err, tc.refused)
				}
				return
			}
			if err != nil || !slices.Equal(got.Files, tc.files) || len(got.Data) != 0 {
				t.Fatalf("inventory %+v, err %v; want Files %v and no data", got, err, tc.files)
			}
		})
	}
}

// A file reached through a directory link is read from where the link leads: its relative names
// are joined to the resolved directory of the name, as the system joins ../ there, and also to the
// directory as the name spells it. A program that shortens ../ by its text (Python's
// os.path.abspath and os.path.normpath) opens a name there, and a link into a testdata directory
// must not make the names below it test files. A Python file reached by a .sh name or a name with
// no extension is read as shell for that name and as Python for its own name. Reading a file once
// per resolved directory and extension must not lose a name that a read from each name finds.
func TestExecutedInputsFollowsAScriptFromWhereItsLinkLeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, entry, link, target string
		files                     map[string]string
		want                      []string
	}{
		{"a directory link and a parent step", "bazel/stage.sh", "bazel/shared", "../scripts", map[string]string{
			"bazel/stage.sh": "#!/bin/sh\nbash bazel/shared/run.sh\n",
			"scripts/run.sh": "#!/bin/sh\n. \"$(dirname \"$0\")/../lib/common.sh\"\n",
			"lib/common.sh":  "#!/bin/sh\n",
		}, []string{"bazel/shared/run.sh", "bazel/stage.sh", "lib/common.sh", "scripts/run.sh"}},
		{"a shell name for a Python file beside it", "bazel/stage.sh", "bazel/run.sh", "run.py", map[string]string{
			"bazel/stage.sh":  "#!/bin/sh\nbazel/run.sh\n",
			"bazel/run.py":    "import helper\n",
			"bazel/helper.py": "X = 1\n",
		}, []string{"bazel/helper.py", "bazel/run.py", "bazel/run.sh", "bazel/stage.sh"}},
		{"an entry with no extension for a Python file beside it", "bazel/run", "bazel/run", "run.py", map[string]string{
			"bazel/run.py":    "import helper\n",
			"bazel/helper.py": "X = 1\n",
		}, []string{"bazel/helper.py", "bazel/run", "bazel/run.py"}},
		{"a program that shortens ../ by its text", "bazel/stage.sh", "bazel/shared", "../scripts", map[string]string{
			"bazel/stage.sh": "#!/bin/sh\npython3 bazel/shared/run.py\n",
			"scripts/run.py": "import os\n\nHERE = os.path.dirname(os.path.abspath(__file__))\nargs = [\"bash\", os.path.normpath(os.path.join(HERE, \"../lib/x.sh\"))]\n",
			"bazel/lib/x.sh": "#!/bin/sh\n",
		}, []string{"bazel/lib/x.sh", "bazel/shared/run.py", "bazel/stage.sh", "scripts/run.py"}},
		{"a directory link into testdata", "bazel/stage.sh", "bazel/tools", "../packages/x/testdata/tools", map[string]string{
			"bazel/stage.sh":                          "#!/bin/sh\nbash bazel/tools/run.sh\n",
			"packages/x/testdata/tools/run.sh":        "#!/bin/sh\nbash \"$(dirname \"$0\")/lib/helper.sh\"\n",
			"packages/x/testdata/tools/lib/helper.sh": "#!/bin/sh\n",
		}, []string{"bazel/stage.sh", "bazel/tools/lib/helper.sh", "bazel/tools/run.sh", "packages/x/testdata/tools/lib/helper.sh", "packages/x/testdata/tools/run.sh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := writeCheckout(t, tc.files)
			if err := os.Symlink(tc.target, filepath.Join(root, filepath.FromSlash(tc.link))); err != nil {
				t.Fatal(err)
			}
			if got := inventory(t, root, tc.entry); !slices.Equal(got.Files, tc.want) {
				t.Fatalf("Files %v, want %v", got.Files, tc.want)
			}
		})
	}
}
