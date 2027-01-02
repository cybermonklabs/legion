package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func asReplica(t *testing.T, database *Store, statement string, arguments ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), statement, arguments...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func takeVersionWordsOut(t *testing.T, database *Store, artifactID string) {
	t.Helper()
	for _, table := range []string{"artifact_versions", "document_search"} {
		asReplica(t, database, `update `+table+` set search = null where artifact_id = $1::uuid`, artifactID)
	}
}

func storedVersionWords(t *testing.T, database *Store, artifactID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('version %s: %s', number, coalesce(search::text, 'none')) from artifact_versions where artifact_id = $1::uuid
		union all
		select format('newest, version %s: %s', number, coalesce(search::text, 'none')) from document_search where artifact_id = $1::uuid
		order by 1`, artifactID)
	if err != nil {
		t.Fatalf("read the stored words of %s: %v", artifactID, err)
	}
	words, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the stored words of %s: %v", artifactID, err)
	}
	return words
}

func queuedRows(t *testing.T, database *Store, table, kind string) (rows int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table}.Sanitize()+` where kind = $1`, kind).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", table, err)
	}
	return rows
}

func fillVersionWords(t *testing.T, database *Store, beside ...string) int {
	t.Helper()
	filled, err := database.FillVersionWords(t.Context(), beside...)
	if err != nil {
		t.Fatalf("FillVersionWords: %v", err)
	}
	return filled.Number
}

func makeVersionWords(t *testing.T, database *Store) {
	t.Helper()
	var known bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regprocedure('document_version_words(text)') is not null`).Scan(&known); err != nil {
		t.Fatalf("read whether the schema makes words after the save: %v", err)
	}
	for known && fillVersionWords(t, database) != 0 {
	}
}

func TestEachVersionWithoutWordsGetsTheWordsOfItsSaveOldestFirst(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	texts := []string{
		"# Rigging\n\nThe marlinspike lies aft.\n",
		"# Rigging\n\nThe marlinspike lies aft.\n\n:::ask{#q-one urgency=\"med\" multiple=\"false\"}\nWhich sextant do we keep?\n:::\n",
		"",
		"# Rigging\n\nThe belaying pin lies forward.\n",
	}
	document := seedPrimaryDocument(t, database, "DEM-1", texts...)
	if stored := storedVersionWords(t, database, document); slices.ContainsFunc(stored, func(words string) bool { return !strings.HasSuffix(words, ": none") }) {
		t.Errorf("the saves store the words %q, want none", stored)
	}
	asReplica(t, database, `update artifact_versions set search = document_version_words(markdown) where artifact_id = $1::uuid`, document)
	asReplica(t, database, `update document_search d set search = v.search from artifact_versions v
		where d.artifact_id = $1::uuid and v.artifact_id = d.artifact_id and v.number = d.number`, document)
	saved := storedVersionWords(t, database, document)
	sum := sha256.Sum256([]byte(texts[1]))
	execFixture(t, t.Context(), database, "keep version 2 as a difference", versions.DemoteStatement,
		versionID(t, database, document, 2), 3, string(versions.Encode(texts[2], texts[1])), sum[:], len(texts[1]))
	takeVersionWordsOut(t, database, document)
	for _, queue := range []string{"search_items_queue", "search_term_queue"} {
		execFixture(t, t.Context(), database, "empty "+queue, `delete from `+queue)
	}

	waiting, err := database.VersionsWithoutWords(t.Context(), versionID(t, database, document, 1))
	if err != nil {
		t.Fatal(err)
	}
	if waiting.Versions != 4 || waiting.Others != 3 || waiting.Bytes != int64(len(texts[0])+len(texts[3])) || waiting.Full {
		t.Errorf("the versions without words read %+v, want 4 of them, 3 beside the first, and the bytes of the texts stored whole", waiting)
	}
	var order []int
	for number := fillVersionWords(t, database); number != 0; number = fillVersionWords(t, database) {
		order = append(order, number)
	}
	if want := []int{1, 2, 3, 4}; !slices.Equal(order, want) {
		t.Errorf("the versions get their words in the order %v, want %v", order, want)
	}
	if got := storedVersionWords(t, database, document); !slices.Equal(got, saved) {
		t.Errorf("the words made after the save are\n%q\nwant those of the save\n%q", got, saved)
	}
	if items, terms := queuedRows(t, database, "search_items_queue", "document"), queuedRows(t, database, "search_term_queue", "document"); items != 0 || terms != 1 {
		t.Errorf("the words queue the document %d times for the present search and %d times for the word counts, want 0 and 1", items, terms)
	}
}

func versionID(t *testing.T, database *Store, artifactID string, number int) (id string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&id); err != nil {
		t.Fatalf("read the id of version %d: %v", number, err)
	}
	return id
}

func TestEachSaveWithoutWordsTellsThePresentSearch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	makeVersionWords(t, database)
	execFixture(t, t.Context(), database, "empty the queue of the present search", `delete from search_items_queue`)
	insertDocumentVersion(t, database, document, 2, "The sextant lies aft.")
	insertDocumentVersion(t, database, document, 3, "The belaying pin lies aft.")
	if got := queuedRows(t, database, "search_items_queue", "document"); got != 2 {
		t.Errorf("two saves without words queue the document %d times for the present search, want 2", got)
	}
	if first, second := fillVersionWords(t, database), fillVersionWords(t, database); first != 2 || second != 3 {
		t.Errorf("the words of versions %d and %d are made, want 2 and 3", first, second)
	}
	if got := queuedRows(t, database, "search_items_queue", "document"); got != 2 {
		t.Errorf("the words made later leave %d rows of the document in the queue, want the 2 of the saves", got)
	}
	var newest bool
	if err := database.Pool.QueryRow(t.Context(), `select number = 3 and search = document_version_words('The belaying pin lies aft.')
		from document_search where artifact_id = $1::uuid`, document).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if !newest {
		t.Error("document_search does not hold the words of the newest version")
	}
}

func TestAVersionWhoseBuilderStoppedGetsItsWordsFromAnotherOne(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.", "The sextant lies aft.")
	takeVersionWordsOut(t, database, document)
	builder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = builder.Rollback(context.WithoutCancel(t.Context())) }()
	if took, err := duty.TryTransactionLease(t.Context(), builder, versionWordsLease+versionID(t, database, document, 1)); err != nil || !took {
		t.Fatalf("take the lease of version 1: %t, %v", took, err)
	}
	if next, none := fillVersionWords(t, database), fillVersionWords(t, database); next != 2 || none != 0 {
		t.Errorf("beside a builder that works on version 1, the words of versions %d and %d are made, want 2 and then none", next, none)
	}
	if err := builder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fillVersionWords(t, database); got != 1 {
		t.Errorf("once that builder stopped, the words of version %d are made, want 1", got)
	}
}

const heldWordsLock = 7364

func TestNoWriteWaitsWhileTheWordsOfAVersionAreMade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "held: the marlinspike lies aft.")
	takeVersionWordsOut(t, database, document)
	execFixture(t, ctx, database, "hold the making of the words", fmt.Sprintf(`
		create or replace function public.document_version_words(p_text text) returns tsvector language plpgsql immutable strict as $$
		begin
		  if p_text like 'held:%%' then perform pg_advisory_xact_lock(%d); end if;
		  return public.search_vector('', public.search_document_text(p_text));
		end $$`, heldWordsLock))
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, heldWordsLock); err != nil {
		t.Fatal(err)
	}
	filled := make(chan error, 1)
	go func() {
		version, err := database.FillVersionWords(ctx)
		if err == nil && version.Number != 1 {
			err = fmt.Errorf("the words of version %d are made, want 1", version.Number)
		}
		filled <- err
	}()
	testwait.Until(t, "the words of version 1 to be in the making", func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where locktype = 'advisory' and objid = $1 and not granted
			and database = (select oid from pg_database where datname = current_database()))`, heldWordsLock).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local lock_timeout = '1s'`,
			`update artifact_versions set summary = 'Named meanwhile' where artifact_id = '` + document + `' and number = 1`,
			`insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + document + `', 2, 'The sextant lies aft.', '[]')`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Errorf("a write of the version and the next save of its document, while its words are made: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the words of version 1", filled); err != nil {
		t.Fatal(err)
	}
	makeVersionWords(t, database)
	var version, newest bool
	if err := database.Pool.QueryRow(ctx, `
		select v.summary = 'Named meanwhile' and v.search @@ 'marlinspik', d.number = 2 and d.search @@ 'sextant' and not d.search @@ 'marlinspik'
		  from artifact_versions v join document_search d on d.artifact_id = v.artifact_id
		 where v.artifact_id = $1::uuid and v.number = 1`, document).Scan(&version, &newest); err != nil {
		t.Fatal(err)
	}
	if !version || !newest {
		t.Errorf("version 1 has its words and its new name: %t; document_search has those of the next save alone: %t", version, newest)
	}
}

func TestASaveMayLeaveItsWordsOutWhileLittleTextWaitsForAShortTime(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	makeVersionWords(t, database)
	for _, waits := range []struct {
		name   string
		bytes  int
		age    time.Duration
		beside int
		want   bool
	}{
		{"no text", 0, 0, 0, true},
		{"a byte less than 3 MB", 3<<20 - 1, 0, 0, true},
		{"3 MB", 3 << 20, 0, 0, false},
		{"a short text for 2 seconds", 10, 2 * time.Second, 0, true},
		{"a short text for 6 seconds", 10, 6 * time.Second, 0, false},
		{"a short text beside 198 others", 10, 0, 198, true},
		{"a short text beside 199 others", 10, 0, 199, false},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			if waits.bytes > 0 {
				if _, err := tx.Exec(t.Context(), `update artifact_versions set search = null, markdown = repeat('a', $2), created_at = clock_timestamp() - $3::interval
					where artifact_id = $1::uuid`, document, waits.bytes, waits.age); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
				select $1::uuid, 1 + n, 'a', '[]' from generate_series(1, $2::int) n on conflict do nothing`, document, waits.beside); err != nil {
				return err
			}
			var may bool
			if err := tx.QueryRow(t.Context(), `select document_version_words_may_wait()`).Scan(&may); err != nil {
				return err
			}
			if may != waits.want {
				t.Errorf("while %s waits, one more save may leave its words out: %t, want %t", waits.name, may, waits.want)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", waits.name, err)
		}
	}
}

func TestASaveMakesItsOwnWordsOnlyWhereTooMuchTextWaits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	stored := func(number int) (words bool) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select v.search is not null from artifact_versions v join document_search d using (artifact_id, number)
			where v.artifact_id = $1::uuid and v.number = $2 and (v.search is null) = (d.search is null)
			  and coalesce(v.search = document_version_words(v.markdown), true)`, document, number).Scan(&words); err != nil {
			t.Fatalf("read whether version %d has its words: %v", number, err)
		}
		return words
	}
	if stored(1) {
		t.Error("with no text that waits, a save made the words of its version")
	}
	asReplica(t, database, `update artifact_versions set created_at = clock_timestamp() - interval '6 seconds' where artifact_id = $1::uuid`, document)
	insertDocumentVersion(t, database, document, 2, "The sextant lies aft.")
	if !stored(2) {
		t.Error("with a version that has waited for 6 seconds, a save left the words of its version out")
	}
	if filled := fillVersionWords(t, database); filled != 1 {
		t.Fatalf("the words of version %d are made, want 1", filled)
	}
	insertDocumentVersion(t, database, document, 3, strings.Repeat("The belaying pin lies aft. ", 3<<20/27+1))
	if stored(3) {
		t.Error("with no text that waits, a save made the words of its version of 3 MB")
	}
	insertDocumentVersion(t, database, document, 4, "The sextant lies forward.")
	if !stored(4) {
		t.Error("with 3 MB of text that waits, a save left the words of its version out")
	}
}
