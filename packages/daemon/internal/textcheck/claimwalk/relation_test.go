package claimwalk

//ci:reads packages/daemon/internal/store/testdata/claims-statements-at-main.txt TestEachInventoryTextReadsTheTable reads each text through ../../store/testdata

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// sendOf is a main package whose function Send sends text through the
// querier's Query.
func sendOf(text string) string {
	return supersetSource("", "func Send(ctx context.Context, tx querier) {\n\ttx.Query(ctx, "+strconv.Quote(text)+")\n}")
}

// The parser reads each text as whole SQL. A relation of claims lists the
// send however the name is spelled and whatever comes before it: a schema,
// quotes, ONLY, TABLE, COPY, TRUNCATE or a comment. The string literal is read
// again as SQL and names claims; claims_issue is another table and is not
// listed. A NUL byte is read as a space, so libpg_query cannot stop before
// the relation that follows it.
func TestSSAListsEachSpellingOfTheTablesRelation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text   string
		listed bool
	}{
		{"select token from claims where token = $1", true},
		{"select token from public.claims", true},
		{`select token from "claims"`, true},
		{"table claims", true},
		{"select token from only claims", true},
		{"select token from/**/claims", true},
		{"select token from /* the claims */ claims", true},
		{"copy claims to stdout", true},
		{"truncate claims", true},
		{"select 'claims' from x", true},
		{"select 1\x00; select token from claims", true},
		{"select token from claims_issue", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(tc.text))
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.listed {
				want = []string{tc.text}
			}
			if !slices.Equal(texts, want) {
				t.Fatalf("the walk lists %q for a send of %q, want %q", texts, tc.text, want)
			}
		})
	}
}

// With no string naming the table, a text that parses as whole SQL reads the
// table only where its tree holds a relation of it, wherever that stands.
// An insert into pod_releases and a select from it name claims only as a
// column, so the walk lists neither; it lists the same insert into claims, a
// join, a CTE's body, a delete, an update, a sublink, a lock, a truncate and
// a copy of claims, each a relation of the table.
func TestSSAListsAParsedTextOnlyWhereItsTreeHoldsTheRelation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text   string
		listed bool
	}{
		{"insert into pod_releases (project, issue, claims) values ($1, $2, $3) on conflict (issue_release_id) where issue_release_id is not null do nothing returning id", false},
		{"select id, claims from pod_releases where project = $1 and claims <> ''", false},
		{"insert into claims (project, issue, claims) values ($1, $2, $3) on conflict (issue_release_id) where issue_release_id is not null do nothing returning id", true},
		{"select x from pod_releases join claims c on c.token = t.token", true},
		{"with held as (select token from claims where token = $1) select token from held", true},
		{"delete from public.claims where token = $1", true},
		{`update "claims" set state = $1 where token = $2`, true},
		{"select 1 from pod_releases where exists (select 1 from claims)", true},
		{"lock table claims", true},
		{"truncate claims", true},
		{"copy claims to stdout", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(tc.text))
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.listed {
				want = []string{tc.text}
			}
			if !slices.Equal(texts, want) {
				t.Fatalf("the walk lists %q for a send of %q, want %q", texts, tc.text, want)
			}
		})
	}
}

// sprintfSendOf is a main package whose function Send sends format formatted
// with Send's int parameter n, which no caller gives, so the walk does not
// read it: the text holds the span {n}.
func sprintfSendOf(format string) string {
	return supersetSource(`; "fmt"`, "func Send(ctx context.Context, tx querier, n int) {\n"+
		"\ttx.Query(ctx, fmt.Sprintf("+strconv.Quote(format)+", n))\n}")
}

// A text is judged by the tree of its one reading, the text the server reads
// with each span the walk wrote for a part it could not read replaced by a
// number. A select of claims with an unread limit parses so and is listed,
// with the span shown as {n}, and a select of pod_releases that names claims
// only as a column is not. An unread number where a relation must stand
// gives no tree, and refuses. Braces of SQL's own are never a span: a brace
// in a string and one in a comment, or two comments around a statement, are
// read as written, so each text below lists its relation of claims.
func TestSSAJudgesATextByItsOneReading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		want         []string
		refused      bool
	}{
		{"an unread limit", sprintfSendOf("select token from claims limit %d"), []string{"select token from claims limit {n}"}, false},
		{"a column beside an unread limit", sprintfSendOf("select claims from pod_releases where project = $1 limit %d"), nil, false},
		{"an unread number where a relation stands", sprintfSendOf("select token from %d"), nil, true},
		{"a brace in a string and one in a comment", sendOf("select token from claims where token = '{keep' -- }"), []string{flatten("select token from claims where token = '{keep' -- }")}, false},
		{"braces in comments around a statement", sendOf("select 1 /* { */; select token from claims /* } */"), []string{"select 1 /* { */; select token from claims /* } */"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, texts, err := walkSupersetTexts(t, tc.source)
			if tc.refused {
				refusesTheSend(t, root, tc.source, err, texts)
			} else if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
}

// The unread-use audit names the table as a relation in a constant that holds
// claims right after a comma, a column of pod_releases here. Where the walk
// reads the constant into the text of a send, the constant is read, though
// the walk does not list that text; where the constant reaches no send, in an
// unused package variable or as an argument of a function outside the input,
// it is an unread use.
func TestSSAUnreadUseAuditReadsAConstantOfAnUnlistedText(t *testing.T) {
	t.Parallel()
	const constant = "insert into pod_releases (project, claims) values ($1, $2)"
	for _, tc := range []struct {
		name, imports, body string
		unread              bool
	}{
		{"sent", "", "func Send(ctx context.Context, tx querier) {\n\ttx.Query(ctx, " + strconv.Quote(constant) + ")\n}", false},
		{"in an unused package variable", "", "var _ = " + strconv.Quote(constant), true},
		{"passed to a function outside the input", `; "strings"`, "func Check(s string) bool {\n\treturn strings.HasPrefix(s, " + strconv.Quote(constant) + ")\n}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource(tc.imports, tc.body))
			var unread *UnreadUses
			if len(texts) != 0 || errors.As(err, &unread) != tc.unread || !tc.unread && err != nil {
				t.Fatalf("the walk of the constant %s gives %v and lists %q, want no text and an unread use: %t", tc.name, err, texts, tc.unread)
			}
		})
	}
}

// The unread-use audit reads every string constant of the input, prose among
// them, so a constant names the table as a relation only where the name
// follows a relation word or the parser reads the constant as whole SQL that
// holds the relation: each of the first four constants reaches no send and
// fails the walk, the fourth a fragment that closes a string literal, and
// neither piece of prose does.
func TestSSAUnreadUseAuditNamesTheTableAsARelation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		constant string
		unread   bool
	}{
		{"select token from public.claims", true},
		{"create index claims_x on claims (token)", true},
		{"grant select on claims to someone", true},
		{"' or token in (select token from claims where true)", true},
		{"read claims: %w", false},
		{"replay the stored claims' terminal facts: %w", false},
	} {
		t.Run(tc.constant, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource("", "var _ = "+strconv.Quote(tc.constant)))
			var unread *UnreadUses
			if errors.As(err, &unread) != tc.unread || !tc.unread && err != nil {
				t.Fatalf("the walk of a constant %q that reaches no send gives %v and lists %q, want an unread use: %t", tc.constant, err, texts, tc.unread)
			}
		})
	}
}

// Each text of main's dump of the inventory's walk is named as a relation by
// the unread-use audit's rule, and reads the table by the listing's rule but
// the texts of columnOnly: a text a send of the daemon carries meets neither
// a refusal of the listing's rule nor a miss of the audit. columnOnly are
// main's statements whose parse trees name claims only as the column
// pod_releases.claims, which the listing's rule does not read. The dump
// shows each span the walk wrote as its label in braces, which Unread
// matches, so each match is marked again as a span (markSpan) before the
// rules read the text: as one whose value can start with '-', the sign under
// which the rules refuse more.
func TestEachInventoryTextReadsTheTable(t *testing.T) {
	t.Parallel()
	const path = "../../store/testdata/claims-statements-at-main.txt"
	columnOnly := map[string]bool{"internal/store Store.RecordPodRelease 1": false, "internal/store podReleaseRecords 1": false}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	relation := newTableRelation("claims", newLibpgReadings())
	read := 0
	for line := range strings.SplitSeq(strings.TrimRight(string(raw), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		read++
		tab := strings.LastIndexByte(line, '\t')
		key, text := line[:max(tab, 0)], line[tab+1:]
		text = Unread.ReplaceAllStringFunc(text, func(span string) string {
			return markSpan(span[1:len(span)-1], true)
		})
		_, column := columnOnly[key]
		if column {
			columnOnly[key] = true
		}
		if reads, err := relation.readsTable(text); err != nil || reads == column {
			t.Errorf("the listing's rule gives %t, %v for the text %q of %s, want %t", reads, err, text, path, !column)
		}
		if !relation.namesRelation(text) {
			t.Errorf("the unread-use audit's rule does not name the table as a relation in the text %q of %s", text, path)
		}
	}
	if read == 0 {
		t.Fatalf("%s holds no text", path)
	}
	for key, found := range columnOnly {
		if !found {
			t.Errorf("%s holds no text of %s", path, key)
		}
	}
}

// Every string constant is read again as SQL, regardless of the function
// that takes it. Inner strings can be SQL fragments or prose; a name in
// either lists the outer text, while a comment names no table.
func TestSSAListsSQLInsideStringConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		listed     bool
	}{
		{"query_to_xml", "select query_to_xml('select token from claims', true, false, '')", true},
		{"table_to_xml", "select table_to_xml('claims'::regclass, true, false, '')", true},
		{"dollar quoted body", "select $body$ begin delete from claims; end $body$", true},
		{"escape string", `select query_to_xml(E'select token from claims where state = \'ready\'', true, false, '')`, true},
		{"nested strings", "select $$select 'claims'$$", true},
		{"doubled quotes", "select 'select ''claims'''", true},
		{"inner column", "select 'select claims from pod_releases'", true},
		{"JSON key", `select token from issues where note = 'a JSON key {"claims": 1}'`, true},
		{"inner scanner refusal", "select 'claims/*'", true},
		{"literal the parser continues", "select 'cla' \t\n 'ims'", true},
		{"inner comment", "select '/* claims */'", false},
		{"outer column", "select claims from pod_releases", false},
		{"outer alias", "select token as claims from pod_releases", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(tc.text))
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.listed {
				want = []string{flatten(tc.text)}
			}
			if !slices.Equal(texts, want) {
				t.Fatalf("the walk lists %q for %q, want %q", texts, tc.text, want)
			}
		})
	}
}

// The scanner reads a Unicode escape string, U&'...' with or without
// UESCAPE, and a Unicode-escaped quoted name, U&"...", without decoding it,
// and the walk reads an E string's escape the same way, so each counts as
// possibly naming the table. Each text below spells claims only through an
// escape, so only the clause that counts the escape lists it: the outer
// U& string, its UESCAPE, the U&"..." name of an inner string, and an inner
// E string's backslash.
func TestSSAListsUnicodeEscapesInsideStringConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text string }{
		{"a Unicode escape string", `select table_to_xml(U&'\0063laims'::regclass, true, false, '')`},
		{"a Unicode escape string with UESCAPE", `select table_to_xml(U&'!0063laims' UESCAPE '!'::regclass, true, false, '')`},
		{"a Unicode-escaped name in an inner string", `select 'select token from U&"\0063laims"'`},
		{"an escape in an inner E string", `select query_to_xml(E'select token from \x63laims', true, false, '')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(tc.text))
			if want := []string{flatten(tc.text)}; err != nil || !slices.Equal(texts, want) {
				t.Fatalf("the walk gives %v and lists %q for %q, want %q", err, texts, tc.text, want)
			}
		})
	}
}

// A DO body can construct and execute SQL that no constant names. Every DO
// statement therefore refuses at its send, even if its body names no table,
// wherever it stands in the tree of the reading: after comments, after
// another statement or empty ones, or between two strings that hold braces
// of SQL's own, which the reading keeps as written. ON CONFLICT DO, and a DO
// in a quoted name, a string or a comment, are no DO statement and refuse
// nothing.
func TestSSARefusesDOStatements(t *testing.T) {
	t.Parallel()
	const body = "do $$ begin execute 'delete from cla' || 'ims'; end $$"
	for _, tc := range []struct {
		text    string
		refused bool
	}{
		{"do $$ begin perform 1 from claims where state = 'ready'; end $$", true},
		{"do $body$ begin delete from claims; end $body$", true},
		{"do $$ begin execute format('select token from %s', 'cla' || 'ims'); end $$", true},
		{"do $$ begin perform 1; end $$", true},
		{"select 1; do $$ begin perform 1; end $$", true},
		{"/* leading; do */ -- note\n" + body, true},
		{"; ; /* outer /* nested; */ note */ Do $$ begin perform 1; end $$", true},
		{"insert into issues(id) values (1) on conflict do nothing; " + body, true},
		{"select '{'; " + body + "; select '}'", true},
		{"insert into issues(id) values (1) on conflict do nothing", false},
		{"insert into issues(id) values (1) on conflict (id) do update set id = excluded.id", false},
		{`select "do"`, false},
		{"select '; do'", false},
		{"select $$; do$$", false},
		{"select 1 /* ; do */", false},
		{"select 1; -- do\nselect 1", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			source := sendOf(tc.text)
			root, texts, err := walkSupersetTexts(t, source)
			if tc.refused {
				refusesTheSend(t, root, source, err, texts)
			} else if err != nil || len(texts) != 0 {
				t.Fatalf("the walk gives %v and lists %q, want no refusal or listed text", err, texts)
			}
		})
	}
}

// A text whose reading pg_query_go's Parse does not read as whole SQL
// refuses at its send, whatever its tokens name: the walk reads no sent text
// by its tokens. PostgreSQL 18 joins string pieces continued across a
// comment, which the bundled parser refuses, and decodes an escaped string
// where a relation stands; a string literal that never ends, and a DO
// statement beside a number that a span adjoins, whose reading does not
// parse, refuse too.
func TestSSARefusesASendWhoseTextParsesInNoReading(t *testing.T) {
	t.Parallel()
	unreadNumber := supersetSource(`; "fmt"; "os"`, "func Send(ctx context.Context, tx querier, n int) {\n"+
		"\ttx.Query(ctx, fmt.Sprintf("+strconv.Quote("do $$ begin execute 'delete from cla' || 'ims'; end $$; select 1 limit 1%d")+", n))\n}")
	unreadNumber = strings.Replace(unreadNumber, "func main() {}", "func main() { Send(context.Background(), nil, len(os.Args)) }", 1)
	for _, tc := range []struct{ name, source string }{
		{"table name across a line comment", sendOf("select table_to_xml('cla' -- note\n'ims'::regclass, true, false, '')")},
		{"three pieces", sendOf("select 'cl'\n'a' -- note\n'ims'")},
		{"block comment", sendOf("select 'cla' /* note */\n'ims'")},
		{"nested block comment", sendOf("select 'cla' /* outer /* nested */ note */\n'ims'")},
		{"doubled quotes", sendOf("select 'select ''cla' -- note\n'ims'''")},
		{"continued E string", sendOf("select E'cla' -- note\n'ims'")},
		{"escape in a later piece", sendOf("select E'cla' -- note\n" + `'\151ms'`)},
		{"escape in a third piece", sendOf("select E'cl'\n'a' -- note\n" + `'\151ms'`)},
		{"another name", sendOf("select 'iss' -- note\n'ues'")},
		{"joined inner comment", sendOf("select '/* cla' -- note\n'ims */'")},
		{"escape string", sendOf(`select token from E'\x63laims'`)},
		{"Unicode escape string", sendOf(`select token from U&'\0063laims'`)},
		{"Unicode escape string with UESCAPE", sendOf(`select token from U&'!0063laims' UESCAPE '!'`)},
		{"unterminated string", sendOf("select token from claims where token = 'open")},
		{"DO beside an unread number", unreadNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, texts, err := walkSupersetTexts(t, tc.source)
			refusesTheSend(t, root, tc.source, err, texts)
		})
	}
}

// An inner string whose reading pg_query_go's Parse does not read as whole
// SQL names the table wherever it holds a single quote: PostgreSQL 18 joins
// string pieces continued across a comment, which the bundled parser
// refuses, so the pieces 'cla' and 'ims' of each inner string below spell
// claims to the server alone. An inner string whose reading parses, with an
// unread number of the outer text read as a number, or that holds no quote
// is read by its tokens alone, and those below name no table.
func TestSSAListsQuotedInnerStringsThatParseInNoReading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		want         []string
	}{
		{"nested continued literal", sendOf("select query_to_xml('select table_to_xml(''cla'' -- n\n''ims''::regclass, true, false, '''')', true, false, '')"),
			[]string{flatten("select query_to_xml('select table_to_xml(''cla'' -- n\n''ims''::regclass, true, false, '''')', true, false, '')")}},
		{"dollar-quoted continued literal", sendOf("select $$select table_to_xml('cla' -- note\n'ims'::regclass, true, false, '')$$"),
			[]string{flatten("select $$select table_to_xml('cla' -- note\n'ims'::regclass, true, false, '')$$")}},
		{"dollar-quoted continued escape", sendOf("select $$select E'cla' -- note\n" + `'\151ms'$$`),
			[]string{flatten("select $$select E'cla' -- note\n" + `'\151ms'$$`)}},
		{"inner string that parses", sendOf("select 'select ''cla'' || ''ims'''"), nil},
		{"inner string with no quote", sendOf("select 'select claims_issue from ('"), nil},
		{"inner string with an unread number", sprintfSendOf("select 'select ''cla'' limit %d'"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, tc.source)
			if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
}

// The unread-use audit reads inner strings by its own relation rule. A DO
// body or a nested SELECT that reaches no send is unread; a bare name, a
// column and a JSON key in an inner string are not relations.
func TestSSAUnreadUseAuditReadsSQLInsideStringConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text   string
		unread bool
	}{
		{"do $$ begin perform 1 from claims where state = 'ready'; end $$", true},
		{"select query_to_xml('select token from claims', true, false, '')", true},
		{"select $$select 'select token from claims'$$", true},
		{"select 'claims'", false},
		{"select 'select claims from pod_releases'", false},
		{`select 'a JSON key {"claims": 1}'`, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource("", "var _ = "+strconv.Quote(tc.text)))
			var unread *UnreadUses
			if len(texts) != 0 || errors.As(err, &unread) != tc.unread || !tc.unread && err != nil {
				t.Fatalf("the walk gives %v and lists %q, want an unread use: %t", err, texts, tc.unread)
			}
		})
	}
}

// Continued strings also reach the unread-use audit's shared reader. The
// joined value must name a relation, not merely a column or a bare name.
func TestSSAUnreadUseAuditReadsContinuedStringConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		unread     bool
	}{
		{"relation across a line comment", "select 'select token from cla' -- note\n'ims'", true},
		{"relation across whitespace", "select 'select token from cla' \t\n 'ims'", true},
		{"relation across nested comments", "select 'select token from cla' /* outer /* nested */ note */\n'ims'", true},
		{"nested relation", "select $$select 'select token from cla' -- note\n'ims'$$", true},
		{"continued escaped relation", "select E'select token from cla' -- note\n" + `'\151ms'`, true},
		{"nested continued escaped relation", "select $$select E'select token from cla' -- note\n" + `'\151ms'$$`, true},
		{"continued escaped quote", "select E'select token from cla' -- note\n" + `'\151ms where state = \'ready\''`, true},
		{"nested continued escaped quote", "select $$select E'select token from cla' -- note\n" + `'\151ms where state = \'ready\''$$`, true},
		{"bare name", "select 'cla' -- note\n'ims'", false},
		{"column", "select 'select cla' -- note\n'ims from pod_releases'", false},
		{"comment", "select '/* from cla' -- note\n'ims */'", false},
		{"another relation", "select 'select token from iss' -- note\n'ues'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, supersetSource("", "var _ = "+strconv.Quote(tc.text)))
			var unread *UnreadUses
			if len(texts) != 0 || errors.As(err, &unread) != tc.unread || !tc.unread && err != nil {
				t.Fatalf("the walk gives %v and lists %q, want an unread use: %t", err, texts, tc.unread)
			}
		})
	}
}
