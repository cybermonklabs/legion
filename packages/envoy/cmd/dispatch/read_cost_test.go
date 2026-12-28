//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const costBudget = 100 * time.Millisecond

const (
	readCostProject          = "RCOST"
	readCostHeavyBlocks      = 8_001
	readCostInbound          = 5_000
	readCostChainBlocks      = 200
	readCostHistoryRows      = 50_000
	readCostHistoryDocuments = 7
	readCostHistoryBlocks    = 7_143
	readCostPersonComments   = 200
	readCostOther            = "mallory"
	readCostPhrase           = "zarf"
	readCostBefore           = "before the backfill"
	readCostAfter            = "after the backfill"
)

type readCostShape struct {
	name        string
	issue       string
	document    string
	documentRef string
	into        string
	outOf       string
	chain       string
	chainSteps  int
	phrase      string
	intoNode    string
	stated      func(t *testing.T, arm *costArm, shape *readCostShape) []readCostCount
	leastTuples int64
	counts      []readCostCount
}

type readCostCount struct {
	what  string
	count int64
	least int64
}

func seedReadCost(t *testing.T, arm *costArm) []*readCostShape {
	t.Helper()
	started := time.Now()
	arm.server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+readCostProject+`","name":"The read-cost corpora"}`, http.StatusCreated)
	shapes := []*readCostShape{
		seedReadCostHeavy(t, arm),
		seedReadCostInbound(t, arm),
		seedReadCostChain(t, arm),
		seedReadCostHistory(t, arm),
	}
	arm.analyze(t)
	t.Logf("%s: the four corpora were written in %s", arm.name, time.Since(started).Round(time.Second))
	return shapes
}

func seedReadCostHeavy(t *testing.T, arm *costArm) *readCostShape {
	t.Helper()
	phrase := readCostShapePhrase("heavy")
	issue := createCostIssue(t, arm, readCostProject, "The document of 8,001 blocks")
	targets := costPointerTargets(t, arm, issue, "heavy-targets.md", costPointerCount(readCostHeavyBlocks))
	document := costUploadDocument(t, arm, issue, "heavy.md",
		costDocumentText(readCostHeavyBlocks, writeCostNesting, costPointerCount(readCostHeavyBlocks), targets, 0, -1)+
			"\n"+phrase+" is in this document and in no other of the corpus.\n")
	return &readCostShape{
		name:        "a document of 8,001 blocks nested eight deep",
		phrase:      phrase,
		issue:       issue,
		document:    document,
		documentRef: costDocumentAddress(t, arm, document),
		into:        targets[0],
		stated: func(t *testing.T, arm *costArm, shape *readCostShape) []readCostCount {
			return []readCostCount{
				{"block(s) of the document of 8,001 blocks", arm.count(t,
					`select count(*) from document_blocks where artifact_id = $1`, shape.document), readCostHeavyBlocks},
				{"level(s) that document nests", int64(costNestingDepth(t, arm, shape.document)), writeCostNesting},
			}
		},
	}
}

func seedReadCostInbound(t *testing.T, arm *costArm) *readCostShape {
	t.Helper()
	phrase := readCostShapePhrase("inbound")
	issue := createCostIssue(t, arm, readCostProject, "The node of 5,000 inbound tuples")
	target := costPointerTargets(t, arm, issue, "inbound-target.md", 1)[0]
	var text strings.Builder
	text.WriteString("# The document that points at one block\n\n")
	text.WriteString(phrase + " is in this document and in no other of the corpus.\n\n")
	for index := range readCostInbound {
		fmt.Fprintf(&text, "- item %d points at %s\n", index, target)
	}
	document := costUploadDocument(t, arm, issue, "inbound.md", text.String())
	return &readCostShape{
		name:        "a node with 5,000 inbound tuples",
		phrase:      phrase,
		issue:       issue,
		document:    document,
		documentRef: costDocumentAddress(t, arm, document),
		into:        target,
		leastTuples: readCostInbound,
		stated: func(t *testing.T, arm *costArm, shape *readCostShape) []readCostCount {
			return []readCostCount{{"reference(s) into the node the inbound read reads", arm.count(t,
				`select count(*) from block_refs where to_kind = 'block' and to_id = $1`, shape.intoNode), readCostInbound}}
		},
	}
}

func seedReadCostChain(t *testing.T, arm *costArm) *readCostShape {
	t.Helper()
	phrase := readCostShapePhrase("chain")
	issue := createCostIssue(t, arm, readCostProject, "The chain of 200 blocks")
	head := "# The chain this run walks\n\n" + phrase + " is in this document and in no other of the corpus.\n\n"
	body := "Link 0 of the chain is its leaf.\n\n"
	var document, address string
	var links []string
	for step := range readCostChainBlocks {
		if step > 0 {
			body = fmt.Sprintf("Link %d of the chain points at %s#b-%s.\n\n", step, address, links[0]) + body
		}
		document = costUploadDocument(t, arm, issue, "chain.md", head+body)
		if address == "" {
			address = costDocumentAddress(t, arm, document)
		}
		links = readCostChainLinks(t, arm, document)
		if len(links) != step+1 {
			t.Fatalf("%s: the chain holds %d block(s) after %d version(s), want %d: a block whose text a version changed is a new node, and this chain would not be the stated shape",
				arm.name, len(links), step+1, step+1)
		}
	}
	return &readCostShape{
		name:        "a chain of 200 blocks from a document down to a leaf",
		phrase:      phrase,
		issue:       issue,
		document:    document,
		documentRef: address,
		into:        address + "#b-" + links[len(links)-1],
		chain:       address + "#b-" + links[0],
		chainSteps:  readCostChainBlocks,
	}
}

func readCostChainLinks(t *testing.T, arm *costArm, document string) []string {
	t.Helper()
	links := []string{}
	for index, block := range costBlocksOf(t, arm, document) {
		if block.Type != "paragraph" || index == 1 {
			continue
		}
		links = append(links, block.ID)
	}
	return links
}

func seedReadCostHistory(t *testing.T, arm *costArm) *readCostShape {
	t.Helper()
	phrase := readCostShapePhrase("person")
	issue := createCostIssue(t, arm, readCostProject, "The person read against 50,000 rows of other history")
	targets := costPointerTargets(t, arm, issue, "history-targets.md", costPointerCount(readCostHistoryBlocks))
	history := make([]string, 0, readCostHistoryDocuments)
	for index := range readCostHistoryDocuments {
		history = append(history, costUploadDocumentAs(t, arm, readCostOther, issue, fmt.Sprintf("history%d.md", index),
			costDocumentText(readCostHistoryBlocks, writeCostNesting, costPointerCount(readCostHistoryBlocks), targets, index, -1)))
	}
	document := costUploadDocument(t, arm, issue, "person.md",
		"# The document of the person's own shape\n\n"+
			phrase+" is in this document and in no other of the corpus.\n\n"+
			"A paragraph the person's own page hangs beside.\n")
	for index := range readCostPersonComments {
		body, err := json.Marshal(map[string]any{
			"body": fmt.Sprintf("Comment %d of the person whose page this shape reads.", index),
		})
		if err != nil {
			t.Fatalf("encode the person's comment: %v", err)
		}
		arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(body), http.StatusCreated)
	}
	return &readCostShape{
		name:        "a person with 50,000 rows of unrelated history",
		phrase:      phrase,
		issue:       issue,
		document:    document,
		documentRef: costDocumentAddress(t, arm, document),
		into:        targets[0],
		stated: func(t *testing.T, arm *costArm, _ *readCostShape) []readCostCount {
			return []readCostCount{{"block row(s) of the other person's history", arm.count(t,
				`select count(*) from document_blocks where artifact_id = any($1::uuid[])`, history), readCostHistoryRows}}
		},
	}
}

func costUploadDocumentAs(t *testing.T, arm *costArm, login, issue, name, content string) string {
	t.Helper()
	body := arm.server.documentUpload(t, issue, name, content, login)
	answer := arm.server.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, asUser(login))
	if answer.status != http.StatusCreated {
		t.Fatalf("%s: upload %s as %s: status %d: %s", arm.name, name, login, answer.status, answer.body)
	}
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("%s: upload %s as %s: %v: %s", arm.name, name, login, err, answer.body)
	}
	return created.Artifact.ID
}

func settleReadCost(t *testing.T, arm *costArm, shapes []*readCostShape) {
	t.Helper()
	for _, shape := range shapes {
		into := readCostEdges(t, arm, "to", shape.into)
		if into.Node.Kind != refs.BlockNodeKind || into.Node.ID == "" {
			t.Fatalf("%s: the reference read of %s names the node %+v, want a block's", arm.name, shape.into, into.Node)
		}
		shape.intoNode = into.Node.ID
		shape.outOf = readCostPointerAt(t, arm, shape.into, into)
		if shape.chain == "" {
			shape.chain = shape.outOf
		}
		_, steps := readCostWalkOnce(t, arm, shape)
		if shape.chainSteps == 0 {
			shape.chainSteps = steps
		} else if steps != shape.chainSteps {
			t.Fatalf("%s: the walk down %q takes %d read(s), and the shape states a chain of %d",
				arm.name, shape.name, steps, shape.chainSteps)
		}
		shape.counts = readCostCounts(t, arm, shape)
	}
}

func readCostCounts(t *testing.T, arm *costArm, shape *readCostShape) []readCostCount {
	t.Helper()
	counts := []readCostCount{
		{what: "block(s) of the shape's own documents", count: arm.count(t,
			`select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id where a.issue_key = $1`, shape.issue)},
		{what: "block reference(s) out of them", count: arm.count(t,
			`select count(*) from block_refs r join artifacts a on a.id = r.artifact_id where a.issue_key = $1`, shape.issue)},
		{what: "comment(s)", count: arm.count(t, `select count(*) from comments where issue_key = $1`, shape.issue)},
	}
	if shape.stated != nil {
		counts = append(counts, shape.stated(t, arm, shape)...)
	}
	printed := make([]string, len(counts))
	for index, count := range counts {
		printed[index] = fmt.Sprintf("%d %s", count.count, count.what)
	}
	t.Logf("%s: the shape %q holds %s, and its chain read takes %d read(s)",
		arm.name, shape.name, strings.Join(printed, ", "), shape.chainSteps)
	return counts
}

func requireReadCostShapes(t *testing.T, state string, head, base *costArm, shapes map[*costArm][]*readCostShape) {
	t.Helper()
	var failed []string
	for index, shape := range shapes[head] {
		other := shapes[base][index]
		for _, held := range []struct {
			arm   *costArm
			shape *readCostShape
		}{{head, shape}, {base, other}} {
			for _, count := range held.shape.counts {
				if count.count < count.least {
					failed = append(failed, fmt.Sprintf("%s: %q holds %d %s, and the check states at least %d",
						held.arm.name, shape.name, count.count, count.what, count.least))
				}
			}
		}
		if len(shape.counts) != len(other.counts) {
			failed = append(failed, fmt.Sprintf("%q: %s reads %d count(s) and %s reads %d",
				shape.name, head.name, len(shape.counts), base.name, len(other.counts)))
			continue
		}
		for at, count := range shape.counts {
			if count.count != other.counts[at].count {
				failed = append(failed, fmt.Sprintf("%q holds %d %s on %s and %d on %s",
					shape.name, count.count, count.what, head.name, other.counts[at].count, base.name))
			}
		}
	}
	if len(failed) > 0 {
		t.Fatalf("%s, %s: the corpora are not the shapes c-read-cost states, so no reading of them is the measurement it asks for:\n%s",
			head.name, state, strings.Join(failed, "\n"))
	}
	t.Logf("%s, %s: each shape holds at least what c-read-cost states, and every count is the same on both arms", head.name, state)
}

func requireReadCostTuples(t *testing.T, head *costArm, shapes []*readCostShape) {
	t.Helper()
	for _, shape := range shapes {
		tuples := head.count(t,
			`select count(*) from graph_tuples where to_kind = 'block' and to_id = $1 and asserted`, shape.intoNode)
		t.Logf("%s, %s: %d asserted tuple(s) into %s, the node the tuples-into read of %q reads",
			head.name, readCostAfter, tuples, shape.intoNode, shape.name)
		if tuples < shape.leastTuples {
			t.Fatalf("%s, %s: %q holds %d asserted tuple(s) into %s, and the check states at least %d",
				head.name, readCostAfter, shape.name, tuples, shape.intoNode, shape.leastTuples)
		}
	}
}

func readCostPointerAt(t *testing.T, arm *costArm, ref string, edges model.GraphReferences) string {
	t.Helper()
	for _, edge := range edges.Edges {
		if edge.Node.Kind == refs.BlockNodeKind && edge.Node.Ref != "" {
			return edge.Node.Ref
		}
	}
	t.Fatalf("%s: nothing points at %s, so no read of this shape has a node to start from: %+v", arm.name, ref, edges)
	return ""
}

func readCostEdges(t *testing.T, arm *costArm, direction, ref string) model.GraphReferences {
	t.Helper()
	read := arm.server.call(t, http.MethodGet,
		"/api/v1/references?"+direction+"="+url.QueryEscape(ref), "", http.StatusOK)
	var answer model.GraphReferences
	if err := json.Unmarshal(read, &answer); err != nil {
		t.Fatalf("%s: read the %s edges of %s: %v: %s", arm.name, direction, ref, err, read)
	}
	return answer
}

type readCostRead struct {
	name     string
	headOnly bool
	take     func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration
}

func readCostReads() []readCostRead {
	return []readCostRead{
		{name: "the list of a kind", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet, "/api/v1/block-links?from="+
				url.QueryEscape(shape.documentRef)+"&to="+
				url.QueryEscape(shape.documentRef), "", http.StatusOK)
			return taken
		}},
		{name: "search", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet,
				"/api/v1/search?project="+readCostProject+"&q="+url.QueryEscape(shape.phrase), "", http.StatusOK)
			return taken
		}},
		{name: "the tuples out of a node", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet,
				"/api/v1/references?from="+url.QueryEscape(shape.outOf), "", http.StatusOK)
			return taken
		}},
		{name: "the tuples into a node", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet,
				"/api/v1/references?to="+url.QueryEscape(shape.into), "", http.StatusOK)
			return taken
		}},
		{name: "the backlink counts", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet, "/api/v1/issues/"+shape.issue, "", http.StatusOK)
			return taken
		}},
		{name: "the tree expansion from a document", take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet, "/api/v1/artifacts/"+shape.document+"/blocks", "", http.StatusOK)
			return taken
		}},
		{name: "the chain read", take: readCostWalk},
		{name: "the person page", headOnly: true, take: func(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
			taken, _ := arm.timed(t, http.MethodGet, "/api/v1/people/"+costLogin+"/nodes", "", http.StatusOK)
			return taken
		}},
	}
}

func readCostWalk(t *testing.T, arm *costArm, shape *readCostShape) time.Duration {
	t.Helper()
	taken, steps := readCostWalkOnce(t, arm, shape)
	if steps != shape.chainSteps {
		t.Fatalf("%s: the walk down %q took %d read(s), want the %d its chain holds: a chain that is not the stated shape is not the measurement this check asks for",
			arm.name, shape.name, steps, shape.chainSteps)
	}
	return taken
}

func readCostWalkOnce(t *testing.T, arm *costArm, shape *readCostShape) (time.Duration, int) {
	t.Helper()
	total, steps, at := time.Duration(0), 0, shape.chain
	seen := map[string]bool{}
	for at != "" && !seen[at] {
		seen[at] = true
		taken, answer := arm.timed(t, http.MethodGet,
			"/api/v1/references?from="+url.QueryEscape(at), "", http.StatusOK)
		total += taken
		steps++
		var read model.GraphReferences
		if err := json.Unmarshal(answer.body, &read); err != nil {
			t.Fatalf("%s: walk the chain at %s: %v: %s", arm.name, at, err, answer.body)
		}
		at = ""
		for _, edge := range read.Edges {
			if edge.Node.Kind == "block" && edge.Node.Ref != "" && !seen[edge.Node.Ref] {
				at = edge.Node.Ref
				break
			}
		}
	}
	return total, steps
}

var readCostProjectionTables = []string{"comments", "document_blocks", "block_refs"}

func readCostBeforeTheBackfill(t *testing.T, head *costArm) {
	t.Helper()
	readCostTakeTheStoreOff(t, head)
	requireReadCostNodes(t, head, readCostBefore, false)
	head.analyze(t)
	var kinds []string
	if err := head.pool.QueryRow(context.Background(),
		`select coalesce(array_agg(distinct kind order by kind), '{}') from graph_nodes`).Scan(&kinds); err != nil {
		t.Fatalf("%s: read the node kinds the store holds: %v", head.name, err)
	}
	t.Logf("%s, %s: the store holds nodes of the kinds %v alone%s", head.name, readCostBefore, kinds, costStoreCounts(t, head))
}

func readCostTakeTheStoreOff(t *testing.T, arm *costArm) {
	t.Helper()
	ctx := context.Background()
	tx, err := arm.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin taking the store off the corpus: %v", arm.name, err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`update comments set node_kind = null, node_address = null`,
		`update document_blocks set node_kind = null, node_address = null, parent_block_id = null`,
		`update block_refs set node_kind = null, node_address = null`,
		`update document_block_versions set store_version = null, store_owed_at = null`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: take the store's columns off the corpus (%s): %v", arm.name, statement, err)
		}
	}
	kinds := []string{refs.BlockNodeKind, graphstore.KindComment, graphstore.KindPerson,
		graphstore.KindSession, graphstore.KindRole, graphstore.KindPage}
	for _, statement := range []string{
		`delete from graph_tuples where from_kind = any($1) or to_kind = any($1)`,
		`delete from graph_nodes where kind = any($1)`,
	} {
		if _, err := tx.Exec(ctx, statement, kinds); err != nil {
			t.Fatalf("%s: take the store's rows of the corpus away (%s): %v", arm.name, statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit taking the store off the corpus: %v", arm.name, err)
	}
}

func requireReadCostNodes(t *testing.T, arm *costArm, state string, named bool) {
	t.Helper()
	held := make([]string, 0, len(readCostProjectionTables))
	for _, table := range readCostProjectionTables {
		rows := arm.count(t, `select count(*) from `+table)
		naming := arm.count(t, `select count(*) from `+table+` where node_kind is not null`)
		switch {
		case rows == 0:
			t.Fatalf("%s, %s: %s holds no row, so a rule over the node_kind of every row of the corpus holds of nothing",
				arm.name, state, table)
		case !named && naming != 0:
			t.Fatalf("%s, %s: %d of the %d %s row(s) name their node (node_kind is not null), want none: graph_edges answers such a row from the store's own arm, so a reading of it is no reading of the old arms' per-row test",
				arm.name, state, naming, rows, table)
		case named && naming != rows:
			t.Fatalf("%s, %s: %d of the %d %s row(s) name no node (node_kind is null), want none: graph_edges answers such a row from an old arm, so a reading of it is no reading of the store's own arm",
				arm.name, state, rows-naming, rows, table)
		}
		held = append(held, fmt.Sprintf("%d of the %d %s row(s) name their node", naming, rows, table))
	}
	t.Logf("%s, %s: %s", arm.name, state, strings.Join(held, ", "))
}

func readCostMeasure(t *testing.T, state string, head, base *costArm, shapes map[*costArm][]*readCostShape) {
	t.Helper()
	for _, arm := range []*costArm{head, base} {
		defer costHoldBlockIndex(t, arm)()
	}
	headName := head.name + ", " + state
	readings := []costReading{}
	held := map[string]map[string]costReading{}
	for _, read := range readCostReads() {
		held[read.name] = map[string]costReading{}
		for shapeIndex, shape := range shapes[head] {
			measured := []*costArm{head, base}
			if read.headOnly {
				measured = []*costArm{head}
			}
			taken := costInterleaved(t, read.name, shape.name, costReadReadings, measured, func(subject *costArm, _ int) time.Duration {
				subject.ready(t)
				return read.take(t, subject, shapes[subject][shapeIndex])
			})
			for _, subject := range measured {
				reading := taken[subject]
				if subject == head {
					reading.arm = headName
				}
				readings = append(readings, reading)
				held[read.name][shape.name+" @ "+subject.name] = reading
			}
		}
	}
	t.Logf("the readings with %s:", headName)
	costTableOf(t, readings)

	for _, read := range readCostReads() {
		for _, shape := range shapes[head] {
			here := held[read.name][shape.name+" @ "+head.name]
			if read.headOnly {
				t.Logf("%s over %q, %s: p99 %.1f ms. "+
					"%s serves no such read - GET /api/v1/people/{login}/nodes "+
					"is this child's own route - so this reading is held to no rise: there is no reading "+
					"at the older arm to rise from.",
					read.name, shape.name, headName, costMilliseconds(here.p99()), base.name)
				continue
			}
			before := held[read.name][shape.name+" @ "+base.name]
			rise := here.p99() - before.p99()
			t.Logf("%s over %q, %s: p99 %.1f ms against %.1f ms at %s, a rise of %.1f ms against the %s budget",
				read.name, shape.name, headName, costMilliseconds(here.p99()),
				costMilliseconds(before.p99()), base.name, costMilliseconds(rise), costBudget)
			if rise > costBudget {
				t.Errorf("%s over %q, %s: p99 %.1f ms against %.1f ms at %s, a rise of %.1f ms, over the %s budget (this child's readings %s; %s's %s)",
					read.name, shape.name, headName, costMilliseconds(here.p99()),
					costMilliseconds(before.p99()), base.name, costMilliseconds(rise), costBudget,
					here.printed(), base.name, before.printed())
			}
		}
	}
}

func readCostShapePhrase(shape string) string { return readCostPhrase + shape }

func legionPlanted443() {
	x := 443
	x = x // planted 443
	_ = x
}
