package wrapperfixture

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var receivedArgs []string

func init() {
	flag.Func("fixture-arg", "one fixture argument", func(value string) error {
		receivedArgs = append(receivedArgs, value)
		return nil
	})
}

func TestWrappedGoContract(t *testing.T) {
	wantArgs := []string{"once", "two words", "literal-[*]"}
	if !reflect.DeepEqual(receivedArgs, wantArgs) || len(flag.Args()) != 0 {
		t.Fatalf("argument vector: got %q and trailing %q, want %q", receivedArgs, flag.Args(), wantArgs)
	}
	for name, want := range map[string]string{
		"FIXTURE_ORIGINAL": "original environment value",
		"FIXTURE_INHERITED": "inherited environment value",
	} {
		if got := os.Getenv(name); got != want {
			t.Fatalf("environment %s: got %q, want %q", name, got, want)
		}
	}
	if got := strings.TrimLeft(os.Getenv("TEST_TARGET"), "@"); got != os.Getenv("FIXTURE_PUBLIC_LABEL") {
		t.Fatalf("public test label: got %q, want %q", got, os.Getenv("FIXTURE_PUBLIC_LABEL"))
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(cwd), "/.github/scratch/infra8857/wrapper-fixture/go") {
		t.Fatalf("package working directory: %q", cwd)
	}
	data, err := os.ReadFile("testdata/message.txt")
	if err != nil || string(data) != "declared fixture data\n" {
		t.Fatalf("declared package data: %q, %v", data, err)
	}
	poison := os.Getenv("FIXTURE_POISON_DIR")
	if poison == "" || !strings.Contains(":"+os.Getenv("PATH")+":", ":"+poison+":") {
		t.Fatal("poisoned host PATH was not supplied")
	}
	for _, tool := range []struct {
		name string
		variable string
		args []string
		prefix string
	}{
		{"go", "FIXTURE_GO", []string{"version"}, "go version go"},
		{"bun", "FIXTURE_BUN", []string{"--version"}, ""},
		{"psql", "FIXTURE_PSQL", []string{"--version"}, "psql (PostgreSQL) 18"},
	} {
		selected, err := exec.LookPath(tool.name)
		if err != nil {
			t.Fatal(err)
		}
		declared := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv(tool.variable))
		selectedInfo, err := os.Stat(selected)
		if err != nil {
			t.Fatal(err)
		}
		declaredInfo, err := os.Stat(declared)
		if err != nil || !os.SameFile(selectedInfo, declaredInfo) {
			t.Fatalf("%s selected %q instead of declared %q: %v", tool.name, selected, declared, err)
		}
		output, err := exec.Command(tool.name, tool.args...).CombinedOutput()
		if err != nil || strings.TrimSpace(string(output)) == "" || !strings.HasPrefix(string(output), tool.prefix) {
			t.Fatalf("declared %s execution: %q, %v", tool.name, output, err)
		}
		t.Logf("declared %s selected=%s version=%s", tool.name, selected, strings.TrimSpace(string(output)))
	}
	goBinary, err := filepath.EvalSymlinks(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("FIXTURE_GO")))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := os.Getenv("GOROOT"), filepath.Dir(filepath.Dir(goBinary)); got != want {
		t.Fatalf("declared GOROOT: got %q, want %q", got, want)
	}
	fmt.Printf("WRAPPER_FIXTURE_GO_OK label=%s\n", os.Getenv("TEST_TARGET"))
}
