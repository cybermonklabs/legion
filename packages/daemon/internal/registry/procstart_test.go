package registry

import (
	"os"
	"testing"
)

func TestProcessStartOfThisProcessIsStable(t *testing.T) {
	first, err := ProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second {
		t.Fatalf("process starts: %q, %q", first, second)
	}
}

func TestAliveComparesTheProcessStart(t *testing.T) {
	pid := os.Getpid()
	start, err := ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(Entry{PID: pid, ProcessStart: start}) {
		t.Fatal("matching live process is not alive")
	}
	if Alive(Entry{PID: pid, ProcessStart: start + "-wrong"}) {
		t.Fatal("reused pid is reported alive")
	}
}
