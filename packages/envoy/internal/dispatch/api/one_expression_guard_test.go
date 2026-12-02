//go:build !race

// A static check of the module's SQL, under the tag the source guards carry and for the same
// saving: it reads text - the SQL of every .sql file of the module - and opens no database and
// starts no goroutine, so the race detector has nothing here to watch. Behind the tag the race
// build neither compiles it nor walks packages/envoy a second time to run it.
//
// The tag is also what puts this check in the job its subject asks for. R15 of
// dispatch://INFRA-1066's spec has a test whose subject is a file's words run in a text-check job
// with a filter of its own, never inside a product suite; this one holds one SQL rule to one
// spelling, which is words. It arrived from main inside who_waits_test.go, a behaviour file of
// this package's Postgres-backed tests, as a subtest of TestOneExpressionDecidesWhoWaits - the
// one place a module-wide walk ran in the race build. Its job there was envoy-go-race-api, whose
// filter does not name packages/envoy/** and must not: an edit under packages/envoy/cmd or
// packages/envoy/infra reaches what this check reads while selecting no job that ran it, so the
// red landed on whatever pull request next touched that job's own closure, or on none. Here it is
// the text-check job's to run by name (ci_job_reads.py's TEXT_CHECK_TESTS, which also keeps it out
// of envoy-go's plain step), once per run of the router, under a filter that names the whole
// module - the read this file's //ci:reads line below declares.
//
// What it holds is the .sql half of the rule of dispatch://INFRA-1576's c-one-expression-decides
// that no read keeps a copy of the rule for which person an ask waits on; the code-rule analyzer
// askedofexpr holds the Go half, and TestOneExpressionDecidesWhoWaits in who_waits_test.go reads
// every answer for the same ask and the same person.

package api

//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/api/one_expression_guard_test.go#sqlFilesSpellingTheRule`, which `packages/envoy/internal/dispatch/api/one_expression_guard_test.go#TestNoMigrationSpellsWhoWaits` calls, walks packages/envoy and reads every .sql file it finds, its comments blanked, for a copy of the rule

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// sqlCode is a SQL text with its comments blanked, read by PostgreSQL's lexical rules, so that no
// text a statement runs is blanked with them:
//   - a line comment (`--`) ends at its line's end: a newline or a carriage return (scan.l's
//     non_newline);
//   - a quoted string ('…') and a quoted identifier ("…"), in each of which a doubled quote stands
//     for one, are kept whole, so a `--` or a `/*` in one starts no comment; in an escape string (E'…')
//     a backslash escapes the character after it, a quote among them;
//   - a block comment nests, and ends at the `*/` that closes its outermost `/*`;
//   - a dollar-quoted string ($$…$$ or $tag$…$tag$) has no escapes and ends at its first closing
//     tag. It is the body of a function or of a DO block, which PostgreSQL runs as SQL or as
//     PL/pgSQL, so it is read as SQL of its own: its comments are blanked and each ends at the
//     body's end at the latest, and its code and its strings are kept.
//
// Each comment becomes one space, so that two tokens it stood between stay apart.
func sqlCode(text string) string {
	var code strings.Builder
	code.Grow(len(text))
	for at := 0; at < len(text); {
		rest := text[at:]
		switch {
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexAny(rest, "\n\r")
			if end < 0 {
				end = len(rest)
			}
			code.WriteByte(' ')
			at += end
		case strings.HasPrefix(rest, "/*"):
			depth, end := 1, 2
			for end < len(rest) && depth > 0 {
				switch {
				case strings.HasPrefix(rest[end:], "/*"):
					depth, end = depth+1, end+2
				case strings.HasPrefix(rest[end:], "*/"):
					depth, end = depth-1, end+2
				default:
					end++
				}
			}
			code.WriteByte(' ')
			at += end
		case rest[0] == '\'' || rest[0] == '"':
			escapes := rest[0] == '\'' && at > 0 && (text[at-1] == 'E' || text[at-1] == 'e') &&
				(at < 2 || !sqlIdentifierByte(text[at-2]))
			end := quotedEnd(rest, escapes)
			code.WriteString(rest[:end])
			at += end
		case rest[0] == '$' && (at == 0 || !sqlIdentifierByte(text[at-1])) && sqlDollarTag(rest) != "":
			tag := sqlDollarTag(rest)
			body := rest[len(tag):]
			end := strings.Index(body, tag)
			closed := end >= 0
			if !closed {
				end = len(body)
			}
			code.WriteString(tag)
			code.WriteString(sqlCode(body[:end]))
			at += len(tag) + end
			if closed {
				code.WriteString(tag)
				at += len(tag)
			}
		default:
			code.WriteByte(rest[0])
			at++
		}
	}
	return code.String()
}

// quotedEnd is the length of the quoted string or identifier rest starts with, its closing quote
// included, or all of rest when it never closes. A doubled quote is a quote in it; with escapes, a
// backslash escapes the byte after it.
func quotedEnd(rest string, escapes bool) int {
	quote := rest[0]
	for end := 1; end < len(rest); end++ {
		switch {
		case escapes && rest[end] == '\\':
			end++
		case rest[end] == quote && end+1 < len(rest) && rest[end+1] == quote:
			end++
		case rest[end] == quote:
			return end + 1
		}
	}
	return len(rest)
}

// sqlDollarTag is the opening tag of the dollar-quoted string rest starts with ($$ or $tag$, a tag
// being an identifier with no `$`), or "" when rest starts none, as `$1`, a parameter, does not.
func sqlDollarTag(rest string) string {
	for end := 1; end < len(rest); end++ {
		switch c := rest[end]; {
		case c == '$':
			return rest[:end+1]
		case end == 1 && c >= '0' && c <= '9', !sqlIdentifierByte(c):
			return ""
		}
	}
	return ""
}

// sqlIdentifierByte is whether c may stand in an unquoted SQL identifier: a letter, a digit, `_`,
// `$`, or a byte of a character past ASCII.
func sqlIdentifierByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || (c >= '0' && c <= '9') || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

// The SQL lexical rules ruleNeedle reads, as PostgreSQL's lexer has them (src/backend/parser/scan.l):
//   - sqlSpace is a character of space between two tokens (scan.l's space). In the .sql count a
//     comment between two tokens is space too, since sqlCode blanks each comment to one space.
//   - sqlIdentifierCont is a character an unquoted identifier goes on with (ident_cont): a letter,
//     `_`, a digit, `$` and any character past ASCII. Its first character is any of these but a
//     digit or `$` (ident_start).
//   - sqlIdentifier is one identifier: unquoted; quoted, in which a doubled quote stands for one;
//     or quoted with Unicode escapes (U&"…"), with the UESCAPE clause that may follow it.
const (
	sqlSpace          = `[\t\n\v\f\r ]`
	sqlIdentifierCont = `a-z0-9_$\x{80}-\x{10FFFF}`
	sqlIdentifier     = `(?:[a-z_\x{80}-\x{10FFFF}][` + sqlIdentifierCont + `]*|(?:u&)?"(?:[^"]|"")*"(?:` +
		sqlSpace + `*uescape` + sqlSpace + `*'[^']')?)`
)

// ruleNeedle is the rule's needle, `coalesce(a.asked_of`, in each spelling SQL's lexical rules give
// it: `coalesce` in any case; any space; any number of qualifiers, each an identifier of any
// spelling (an alias, a table, a schema); and the column, unquoted in any case and read whole, or
// quoted, with or without U&. It does not decode a column whose quoted name spells a character
// with a Unicode escape (U&"asked\005fof"). The count of the module's .sql files reads it, and the
// code-rule analyzer askedofexpr reads the module's Go with the same needle.
var ruleNeedle = regexp.MustCompile(`(?i)\bcoalesce` + sqlSpace + `*\(` + sqlSpace + `*(?:` + sqlIdentifier +
	sqlSpace + `*\.` + sqlSpace + `*)*(?:asked_of(?:[^` + sqlIdentifierCont + `]|$)|(?:u&)?(?-i:"asked_of"))`)

// sqlRuleCount is the number of copies of the rule in a SQL text, read with its comments blanked
// (sqlCode).
func sqlRuleCount(text string) int {
	return len(ruleNeedle.FindAllStringIndex(sqlCode(text), -1))
}

// sqlFilesSpellingTheRule is each .sql file of the module that spells the rule (sqlRuleCount), as
// its path with the number of copies in it. A walk that read no migration would answer none for a
// reason other than there being none, so it fails the test instead.
func sqlFilesSpellingTheRule(t *testing.T) []string {
	t.Helper()
	copies := []string{}
	read, migrations := 0, 0
	migrationDir := filepath.Join(moduleRoot, "internal", "dispatch", "store", "migrations")
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		if filepath.Dir(path) == migrationDir {
			migrations++
		}
		if spelled := sqlRuleCount(string(text)); spelled > 0 {
			copies = append(copies, fmt.Sprintf("%s (%d)", filepath.ToSlash(path), spelled))
		}
		return nil
	}); err != nil {
		t.Fatalf("walk %s for .sql files: %v", moduleRoot, err)
	}
	if migrations == 0 {
		t.Fatalf("read %d .sql files and none of %s: the migrations this check holds were not seen", read, migrationDir)
	}
	return copies
}

// TestNoMigrationSpellsWhoWaits holds the module's .sql files to the one spelling of the rule for
// which person an ask waits on: no .sql file of the module spells it at all. The code-rule
// analyzer askedofexpr (internal/lint/askedofexpr) holds the module's Go to it: the six reads that
// name a person name the one constant, askedOfPersonExpression, and the rule and the join it
// reads are spelled once, in ask_rows.go. A migration is SQL Postgres runs as it stands - a view,
// a function, a backfill - so a copy of the rule there, the two-step `coalesce(a.asked_of,
// i.assignee)` above all, answers a reader another person while the Go passes. Comments are
// blanked first (sqlCode): an applied migration says what the rule was when it ran, and is never
// edited. The needle and the blanking are first held to what they must and must not count, so a
// needle or a blanking that missed a copy fails here.
func TestNoMigrationSpellsWhoWaits(t *testing.T) {
	t.Parallel()
	for _, planted := range []struct {
		sql     string
		spelled int
	}{
		{"select coalesce(a.asked_of, i.assignee) from asks a", 1},
		{"SELECT COALESCE( asks.asked_of , issues.assignee ) FROM asks", 1},
		{"select '--', coalesce(asked_of, assignee) from asks", 1},
		{"select coalesce(a.\"asked_of\", i.assignee) from asks a", 1},
		{"select coalesce(public.asks.asked_of, i.assignee) from asks", 1},
		// An escape string's backslash escapes the quote after it, so its `--` is text.
		{`select E'it\'s -- text', coalesce(a.asked_of, i.assignee) from asks a`, 1},
		// A quoted identifier is no comment either.
		{`select "a--b", coalesce(asked_of, assignee) from asks`, 1},
		{"-- coalesce(a.asked_of, i.assignee)\nselect 1", 0},
		{"/* coalesce(a.asked_of, i.assignee) */ select 1", 0},
		// A block comment nests, and ends at the `*/` of its outermost `/*`.
		{"/* outer /* inner */ coalesce(a.asked_of, i.assignee) */ select 1", 0},
		// A dollar-quoted body is SQL the function runs: its comments are blanked, its code read,
		// and a comment in it ends at the body's end.
		{"create function f() returns void language plpgsql as $$ begin -- coalesce(a.asked_of, i.assignee)\nend $$", 0},
		{"create function f() returns text language sql as $body$ select coalesce(a.asked_of, i.assignee) from asks a $body$", 1},
		{"select $q$ -- $q$, coalesce(a.asked_of, i.assignee) from asks a", 1},
		// A qualifier is any identifier PostgreSQL's lexer reads (scan.l): a quoted one holding a
		// doubled quote, which stands for one quote; an unquoted one with a character past ASCII or
		// a `$` in it; and a quoted one with Unicode escapes, with or without its UESCAPE clause.
		{`select coalesce("a""b".asked_of, 'fallback') from asks as "a""b"`, 1},
		{"select coalesce(ä.asked_of, 'fallback') from asks as ä", 1},
		{"select coalesce(a$1.asked_of, 'fallback') from asks as a$1", 1},
		{`select coalesce(U&"\00e4".asked_of, 'fallback') from asks as U&"\00e4"`, 1},
		{`select coalesce(U&"!00e4" UESCAPE '!'.asked_of, 'fallback') from asks as U&"!00e4" UESCAPE '!'`, 1},
		{`select coalesce(a.U&"asked_of", 'fallback') from asks a`, 1},
		// The same text wholly inside a line comment or a nested block comment is no copy.
		{"-- coalesce(\"a\"\"b\".asked_of, 'fallback')\nselect 1", 0},
		{"-- coalesce(ä.asked_of, 'fallback')\nselect 1", 0},
		{"/* outer /* inner */ coalesce(\"a\"\"b\".asked_of, 'fallback') */ select 1", 0},
		{"/* outer /* inner */ coalesce(ä.asked_of, 'fallback') */ select 1", 0},
		// A line comment ends at a carriage return as it does at a newline (scan.l's non_newline).
		{"-- a note\rselect coalesce(a.asked_of, i.assignee) from asks a", 1},
		// A name is read whole: asked_of with a character past ASCII, a `$` or a capital letter after
		// it is another column.
		{"select coalesce(a.asked_ofä, i.assignee) from asks a", 0},
		{"select coalesce(a.asked_of$, i.assignee) from asks a", 0},
		{"select coalesce(a.asked_ofX, i.assignee) from asks a", 0},
	} {
		if got := sqlRuleCount(planted.sql); got != planted.spelled {
			t.Errorf("the .sql count finds %d copies of the rule in %q, want %d", got, planted.sql, planted.spelled)
		}
	}
	if t.Failed() {
		return
	}
	if sqlCopies := sqlFilesSpellingTheRule(t); len(sqlCopies) > 0 {
		t.Fatalf("the rule is spelled in the SQL of %v, want it in no .sql file: askedOfPersonExpression names it once, in ask_rows.go",
			sqlCopies)
	}
}
