package accesslog

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// The case of a route stands beside the route on the line of the request, and a part of an answer
// names no case on the line of the whole.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capture).
func TestALineNamesTheCaseBesideItsRoute(t *testing.T) {
	for _, row := range []struct {
		name string
		note func(w http.ResponseWriter)
		want []string
	}{
		{"no case", func(http.ResponseWriter) {}, []string{"route", "path"}},
		{"a case", func(w http.ResponseWriter) { NoteCase(w, "claim") }, []string{"route", "case", "path"}},
		{"a case through a layer", func(w http.ResponseWriter) { NoteCase(unwrapping{w}, "claim") }, []string{"route", "case", "path"}},
		{"the case of a part, and of a buffer", func(w http.ResponseWriter) {
			NoteCase(&answerPart{ResponseWriter: httptest.NewRecorder(), request: w}, "claim")
			NoteCase(hiding{w}, "claim")
			NoteCase(httptest.NewRecorder(), "claim")
		}, []string{"route", "path"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				row.note(w)
				NoteRefusal(w, "NOT_FOUND")
				w.WriteHeader(http.StatusNotFound)
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			got := line(t, logged)
			keys := memberOrder(t, got)
			at := slices.Index(keys, "route")
			if at < 0 || !slices.Equal(keys[at:at+len(row.want)], row.want) {
				t.Errorf("access-log line %q has the members %v, want %v together", got, keys, row.want)
			}
			carries(t, got, "route=/r", "status=404", "code=NOT_FOUND")
			if len(row.want) == 3 {
				carries(t, got, "case=claim")
			}
		})
	}
}
