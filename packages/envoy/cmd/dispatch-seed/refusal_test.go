package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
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

// --stored-questions writes nothing but the questions it reads, so it refuses every flag of the
// seed's data set; the database comes from one flag, and a --database-url-file it cannot read is
// refused without its value, which can be a database URL given in the file's place.
func TestRunStoredQuestionsRefusesTheSeedsFlags(t *testing.T) {
	t.Parallel()
	urlFile := filepath.Join(t.TempDir(), "database-url")
	if err := os.WriteFile(urlFile, []byte("postgres://seed@db.invalid/dispatch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := "@"
	for _, row := range []struct {
		args    []string
		refusal string
	}{
		{[]string{"--database-url-file", urlFile, "--scale", "2"}, "dispatch-seed: --scale cannot be used with --stored-questions\n"},
		{[]string{"--database-url-file", urlFile, "--profile", "expert-press"}, "dispatch-seed: --profile cannot be used with --stored-questions\n"},
		{[]string{"--database-url-file", urlFile, "--plan"}, "dispatch-seed: --plan cannot be used with --stored-questions\n"},
		{[]string{"--database-url-file", urlFile, "--database-url", "postgres://seed@db.invalid/dispatch"}, "dispatch-seed: give the database as --database-url or --database-url-file, not both\n"},
		{[]string{"--database-url-file", "postgres://seed:zqsecret0123" + at + "db.invalid/dispatch"}, "dispatch-seed: --database-url-file names no file this command can read; the value is not printed, since it can be a database URL and its password\n"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"--stored-questions"}, row.args...), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.String() != row.refusal {
			t.Fatalf("run %q = %d, stdout %q, stderr %q; want %q", row.args, code, stdout.String(), stderr.String(), row.refusal)
		}
	}
}

// If this test fails because it is brittle, delete it.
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
	want := map[string]int{"issue": 20, "document_block": 567, "comment_block": 370, "message_block": 60, "ask_part": 80}
	if !maps.Equal(got.Kinds, want) {
		t.Errorf("kinds = %v, want %v", got.Kinds, want)
	}
	if got.Total != 1097 {
		t.Errorf("total = %d, want 1097", got.Total)
	}
}

// The stored-questions step writes revision 1 as a first index, which keeps every block mention the
// cut text left, so it refuses a question whose cut or whole text writes one, resolved or not.
func TestAStoredQuestionThatWritesAMentionIsRefused(t *testing.T) {
	t.Parallel()
	for question, refused := range map[string]bool{
		"A reviewer reads the dispatch thread and checks the decision": false,
		"Read dispatch://AB-12 first":                                  true,
		"Read dispatch://AB-1":                                         true,
		"AB-12 waits on this":                                          true,
		"See #b-q1 above":                                              true,
	} {
		if got := writesMention(question); got != refused {
			t.Errorf("writesMention(%q) = %v, want %v", question, got, refused)
		}
	}
}
