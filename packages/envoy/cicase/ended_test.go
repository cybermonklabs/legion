package cicase

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	checkswire "github.com/sjawhar/envoy/dispatchwire/checks"

	"github.com/sjawhar/envoy/cievidence"
)

// contractsIssuesFile is the contracts module that declares CHECK_CI_CASES_ENDED, the list of
// ended cases the event's schema closes ci_case to, from this package's directory.
var contractsIssuesFile = filepath.Join("..", "..", "contracts", "src", "dispatch-api-issues.ts")

// githubConclusionsFile is every conclusion GitHub's OpenAPI description documents, by schema:
// the record cievidence's own tests hold its table to.
var githubConclusionsFile = filepath.Join("..", "cievidence", "testdata", "github-conclusions.json")

// endedList is the CHECK_CI_CASES_ENDED array literal, and stringLiteral one double-quoted
// element of it.
var (
	endedList     = regexp.MustCompile(`(?s)export const CHECK_CI_CASES_ENDED = \[(.*?)\] as const;`)
	stringLiteral = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// The ended cases of the contracts' list are job_recorded and each conclusion GitHub documents
// that cievidence's table holds as ended, and no other: Go generates job_recorded alone and reads
// the conclusions from that table (Ended), so a word the list gains or loses, or a conclusion the
// table comes to read another way, would make Go and the schema disagree on which cases ended.
func TestTheContractsEndedCasesAreTheTablesEndedConclusionsAndJobRecorded(t *testing.T) {
	listed := contractsEndedCases(t)
	want := map[string]bool{checkswire.CheckCICaseJobRecorded: true}
	for _, conclusion := range documentedConclusions(t) {
		if cievidence.Conclusion(conclusion).Ended() {
			want[conclusion] = true
		}
	}

	var listedOnly, tableOnly []string
	for word := range listed {
		if !want[word] {
			listedOnly = append(listedOnly, word)
		}
	}
	for word := range want {
		if !listed[word] {
			tableOnly = append(tableOnly, word)
		}
	}
	slices.Sort(listedOnly)
	slices.Sort(tableOnly)
	if len(listedOnly) > 0 {
		t.Errorf("CHECK_CI_CASES_ENDED in %s names %q, which is neither %s nor a conclusion GitHub documents that cievidence.Conclusion.Ended takes",
			contractsIssuesFile, listedOnly, checkswire.CheckCICaseJobRecorded)
	}
	if len(tableOnly) > 0 {
		t.Errorf("CHECK_CI_CASES_ENDED in %s lacks %q, which Go reads as ended (%s, or a conclusion GitHub documents that cievidence.Conclusion.Ended takes)",
			contractsIssuesFile, tableOnly, checkswire.CheckCICaseJobRecorded)
	}
}

// contractsEndedCases is the set of words CHECK_CI_CASES_ENDED names. A list it cannot read, or
// one with an element that is not a string literal, fails the test at once, since a word it
// passed over would be a case it never compared.
func contractsEndedCases(t *testing.T) map[string]bool {
	t.Helper()
	source, err := os.ReadFile(contractsIssuesFile)
	if err != nil {
		t.Fatal(err)
	}
	found := endedList.FindSubmatch(source)
	if found == nil {
		t.Fatalf("%s declares no CHECK_CI_CASES_ENDED array literal", contractsIssuesFile)
	}
	body := string(found[1])
	if rest := strings.Trim(stringLiteral.ReplaceAllString(body, ""), ", \t\r\n"); rest != "" {
		t.Fatalf("CHECK_CI_CASES_ENDED in %s holds %q beside its string literals, want string literals alone", contractsIssuesFile, rest)
	}
	words := map[string]bool{}
	for _, literal := range stringLiteral.FindAllString(body, -1) {
		word, err := strconv.Unquote(literal)
		if err != nil {
			t.Fatalf("CHECK_CI_CASES_ENDED in %s holds %s, which is no string Go can read: %v", contractsIssuesFile, literal, err)
		}
		words[word] = true
	}
	if len(words) == 0 {
		t.Fatalf("CHECK_CI_CASES_ENDED in %s names no case", contractsIssuesFile)
	}
	return words
}

// documentedConclusions is every conclusion GitHub's OpenAPI description documents, each once.
func documentedConclusions(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(githubConclusionsFile)
	if err != nil {
		t.Fatal(err)
	}
	var schemas []struct {
		Conclusions []*string `json:"conclusions"`
	}
	if err := json.Unmarshal(raw, &schemas); err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, schema := range schemas {
		for _, word := range schema.Conclusions {
			if word != nil && !slices.Contains(words, *word) {
				words = append(words, *word)
			}
		}
	}
	if len(words) == 0 {
		t.Fatalf("%s documents no conclusion", githubConclusionsFile)
	}
	return words
}
