package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The process reads the listener's CI record bucket through two readers that main wires over its
// one publisher client (ciRecordReaders): the merge window reconcile's, which reads the one key a
// head's identity builds as it always has, and the check states settler's (api.Deps.CIRecords),
// which reads a head under every spelling of its repository's name and under each old name the
// rename pairs give it. Each row writes one record, as the listener's webhook route writes it, under
// a name that differs from the one the head is asked under, and reads it through both readers over
// a client built as main builds its publisher, on a NATS of its own: the settler's reader answers
// the record, and the merge window's answers no record, with no error. A process that wired one
// reader for both, or gave the settler's no rename pairs, fails a row here.
func TestWiredCIRecordReadersSeparateSettlerAliasesFromMergeWindow(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := startDispatchStream(t, []string{natsURL}, nil)
	window, settler := ciRecordReaders(client, refs.NewRenames([]store.RepoRename{{From: "acme/old.repo", To: "acme/new.repo"}}))
	for _, row := range []struct {
		name                    string
		storedOwner, storedRepo string
		askedOwner, askedRepo   string
		number                  string
	}{
		// The webhook keys the record under GitHub's case, and Dispatch stores the repository
		// lower-cased.
		{name: "a spelling that differs in case alone", storedOwner: "Acme", storedRepo: "Widgets", askedOwner: "acme", askedRepo: "widgets", number: "70"},
		// A record written before the rename stays under the old name, which holds a dot.
		{name: "an old name of a renamed repository", storedOwner: "Acme", storedRepo: "old.repo", askedOwner: "acme", askedRepo: "new.repo", number: "71"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sha := fmt.Sprintf("%040s", row.number)
			if err := listener.Record(testnats.Context(t), contracts.CIObservation{
				Owner: row.storedOwner, Repo: row.storedRepo, Number: row.number, SHA: sha, CheckName: "acme-unit",
				CheckRunID: 901, URL: "https://github.com/" + row.storedOwner + "/" + row.storedRepo + "/runs/901",
				Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339),
			}); err != nil {
				t.Fatalf("record acme-unit's run under %s/%s#%s as the webhook does: %v", row.storedOwner, row.storedRepo, row.number, err)
			}
			state, held, err := settler.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha)
			check, ran := state.Checks["acme-unit"]
			if err != nil || !held || !ran || check.Status != "completed" || check.Conclusion != "success" {
				t.Fatalf("the settler's reader asked under %s/%s#%s answered held %t, acme-unit %+v (ran %t), error %v; "+
					"want the success recorded under %s/%s", row.askedOwner, row.askedRepo, row.number, held, check, ran, err,
					row.storedOwner, row.storedRepo)
			}
			if _, held, err := window.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha); held || err != nil {
				t.Fatalf("the merge window's reader asked under %s/%s#%s answered held %t, error %v; want no record, as it "+
					"reads the one key that name builds", row.askedOwner, row.askedRepo, row.number, held, err)
			}
		})
	}
}
