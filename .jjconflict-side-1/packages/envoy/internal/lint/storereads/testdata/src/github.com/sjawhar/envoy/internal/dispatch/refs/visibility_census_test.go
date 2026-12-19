package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const serverWork = "the server's own work"

var readsWithoutAViewer = map[string]string{
	"ListOwed":              serverWork,
	"BlockIndexing.Cited":   serverWork,
	"PendingDocument.Scope": serverWork,
	"PreventionRetractions": serverWork,
	"Edges":                 serverWork, // want `^storereads: readsWithoutAViewer names Edges, which is no exported read of this package that takes no acting person: a read that takes one is held to the predicates of the registry, and a read that is gone needs no reason$`
	"GoneRead":              serverWork, // want `^storereads: readsWithoutAViewer names GoneRead, which is no exported read`
}

func init() {
	readsWithoutAViewer["DriftedExcerptsAt"] = serverWork
	readsWithoutAViewer["NextExcerptRetryAt"] = serverWork // want `^storereads: readsWithoutAViewer names NextExcerptRetryAt, which is no exported read`
}

const storedCount = "a count stored for its readers"

var readsOfStoredCounts = map[string]string{
	"QueueBacklinkCounts":   storedCount,
	"PreventionRetractions": storedCount, // want `^storereads: readsOfStoredCounts names PreventionRetractions, which is no exported read of this package that takes a viewer$`
	"ListOwed":              storedCount, // want `^storereads: readsOfStoredCounts names ListOwed, which is no exported read of this package that takes a viewer$`
	"GoneCount":             storedCount, // want `^storereads: readsOfStoredCounts names GoneCount, which is no exported read`
}

// signedElsewhere is a name of writerSigned the rule cannot read.
var signedElsewhere = "Closure"

var writerSigned = []string{
	"PreventionRetractions",
	"SignedRemovals",
	signedElsewhere, // want `^storereads: a name of writerSigned the rule cannot read as a string constant$`
}

// recordCall runs one call of a read.
type recordCall func(function, call string, run func() error)

func graphReads(ctx context.Context, q store.Queryer, record recordCall) {
	who := model.Actor{Kind: "user", ID: "alice"}
	record("Node", "Node of CORE-1", func() error { return Node(ctx, q, who, "issue", "CORE-1") })
	record("Edges", "Edges of CORE-1", func() error { return Edges(ctx, q, who, "CORE-1") })
	record("ResolvePrefixes", "ResolvePrefixes", func() error { return ResolvePrefixes(ctx, q, &who) })
	record("QueueBacklinkCounts", "QueueBacklinkCounts", func() error { return QueueBacklinkCounts(ctx, nil, who) })
	for _, name := range []string{"Closure"} {
		record(name, "a read named at run time", func() error { return nil }) // want `^storereads: a record call of graphReads whose read the rule cannot read as a string constant$`
	}
}

// OnlyRead is a test file's read, which no census holds.
func OnlyRead(ctx context.Context, q store.Queryer) error { // allowed: a test file's function is no read of the source
	return nil
}

func TestTheCensusRuns(t *testing.T) {
	graphReads(context.Background(), nil, func(function, call string, run func() error) {})
}
