package cistore

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The newest revision of a head's records moves with each write of any of them, under any spelling
// of the repository's name, and a key that no record holds answers 0. Before the watch has read
// every record, it answers that it cannot tell.
func TestRecordRevisionsMoveWithEachWriteOfAHeadsRecords(t *testing.T) {
	url := testnats.URL(t)
	s := openStore(t, bustest.Connect(t, url))
	client := bustest.Client(t, url)
	ctx := context.Background()
	revisions := NewRecordRevisions(client)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	absent := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	if _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the revisions read as watched before the watch ran")
	}
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	go revisions.Run(running)
	after := func(what string, before uint64) uint64 {
		t.Helper()
		return testwait.Until(t, what, func() (uint64, bool) {
			got, watched := revisions.Revisions([]string{key, absent})
			return got[key], watched && got[key] > before && got[absent] == 0
		})
	}
	first := after("the revision of the record the watch found", 0)
	if err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record a second run: %v", err)
	}
	second := after("the revision to move with a write of the record", first)
	other := suiteRun("test", 9, contracts.GithubActionsAppID, "100")
	other.Owner, other.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	if err := s.Record(ctx, other); err != nil {
		t.Fatalf("record a run under %s/%s: %v", other.Owner, other.Repo, err)
	}
	after("the revision to move with a write of the record under another spelling", second)
}
