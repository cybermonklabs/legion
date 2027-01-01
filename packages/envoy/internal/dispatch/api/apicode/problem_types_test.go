package apicode

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The conditions the routes declare for a name follow its meaning as one sentence, each condition
// once and sorted, and a name no route declares a condition for keeps its meaning alone.
func TestTheConditionsTheRoutesDeclareFollowAMeaningAsOneSentence(t *testing.T) {
	t.Parallel()
	meaning := map[string]string{}
	for _, item := range ProblemTypes(nil) {
		meaning[item.Code] = item.Meaning
	}
	declared := ProblemTypes([]Refusal{
		{Condition: IssueMissing, Code: AskNotFound},
		{Condition: AskMissing, Code: AskNotFound},
		{Condition: AskMissing, Code: AskNotFound},
		{Condition: IssueMissing, Code: DependencyCycle},
		{Condition: ProjectMissing, Code: ParentCycle},
	})
	if len(declared) != len(meaning) {
		t.Fatalf("ProblemTypes gives %d names with the routes' conditions, and %d without them", len(declared), len(meaning))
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

// The entry of a code that only a call under /api/internal answers says so, and no other entry does:
// the page of the problem types lists both.
func TestAnEntryOfAnInternalCodeSaysThatNoV2RouteAnswersIt(t *testing.T) {
	t.Parallel()
	internal := map[string]bool{}
	for _, code := range All() {
		if code.OnlyInternal() {
			internal[code.Name()] = true
		}
	}
	if len(internal) == 0 {
		t.Fatal("no code is declared with internalOnly")
	}
	for _, item := range ProblemTypes(nil) {
		if says := strings.Contains(item.Meaning, "Only a call under /api/internal answers it."); says != internal[item.Code] {
			t.Errorf("%s: says that only an internal call answers it = %t, want %t: %q", item.Code, says, internal[item.Code], item.Meaning)
		}
	}
}

// Meanings joined into one keep each sentence once, in the order it first appears.
func TestJoinedMeaningsHoldEachSentenceOnce(t *testing.T) {
	t.Parallel()
	if got, want := joinSentences([]string{"One is. Two is.", "Two is. Three is."}), "One is. Two is. Three is."; got != want {
		t.Errorf("joinSentences = %q, want %q", got, want)
	}
}

func meaninglessV2Codes(codes []Code) []string {
	var meaningless []string
	for _, code := range codes {
		if code.InV2() && strings.TrimSpace(code.Meaning()) == "" {
			meaningless = append(meaningless, fmt.Sprintf("%s declares no meaning, so its entry among the problem types says nothing of it", code))
		}
	}
	return meaningless
}

// Each code /api/v2 answers declares what it means, the text ProblemTypes gives under its name.
func TestEachV2CodeDeclaresAMeaning(t *testing.T) {
	t.Parallel()
	for _, meaningless := range meaninglessV2Codes(All()) {
		t.Error(meaningless)
	}
	t.Run("a v2 code with an empty meaning fails it, naming the code", func(t *testing.T) {
		t.Parallel()
		codes := All()
		index := slices.Index(codes, ParentCycle)
		codes[index].meaning = " "
		if found := meaninglessV2Codes(codes); len(found) != 1 || !strings.HasPrefix(found[0], ParentCycle.String()+" ") {
			t.Fatalf("All() with %s's meaning blank: findings %q, want one naming it", ParentCycle, found)
		}
	})
}
