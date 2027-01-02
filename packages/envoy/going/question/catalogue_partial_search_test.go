package question

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type readsInTurn struct {
	catalogue goingapi.Catalogue
	calls     []goingapi.Call
}

func (r *readsInTurn) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *readsInTurn) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "work": "The issues of the projects."}
}

func (r *readsInTurn) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "work" {
		return "", nil
	}
	for _, call := range r.calls {
		at := slices.IndexFunc(r.catalogue.Operations(), func(operation goingapi.Operation) bool { return operation.Pattern == call.Path })
		if name := r.catalogue.Operations()[at].Name; !slices.Contains(left, name) {
			return name, nil
		}
	}
	return "", nil
}

func (r *readsInTurn) Fill(_ context.Context, _ ReadSource, name string, _ bool) ([]goingapi.Call, string, []string, error) {
	operation, _ := r.catalogue.Named(name)
	at := slices.IndexFunc(r.calls, func(call goingapi.Call) bool { return call.Path == operation.Pattern })
	return r.calls[at : at+1], "", nil, nil
}

// TestAPartialSearchOfTheCatalogueIsNotGivenAsHoldingNothing: a search that the catalogue makes, and
// that did not search in full, is given to the writer as one that can have missed items, and the
// check refuses an answer that says Dispatch holds none. A whole search with no hit lets it stand.
// A second read, whole and empty, is still given as an answer that Dispatch holds no such record.
func TestAPartialSearchOfTheCatalogueIsNotGivenAsHoldingNothing(t *testing.T) {
	const name, words = "GET /api/v2/search-results", "Which comments speak of the winter storm?"
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: name, Method: "GET", Pattern: "/api/v2/search-results", Group: "work",
		Description: "Searches.", Query: []goingapi.Parameter{{Name: "q"}, {Name: "kind"}}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := goingapi.Call{Method: "GET", Path: "/api/v2/search-results", Query: map[string]goingapi.QueryValues{"q": {"winter storm"}, "kind": {"comment"}}}
	label := readLabel(catalogue, catalogue.Operations()[0], call.Path, "")
	for _, c := range []struct {
		name, body string
		partial    bool
	}{
		{"degraded", `{"items":[],"total":0,"degraded":"meaning_timeout"}`, true},
		{"words left out", `{"items":[],"total":0,"query":{"words_left_out":3}}`, true},
		{"control: a whole search with no hit", `{"items":[],"total":0}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun(NoAnswer+".", "The search can have missed comments.")
			run.picks = map[string]string{pickReadGroup: "work"}
			run.reads[searchFor(words)] = `{"items":[],"total":0}`
			run.reads["/api/v2/search-results?kind=comment&q=winter+storm"] = c.body
			outcome, err := Answer(t.Context(), run, Request{Words: words, Now: time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC),
				Reads: &oneRead{catalogue: catalogue, name: name, call: call}, Level: levelStandard})
			if err != nil {
				t.Fatal(err)
			}
			facts := factsOf(run)
			why, _ := searchCut([]byte(c.body))
			if missed := strings.Contains(facts, partialSearch(label, why)); missed != c.partial {
				t.Errorf("the writer was told that the search was partial: %t, want %t:\n%s", missed, c.partial, facts)
			}
			if none := strings.Contains(facts, answeredRead(label)+", and the list it reads"); none == c.partial {
				t.Errorf("the writer was told that Dispatch holds no such record: %t, want %t", none, !c.partial)
			}
			if stood := outcome.Answer == NoAnswer+"."; stood == c.partial {
				t.Errorf("the answer %q stood: %t, want %t", NoAnswer+".", stood, !c.partial)
			}
		})
	}
	t.Run("a second read, whole and empty, after the partial search", func(t *testing.T) {
		const issues = "GET /api/v2/issues"
		both, err := goingapi.New([]goingapi.Operation{
			{Name: name, Method: "GET", Pattern: "/api/v2/search-results", Group: "work", Description: "Searches.", Query: []goingapi.Parameter{{Name: "q"}, {Name: "kind"}}},
			{Name: issues, Method: "GET", Pattern: "/api/v2/issues", Group: "work", Description: "Lists the issues.", Query: []goingapi.Parameter{{Name: "status"}}},
		}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		listed := goingapi.Call{Method: "GET", Path: "/api/v2/issues", Query: map[string]goingapi.QueryValues{"status": {"blocked"}}}
		run := ferryRun("The search can have missed comments, and no issue is blocked.")
		run.picks = map[string]string{pickReadGroup: "work"}
		run.reads[searchFor(words)] = `{"items":[],"total":0}`
		run.reads["/api/v2/search-results?kind=comment&q=winter+storm"] = `{"items":[],"total":0,"degraded":"meaning_timeout"}`
		run.reads["/api/v2/issues?status=blocked"] = `{"items":[],"total":0}`
		if _, err := Answer(t.Context(), run, Request{Words: words, Now: time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC),
			Reads: &readsInTurn{catalogue: both, calls: []goingapi.Call{call, listed}}, Level: levelStandard}); err != nil {
			t.Fatal(err)
		}
		facts := factsOf(run)
		searchOperation, _ := both.Named(name)
		listOperation, _ := both.Named(issues)
		searched, listLabel := readLabel(both, searchOperation, call.Path, ""), readLabel(both, listOperation, listed.Path, "")
		why, _ := searchCut([]byte(`{"degraded":"meaning_timeout"}`))
		if !strings.Contains(facts, partialSearch(searched, why)) || strings.Contains(facts, answeredRead(searched)+", and the list it reads") {
			t.Errorf("the partial search is not given as partial, or is given as holding nothing:\n%s", facts)
		}
		if !strings.Contains(facts, answeredRead(listLabel)+", and the list it reads") {
			t.Errorf("the whole, empty read after it is not given as an answer that Dispatch holds no such record:\n%s", facts)
		}
	})
}
