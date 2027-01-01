package daemon

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSJTFaultsAgain runs what TestSJTFaults left open: the three faults that no order of mine reaches, against the tests
// that reach their branch, and the two faults of the crowd with every complaint printed. Each test runs once without a
// fault too. Last, the control of point 6: the older daemon's test on the head, where it has to go red.
func TestSJTFaultsAgain(t *testing.T) {
	if os.Getenv("SJT_FAULT") != "" || os.Getenv("SJT_OLDER_CONTROL") != "" {
		t.Skip("this is a child run")
	}
	const crowd = "TestSJTManyExecutors"
	top := regexp.MustCompile(`(?m)^--- (PASS|FAIL|SKIP): (\S+) `)
	sub := regexp.MustCompile(`(?m)^\s+--- FAIL: (\S+)`)
	said := regexp.MustCompile(`^\s+\S+_test\.go:\d+: (.*)$`)
	seed := regexp.MustCompile(`SEED (\d+): (.*)$`)
	numbers := regexp.MustCompile(`\d+`)
	run := func(test, fault string, env ...string) (result string, reds []string, complaints map[string][]string) {
		child := exec.Command(os.Args[0], "-test.run", "^"+test+"$", "-test.count=1", "-test.v", "-test.timeout=20m")
		child.Env = append(append(os.Environ(), "SJT_FAULT="+fault, "SJT_SEEDS=28"), env...)
		out, _ := child.CombinedOutput()
		text := string(out)
		for _, m := range top.FindAllStringSubmatch(text, -1) {
			if m[2] == test {
				result = m[1]
			}
		}
		if result == "" {
			t.Errorf("FAULT %s with %s: UNKNOWN, the test gave no result:\n%.4000s", fault, test, text)
		}
		for _, m := range sub.FindAllStringSubmatch(text, -1) {
			reds = append(reds, strings.TrimPrefix(m[1], test+"/"))
		}
		complaints = map[string][]string{}
		lines, current, in := strings.Split(text, "\n"), "", false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			switch m := said.FindStringSubmatch(line); {
			case m != nil && seed.MatchString(m[1]):
				s := seed.FindStringSubmatch(m[1])
				current, in = s[1], true
				key := numbers.ReplaceAllString(s[2], "N")
				complaints[key] = append(complaints[key], current)
			case m != nil && !strings.HasPrefix(m[1], "OBSERVED") && !strings.HasPrefix(m[1], "TOTAL") && !strings.HasPrefix(m[1], "TRACE") && !strings.HasPrefix(m[1], "FAULT"):
				in = false
				key := numbers.ReplaceAllString(m[1], "N")
				complaints[key] = append(complaints[key], "-")
			case in && (trimmed == "order:" || trimmed == ""):
				in = false
			case in && strings.HasPrefix(line, "        ") && !strings.HasPrefix(line, "         "):
				key := numbers.ReplaceAllString(trimmed, "N")
				complaints[key] = append(complaints[key], current)
			case m != nil && strings.HasPrefix(m[1], "OBSERVED"):
				t.Logf("FAULT %s with %s: %.600s", fault, test, m[1])
			}
		}
		return result, reds, complaints
	}
	show := func(fault, test string, result string, reds []string, complaints map[string][]string) {
		t.Logf("FAULT %s with %s: %s, %d red subtests %v", fault, test, result, len(reds), reds)
		keys := make([]string, 0, len(complaints))
		for key := range complaints {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b string) int { return len(complaints[b]) - len(complaints[a]) })
		for _, key := range keys {
			seeds := slices.Compact(slices.Clone(complaints[key]))
			t.Logf("FAULT %s with %s: COMPLAINT %d times, seeds %v: %.400s", fault, test, len(complaints[key]), seeds[:min(len(seeds), 12)], key)
		}
	}
	for _, planted := range []struct {
		fault, test string
	}{
		{"rest-not-started", "TestNewsStartsAnAgentAtRestThatAMessageWaitsFor"},
		{"start-lifts-stop", "TestAStartOfNewsLiftsNoStop"},
		{"setting-alone", "TestTheNewsOfARunningAgentWaitsInOneMessageAfterItsRoleLeftTheSetting"},
		{"no-lock", crowd},
		{"no-order", crowd},
	} {
		for _, fault := range []string{"none", planted.fault} {
			if fault == "none" && planted.test == crowd && planted.fault == "no-order" {
				continue
			}
			result, reds, complaints := run(planted.test, fault)
			show(fault, planted.test, result, reds, complaints)
			switch {
			case fault == "none" && result != "PASS":
				t.Errorf("FAULT none with %s is %s", planted.test, result)
			case fault != "none" && result != "FAIL":
				t.Errorf("FAULT %s is not caught by %s: %s", fault, planted.test, result)
			}
		}
	}
	result, reds, complaints := run("TestSJTAnOlderDaemonKeepsTheMessage", "none", "SJT_OLDER_CONTROL=1")
	show("older-daemon-control", "TestSJTAnOlderDaemonKeepsTheMessage", result, reds, complaints)
	if result != "FAIL" {
		t.Errorf("CONTROL: the older daemon's test is %s on the head, want FAIL", result)
	}
}
