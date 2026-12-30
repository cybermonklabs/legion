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
	} {
		if got := row.page.Words(); got != row.want {
			t.Errorf("%+v is said as %q, want %q", row.page, got, row.want)
		}
	}
}
