package store_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	beforeBIssue = "LEGION-208"
	beforeBRepo  = "acme/widgets"
	beforeBHead  = "1234567890abcdef1234567890abcdef12345678"
	beforeBPull  = 42
)

func TestTheBuildBeforeBReadsBsStore(t *testing.T) {
	t.Parallel()
	dump := os.Getenv("LEGION_TEST_B_ROWS_DUMP")
	st := beforeBStore(t, dump != "")
	if dump != "" {
		beforeBPostgres(t, st, "pg_restore", "--no-owner", "--no-privileges", "--exit-on-error", "--dbname="+st.Pool().Config().ConnConfig.Database, dump)
	}
	ctx := t.Context()
	if n, err := st.Migrate(ctx); err != nil || n != 0 {
		t.Fatalf("boot the older store over the writer's database: applied %d migrations, error %v; want zero and no error", n, err)
	}
	if tables := testdb.TableRows(t, st.Pool()); len(tables) == 0 {
		t.Fatal("the migrated fixture database has no readable tables")
	} else {
		t.Logf("read every row of %d tables", len(tables))
	}

	records := record.NewStore()
	var decoded int
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, kind, issue, payload from outbox order by id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var row record.OutboxRow
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
				rows.Close()
				return err
			}
			if _, err := record.DecodeOutboxPayload(row); err != nil {
				t.Errorf("old decoder refuses row %d of kind %s: %v", row.ID, row.Kind, err)
			}
			decoded++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if decoded == 0 {
			return fmt.Errorf("the writer left no outbox rows to decode")
		}
		if err := requireBeforeBReview(ctx, tx); err != nil {
			return err
		}
		pr, err := records.PullRequestByNumber(ctx, tx, beforeBRepo, beforeBPull)
		if err != nil {
			return err
		}
		if pr == nil || pr.Issue != beforeBIssue || pr.HeadSHA != beforeBHead || pr.State != record.PullRequestOpen {
			return fmt.Errorf("read the writer's pull request: got %+v, want %s#%d open on %s at %s", pr, beforeBRepo, beforeBPull, beforeBIssue, beforeBHead)
		}

		if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
			return fmt.Errorf("write the pull request with the old store: %w", err)
		}
		row, err := record.NewOutboxRow(beforeBIssue, record.MessagePost{Body: "Write from the older daemon."}, time.Now().UTC())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	var wrote bool
	if err := st.Pool().QueryRow(ctx, `select exists(select 1 from outbox where issue=$1 and kind='dispatch_message' and payload->>'body'=$2)`,
		beforeBIssue, "Write from the older daemon.").Scan(&wrote); err != nil || !wrote {
		t.Fatalf("read back the older build's write: found %t, error %v", wrote, err)
	}
	t.Logf("read the review decision and pull request, tried %d outbox decodes, and committed an older-build write", decoded)
}

func requireBeforeBReview(ctx context.Context, tx pgx.Tx) error {
	phases, err := record.NewStore().Phases(ctx, tx, beforeBIssue)
	if err != nil {
		return err
	}
	for _, row := range phases {
		if row.Role != claim.RoleReviewer || row.Decision == nil || row.Decision.State == "" {
			continue
		}
		if row.Decision.State != "approved" || row.Decision.Head != beforeBHead || row.HandoffCommit != beforeBHead || row.CompletedAt.IsZero() {
			return fmt.Errorf("review completion at %s: %+v, decision %+v; want approved at %s", beforeBIssue, row, row.Decision, beforeBHead)
		}
		return nil
	}
	return fmt.Errorf("the review completion left no decision on %s", beforeBIssue)
}

func beforeBStore(t *testing.T, create bool) *store.Store {
	t.Helper()
	name := os.Getenv("LEGION_TEST_B_ROWS_DATABASE")
	if name == "" {
		t.Skip("set LEGION_TEST_B_ROWS_DATABASE to the name of a disposable database on the test PostgreSQL server")
	}
	base := os.Getenv("LEGION_TEST_PG_DSN")
	if base == "" {
		t.Fatal("set LEGION_TEST_PG_DSN to the scratch PostgreSQL server")
	}
	config, err := pgx.ParseConfig(base)
	if err != nil {
		t.Fatal("LEGION_TEST_PG_DSN is not a PostgreSQL connection string")
	}
	if name == config.Database || name == "postgres" || name == "template0" || name == "template1" ||
		len(name) > 63 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		t.Fatalf("LEGION_TEST_B_ROWS_DATABASE must be a separate database name (lowercase letters, digits and underscores), got %q", name)
	}
	dsn, err := testdb.DatabaseURL(base, name)
	if err != nil {
		t.Fatal(err)
	}
	if create {
		admin, err := testdb.DatabaseURL(base, "postgres")
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(t.Context(), admin)
		if err != nil {
			t.Fatal("cannot connect to the test PostgreSQL maintenance database")
		}
		defer conn.Close(context.Background())
		quoted := pgx.Identifier{name}.Sanitize()
		if _, err := conn.Exec(t.Context(), "create database "+quoted+" strategy file_copy"); err != nil {
			t.Fatalf("create the fresh test database %s: %v", name, err)
		}
		if _, err := conn.Exec(t.Context(), testdb.WithoutJIT(quoted)); err != nil {
			t.Fatalf("turn JIT off on %s: %v", name, err)
		}
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the fixture database %s: %v", name, err)
	}
	t.Cleanup(st.Close)
	return st
}

func beforeBPostgres(t *testing.T, st *store.Store, command string, args ...string) {
	t.Helper()
	conn := st.Pool().Config().ConnConfig
	cmd := exec.CommandContext(t.Context(), command, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PGHOST=" + conn.Host, "PGPORT=" + strconv.Itoa(int(conn.Port)),
		"PGUSER=" + conn.User, "PGPASSWORD=" + conn.Password, "PGDATABASE=" + conn.Database}
	if output, err := cmd.CombinedOutput(); err != nil {
		message := string(output)
		if conn.Password != "" {
			message = strings.ReplaceAll(message, conn.Password, "<redacted>")
		}
		t.Fatalf("%s the fixture database: %v: %s", command, err, message)
	}
}
