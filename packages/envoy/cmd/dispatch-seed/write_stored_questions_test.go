package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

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
		{[]string{"--database-url-file", urlFile, "--no-migrate"}, "dispatch-seed: --no-migrate cannot be used with --stored-questions\n"},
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

// StoreQuestions refuses an ask whose cut text or whole question writes a mention, and one that has
// been edited, and writes nothing of it: revision 1, written as a first index, would keep the cut's
// block mention.
func TestStoreQuestionsRefusesAQuestionWhoseCutOrWholeTextWritesAMention(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	const mention = "writes a reference, a bare issue key or a #id"
	for _, row := range []struct {
		name, id, cut, whole string
		edited               bool
		refusal              string
	}{
		{"the cut ends in a bare key the whole question runs past", "5eed0000-0000-4000-a000-0000000000c1", "Ship it with ACME-1", "Ship it with ACME-1x builds", false, mention},
		{"the whole question writes a key the cut leaves out", "5eed0000-0000-4000-a000-0000000000c2", "Ship it", "Ship it with ACME-1 first", false, mention},
		{"the ask has been edited", "5eed0000-0000-4000-a000-0000000000c3", "Ship it", "Ship it today", true, "the ask has been edited"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into asks (id, issue_key, author, question, options, multiple, urgency, state, created_at, kind)
				values ($1::uuid, $2, '{"kind": "user", "id": "alice"}'::jsonb, $3, '[]'::jsonb, false, 'med', 'open', now(), 'question')`,
				row.id, textversionstest.Issue, row.cut); err != nil {
				t.Fatal(err)
			}
			if row.edited {
				if _, err := database.Pool.Exec(t.Context(), `
					insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, 2, 'ask.edited', '{"kind": "user", "id": "alice"}'::jsonb, jsonb_build_object('id', $2::text), false)`,
					textversionstest.Issue, row.id); err != nil {
					t.Fatal(err)
				}
			}
			line, err := json.Marshal(storedQuestion{ID: row.id, Question: row.whole})
			if err != nil {
				t.Fatal(err)
			}
			stored, err := StoreQuestions(t.Context(), database.Pool.Config().ConnString(), bytes.NewReader(line))
			if stored != 0 || err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("StoreQuestions = %d, %v; want 0 and %q", stored, err, row.refusal)
			}
			var question string
			if err := database.Pool.QueryRow(t.Context(), `select question from asks where id = $1::uuid`, row.id).Scan(&question); err != nil {
				t.Fatal(err)
			}
			if question != row.cut {
				t.Errorf("the ask's row holds %q after the refusal, want the cut %q", question, row.cut)
			}
		})
	}
}
