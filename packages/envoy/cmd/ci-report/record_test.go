package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specreport"
)

// A call that does not end within its bound is ended there: its line says that the step ended
// it, that the write may have gone out and what the command printed, with exit -1, and it is no
// stored result. The stub in mode hang prints its line before any other work, then writes the
// call's files, starts a child that holds its output open and never ends, and never ends itself:
// the bound ends the stub, and the wait delay the wait for the output its child holds. Without
// either, record never returns, and go test's -timeout ends the run. The bound is read on the
// machine's clock, so the stub must print its line and write the call's files before the bound
// ends it, on a loaded machine too: 5 s is many times what the stub takes to start and do both.
func TestACallThatDoesNotEndWithinItsBoundIsEnded(t *testing.T) {
	t.Parallel()
	s := newStub(t)
	c := caller{
		cli: []string{s.path}, project: "ACME", commit: otherSHA,
		env: append(os.Environ(), s.env("hang")...), bound: 5 * time.Second, waitDelay: 500 * time.Millisecond,
	}
	code, id, why, stored := c.record(specreport.Planned{Check: "a-check", Outcome: "pass", Observed: "the test passed\n"})
	want := "the dispatch command did not end within 5s, so the step ended it: the write may have gone out, and no answer said whether Dispatch stored it; a second run of the step is safe, since Dispatch keeps each result. The dispatch command printed: the write went out"
	if code != -1 || id != "" || why != want || stored {
		t.Errorf("record answers exit %d, id %q, why %q, stored %t; want exit -1, no id, why %q and not stored", code, id, why, stored, want)
	}
	if calls := s.calls(t); len(calls) != 1 {
		t.Errorf("the stub got %d calls, want 1", len(calls))
	}
}

// A command that exits while a child of its own holds its output open is read once the wait
// delay ends that wait: the stub in mode store-held prints its stored row and exits 0, and its
// child never ends. The bound is a minute, so only the wait delay can end the wait; without it,
// record never returns, and go test's -timeout ends the run.
func TestACommandWhoseChildHoldsItsOutputIsReadAfterTheWaitDelay(t *testing.T) {
	t.Parallel()
	s := newStub(t)
	c := caller{
		cli: []string{s.path}, project: "ACME", commit: otherSHA,
		env: append(os.Environ(), s.env("store-held")...), bound: time.Minute, waitDelay: 500 * time.Millisecond,
	}
	code, id, why, stored := c.record(specreport.Planned{Check: "a-check", Outcome: "pass", Observed: "the test passed\n"})
	if code != 0 || id != "row-a-check" || why != "" || !stored {
		t.Errorf("record answers exit %d, id %q, why %q, stored %t; want exit 0, id row-a-check, no why and stored", code, id, why, stored)
	}
}

// The command gets the reporter's environment less GitHub's OIDC token request, and every other
// variable as it is, the result grant's placeholder among them; the environment it read is as it
// was, element by element, since callEnv deletes from a clone of it: slices.DeleteFunc on the
// caller's own slice would move the kept variables forward and zero the tail of that slice.
func TestTheCommandGetsNoOIDCRequest(t *testing.T) {
	t.Parallel()
	environ := slices.Concat([]string{"PATH=/usr/bin", "DISPATCH_RESULTS_TOKEN=placeholder", "ACTIONS_ID_TOKEN_REQUEST=other"}, oidcEnv)
	before := slices.Clone(environ)
	if got, want := callEnv(environ), []string{"PATH=/usr/bin", "DISPATCH_RESULTS_TOKEN=placeholder", "ACTIONS_ID_TOKEN_REQUEST=other"}; !slices.Equal(got, want) {
		t.Errorf("callEnv gives %q, want %q", got, want)
	}
	if !slices.Equal(environ, before) {
		t.Errorf("callEnv changed the environment it read: %q, was %q", environ, before)
	}
}

// A line holds no character a reader of the log cannot see: each control character and each
// format character of a value is a \u escape, and the line reads back as the same value.
func TestALineEscapesWhatALogReaderCannotSee(t *testing.T) {
	t.Parallel()
	why := "a\u202eb\u0085c\u007fd\u200de\ufefff\U000E0001g\u2028h\x1bi ##[error]j"
	var out bytes.Buffer
	if err := writeLine(&out, checkLine{Check: "a-check", Why: why}); err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(out.String(), "\n")
	if strings.Count(out.String(), "\n") != 1 || strings.ContainsFunc(text, func(r rune) bool {
		return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
	}) || strings.Contains(text, "##[") {
		t.Errorf("the line holds a character a reader of the log cannot see, or a workflow command: %q", out.String())
	}
	for _, escape := range []string{`\u202e`, `\u0085`, `\u007f`, `\u200d`, `\ufeff`, `\udb40\udc01`, `\u2028`, `\u001b`, `##\u005b`} {
		if !strings.Contains(text, escape) {
			t.Errorf("the line holds no %s: %s", escape, text)
		}
	}
	var back checkLine
	if err := json.Unmarshal(out.Bytes(), &back); err != nil || back.Why != why {
		t.Errorf("the line reads back as %q (%v), want %q", back.Why, err, why)
	}
}
