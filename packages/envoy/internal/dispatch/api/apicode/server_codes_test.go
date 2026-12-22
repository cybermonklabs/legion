package apicode

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// sharedServerNames are the names two server codes carry on purpose, each with why.
var sharedServerNames = map[string]string{
	"GITHUB_LINK_FAILED": "one name the GitHub link answered at two statuses, 500 for a link it could not record and " +
		"502 for a GitHub that did not answer, and a refusal off the API keeps its bytes",
}

// serverNameClashes names each server or frame code of codes whose name an API code answers under
// either version, or another server or frame code carries but for sharedServerNames, and each name
// sharedServerNames admits that fewer than two codes carry.
func serverNameClashes(codes []Code) []string {
	owners := make(map[string]Code)
	for _, code := range codes {
		for _, name := range []string{code.Name(), code.V1Name()} {
			if name != "" {
				owners[name] = code
			}
		}
	}
	var clashes []string
	seen := make(map[string]Code)
	carriers := make(map[string]int)
	for _, code := range codes {
		name := code.ServerName() + code.FrameName()
		if name == "" {
			continue
		}
		carriers[name]++
		if other, taken := seen[name]; taken && sharedServerNames[name] == "" {
			clashes = append(clashes, fmt.Sprintf("%s names %s, which %s names too", code, name, other))
		}
		seen[name] = code
		if other, taken := owners[name]; taken {
			clashes = append(clashes, fmt.Sprintf("%s names %s, which the API code %s answers", code, name, other))
		}
	}
	for name, why := range sharedServerNames {
		if carriers[name] < 2 {
			clashes = append(clashes, fmt.Sprintf("sharedServerNames admits %s (%s), which %d server or frame code carries", name, why, carriers[name]))
		}
	}
	return clashes
}

// A name a server or a frame code carries names one code: no other declared code answers it under
// either version, and no two such codes share it but where sharedServerNames says why, so a client
// that reads a name reads one meaning.
func TestAServerOrFrameNameIsNoOtherCodes(t *testing.T) {
	t.Parallel()
	for _, clash := range serverNameClashes(All()) {
		t.Error(clash)
	}
	t.Run("a second code of a name, or an API code's name, fails it", func(t *testing.T) {
		scratch := []Code{
			{kind: serverKind, otherName: SigninFailed.ServerName(), otherStatus: http.StatusInternalServerError},
			{kind: frameKind, otherName: IssueNotFound.Name()},
		}
		if clashes := serverNameClashes(append(All(), scratch...)); len(clashes) != 2 {
			t.Fatalf("a scratch server code SIGNIN_FAILED 500 and a scratch frame code ISSUE_NOT_FOUND: clashes %q, want two", clashes)
		}
	})
}

func TestIsValidCodeShape(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		valid bool
	}{
		{"A", true},
		{"INTERNAL", true},
		{"PROOF_INVALID", true},
		{"ERROR_404", true},
		{"A_", true},
		{"A1", true},
		{strings.Repeat("A", 64), true},
		{strings.Repeat("A", 63) + "_", true},
		{strings.Repeat("A", 65), false},
		{strings.Repeat("A", 200), false},
		{"", false},
		{"1ABC", false},
		{"_ABC", false},
		{"abc", false},
		{"Abc", false},
		{"ABC-DEF", false},
		{"ABC DEF", false},
		{"ABC.DEF", false},
		{"ABC\n", false},
		{"ABC\x00", false},
		{`ABC"`, false},
		{"ÀBC", false},
		{"ABÇ", false},
		// KELVIN SIGN folds to a k, but is no upper-case ASCII letter.
		{"\u212a", false},
		// 64 bytes of two-byte runes, and 62 letters before one.
		{strings.Repeat("É", 32), false},
		{strings.Repeat("A", 62) + "É", false},
	} {
		if got := IsValidCodeShape(test.name); got != test.valid {
			t.Errorf("IsValidCodeShape(%q) = %t, want %t", test.name, got, test.valid)
		}
	}
}
