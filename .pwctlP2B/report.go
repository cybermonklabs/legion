// report reads `go test -json` from stdin and prints, for the row named by -name: the counts of top-level tests, the
// RUN and PASS/FAIL/SKIP lines of every test -show matches, every failed test with its output, and, where -mustfail
// or -mustpass is set, whether those tests failed or passed. A row in which no test ran reads UNKNOWN, never a pass.
// Lines that are not JSON (a build error) are kept and printed when nothing ran.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

type event struct {
	Action  string
	Package string
	Test    string
	Output  string
	Elapsed float64
}

type test struct {
	name   string
	final  string
	run    string
	end    string
	output []string
	runs   int
	fails  int
}

func main() {
	name := flag.String("name", "row", "row name")
	rc := flag.Int("rc", -1, "exit code of go test")
	show := flag.String("show", "", "regexp of test names whose RUN and end lines are printed")
	mustFail := flag.String("mustfail", "", "regexp: each test it matches must FAIL, and at least one must exist")
	mustPass := flag.String("mustpass", "", "regexp: each test it matches must PASS, and at least one must exist")
	flag.Parse()
	say := func(format string, args ...any) { fmt.Printf("P2B "+*name+" | "+format+"\n", args...) }
	tests := map[string]*test{}
	var order []string
	var raw, pkgs []string
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<26)
	for in.Scan() {
		line := in.Text()
		var e event
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &e) != nil {
			raw = append(raw, line)
			continue
		}
		if e.Test == "" {
			if e.Action == "output" && (strings.HasPrefix(e.Output, "ok ") || strings.HasPrefix(e.Output, "FAIL") || strings.HasPrefix(e.Output, "panic") || strings.Contains(e.Output, "[build failed]") || strings.Contains(e.Output, "[setup failed]")) {
				pkgs = append(pkgs, strings.TrimRight(e.Output, "\n"))
			} else if e.Action == "output" || e.Action == "build-output" {
				// go test -json (Go 1.24+) writes a build failure as build-output events with no Test.
				raw = append(raw, strings.TrimRight(e.Output, "\n"))
			}
			continue
		}
		key := e.Package + " " + e.Test
		t := tests[key]
		if t == nil {
			t = &test{name: e.Test}
			tests[key] = t
			order = append(order, key)
		}
		switch e.Action {
		case "output":
			out := strings.TrimRight(e.Output, "\n")
			switch {
			case strings.HasPrefix(strings.TrimSpace(out), "=== RUN"):
				t.run = strings.TrimSpace(out)
			case strings.HasPrefix(strings.TrimSpace(out), "--- PASS") || strings.HasPrefix(strings.TrimSpace(out), "--- FAIL") || strings.HasPrefix(strings.TrimSpace(out), "--- SKIP"):
				t.end = strings.TrimSpace(out)
			case strings.HasPrefix(strings.TrimSpace(out), "=== "):
			default:
				t.output = append(t.output, out)
			}
		case "pass", "fail", "skip":
			// With -count above 1 a test runs several times: one failure makes it fail.
			t.runs++
			if e.Action == "fail" {
				t.fails++
			}
			if t.final != "fail" {
				t.final = e.Action
			}
		}
	}
	top := func(t *test) bool { return !strings.Contains(t.name, "/") }
	var ran, passed, failed, skipped int
	for _, key := range order {
		t := tests[key]
		if !top(t) {
			continue
		}
		ran++
		switch t.final {
		case "pass":
			passed++
		case "fail":
			failed++
		case "skip":
			skipped++
		}
	}
	say("RESULT exit=%d top-level ran=%d passed=%d failed=%d skipped=%d unfinished=%d", *rc, ran, passed, failed, skipped, ran-passed-failed-skipped)
	for _, p := range pkgs {
		say("pkg %s", p)
	}
	if ran == 0 {
		say("UNKNOWN: no test ran")
		for i, line := range raw {
			if i >= 80 {
				say("... %d more lines", len(raw)-80)
				break
			}
			say("out %s", line)
		}
	}
	if *show != "" {
		re := regexp.MustCompile(*show)
		for _, key := range order {
			if t := tests[key]; re.MatchString(t.name) {
				say("show %s: %s || %s || final=%s runs=%d fails=%d", t.name, t.run, t.end, t.final, t.runs, t.fails)
			}
		}
	}
	shown := 0
	for _, key := range order {
		t := tests[key]
		if t.final != "fail" {
			continue
		}
		say("FAILED %s: %s || %s", t.name, t.run, t.end)
		for i, line := range t.output {
			if i >= 60 {
				say("    ... %d more lines", len(t.output)-60)
				break
			}
			say("    %s", line)
		}
		if shown++; shown >= 40 {
			say("... more failed tests not shown")
			break
		}
	}
	unfinished := []string{}
	for _, key := range order {
		if t := tests[key]; t.final == "" {
			unfinished = append(unfinished, t.name)
		}
	}
	sort.Strings(unfinished)
	if len(unfinished) > 0 {
		say("UNFINISHED (no pass/fail/skip; a panic or a time limit): %s", strings.Join(unfinished, ", "))
	}
	judge := func(kind, expr, want string) {
		if expr == "" {
			return
		}
		re := regexp.MustCompile("^(" + expr + ")$")
		var matched, good, bad []string
		for _, key := range order {
			t := tests[key]
			if !re.MatchString(t.name) {
				continue
			}
			matched = append(matched, t.name)
			if t.final == want {
				good = append(good, t.name)
			} else {
				bad = append(bad, t.name+"="+orNone(t.final))
			}
		}
		switch {
		case len(matched) == 0:
			say("%s UNKNOWN: no test matched %s", kind, expr)
		case len(bad) == 0:
			say("%s HOLDS: all %d %s: %s", kind, len(good), want, strings.Join(good, ", "))
		default:
			say("%s BROKEN: %d of %d not %s: %s", kind, len(bad), len(matched), want, strings.Join(bad, ", "))
		}
	}
	judge("MUSTFAIL", *mustFail, "fail")
	judge("MUSTPASS", *mustPass, "pass")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
