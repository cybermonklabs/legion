package alonetest

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const measuredPrefix = "measured alone: "

func Child(env string) bool { return os.Getenv(env) != "" }

func Run(t *testing.T, env string, want int) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), env+"=1")
	output, err := child.CombinedOutput()
	t.Logf("the run of this test alone:\n%s", output)
	if err != nil {
		t.Fatalf("the run of this test alone failed: %v", err)
	}
	if measured := strings.Count(string(output), measuredPrefix); measured != want {
		t.Fatalf("the run of this test alone reported %d measurements; want %d", measured, want)
	}
}

func Measured(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Log(measuredPrefix + fmt.Sprintf(format, args...))
}
