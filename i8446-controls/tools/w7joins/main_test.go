package main

import (
	"strings"
	"testing"
)

func TestCleanupWaitsAndFailedOnlyShare(t *testing.T) {
	source := `package sample
import (
 "testing"
 "sync"
 "time"
 "example.test/internal/testwait"
)
func join(t *testing.T, done chan struct{}) { testwait.Receive(t, "done", done) }
func TestExample(t *testing.T) {
 done := make(chan struct{})
 t.Cleanup(func() { join(t, done) })
 stop := sync.OnceFunc(func() {
  if t.Failed() {
   select { case <-done: case <-time.After(testwait.CleanupShare): }
  } else { testwait.Receive(t, "done", done) }
 })
 t.Cleanup(stop)
}
`
	p, err := parsePackage(map[string][]byte{"sample_test.go": []byte(source)})
	if err != nil {
		t.Fatal(err)
	}
	rows := p.cleanups(map[string][]span{"sample_test.go": {{1, 100}}})
	if len(rows) != 2 {
		t.Fatalf("cleanups = %#v", rows)
	}
	if rows[0].form || !strings.Contains(rows[0].waits, "join") {
		t.Fatalf("helper cleanup = %#v", rows[0])
	}
	if !rows[1].form {
		t.Fatalf("failed-only share = %#v", rows[1])
	}
	wrong := strings.Replace(source, "if t.Failed()", "if !t.Failed()", 1)
	p, err = parsePackage(map[string][]byte{"sample_test.go": []byte(wrong)})
	if err != nil {
		t.Fatal(err)
	}
	rows = p.cleanups(map[string][]span{"sample_test.go": {{1, 100}}})
	if rows[1].form {
		t.Fatalf("passing-only share accepted: %#v", rows[1])
	}
}

func TestAHelperThatReturnsBeforeItsFailedOnlyWaitTakesTheForm(t *testing.T) {
	source := `package sample
import (
	"testing"
	"time"
	"example.test/internal/testwait"
)
func closeClient(t testing.TB, done chan struct{}) {
	if !t.Failed() {
		testwait.Returns(t, "close", func() { <-done })
		return
	}
	select {
	case <-done:
	case <-time.After(testwait.CleanupShare):
		select {
		case <-done:
		default:
		}
	}
}
func TestExample(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { closeClient(t, done) })
}
`
	form := func(source string) cleanupRow {
		t.Helper()
		p, err := parsePackage(map[string][]byte{"sample_test.go": []byte(source)})
		if err != nil {
			t.Fatal(err)
		}
		rows := p.cleanups(map[string][]span{"sample_test.go": {{1, 100}}})
		if len(rows) != 1 || !strings.Contains(rows[0].waits, "closeClient") {
			t.Fatalf("cleanups = %#v", rows)
		}
		return rows[0]
	}
	if row := form(source); !row.form {
		t.Fatalf("early-return helper = %#v", row)
	}
	// Without the return, the bounded wait runs after a passing test's give-up wait too.
	noFailedOnlyBranch := strings.Replace(source, "\t\treturn\n", "", 1)
	if noFailedOnlyBranch == source {
		t.Fatal("the wrong input did not remove the helper's return")
	}
	if row := form(noFailedOnlyBranch); row.form {
		t.Fatalf("helper without a failed-only branch accepted: %#v", row)
	}
}
