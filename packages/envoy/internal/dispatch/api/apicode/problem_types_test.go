package apicode

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// The conditions the routes declare for a name follow its meaning as one sentence, each condition
// once and sorted, and a name no route declares a condition for keeps its meaning alone.
func TestTheConditionsTheRoutesDeclareFollowAMeaningAsOneSentence(t *testing.T) {
	t.Parallel()
	plain, err := ProblemTypes(nil)
	if err != nil {
		t.Fatal(err)
	}
	meaning := map[string]string{}
	for _, item := range plain {
		meaning[item.Code] = item.Meaning
	}
	declared, err := ProblemTypes([]Refusal{
		{Condition: IssueMissing, Code: AskNotFound},
		{Condition: AskMissing, Code: AskNotFound},
		{Condition: AskMissing, Code: AskNotFound},
		{Condition: IssueMissing, Code: DependencyCycle},
		{Condition: ProjectMissing, Code: ParentCycle},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(declared) != len(plain) {
		t.Fatalf("ProblemTypes gives %d names with the routes' conditions, and %d without them", len(declared), len(plain))
	}
	reached := 0
	for _, item := range declared {
		want := meaning[item.Code]
		switch item.Code {
		case AskNotFound.Name():
			want, reached = want+" Routes answer it for: ask missing; issue missing.", reached+1
		case ParentCycle.Name():
			want, reached = want+" Routes answer it for: issue missing; project missing.", reached+1
		}
		if item.Meaning != want {
			t.Errorf("%s's meaning = %q, want %q", item.Code, item.Meaning, want)
		}
	}
	if reached != 2 {
		t.Errorf("ProblemTypes gives %d of %s and %s, want both", reached, AskNotFound.Name(), ParentCycle.Name())
	}
}

// Meanings joined into one keep each sentence once, in the order it first appears.
func TestJoinedMeaningsHoldEachSentenceOnce(t *testing.T) {
	t.Parallel()
	if got, want := joinSentences([]string{"One is. Two is.", "Two is. Three is."}), "One is. Two is. Three is."; got != want {
		t.Errorf("joinSentences = %q, want %q", got, want)
	}
}

// Every code reads its meaning from a declaration of its own: apicode embeds the file that declares
// it, a package-level var of one name holds the call that makes it, and no other code is made in
// that var, whose meaning the page would then read for both.
func TestEveryCodeReadsTheMeaningOfADeclarationOfItsOwn(t *testing.T) {
	t.Parallel()
	if _, err := ProblemTypes(nil); err != nil {
		t.Fatal(err)
	}
}

// The page of problem types takes a code's meaning from the doc comment of the var that declares
// it, from the sentence that begins with the code's identifier to the end of that paragraph: a
// comment that describes a run of codes, a group's comment, a later paragraph and a sentence that
// begins with a longer identifier are not its meaning.
func TestAMeaningStartsAtTheSentenceThatBeginsWithTheCodesIdentifier(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, src, ident, want string }{
		{
			name: "a section line, then the code's own sentence",
			src: `
	// The refusals writeHandlerError answers from graphstore's write checks: both versions'
	// write paths reach writeHandlerError, so both answer each code alike.
	// AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot
	// distinguish the credential's author, as with the deployment's shared bearer.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)
`,
			ident: "AuthorNamesNobody",
			want:  "AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot distinguish the credential's author, as with the deployment's shared bearer.",
		},
		{
			name: "a section comment above the first code of a run",
			src: `
	// The objects a v2 path names that have no not-found code of their own under /api/v1, each
	// the 404 of a path whose object does not exist (dispatch://INFRA-4071/spec R7). The broker's
	// ids answer the broker's own 404 as one of these.
	AskNotFound               = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
	AgentTokenNotFound        = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
`,
			ident: "AskNotFound",
			want:  "",
		},
		{
			name: "the var group's comment",
			src: `
	AgentTokenNotFound = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
`,
			ident: "AgentTokenNotFound",
			want:  "",
		},
		{
			name: "a later paragraph",
			src: `
	// InternalError is a failure of the server's own.
	//
	// Its name is not the code's.
	InternalError = both("INTERNAL", http.StatusInternalServerError)
`,
			ident: "InternalError",
			want:  "InternalError is a failure of the server's own.",
		},
		{
			name: "another identifier that the code's begins",
			src: `
	// InvalidAskBlock refuses an ask block.
	InvalidAsk = both("INVALID_ASK", http.StatusBadRequest)
`,
			ident: "InvalidAsk",
			want:  "",
		},
	} {
		src := "package apicode\n\n// The codes of the row.\nvar (" + row.src + ")\n"
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "codes.go", src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		line := 1 + strings.Count(src[:strings.Index(src, "\t"+row.ident+" ")], "\n")
		ident, doc, found := declarationAt(fset, file, line)
		if !found || ident != row.ident {
			t.Errorf("%s: the declaration at line %d is %q, %t, want %s", row.name, line, ident, found, row.ident)
			continue
		}
		if got := docMeaning(doc, ident); got != row.want {
			t.Errorf("%s: meaning = %q, want %q", row.name, got, row.want)
		}
	}
}
