package reexec

import (
	"os"
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/testwait"
)

const roleEnv = "CASE_CAP_REEXEC_ROLE"

func TestMain(m *testing.M) {
	if os.Getenv(roleEnv) != "" {
		if os.Getenv(roleEnv) != "helper" {
			testwait.SkipChildTests("TestHelperBody")
		}
		os.Exit(testwait.Run(m))
	}
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	run := exec.Command(exe, os.Args[1:]...)
	run.Stdout, run.Stderr = os.Stdout, os.Stderr
	run.Env = append(os.Environ(), roleEnv+"=run")
	if err := run.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			os.Exit(exit.ExitCode())
		}
		panic(err)
	}
	os.Exit(0)
}

func TestRunsInTheReexecutedCopy(t *testing.T) {
	if got := os.Getenv(roleEnv); got != "run" {
		t.Fatalf("%s=%q, want run", roleEnv, got)
	}
}

func TestHelperSharesTheRunsOutput(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(exe, "-test.run=^TestHelperBody$")
	helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
	helper.Env = append(os.Environ(), roleEnv+"=helper")
	if err := helper.Run(); err != nil {
		t.Fatalf("helper: %v", err)
	}
}

func TestHelperBody(t *testing.T) {
	if os.Getenv(roleEnv) != "helper" {
		t.Skip("runs only as the helper")
	}
}
