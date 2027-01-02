package going

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// A plan call's refusal repeats a plan's own words, and no word of another error, also where that
// error holds a plan's refusal: the text around it can be an upstream's.
func TestAPlanCallsRefusalRepeatsOnlyThePlansOwnWords(t *testing.T) {
	t.Parallel()
	agent := &AgentListener{S: &core.Server{}}
	own := goingplan.Refusal{Reason: "the issue's claim changed while the plan was checked"}
	named := apirefusal.AgentError(apicode.AgentRowSkipped, "a required change did not land", "")
	for _, row := range []struct {
		name string
		err  error
		code apicode.Code
		text string
	}{
		{"a plan's refusal", own, apicode.AgentCallRefused, own.Reason},
		{"an agent refusal under another error", fmt.Errorf("store the plan: %w", named), apicode.AgentRowSkipped, "a required change did not land"},
		{"a plan's refusal under another error", fmt.Errorf("https://user:planted-secret@upstream.example: %w", own), apicode.AgentCallFailed, "the server could not answer the agent's call request; its log names the fault"},
	} {
		refused := agent.planCallRefusal("run", row.err)
		if !refused.HasCode(row.code) || refused.Message != row.text {
			t.Errorf("%s: answered %q, want %q", row.name, refused, apirefusal.AgentError(row.code, row.text, ""))
		}
	}
}

func TestARowThatItsRouteRefusedNotesEachProject(t *testing.T) {
	t.Parallel()
	row := agentwire.CallRequest{Kind: agentwire.KindRoute, Row: &agentwire.PlanRow{}}
	for status, every := range map[int]bool{http.StatusConflict: true, http.StatusOK: false} {
		if noted := notedSources(row, "", agentwire.CallAnswer{Status: status}, nil); noted.Every != every {
			t.Errorf("a row whose route answered %d notes %+v, want each project that the caller sees: %t", status, noted, every)
		}
	}
}

// A run notes the same projects of an answer as the project key expression finds in the whole
// answer, where keys stand beside each other, in longer runs of capitals and digits, in prose, and
// in random texts of the bytes around keys (a fixed seed, so a failure repeats).
func TestANotedAnswerNamesTheProjectsTheKeyExpressionFinds(t *testing.T) {
	t.Parallel()
	texts := []string{
		"",
		"A",
		"AB",
		"see INFRA-12 and BET-3, then GO9",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
		"9AB A1 aBC Ab x",
		"INFRA-1INFRA-2_OPS.DOCS:A\nZZ",
		`{"key":"OPS-1","title":"The NEW plan","project":"OPS","blocks":["QA-7"]}`,
	}
	random := rand.New(rand.NewPCG(1588, 29))
	const around = `ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz-"{`
	for range 2000 {
		text := make([]byte, random.IntN(64))
		for i := range text {
			text[i] = around[random.IntN(len(around))]
		}
		texts = append(texts, string(text))
	}
	for _, text := range texts {
		want := map[string]bool{}
		for _, key := range projectKeyInText.FindAll([]byte(text), -1) {
			want[string(key)] = true
		}
		got := map[string]bool{}
		for _, key := range projectsNamedIn([]byte(text)) {
			got[key] = true
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("projectsNamedIn(%q) = %v, want the expression's %v", text, got, want)
		}
	}
}

// A run reads the same names in a text as the two name expressions find over the whole text, and
// takes the same values for whole names: in fixed texts, and in random texts of the bytes around
// names beside other letters, non-ASCII and broken UTF-8 (a fixed seed, so a failure repeats).
func TestARunReadsTheNamesTheNameExpressionsFind(t *testing.T) {
	t.Parallel()
	wholeNames := func(words string) []string {
		names := append(goingWordsKey.FindAllString(words, -1), goingWordsProject.FindAllString(goingWordsKey.ReplaceAllString(words, " "), -1)...)
		slices.Sort(names)
		return slices.Compact(names)
	}
	texts := []string{
		"", "A", "AB", "AB-", "AB-0", "AB-1", "ABCDEFGHIJKL-5", "AB-1CD-2", "xAB-1", "AB-12x", "_AB_", "AB_CD", "A1", "1AB",
		"é AB éCD", "AB\xffCD-3", "see INFRA-12, BET-3 and GO9.", `{"key":"OPS-1","title":"The NEW plan","blocks":["QA-7"]}`,
	}
	random := rand.New(rand.NewPCG(1588, 249))
	around := []string{"A", "B", "Z", "0", "1", "9", "a", "z", "-", "_", " ", "\n", `"`, "{", ".", ",", "é", "\xff"}
	for range 5000 {
		var words strings.Builder
		for range random.IntN(48) {
			words.WriteString(around[random.IntN(len(around))])
		}
		texts = append(texts, words.String())
	}
	for _, words := range texts {
		if got, want := goingNamesIn(words), wholeNames(words); !slices.Equal(got, want) {
			t.Errorf("goingNamesIn(%q) = %q, want the expressions' %q", words, got, want)
		}
		want := words != "" && (dispatchtext.IsIssueKey(words) || goingWordsProject.FindString(words) == words)
		if got := goingNameWhole(words); got != want {
			t.Errorf("goingNameWhole(%q) = %t, want the expression's %t", words, got, want)
		}
	}
}

// One pass over an answer gives the same words and the same names of what it returned as the two
// passes it replaced (wordsApart and identitiesApart, as they stood), for valid and broken JSON of
// random pieces around names (a fixed seed, so a failure repeats), on the project list and off it.
func TestOnePassReadsTheAnswerAsTheTwoPassesDid(t *testing.T) {
	t.Parallel()
	wordsApart := func(answer []byte) string {
		decoder := json.NewDecoder(bytes.NewReader(answer))
		var words []string
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				words = append(words, string(answer))
				break
			}
			if word, isText := token.(string); isText {
				words = append(words, word)
			}
		}
		return strings.Join(words, "\n")
	}
	identitiesApart := func(path string, answer []byte) []string {
		if path == goingProjectList {
			return nil
		}
		type container struct {
			object, wantKey, echo bool
			field                 string
		}
		var open []container
		var names []string
		decoder := json.NewDecoder(bytes.NewReader(answer))
		for {
			token, err := decoder.Token()
			if err != nil {
				break
			}
			top := len(open) - 1
			if delim, isDelim := token.(json.Delim); isDelim {
				if delim == '{' || delim == '[' {
					field, echo := "", false
					if top >= 0 {
						field, echo = open[top].field, open[top].echo || goingAnswerEchoes[open[top].field]
					}
					open = append(open, container{object: delim == '{', wantKey: delim == '{', field: field, echo: echo})
					continue
				}
				open = open[:top]
				if top > 0 && open[top-1].object {
					open[top-1].wantKey = true
				}
				continue
			}
			if top >= 0 && open[top].object && open[top].wantKey {
				open[top].field, _ = token.(string)
				open[top].wantKey = false
				continue
			}
			if value, isText := token.(string); isText && (top < 0 || !open[top].echo && !goingAnswerText[open[top].field] && !goingAnswerReferences[open[top].field]) && goingNameWhole(value) {
				names = append(names, value)
			}
			if top >= 0 && open[top].object {
				open[top].wantKey = true
			}
		}
		slices.Sort(names)
		return slices.Compact(names)
	}
	answers := []string{"", "{}", `{"key":"OPS-1","title":"OPS-2","filters":{"project":"QA"},"items":[{"key":"BET-3","needs":["GO-4"]}]}`, `["OPS", "ops", 1, null]`, `{"key":"OPS-1"`, `{"a":1}{"b":"QA"}`}
	random := rand.New(rand.NewPCG(1588, 321))
	pieces := []string{"{", "}", "[", "]", ",", ":", " ", `"key"`, `"title"`, `"filters"`, `"blocked_by"`, `"project"`, `"items"`,
		`"OPS-1"`, `"OPS"`, `"ops"`, `"AB CD-2"`, `"QA9"`, "1", "-2.5", "true", "null", `"`, `\`, `"é\u00e9"`}
	for range 5000 {
		var answer strings.Builder
		for range random.IntN(24) {
			answer.WriteString(pieces[random.IntN(len(pieces))])
		}
		answers = append(answers, answer.String())
	}
	for _, answer := range answers {
		if got, want := goingAnswerWords([]byte(answer)), wordsApart([]byte(answer)); got != want {
			t.Errorf("goingAnswerWords(%q) = %q, want %q", answer, got, want)
		}
		for _, path := range []string{"/api/v2/issues", goingProjectList} {
			words, names := goingAnswerRead([]byte(answer), path != goingProjectList)
			if want := wordsApart([]byte(answer)); words != want {
				t.Errorf("goingAnswerRead(%q) words = %q, want %q", answer, words, want)
			}
			if want := identitiesApart(path, []byte(answer)); !slices.Equal(names, want) {
				t.Errorf("goingAnswerRead(%q) on %s names = %q, want %q", answer, path, names, want)
			}
		}
	}
}
