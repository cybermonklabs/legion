package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A --database-url whose password leaves part of itself past its user part (an "@" in it) is
// refused by the flag's own name, before the store, whose refusal names the server's DATABASE_URL,
// and before anything connects; the refusal holds no part of the password. The URL is built from
// parts, so no source line holds a URL with userinfo.
func TestRunRefusesASpillingDatabaseURLByTheFlagsName(t *testing.T) {
	at := "@"
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--database-url", "postgres://seed:madeuphead" + at + "zqtail0123" + at + "db.invalid:5432/dispatch"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("run = %d, want 2; stderr %q", code, stderr.String())
	}
	if !strings.HasPrefix(stderr.String(), "dispatch-seed: --database-url cannot be read: it holds an \"@\" after its user name and password") {
		t.Errorf("stderr = %q, want the refusal naming --database-url", stderr.String())
	}
	for _, part := range []string{"madeuphead", "zqtail0123"} {
		if strings.Contains(stderr.String(), part) {
			t.Errorf("stderr = %q, which holds %q of the password", stderr.String(), part)
		}
	}
}

// A --database-url the store's pool cannot parse is named by the flag, the one the operator set,
// and not by DATABASE_URL, which the store names, and with none of pgx's text, which quotes the
// password: one pgx itself cannot parse (a keyword DSN with spaces around password's "="), and one
// whose pool_min_conns or pool_max_conns the pool refuses, which pgx alone reads as a runtime
// parameter.
func TestRunNamesADatabaseURLPgxCannotParseByTheFlag(t *testing.T) {
	at := "@"
	for name, dsn := range map[string]string{
		"spaces around password's =": "host=db.invalid user=seed password = zqsecret0123 dbname=dispatch sslmode=requir",
		"a pool_min_conns of -x":     "host=127.0.0.1 port=1 user=seed password=zqsecret0123 pool_min_conns=-x",
		"a pool_max_conns of abc":    "postgres://seed:zqsecret0123" + at + "127.0.0.1:1/dispatch?pool_max_conns=abc",
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"--database-url", dsn}, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("run = %d, want 2; stderr %q", code, stderr.String())
			}
			if want := "dispatch-seed: connect to Postgres: --database-url cannot be parsed as a Postgres DSN"; !strings.HasPrefix(stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
			if strings.Contains(stderr.String(), "DATABASE_URL") || strings.Contains(stderr.String(), "zqsecret") {
				t.Errorf("stderr = %q, which names DATABASE_URL or holds part of the password", stderr.String())
			}
		})
	}
}

// A database URL given as an argument, not as --database-url, is refused as an unexpected argument
// without being quoted, since it holds the password, and the refusal points to --database-url.
func TestRunRefusesAnArgumentWithoutQuotingIt(t *testing.T) {
	at := "@"
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"postgres://dispatch:zqsecret0123" + at + "db.example/dispatch"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("run = %d, want 2; stderr %q", code, stderr.String())
	}
	if want := "dispatch-seed: 1 unexpected argument(s), not printed"; !strings.HasPrefix(stderr.String(), want) || !strings.Contains(stderr.String(), "--database-url") {
		t.Errorf("stderr = %q, want %q and a pointer to --database-url", stderr.String(), want)
	}
	if strings.Contains(stderr.String(), "zqsecret") || strings.Contains(stderr.String(), "db.example") {
		t.Errorf("stderr = %q, which quotes the argument", stderr.String())
	}
}

// A database URL Go's flag package refuses is named by the flag, never quoted: one given -scale as
// its value (`--scale --database-url=<dsn>`), one behind three dashes, one behind a dash alone,
// whose flag name is the URL, and one given a boolean flag as its value. Go's own output, which
// quotes the argument, is discarded.
func TestRunNamesAFlagItRefusesWithoutItsValue(t *testing.T) {
	at := "@"
	dsn := "postgres://dispatch:zqsecret0123" + at + "db.test/dispatch?sslmode=disable"
	for name, row := range map[string]struct {
		args []string
		want string
	}{
		"a DSN given -scale as its value": {[]string{"--scale", "--database-url=" + dsn}, "dispatch-seed: -scale was given a value it cannot read"},
		"three dashes":                    {[]string{"---database-url=" + dsn}, `dispatch-seed: "---database-url" has no flag's syntax`},
		"a DSN as a flag's name":          {[]string{"-" + dsn}, `dispatch-seed: an argument beginning with "-" is no flag dispatch-seed takes`},
		"a DSN given -no-migrate":         {[]string{"-no-migrate=" + dsn}, "dispatch-seed: -no-migrate was given a value it cannot read"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), row.args, &stdout, &stderr); code != 2 {
				t.Fatalf("run = %d, want 2; stderr %q", code, stderr.String())
			}
			if !strings.HasPrefix(stderr.String(), row.want) {
				t.Errorf("stderr = %q, want %q", stderr.String(), row.want)
			}
			if strings.Contains(stderr.String(), "zqsecret") || strings.Contains(stderr.String(), "db.test") {
				t.Errorf("stderr = %q, which quotes the argument", stderr.String())
			}
		})
	}
}

func TestRunRefusesInvalidScalesWithoutPrintingTheirValues(t *testing.T) {
	const credential = "731294"
	for _, value := range []string{"0", "-1", "NaN", "1001", credential} {
		t.Run(value, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{
				"--database-url", "postgres://seed@db.invalid/dispatch",
				"--scale", value,
			}, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--scale") {
				t.Errorf("invalid scale: exit=%d, stdout=%q, stderr=%q", code, stdout.String(), stderr.String())
			}
			if strings.Contains(stderr.String(), credential) {
				t.Error("the refusal disclosed the numeric argument")
			}
		})
	}
}

// --embedded-fraction is judged before anything connects: a value that is no fraction the seed
// can take - not above 0, above 1, or no number - is refused by the flag's name with status 2,
// and neither a database URL nor a numeric credential given as its value is printed. Seed refuses
// such a fraction before it opens the database too, without printing it. The database URL names
// a host that resolves nowhere, so a run that got past the judgment would fail on the connection
// instead, with another message and status 1.
func TestSeedEmbeddedFractionIsRefusedBeforeTheDatabaseIsOpened(t *testing.T) {
	const unreachable = "postgres://seed@db.invalid:5432/dispatch?connect_timeout=1"
	at := "@"
	secrets := []string{"zqsecret", "db.example", "918273645"}
	for name, value := range map[string]string{
		"zero":             "0",
		"below zero":       "-0.5",
		"above one":        "1.5",
		"a numeric secret": "918273645",
		"not a number":     "NaN",
		"a word":           "most",
		"empty":            "",
		"a database URL":   "postgres://seed:zqsecret0123" + at + "db.example/dispatch",
		"rounds to 0":      "1e-400",
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"--database-url", unreachable, "--embedded-fraction", value}, &stdout, &stderr)
			if code != 2 || !strings.HasPrefix(stderr.String(), "dispatch-seed: --embedded-fraction ") {
				t.Errorf("run = %d, stderr %q, want 2 and a refusal naming --embedded-fraction", code, stderr.String())
			}
			for _, secret := range secrets {
				if strings.Contains(stderr.String(), secret) {
					t.Errorf("stderr = %q, which quotes the argument", stderr.String())
				}
			}
		})
	}
	for _, fraction := range []float64{1.5, 918273645} {
		err := Seed(t.Context(), Options{DatabaseURL: unreachable, Scale: testScale, EmbeddedFraction: fraction, Out: io.Discard})
		if err == nil || !strings.HasPrefix(err.Error(), "the embedded fraction ") {
			t.Errorf("Seed with a fraction above 1: %v, want the fraction's refusal before the database is opened", err)
		} else if strings.Contains(err.Error(), "1.5") || strings.Contains(err.Error(), "918273645") || strings.Contains(err.Error(), "e+08") {
			t.Errorf("Seed's refusal %q quotes the fraction", err)
		}
	}
}

// --embedding-model given empty, or as spaces alone, is refused by the flag's name with status 2
// before anything connects, rather than taken for the default model the flag's absence means.
// The database URL names a host that resolves nowhere, so a run that got past the judgment would
// fail on the connection instead, with another message and status 1.
func TestRunRefusesAnEmptyEmbeddingModelBeforeTheDatabaseIsOpened(t *testing.T) {
	const unreachable = "postgres://seed@db.invalid:5432/dispatch?connect_timeout=1"
	for _, value := range []string{"", "  "} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"--database-url", unreachable, "--embedding-model", value}, &stdout, &stderr)
		if code != 2 || !strings.HasPrefix(stderr.String(), "dispatch-seed: --embedding-model ") {
			t.Errorf("--embedding-model %q: run = %d, stderr %q, want 2 and a refusal naming --embedding-model", value, code, stderr.String())
		}
	}
}

// TestRunRefusesAScaleBelowItsFloorBeforeWritingARow holds the command to refusing a --scale
// below minScale with status 2, on a refusal that names the range it takes, before it writes a
// row: a scale at which the default profile would seed a single issue, and one just below the
// floor, each run on a migrated database of its own, which refuseFilledDatabase must still find
// empty afterwards.
//
// Negative control: with run's check refusing only a --scale of 0 or below,
// `!(*scale > 0) || *scale > 1000`, the run at 0.00003 panics in writeIssueLinks on `index out of
// range [1] with length 1`, which ends the test binary, after it has committed 10 projects rows and
// 1 issues row; run alone, the subtest at 0.00009999 fails on `run at --scale 0.00009999 = 0, want
// 2; stderr ""` and on the database holding 10 projects and 2 issues rows.
func TestRunRefusesAScaleBelowItsFloorBeforeWritingARow(t *testing.T) {
	t.Parallel()
	for _, scale := range []string{"0.00003", "0.00009999"} {
		t.Run(scale, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"--database-url", databaseURLOf(t, database), "--scale", scale, "--no-migrate"}, &stdout, &stderr); code != 2 {
				t.Errorf("run at --scale %s = %d, want 2; stderr %q", scale, code, stderr.String())
			}
			if want := "dispatch-seed: --scale must be at least 0.0001 and at most 1000"; !strings.HasPrefix(stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
			if err := refuseFilledDatabase(t.Context(), database); err != nil {
				t.Errorf("after the run at --scale %s: %v", scale, err)
			}
		})
	}
}

func TestRunPlanRefusesADatabaseURL(t *testing.T) {
	at := "@"
	dsn := "postgres://seed:zqsecret0123" + at + "db.invalid/dispatch"
	for _, value := range []string{dsn, ""} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"--plan", "--database-url=" + value}, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 ||
			stderr.String() != "dispatch-seed: --database-url cannot be used with --plan\n" {
			t.Fatalf("run = %d, stdout %q, stderr %q; want a refusal naming only the flags", code, stdout.String(), stderr.String())
		}
	}
}

func TestRunPlanRefusesNoMigrate(t *testing.T) {
	for _, arg := range []string{"--no-migrate", "--no-migrate=false"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{arg, "--plan"}, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 ||
			stderr.String() != "dispatch-seed: --no-migrate cannot be used with --plan\n" {
			t.Fatalf("run = %d, stdout %q, stderr %q; want a refusal naming only the flags", code, stdout.String(), stderr.String())
		}
	}
}

func TestRunPlanPrintsEveryKindAndTheirSum(t *testing.T) {
	t.Setenv("DATABASE_URL", "not a Postgres DSN")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--plan", "--scale", "0.001"}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("run = %d, stderr %q; want exit 0 with no stderr", code, stderr.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &fields); err != nil || len(fields) != 3 {
		t.Fatalf("stdout = %q; want exactly one JSON object with three fields: %v", stdout.String(), err)
	}
	var got searchPlan
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode the plan: %v", err)
	}
	if got.Scale != 0.001 {
		t.Errorf("scale = %v, want 0.001", got.Scale)
	}
	// These are the searchable rows of the small seed, counted in PostgreSQL as
	// in TestPlanCountsEveryKindTheSeedWrites, not calculated by the planner.
	want := map[string]int{"issue": 20, "document_block": 567, "comment_block": 370, "message_block": 60, "ask_part": 80}
	if !maps.Equal(got.Kinds, want) {
		t.Errorf("kinds = %v, want %v", got.Kinds, want)
	}
	if got.Total != 1097 {
		t.Errorf("total = %d, want 1097", got.Total)
	}
}
