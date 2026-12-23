package daemon

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// seedMigrations are the head's migrations a driver applies by name over an older side's own,
// before it seeds that side's store with the head's store code and boots the older daemon. The
// head's seed takes the project's tree lock (treelock.Exclusive, in OpenTreeLifecycle and
// AdmitClaim), whose function only 20261212082621_tree_locks makes, and it writes and reads back a
// default plan through records.Plan, which names plan_tasks.start_fresh, the column only
// 20261222023602_start_fresh adds. TestEachSeedMigrationAddsOnlyWhatTheOlderDaemonNeverReads holds
// every statement of each entry to one of two forms: a function created under a legion_ name that
// no other migration of the head creates, or a column added with a constant default and no
// constraint but not null. It reads the head's SQL alone, so that every supported older side never
// calls such a function, and reads and writes a table that gains such a column only by named
// columns, is checked by hand for each entry. An older side works only if its store then holds
// every column the seed writes or reads: one from before a head migration that adds such a column
// in a form this rule refuses fails at the seed with SQLSTATE 42703, after both builds.
var seedMigrations = []string{"20261212082621_tree_locks.up.sql", "20261222023602_start_fresh.up.sql"}

// olderSideStore is the set a driver applies before an older daemon boots: older, the older
// commit's own migrations, then, in the order names lists them, each of head's migrations named
// there whose version older does not hold. It answers that set and the names of the head's
// migrations it added. A name the head does not embed is refused, since no run could apply it.
func olderSideStore(older, head []migrations.Migration, names []string) ([]migrations.Migration, []string, error) {
	held := map[int]bool{}
	for _, migration := range older {
		held[migration.Version] = true
	}
	set := slices.Clone(older)
	var added []string
	for _, name := range names {
		at := slices.IndexFunc(head, func(migration migrations.Migration) bool { return migration.Name == name })
		if at < 0 {
			return nil, nil, fmt.Errorf("the head embeds no migration %s", name)
		}
		if held[head[at].Version] {
			continue
		}
		set = append(set, head[at])
		added = append(added, name)
		held[head[at].Version] = true
	}
	return set, added, nil
}

func TestAnOlderSideStoreTakesEachSeedMigrationOnce(t *testing.T) {
	t.Parallel()
	initial := migrations.Migration{Version: 1, Name: "0001_init.up.sql", SQL: "older"}
	treeLocks := migrations.Migration{Version: 20261212082621, Name: "20261212082621_tree_locks.up.sql", SQL: "head"}
	stepPullRequest := migrations.Migration{Version: 20261221215139, Name: "20261221215139_step_pull_request.up.sql", SQL: "older"}
	dropped := migrations.Migration{Version: 20261222013829, Name: "20261222013829_branch_start_mark_removed.up.sql", SQL: "head"}
	head := []migrations.Migration{initial, treeLocks, stepPullRequest, dropped}
	for _, tc := range []struct {
		name      string
		older     []migrations.Migration
		names     []string
		wantSet   []migrations.Migration
		wantAdded []string
	}{
		{
			name:      "an older side without the seed's migration takes it, and no other head migration",
			older:     []migrations.Migration{initial, stepPullRequest},
			names:     []string{treeLocks.Name},
			wantSet:   []migrations.Migration{initial, stepPullRequest, treeLocks},
			wantAdded: []string{treeLocks.Name},
		},
		{
			name:    "an older side that holds the seed's migration does not take it again",
			older:   []migrations.Migration{initial, treeLocks, stepPullRequest},
			names:   []string{treeLocks.Name},
			wantSet: []migrations.Migration{initial, treeLocks, stepPullRequest},
		},
		{
			name:      "a seed migration listed twice is taken once",
			older:     []migrations.Migration{initial, stepPullRequest},
			names:     []string{treeLocks.Name, treeLocks.Name},
			wantSet:   []migrations.Migration{initial, stepPullRequest, treeLocks},
			wantAdded: []string{treeLocks.Name},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			set, added, err := olderSideStore(tc.older, head, tc.names)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(set, tc.wantSet) || !slices.Equal(added, tc.wantAdded) {
				t.Fatalf("the older side's store is %v with %v added, want %v with %v added", set, added, tc.wantSet, tc.wantAdded)
			}
		})
	}
	t.Run("a name the head does not embed is refused", func(t *testing.T) {
		t.Parallel()
		if _, _, err := olderSideStore([]migrations.Migration{initial}, head, []string{"20261212082621_renamed.up.sql"}); err == nil {
			t.Fatal("a seed migration the head does not embed was taken")
		}
	})
	t.Run("the head embeds every seed migration", func(t *testing.T) {
		t.Parallel()
		embedded, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := olderSideStore(nil, embedded, seedMigrations); err != nil {
			t.Fatal(err)
		}
	})
}

// seedStatement is the shape of a statement seedMigrations' rule admits, as sqlStatements gives
// it: a function created under the legion_ prefix, never replaced (create or replace could change
// one the older daemon calls, and a name without the prefix could overload one of Postgres's own),
// or a column of one type word added with a constant default and at most not null, which the older
// daemon never names (a unique, a key or a reference would change how its table takes the older
// daemon's writes). Its one group is the created function's name, which seedRuleRefusal also holds
// to the rule.
var seedStatement = regexp.MustCompile(`^(?:create function (legion_[a-z0-9_]*)\(.*|` +
	`alter table (?:if exists )?[a-z_][a-z0-9_]* add column (?:if not exists )?[a-z_][a-z0-9_]* [a-z_][a-z0-9_]*(?:\[\])?(?: not null)? default (?:true|false|-?[0-9]+|'[^']*')(?: not null)?)$`)

// dollarTag opens and closes a dollar-quoted body: $$, or $fn$ with an ASCII tag.
var dollarTag = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)

// sqlStatements splits sql into its statements, each lower-cased with its whitespace folded and
// each dollar-quoted body read as the word body. A -- comment runs to its line's end (\n or \r),
// and no ; or -- inside a '…' string, a "…" name or a body ends a statement or starts a comment.
// It reads no other form, so a /* comment, a backslash in a string (as an E'…' escape writes one),
// a $ that opens no ASCII tag or that follows a name's byte, and an unclosed quote are errors, which
// the rule refuses, since this split could read them otherwise than Postgres's lexer does.
func sqlStatements(sql string) ([]string, error) {
	var statements []string
	var statement strings.Builder
	end := func() {
		if folded := strings.Join(strings.Fields(strings.ToLower(statement.String())), " "); folded != "" {
			statements = append(statements, folded)
		}
		statement.Reset()
	}
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case c == ';':
			end()
			i++
		case strings.HasPrefix(sql[i:], "--"):
			if j := strings.IndexAny(sql[i:], "\n\r"); j >= 0 {
				i += j
			} else {
				i = len(sql)
			}
		case strings.HasPrefix(sql[i:], "/*"):
			return nil, fmt.Errorf("a /* comment at byte %d", i)
		case c == '\'' || c == '"':
			j := i + 1
			for {
				k := strings.IndexByte(sql[j:], c)
				if k < 0 {
					return nil, fmt.Errorf("an unclosed %c at byte %d", c, i)
				}
				if c == '\'' && strings.ContainsRune(sql[j:j+k], '\\') {
					return nil, fmt.Errorf("a backslash in the string at byte %d", i)
				}
				j += k + 1
				if j == len(sql) || sql[j] != c {
					break
				}
				j++
			}
			statement.WriteString(sql[i:j])
			i = j
		case c == '$':
			tag := dollarTag.FindString(sql[i:])
			if tag == "" || i > 0 && nameByte(sql[i-1]) {
				return nil, fmt.Errorf("a $ this split does not read as a dollar quote at byte %d", i)
			}
			k := strings.Index(sql[i+len(tag):], tag)
			if k < 0 {
				return nil, fmt.Errorf("an unclosed %s body at byte %d", tag, i)
			}
			statement.WriteString(" body ")
			i += 2*len(tag) + k
		default:
			statement.WriteByte(c)
			i++
		}
	}
	end()
	return statements, nil
}

// nameByte is a byte Postgres reads inside a name, where a $ goes on with the name.
func nameByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// createdFunction is a function a migration creates or replaces, read from its lower-cased SQL with
// an unquoted schema dropped. A comment that names one counts too, which only makes the rule
// stricter.
var createdFunction = regexp.MustCompile(`create\s+(?:or\s+replace\s+)?function\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s*\(`)

// functionsElsewhere names each function that a migration of all but the one at version creates
// or replaces: an older side can hold a migration numbered above a seed, so a name any other
// migration gives can be one the older daemon calls.
func functionsElsewhere(all []migrations.Migration, version int) map[string]bool {
	names := map[string]bool{}
	for _, migration := range all {
		if migration.Version == version {
			continue
		}
		for _, found := range createdFunction.FindAllStringSubmatch(strings.ToLower(migration.SQL), -1) {
			names[found[1]] = true
		}
	}
	return names
}

// seedRuleRefusal says why seedMigrations' rule refuses sql, "" where it admits every statement.
// elsewhere names each function another migration creates.
func seedRuleRefusal(sql string, elsewhere map[string]bool) string {
	statements, err := sqlStatements(sql)
	if err != nil {
		return "it cannot be read: " + err.Error()
	}
	if len(statements) == 0 {
		return "it holds no statement"
	}
	for _, statement := range statements {
		admitted := seedStatement.FindStringSubmatch(statement)
		if admitted == nil {
			return fmt.Sprintf("%q is not a statement the rule admits", statement)
		}
		if elsewhere[admitted[1]] {
			return fmt.Sprintf("%q creates a function of a name another migration creates", statement)
		}
	}
	return ""
}

func TestEachSeedMigrationAddsOnlyWhatTheOlderDaemonNeverReads(t *testing.T) {
	t.Parallel()
	embedded, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range seedMigrations {
		at := slices.IndexFunc(embedded, func(migration migrations.Migration) bool { return migration.Name == name })
		if at < 0 {
			t.Fatalf("the head embeds no seed migration %s", name)
		}
		if refused := seedRuleRefusal(embedded[at].SQL, functionsElsewhere(embedded, embedded[at].Version)); refused != "" {
			t.Errorf("seed migration %s: %s", name, refused)
		}
	}
	other := []migrations.Migration{
		{Version: 1, SQL: "-- a comment\ncreate function legion_a(p int) returns int language sql as $$ select p $$;\n" +
			"CREATE OR REPLACE FUNCTION public.legion_b (p int) returns int language sql as $$ select p $$;\n"},
		{Version: 2, SQL: "create function legion_c(p int) returns int language sql as $$ select p $$;"},
		{Version: 3, SQL: "-- a later one\nCREATE FUNCTION legion_d(p int) returns int language sql as $$ select p $$;"},
	}
	want := map[string]bool{"legion_a": true, "legion_b": true, "legion_d": true}
	if names := functionsElsewhere(other, 2); !maps.Equal(names, want) {
		t.Errorf("functionsElsewhere at version 2 named %v, want %v: each other migration's, and not version 2's own", names, want)
	}
	elsewhere := map[string]bool{"legion_tree_scope": true}
	for _, tc := range []struct {
		name, sql string
		admitted  bool
	}{
		{name: "a function whose body holds semicolons", admitted: true,
			sql: "-- a comment; with a semicolon\ncreate function legion_f(p text) returns void language plpgsql as $$\nbegin\n  perform 1;\nend $$;\n"},
		{name: "a function whose tagged body holds semicolons and $$", admitted: true,
			sql: "create function legion_f() returns text language plpgsql as $fn$ begin perform 1; return '$$'; end $fn$;"},
		{name: "a column added with a constant default", admitted: true,
			sql: "alter table plan_tasks add column start_fresh boolean not null default false;"},
		{name: "a column added with no default", sql: "alter table plan_tasks add column start_fresh boolean;"},
		{name: "a column added unique", sql: "alter table plan_tasks add column x int unique default 0;"},
		{name: "a column added as a reference", sql: "alter table plan_tasks add column x text references issues default 'a';"},
		{name: "a function replaced", sql: "create or replace function legion_f() returns trigger language plpgsql as $$ begin return new; end $$;"},
		{name: "an overload of another migration's function", sql: "create function legion_tree_scope(p int) returns int language sql as $$ select p $$;"},
		{name: "a function without the legion_ prefix, as an overload of a built-in", sql: "create function length(p varchar) returns int language sql as $$ select 1 $$;"},
		{name: "a statement after a comment line inside a string",
			sql: "alter table plan_tasks add column note text not null default 'a\n-- '; drop table issues; select '\n';"},
		{name: "a statement after a $$ inside a string",
			sql: "alter table plan_tasks add column note text not null default '$$'; drop table issues; select '$$';"},
		{name: "a statement after a comment a carriage return ends",
			sql: "alter table plan_tasks add column x int not null default 0; -- note\rdrop table issues cascade;\n"},
		{name: "a statement hidden by a backslash in a string",
			sql: "create function legion_f(a text default E'\\'') returns void language sql as $$ select $$; drop table issues cascade; -- '"},
		{name: "a statement after a quoted name that holds --",
			sql: "create function legion_f(\"--\" int) returns int language sql as $$ select 1 $$; drop table issues cascade;"},
		{name: "a statement hidden by a /* comment",
			sql: "create function legion_f() returns int language sql as $$ select 1 $$ /* ' */; drop table issues cascade; -- '"},
		{name: "a column whose name holds $$",
			sql: "alter table plan_tasks add column x$$ boolean not null default false; drop table issues cascade; -- $$ not null default false"},
		{name: "a body whose tag is not ASCII",
			sql: "create function legion_f() returns int language sql as $é$ select 1 -- $é$; drop table issues cascade;"},
		{name: "an unclosed body", sql: "create function legion_f() returns int language sql as $$ select 1;"},
		{name: "a statement after an unclosed string",
			sql: "create function legion_f() returns int language sql as $$ select 1 $$ '; drop table issues cascade;"},
		{name: "a column added with a default the database computes", sql: "alter table issues add column at timestamptz not null default now();"},
		{name: "a column dropped", sql: "alter table issues drop column branch_started_generation;"},
		{name: "a column altered", sql: "alter table issues alter column rank set default '';"},
		{name: "a table made", sql: "create table stale_refresh_holds (claim_token text not null);"},
		{name: "a row written", sql: "insert into schema_version (version) values (1);"},
		{name: "nothing but comments", sql: "-- nothing\n"},
	} {
		if refused := seedRuleRefusal(tc.sql, elsewhere); (refused == "") != tc.admitted {
			t.Errorf("%s: the rule answered %q, want admitted %v", tc.name, refused, tc.admitted)
		}
	}
}
