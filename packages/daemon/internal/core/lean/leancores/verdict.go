package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// event is one line of go test -json (go tool test2json).
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

// readEvents reads go test -json events, skipping lines that are no event.
func readEvents(r io.Reader) ([]event, error) {
	var events []event
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		var e event
		if json.Unmarshal(scanner.Bytes(), &e) == nil && e.Action != "" {
			events = append(events, e)
		}
	}
	return events, scanner.Err()
}

// matches says whether a package directory of the module packages/daemon, as ./internal/x, is one
// a go.packages pattern names: the pattern itself, or below it where it ends /....
func matches(pkg, pattern string) bool {
	if base, ok := strings.CutSuffix(pattern, "/..."); ok {
		return pkg == base || strings.HasPrefix(pkg, base+"/")
	}
	return pkg == pattern
}

// verdict holds the run of an entry's binaries (their events, and their packages as directories
// from the repository root) to the entry: each test it names passed by a pass event of its own and
// no fail or skip (a test whose function is gone has no event), each package passed a test, every
// package is one of go.packages and every pattern of go.packages has a package. It writes a line
// for each problem, and the count of named tests that passed, and is false when there is a problem.
func verdict(w io.Writer, e entry, events []event, packages []string) bool {
	ok := true
	results := map[string][]string{}
	passed := map[string]bool{}
	for _, ev := range events {
		if ev.Test == "" || (ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip") {
			continue
		}
		if !slices.Contains(results[ev.Test], ev.Action) {
			results[ev.Test] = append(results[ev.Test], ev.Action)
		}
		if ev.Action == "pass" {
			passed[ev.Package] = true
		}
	}
	names := e.tests()
	missed := 0
	for _, name := range names {
		if actions := results[name]; len(actions) != 1 || actions[0] != "pass" {
			seen := "no pass, fail or skip event"
			if len(actions) > 0 {
				slices.Sort(actions)
				seen = strings.Join(actions, ",")
			}
			fmt.Fprintf(w, "FAIL: %s did not pass in entry %s's tests (%s)\n", name, e.ID, seen)
			missed++
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(w, "%d of the %d tests entry %s names passed\n", len(names)-missed, len(names), e.ID)
	}
	if missed > 0 {
		ok = false
	}
	for _, pkg := range packages {
		if !passed[pkg] {
			fmt.Fprintf(w, "FAIL: %s passed no test, so it shows nothing\n", pkg)
			ok = false
		}
		relative := "./" + strings.TrimPrefix(pkg, "packages/daemon/")
		if !slices.ContainsFunc(e.Go.Packages, func(pattern string) bool { return matches(relative, pattern) }) {
			fmt.Fprintf(w, "FAIL: %s is none of entry %s's go.packages (%s)\n", pkg, e.ID, strings.Join(e.Go.Packages, " "))
			ok = false
		}
	}
	for _, pattern := range e.Go.Packages {
		if !slices.ContainsFunc(packages, func(pkg string) bool {
			return matches("./"+strings.TrimPrefix(pkg, "packages/daemon/"), pattern)
		}) {
			fmt.Fprintf(w, "FAIL: entry %s's go.packages names %s, and its target runs no binary of it (BUILD.bazel's go_tests)\n", e.ID, pattern)
			ok = false
		}
	}
	return ok
}

// replayVerdict accepts only test2json results for each exact corpus case in the fuzz package.
func replayVerdict(w io.Writer, e entry, events []event, corpus []string) bool {
	const (
		pass = 1 << iota
		failedOrSkipped
	)
	pkg := "packages/daemon/" + strings.TrimPrefix(e.Go.Fuzz.Package, "./")
	prefix := e.Go.Fuzz.Target + "/"
	results := make(map[string]uint8, len(corpus))
	for _, seed := range corpus {
		results[seed] = 0
	}
	for _, ev := range events {
		if ev.Package != pkg {
			continue
		}
		seed, match := strings.CutPrefix(ev.Test, prefix)
		if _, expected := results[seed]; !match || !expected {
			continue
		}
		switch ev.Action {
		case "pass":
			results[seed] |= pass
		case "fail", "skip":
			results[seed] |= failedOrSkipped
		}
	}
	ok := true
	for _, seed := range corpus {
		if results[seed] != pass {
			fmt.Fprintf(w, "FAIL: %s%s did not pass replay in %s\n", prefix, seed, pkg)
			ok = false
		}
	}
	return ok
}

// runVerdict is `leancores verdict <entry> <events.jsonl> <package>... [--replay <seed-filename>...]`.
func runVerdict(w io.Writer, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: leancores verdict <entry> <events.jsonl> <package>... [--replay <seed-filename>...]")
	}
	e, err := readEntry(args[0])
	if err != nil {
		return err
	}
	file, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer file.Close()
	events, err := readEvents(file)
	if err != nil {
		return err
	}
	packages := args[2:]
	var corpus []string
	if i := slices.Index(packages, "--replay"); i >= 0 {
		corpus, packages = packages[i+1:], packages[:i]
	}
	if e.Go.Fuzz.Target != "" && len(corpus) == 0 {
		return fmt.Errorf("entry %s has no replay input names", e.ID)
	}
	ok := verdict(w, e, events, packages)
	if (len(corpus) > 0 && !replayVerdict(w, e, events, corpus)) || !ok {
		return errFailed
	}
	return nil
}

// runInfo is `leancores info <step entry>`: its limit in seconds, its fuzz package as a directory
// from the repository root, and its fuzz target, tab-separated, once the entry's shape holds.
func runInfo(w io.Writer, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: leancores info <step entry>")
	}
	e, err := readEntry(args[0])
	if err != nil {
		return err
	}
	if err := e.checkStep(args[0]); err != nil {
		return err
	}
	seconds, err := limitSeconds(e.Limit)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%d\tpackages/daemon/%s\t%s\n", seconds, strings.TrimPrefix(e.Go.Fuzz.Package, "./"), e.Go.Fuzz.Target)
	return nil
}

// runOutput is `leancores output <events.jsonl>`: the output the events carry, as go test -v prints
// it.
func runOutput(w io.Writer, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: leancores output <events.jsonl>")
	}
	file, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer file.Close()
	events, err := readEvents(file)
	if err != nil {
		return err
	}
	for _, e := range events {
		if e.Action == "output" {
			io.WriteString(w, e.Output)
		}
	}
	return nil
}
