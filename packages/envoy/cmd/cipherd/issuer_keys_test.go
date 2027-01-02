package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

// runIssuerKeysWords runs the broker binary's issuer-keys with words (runWithDatabase), requires
// the exit code wantExit, and answers everything it printed.
func runIssuerKeysWords(t *testing.T, binary, databaseURL string, wantExit int, words ...string) string {
	t.Helper()
	return runWithDatabase(t, binary, databaseURL, wantExit, append([]string{issuerKeysCommand}, words...)...)
}

// TestTheBinaryRoutesTheIssuerKeysWords drives the built binary's issuer-keys on a migrated
// database whose ring a broker's first start made. Each malformed form (no word, an unknown word,
// a word with an argument it takes none of, activate with no id, a blank or padded id, or two ids)
// exits 2 with the usage line, before any setting or database is read. add stages a key and
// prints its id; list prints each key's id and state and none of its bytes; activate refuses the
// staged key until it is eligible, and an id no key has, each with exit 1, and then makes it the
// signer, after which list prints the replaced key as verifying.
func TestTheBinaryRoutesTheIssuerKeysWords(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	for _, words := range [][]string{
		nil,
		{"rotate"},
		{"add", "extra"},
		{"list", "extra"},
		{"activate"},
		{"activate", ""},
		{"activate", " padded "},
		{"activate", "one", "two"},
	} {
		if out := runIssuerKeysWords(t, binary, databaseURL, 2, words...); !strings.Contains(out, issuerKeysUsage) {
			t.Errorf("broker %s %q printed %q, want the usage line %q", issuerKeysCommand, words, out, issuerKeysUsage)
		}
	}
	if out := runIssuerKeysWords(t, binary, "", 2, "rotate"); !strings.Contains(out, issuerKeysUsage) {
		t.Errorf("an unknown word with no database setting printed %q, want the usage line and no read of a setting", out)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := oauthstore.New(st.Pool).Secret(ctx); err != nil {
		t.Fatalf("the ring's first key, as a broker's first start makes it: %v", err)
	}
	added := runIssuerKeysWords(t, binary, databaseURL, 0, "add")
	_, rest, _ := strings.Cut(added, "staged key ")
	id, _, ok := strings.Cut(rest, ",")
	if !ok || id == "" {
		t.Fatalf("broker %s add printed %q, want the staged key's id", issuerKeysCommand, added)
	}
	listed := runIssuerKeysWords(t, binary, databaseURL, 0, "list")
	for _, want := range []string{"initial state=active ", id + " state=staged "} {
		if !strings.Contains(listed, want) {
			t.Errorf("broker %s list printed %q, want a line starting %q", issuerKeysCommand, listed, want)
		}
	}
	rows, err := st.Pool.Query(ctx, `select secret from oauth_issuer_keys where secret is not null`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var secret []byte
		if err := rows.Scan(&secret); err != nil {
			t.Fatal(err)
		}
		for _, form := range []string{hex.EncodeToString(secret), base64.StdEncoding.EncodeToString(secret), base64.RawURLEncoding.EncodeToString(secret)} {
			if strings.Contains(listed, form) {
				t.Errorf("broker %s list printed a key's bytes", issuerKeysCommand)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if out := runIssuerKeysWords(t, binary, databaseURL, 1, "activate", id); !strings.Contains(out, "not eligible yet") {
		t.Errorf("activating the key before it is eligible printed %q, want it refused as not eligible yet", out)
	}
	if out := runIssuerKeysWords(t, binary, databaseURL, 1, "activate", "no-such-key"); !strings.Contains(out, "no issuer key has the id") {
		t.Errorf("activating an id no key has printed %q, want it refused naming the id", out)
	}
	if _, err := st.Pool.Exec(ctx, `update oauth_issuer_keys set eligible_at = clock_timestamp() where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if out := runIssuerKeysWords(t, binary, databaseURL, 0, "activate", id); !strings.Contains(out, "activated key "+id) {
		t.Errorf("activating the eligible key printed %q, want it activated", out)
	}
	listed = runIssuerKeysWords(t, binary, databaseURL, 0, "list")
	for _, want := range []string{"initial state=verifying ", id + " state=active "} {
		if !strings.Contains(listed, want) {
			t.Errorf("broker %s list after the activation printed %q, want a line starting %q", issuerKeysCommand, listed, want)
		}
	}
}

// TestIssuerKeysDoesNotMigrateTheDatabase: issuer-keys works on the schema the servers applied and
// brings none up to date itself, as end-sessions does, so on an unmigrated database each word with
// a database to read (list, add and activate <id>) is an error, exit 1, that names the table it
// reads or writes first, and it leaves the database with no table. With no BROKER_DATABASE_URL it
// reads nothing and exits 1 naming the setting.
func TestIssuerKeysDoesNotMigrateTheDatabase(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	databaseURL := storetest.DatabaseURL(t)
	for _, row := range []struct {
		words []string
		table string
	}{
		{[]string{"list"}, "oauth_issuer_keys"},
		{[]string{"add"}, "oauth_issuer_keys"},
		{[]string{"activate", "no-such-key"}, "oauth_issuer_generation"},
	} {
		if out := runIssuerKeysWords(t, binary, databaseURL, 1, row.words...); !strings.Contains(out, row.table) {
			t.Errorf("broker %s %q on an unmigrated database printed %q, want the refusal to name %s", issuerKeysCommand, row.words, out, row.table)
		}
	}
	st, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var tables int
	if err := st.Pool.QueryRow(context.Background(),
		`select count(*) from information_schema.tables where table_schema = 'public'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("the subcommand left %d tables behind, want a database it never migrated", tables)
	}
	if out := runIssuerKeysWords(t, binary, "", 1, "list"); !strings.Contains(out, "BROKER_DATABASE_URL is required") {
		t.Fatalf("broker %s list with no database setting printed %q, want it refused naming BROKER_DATABASE_URL", issuerKeysCommand, out)
	}
}
