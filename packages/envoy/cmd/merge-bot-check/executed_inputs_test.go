package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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

func linkOut(t *testing.T, root, name string) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "outside.sh")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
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
from pathlib import Path

HERE = Path(__file__).resolve().parent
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
`,
		"bazel/change-base-archive.sh": "#!/usr/bin/env bash\ntar -cf \"$1.tar\" \"$1\"\n",
		"bazel/commented.sh":           "#!/bin/sh\n",
		"bazel/message-only.sh":        "#!/bin/sh\n",
		"bazel/unrelated.sh":           "#!/bin/sh\n",
		"bazel/dot-sibling.sh":         "#!/bin/sh\n",
		"bazel/outside.sh":             "#!/bin/sh\n",
		"bazel/subst.sh":               "#!/bin/sh\n",
		"scripts/root-helper.sh":       "#!/bin/sh\n",
		".github/data/table.json":      "{}\n",
	})
	linkOut(t, root, "bazel/link.sh")
	out := filepath.Join(t.TempDir(), "ci-executed.json")
	code, text := runExecuted(t, "--workspace", root, "--entry", "bazel/stage.py", "--out", out)
	if code != 0 {
		t.Fatalf("executed-inputs exit %d, want 0: %s", code, text)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Files, Data, Tools []string }
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("ci-executed.json is not JSON: %v\n%s", err, b)
	}
	want := struct{ Files, Data, Tools []string }{
		Files: []string{
			"bazel/change-base-archive.sh", "bazel/change-base.sh", "bazel/dot-sibling.sh", "bazel/helper.py",
			"bazel/link.sh", "bazel/stage.py", "bazel/subst.sh", "scripts/root-helper.sh",
		},
		Data:  []string{".github/data/table.json"},
		Tools: []string{"//tools/digest:digest", "@tools_repo//pkg:tool"},
	}
	if !slices.Equal(got.Files, want.Files) || !slices.Equal(got.Data, want.Data) || !slices.Equal(got.Tools, want.Tools) {
		t.Fatalf("ci-executed.json = %+v, want %+v", got, want)
	}

	if _, err := executedInputs(out, ""); err == nil || !strings.Contains(err.Error(), "lists tools, and no query names their inputs") {
		t.Fatalf("failed-targets read a file that lists tools with no tools query: err %v", err)
	}
	tools := filepath.Join(t.TempDir(), "tools.txt")
	if err := os.WriteFile(tools, []byte("//tools/digest:main.go\n//tools/digest:BUILD.bazel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared, err := executedInputs(out, tools)
	if err != nil {
		t.Fatalf("failed-targets cannot read the file executed-inputs wrote: %v", err)
	}
	for _, name := range append(slices.Clone(want.Files), ".github/data/table.json", "tools/digest/main.go", "tools/digest/BUILD.bazel") {
		if !slices.Contains(shared, name) {
			t.Errorf("failed-targets' shared inputs %v lack %s", shared, name)
		}
	}

	code, text = runExecuted(t, "--workspace", root, "--entry", "bazel/change-base-archive.sh", "--out", out)
	if b, err := os.ReadFile(out); code != 0 || err != nil || string(b) != `{"Files":["bazel/change-base-archive.sh"],"Data":[],"Tools":[]}`+"\n" {
		t.Fatalf("an entry that runs nothing else: exit %d, %s, file %q (err %v)", code, text, b, err)
	}
}

func TestExecutedInputsRefusesWhatItCannotInventory(t *testing.T) {
	root := writeCheckout(t, map[string]string{"bazel/stage.py": "print(1)\n"})
	linkOut(t, root, "bazel/link.sh")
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
