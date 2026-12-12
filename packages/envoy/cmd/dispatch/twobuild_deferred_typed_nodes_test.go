//go:build twobuild

// The earlier-build half of the deferred typed nodes (c-earlier-build-dating):
// deferred_typed_nodes_test.go holds c-deferred-typed-nodes, whose fixture and reads this file
// takes, and twobuild_harness_test.go holds the harness every arm starts its builds with. The
// native proof uses the immutable main merge-base commit recorded as EARLIER_BUILD_SHA (README,
// "Tests"): what that build does with a deferred document and what it writes of the same versions.

package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// pairDatingReconciled is the read a finding of the first arm names: the separate read once
	// the earlier build's reconciliation indexed the document.
	pairDatingReconciled = "once the earlier build's reconciliation indexed the document, on a separate connection"
	// twinAdds and twinRemoves are the stages the second arm compares the two documents at: after
	// the reconciliation of the version that adds the typed blocks, and after that of the version
	// that removes the first requirement and the check.
	twinAdds    = "after the reconciliation of the version that adds the typed blocks"
	twinRemoves = "after the reconciliation of the version that removes the first requirement and the check"
)

// pairDatingControl is what the first arm does beside its writes.
type pairDatingControl int

const (
	// pairDatingNoControl writes the versions and lets the earlier build index the document.
	pairDatingNoControl pairDatingControl = iota
	// pairDatingTypedRows has the test write the typed blocks' document_blocks rows, and their
	// texts, after this build's write commits and before the earlier build starts, as a write
	// that also indexed its typed blocks would leave them (writePairDatingTypedRows).
	pairDatingTypedRows
	// pairDatingPartOfRetracted has the test, once the earlier build's pass has finished and
	// before the read after it, append a tuple that retracts the plan task's part_of, which this
	// build's write stated (retractTypedNodesRelation).
	pairDatingPartOfRetracted
	pairDatingClaimKept
	pairDatingWrongRank
)

// The native proof's earlier build (EARLIER_BUILD_SHA, built into the directory
// DISPATCH_PREVIOUS_BUILD names) decides a document's first indexing by whether the document
// holds any document_blocks row, and dates a new block_refs pair from the document's own refs row
// only on a first indexing. This build's write of a version above the block-index bound states
// the version's requirement, check and plan-task nodes and no row, so that build's reconciliation
// of the document is its first indexing still (spec R16, "Earlier builds").
//
// The first arm, on a fresh document, writes on this build a first version above the bound whose
// ordinary paragraph cites the issue, which writes the document's refs row for it, and then the
// version c-deferred-typed-nodes writes, holding the same paragraph: the refs row keeps the first
// version's time and event, which are not the second version's. With this build's reconciliation
// stopped and this build's process stopped, the earlier build starts on the same Postgres and its
// reconciliation indexes the document. Each new block_refs pair of the document's ordinary blocks
// must take its created_at and its source_seq from the document's refs row for its target, and
// one such pair must exist; and the earlier build's pass must keep every fact this build's write
// stated, compared as c-deferred-typed-nodes compares them (typedNodesStatedFindings). Its controls:
// the typed blocks' document_blocks rows, written by the test before the earlier build starts, must
// fail the case naming the pair and each field it dates otherwise; and a tuple the test appends
// after the earlier build's pass that retracts the plan task's part_of must fail it naming that
// relation.
//
// The second arm has the earlier build alone write a twin of c-deferred-typed-nodes's document, with
// the same versions and the same pointer writes, and reconcile each version, and then this build
// alone write and reconcile its own. After each version's reconciliation the two documents must
// hold the same nodes, with the same supertag, state and attributes, and the same relations at the
// same values, a relation whose newest tuple retracts it being held by neither. Each block of one
// document is matched to the block at the same place in the other's render of the same version,
// its path of positions from the document's top (an upload keeps no caller's id for an untyped
// block), and a block the later version removed keeps the match the version before gave it. Its
// control has this build's reconciliation of the version that adds the typed blocks state a serves
// from the version's first paragraph to its first requirement, with its block_refs row
// (docs.FaultStrayServes), which the census finds nothing wrong with: the comparison must fail
// naming that relation.
//
// The test fails, rather than skips, where DISPATCH_PREVIOUS_BUILD is unset or names no complete
// build, and it records the earlier build's commit.
func TestAnEarlierBuildDatesADeferredVersionsPairsAsAFirstIndexing(t *testing.T) {
	typedNodesServer(t)
	build := requirePairDatingBuild(t)
	t.Logf("the earlier build is commit %s (%s=%s)", build.commit, previousBuildVariable, build.dir)

	t.Run("the earlier build's reconciliation of this build's deferred version dates each new pair of an ordinary block as a first indexing and keeps what the write stated", func(t *testing.T) {
		requireTypedNodesHold(t, runPairDatingArm(t, build, pairDatingNoControl))
	})
	t.Run("control: typed document_blocks rows written before the earlier build starts have it date the pair at the indexed version", func(t *testing.T) {
		outcome := runPairDatingArm(t, build, pairDatingTypedRows)
		for _, field := range []string{"created_at", "source_seq"} {
			requireTypedNodesFinding(t, outcome, "naming the pair and its "+field, func(finding string) bool {
				return strings.Contains(finding, ": the pair (") && strings.Contains(finding, " holds "+field+" ")
			})
		}
	})
	t.Run("control: a part_of this build's write stated, retracted after the earlier build's pass, fails the case naming the relation", func(t *testing.T) {
		requireTypedNodesFinding(t, runPairDatingArm(t, build, pairDatingPartOfRetracted), "naming the retracted part_of", func(finding string) bool {
			return strings.HasPrefix(finding, pairDatingReconciled+": the part_of relation from "+refs.BlockNodeKind+"/") &&
				strings.Contains(finding, "#t-builds to "+refs.BlockNodeKind+"/") && strings.Contains(finding, "#"+typedNodesInner+" stands retracted")
		})
	})
	t.Run("the earlier build's own twin and this build's document hold the same nodes and relations after each version's reconciliation", func(t *testing.T) {
		requireTypedNodesHold(t, runTwinDocumentArm(t, build, false))
	})
	t.Run("control: a serves with its block_refs row that this build's reconciliation states fails the comparison of the two documents", func(t *testing.T) {
		requireTypedNodesFinding(t, runTwinDocumentArm(t, build, true), "naming the stray serves", func(finding string) bool {
			return strings.HasPrefix(finding, twinAdds+": the serves relation from block at ") &&
				strings.HasSuffix(finding, " stands in this build's document and not in the earlier build's twin")
		})
	})
	t.Run("control: retaining the claim through the earlier payment fails the older-writer assertion", func(t *testing.T) {
		requireTypedNodesFinding(t, runPairDatingArm(t, build, pairDatingClaimKept), "naming the earlier payment's claim", func(finding string) bool {
			return strings.Contains(finding, "earlier payment") && strings.Contains(finding, "facts_version")
		})
	})
	t.Run("control: a wrong accepting rank fails the independent canonical check", func(t *testing.T) {
		requireTypedNodesFinding(t, runPairDatingArm(t, build, pairDatingWrongRank), "naming the block's noncanonical rank", func(finding string) bool {
			return strings.Contains(finding, "canonical rank")
		})
	})
}

// requirePairDatingBuild opens the earlier build DISPATCH_PREVIOUS_BUILD names (openPreviousBuild),
// and fails the test where the variable is unset, where openPreviousBuild would skip it: a skipped
// run is no evidence of this case.
func requirePairDatingBuild(t *testing.T) previousBuild {
	t.Helper()
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("%s is unset, and this case runs the earlier build beside this one: build the immutable main merge-base commit EARLIER_BUILD_SHA names with "+
			"packages/envoy/scripts/build-dispatch-build.sh --commit <sha> --out <dir>, then set %s=<dir> (README, Tests)", previousBuildVariable, previousBuildVariable)
	}
	build := openPreviousBuild(t)
	if build.commit == "" {
		t.Fatalf("%s=%s names no commit in its COMMIT file", previousBuildVariable, build.dir)
	}
	return build
}

// pairDatingEnv is what each build's process starts with beside the pair's own: a settle delay of
// an hour, so no settlement writes a version of its own.
func pairDatingEnv() map[string]string {
	return map[string]string{"DISPATCH_TEST_SETTLE_DELAY": time.Hour.String()}
}

// pairDatingCitation is the ordinary paragraph that cites target, which both versions of the first
// arm hold.
func pairDatingCitation(target string) string {
	return "An ordinary paragraph cites " + target + ".\n\n"
}

// runPairDatingArm runs the first arm of the case, with control beside its writes, on a lane
// database of its own, and answers what it found. A premise that does not hold fails the test at
// once (runTypedNodesArm).
func runPairDatingArm(t *testing.T, build previousBuild, control pairDatingControl) typedNodesOutcome {
	t.Helper()
	builds := newTwoBuildsOf(t, build)
	database := builds.database
	current := builds.startCurrent(t, pairDatingEnv())
	restart := holdTypedNodesPasses(t, database, current)
	project := uniqueProjectKey(t, "TYPE")
	current.createProject(t, project, "Deferred typed nodes beside an earlier build")
	issue, _ := current.createIssueIn(t, project, "A deferred version an earlier build indexes", "The issue whose document holds the typed blocks.\n")
	citation := pairDatingCitation("dispatch://" + issue)
	blocks := typedNodesBound + 1
	var outcome typedNodesOutcome
	defer logTypedNodesRecord(t, &outcome)

	// This build writes both versions, the second as c-deferred-typed-nodes writes it.
	document, citing := uploadTypedNodesDocument(t, current, issue, typedNodesFilled(t, typedNodesFirstHead+citation, blocks))
	document.issue = issue
	requireTypedNodesPath(t, current, database, document.id, citing, blocks)
	putTypedNodesLiveTextAhead(t, current, database, document)
	fault := docs.DeferredWriteFault("")
	if control == pairDatingWrongRank {
		fault = docs.FaultWrongRank
	}
	typed := writeTypedNodesVersion(t, current, database, document, typedNodesVersion(t, issue, document, blocks, false, citation), fault, typedNodesArm{blocks: blocks})
	requireTypedNodesRead(t, typed, typedNodesBlocks, document, true)
	outcome.findings = append(outcome.findings, typedNodesWriteFindings(t, typed, typedNodesBlocks, document)...)
	requireTypedNodesPath(t, current, database, document.id, typed.number, blocks)
	outcome.writes = append(outcome.writes, typed)
	dates := requirePairDatingPremise(t, database, document, typed)
	t.Logf("the document's refs row for %s takes its created_at %s and its source_seq %d from an earlier real write of the document, version %d; version %d is dated %s under event %d",
		issue, dates.citedAt.UTC().Format(time.RFC3339Nano), dates.citedSeq, citing, typed.number, dates.versionAt.UTC().Format(time.RFC3339Nano), dates.versionEvent)
	if control == pairDatingTypedRows {
		writePairDatingTypedRows(t, database, document, typed)
	}
	if control == pairDatingClaimKept {
		if _, err := database.Pool.Exec(context.Background(), `alter table document_block_versions disable trigger document_block_versions_facts_paid`); err != nil {
			t.Fatal(err)
		}
	}

	// This build's reconciliation stays stopped with its process, and the earlier build alone
	// indexes the document.
	stop(t, current)
	previous := builds.startPrevious(t, pairDatingEnv())
	restart()
	awaitEarlierBuildIndexed(t, database, document.id, typed.number)
	if control == pairDatingPartOfRetracted {
		plan, inner := typedNodesBlockKey(document, "t-builds"), typedNodesBlockKey(document, typedNodesInner)
		retractTypedNodesRelation(t, database, typedNodesRelation{
			fromKind: plan.Kind, fromID: plan.ID, kind: graphstore.TuplePartOf, toKind: inner.Kind, toID: inner.ID,
		})
	}
	outcome.findings = append(outcome.findings, pairDatingFindings(t, database, document)...)
	reconciled := readTypedNodeRows(t, database, document, typed.hook.Read, "once the earlier build's reconciliation indexed the document")
	findings, repeats := typedNodesStatedFindings(t, pairDatingReconciled, statedByTypedNodesWrite(t, docs.StoreRowsForTest{}, typed.committed), typed.committed, reconciled)
	outcome.findings = append(outcome.findings, findings...)
	outcome.repeats = append(outcome.repeats, typedNodesRepeats{version: typed.number, tuples: repeats})
	outcome.findings = append(outcome.findings, earlierFactsClaimFindings(t, database, document, "earlier payment")...)
	if control == pairDatingNoControl {
		outcome.findings = append(outcome.findings, exerciseEarlierFactsPayments(t, builds, previous, document, typed.number)...)
	}
	t.Logf("the %s indexed version %d of %s", builds.previousName(), typed.number, document.id)
	return outcome
}

// pairDatingDates is what the first arm holds a new pair of an ordinary block to: the document's
// own refs row for the issue its paragraph cites, its created_at and source_seq, and the typed
// version's time and event, which a pass that indexes that version as no first indexing dates the
// pair at (docs' stampVersionEvent).
type pairDatingDates struct {
	citedAt      time.Time
	citedSeq     int64
	versionAt    time.Time
	versionEvent int64
}

// requirePairDatingPremise fails the test unless the document, once the typed version's write
// committed, holds what makes the earlier build's reconciliation a first indexing whose dating
// shows: no document_blocks row and no document_indexed_versions row; no block_refs row of the
// paragraph's mention of the issue, a new pair; and a refs row for the issue whose created_at and
// source_seq are not the typed version's time and the id of the event that recorded it. It answers
// those dates.
func requirePairDatingPremise(t *testing.T, database *store.Store, document typedNodesDocument, write typedNodesWrite) pairDatingDates {
	t.Helper()
	ctx := context.Background()
	var rows, indexed, pairs int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from document_blocks where artifact_id = $1::uuid),
		       (select count(*) from document_indexed_versions where artifact_id = $1::uuid),
		       (select count(*) from block_refs where artifact_id = $1::uuid and kind = 'mentions' and to_kind = $2 and to_id = $3)
	`, document.id, graphstore.KindIssue, document.issue).Scan(&rows, &indexed, &pairs); err != nil {
		t.Fatalf("read the document's rows before the earlier build starts: %v", err)
	}
	if rows != 0 || indexed != 0 || pairs != 0 {
		t.Fatalf("before the earlier build starts the document holds %d document_blocks rows, %d indexed versions and %d rows of its paragraph's pair: "+
			"want none of them, so that build's reconciliation is the document's first indexing", rows, indexed, pairs)
	}
	var dates pairDatingDates
	var citedSeq, versionEvent *int64
	if err := database.Pool.QueryRow(ctx, `
		select r.created_at, r.source_seq, v.created_at,
		       (select max(e.id) from events e
		        where e.type = 'artifact.version' and e.payload->>'artifact_id' = r.from_id
		          and e.payload->'version'->>'number' = v.number::text)
		from refs r
		join artifact_versions v on v.artifact_id = r.from_id::uuid and v.number = $4
		where r.from_kind = 'artifact' and r.from_id = $1 and r.to_kind = $2 and r.to_id = $3
	`, document.id, graphstore.KindIssue, document.issue, write.number).Scan(&dates.citedAt, &citedSeq, &dates.versionAt, &versionEvent); err != nil {
		t.Fatalf("read the document's refs row for %s and version %d's time and event: %v", document.issue, write.number, err)
	}
	if citedSeq == nil || versionEvent == nil || dates.citedAt.Equal(dates.versionAt) || *citedSeq == *versionEvent {
		t.Fatalf("the document's refs row for %s is dated %s under event %s, and version %d %s under event %s: want a refs row of another time and another event than the version's",
			document.issue, dates.citedAt, pairDatingSeqText(citedSeq), write.number, dates.versionAt, pairDatingSeqText(versionEvent))
	}
	dates.citedSeq, dates.versionEvent = *citedSeq, *versionEvent
	return dates
}

// pairDatingFindings is every way the block_refs pairs of the document's ordinary blocks fall short
// of a first indexing's dating once the earlier build indexed the document: each pair whose target
// the document's own refs rows name must hold that row's created_at and source_seq, each finding
// naming the pair and the field, and at least one such pair must exist.
func pairDatingFindings(t *testing.T, database *store.Store, document typedNodesDocument) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select r.block_id, d.type, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, f.created_at, f.source_seq
		from block_refs r
		join document_blocks d on d.artifact_id = r.artifact_id and d.block_id = r.block_id
		join refs f on f.from_kind = 'artifact' and f.from_id = r.artifact_id::text and f.to_kind = r.to_kind and f.to_id = r.to_id
		where r.artifact_id = $1::uuid and not (d.type = any($2::text[]))
		order by r.block_id, r.kind, r.to_kind, r.to_id
	`, document.id, refs.AcceptedBlockTypes)
	if err != nil {
		t.Fatalf("read the pairs of the document's ordinary blocks: %v", err)
	}
	defer rows.Close()
	var findings []string
	found := 0
	for rows.Next() {
		var block, typ, kind, toKind, toID string
		var pairAt, citedAt time.Time
		var pairSeq, citedSeq *int64
		if err := rows.Scan(&block, &typ, &kind, &toKind, &toID, &pairAt, &pairSeq, &citedAt, &citedSeq); err != nil {
			t.Fatalf("read the pairs of the document's ordinary blocks: %v", err)
		}
		found++
		name := fmt.Sprintf("the pair (%s, %s, %s %s) of a %s block", block, kind, toKind, toID, typ)
		if !pairAt.Equal(citedAt) {
			findings = append(findings, fmt.Sprintf("%s: %s holds created_at %s, want the document's refs row's %s, as a first indexing dates it",
				pairDatingReconciled, name, pairAt.UTC().Format(time.RFC3339Nano), citedAt.UTC().Format(time.RFC3339Nano)))
		}
		if (pairSeq == nil) != (citedSeq == nil) || pairSeq != nil && *pairSeq != *citedSeq {
			findings = append(findings, fmt.Sprintf("%s: %s holds source_seq %s, want the document's refs row's %s, as a first indexing dates it",
				pairDatingReconciled, name, pairDatingSeqText(pairSeq), pairDatingSeqText(citedSeq)))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pairs of the document's ordinary blocks: %v", err)
	}
	if found == 0 {
		findings = append(findings, fmt.Sprintf("%s: no block_refs pair of an ordinary block names a target of the document's refs rows, so no pair shows how the earlier build dates a first indexing",
			pairDatingReconciled))
	}
	return findings
}

// pairDatingSeqText is an event id column's value as a finding reads it, "null" for none.
func pairDatingSeqText(seq *int64) string {
	if seq == nil {
		return "null"
	}
	return strconv.FormatInt(*seq, 10)
}

// writePairDatingTypedRows writes, in a transaction of its own on a connection of the test's, the
// first control's rows: the document_blocks row and the document_block_texts row of each block the
// write read inside its transaction, the typed blocks and each block their placement climbs
// through, as a write that also indexed those blocks would leave them: its type, its node, its
// parent, the sha256 and the excerpt of its text in the version's markdown, changed at the version.
// The earlier build then finds rows where no pass has indexed the document. No product code writes
// them.
func writePairDatingTypedRows(t *testing.T, database *store.Store, document typedNodesDocument, write typedNodesWrite) {
	t.Helper()
	ctx := context.Background()
	var markdown string
	var versionAt time.Time
	if err := database.Pool.QueryRow(ctx, `select markdown, created_at from artifact_versions where artifact_id = $1::uuid and number = $2`,
		document.id, write.number).Scan(&markdown, &versionAt); err != nil {
		t.Fatalf("read version %d of %s: %v", write.number, document.id, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that writes the typed rows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, key := range write.hook.Read {
		id, own := strings.CutPrefix(key.ID, document.ref+"#")
		at := slices.IndexFunc(write.served, func(block model.ArtifactBlock) bool { return block.ID == id })
		if !own || at < 0 {
			t.Fatalf("the write read %s, which is no block the server serves for version %d", key.ID, write.number)
		}
		block := write.served[at]
		if block.From < 0 || block.From > block.To || block.To > len(markdown) {
			t.Fatalf("block %s spans %d to %d of a version of %d bytes", id, block.From, block.To, len(markdown))
		}
		body := markdown[block.From:block.To]
		var parent *string
		if above := write.placement.parent[id]; above != "" {
			parent = &above
		}
		if _, err := tx.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address, parent_block_id)
			values ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $3, $10)
		`, document.id, id, key.ID, block.Type, refs.BlockTextSum(body), refs.BlockExcerpt(body, text.Origins{}), write.number, versionAt, key.Kind, parent); err != nil {
			t.Fatalf("write the document_blocks row of %s: %v", id, err)
		}
		if _, err := tx.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, $3, $4)`,
			document.id, id, write.number, body); err != nil {
			t.Fatalf("write the document_block_texts row of %s: %v", id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the typed rows: %v", err)
	}
}

// awaitEarlierBuildIndexed waits for the document's block index to stand at version, which the
// pass that indexed it commits with its rows; it reads no column a build before this one may not
// write.
func awaitEarlierBuildIndexed(t *testing.T, database *store.Store, artifactID string, version int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the block-index reconciliation to index %s at version %d", artifactID, version), func() (string, bool) {
		indexed := typedNodesIndexedVersion(t, database, artifactID)
		return "version " + typedNodesVersionText(indexed), indexed != nil && *indexed == version
	})
}

// twinDocumentNode is what the second arm compares of a node: its supertag, its state and its
// attributes, the attributes with each name of its own document written as the other's would be
// (twinDocumentState).
type twinDocumentNode struct{ supertag, state, attributes string }

// twinDocumentState is what one document of the second arm holds once a version's reconciliation
// ran: the name of each of its blocks (names, by block id: its path of positions from the
// document's top in that version's render, or, for a block of the version before that this one no
// longer holds, the name the version before gave it), each of its block nodes by that name, and
// each relation out of or into one of them, named by its ends and its kind, with whether its newest
// tuple asserts it. A far end that is no block of the document is named by its kind and its id,
// with the document's ref_key, its issue's key and the pointers' risk and constraint written as
// placeholders, so the two documents' names meet.
type twinDocumentState struct {
	names     map[string]string
	nodes     map[string]twinDocumentNode
	relations map[string]bool
	canonical []string
}

// twinDocument is one document of the second arm: the document, whose issue it names, the pointers
// its requirement and check took, and what it held after each version's reconciliation.
type twinDocument struct {
	document      typedNodesDocument
	pointers      typedNodesPointers
	adds, removes twinDocumentState
}

// runTwinDocumentArm runs the second arm of the case on a lane database of its own, the third
// control's fault armed where stray holds, and answers what it found.
func runTwinDocumentArm(t *testing.T, build previousBuild, stray bool) typedNodesOutcome {
	t.Helper()
	builds := newTwoBuildsOf(t, build)
	project := uniqueProjectKey(t, "TWIN")

	// The earlier build alone writes and reconciles the twin.
	previous := builds.startPrevious(t, pairDatingEnv())
	previous.createProject(t, project, "A deferred document and its earlier build's twin")
	twin := writeTwinDocument(t, builds, previous, project, nil)
	stop(t, previous)

	// This build alone writes and reconciles its own.
	current := builds.startCurrent(t, pairDatingEnv())
	var beforeIndex func(typedNodesDocument)
	if stray {
		beforeIndex = func(document typedNodesDocument) { armTypedNodesFault(t, current, document, docs.FaultStrayServes) }
	}
	own := writeTwinDocument(t, builds, current, project, beforeIndex)
	t.Logf("the %s wrote the twin %s, and this build the document %s", builds.previousName(), twin.document.id, own.document.id)

	var outcome typedNodesOutcome
	outcome.findings = append(outcome.findings, twin.adds.canonical...)
	outcome.findings = append(outcome.findings, twin.removes.canonical...)
	outcome.findings = append(outcome.findings, own.adds.canonical...)
	outcome.findings = append(outcome.findings, own.removes.canonical...)
	outcome.findings = append(outcome.findings, twinDocumentFindings(twinAdds, twin.adds, own.adds)...)
	outcome.findings = append(outcome.findings, twinDocumentFindings(twinRemoves, twin.removes, own.removes)...)
	return outcome
}

// writeTwinDocument writes, through process alone, on a new issue of project, the versions
// c-deferred-typed-nodes writes - a first version above the bound with no typed block, the version
// that adds the typed blocks and, once the first requirement takes a constrained_by and the check a
// risk's prevented_by through their routes, the version that removes both - with its passes held
// off at each write and let run to index each version, and answers the document with what it holds
// after each reconciliation. beforeIndex, where it is not nil, runs once the version that adds the
// typed blocks is written and before its reconciliation runs.
func writeTwinDocument(t *testing.T, builds *twoBuilds, process *dispatchProcess, project string, beforeIndex func(typedNodesDocument)) twinDocument {
	t.Helper()
	database := builds.database
	blocks := typedNodesBound + 1
	restart := holdTypedNodesPasses(t, database, process)
	issue, _ := process.createIssueIn(t, project, "A deferred version's typed nodes", "The issue whose document holds the typed blocks.\n")
	document, opened := uploadTypedNodesDocument(t, process, issue, typedNodesFilled(t, typedNodesFirstHead, blocks))
	document.issue = issue
	requireTwinDocumentOwed(t, process, database, document, opened, blocks)
	putTypedNodesLiveTextAhead(t, process, database, document)
	_, adds := uploadTypedNodesDocument(t, process, issue, typedNodesVersion(t, issue, document, blocks, false, ""))
	requireTwinDocumentOwed(t, process, database, document, adds, blocks)
	if beforeIndex != nil {
		beforeIndex(document)
	}
	restart()
	awaitEarlierBuildIndexed(t, database, document.id, adds)
	twin := twinDocument{document: document}
	twin.adds = readTwinDocumentState(t, process, database, twin, nil, process == builds.current())

	restart = holdTypedNodesPasses(t, database, process)
	twin.pointers = seedTypedNodesPointers(t, process, issue, document)
	_, removes := uploadTypedNodesDocument(t, process, issue, typedNodesVersion(t, issue, document, blocks, true, ""))
	requireTwinDocumentOwed(t, process, database, document, removes, blocks)
	restart()
	awaitEarlierBuildIndexed(t, database, document.id, removes)
	twin.removes = readTwinDocumentState(t, process, database, twin, &twin.adds, process == builds.current())
	return twin
}

// requireTwinDocumentOwed fails the test unless process serves blocks blocks of the document at
// version and the document still owes its block index while the passes are held off: the version
// was left to the reconciliation. It reads no line a build before this one may log otherwise.
func requireTwinDocumentOwed(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, version, blocks int) {
	t.Helper()
	if served := typedNodesServed(t, process, document.id); len(served) != blocks {
		t.Fatalf("the server serves %d blocks of version %d of %s, want %d", len(served), version, document.id, blocks)
	}
	if indexed := typedNodesIndexedVersion(t, database, document.id); indexed != nil {
		t.Fatalf("the block index of %s stands at version %d while the passes are held off: version %d of %d blocks was not left to the reconciliation",
			document.id, *indexed, version, blocks)
	}
}

// twinDocumentPlaces is the path of positions from the document's top of each block of served,
// the blocks a version's render holds, by block id: the index of each block among the blocks its
// placement gives the same parent (refs.PlaceBlocks, refs.ParentPositions), after its parent's
// path.
func twinDocumentPlaces(refKey string, served []model.ArtifactBlock) map[string]string {
	nodes, placed, parents := refs.PlaceBlocks(refKey, served)
	parentAt := refs.ParentPositions(len(nodes), placed, parents)
	paths := make([]string, len(nodes))
	children := map[int]int{}
	names := make(map[string]string, len(nodes))
	for position, node := range nodes {
		parent := parentAt[position]
		prefix := ""
		if parent >= 0 {
			prefix = paths[parent]
		}
		paths[position] = prefix + "/" + strconv.Itoa(children[parent])
		children[parent]++
		names[node.ID] = paths[position]
	}
	return names
}

// readTwinDocumentState reads what the document of twin holds now (twinDocumentState), its blocks
// named by the render process serves now, and, where earlier is not nil, each block of the version
// before that this render no longer holds by the name earlier gave it.
func readTwinDocumentState(t *testing.T, process *dispatchProcess, database *store.Store, twin twinDocument, earlier *twinDocumentState, requireCanonical bool) twinDocumentState {
	t.Helper()
	ctx := context.Background()
	served := typedNodesServed(t, process, twin.document.id)
	state := twinDocumentState{
		names:     twinDocumentPlaces(twin.document.ref, served),
		nodes:     map[string]twinDocumentNode{},
		relations: map[string]bool{},
	}
	if earlier != nil {
		for id, name := range earlier.names {
			if _, held := state.names[id]; !held {
				state.names[id] = "of the version before at " + name
			}
		}
	}
	var placeholders []string
	for _, pair := range [][2]string{
		{twin.document.ref, "DOCUMENT"}, {twin.document.issue, "ISSUE"}, {twin.pointers.risk.ID, "RISK"},
		{twin.pointers.constraintAddress, "CONSTRAINT-ADDRESS"}, {twin.pointers.constraint, "CONSTRAINT"},
	} {
		if pair[0] != "" {
			placeholders = append(placeholders, pair[0], pair[1])
		}
	}
	placeholder := strings.NewReplacer(placeholders...)
	name := func(kind, id string) string {
		if block, own := strings.CutPrefix(id, twin.document.ref+"#"); own && kind == refs.BlockNodeKind {
			if at, named := state.names[block]; named {
				return "block at " + at
			}
			return "block in no render, " + block
		}
		return kind + " " + placeholder.Replace(id)
	}

	nodes, err := database.Pool.Query(ctx, `
		select id, supertag, state, attributes::text from graph_nodes
		where kind = $1 and left(id, length($2) + 1) = $2 || '#'`, refs.BlockNodeKind, twin.document.ref)
	if err != nil {
		t.Fatalf("read the block nodes of %s: %v", twin.document.ref, err)
	}
	for nodes.Next() {
		var id string
		var node twinDocumentNode
		if err := nodes.Scan(&id, &node.supertag, &node.state, &node.attributes); err != nil {
			nodes.Close()
			t.Fatalf("read the block nodes of %s: %v", twin.document.ref, err)
		}
		node.attributes = placeholder.Replace(node.attributes)
		state.nodes[name(refs.BlockNodeKind, id)] = node
	}
	nodes.Close()
	if err := nodes.Err(); err != nil {
		t.Fatalf("read the block nodes of %s: %v", twin.document.ref, err)
	}

	tuples, err := database.Pool.Query(ctx, `
		select from_kind, from_id, kind, to_kind, to_id, asserted from graph_tuples
		where (from_kind = $1 and left(from_id, length($2) + 1) = $2 || '#')
		   or (to_kind = $1 and left(to_id, length($2) + 1) = $2 || '#')
		order by seq`, refs.BlockNodeKind, twin.document.ref)
	if err != nil {
		t.Fatalf("read the tuples of the block nodes of %s: %v", twin.document.ref, err)
	}
	for tuples.Next() {
		var tuple typedTupleRow
		if err := tuples.Scan(&tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind, &tuple.ToID, &tuple.Asserted); err != nil {
			tuples.Close()
			t.Fatalf("read the tuples of the block nodes of %s: %v", twin.document.ref, err)
		}
		if tuple.ToKind == graphstore.KindValue && (tuple.Kind == "node_type" || tuple.Kind == "rank") {
			continue
		}
		state.relations[fmt.Sprintf("the %s relation from %s to %s", tuple.Kind, name(tuple.FromKind, tuple.FromID), name(tuple.ToKind, tuple.ToID))] = tuple.Asserted
	}
	tuples.Close()
	if err := tuples.Err(); err != nil {
		t.Fatalf("read the tuples of the block nodes of %s: %v", twin.document.ref, err)
	}
	blocks := typedNodesBlocks
	if earlier != nil {
		blocks = typedNodesKept()
	}
	keys := typedNodesKeys(twin.document, blocks)
	placement := placeTypedNodes(twin.document.ref, served)
	for _, block := range blocks {
		for _, ancestor := range placement.chain(block.id) {
			key := typedNodesBlockKey(twin.document, ancestor)
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	canonical := readTypedNodeRows(t, database, twin.document, keys, "the independently compared twin facts")
	if !requireCanonical {
		for _, tuple := range decodeTypedNodesRead(t, canonical).tuples {
			if tuple.ToKind == graphstore.KindValue && (tuple.Kind == "node_type" || tuple.Kind == "rank") {
				requireCanonical = true
				break
			}
		}
	}
	if requireCanonical {
		state.canonical = canonicalTypedFactsFindings(t, "the independent twin comparison", canonical, placement, twin.document, blocks)
	}
	return state
}

// twinDocumentFindings is every way own, what this build's document held at stage, differs from
// twin, what the earlier build's twin held there: a node one holds and the other does not, a node
// whose supertag, state or attributes differ, and a relation that stands in one and not in the
// other, in name order.
func twinDocumentFindings(stage string, twin, own twinDocumentState) []string {
	var findings []string
	for _, name := range twinNames(twin.nodes, own.nodes) {
		was, inTwin := twin.nodes[name]
		is, inOwn := own.nodes[name]
		switch {
		case !inTwin:
			findings = append(findings, fmt.Sprintf("%s: this build's document holds the node of the %s, %+v, and the earlier build's twin none", stage, name, is))
		case !inOwn:
			findings = append(findings, fmt.Sprintf("%s: the earlier build's twin holds the node of the %s, %+v, and this build's document none", stage, name, was))
		case was != is:
			findings = append(findings, fmt.Sprintf("%s: the node of the %s is %+v in this build's document and %+v in the earlier build's twin", stage, name, is, was))
		}
	}
	for _, relation := range twinNames(twin.relations, own.relations) {
		switch stands, standsInTwin := own.relations[relation], twin.relations[relation]; {
		case stands && !standsInTwin:
			findings = append(findings, fmt.Sprintf("%s: %s stands in this build's document and not in the earlier build's twin", stage, relation))
		case !stands && standsInTwin:
			findings = append(findings, fmt.Sprintf("%s: %s stands in the earlier build's twin and not in this build's document", stage, relation))
		}
	}
	return findings
}

// twinNames is each key of a and of b, once, in order.
func twinNames[V any](a, b map[string]V) []string {
	names := slices.Collect(maps.Keys(a))
	for name := range b {
		if _, held := a[name]; !held {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
