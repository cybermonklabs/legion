//go:build !race

package api

import (
	"bytes"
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
		for _, projects := range [][]string{{}, largest} {
			target := form.target(projects)
			got, want := readStoredPriorities(t, handler, trace, target, form.summary), walkedPrioritiesBytes(t, corpus.database, projects, form.summary)
			if !bytes.Equal(got, want) {
				t.Errorf("GET %s over priority_members answers %d bytes, want the walk's %d byte for byte: %s", target, len(got), len(want), bodyDifference(string(got), string(want)))
			}
		}
	}
}
