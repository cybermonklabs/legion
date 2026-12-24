package enginefault

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestFaultProcess(t *testing.T) {
	switch os.Getenv("LEGION_ENGINEFAULT_TEST_CALL") {
	case "":
		return
	case "after-intent":
		Crash(AfterIntent)
	case "after-receipt":
		Crash(AfterReceipt)
	case "controls":
		fmt.Printf("receipt=%t\n", SkipReceiptEpoch())
	default:
		t.Fatal("unknown subprocess call")
	}
	fmt.Println("hook returned")
}

func checkFaultProcess(t *testing.T, call, point string, wantExit int, wantOutput string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestFaultProcess$")
	cmd.Env = append(os.Environ(),
		"LEGION_ENGINEFAULT_TEST_CALL="+call,
		"LEGION_ENGINEFAULT_POINT="+point,
	)
	out, err := cmd.CombinedOutput()
	exit := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("start fault subprocess: %v", err)
		}
		exit = exitErr.ExitCode()
	}
	if exit != wantExit || !strings.Contains(string(out), wantOutput) || wantExit != 0 && strings.Contains(string(out), "hook returned") {
		t.Fatalf("fault subprocess (%s, %s): exit %d, output %q; want exit %d and %q", call, point, exit, out, wantExit, wantOutput)
	}
}
