//go:build testhooks

package requests_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

// TestTheVersionsOfADocumentAtACutPageAtOneInstant: the pages of a document's versions at a cut, each
// read after one more version was written, make up the list as one page answers it at that cut, each
// with the same total.
func TestTheVersionsOfADocumentAtACutPageAtOneInstant(t *testing.T) {
	t.Parallel()
	const project = "ASDP"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	versions := "/api/v2/artifacts/" + apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID + "/versions"
	written := 0
	write := func() {
		t.Helper()
		written++
		apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", fmt.Sprintf("# Handbook\n\nText %d.\n", written))
	}
	write()
	write()
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	type page struct {
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}
	read := func(target string) page {
		t.Helper()
		answer := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var held page
		if err := json.Unmarshal(answer.Body, &held); err != nil || answer.Status != http.StatusOK {
			t.Fatalf("GET %s as of the cut answers %d %s (%v), want 200 with a page", target, answer.Status, apitest.AbbreviateAnswer(answer.Body), err)
		}
		return held
	}
	for _, sort := range []string{"number", "-number"} {
		whole := read(versions + "?sort=" + sort)
		if len(whole.Items) != 3 || whole.Total != 3 {
			t.Fatalf("GET %s?sort=%s as of the cut holds %d of %d versions, want the three made by then", versions, sort, len(whole.Items), whole.Total)
		}
		const limit = 2
		for offset := 0; offset <= len(whole.Items); offset += limit {
			write()
			held := read(fmt.Sprintf("%s?sort=%s&limit=%d&offset=%d", versions, sort, limit, offset))
			want := whole.Items[min(offset, len(whole.Items)):min(offset+limit, len(whole.Items))]
			same := slices.EqualFunc(held.Items, want, func(a, b json.RawMessage) bool { return string(a) == string(b) })
			if held.Total != whole.Total || held.Limit != limit || held.Offset != offset || !same {
				t.Errorf("sort=%s limit=%d offset=%d as of the cut holds %d of %d versions, want the %d that stand there of %d",
					sort, limit, offset, len(held.Items), held.Total, len(want), whole.Total)
			}
		}
	}
}
