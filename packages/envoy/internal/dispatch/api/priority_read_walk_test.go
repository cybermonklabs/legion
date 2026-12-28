//go:build !race

package api

import (
	"bytes"
	"net/http"
	"testing"
)

func TestThePrioritiesReadAnswersAsTheWalkOnTheCorpus(t *testing.T) {
	t.Parallel()
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.hold(t)
	trace := &speedTrace{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: trace, identity: headerIdentity(corpus.database)})
	largest := readCorpusLargestProjects(t, corpus.database, 1)
	for _, form := range prioritiesReadForms {
		text := priorityReadQuery
		if form.summary {
			text = prioritySummaryQuery
		}
		for _, projects := range [][]string{{}, largest} {
			target := form.target(projects)
			trace.take()
			response := listRead(t, handler, target, listReadOptions{counted: true})
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
			}
			statements, _ := trace.take()
			if len(statements) == 0 || statements[len(statements)-1].sql != text {
				t.Fatalf("read %s did not end with %s's statement over priority_members, of the %d the trace saw", target, form.called, len(statements))
			}
			got, want := response.Body.Bytes(), walkedPrioritiesBytes(t, corpus.database, projects, form.summary)
			if !bytes.Equal(got, want) {
				at := 0
				for at < min(len(got), len(want)) && got[at] == want[at] {
					at++
				}
				excerpt := func(body []byte) string { return string(body[max(at-80, 0):min(at+160, len(body))]) }
				t.Errorf("GET %s over priority_members answers %d bytes, want the walk's %d byte for byte; the bytes part at %d:\n got  %s\n want %s",
					target, len(got), len(want), at, excerpt(got), excerpt(want))
			}
		}
	}
}
