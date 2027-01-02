package ompsessions

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// Another client can leave a pooled server connection with a setting that changes how the server
// reads a string literal. Each statement of a transaction the client opens must read a literal as
// written whatever was left.
func TestATransactionOfTheClientReadsALiteralAsWrittenWhateverEscapesWereLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	testdb.RequireUnderBazel(t)
	dsn := testdb.PlainDatabase(t, "legion_ompsessions_conforming")
	for _, c := range []struct{ name, left, literal, want string }{
		{"a backslash, left standard_conforming_strings off", "SET standard_conforming_strings = off", `'back\slash'`, `back\slash`},
		// With the setting off, the backslash ends the literal early, current_user runs, and the
		// comment swallows the closing quote: the statement reads ' followed by the role's name.
		{"a quote-doubled value with a backslash before a quote, left standard_conforming_strings off",
			"SET standard_conforming_strings = off", `'\'' || current_user --'`, `\' || current_user --`},
		{"an escaped quote in an escape string, left backslash_quote off", "SET backslash_quote = off", `E'it\'s'`, `it's`},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := tracedConn(t, dsn, &tracer{})
			if _, err := raw(conn).Exec(ctx, c.left); err != nil {
				t.Fatalf("leave %s: %v", c.left, err)
			}
			for _, readOnly := range []bool{true, false} {
				var got string
				err := inTransaction(ctx, conn, readOnly, func(p pinned) error {
					return p.queryRow(ctx, "SELECT "+c.literal).Scan(&got)
				})
				if err != nil || got != c.want {
					t.Errorf("after %s, SELECT %s in a transaction of the client (read only %t) read %q, %v; want %q",
						c.left, c.literal, readOnly, got, err, c.want)
				}
			}
		})
	}
}
