package main

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// This oracle uses the render's interval containment, independently of the producer's
// PlaceBlocks walk and coverage mask. Every sibling counts, even when its node is omitted.
func canonicalSiblingRanks(blocks []model.ArtifactBlock) map[string]string {
	ranks := make(map[string]string)
	seen := make(map[string]bool)
	counts := make(map[string]int)
	for position, block := range blocks {
		if seen[block.ID] {
			continue
		}
		seen[block.ID] = true
		parent := ""
		for before := position - 1; before >= 0; before-- {
			candidate := blocks[before]
			if candidate.From <= block.From && candidate.To >= block.To {
				parent = candidate.ID
				break
			}
		}
		ranks[block.ID] = strconv.Itoa(counts[parent])
		counts[parent]++
	}
	return ranks
}

func completeFactsFindings(where string, rows docs.StoreRowsForTest, version int) []string {
	if rows.FactsVersion != nil && *rows.FactsVersion == version {
		return nil
	}
	return []string{fmt.Sprintf("%s: facts_version is %s, want complete version %d", where, typedNodesVersionText(rows.FactsVersion), version)}
}

func canonicalTypedFactsFindings(t *testing.T, where string, rows docs.StoreRowsForTest, placement typedNodesPlacement, document typedNodesDocument, blocks []typedNodesBlock) []string {
	t.Helper()
	type key struct{ id, kind string }
	newest := make(map[key]typedTupleRow)
	for _, tuple := range decodeTypedNodesRead(t, rows).tuples {
		if tuple.ToKind != graphstore.KindValue || tuple.Kind != "node_type" && tuple.Kind != "rank" {
			continue
		}
		k := key{tuple.FromID, tuple.Kind}
		if held, ok := newest[k]; !ok || tuple.Seq > held.Seq {
			newest[k] = tuple
		}
	}
	var findings []string
	checked := make(map[string]bool)
	for _, block := range blocks {
		for _, id := range append([]string{block.id}, placement.chain(block.id)...) {
			if checked[id] {
				continue
			}
			checked[id] = true
			address := typedNodesBlockKey(document, id).ID
			for _, fact := range []struct{ kind, value string }{{"node_type", placement.types[id]}, {"rank", placement.ranks[id]}} {
				got, present := newest[key{address, fact.kind}]
				if !present || !got.Asserted || got.ToID != fact.value {
					findings = append(findings, fmt.Sprintf("%s: canonical %s of %s is %+v, want %q", where, fact.kind, address, got, fact.value))
				}
			}
		}
	}
	return findings
}

func runDeferredEmptyFactsArm(t *testing.T, drop bool) typedNodesOutcome {
	t.Helper()
	database, process, _, issue := startTypedNodesArm(t)
	blocks := typedNodesBound + 1
	document, first := uploadTypedNodesDocument(t, process, issue, typedNodesFilled(t, typedNodesFirstHead, blocks))
	document.issue = issue
	outcome := typedNodesOutcome{}
	outcome.findings = append(outcome.findings, completeFactsFindings("after the zero-typed first commit", readTypedNodeRows(t, database, document, nil, "first complete pass"), first)...)
	putTypedNodesLiveTextAhead(t, process, database, document)
	fault := docs.DeferredWriteFault("")
	if drop {
		fault = docs.FaultDropAuthoredPass
	}
	second := writeTypedNodesVersion(t, process, database, document, typedNodesFilled(t, "A second version with no typed block.\n\n", blocks), fault, typedNodesArm{blocks: blocks})
	if len(second.hook.Read) != 0 {
		t.Fatalf("zero-typed version reads %v", second.hook.Read)
	}
	outcome.findings = append(outcome.findings, completeFactsFindings(typedNodesInside, second.hook, second.number)...)
	outcome.findings = append(outcome.findings, completeFactsFindings(typedNodesCommitted, second.committed, second.number)...)
	if second.paused.FactsVersion == nil || *second.paused.FactsVersion != first {
		t.Fatalf("paused write exposed the wrong previous claim: %v", second.paused.FactsVersion)
	}
	outcome.writes = append(outcome.writes, second)
	logTypedNodesRecord(t, &outcome)
	return outcome
}
