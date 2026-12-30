package pgmigrate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func marked(sql string) string { return nonTransactionalMarker + "\n" + sql }

func readsAlike(t *testing.T, sql string) concurrentStatement {
	t.Helper()
	want, err := concurrentIndex(sql)
	if err != nil {
		t.Fatalf("concurrentIndex refuses %q: %v", sql, err)
	}
	got, err := scanConcurrentIndex(sql)
	if err != nil {
		t.Fatalf("scanner refuses %q, which concurrentIndex reads as %+v: %v", sql, want, err)
	}
	if got != want {
		t.Fatalf("scanner and concurrentIndex disagree on %q: scanner reads %+v, concurrentIndex reads %+v", sql, got, want)
	}
	return got
}

func scannerRefusesAlike(sql string) error {
	if got, err := concurrentIndex(sql); err == nil {
		return fmt.Errorf("concurrentIndex reads %q as %+v: want a refusal", sql, got)
	}
	got, err := scanConcurrentIndex(sql)
	if err == nil {
		return fmt.Errorf("scanner admits %q as %+v, which concurrentIndex refuses", sql, got)
	}
	if !strings.Contains(err.Error(), "non-transactional migration") {
		return fmt.Errorf("scanner refusal for %q does not say non-transactional migration: %w", sql, err)
	}
	return nil
}

// If this test fails because it is brittle, delete it.
func TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes(t *testing.T) {
	t.Parallel()
	t.Run("each marked migration of Dispatch's set", func(t *testing.T) {
		t.Parallel()
		files, err := filepath.Glob("../dispatch/store/migrations/*.up.sql")
		if err != nil || len(files) == 0 {
			t.Fatalf("list Dispatch's migrations: %v (%d files)", err, len(files))
		}
		read := 0
		for _, file := range files {
			text, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !nonTransactionalHeader(string(text)) {
				continue
			}
			read++
			t.Run(filepath.Base(file), func(t *testing.T) {
				readsAlike(t, string(text))
			})
		}
		if read == 0 {
			t.Fatalf("none of the %d migrations of Dispatch's set is marked non-transactional; the test read nothing", len(files))
		}
		t.Logf("read %d marked migrations of the %d of Dispatch's set", read, len(files))
	})
	long := strings.Repeat("Kind", 20)
	for _, tc := range []struct {
		name, sql            string
		index, schema, table string
	}{
		{"quoted identifiers", `create index concurrently if not exists "Things Kind" on "My Schema"."My ""Table""" (kind)`, "Things Kind", "My Schema", `My "Table"`},
		{"a mixed-case unquoted index, schema and table, and keywords in any case", "CREATE Index Concurrently IF NOT Exists Things_Kind ON MySchema.MyTable (kind)", "things_kind", "myschema", "mytable"},
		{"a quoted name longer than 63 bytes", `create index concurrently if not exists "` + long + `" on "` + long + `" (kind)`, long[:63], "", long[:63]},
		{"an unquoted name longer than 63 bytes, downcased and then cut", "create index concurrently if not exists " + long + " on Schema" + long + ".things (kind)", strings.ToLower(long)[:63], strings.ToLower("Schema" + long)[:63], "things"},
		{"a quoted name of two-byte characters past 63 bytes, cut on a character boundary", `create index concurrently if not exists "` + strings.Repeat("é", 40) + `" on things (kind)`, strings.Repeat("é", 31), "", "things"},
		{"a quoted name of three-byte characters past 63 bytes, cut on a character boundary", `create index concurrently if not exists "a` + strings.Repeat("€", 30) + `" on things (kind)`, "a" + strings.Repeat("€", 20), "", "things"},
		{"an unquoted name of multibyte characters past 63 bytes, its capitals past A-Z kept", "create index concurrently if not exists Ä" + strings.Repeat("É", 40) + " on things (kind)", "Ä" + strings.Repeat("É", 30), "", "things"},
		{"a four-byte character name past 63 bytes, cut on a character boundary", `create index concurrently if not exists things_kind on "` + strings.Repeat("😀", 20) + `" (kind)`, "things_kind", "", strings.Repeat("😀", 15)},
		{"a schema-qualified table", "create index concurrently if not exists things_kind on public.things (kind)", "things_kind", "public", "things"},
		{"a table with no schema", "create index concurrently if not exists things_kind on things (kind)", "things_kind", "", "things"},
		{"only without parentheses", "create index concurrently if not exists things_kind on only public.things (kind)", "things_kind", "public", "things"},
		{"only with parentheses", "create index concurrently if not exists things_kind on only (public.things) (kind)", "things_kind", "public", "things"},
		{"only with parentheses around a table with no schema", "create index concurrently if not exists things_kind on ONLY ( Things ) (kind)", "things_kind", "", "things"},
		{"a table followed by *", "create index concurrently if not exists things_kind on things * (kind)", "things_kind", "", "things"},
		{"quoted names that are keywords", `create index concurrently if not exists "on" on "only"."create" (kind)`, "on", "only", "create"},
		{"comments and space between the tokens, and a semicolon at the end", "create /* a /* nested */ comment */ index -- a line\nconcurrently if not exists things_kind\n\ton public . things (kind); -- done\n", "things_kind", "public", "things"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readsAlike(t, marked(tc.sql)).Build
			if got.Idxname != tc.index || got.Relation.Schemaname != tc.schema || got.Relation.Relname != tc.table || got.Unique {
				t.Errorf("both readers read index %q on %q.%q, unique %t, want index %q on %q.%q, not unique", got.Idxname, got.Relation.Schemaname, got.Relation.Relname, got.Unique, tc.index, tc.schema, tc.table)
			}
		})
	}
	for _, tc := range []struct {
		name, sql            string
		index, schema, table string
	}{
		{"a unique build", "create unique index concurrently if not exists things_kind on things (kind)", "things_kind", "", "things"},
		{"a unique build of two columns, in capitals, on a schema's table", "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS Events_Key_Project ON public.events (key, project_key)", "events_key_project", "public", "events"},
		{"a unique build with a comment between UNIQUE and INDEX", "create unique /* key */ index concurrently if not exists things_kind on only (things) (kind)", "things_kind", "", "things"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readsAlike(t, marked(tc.sql)).Build
			if got.Idxname != tc.index || got.Relation.Schemaname != tc.schema || got.Relation.Relname != tc.table || !got.Unique {
				t.Errorf("both readers read index %q on %q.%q, unique %t, want index %q on %q.%q, unique", got.Idxname, got.Relation.Schemaname, got.Relation.Relname, got.Unique, tc.index, tc.schema, tc.table)
			}
		})
	}
	for name, sql := range map[string]string{
		"unqualified":                           "drop index concurrently if exists things_kind",
		"qualified":                             "drop index concurrently if exists public.things_kind",
		"catalog qualified":                     "drop index concurrently if exists catalog.public.things_kind",
		"quoted names":                          `drop index concurrently if exists "My Schema"."My ""Index"""`,
		"quoted punctuation":                    `drop index concurrently if exists "a.;--/*"."index,; cascade"`,
		"long unquoted name":                    "drop index concurrently if exists " + strings.Repeat("Schema", 16) + "." + strings.Repeat("Kind", 20),
		"long quoted UTF-8 name":                `drop index concurrently if exists "` + strings.Repeat("é", 40) + `"`,
		"explicit restrict":                     "drop index concurrently if exists things_kind restrict",
		"semicolon and a comment":               "drop index concurrently if exists things_kind; -- done\n",
		"with comments and mixed-case keywords": "DROP /* a /* nested */ comment */ Index -- a line\nConcurrently IF Exists \"My Schema\" . \"My \"\"Index\"\"\" ReStRiCt; -- done\n",
	} {
		t.Run("drop "+name, func(t *testing.T) {
			t.Parallel()
			readsAlike(t, marked(sql))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheScannerRefusesEachShapeConcurrentIndexRefuses(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"a unique build without concurrently":     "create unique index if not exists things_kind on things (kind)",
		"a unique build without if not exists":    "CREATE UNIQUE INDEX CONCURRENTLY things_kind ON things (kind)",
		"no concurrently":                         "create index if not exists things_kind on things (kind)",
		"no if not exists":                        "create index concurrently things_kind on things (kind)",
		"no name":                                 "create index concurrently if not exists on things (kind)",
		"an empty quoted name":                    `create index concurrently if not exists "" on things (kind)`,
		"an unterminated quoted table":            `create index concurrently if not exists things_kind on "things`,
		"two statements":                          "create index concurrently if not exists things_kind on things (kind); create table leaked (id integer)",
		"a statement that is not an index build":  "create table leaked (id integer)",
		"transaction control":                     "begin",
		"no statement":                            "-- nothing\n",
		"only with an unclosed parenthesis":       "create index concurrently if not exists things_kind on only (things (kind)",
		"a head cut short before its table":       "create index concurrently if not exists things_kind on",
		"a concurrent build's head quoted as one": `"create" index concurrently if not exists things_kind on things (kind)`,
		"a drop with no name":                     "drop index concurrently if exists",
		"a drop with an empty quoted name":        `drop index concurrently if exists ""`,
		"a drop with an empty quoted schema":      `drop index concurrently if exists "".things_kind`,
		"a drop with an unterminated name":        `drop index concurrently if exists "things_kind`,
		"a drop with an unterminated name part":   `drop index concurrently if exists public."things_kind`,
		"a drop with no name after its dot":       "drop index concurrently if exists public.",
		"a drop with two restrict clauses":        "drop index concurrently if exists things_kind restrict restrict",
		"a drop with a quoted restrict clause":    `drop index concurrently if exists things_kind "restrict"`,
		"a drop without concurrently":             "drop index if exists things_kind",
		"a drop without if exists":                "drop index concurrently things_kind",
		"a drop with cascade":                     "drop index concurrently if exists public.things_kind cascade",
		"a drop of two indexes":                   `drop index concurrently if exists "My Schema"."My Index", other`,
		"a drop of another object":                "drop table if exists things_kind",
		"a drop and another statement":            "drop index concurrently if exists things_kind; select 1",
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := marked(sql)
			if err := scannerRefusesAlike(text); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestANameIsFoldedAndTruncatedAsPostgreSQLDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"unquoted case", "MiXeD_É", "mixed_É"},
		{"quoted case", `"MiXeD_É"`, "MiXeD_É"},
		{"doubled quote", `"r""oute"`, `r"oute`},
		{"63 ASCII bytes", strings.Repeat("A", 63), strings.Repeat("a", 63)},
		{"64 ASCII bytes", strings.Repeat("A", 64), strings.Repeat("a", 63)},
		{"quoted ASCII bytes", `"` + strings.Repeat("A", 64) + `"`, strings.Repeat("A", 63)},
		{"UTF8 fits", strings.Repeat("A", 61) + "é", strings.Repeat("a", 61) + "é"},
		{"UTF8 retained before truncation", strings.Repeat("A", 61) + "éZ", strings.Repeat("a", 61) + "é"},
		{"UTF8 crosses boundary", strings.Repeat("A", 62) + "é", strings.Repeat("a", 62)},
		{"quoted UTF8 crosses boundary", `"` + strings.Repeat("A", 62) + "é" + `"`, strings.Repeat("A", 62)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := headReader{sql: tc.text}
			if failure := lexSQL(tc.text, true, func(token sqlToken) { r.tokens = append(r.tokens, token) }, nil); failure != -1 {
				t.Fatalf("lexSQL(%q) failed at byte %d", tc.text, failure)
			}
			if name, err := r.name("a name"); err != nil || name != tc.want || r.at != len(r.tokens) {
				t.Errorf("name(%q) = (%q, %v) with %d of %d tokens read, want %q with all read", tc.text, name, err, r.at, len(r.tokens), tc.want)
			}
		})
	}
}
