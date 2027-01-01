package daemon

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSJTFaults runs a test once with each planted fault and once without one.
func TestSJTFaults(t *testing.T) {
	if os.Getenv("SJT_FAULT") != "" {
		t.Skip("this is a run with a fault")
	}
	const orders, crowd, crash, setting, typed = "TestSJTOrdersByCommand", "TestSJTManyExecutors", "TestSJTACrashAtEachPoint", "TestSJTOrdersWithTheSettingChanging", "TestSJTTypedOrders"
	failed := regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	traced := regexp.MustCompile(`TRACE seed=\d+ .*`)
	seeds := map[string]string{orders: "42", crowd: "28", crash: "1", setting: "42", typed: "14"}
	run := func(test, fault string) (reds []string, traces []string, out string) {
		child := exec.Command(os.Args[0], "-test.run", "^"+test+"$", "-test.count=1", "-test.v", "-test.timeout=15m")
		child.Env = append(os.Environ(), "SJT_FAULT="+fault, "SJT_SEEDS="+seeds[test])
		said, _ := child.CombinedOutput()
		out = string(said)
		if !regexp.MustCompile(`(?m)^--- (PASS|FAIL): ` + test + ` `).MatchString(out) {
			t.Errorf("FAULT %s with %s: UNKNOWN, the test gave no result:\n%.4000s", fault, test, out)
		}
		for _, found := range failed.FindAllStringSubmatch(out, -1) {
			if found[1] != test {
				reds = append(reds, strings.TrimPrefix(found[1], test+"/"))
			}
		}
		return reds, traced.FindAllString(out, -1), out
	}
	first := func(out string) string {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "SEED ") || strings.Contains(line, "UNKNOWN") {
				return strings.TrimSpace(line)
			}
		}
		return ""
	}
	var plain []string
	for _, test := range []string{orders, crowd, crash, setting, typed} {
		reds, traces, out := run(test, "none")
		t.Logf("FAULT none with %s: %d red %v", test, len(reds), reds)
		if test == typed {
			plain = traces
		} else if len(reds) > 0 {
			t.Errorf("FAULT none with %s says first: %.700s", test, first(out))
		}
	}
	for _, planted := range []struct {
		fault string
		tests []string
	}{
		{"no-order", []string{orders, crowd}},
		{"no-lock", []string{crowd}},
		{"marks-lost", []string{orders}},
		{"told-not-said", []string{orders}},
		{"composed-again", []string{orders, crash}},
		{"other-key", []string{orders, crash}},
		{"failed-send-ends", []string{orders, crash}},
		{"news-dropped-with-words", []string{orders}},
		{"look-ignores-message", []string{orders}},
		{"look-starts-stopped", []string{orders}},
		{"look-skips-failed", []string{orders}},
		{"rest-not-started", []string{orders}},
		{"fence-drops-news", []string{orders}},
		{"start-lifts-stop", []string{orders}},
		{"setting-alone", []string{setting}},
		{"typed-other-word", []string{typed}},
	} {
		caught := 0
		for _, test := range planted.tests {
			reds, traces, out := run(test, planted.fault)
			caught += len(reds)
			if test == typed {
				differs := 0
				for _, trace := range traces {
					if !slices.Contains(plain, trace) {
						differs++
						caught++
					}
				}
				t.Logf("FAULT %s with %s: %d of %d traces differ from those without the fault", planted.fault, test, differs, len(traces))
				continue
			}
			t.Logf("FAULT %s with %s: %d red; first: %.500s", planted.fault, test, len(reds), first(out))
		}
		if caught == 0 {
			t.Errorf("FAULT %s is not caught", planted.fault)
		}
	}
}
