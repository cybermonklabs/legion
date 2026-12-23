package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/specreport"
)

func TestACallThatDoesNotEndWithinItsBoundIsEnded(t *testing.T) {
	t.Parallel()
	planned := specreport.Planned{Check: "a-check", Outcome: "pass", Observed: "the test passed\n"}
	type answer struct {
		code    int
		id, why string
		stored  bool
	}
	ended := func(t *testing.T, a answer) {
		t.Helper()
		if a.code != -1 || a.id != "" || a.stored || a.why == "" {
			t.Errorf("record answers %+v; want exit -1, no id, a why and not stored", a)
		}
	}

	t.Run("a call ended once the command has started is no stored result", func(t *testing.T) {
		t.Parallel()
		s := newStub(t)
		ready := filepath.Join(t.TempDir(), "ready")
		if err := syscall.Mkfifo(ready, 0o600); err != nil {
			t.Fatal(err)
		}
		c := caller{
			cli: []string{s.path}, project: "ACME", commit: otherSHA,
			env: slices.Concat(os.Environ(), s.env("hang"), []string{"CI_REPORT_STUB_READY=" + ready}), bound: time.Hour, waitDelay: 500 * time.Millisecond,
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan answer, 1)
		go func() {
			code, id, why, stored := c.record(ctx, planned)
			done <- answer{code, id, why, stored}
		}()
		started := make(chan error, 1)
		go func() {
			_, err := os.ReadFile(ready)
			started <- err
		}()
		select {
		case err := <-started:
			if err != nil {
				t.Fatal(err)
			}
		case a := <-done:
			t.Fatalf("record answered %+v before the command was ready", a)
		}
		cancel()
		a := <-done
		ended(t, a)
		if !strings.Contains(a.why, "the write went out") {
			t.Errorf("the why %q holds nothing the command printed", a.why)
		}
		if calls := s.calls(t); len(calls) != 1 {
			t.Errorf("the stub got %d calls, want 1", len(calls))
		}
	})

	t.Run("a call past its bound is ended and is no stored result", func(t *testing.T) {
		t.Parallel()
		s := newStub(t)
		c := caller{
			cli: []string{s.path}, project: "ACME", commit: otherSHA,
			env: append(os.Environ(), s.env("hang")...), bound: time.Nanosecond, waitDelay: 500 * time.Millisecond,
		}
		code, id, why, stored := c.record(t.Context(), planned)
		ended(t, answer{code, id, why, stored})
		if !strings.Contains(why, time.Nanosecond.String()) {
			t.Errorf("the why %q names no bound of %s", why, time.Nanosecond)
		}
		if calls := s.calls(t); len(calls) > 1 {
			t.Errorf("the stub got %d calls, want at most 1", len(calls))
		}
	})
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
	code, id, why, stored := c.record(t.Context(), specreport.Planned{Check: "a-check", Outcome: "pass", Observed: "the test passed\n"})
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
