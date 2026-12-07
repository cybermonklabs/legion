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

// A text reads the table where the scanner gives an identifier token that
// names it, whatever comes before it: a schema, quotes, ONLY, TABLE, COPY,
// TRUNCATE or a comment, so the walk lists each of these sends. A string
// literal is a token of its own, and claims_issue is another identifier, so
// the walk lists neither of the last two.
func TestSSAListsEachTextWhoseTokenNamesTheTable(t *testing.T) {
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
		{"select 'claims' from x", false},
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

// Each text of the inventory's dump reads the table, by the listing's rule
// and by the unread-use audit's: a text a send of the daemon carries meets
// neither a refusal of the scanner nor a miss of the audit.
func TestEachInventoryTextReadsTheTable(t *testing.T) {
	t.Parallel()
	const path = "../../store/testdata/claims-statements-at-main.txt"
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
		text := line[strings.LastIndexByte(line, '\t')+1:]
		if reads, err := relation.readsTable(text); err != nil || !reads {
			t.Errorf("the listing's rule gives %t, %v for the text %q of %s", reads, err, text, path)
		}
		if !relation.namesRelation(text) {
			t.Errorf("the unread-use audit's rule does not name the table as a relation in the text %q of %s", text, path)
		}
	}
	if read == 0 {
		t.Fatalf("%s holds no text", path)
	}
}
