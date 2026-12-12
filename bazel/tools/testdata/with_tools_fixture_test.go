package withtools

import (
	"flag"
	"os"
	"runtime"
	"testing"
	"time"
)

var wrapperArgument = flag.String("wrapper-argument", "", "argument passed through with-tools.sh")

func TestWrapperContract(t *testing.T) {
	if *wrapperArgument != "argument with spaces" {
		t.Fatalf("argument = %q, want argument with spaces", *wrapperArgument)
	}
	if got := os.Getenv("WRAPPER_VALUE"); got != "environment with spaces" {
		t.Fatalf("WRAPPER_VALUE = %q, want environment with spaces", got)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("WRAPPER_EXPECTED_CWD"); cwd != want {
		t.Fatalf("working directory = %q, want %q", cwd, want)
	}
	if got, want := os.Getenv("XML_OUTPUT_FILE"), os.Getenv("WRAPPER_EXPECTED_XML"); got == "" || got != want {
		t.Fatalf("XML_OUTPUT_FILE = %q, want %q", got, want)
	}
	relative, err := os.ReadFile("relative fixture")
	if err != nil {
		t.Fatal(err)
	}
	if string(relative) != "working directory input\n" {
		t.Fatalf("relative input = %q, want working directory input", relative)
	}

	memory := make([]byte, 32<<20)
	for i := 0; i < len(memory); i += 4096 {
		memory[i] = 1
	}
	release := os.Getenv("WRAPPER_RELEASE")
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(release); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-deadline.C:
			t.Fatal("sampler did not observe the allocated memory before the deadline")
		case <-poll.C:
		}
	}
	runtime.KeepAlive(memory)
}
