package main

import (
	"strings"
	"testing"
)

func TestTheCensusPrintsNoPartOfTheDatabasePassword(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ dsn, want string }{
		"a space after password=": {"host=127.0.0.1 port=1 user=dispatch dbname=dispatch password= zqtail0123 sslmode=requir",
			"connect to Postgres: DATABASE_URL cannot be parsed as a Postgres DSN"},
		"an @ in the password": {"postgres://dispatch:madeuphead" + "@" + "zqtail0123" + "@" + "127.0.0.1:1/dispatch",
			`DATABASE_URL cannot be read: it holds an "@" after its user name and password`},
		"a password that is not valid UTF-8": {"postgres://dispatch:madeuphead%FFzqtail0123" + "@" + "127.0.0.1:1/dispatch?sslmode=disable",
			"connect to Postgres at 127.0.0.1:1: the driver's error is not printed: the password of this connection is not valid UTF-8"},
	} {
		for _, form := range []string{"--store", "--issue-lists"} {
			t.Run(form+" "+name, func(t *testing.T) {
				var out, errOut strings.Builder
				code := census(t.Context(), []string{form}, row.dsn, &out, &errOut)
				if code != 2 || !strings.HasPrefix(errOut.String(), "census: "+row.want) {
					t.Errorf("the census exits %d saying %q, want 2 and %q", code, errOut.String(), row.want)
				}
				for _, part := range []string{"madeuphead", "zqtail"} {
					if printed := out.String() + errOut.String(); strings.Contains(printed, part) {
						t.Errorf("the census prints %q of the password: %s", part, printed)
					}
				}
			})
		}
	}
}
