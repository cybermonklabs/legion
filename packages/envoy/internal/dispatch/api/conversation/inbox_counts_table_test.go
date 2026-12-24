package conversation

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type inboxCountsCase struct {
	Name         string                `json:"name"`
	Viewer       string                `json:"viewer"`
	Now          time.Time             `json:"now"`
	Project      string                `json:"project"`
	Asks         []inboxCountsTableAsk `json:"asks"`
	WaitingCount int                   `json:"waiting_count"`
	Sessions     []SessionAskCount     `json:"sessions"`
}

type inboxCountsTableAsk struct {
	InboxCountRow
	Document *struct {
		Project string `json:"project"`
	} `json:"document"`
}

func (ask inboxCountsTableAsk) project() string {
	if ask.IssueKey != nil {
		project, _, _ := strings.Cut(*ask.IssueKey, "-")
		return project
	}
	if ask.Document != nil {
		return ask.Document.Project
	}
	return ""
}

// TestTheInboxCountRulesMatchTheSharedTable checks both count rules against the cases the browser
// also reads, including project filtering and the order of each session's issue keys.
func TestTheInboxCountRulesMatchTheSharedTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../testdata/inbox-counts.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var cases []inboxCountsCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("UNKNOWN: the shared table of inbox counts holds no case")
	}
	for _, row := range cases {
		var asks []InboxCountRow
		for _, ask := range row.Asks {
			if row.Project == "" || ask.project() == row.Project {
				asks = append(asks, ask.InboxCountRow)
			}
		}
		if got := AsksWaitingOn(asks, row.Viewer, row.Now); got != row.WaitingCount {
			t.Errorf("%s: asksWaitingOn = %d, want %d", row.Name, got, row.WaitingCount)
		}
		got, err := json.Marshal(SessionAskCounts(asks, row.Viewer, row.Now))
		if err != nil {
			t.Fatalf("%s: encode the sessions: %v", row.Name, err)
		}
		want, err := json.Marshal(row.Sessions)
		if err != nil {
			t.Fatalf("%s: encode the table's sessions: %v", row.Name, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: sessionAskCounts = %s, want %s", row.Name, got, want)
		}
	}
}
