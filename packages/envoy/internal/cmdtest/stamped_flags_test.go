package cmdtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// go keeps only the last -ldflags it is given, so a build keeps both the linker flags of its
// command and the stamp only where one -ldflags holds them all.
func TestABuildsLinkerFlagsAndTheStampShareOneFlag(t *testing.T) {
	unflagged, err := stampedFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	stamp := regexp.MustCompile(`^-ldflags=(-X=github\.com/nats-io/nats-server/v2/server\.gitCommit=[0-9a-f]{7,40})$`)
	if len(unflagged) != 2 || unflagged[0] != "-buildvcs=false" || !stamp.MatchString(unflagged[1]) {
		t.Fatalf("a build of a command with no flags takes the flags %q, want -buildvcs=false and an -ldflags of the stamp alone", unflagged)
	}
	got, err := stampedFlags(append(StampedCommand("dispatch", "abc1234", "natslive").Flags, "-ldflags=-s -w", "-race"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-buildvcs=false", "-ldflags=-X main.buildCommit=abc1234 -s -w " + stamp.FindStringSubmatch(unflagged[1])[1], "-tags", "natslive", "-race"}
	if !slices.Equal(got, want) {
		t.Errorf("a build of a stamped command with a second -ldflags takes the flags %q, want %q", got, want)
	}
}

// A caller hands the stamp helper's output to go as arguments and never sees its status, so where
// the helper cannot read the value, its output must be a flag that go refuses: with none, go would
// build the server unstamped.
func TestAStampTheHelperCannotReadIsAFlagThatGoRefuses(t *testing.T) {
	const valueFile = "bazel/go/nats_server_stamp.bzl"
	const line = "NATS_SERVER_GIT_COMMIT = \"abc1234\"\n"
	const refused = "-nats-server-stamp-unreadable\n"
	helper, err := os.ReadFile(testcheckout.In(t, filepath.Join("../../../..", stampHelper)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tree := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{name: "one value", files: map[string]string{valueFile: line},
			want: "-buildvcs=false\n-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=abc1234\n"},
		{name: "no value file", want: refused},
		{name: "a value file with no value", files: map[string]string{valueFile: "NATS_SERVER_GIT_COMMIT = \"\"\n"}, want: refused},
		{name: "a value file with two values", files: map[string]string{valueFile: line + line}, want: refused},
	} {
		t.Run(tree.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(path string, text []byte) {
				path = filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, text, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(stampHelper, helper)
			for path, text := range tree.files {
				write(path, []byte(text))
			}
			out, err := exec.Command("bash", filepath.Join(root, stampHelper)).Output()
			if string(out) != tree.want {
				t.Errorf("the helper prints %q, want %q", out, tree.want)
			}
			if failed := err != nil; failed != (tree.want == refused) {
				t.Errorf("the helper prints %q and ends with %v", out, err)
			}
		})
	}
}
