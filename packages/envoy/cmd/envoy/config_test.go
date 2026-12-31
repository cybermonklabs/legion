package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestConfigScripts(t *testing.T) {
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Dir:  filepath.Join("testdata", "config"),
				Cmds: map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
			})
		})
	}
}

func exitsCommand(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use exits CODE PROGRAM [ARGS...]")
	}
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	err = ts.Exec(args[1], args[2:]...)
	got := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		got = exit.ExitCode()
	case err != nil:
		ts.Fatalf("%s did not run: %v", args[1], err)
	}
	if got != want {
		ts.Fatalf("%s exited %d, want %d", args[1], got, want)
	}
}
