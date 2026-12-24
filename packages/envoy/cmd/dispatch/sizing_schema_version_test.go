package main

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var movedParentsShareLine = regexp.MustCompile(`(?m)^census: sizing share kind=block_parent_moved moved_by=\S+ writes_in_window=\d+ share_of_tuples=\S+ versions_read=(\d+) versions_unreadable=(\d+)`)

func subcommandOf(t *testing.T, binary, databaseURL string, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	command := exec.Command(binary, args...)
	command.Dir = home
	command.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "DATABASE_URL=" + databaseURL, "DISPATCH_NATS_DISABLED=1"}
	out, err := command.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	case err != nil:
		t.Fatalf("run %v: %v\n%s", args, err, out)
	}
	return 0, string(out)
}

func TestTheSizingCensusCountsADeclaredNewerVersionUnreadable(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	reads := pmdoc.SchemaVersion()
	for _, row := range []struct {
		name       string
		unknown    bool
		declares   int
		unreadable int
	}{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, unreadable: 1},
		{name: "an unknown element declaring nothing", unknown: true, unreadable: 1},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, unreadable: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				create table if not exists artifact_version_forms (
				  version_id uuid primary key,
				  text_form smallint,
				  delta_base integer,
				  delta jsonb,
				  text_sha256 bytea,
				  text_length integer,
				  schema_version integer
				);
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank) values
					('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			`); err != nil {
				t.Fatalf("seed issue CORE-1: %v", err)
			}
			var document string
			if err := database.Pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
				returning id::text
			`).Scan(&document); err != nil {
				t.Fatalf("create the document: %v", err)
			}
			second := "Intro.\n\nThe second paragraph.\n"
			if row.unknown {
				second += "\n:::test_newer_block{#newer-1}\nWritten by a newer build.\n:::\n"
			}
			var declared *int
			if row.declares > 0 {
				declared = &row.declares
			}
			for number, markdown := range []string{"Intro.\n\nThe first paragraph.\n", second} {
				if _, err := database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]')
				`, document, number+1, markdown); err != nil {
					t.Fatalf("write version %d of the document: %v", number+1, err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into document_indexed_versions (artifact_id, version) values ($1::uuid, $2)
				`, document, number+1); err != nil {
					t.Fatalf("record version %d indexed: %v", number+1, err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_version_forms (version_id, schema_version)
				select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 2`,
				document, declared); err != nil {
				t.Fatalf("declare version 2's schema version: %v", err)
			}

			code, out := subcommandOf(t, binary, database.Pool.Config().ConnString(), "census", "--store", "--sizing")
			if code == 2 || !strings.Contains(out, "\ncensus: sizing ok\n") {
				t.Fatalf("census --store --sizing exited %d without its growth pass's `census: sizing ok`, want the census taken:\n%s", code, out)
			}
			match := movedParentsShareLine.FindStringSubmatch(out)
			if match == nil {
				t.Fatalf("census --store --sizing printed no share line of the moved parents:\n%s", out)
			}
			read, _ := strconv.Atoi(match[1])
			unreadable, _ := strconv.Atoi(match[2])
			if read != 2 || unreadable != row.unreadable {
				t.Errorf("the sizing's replay read %d versions, %d of them unreadable; want the document's 2, %d of them unreadable:\n%s",
					read, unreadable, row.unreadable, match[0])
			}
		})
	}
}
<<<<<<< ours
||||||| base

// The store census's dangling counter judges each return the restore owes by the restore's own
// test of a person's removal (docs.ReturnDeclined), which reads the spec's stored versions newest
// first through the approval carry's reader (readSpecRemoval, approvedVersion). That reader admits
// a version by the schema version it declares before its parse (pmdoc.AdmitDeclared), and refuses
// a version that declares one this build does not read as newer content, as it refuses an element
// this build does not know. Each row is a database holding issue CORE-1, whose spec's version 1
// holds the ask block ask-a and whose version 2, a session's drop of that block, holds known
// elements alone or beside an element this build does not know, and declares nothing, this build's
// schema version or the one after it, written by SQL in its form row; the database gains the table
// of the versions' forms where it lacks it. An answered ask names block ask-a of the spec, whose
// block index holds no block of it, and a comment cites the block's old address, so the restore
// owes the ask a return. `census --store` runs over it in this process. Over a version 2 that
// declares a newer schema version or holds the unknown element, the census is not taken: it prints
// no report, writes under its label the newer-content refusal of version 2 as the judge of that
// return, and exits 2. Over a version 2 this build reads, the census is taken (not 2): no person's
// version left the block out, so the return stands, and the counter counts the comment's citation
// of the old address as returning.
func TestTheStoreCensusAnswersADeclaredNewerSpecVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	const entry = "the store census's judge of a returning ask (readSpecRemoval)"
	reads := pmdoc.SchemaVersion()
	for _, row := range []struct {
		name     string
		unknown  bool
		declares int
		newer    bool
	}{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	} {
		t.Run(entry+", "+row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				create table if not exists artifact_version_forms (
				  version_id uuid primary key,
				  text_form smallint,
				  delta_base integer,
				  delta jsonb,
				  text_sha256 bytea,
				  text_length integer,
				  schema_version integer
				);
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank) values
					('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			`); err != nil {
				t.Fatalf("seed issue CORE-1: %v", err)
			}
			var spec, specKey string
			if err := database.Pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
				returning id::text, ref_key
			`).Scan(&spec, &specKey); err != nil {
				t.Fatalf("create the spec: %v", err)
			}
			dropped := "# Spec\n\nThe store holds the corpus.\n"
			if row.unknown {
				dropped += "\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
			}
			for number, version := range []struct{ markdown, authors string }{
				{"# Spec\n\n:::ask{#ask-a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich store holds the corpus?\n:::\n", `[{"kind":"user","id":"alice"}]`},
				{dropped, `[{"kind":"session","id":"ses-drop"}]`},
			} {
				if _, err := database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1::uuid, $2, $3, $4::jsonb)
				`, spec, number+1, version.markdown, version.authors); err != nil {
					t.Fatalf("write version %d of the spec: %v", number+1, err)
				}
			}
			var declared *int
			if row.declares > 0 {
				declared = &row.declares
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_version_forms (version_id, schema_version)
				select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 2`,
				spec, declared); err != nil {
				t.Fatalf("declare version 2's schema version: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 2 where artifact_id = $1::uuid`, spec); err != nil {
				t.Fatalf("stand the spec's block index at version 2: %v", err)
			}
			var ask string
			if err := database.Pool.QueryRow(ctx, `
				insert into asks (issue_key, author, question, block_artifact_id, block_id, state, answer)
				values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which store holds the corpus?', $1::uuid, 'ask-a', 'answered',
				        jsonb_build_object('user', 'bob', 'text', 'The database.', 'selected', '[]'::jsonb, 'at', now()))
				returning id::text
			`, spec).Scan(&ask); err != nil {
				t.Fatalf("write the answered ask of block ask-a: %v", err)
			}
			writer := model.Actor{Kind: "system", ID: "census-schema-version-test"}
			at := time.Now().UTC()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write of the ask's node: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.AskNode(ask, "CORE", nil, writer, at)}, []graphstore.Tuple{{
				FromKind: graphstore.KindAsk, FromID: ask, Kind: graphstore.TupleAnswerState,
				ToKind: graphstore.KindValue, ToID: asks.StateAnswered,
				At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
			}}); err != nil {
				t.Fatalf("state the ask's node answered: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the ask's node: %v", err)
			}
			address := specKey + "#ask-a"
			if _, err := database.Pool.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '11111111-1111-4111-8111-111111111111', 'block', $1)
			`, address); err != nil {
				t.Fatalf("cite %s from a comment: %v", address, err)
			}
			work, err := graphcensus.ReadRestoreWork(ctx, database.Pool)
			if err != nil {
				t.Fatalf("read the restore's work: %v", err)
			}
			owed := []graphcensus.RestoreWork{{Shape: graphcensus.RestoreReturns, Issue: "CORE-1", Ask: ask, Address: address, BlockID: "ask-a", Spec: specKey}}
			if !slices.Equal(work, owed) {
				t.Fatalf("the restore's work is %+v, want %+v alone", work, owed)
			}

			var out, errOut bytes.Buffer
			code := census(ctx, []string{"--store"}, database.Pool.Config().ConnString(), &out, &errOut)
			if row.newer {
				refusal := "census: count the dangling citations: judge the return of ask " + ask + " of CORE-1: " + docs.ErrDocNewerContent.Error() + " (version 2: "
				if code != 2 || out.Len() != 0 || !strings.HasPrefix(errOut.String(), refusal) {
					t.Errorf("census --store over a spec whose version 2 holds %s exited %d, printed %q and wrote %q; want 2, no report and a line starting %q",
						row.name, code, out.String(), errOut.String(), refusal)
				}
				return
			}
			if code == 2 || errOut.Len() != 0 || !strings.Contains(out.String(), "census: dangling_citations moved=0 returning=1\n") {
				t.Errorf("census --store over a spec whose version 2 holds %s exited %d and wrote %q, printing:\n%s\nwant the census taken and the comment's citation of %s counted as returning",
					row.name, code, errOut.String(), out.String(), address)
			}
		})
	}
}
=======

func TestTheStoreCensusAnswersADeclaredNewerSpecVersionAsUnknownContent(t *testing.T) {
	t.Parallel()
	const entry = "the store census's judge of a returning ask (readSpecRemoval)"
	reads := pmdoc.SchemaVersion()
	for _, row := range []struct {
		name     string
		unknown  bool
		declares int
		newer    bool
	}{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	} {
		t.Run(entry+", "+row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				create table if not exists artifact_version_forms (
				  version_id uuid primary key,
				  text_form smallint,
				  delta_base integer,
				  delta jsonb,
				  text_sha256 bytea,
				  text_length integer,
				  schema_version integer
				);
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank) values
					('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			`); err != nil {
				t.Fatalf("seed issue CORE-1: %v", err)
			}
			var spec, specKey string
			if err := database.Pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
				returning id::text, ref_key
			`).Scan(&spec, &specKey); err != nil {
				t.Fatalf("create the spec: %v", err)
			}
			dropped := "# Spec\n\nThe store holds the corpus.\n"
			if row.unknown {
				dropped += "\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
			}
			for number, version := range []struct{ markdown, authors string }{
				{"# Spec\n\n:::ask{#ask-a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich store holds the corpus?\n:::\n", `[{"kind":"user","id":"alice"}]`},
				{dropped, `[{"kind":"session","id":"ses-drop"}]`},
			} {
				if _, err := database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1::uuid, $2, $3, $4::jsonb)
				`, spec, number+1, version.markdown, version.authors); err != nil {
					t.Fatalf("write version %d of the spec: %v", number+1, err)
				}
			}
			var declared *int
			if row.declares > 0 {
				declared = &row.declares
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_version_forms (version_id, schema_version)
				select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 2`,
				spec, declared); err != nil {
				t.Fatalf("declare version 2's schema version: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 2 where artifact_id = $1::uuid`, spec); err != nil {
				t.Fatalf("stand the spec's block index at version 2: %v", err)
			}
			var ask string
			if err := database.Pool.QueryRow(ctx, `
				insert into asks (issue_key, author, question, block_artifact_id, block_id, state, answer)
				values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which store holds the corpus?', $1::uuid, 'ask-a', 'answered',
				        jsonb_build_object('user', 'bob', 'text', 'The database.', 'selected', '[]'::jsonb, 'at', now()))
				returning id::text
			`, spec).Scan(&ask); err != nil {
				t.Fatalf("write the answered ask of block ask-a: %v", err)
			}
			writer := model.Actor{Kind: "system", ID: "census-schema-version-test"}
			at := time.Now().UTC()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write of the ask's node: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.AskNode(ask, "CORE", nil, writer, at)}, []graphstore.Tuple{{
				FromKind: graphstore.KindAsk, FromID: ask, Kind: graphstore.TupleAnswerState,
				ToKind: graphstore.KindValue, ToID: asks.StateAnswered,
				At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
			}}); err != nil {
				t.Fatalf("state the ask's node answered: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the ask's node: %v", err)
			}
			address := specKey + "#ask-a"
			if _, err := database.Pool.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '11111111-1111-4111-8111-111111111111', 'block', $1)
			`, address); err != nil {
				t.Fatalf("cite %s from a comment: %v", address, err)
			}
			work, err := graphcensus.ReadRestoreWork(ctx, database.Pool)
			if err != nil {
				t.Fatalf("read the restore's work: %v", err)
			}
			owed := []graphcensus.RestoreWork{{Shape: graphcensus.RestoreReturns, Issue: "CORE-1", Ask: ask, Address: address, BlockID: "ask-a", Spec: specKey}}
			if !slices.Equal(work, owed) {
				t.Fatalf("the restore's work is %+v, want %+v alone", work, owed)
			}

			var out, errOut bytes.Buffer
			code := census(ctx, []string{"--store"}, database.Pool.Config().ConnString(), &out, &errOut)
			if row.newer {
				refusal := "census: count the dangling citations: judge the return of ask " + ask + " of CORE-1: " + docs.ErrDocNewerContent.Error() + " (version 2: "
				if code != 2 || out.Len() != 0 || !strings.HasPrefix(errOut.String(), refusal) {
					t.Errorf("census --store over a spec whose version 2 holds %s exited %d, printed %q and wrote %q; want 2, no report and a line starting %q",
						row.name, code, out.String(), errOut.String(), refusal)
				}
				return
			}
			if code == 2 || errOut.Len() != 0 || !strings.Contains(out.String(), "census: dangling_citations moved=0 returning=1\n") {
				t.Errorf("census --store over a spec whose version 2 holds %s exited %d and wrote %q, printing:\n%s\nwant the census taken and the comment's citation of %s counted as returning",
					row.name, code, errOut.String(), out.String(), address)
			}
		})
	}
}
>>>>>>> theirs
