package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// A connection can read string literals with standard_conforming_strings off: a DSN option, a role
// or database default, or a server connection a pooler hands on with a session setting another
// client left. With it off, a backslash is an escape in a plain '…' literal, so doubling the quotes
// of a value does not keep a backslash before a quote from ending the literal early.
var backslashValues = []string{
	"plain",
	"it's",
	`back\slash`,
	`\`,
	`a backslash before a quote: \'`,
	injectedValue,
}

// injectedValue ends a quote-doubled literal early where a backslash escapes: the rest of it runs as
// SQL, sets legion.injected on the session, and comments out the closing quote.
const injectedValue = `\' || set_config($$legion.injected$$, $$ran$$, false) --`

// injectedKind does the same inside the pause clause's list of kinds: it closes the list and the
// held kinds' group, so the clause stays well formed, and comments out the rest of the line.
const injectedKind = `\') or set_config($$legion.injected$$, $$ran$$, false) = $$ran$$) --`

func connWithConformingStrings(t *testing.T, st *store.Store, setting string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	config := st.Pool().Config().ConnConfig.Copy()
	config.Tracer = nil
	config.RuntimeParams["standard_conforming_strings"] = setting
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect with standard_conforming_strings %s: %v", setting, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if got := conn.PgConn().ParameterStatus("standard_conforming_strings"); got != setting {
		t.Fatalf("the connection reads standard_conforming_strings %q, want %q", got, setting)
	}
	return conn
}

func injectedOn(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var injected string
	if err := conn.QueryRow(context.Background(), `select coalesce(current_setting('legion.injected', true), '')`).Scan(&injected); err != nil {
		t.Fatalf("read legion.injected: %v", err)
	}
	return injected
}

func TestAValueTheStoreWritesAsALiteralReadsAsItselfWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			conn := connWithConformingStrings(t, st, setting)
			for _, value := range backslashValues {
				statement := "select " + sqlText(value)
				var got string
				if err := conn.QueryRow(ctx, statement).Scan(&got); err != nil || got != value {
					t.Errorf("%s read %q, %v; want %q", statement, got, err, value)
				}
				if injected := injectedOn(t, conn); injected != "" {
					t.Fatalf("%s ran SQL from inside the value: legion.injected is %q", statement, injected)
				}
			}
		})
	}
}

func TestAPauseHoldsARowOfAKindItNamesWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	_, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC),
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("this project has no claim to stop")
		}})
	must(t, err)
	statement := `select count(*) from (values ('LEGION', $1::text, '{}'::jsonb)) as outbox(project, kind, payload)
		where ` + pauseFreeClause([]pauseHold{{kind: OutboxKind(injectedKind)}, {kind: OutboxKindSupervise, op: SuperviseOp(injectedKind)}})
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			conn := connWithConformingStrings(t, st, setting)
			var free int
			if err := conn.QueryRow(ctx, statement, injectedKind).Scan(&free); err != nil || free != 0 {
				t.Errorf("the paused project's row of the kind %q is free %d times, %v; want 0, the pause holds it: %s", injectedKind, free, err, statement)
			}
			if injected := injectedOn(t, conn); injected != "" {
				t.Errorf("the pause clause ran SQL from inside a kind: legion.injected is %q: %s", injected, statement)
			}
		})
	}
}
