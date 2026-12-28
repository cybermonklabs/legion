// Planted test package for the emulated rules_go test main. Scenarios by environment:
//
//	PLANT_REEXEC=1        TestMain hands its whole run to a re-executed copy of the binary, as the
//	                      launcher's does, and exits with the copy's status.
//	PLANT_CHILD_SLEEP=d   TestChildSleep sleeps d in the re-executed copy only.
//	PLANT_HELPER_SPAWN=1  TestHelperSpawn starts the binary as a helper during the run, with the
//	                      run's stdout, and the helper runs TestHelperBody.
package plant

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("PLANT_REEXEC") == "1" && os.Getenv("PLANT_CHILD") == "" {
		exe, err := os.Executable()
		if err != nil {
			panic(err)
		}
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "PLANT_CHILD=1")
		if err := cmd.Run(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				os.Exit(exit.ExitCode())
			}
			panic(err)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestFast(t *testing.T) {}

func TestChildSleep(t *testing.T) {
	if os.Getenv("PLANT_CHILD") != "1" || os.Getenv("PLANT_CHILD_SLEEP") == "" {
		return
	}
	d, err := time.ParseDuration(os.Getenv("PLANT_CHILD_SLEEP"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
}

func TestHelperSpawn(t *testing.T) {
	if os.Getenv("PLANT_HELPER_SPAWN") != "1" || os.Getenv("PLANT_HELPER") == "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperBody$")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "PLANT_HELPER=1")
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper: %v", err)
	}
}

func TestHelperBody(t *testing.T) {
	if os.Getenv("PLANT_HELPER") != "1" {
		t.Skip("runs only as the helper")
	}
}
