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
// listed.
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

// A text with a part the walk could not read (Unread) is not read whole by
// the parser, so a token that names the table decides it: a select that
// names claims only as a column, with an unread limit, is listed.
func TestSSAListsATextWithAnUnreadPartByItsTokens(t *testing.T) {
	t.Parallel()
	_, texts, err := walkSupersetTexts(t, supersetSource(`; "fmt"`, "func Send(ctx context.Context, tx querier, limit int) {\n"+
		"\ttx.Query(ctx, fmt.Sprintf(\"select claims from pod_releases where project = $1 limit %d\", limit))\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"select claims from pod_releases where project = $1 limit {limit}"}; !slices.Equal(texts, want) {
		t.Fatalf("the walk lists %q, want %q", texts, want)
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

// A text the scanner refuses, one whose string literal never ends, is
// refused at its send, naming the text.
func TestSSARefusesASendWhoseTextTheScannerRefuses(t *testing.T) {
	t.Parallel()
	const text = "select token from claims where token = 'open"
	source := sendOf(text)
	root, texts, err := walkSupersetTexts(t, source)
	refusesTheSend(t, root, source, err, texts)
	if !strings.Contains(err.Error(), strconv.Quote(text)) {
		t.Fatalf("the refusal does not name the text %q: %v", text, err)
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
// the texts of columnOnly: a text a send of the daemon carries meets neither a
// refusal of the scanner nor a miss of the audit. The dump's walker listed
// each text with a token that names the table, and columnOnly are main's
// statements whose parse trees name claims only as the column
// pod_releases.claims, which the listing's rule does not read.
func TestEachInventoryTextReadsTheTable(t *testing.T) {
	t.Parallel()
	const path = "../../store/testdata/claims-statements-at-main.txt"
	columnOnly := map[string]bool{"internal/store Store.RecordPodRelease 1": false, "internal/store podReleaseRecords 1": false}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	relation := newTableRelation("claims")
	read := 0
	for line := range strings.SplitSeq(strings.TrimRight(string(raw), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		read++
		tab := strings.LastIndexByte(line, '\t')
		key, text := line[:max(tab, 0)], line[tab+1:]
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
				want = []string{tc.text}
			}
			if !slices.Equal(texts, want) {
				t.Fatalf("the walk lists %q for %q, want %q", texts, tc.text, want)
			}
		})
	}
}

// An escaped string can spell the table without holding its bytes. These
// texts do not parse as SQL and contain no DO statement, so the scanner's
// conservative escape rule alone must list each send.
func TestSSAListsEscapedStringFragments(t *testing.T) {
	t.Parallel()
	for _, literal := range []string{`E'\x63laims'`, `U&'\0063laims'`, `U&'!0063laims' UESCAPE '!'`} {
		t.Run(literal, func(t *testing.T) {
			t.Parallel()
			text := "select token from " + literal
			if _, whole := wholeSQL(text); whole {
				t.Fatalf("the fragment %q must not parse as whole SQL", text)
			}
			_, texts, err := walkSupersetTexts(t, sendOf(text))
			if err != nil || !slices.Equal(texts, []string{text}) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, text)
			}
		})
	}
}

// A DO body can construct and execute SQL that no constant names. Every DO
// statement therefore refuses at its send, even if its body names no table.
func TestSSARefusesDOStatements(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"do $$ begin perform 1 from claims where state = 'ready'; end $$",
		"do $body$ begin delete from claims; end $body$",
		"do $$ begin execute format('select token from %s', 'cla' || 'ims'); end $$",
		"do $$ begin perform 1; end $$",
		"select 1; do $$ begin perform 1; end $$",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			source := sendOf(text)
			root, texts, err := walkSupersetTexts(t, source)
			refusesTheSend(t, root, source, err, texts)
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

// PostgreSQL joins newline-separated string pieces before executing SQL.
// The shared reader does the same across scanner tokens, including comments,
// nested SQL and an E prefix whose escapes occur only in a later piece.
func TestSSAListsContinuedStringConstants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		listed     bool
	}{
		{"table name across a line comment", "select table_to_xml('cla' -- note\n'ims'::regclass, true, false, '')", true},
		{"newline whitespace", "select 'cla' \t\n 'ims'", true},
		{"three pieces", "select 'cl'\n'a' -- note\n'ims'", true},
		{"block comment", "select 'cla' /* note */\n'ims'", true},
		{"nested block comment", "select 'cla' /* outer /* nested */ note */\n'ims'", true},
		{"nested SQL", "select $$select table_to_xml('cla' -- note\n'ims'::regclass, true, false, '')$$", true},
		{"doubled quotes", "select 'select ''cla' -- note\n'ims'''", true},
		{"continued E string", "select E'cla' -- note\n'ims'", true},
		{"escape in a later piece", "select E'cla' -- note\n" + `'\151ms'`, true},
		{"escape in a third piece", "select E'cl'\n'a' -- note\n" + `'\151ms'`, true},
		{"nested continued escape", "select $$select E'cla' -- note\n" + `'\151ms'$$`, true},
		{"another name", "select 'iss' -- note\n'ues'", false},
		{"joined inner comment", "select '/* cla' -- note\n'ims */'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(tc.text))
			var want []string
			if tc.listed {
				want = []string{flatten(tc.text)}
			}
			if err != nil || !slices.Equal(texts, want) {
				t.Fatalf("the walk gives %v and lists %q for %q, want %q", err, texts, tc.text, want)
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

// An unread number adjoining a digit makes the stand-in SQL invalid, but
// cannot hide a DO at any statement start. Comments and quoted semicolons
// do not create statement starts, nor does ON CONFLICT's DO.
func TestSSARefusesDOAfterUnreadNumbers(t *testing.T) {
	t.Parallel()
	const body = "do $$ begin execute 'delete from cla' || 'ims'; end $$; "
	for _, tc := range []struct {
		name, text string
		refused    bool
	}{
		{"leading DO", body + "select 1 limit 1%d", true},
		{"leading comments", "/* leading; do */ -- note\n" + body + "select 1 limit 1%d", true},
		{"later statement", "select 0; " + body + "select 1 limit 1%d", true},
		{"empty statements and comments", "; ; /* outer /* nested; */ note */ Do $$ begin perform 1; end $$; select 1 limit 1%d", true},
		{"invalid reading before DO", "select 1 limit 1%d; " + body, true},
		{"DO after ON CONFLICT", "insert into issues(id) values (1) on conflict do nothing; " + body + "select 1 limit 1%d", true},
		{"ON CONFLICT DO NOTHING", "insert into issues(id) values (1) on conflict do nothing; select 1 limit 1%d", false},
		{"ON CONFLICT DO UPDATE", "insert into issues(id) values (1) on conflict (id) do update set id = excluded.id; select 1 limit 1%d", false},
		{"quoted DO identifier", `select "do"; select 1 limit 1%d`, false},
		{"DO in a string", "select '; do'; select 1 limit 1%d", false},
		{"DO in a dollar string", "select $$; do$$; select 1 limit 1%d", false},
		{"DO in a block comment", "select 1 /* ; do */; select 1 limit 1%d", false},
		{"DO in a line comment", "select 1; -- do\nselect 1 limit 1%d", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "fmt"; "os"`, "func Send(ctx context.Context, tx querier, n int) {\n"+
				"\ttx.Query(ctx, fmt.Sprintf("+strconv.Quote(tc.text)+", n))\n}")
			source = strings.Replace(source, "func main() {}", "func main() { Send(context.Background(), nil, len(os.Args)) }", 1)
			root, texts, err := walkSupersetTexts(t, source)
			if tc.refused {
				refusesTheSend(t, root, source, err, texts)
			} else if err != nil || len(texts) != 0 {
				t.Fatalf("the walk gives %v and lists %q, want no refusal or listed text", err, texts)
			}
		})
	}
}
