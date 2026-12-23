//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	predicateCostProject          = "LCOST"
	predicateCostHeavyBlocks      = 8_001
	predicateCostInbound          = 5_000
	predicateCostHistoryRows      = 50_000
	predicateCostHistoryDocuments = 7
	predicateCostPersonComments   = 200
	predicateCostChain            = 50
	predicateCostRequirements     = 20
	predicateCostChildren         = 20
	predicateCostRatio            = 1.25
	predicateCostPhrase           = "quillon"
	predicateCostIndexWait        = 30 * time.Minute
	predicateCostScaleTestEnv     = "LEGION_SCALE_TEST"
	predicateCostScaleEnv         = "LEGION_READ_COST_SCALE"
	predicateCostControlEnv       = "LEGION_READ_COST_CONTROL"
	predicateCostDropInbound      = "drop-inbound-indexes"
)

var predicateCostInboundIndexes = []string{"graph_tuples_as_of_in"}

var predicateCostJITOff = map[string]string{"jit": "off"}

const predicateCostSessionJIT = `select current_setting('jit'), coalesce((select s.setconfig from pg_db_role_setting s
	join pg_database d on d.oid = s.setdatabase where d.datname = current_database() and s.setrole = 0), '{}')`

const predicateCostInboundLookup = `
	select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq
	from graph_edges g where g.to_kind = 'block' and g.to_id = (select $1::text)
	order by g.created_at desc, g.kind, g.from_kind, g.from_id`

func predicateCostControlOf(t *testing.T) string {
	t.Helper()
	switch control := strings.TrimSpace(os.Getenv(predicateCostControlEnv)); control {
	case "", predicateCostDropInbound:
		return control
	default:
		t.Fatalf("%s=%q: want %q, the check's negative control, or nothing", predicateCostControlEnv, control, predicateCostDropInbound)
		return ""
	}
}

var predicateCostKinds = []string{"trade-off", "inversion", "botec", "second-order"}

type predicateCostSizes struct {
	scale                                            float64
	heavyBlocks, inbound, historyRows, historyBlocks int
	personComments                                   int
	readings                                         int
}

func predicateCostSizesOf(t *testing.T) predicateCostSizes {
	t.Helper()
	scale := 1.0
	if raw := strings.TrimSpace(os.Getenv(predicateCostScaleEnv)); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || parsed <= 0 || parsed > 1 {
			t.Fatalf("%s=%q: want a fraction above 0 and at most 1, the share of the check's sizes this run writes",
				predicateCostScaleEnv, raw)
		}
		scale = parsed
	}
	share := func(full, floor int) int { return max(int(math.Round(float64(full)*scale)), floor) }
	historyRows := share(predicateCostHistoryRows, predicateCostHistoryDocuments*100)
	return predicateCostSizes{
		scale:          scale,
		heavyBlocks:    share(predicateCostHeavyBlocks, 100),
		inbound:        share(predicateCostInbound, 10),
		historyRows:    historyRows,
		historyBlocks:  (historyRows + predicateCostHistoryDocuments - 1) / predicateCostHistoryDocuments,
		personComments: share(predicateCostPersonComments, 10),
		readings:       share(costReadReadings, 20),
	}
}

func (s predicateCostSizes) heavyName() string {
	return "an issue of " + predicateCostCount(s.heavyBlocks) + " blocks nested eight deep"
}

func (s predicateCostSizes) inboundName() string {
	return "a node with " + predicateCostCount(s.inbound) + " inbound tuples"
}

func (s predicateCostSizes) historyName() string {
	return "a person with " + predicateCostCount(s.historyRows) + " rows of unrelated history"
}

func (predicateCostSizes) lensName() string {
	return "a spec with a chain of " + strconv.Itoa(predicateCostChain) +
		" triggered lenses, half of them reserved for their author"
}

type predicateCostLensRead struct {
	Lenses []predicateCostLens `json:"lenses"`
	Chains []struct {
		Lenses    []predicateCostLens `json:"lenses"`
		StoppedAt *string             `json:"stopped_at"`
	} `json:"chains"`
}

type predicateCostLens struct {
	Address    string `json:"address"`
	Visibility string `json:"visibility"`
}

func predicateCostLensesHold(t *testing.T, arm *costArm, shape *predicateCostShape) []string {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(shape.documentRef), "", http.StatusOK)
	var answer predicateCostLensRead
	if err := json.Unmarshal(read, &answer); err != nil {
		t.Fatalf("%s: read the lenses on %s: %v: %s", arm.name, shape.documentRef, err, read)
	}
	addresses := func(lenses []predicateCostLens) []string {
		listed := make([]string, len(lenses))
		for index, lens := range lenses {
			listed[index] = lens.Address
		}
		return listed
	}
	if got := strings.Join(addresses(answer.Lenses), " "); got != strings.Join(shape.lenses, " ") {
		t.Fatalf("%s: the lens read of %s lists %d lens(es), and the shape invoked %d on it in this order: %v",
			arm.name, shape.documentRef, len(answer.Lenses), len(shape.lenses), shape.lenses)
	}
	if len(answer.Chains) != 1 || answer.Chains[0].StoppedAt != nil ||
		strings.Join(addresses(answer.Chains[0].Lenses), " ") != strings.Join(shape.lenses, " ") {
		t.Fatalf("%s: the lens read of %s answers %d chain(s), and the shape is one chain of all %d lenses listed whole with no stop: %s",
			arm.name, shape.documentRef, len(answer.Chains), predicateCostChain, read)
	}
	authorOnly := 0
	for _, lens := range answer.Lenses {
		if lens.Visibility == "author" {
			authorOnly++
		}
	}
	if authorOnly != predicateCostChain/2 {
		t.Fatalf("%s: %d of the %d lenses on %s are reserved for their author, and the shape states half of them",
			arm.name, authorOnly, predicateCostChain, shape.documentRef)
	}
	triggers := arm.count(t, `
		select count(*) from graph_tuples g join graph_nodes n on n.kind = g.from_kind and n.id = g.from_id
		where g.kind = 'triggered_by' and g.asserted and n.kind = 'lens'`)
	return []string{
		fmt.Sprintf("%d lenses on the spec, which the lens read lists as one chain of %d with no stop",
			len(answer.Lenses), len(answer.Chains[0].Lenses)),
		fmt.Sprintf("%d of them reserved for their author", authorOnly),
		fmt.Sprintf("%d triggered_by tuple(s) between them", triggers),
	}
}

func settlePredicateCost(t *testing.T, arm *costArm, shapes []*predicateCostShape) {
	t.Helper()
	for _, shape := range shapes {
		if shape.outOf == "" {
			shape.outOf = readCostPointerAt(t, arm, shape.into, readCostEdges(t, arm, "to", shape.into))
		}
		shape.rows = append(shape.holds(t, arm, shape),
			fmt.Sprintf("%d block(s) of the issue's documents", arm.count(t,
				`select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id where a.issue_key = $1`, shape.issue)),
			fmt.Sprintf("%d block reference(s)", arm.count(t,
				`select count(*) from block_refs r join artifacts a on a.id = r.artifact_id where a.issue_key = $1`, shape.issue)),
			fmt.Sprintf("%d comment(s)", arm.count(t, `select count(*) from comments where issue_key = $1`, shape.issue)),
			predicateCostCoverageHolds(t, arm, shape),
			predicateCostTreeHolds(t, arm, shape))
		t.Logf("%s: the shape %q holds %s", arm.name, shape.name, strings.Join(shape.rows, ", "))
	}
}

func predicateCostCoverageHolds(t *testing.T, arm *costArm, shape *predicateCostShape) string {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/issues/"+shape.issue+"/coverage", "", http.StatusOK)
	var coverage struct {
		Requirements []struct {
			BlockID   string `json:"block_id"`
			Checks    int    `json:"checks"`
			PlanTasks int    `json:"plan_tasks"`
		} `json:"requirements"`
	}
	if err := json.Unmarshal(read, &coverage); err != nil {
		t.Fatalf("%s: read the coverage of %s: %v: %s", arm.name, shape.issue, err, read)
	}
	served := 0
	for _, requirement := range coverage.Requirements {
		if requirement.Checks > 0 && requirement.PlanTasks > 0 {
			served++
		}
	}
	if len(coverage.Requirements) != predicateCostRequirements || served != predicateCostRequirements {
		t.Fatalf("%s: the coverage of %s answers %d requirement(s), %d of them served by a check and a plan task, and the shape's spec marks %d, each served: %s",
			arm.name, shape.issue, len(coverage.Requirements), served, predicateCostRequirements, read)
	}
	return fmt.Sprintf("%d requirement(s) of its spec, each served by a check and a plan task", served)
}

func predicateCostTreePath(shape *predicateCostShape) string {
	return "/api/v1/issues?parent=" + url.QueryEscape(shape.issue)
}

func predicateCostTreeHolds(t *testing.T, arm *costArm, shape *predicateCostShape) string {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, predicateCostTreePath(shape), "", http.StatusOK)
	var children []struct {
		Key    string  `json:"key"`
		Parent *string `json:"parent"`
	}
	if err := json.Unmarshal(read, &children); err != nil {
		t.Fatalf("%s: read the issue tree of %s: %v: %s", arm.name, shape.issue, err, read)
	}
	for _, child := range children {
		if child.Parent == nil || *child.Parent != shape.issue {
			t.Fatalf("%s: the issue tree of %s lists %s, whose parent is not %s: %s", arm.name, shape.issue, child.Key, shape.issue, read)
		}
	}
	if len(children) != predicateCostChildren {
		t.Fatalf("%s: the issue tree of %s lists %d child issue(s), and the shape wrote %d under it: %s",
			arm.name, shape.issue, len(children), predicateCostChildren, read)
	}
	return fmt.Sprintf("%d child issue(s), which the issue tree lists", len(children))
}

func requirePredicateCostAuthorNodes(t *testing.T, head *costArm) {
	t.Helper()
	elsewhere := head.count(t, `
		select count(*) from graph_nodes
		where visibility = 'author' and kind <> 'lens' and not (kind = 'block' and id like 'lens/%')`)
	lensNodes := head.count(t, `
		select count(*) from graph_nodes
		where visibility = 'author' and (kind = 'lens' or (kind = 'block' and id like 'lens/%'))`)
	t.Logf("%s: the first three shapes hold %d node(s) reserved for its author, because no block of a document takes author; "+
		"the fourth holds %d, its author-only lenses and their findings", head.name, elsewhere, lensNodes)
	if elsewhere != 0 {
		t.Fatalf("%s: the store holds %d node(s) reserved for its author outside the fourth shape's lenses and findings, and the first three shapes state none",
			head.name, elsewhere)
	}
}

func dropPredicateCostInboundIndexes(t *testing.T, head *costArm, shape *predicateCostShape) {
	t.Helper()
	var node string
	if err := head.pool.QueryRow(context.Background(), `
		select b.node_id from document_blocks b join artifacts a on a.id = b.artifact_id
		where a.issue_key = $1 and b.block_id = $2`, shape.issue, predicateCostBlockID(shape.into)).Scan(&node); err != nil {
		t.Fatalf("%s: read the node id of %s, the node of %q: %v", head.name, shape.into, shape.name, err)
	}
	reads := func(plan string) []string {
		return slices.DeleteFunc(slices.Clone(predicateCostInboundIndexes), func(index string) bool { return !strings.Contains(plan, index) })
	}
	before := predicateCostInboundPlan(t, head, node)
	t.Logf("%s=%s: %s's plan of the tuples into %s, the node of %q, before the drop (it reads %v):\n%s",
		predicateCostControlEnv, predicateCostDropInbound, head.name, shape.into, shape.name, reads(before), before)
	if len(reads(before)) == 0 {
		t.Fatalf("%s=%s: %s's plan of the tuples into %s reads none of %v before the drop, so the drop is no control of that read",
			predicateCostControlEnv, predicateCostDropInbound, head.name, shape.into, predicateCostInboundIndexes)
	}
	for _, index := range predicateCostInboundIndexes {
		if _, err := head.pool.Exec(context.Background(), "drop index "+index); err != nil {
			t.Fatalf("%s=%s: drop %s from %s's database: %v", predicateCostControlEnv, predicateCostDropInbound, index, head.name, err)
		}
	}
	after := predicateCostInboundPlan(t, head, node)
	t.Logf("%s=%s: %s's plan of the tuples into %s after the drop of %v from its database:\n%s",
		predicateCostControlEnv, predicateCostDropInbound, head.name, shape.into, predicateCostInboundIndexes, after)
	if left := reads(after); len(left) != 0 {
		t.Fatalf("%s=%s: %s's plan of the tuples into %s still reads %v after the drop", predicateCostControlEnv, predicateCostDropInbound,
			head.name, shape.into, left)
	}
}

func predicateCostInboundPlan(t *testing.T, arm *costArm, node string) string {
	t.Helper()
	rows, err := arm.pool.Query(context.Background(), "explain "+predicateCostInboundLookup, node)
	if err != nil {
		t.Fatalf("%s: explain the tuples into %s: %v", arm.name, node, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: explain the tuples into %s: %v", arm.name, node, err)
	}
	return strings.Join(lines, "\n")
}

type predicateCostRead struct {
	name     string
	headOnly bool
	cutAt    string
	path     func(shape *predicateCostShape) string
}

const predicateCostClosureBound = 2 * time.Second

func predicateCostReads() []predicateCostRead {
	return []predicateCostRead{
		{name: "the list of a kind (GET /api/v1/block-links)", path: func(shape *predicateCostShape) string {
			return "/api/v1/block-links?from=" + url.QueryEscape(shape.documentRef) + "&to=" + url.QueryEscape(shape.linksTo)
		}},
		{name: "search (GET /api/v1/search)", path: func(shape *predicateCostShape) string {
			return "/api/v1/search?project=" + predicateCostProject + "&q=" + url.QueryEscape(shape.phrase)
		}},
		{name: "the tuples out of a node (GET /api/v1/references?from=)", path: func(shape *predicateCostShape) string {
			return "/api/v1/references?from=" + url.QueryEscape(shape.outOf)
		}},
		{name: "the tuples into a node (GET /api/v1/references?to=)", path: func(shape *predicateCostShape) string {
			return "/api/v1/references?to=" + url.QueryEscape(shape.into)
		}},
		{name: "the backlink counts (GET /api/v1/issues/{key})", path: func(shape *predicateCostShape) string {
			return "/api/v1/issues/" + shape.issue
		}},
		{name: "the issue tree (GET /api/v1/issues?parent=)", path: predicateCostTreePath},
		{name: "GET /api/v1/lenses with its chains", headOnly: true, path: func(shape *predicateCostShape) string {
			return "/api/v1/lenses?on=" + url.QueryEscape(shape.documentRef)
		}},
		{name: "the coverage read (GET /api/v1/issues/{key}/coverage)", path: func(shape *predicateCostShape) string {
			return "/api/v1/issues/" + shape.issue + "/coverage"
		}},
		{name: "the references panel read (GET /api/v1/issues/{key}/references)", cutAt: "REFERENCES_TIMEOUT", path: func(shape *predicateCostShape) string {
			return "/api/v1/issues/" + shape.issue + "/references"
		}},
	}
}

func predicateCostCount(count int) string {
	digits := strconv.Itoa(count)
	var written strings.Builder
	for index, digit := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			written.WriteByte(',')
		}
		written.WriteRune(digit)
	}
	return written.String()
}

func predicateCostDocumentOf(ref string) string {
	if cut := strings.LastIndex(ref, "#b-"); cut >= 0 {
		return ref[:cut]
	}
	return ref
}

func predicateCostBlockID(ref string) string {
	if cut := strings.LastIndex(ref, "#b-"); cut >= 0 {
		return ref[cut+len("#b-"):]
	}
	return ref
}

func predicateCostShapePhrase(shape string) string { return predicateCostPhrase + shape }

// The reads this child touches get no slower, over the shapes that can make one ruinous.
//
// This child adds five kinds to the reads of the graph and changes what each read takes as
// present (a node not gone, rather than a node live), so a read that is unchanged on one shape can
// be ruinous on another. The run states its four shapes and prints the row counts of each: an
// issue of 8,001 blocks nested eight deep, a node with 5,000 inbound tuples and a person with
// 50,000 rows of unrelated history, which both builds write through their own APIs with the same
// requests; and, on this head alone, a spec with a chain of 50 triggered lenses, half of them
// reserved for their author. The first three shapes hold no node reserved for its author, because
// no block of a document takes `author`, and the run asserts that of this head's store.
//
// It measures nine reads over each shape: the list of a kind, search, the tuples out of a node, the
// tuples into a node, the backlink counts, the issue tree (the list of the shape's issue's
// children, each shape's issue holding predicateCostChildren), GET /api/v1/lenses with its chains,
// the coverage read and the references panel read, each named with its route. The base build is the
// commit BASELINE_SHA names, which c-read-cost's run string sets, where it is unset, to the merge
// base with the branch of cybermonklabs/legion#4173, the release this child lands after; a base
// whose tree holds no migration 20261109013400 (graph_store) is refused before anything is
// built, naming the base (predicateCostBaseHoldsTheStore), since a base with no store measures
// nothing this child changed.
// Each build serves a database of its own (startCostArmsWith), which holds jit = off from before
// that build's server starts, as production's Cloud SQL runs with JIT off (predicateCostJITOff);
// the run reads the setting on each before it seeds. Both builds are read in one loop, one reading
// on each in each turn, the build that goes first alternating, after one warm-up reading on each
// that is not counted (costInterleaved). The corpus is vacuumed and analysed after the seed and the
// backfill (costArm.vacuumAnalyze), and the block-index lease of each build is held while the
// readings are taken (costHoldBlockIndex).
// It takes 200 readings of each read over each shape on each build and prints the nearest-rank
// p50, p95 and p99. A read whose p50 at this head is more than 1.25 times its p50 at the base
// build fails the test, and the failure prints the read, the shape and both builds' readings. The
// p95 and the p99 bind nothing. GET /api/v1/lenses and the fourth shape have no reading at the
// base build, so they are printed and bind nothing either.
//
// It runs only where LEGION_SCALE_TEST=1 is set, under the basebuild tag, and no CI job runs it.
// LEGION_READ_COST_SCALE writes and reads a share of these sizes, for a smoke of the test that is
// no reading of the check: such a run measures and prints every reading and then ends in SKIP.
// LEGION_READ_COST_CONTROL set to drop-inbound-indexes runs the check's negative control
// (predicateCostControlEnv), which fails the run, or ends it in SKIP where no read crossed the
// bound, a control that did not bite.
func TestThePredicateAndTheLensReadsGetNoSlower(t *testing.T) {
	if os.Getenv(predicateCostScaleTestEnv) != "1" {
		t.Skipf("set %s=1 to run c-read-cost: it builds the base commit, writes about 70,000 blocks into each of two databases and takes about 12,000 timed readings",
			predicateCostScaleTestEnv)
	}
	sizes := predicateCostSizesOf(t)
	control := predicateCostControlOf(t)
	predicateCostBaseHoldsTheStore(t)
	t.Log(costGVisorNote)
	t.Log("how each build is driven: both are server processes of their own build, each serving a " +
		"database of its own which that build migrated at boot, and each is driven over its own HTTP " +
		"API by this test, which encodes every request before the clock starts and reads every answer " +
		"to its end before it stops. This head is read after its backfill, so every reading of it is a " +
		"reading of the store's own arm.")
	if sizes.scale != 1 {
		t.Logf("%s=%g: this run writes and reads that share of the check's sizes, so it is a smoke of this test and "+
			"no reading of c-read-cost; every shape below states the size it was written at, and the run ends in SKIP "+
			"once every reading is printed", predicateCostScaleEnv, sizes.scale)
	}
	if control != "" {
		t.Logf("%s=%s: this run is the check's negative control, which drops %v from this head's database once its corpus "+
			"is written and analysed, and is no reading of c-read-cost", predicateCostControlEnv, control, predicateCostInboundIndexes)
	}
	t.Logf("the shapes: %q, %q and %q, which both builds write; and %q, which this head alone writes. "+
		"Each read takes %d reading(s) over each shape on each build that serves it, after %d warm-up reading(s) not counted",
		sizes.heavyName(), sizes.inboundName(), sizes.historyName(), sizes.lensName(), sizes.readings, costWarmUp)

	listener := costEnvoy(t)
	listener.Accept(true)
	head, base := startCostArmsWith(t, listener.URL, predicateCostJITOff)
	builds := []*costArm{head, base}
	for _, arm := range builds {
		var jit string
		var held []string
		if err := arm.pool.QueryRow(context.Background(), predicateCostSessionJIT).Scan(&jit, &held); err != nil {
			t.Fatalf("%s: read jit and its database's settings: %v", arm.name, err)
		}
		if jit != "off" || !slices.Contains(held, "jit=off") {
			t.Fatalf("%s: jit reads %q on this test's own session and the build's database holds %q, want off and a setting jit=off",
				arm.name, jit, held)
		}
	}
	t.Log("JIT is off on both builds, as production runs: each build's database holds jit = off, set before its server " +
		"started, so every session either server opens starts with JIT off, and the test's own session on each reads it. " +
		"Production's Cloud SQL does not support PostgreSQL's LLVM JIT, so a reading under jit = on would time compilation " +
		"production never pays")
	shapes := map[*costArm][]*predicateCostShape{}
	for _, arm := range builds {
		shapes[arm] = seedPredicateCost(t, arm, sizes)
	}
	shapes[head] = append(shapes[head], seedPredicateCostLenses(t, head, sizes))
	costRunBackfill(t, head)
	for _, arm := range builds {
		costBlockIndexDrained(t, arm, predicateCostIndexWait)
		arm.vacuumAnalyze(t)
		t.Logf("%s: the whole corpus holds %d document block(s), %d block reference(s) and %d comment(s)%s",
			arm.name,
			arm.count(t, `select count(*) from document_blocks`),
			arm.count(t, `select count(*) from block_refs`),
			arm.count(t, `select count(*) from comments`),
			costStoreCounts(t, arm))
		settlePredicateCost(t, arm, shapes[arm])
	}
	requirePredicateCostAuthorNodes(t, head)
	if control == predicateCostDropInbound {
		inbound := slices.IndexFunc(shapes[head], func(shape *predicateCostShape) bool { return shape.name == sizes.inboundName() })
		if inbound < 0 {
			t.Fatalf("%s holds no shape %q for the control to read", head.name, sizes.inboundName())
		}
		dropPredicateCostInboundIndexes(t, head, shapes[head][inbound])
	}

	for _, arm := range builds {
		defer costHoldBlockIndex(t, arm)()
	}

	reads := predicateCostReads()
	readings := []costReading{}
	held := map[string]costReading{}
	cell := func(read string, shape int, arm *costArm) string {
		return read + "\x00" + strconv.Itoa(shape) + "\x00" + arm.name
	}
	for _, read := range reads {
		for index, shape := range shapes[head] {
			measured := builds
			if read.headOnly || shape.headOnly {
				measured = []*costArm{head}
			}
			cut := map[*costArm]int{}
			taken := costInterleaved(t, read.name, shape.name, sizes.readings, measured, func(subject *costArm, run int) time.Duration {
				subject.ready(t)
				path := read.path(shapes[subject][index])
				if read.cutAt == "" {
					reading, _ := subject.timed(t, http.MethodGet, path, "", http.StatusOK)
					return reading
				}
				reading, answer := subject.timedAnswer(t, http.MethodGet, path, "")
				if answer.status == http.StatusServiceUnavailable && answer.code() == read.cutAt {
					if run >= 0 {
						cut[subject]++
					}
					return predicateCostClosureBound
				}
				if answer.status != http.StatusOK {
					t.Fatalf("%s: GET %s: status %d, want 200 or 503 %s: %s", subject.name, path, answer.status, read.cutAt, answer.body)
				}
				return reading
			})
			for _, subject := range measured {
				if read.cutAt != "" {
					t.Logf("%s over %q: %s cut %d of its %d readings at its %s bound (%s), each counted as %s; its p50 with them %.1f ms",
						read.name, shape.name, subject.name, cut[subject], sizes.readings, predicateCostClosureBound, read.cutAt,
						predicateCostClosureBound, costMilliseconds(taken[subject].p50()))
				}
				readings = append(readings, taken[subject])
				held[cell(read.name, index, subject)] = taken[subject]
			}
		}
	}
	costTableOf(t, readings)

	t.Logf("the bound: a read whose p50 at %s is more than %.2f times its p50 at %s fails; the p95 and the p99 are printed and bind nothing",
		head.name, predicateCostRatio, base.name)
	overBound, crossed := t.Errorf, false
	if sizes.scale != 1 {
		overBound = t.Logf
	}
	for _, read := range reads {
		for index, shape := range shapes[head] {
			here := held[cell(read.name, index, head)]
			if read.headOnly || shape.headOnly {
				why := "the base build holds no such shape, a lens being this child's kind"
				if read.headOnly {
					why = "the base build serves no such read, which this child adds"
				}
				t.Logf("%s over %q: p50 %.1f ms, p95 %.1f ms, p99 %.1f ms at %s. It has no reading at the base build, because %s, so it is printed and binds nothing.",
					read.name, shape.name, costMilliseconds(here.p50()), costMilliseconds(here.percentile(0.95)),
					costMilliseconds(here.p99()), head.name, why)
				continue
			}
			before := held[cell(read.name, index, base)]
			ratio := float64(here.p50()) / float64(before.p50())
			t.Logf("%s over %q: p50 %.1f ms at %s against %.1f ms at %s, %.2f times it, against the %.2f bound "+
				"(p95 %.1f against %.1f ms and p99 %.1f against %.1f ms, which bind nothing)",
				read.name, shape.name, costMilliseconds(here.p50()), head.name, costMilliseconds(before.p50()), base.name,
				ratio, predicateCostRatio, costMilliseconds(here.percentile(0.95)), costMilliseconds(before.percentile(0.95)),
				costMilliseconds(here.p99()), costMilliseconds(before.p99()))
			if float64(here.p50()) > predicateCostRatio*float64(before.p50()) {
				crossed = true
				overBound("%s over %q: p50 %.1f ms at %s is %.2f times the %.1f ms at %s, more than the %.2f bound. "+
					"Every reading at %s, in milliseconds, in the order taken: %s. Every reading at %s: %s",
					read.name, shape.name, costMilliseconds(here.p50()), head.name, ratio,
					costMilliseconds(before.p50()), base.name, predicateCostRatio,
					head.name, here.printed(), base.name, before.printed())
			}
		}
	}
	if control != "" && !crossed {
		t.Skipf("%s=%s: every read held the %.2f bound with %v dropped from %s's database, so the control did not bite; "+
			"a run with it set is no reading of c-read-cost", predicateCostControlEnv, control, predicateCostRatio,
			predicateCostInboundIndexes, head.name)
	}
	if sizes.scale != 1 {
		t.Skipf("%s=%g: this run wrote and read that share of the check's sizes, a smoke of this test whose readings are printed above "+
			"and no reading of c-read-cost", predicateCostScaleEnv, sizes.scale)
	}
}

const predicateCostStoreMigration = "packages/envoy/internal/dispatch/store/migrations/20261109013400_graph_store.up.sql"

func holdsTheStore(commit string) bool {
	return exec.Command("git", "cat-file", "-e", commit+":"+predicateCostStoreMigration).Run() == nil
}

func predicateCostBaseHoldsTheStore(t *testing.T) {
	t.Helper()
	commit := testbaseline.Commit(t)
	named := fmt.Sprintf("the commit %s=%s names", testbaseline.Variable, strings.TrimSpace(os.Getenv(testbaseline.Variable)))
	if !holdsTheStore(commit) {
		t.Fatalf("the base %s (%s) holds no migration %s (graph_store), so it is a build with no store and c-read-cost would measure nothing this child changed: set %s to the release this branch lands after, the merge base with the branch of cybermonklabs/legion#4173",
			commit, named, predicateCostStoreMigration, testbaseline.Variable)
	}
	t.Logf("the base %s (%s) holds the migration that made the store, %s", commit, named, predicateCostStoreMigration)
}
