package going

import "testing"

func TestAPageIsSaidByWhatItShows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		page Page
		want string
	}{
		{Page{Path: "/"}, "the home page"},
		{Page{}, "the home page"},
		{Page{Project: "DEMO", Issue: "DEMO-12"}, "the page of issue DEMO-12"},
		{Page{Project: "DEMO"}, "the page of project DEMO"},
		{Page{Path: "/agents"}, "the list of agent sessions"},
		{Page{Path: "/projects/DEMO", Project: "DEMO"}, "the page of project DEMO"},
		{Page{Path: "/projects/DEMO/issues", Project: "DEMO"}, "the issue list of project DEMO"},
		{Page{Path: "/issues/DEMO-12", Project: "DEMO", Issue: "DEMO-12"}, "the page of issue DEMO-12"},
		{Page{Path: "/issues/DEMO-12/artifacts/spec-md", Project: "DEMO", Issue: "DEMO-12"}, "the document spec-md of issue DEMO-12"},
		{Page{Path: "/issues/DEMO-12/artifacts/spec-md", Issue: "DEMO-12", Block: "b-r3"}, "the document spec-md of issue DEMO-12, with its block b-r3 selected"},
		{Page{Path: "/settings/models"}, "the page /settings/models"},
		{Page{Path: "/agents/ses_01/live", Session: "ses_01"}, "the page of agent session ses_01, the agent that words such as this agent mean"},
		{Page{Path: "/agents/ses_02", Session: "ses_01"}, "the page /agents/ses_02, showing agent session ses_01, the agent that words such as this agent mean"},
		{Page{Path: "/issues/DEMO-12", Issue: "DEMO-12", Session: "ses_01"}, "the page of issue DEMO-12, showing agent session ses_01, the agent that words such as this agent mean"},
	} {
		if got := row.page.Words(); got != row.want {
			t.Errorf("%+v is said as %q, want %q", row.page, got, row.want)
		}
	}
}

func TestAPageShowsADocumentOnlyOnTheDocumentsOwnPage(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"/issues/DEMO-12/spec":                      true,
		"/issues/DEMO-12/spec/":                     true,
		"/issues/DEMO-12/artifacts/plan-md":         true,
		"/issues/DEMO-12/artifact/plan-md":          true,
		"/issues/DEMO-12/handoffs/h-7":              true,
		"/projects/DEMO/documents/style-guide":      true,
		"/projects/DEMO/documents/style-guide?v=3":  true,
		"/issues/DEMO-12/spec#b-r3":                 true,
		"/issues/DEMO-12":                           false,
		"/issues/DEMO-12/artifacts":                 false,
		"/projects/DEMO/documents":                  false,
		"/projects/DEMO/issues":                     false,
		"/projects/DEMO":                            false,
		"/agents/ses_01":                            false,
		"/":                                         false,
		"":                                          false,
		"/settings/models":                          false,
		"/issues/DEMO-12/spec/history":              false,
		"/projects/DEMO/documents/style-guide/more": false,
	} {
		if got := (Page{Path: path}).ShowsDocument(); got != want {
			t.Errorf("the page %q shows a document: %v, want %v", path, got, want)
		}
	}
}
