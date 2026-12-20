package going_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/going"
)

// The words decide an explicit block request: each kind is named by its own words,
// a plain question names none, and the words other kinds of question use - the command bar, a
// line of work - name no chart.
func TestKindsNamedReadsTheTypedWords(t *testing.T) {
	for _, test := range []struct {
		words string
		want  []string
	}{
		{"chart the activity of DEMO", []string{going.BlockChart}},
		{"Graph the deploys per day", []string{going.BlockChart}},
		{"plot DEMO's issues by status as a bar chart", []string{going.BlockChart}},
		{"show it as a table", []string{going.BlockTable}},
		{"what is the progress of DEMO-12", []string{going.BlockProgress}},
		{"give me the list of open issues in DEMO", []string{going.BlockIssueList}},
		{"issue list for DEMO", []string{going.BlockIssueList}},
		{"agent status please", []string{going.BlockAgentStatus}},
		{"who’s working on DEMO", []string{going.BlockAgentStatus}},
		{"how many issues are open", []string{going.BlockMetric}},
		{"the deploy timeline this week", []string{going.BlockTimeline}},
		{"summarise this project", nil},
		{"what does the command bar do", nil},
		{"is DEMO-12 in line with the plan", nil},
	} {
		if got := going.KindsNamed(test.words); !reflect.DeepEqual(got, test.want) {
			t.Errorf("KindsNamed(%q) = %v, want %v", test.words, got, test.want)
		}
	}
}
