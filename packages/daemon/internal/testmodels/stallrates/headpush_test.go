package stallrates

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

type listedPR struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	MergedAt    string `json:"mergedAt"`
}

type pullAnswer struct {
	pr  *pullRead
	err error
}

// runHeadPushes runs the head-push read with GitHub answered by population, the merged list;
// answers, each pull request's GraphQL read; and suites, each commit's check suites. It answers
// whether every pull request of the cohort was read, the rows of per_pr.tsv and the run's error.
func runHeadPushes(t *testing.T, population []listedPR, answers map[int]pullAnswer, suites map[string][]checkSuite) (bool, []map[string]string, error) {
	t.Helper()
	out := t.TempDir()
	h := newHeadPushes(out, nil, "gh", io.Discard)
	listed, err := json.Marshal(population)
	if err != nil {
		t.Fatal(err)
	}
	h.listMerged = func() ([]byte, error) { return listed, nil }
	h.readPR = func(n int) (*pullRead, error) { return answers[n].pr, answers[n].err }
	h.fetchSuites = func([]string) {}
	h.chain = func(*pullRead, map[string]string) (map[string]string, map[string]bool, error) { return nil, nil, nil }
	for sha, read := range suites {
		h.setSuites(sha, suitesRead{suites: read})
	}
	ok, err := h.run()
	if err != nil {
		return ok, nil, err
	}
	file, err := os.Open(filepath.Join(out, "per_pr.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	reader := csv.NewReader(file)
	reader.Comma = '\t'
	records, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]string
	for _, record := range records[1:] {
		row := map[string]string{}
		for i, name := range records[0] {
			row[name] = record[i]
		}
		rows = append(rows, row)
	}
	return ok, rows, nil
}

func cohortOfOne() []listedPR {
	return []listedPR{{Number: 1, HeadRefName: "legion/example", MergedAt: "2026-11-22T12:29:26Z"}}
}

// recordOfOne is a pull request opened at 11:29:26 and merged at 12:29:26 whose three commits each
// carry a suite of its branch: one pushed before it opened, one while open and one after its merge.
func recordOfOne() (*pullRead, map[string][]checkSuite) {
	pr := &pullRead{Number: 1, HeadRefName: "legion/example", HeadRefOid: "during",
		CreatedAt: "2026-11-22T11:29:26Z", MergedAt: "2026-11-22T12:29:26Z",
		commits: []commitSuites{{"before", 1}, {"during", 1}, {"after", 1}}}
	branch := "legion/example"
	suites := map[string][]checkSuite{}
	for sha, created := range map[string]string{"before": "2026-11-22T10:29:26Z", "during": "2026-11-22T11:59:26Z", "after": "2026-11-22T13:29:26Z"} {
		suites[sha] = []checkSuite{{Branch: &branch, Created: &created}}
	}
	return pr, suites
}

func TestStallRatesHeadPushesAfterMergeStayOutsideThePushCount(t *testing.T) {
	t.Parallel()
	pr, suites := recordOfOne()
	ok, rows, err := runHeadPushes(t, cohortOfOne(), map[int]pullAnswer{1: {pr: pr}}, suites)
	if err != nil || !ok {
		t.Fatalf("the head-push read gave %v, %v; want every pull request read", ok, err)
	}
	if len(rows) != 1 || rows[0]["pushes"] != "2" || rows[0]["pushes_while_open"] != "1" || rows[0]["pushes_after_merge"] != "1" {
		t.Fatalf("rows %v, want one row of 2 pushes, 1 while open and 1 after the merge", rows)
	}
}

func TestStallRatesHeadPushCohortExcludesTheWindowsEnd(t *testing.T) {
	t.Parallel()
	pr, suites := recordOfOne()
	population := append(cohortOfOne(), listedPR{Number: 2, HeadRefName: "legion/end", MergedAt: endText})
	ok, rows, err := runHeadPushes(t, population, map[int]pullAnswer{1: {pr: pr}}, suites)
	if err != nil || !ok {
		t.Fatalf("the head-push read gave %v, %v; want every pull request read", ok, err)
	}
	numbers := make([]string, len(rows))
	for i, row := range rows {
		numbers[i] = row["number"]
	}
	if !slices.Equal(numbers, []string{"1"}) {
		t.Fatalf("the cohort is %v, want only #1: #2 merged at the window's end", numbers)
	}
}

func TestStallRatesEmptyHeadPushPopulationFails(t *testing.T) {
	t.Parallel()
	if _, _, err := runHeadPushes(t, nil, nil, nil); err == nil || !regexp.MustCompile(`UNKNOWN.*empty`).MatchString(err.Error()) {
		t.Fatalf("an empty population gave %v, want an UNKNOWN empty cohort", err)
	}
}

func TestStallRatesUnreadHeadPushPopulationExitsUnsuccessfully(t *testing.T) {
	t.Parallel()
	ok, rows, err := runHeadPushes(t, cohortOfOne(), map[int]pullAnswer{1: {err: errors.New("unreadable history")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("a cohort with an unread pull request was reported read")
	}
	if len(rows) != 1 || rows[0]["status"] != "UNKNOWN" {
		t.Fatalf("rows %v, want one UNKNOWN row", rows)
	}
}
