package builds

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

func TestTimeUnitConstructorsBuildTheirTaggedFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"broker", "cipher"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for file, body := range map[string]string{
			"go.mod":  "module example.test/" + name + "\n\ngo 1.27.3\n",
			"main.go": "package main\n\nfunc main() { println(unit()) }\n",
			"unit.go": "//go:build cipher_test_time_unit\n\npackage main\n\nfunc unit() string { return \"" + name + "-test-unit\" }\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	brokerCommand, err := BrokerFor("TestABrokerOutageLongerThanALease/subtest")
	if err != nil {
		t.Fatal(err)
	}
	clientCommand, err := ClientFor("TestABrokerOutageLongerThanALease")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name       string
		commandDir string
		flags, env []string
	}{
		{"broker", brokerCommand.Dir, brokerCommand.Flags, brokerCommand.Env},
		{"cipher", clientCommand.Dir, clientCommand.Flags, clientCommand.Env},
	} {
		binary := filepath.Join(root, row.name+"-binary")
		args := append([]string{"build", "-o", binary}, row.flags...)
		build := exec.Command("go", append(args, ".")...)
		build.Dir = filepath.Join(root, "broker", row.commandDir)
		build.Env = append(row.env, "GOWORK=off")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%s constructor: %v\n%s", row.name, err, out)
		}
		if out, err := exec.Command(binary).CombinedOutput(); err != nil || string(out) != row.name+"-test-unit\n" {
			t.Fatalf("%s compiled fixture: %v, %q", row.name, err, out)
		}
		// Removing the constructor's flag must make the same real build fail: the tagged
		// definition is then unavailable. This rules out a fixture that builds either way.
		control := exec.Command("go", "build", "-o", binary, ".")
		control.Dir, control.Env = build.Dir, build.Env
		if out, err := control.CombinedOutput(); err == nil {
			t.Fatalf("%s built without its required tag: %s", row.name, out)
		}
	}
	if _, err := BrokerFor("TestUnboundOwner"); err == nil {
		t.Fatal("unbound owner accepted")
	}
}
