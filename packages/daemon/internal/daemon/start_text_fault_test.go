package daemon

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestEachPlantedFaultIsSeen runs the tests of a start's text once for each planted fault, and once without one.
func TestEachPlantedFaultIsSeen(t *testing.T) {
	if os.Getenv("START_TEXT_FAULT") != "" {
		t.Skip("this is a run with a fault")
	}
	source, err := os.ReadFile("taskway_start_text_test.go")
	if err != nil {
		t.Fatal(err)
	}
	more, err := os.ReadFile("taskway_start_words_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, found := range regexp.MustCompile(`(?m)^func (Test\w+)\(`).FindAllStringSubmatch(string(source)+string(more), -1) {
		names = append(names, found[1])
	}
	failed := regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	for _, fault := range append([]string{"none"}, faultNames...) {
		run := exec.Command(os.Args[0], "-test.run", "^("+strings.Join(names, "|")+")$", "-test.count=1", "-test.v")
		run.Env = append(os.Environ(), "START_TEXT_FAULT="+fault)
		out, err := run.CombinedOutput()
		passed := strings.Count(string(out), "--- PASS: ")
		ended := len(regexp.MustCompile(`(?m)^--- (PASS|FAIL|SKIP): `).FindAllString(string(out), -1))
		var reds []string
		for _, found := range failed.FindAllStringSubmatch(string(out), -1) {
			reds = append(reds, found[1])
		}
		slices.Sort(reds)
		t.Logf("FAULT %s: %d red, %d green, %v\n  %s", fault, len(reds), passed, err, strings.Join(reds, "\n  "))
		if ended != len(names) {
			t.Errorf("FAULT %s: UNKNOWN, only %d of %d tests gave a result:\n%s", fault, ended, len(names), out)
			continue
		}
		if (fault == "none") != (len(reds) == 0) {
			t.Errorf("FAULT %s: NOT AS WANTED, %d red", fault, len(reds))
		}
	}
}
