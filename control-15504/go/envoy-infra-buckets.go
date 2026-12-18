package buckets

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestControl15504(t *testing.T) {
	if os.Getenv("CTL_PARENT") == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	out, err := exec.Command("sh", "-c", hostQuery(fence{}.writerProcesses())).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fmt.Printf("CONTROL buckets hostQuery (product): %s\n", lines[len(lines)-2])
}
