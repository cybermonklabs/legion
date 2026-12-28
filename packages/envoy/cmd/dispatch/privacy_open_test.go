package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPrivacyOpenPrintsWhatIsOpenAndExitsZeroOnlyWhereNothingIs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if err := database.FillKeysInBackground(ctx, slog.New(slog.DiscardHandler), clock.Real(), func(time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requirePrinted := func(stage string, moment time.Time, code int, printed string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		got := runSubcommand(ctx, []string{"privacy-open", "--before", moment.Format(time.RFC3339Nano)}, env, &stdout, &stderr)
		if got != code || stdout.String() != printed || stderr.Len() != 0 {
			t.Errorf("%s: exit %d, printed %q and on stderr %q, want exit %d and %q", stage, got, stdout.String(), stderr.String(), code, printed)
		}
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	asked, moment := now.UTC(), now.UTC().Add(-30*time.Minute).Truncate(time.Second)

	requirePrinted("with nothing open", moment, 0, "nothing from before "+moment.Format(time.RFC3339)+" is open\n")
	east := time.FixedZone("east", 7200)
	requirePrinted("asked in another time zone", moment.In(east), 0, "nothing from before "+moment.Format(time.RFC3339)+" is open\n")
	until := "requests from before can run until " + asked.Add(11*time.Minute).Format(time.RFC3339Nano) + "\n"
	requirePrinted("within the first 11 minutes", asked, 1, until)

	exec(`insert into pull_request_item_claim_marks (repo, number, created_at) values ('acme/widgets', 1, $1), ('acme/widgets', 2, $2)`,
		moment.Add(-time.Minute), moment.Add(-time.Hour))
	exec(`insert into pull_request_items (repo, number, item_claims_unread) values ('acme/widgets', 3, true)`)
	exec(`alter policy dispatch_row_security on comments rename to another`)
	requirePrinted("with marks, unread words and a table without its policy", moment, 1,
		"pull request issues: 2, oldest "+moment.Add(-time.Hour).Format(time.RFC3339)+"\n"+
			"pull request words: 1\n"+
			"row rules and keys: row security keys are not held by the database: comments has no row security, or lacks the policy dispatch_row_security\n")
	exec(`alter policy another on comments rename to dispatch_row_security`)
	exec(`delete from pull_request_items`)
	exec(`delete from pull_request_item_claim_marks`)

	held, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.WithoutCancel(ctx)) }()
	var began time.Time
	if err := held.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatal(err)
	}
	requirePrinted("with a transaction open", asked, 1, "transaction: 1, oldest "+began.UTC().Format(time.RFC3339)+"\n"+until)
}

func TestPrivacyOpenRefusesWhatItCannotAnswer(t *testing.T) {
	t.Parallel()
	const moment = "2026-12-28T04:00:00Z"
	for _, refused := range []struct {
		name     string
		args     []string
		database string
		code     int
		naming   string
	}{
		{"no moment", nil, "", 2, "--before"},
		{"a moment that is no time", []string{"--before", "yesterday"}, "", 2, "yesterday"},
		{"an argument too many", []string{"--before", moment, "WID"}, "", 2, "WID"},
		{"no database", []string{"--before", moment}, "", 1, "DATABASE_URL"},
		{"a database that does not answer", []string{"--before", moment}, "postgres://nobody@127.0.0.1:1/none?sslmode=disable", 1, "privacy-open: "},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := runSubcommand(t.Context(), append([]string{"privacy-open"}, refused.args...),
				envGetter(map[string]string{"DATABASE_URL": refused.database}), &stdout, &stderr)
			if code != refused.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), refused.naming) {
				t.Errorf("exit %d, printed %q and on stderr %q, want exit %d and %q on stderr alone", code, stdout.String(), stderr.String(), refused.code, refused.naming)
			}
		})
	}
}
