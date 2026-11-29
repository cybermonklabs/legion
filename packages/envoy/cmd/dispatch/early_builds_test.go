package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// startDispatchEarlyBuilds starts, before the tests run, the builds of the two tests that build a
// Dispatch binary of their own, each only where the command's flags select that test
// (selectedTopLevel): TestAnOlderBuildServesOverANewerStoreSchema's overlay build, then
// TestAProcessStartedWhileNATSIsDownServesAndConnectsLater's stamped build, one after the other in
// one goroutine, so they run beside the serial phase and not beside each other. Each test takes its
// binary from cmdtest's memo, or waits there for a build still in flight, or builds it itself where
// it asks first. The returned function waits until every started build has ended.
func startDispatchEarlyBuilds() func() {
	// Without a database URL, both tests skip at storetest.Open before they ask for a binary.
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		return func() {}
	}
	waitNewer := func() {}
	if selectedTopLevel("TestAnOlderBuildServesOverANewerStoreSchema") {
		command, err := newerBuildCommand(pmdoc.BuiltSchemaVersion() + 1)
		if err != nil {
			fmt.Fprintf(os.Stderr, "prepare the newer build's overlay: %v\n", err)
		} else {
			waitNewer = cmdtest.StartBuild(command)
		}
	}
	if !selectedTopLevel("TestAProcessStartedWhileNATSIsDownServesAndConnectsLater") {
		return waitNewer
	}
	stamped := cmdtest.StampedCommand("envoy-dispatch-nats-down", natsDownCommit)
	// The stamped build starts once the overlay build ends, which can be while a serial test has
	// set a variable of the process's environment; the environment read here, before any test, is
	// the one the parallel NATS test reads again once the serial tests have restored it, so both
	// name the same build.
	stamped.Env = os.Environ()
	done := make(chan struct{})
	go func() {
		defer close(done)
		waitNewer()
		cmdtest.StartBuild(stamped)()
	}()
	return func() { <-done }
}

// selectedTopLevel reports whether go test's flags (-test.run, -test.skip, -test.list and
// -test.count) let the top-level test name run, read as testing reads them.
func selectedTopLevel(name string) bool {
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	if run := flag.Lookup("test.run").Value.String(); run != "" {
		matches, _, valid := matchTopLevel(run, name)
		if !valid || !matches {
			return false
		}
	}
	if skip := flag.Lookup("test.skip").Value.String(); skip != "" {
		matches, partial, valid := matchTopLevel(skip, name)
		return valid && (!matches || partial)
	}
	return true
}

// matchTopLevel validates every regexp element of pattern and matches the first element of each
// alternative against name. Like testing, it takes the first alternative that matches, which is
// partial where it also names subtests.
func matchTopLevel(pattern, name string) (matches, partial, valid bool) {
	for _, alternative := range splitTestPattern(pattern) {
		for i, part := range alternative {
			re, err := regexp.Compile(rewriteTestPattern(part))
			if err != nil {
				return false, false, false
			}
			if i == 0 && !matches && re.MatchString(name) {
				matches, partial = true, len(alternative) > 1
			}
		}
	}
	return matches, partial, true
}

// splitTestPattern splits pattern into alternatives on | and each alternative into subtest
// elements on /, as testing's splitRegexp does. An escape, a character class or a group protects
// both separators.
func splitTestPattern(pattern string) [][]string {
	var alternatives [][]string
	var parts []string
	start, classes, groups := 0, 0, 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			classes++
		case ']':
			classes = max(0, classes-1)
		case '(':
			if classes == 0 {
				groups++
			}
		case ')':
			if classes == 0 {
				groups--
			}
		case '/', '|':
			if classes != 0 || groups != 0 {
				continue
			}
			parts = append(parts, pattern[start:i])
			start = i + 1
			if pattern[i] == '|' {
				alternatives = append(alternatives, parts)
				parts = nil
			}
		}
	}
	return append(alternatives, append(parts, pattern[start:]))
}

// rewriteTestPattern rewrites one regexp element as testing does before it compiles it: a space
// becomes _, a character that does not print becomes its Go escape, and an invalid UTF-8 byte
// becomes U+FFFD.
func rewriteTestPattern(pattern string) string {
	first := strings.IndexFunc(pattern, func(r rune) bool { return unicode.IsSpace(r) || !strconv.IsPrint(r) || r == utf8.RuneError })
	if first == -1 {
		return pattern
	}
	var rewritten strings.Builder
	rewritten.Grow(len(pattern))
	rewritten.WriteString(pattern[:first])
	for _, r := range pattern[first:] {
		switch {
		case unicode.IsSpace(r):
			rewritten.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			rewritten.WriteString(quoted[1 : len(quoted)-1])
		default:
			rewritten.WriteRune(r)
		}
	}
	return rewritten.String()
}
