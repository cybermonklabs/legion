package main

import (
	"bytes"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestAServerThatFailsDuringTheCheckIsUnknownUnlessWorkIsLost(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fault error
		lost  bool
		code  int
	}{
		"a full disk":                     {&pgconn.PgError{Code: "53100"}, false, exitUnknown},
		"a full disk after a loss":        {&pgconn.PgError{Code: "53100"}, true, exitRefused},
		"a statement that the store ends": {&pgconn.PgError{Code: "42703"}, false, exitRefused},
		"an error of no server":           {errors.New("a value"), false, exitRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			r := &report{out: &out}
			check := &check{report: r}
			if err := r.run("migrate", func() (string, error) {
				if c.lost {
					r.find(nil, "a row is lost")
				}
				return "", c.fault
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.run("diff", check.notRun); err != nil {
				t.Fatal(err)
			}
			if code := r.end("", nil); code != c.code {
				t.Errorf("exit %d, want %d:\n%s", code, c.code, out.String())
			}
		})
	}
}
