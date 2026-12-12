//go:build twobuild

package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func earlierFactsClaimFindings(t *testing.T, database *store.Store, document typedNodesDocument, where string) []string {
	t.Helper()
	var facts *int
	var marked bool
	var rule int
	if err := database.Pool.QueryRow(context.Background(), `select facts_version, store_owed_at is not null, store_owed_rule from document_block_versions where artifact_id = $1`, document.id).Scan(&facts, &marked, &rule); err != nil {
		t.Fatal(err)
	}
	if facts == nil && marked && rule >= 2 {
		return nil
	}
	return []string{fmt.Sprintf("%s: facts_version=%s marked=%t rule=%d, want no claim and the newer-rule mark retained", where, typedNodesVersionText(facts), marked, rule)}
}

func exerciseEarlierFactsPayments(t *testing.T, builds *twoBuilds, previous *dispatchProcess, document typedNodesDocument, version int) []string {
	t.Helper()
	var findings []string
	stop(t, previous)
	current := builds.startCurrent(t, pairDatingEnv())
	awaitTypedNodesIndexed(t, builds.database, document.id, version)
	findings = append(findings, completeFactsFindings("the complete pass after the earlier reconciliation", readTypedNodeRows(t, builds.database, document, nil, "restored"), version)...)
	stop(t, current)

	t.Logf("actual earlier-build same-version rebuild: %s", builds.rebuildRefsOnPrevious(t))
	previous = builds.startPrevious(t, pairDatingEnv())
	awaitEarlierBuildIndexed(t, builds.database, document.id, version)
	findings = append(findings, earlierFactsClaimFindings(t, builds.database, document, "earlier payment after same-version rebuild")...)

	restart := holdTypedNodesPasses(t, builds.database, previous)
	_, newer := uploadTypedNodesDocument(t, previous, document.issue, typedNodesVersion(t, document.issue, document, typedNodesBound+1, true, ""))
	if newer <= version {
		t.Fatalf("rollback writer accepted version %d after %d", newer, version)
	}
	findings = append(findings, earlierFactsClaimFindings(t, builds.database, document, "earlier rollback newer-version write")...)
	restart()
	awaitEarlierBuildIndexed(t, builds.database, document.id, newer)
	findings = append(findings, earlierFactsClaimFindings(t, builds.database, document, "earlier payment of the rollback version")...)
	stop(t, previous)
	current = builds.startCurrent(t, pairDatingEnv())
	awaitTypedNodesIndexed(t, builds.database, document.id, newer)
	read := readTypedNodeRows(t, builds.database, document, nil, "after the complete rollback catch-up")
	findings = append(findings, completeFactsFindings("later complete work restores readability", read, newer)...)
	served := typedNodesServed(t, current, document.id)
	placement := placeTypedNodes(document.ref, served)
	keys := typedNodesKeys(document, typedNodesKept())
	for _, block := range typedNodesKept() {
		for _, id := range placement.chain(block.id) {
			keys = append(keys, typedNodesBlockKey(document, id))
		}
	}
	read = readTypedNodeRows(t, builds.database, document, keys, "restored canonical facts")
	findings = append(findings, canonicalTypedFactsFindings(t, "later complete work restores canonical facts", read, placement, document, typedNodesKept())...)
	return findings
}
