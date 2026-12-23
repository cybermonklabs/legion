package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testMainEnv = "LEGION_HARNESS_TEST_MAIN"
const treeGolden = "testdata/tree.golden"

func TestMain(m *testing.M) {
	if os.Getenv(testMainEnv) == "1" {
		main()
		return
	}
	os.Exit(testpg.Main("legion_harness_test", func() int { return testwait.Run(m) }))
}

func harnessExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func legionRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, err bytes.Buffer
	code := run(context.Background(), args, strings.NewReader(""), &out, &err)
	return code, out.String(), err.String()
}

func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func treeOf(root *cobra.Command) string {
	var out strings.Builder
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		out.WriteString(cmd.CommandPath())
		cmd.Flags().VisitAll(func(f *pflag.Flag) { out.WriteString("\t--" + f.Name + " " + f.Value.Type()) })
		out.WriteByte('\n')
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
	return out.String()
}

func TestHarnessTreeGolden(t *testing.T) {
	t.Parallel()
	root := newHarnessRoot(&bytes.Buffer{}, &bytes.Buffer{})
	want, err := os.ReadFile(treeGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got := treeOf(root.Commands()[0]); got != string(want) {
		t.Fatalf("harness command tree changed:\n--- got\n%s--- want\n%s", got, want)
	}
}
