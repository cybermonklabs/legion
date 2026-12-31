//go:build testhooks

package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
)

func runKeywordVersionsRestore(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"keyword-versions-restore"}, env, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestKeywordVersionsRestoreWritesEachWholeVectorBack(t *testing.T) {
	t.Parallel()
	database := openTemplate(t, restoreTemplate)
	parent := t
	var (
		whole, sweptVectors map[string]string
		cuts                []time.Time
		atCuts              []string
		narrowed            []string
		artifact, markdown  string
		number              int
		gone                []string
	)

	if !t.Run("the sweep narrows each replaced version and every cut answers as with each row whole", func(t *testing.T) {
		ctx := t.Context()
		whole = textversionstest.RowVectors(t, database)
		cuts = keywordFixtureCuts(t, database)
		atCuts = issueVersionsAtCuts(t, database, cuts)
		swept, err := textversions.SweepToEnd(ctx, database)
		if err != nil || swept.Narrowed == 0 || swept.KeptWhole == 0 {
			t.Fatalf("the sweep did %+v, %v; want rows narrowed and rows kept whole", swept, err)
		}
		requireIssueVersionsAtCuts(t, database, cuts, atCuts, "after the sweep")
		narrowed = textversionstest.MarkedKeys(t, database, "version")
		kept := textversionstest.MarkedKeys(t, database, "row")
		if len(narrowed) != swept.Narrowed || len(kept) != swept.KeptWhole {
			t.Fatalf("the sweep narrowed %d rows and kept %d whole; the table holds %d marked 'version' and %d marked 'row'",
				swept.Narrowed, swept.KeptWhole, len(narrowed), len(kept))
		}
		for _, special := range []struct {
			what    string
			version textversionstest.SpecVersion
		}{{"a differing stored document vector", restoreKinds.Differing}, {"no markdown", restoreKinds.NoMarkdown}} {
			marks := keywordSpecVersionMarks(t, database, special.version)
			if len(marks) == 0 || slices.ContainsFunc(marks, func(mark string) bool { return !strings.HasSuffix(mark, "=row") }) {
				t.Errorf("the issue rows that name the version with %s (%+v) are marked %v; want one or more, each 'row'", special.what, special.version, marks)
			}
		}
		sweptVectors = textversionstest.RowVectors(t, database)
		t.Logf("the sweep narrowed %d rows and kept %d whole; %d cuts compared", swept.Narrowed, swept.KeptWhole, len(cuts))
	}) {
		return
	}

	if !t.Run("beside a live process of this build it refuses and writes nothing", func(t *testing.T) {
		const commit = "restore0commit"
		registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
			Commit: commit, SigningKeys: []string{"keyword-versions-restore-test-key"},
		}, nil)
		if err != nil {
			t.Fatalf("register a live server process of this build: %v", err)
		}
		parent.Cleanup(func() {
			if err := registration.Deregister(context.Background()); err != nil {
				parent.Errorf("deregister the live server process of this build: %v", err)
			}
		})
		code, out := runKeywordVersionsRestore(t, database)
		if code != 1 || !strings.Contains(out, "keyword-versions-restore: written=0 failed=0 stale=0\n") ||
			!strings.Contains(out, "keyword-versions-restore: refused: ") || !strings.Contains(out, registration.ID+" (commit "+commit+", started ") {
			t.Fatalf("keyword-versions-restore beside a live process of this build: exit %d, want exit 1 naming %s (commit %s) and writing nothing:\n%s",
				code, registration.ID, commit, out)
		}
		if !maps.Equal(textversionstest.RowVectors(t, database), sweptVectors) || !slices.Equal(textversionstest.MarkedKeys(t, database, "version"), narrowed) {
			t.Fatalf("keyword-versions-restore wrote while it refused:\n%s", out)
		}
		t.Logf("the refused run printed:\n%s", out)
	}) {
		return
	}

	textversionstest.HoldSpecVectors(t, database)

	if !t.Run("with one spec vector gone it writes every other narrowed version in one transaction and names the rows it left", func(t *testing.T) {
		ctx := t.Context()
		middle := narrowed[len(narrowed)/2]
		if err := database.Pool.QueryRow(ctx, `
			select v.spec_artifact_id::text, v.spec_version, av.markdown
			  from search_text_versions v join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
			 where v.kind = 'issue' and v.id || '/' || v.event_seq = $1`, middle).Scan(&artifact, &number, &markdown); err != nil {
			t.Fatalf("read the spec version %s names: %v", middle, err)
		}
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(s.id || '/' || s.event_seq order by s.id, s.event_seq)
			  from search_text_versions_spec s join search_text_versions v on v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
			 where s.spec_vector = 'version' and v.spec_artifact_id = $1::uuid and v.spec_version = $2`, artifact, number).Scan(&gone); err != nil {
			t.Fatalf("read the rows that name spec version %d of %s: %v", number, artifact, err)
		}
		if len(gone) == 0 || len(gone) > 10 {
			t.Fatalf("%d rows marked 'version' name spec version %d of %s (%v); the line names ten at most, and the test needs one to ten", len(gone), number, artifact, gone)
		}
		for _, statement := range []string{
			`update artifact_versions set markdown = null where artifact_id = $1::uuid and number = $2`,
			`update artifact_versions set search = null where artifact_id = $1::uuid and number = $2`,
		} {
			if _, err := database.Pool.Exec(ctx, statement, artifact, number); err != nil {
				t.Fatalf("take away the vector of spec version %d of %s: %v", number, artifact, err)
			}
		}
		code, out := runKeywordVersionsRestore(t, database)
		want := fmt.Sprintf("keyword-versions-restore: written=%d failed=%d stale=0 failed_rows=%s\n", len(narrowed)-len(gone), len(gone), strings.Join(gone, ","))
		if code != 1 || !strings.Contains(out, want) {
			t.Fatalf("keyword-versions-restore with spec version %d of %s gone: exit %d, want exit 1 and the line %q:\n%s", number, artifact, code, want, out)
		}
		left := textversionstest.MarkedKeys(t, database, "version")
		if !slices.Equal(left, gone) || len(textversionstest.MarkedKeys(t, database, "row")) != 0 {
			t.Fatalf("after the restore the table holds the 'version' marks %v and %d 'row' marks; want the marks of %v alone",
				left, len(textversionstest.MarkedKeys(t, database, "row")), gone)
		}
		t.Logf("the run with a spec vector gone printed:\n%s", out)

		var written []string
		for _, key := range narrowed {
			if !slices.Contains(left, key) {
				written = append(written, key)
			}
		}
		var transactions int
		if err := database.Pool.QueryRow(ctx, `
			select count(distinct v.xmin::text)
			  from search_text_versions v
			 where v.kind = 'issue' and v.id || '/' || v.event_seq = any($1::text[])`,
			written).Scan(&transactions); err != nil {
			t.Fatalf("read the transactions that wrote the restored rows: %v", err)
		}
		if transactions != 1 {
			t.Errorf("the restore wrote %d rows in %d transactions; want one, since they fit one batch of the restore's default bounds", len(written), transactions)
		}
	}) {
		return
	}

	t.Run("with the vector back it writes those rows, then nothing, and each row and each cut is as before the sweep", func(t *testing.T) {
		if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`, artifact, number, markdown); err != nil {
			t.Fatalf("give spec version %d of %s its markdown back: %v", number, artifact, err)
		}
		code, out := runKeywordVersionsRestore(t, database)
		if want := fmt.Sprintf("keyword-versions-restore: written=%d failed=0 stale=0\n", len(gone)); code != 0 || !strings.Contains(out, want) {
			t.Fatalf("keyword-versions-restore with the vector back: exit %d, want exit 0 and the line %q:\n%s", code, want, out)
		}
		if code, out := runKeywordVersionsRestore(t, database); code != 0 || !strings.Contains(out, "keyword-versions-restore: written=0 failed=0 stale=0\n") {
			t.Fatalf("keyword-versions-restore over a table with no mark: exit %d, want exit 0 writing nothing:\n%s", code, out)
		}
		if marks := len(textversionstest.MarkedKeys(t, database, "version")) + len(textversionstest.MarkedKeys(t, database, "row")); marks != 0 {
			t.Fatalf("after the restore the table holds %d marks; want none", marks)
		}
		restored := textversionstest.RowVectors(t, database)
		kinds := map[string]int{}
		var differing []string
		for key, vector := range whole {
			kind, _, _ := strings.Cut(key, "/")
			kinds[kind]++
			if restored[key] != vector {
				differing = append(differing, key)
			}
		}
		slices.Sort(differing)
		if len(differing) > 0 || len(restored) != len(whole) {
			t.Errorf("after the restore the table holds %d rows, of which %d hold another vector than before the sweep (the first: %v); want its %d rows each as it was",
				len(restored), len(differing), differing[:min(len(differing), 10)], len(whole))
		}
		for _, post := range []string{"comment", "message", "ask"} {
			if kinds[post] == 0 {
				t.Errorf("the table held no %s row before the sweep (its rows by kind: %v); the fixture must hold one", post, kinds)
			}
		}
		requireIssueVersionsAtCuts(t, database, cuts, atCuts, "after the restore")
		t.Logf("once the vector was back the restore wrote %d rows; each row, by kind %v, holds its vector from before the sweep; %d cuts compared",
			len(gone), kinds, len(cuts))
	})
}

func keywordFixtureCuts(t *testing.T, database *store.Store) []time.Time {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct created_at from events order by 1`)
	if err != nil {
		t.Fatalf("read the events' times: %v", err)
	}
	cuts, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(cuts) == 0 {
		t.Fatalf("read the events' times: %d, %v; want some", len(cuts), err)
	}
	return cuts
}

func issueVersionsAtCuts(t *testing.T, database *store.Store, cuts []time.Time) []string {
	t.Helper()
	answers := make([]string, len(cuts))
	for index, cut := range cuts {
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(r.id || '/' || r.event_seq || '=' || md5(r.search::text), ',' order by r.id, r.event_seq), '')
			  from `+store.TextVersions{Cut: cut}.SQL()+` r
			 where r.kind = 'issue'`).Scan(&answers[index]); err != nil {
			t.Fatalf("read the issue versions at %s: %v", cut, err)
		}
	}
	return answers
}

func requireIssueVersionsAtCuts(t *testing.T, database *store.Store, cuts []time.Time, want []string, when string) {
	t.Helper()
	got := issueVersionsAtCuts(t, database, cuts)
	var differing []string
	for index, cut := range cuts {
		if got[index] != want[index] {
			differing = append(differing, cut.UTC().Format(time.RFC3339Nano))
		}
	}
	if len(differing) > 0 {
		t.Errorf("%s the relation answers %d of the fixture's %d cuts otherwise than with every row whole, the first at %v",
			when, len(differing), len(cuts), differing[:min(len(differing), 5)])
	}
}

func keywordSpecVersionMarks(t *testing.T, database *store.Store, version textversionstest.SpecVersion) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select v.id || '/' || v.event_seq || '=' || coalesce(s.spec_vector, '')
		  from search_text_versions v
		  left join search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq
		 where v.kind = 'issue' and v.id = $1 and v.spec_artifact_id = $2::uuid and v.spec_version = $3
		 order by v.id, v.event_seq`, version.Issue, version.Artifact, version.Number)
	if err != nil {
		t.Fatalf("read the marks of the issue rows that name %+v: %v", version, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks of the issue rows that name %+v: %v", version, err)
	}
	return marks
}
