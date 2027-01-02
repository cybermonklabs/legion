package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

// issuerKeysCommand is the subcommand that manages the issuer key ring, the keys that sign and
// verify the broker's opaque tokens and codes: `issuer-keys add`, `issuer-keys activate <id>` and
// `issuer-keys list` (runIssuerKeys).
const issuerKeysCommand = "issuer-keys"

// issuerKeysUsage is the line each malformed issuer-keys command is refused with, exit 2.
const issuerKeysUsage = "broker: usage: broker " + issuerKeysCommand + " add | activate <id> | list"

// runIssuerKeys runs issuer-keys with args, the words after it, and answers its exit code: 0 once
// the word has done what it says; 1 when it could not, such as with no BROKER_DATABASE_URL, a
// database it cannot open or a key that is not yet eligible; and 2, with the usage line and before
// it reads anything, for words of no form it takes.
//
//   - add stages a new random 32-byte key and prints its id. Each serving broker verifies with it
//     from its next read of the ring, which it makes before a request would use a copy 60 s old,
//     and it can be activated oauthstore.IssuerActivationDelay (2 minutes) after it was added
//     (oauthstore.Store.AddIssuerKey).
//   - activate <id> makes that staged key the signer behind the generation fence, and keeps the
//     key it replaces for verification until the last credential that key signed has ended
//     (oauthstore.Store.ActivateIssuerKey). Activate only once every serving broker runs a build
//     that reads the ring: a broker of an earlier build verifies with the original key alone, so
//     it answers every token signed after the activation as not active.
//   - list prints each key's id, state and times, and how long a replaced key keeps verifying,
//     "unbounded" while a credential it signed never expires, and never a byte of any key.
//
// It reads no broker setting but BROKER_DATABASE_URL (config.LoadDatabase), signs in to that
// database as the server does (openStore), binds no listener and migrates nothing, as
// revoke-dispatch-signins does: an image older than the servers must not migrate the database
// behind them, and an unmigrated database is an error.
func runIssuerKeys(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if !issuerKeysWords(args) {
		fmt.Fprintln(stderr, issuerKeysUsage)
		return 2
	}
	failed := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", issuerKeysCommand, err)
		return 1
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		return failed(err)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return failed(err)
	}
	defer st.Close()
	keys := oauthstore.New(st.Pool)
	switch args[0] {
	case "add":
		id, err := keys.AddIssuerKey(ctx)
		if err != nil {
			return failed(err)
		}
		fmt.Fprintf(stdout, "%s: staged key %s, which can be activated %d minutes from now\n", issuerKeysCommand, id, oauthstore.IssuerActivationDelay/time.Minute)
	case "activate":
		if err := keys.ActivateIssuerKey(ctx, args[1]); err != nil {
			return failed(err)
		}
		fmt.Fprintf(stdout, "%s: activated key %s\n", issuerKeysCommand, args[1])
	case "list":
		listed, err := keys.ListIssuerKeys(ctx)
		if err != nil {
			return failed(err)
		}
		for _, key := range listed {
			fmt.Fprintln(stdout, issuerKeyLine(key))
		}
	}
	return 0
}

// issuerKeysWords reports whether args are one of issuer-keys' forms: add or list alone, or
// activate and one key id with no blank around it.
func issuerKeysWords(args []string) bool {
	switch len(args) {
	case 1:
		return args[0] == "add" || args[0] == "list"
	case 2:
		return args[0] == "activate" && args[1] != "" && strings.TrimSpace(args[1]) == args[1]
	}
	return false
}

// issuerKeyLine is one key as list prints it: its id, its state and its times in RFC 3339 UTC,
// with "-" for a time it has not reached. verify_until is, for a verifying key, the latest expiry
// among the credentials it signed that may still be presented, or "unbounded" while one of them
// has no expiry; for a retired key, when it was retired; and "-" for a staged or active key, which
// verifies for as long as it is one.
func issuerKeyLine(key oauthstore.IssuerKeyInfo) string {
	until := "-"
	switch {
	case key.State != "verifying" && key.State != "retired":
	case key.VerifyUntil.InfinityModifier == pgtype.Infinity:
		until = "unbounded"
	case key.VerifyUntil.Valid:
		until = key.VerifyUntil.Time.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s state=%s created=%s eligible=%s activated=%s retired=%s verify_until=%s",
		key.ID, key.State, issuerKeyTime(&key.CreatedAt), issuerKeyTime(&key.EligibleAt),
		issuerKeyTime(key.ActivatedAt), issuerKeyTime(key.RetiredAt), until)
}

// issuerKeyTime is at in RFC 3339 UTC, or "-" for nil.
func issuerKeyTime(at *time.Time) string {
	if at == nil {
		return "-"
	}
	return at.UTC().Format(time.RFC3339)
}
