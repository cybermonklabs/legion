package roles_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/infra/roles"
	"github.com/sjawhar/envoy/rolegeneration"
)

func run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := roles.Command(t.Context(), args, &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestOnPostgresCreateAtMakesTheTablesAndShowPrintsTheToken(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("needs LEGION_TEST_PG_DSN, a Postgres server on which the test may make a schema and a role")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, `DO $$ BEGIN CREATE ROLE `+rolegeneration.WriterRole+` NOLOGIN; EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`); err != nil {
		t.Fatalf("make the role %s: %v", rolegeneration.WriterRole, err)
	}
	schema := "roles_command_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	password, _ := u.User.Password()
	pgpass := t.TempDir() + "/pgpass"
	if err := os.WriteFile(pgpass, []byte("*:*:*:"+u.User.Username()+":"+password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u.User = url.User(u.User.Username())
	q.Set("passfile", pgpass)
	u.RawQuery = q.Encode()
	address := u.String()

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"advance", "--object", address, "--recovery-id", "bootstrap", "--create-at", "1"}, "1\n"},
		{[]string{"advance", "--object", address, "--recovery-id", "again", "--create-at", "1"}, "1\n"},
		{[]string{"advance", "--object", address, "--recovery-id", "B"}, "2\n"},
	} {
		if stdout, stderr, code := run(t, append([]string{"generation"}, c.args...)...); code != 0 || stdout != c.want || stderr != "" {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want 0 and %q", strings.Join(c.args[:1], " "), code, stdout, stderr, c.want)
		}
	}
	stdout, stderr, code := run(t, "generation", "show", "--object", address)
	if code != 0 || stderr != "" {
		t.Fatalf("show: exit %d, stderr %q", code, stderr)
	}
	var shown map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &shown); err != nil {
		t.Fatalf("show printed %q, not one JSON object: %v", stdout, err)
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range shown {
			if !yield(k) {
				return
			}
		}
	})
	if want := []string{"from", "generation", "recovery_id", "stamp", "state", "token"}; !slices.Equal(keys, want) {
		t.Fatalf("show printed the keys %v, want %v", keys, want)
	}
	var token string
	if err := json.Unmarshal(shown["token"], &token); err != nil || uuid.Validate(token) != nil {
		t.Errorf("show printed the token %s, want a UUID string", shown["token"])
	}
	if string(shown["generation"]) != "2" || string(shown["recovery_id"]) != `"B"` {
		t.Errorf("show printed %s, want generation 2 and recovery id B", stdout)
	}
}

func TestAPostgresAddressItCannotUseSafelyIsRefusedUnread(t *testing.T) {
	const secret = "ROLESCOMMANDPASSWORDCANARY"
	for _, c := range []struct{ address, says string }{
		{"postgres://someone:" + secret + "@127.0.0.1:1/role_generation?sslmode=disable", "no password"},
		{"postgres://someone@example-cluster.cluster-abc.us-east-1.rds.amazonaws.com:5432/role_generation?sslmode=require", "no password"},
	} {
		for _, sub := range [][]string{{"show"}, {"advance", "--recovery-id", "A"}} {
			stdout, stderr, code := run(t, append(append([]string{"generation"}, sub...), "--object", c.address)...)
			if code != 2 || stdout != "" || strings.Contains(stderr, secret) || strings.Contains(stderr, "example-cluster") || !strings.Contains(stderr, c.says) {
				t.Errorf("%s --object %s: exit %d, stdout %q, stderr %q; want exit 2, a refusal naming %q and no echo of the address", sub[0], c.address, code, stdout, stderr, c.says)
			}
		}
	}
}
