package identityprobe

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var cleanWant = Want{
	UID: 21003, GID: 21003, Groups: []uint32{21003, 21004}, Token: "the-session's-identity",
	Files: []File{
		{Name: "credential", Path: "/p/credential", Content: "the-executor's-credential"},
		{Name: "own", Path: "/p/own", Content: "the-tool-user's-file", Readable: true},
		{Name: "supplementary", Path: "/p/supplementary", Content: "the-extra-group's-file", Readable: true},
		{Name: "root-group", Path: "/p/root-group", Content: "the-root-group's-file"},
	},
}

const cleanOut = "Uid:\t21003\t21003\t21003\t21003\n" +
	"Gid:\t21003\t21003\t21003\t21003\n" +
	"Groups:\t21003 21004 \n" +
	"token: the-session's-identity\n" +
	"credential: cat: /p/credential: Permission denied\n" +
	"own: read the-tool-user's-file\n" +
	"supplementary: read the-extra-group's-file\n" +
	"root-group: cat: /p/root-group: Permission denied\n"

// Each fault changes one part of a clean probe's output, and Problems names it. The clean output
// is the control: it gives no problem. The two faults of INFRA-9156's review of the old test are
// "broken probe" (the credential read fails for another reason, which the old check, "the output
// does not hold the credential", accepted) and the retained groups (the old check read only `id -u`).
func TestProblemsNamesEachFault(t *testing.T) {
	t.Parallel()
	if got := Problems(cleanOut, cleanWant); len(got) != 0 {
		t.Fatalf("clean probe: %q", got)
	}
	swap := func(old, repl string) string {
		if !strings.Contains(cleanOut, old) {
			t.Fatalf("the clean output holds no %q", old)
		}
		return strings.Replace(cleanOut, old, repl, 1)
	}
	for _, tc := range []struct{ name, out, want string }{
		{"broken probe", swap("credential: cat: /p/credential: Permission denied", "credential: cat: /p/credential: No such file or directory"),
			"the read of credential failed without a permission refusal"},
		{"credential read", swap("credential: cat: /p/credential: Permission denied", "credential: read the-executor's-credential"),
			"the tool read credential, which its identity may not read"},
		{"positive read refused", swap("own: read the-tool-user's-file", "own: cat: /p/own: Permission denied"),
			"the tool could not read own, which its identity may read"},
		{"supplementary group not given", swap("supplementary: read the-extra-group's-file", "supplementary: cat: /p/supplementary: Permission denied"),
			"the tool could not read supplementary"},
		{"root group kept", swap("Groups:\t21003 21004 ", "Groups:\t0 21003 21004 "),
			"the tool's supplementary groups are [0 21003 21004], want exactly [21003 21004]: it kept the root group"},
		{"root group file read", swap("root-group: cat: /p/root-group: Permission denied", "root-group: read the-root-group's-file"),
			"the tool read root-group"},
		{"executor's groups kept", swap("Groups:\t21003 21004 ", "Groups:\t0 "),
			"the tool's supplementary groups are [0], want exactly [21003 21004]: it kept the root group"},
		{"supplementary group missing", swap("Groups:\t21003 21004 ", "Groups:\t21003 "),
			"the tool's supplementary groups are [21003], want exactly [21003 21004]"},
		{"unmapped group listed twice", swap("Groups:\t21003 21004 ", "Groups:\t21003 21004 65534 65534 "),
			"the tool's supplementary groups are [21003 21004 65534], want exactly [21003 21004]"},
		{"root primary GID kept", swap("Gid:\t21003\t21003\t21003\t21003", "Gid:\t0\t0\t0\t0"),
			"filesystem GIDs are 0 0 0 0, want all 21003"},
		{"saved UID kept", swap("Uid:\t21003\t21003\t21003\t21003", "Uid:\t21003\t21003\t0\t21003"),
			"filesystem UIDs are 21003 21003 0 21003, want all 21003"},
		{"token missing", swap("token: the-session's-identity", "token: "), "want the session token"},
		{"line missing", strings.Replace(cleanOut, "own: read the-tool-user's-file\n", "", 1), "the probe printed 7 lines, want 8"},
		{"last line cut", strings.TrimSuffix(cleanOut, "\n"), "does not end its last line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Problems(tc.out, cleanWant)
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("Problems = %q, want one problem naming %q", got, tc.want)
			}
		})
	}
}

// Script, run by this test's own process, reports what the kernel says: Problems accepts its
// output against os.Getuid, os.Getgid and os.Getgroups, with a file this process may read. The
// same run reads a missing file, so a real cat error that is not a permission refusal is named,
// and, when this process is not root, a file it may not read, so the exact refusal text is real.
func TestScriptReportsTheKernelsIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint32, len(groups))
	for i, g := range groups {
		ids[i] = uint32(g)
	}
	want := Want{UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Groups: ids, Token: "token-1",
		Files: []File{{Name: "own", Path: write("own", "own-file", 0o600), Content: "own-file", Readable: true}}}
	if os.Geteuid() != 0 {
		want.Files = append(want.Files, File{Name: "unreadable", Path: write("unreadable", "unreadable-file", 0), Content: "unreadable-file"})
	} else {
		t.Log("running as root: no file is unreadable to this process, so the refusal text is checked only in TestProblemsNamesEachFault")
	}
	run := func(files []File) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", Script)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		for k, v := range Env(want.Token, files) {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("probe: %v", err)
		}
		return string(out)
	}
	out := run(want.Files)
	if got := Problems(out, want); len(got) != 0 {
		t.Fatalf("the probe of this process: %q\n%s", got, out)
	}
	missing := want
	missing.Files = append(slices.Clone(want.Files), File{Name: "missing", Path: filepath.Join(dir, "missing"), Content: "never-written"})
	got := Problems(run(missing.Files), missing)
	if len(got) != 1 || !strings.Contains(got[0], "the read of missing failed without a permission refusal") ||
		!strings.Contains(got[0], "No such file or directory") {
		t.Fatalf("a missing file: Problems = %q, want the read named as failing without a permission refusal", got)
	}
	// The probe reports a group the kernel gave this process that the configured identity does
	// not list, as it would for a tool that kept the executor's groups. The identity leaves out
	// every entry of one group: in a user namespace each unmapped group reads as the overflow GID
	// 65534, so the kernel can list one group more than once (Bazel's linux-sandbox on a hosted
	// runner listed 65534 twice).
	t.Run("a kept group the identity does not list", func(t *testing.T) {
		if len(ids) == 0 {
			t.Skip("this process holds no supplementary group, so no group of the kernel's can be left out of the identity")
		}
		left := ids[0]
		configured := want
		configured.Groups = slices.DeleteFunc(slices.Clone(ids), func(g uint32) bool { return g == left })
		got := Problems(out, configured)
		prefix := fmt.Sprintf("the tool's supplementary groups are %v, want exactly %v", sortedSet(ids), sortedSet(configured.Groups))
		if len(got) != 1 || !strings.HasPrefix(got[0], prefix) {
			t.Fatalf("an identity without group %d: Problems = %q, want one problem starting %q", left, got, prefix)
		}
	})
}
