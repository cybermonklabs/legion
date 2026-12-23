//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	staleLensSigningKey = "stale-lens-signing-key"
	staleLensProject    = "STALE"
	staleLensSecond     = "bob"
	staleLensKind       = "trade-off"
	staleLensBaseCommit = "e8ab76189899d08e6d13a4fd101911f7ae814638"
	staleLensMainCommit = "62110c253b58ea2c852b60b85a7cd371f4951eac"
)

// A lens is stale once another row stands at its document's address, whatever build removed the
// document and whatever build made the row that stands there now (spec requirement r-proposed,
// c-settle).
//
// Two earlier builds and this one serve one database, as a roll and a rollback serve them: main's,
// the commit MAIN_BASELINE_SHA names, whose removal and create of a document write no node, and
// cybermonklabs/legion#4173's, the commit BASELINE_SHA names, whose removal states the document's
// node gone and nothing more and whose create writes the document's node. The
// test refuses a BASELINE_SHA whose migrations lack 20261109013400 (graph_store) and a
// MAIN_BASELINE_SHA whose migrations hold it. Each earlier build is built by baseBuildOf and run
// through startDispatchProcessWith with dispatchOptions.Binary, as
// TestTheStoreCensusReadsZeroDifferences runs its older build. The earlier builds boot on the
// empty database first, in the order of their releases, and this build after them, so every build
// serves on the schema this build migrates.
//
// In each case the person makes a document A of the spec's issue by typing a title through this
// build's route, invokes a trade-off analysis LO on A with one finding FO, and the second person
// invokes a lens LP on FO, reserved for himself (staleLensRoll.lensedDocument); LO records A's row.
// The test then holds the block-index lease, as costHoldBlockIndex holds it, so no tick of any
// build runs from before the earlier build's removal until the reads that must come before this
// build's tick, and an earlier build removes A and makes a document B of the same title, which
// takes A's address. With the lease held, this build answers LO, FO and LP as gone nodes
// (requireAnsweredAsGone). Before it waits for this build's tick, the test stops every earlier
// build's process, a SIGTERM and a wait for it to exit (stopProcess), because a period an earlier
// build's process serves is a period this build's tick waits out; then it frees the lease, and
// once this build's tick has run on B's artifact.created event (awaitThisBuildsTick), LO, FO and LP
// each read gone in the store. It starts the earlier builds again, on the same database, for the
// next case.
//
//   - First, main's server removes A and makes B, so A's live node stands behind B's row. With the
//     lease still held the person invokes LB on B's address through this build, which answers 201,
//     and LB records B's row, the row the artifacts table holds at the address, and not A's. After
//     this build's tick LB reads live with its on naming B's address, and still so after this
//     build's backfill, envoy-dispatch backfill-graph-store, and after B is retired through
//     docs.RetireDocument, at B's last version, @v1.
//   - Second, main's server removes A, and cybermonklabs/legion#4173's server makes B, which
//     writes the document's node for B.
//   - Third, cybermonklabs/legion#4173's server removes A, which states A's node gone, and main's
//     server makes B, which writes no node, so B's row stands behind A's gone node. With the lease
//     held the person's lens write on B's address answers 409 NODE_GONE; once this build's tick
//     has run its object pass on B's artifact.created event, B's node reads live and the same
//     write answers 201.
func TestALensIsStaleOnceAnotherRowStandsAtItsDocumentsAddress(t *testing.T) {
	ctx := context.Background()
	roll := newStaleLensRoll(t)

	first := roll.lensedDocument(t, "the first case", "Made again by main.md")
	free := roll.holdTheLease(t)
	removeTypedDocument(t, roll.main.process, roll.main.name, first.a)
	roll.makeB(t, first, roll.main)
	roll.requireDocumentNode(t, first, graphstore.StateLive, "main's removal and create write no node, so A's live node stands behind B's row")
	roll.requireStatedByBsCreate(t, first, false, "main's create writes no node")
	written := roll.sendLens(t, dispatchTestLogin, map[string]any{"on": first.address, "kind": staleLensKind})
	if written.status != http.StatusCreated {
		t.Fatalf("the person's lens write LB on %s answers %s, want 201", first.address, written)
	}
	lb := staleLensOf(decodeStaleLens(t, "LB", written))
	if got := roll.recordedRow(t, lb.id); got != first.b.id {
		t.Errorf("the lens %s on %s records the row %s, want %s, the row at the address when it was written",
			lb.address, first.address, staleLensRowWords(got), first.b.id)
	}
	roll.requireAnsweredAsGone(t, first, &lb)
	roll.stopEarlierBuilds(t)
	free()
	event := roll.awaitThisBuildsTick(t, first)
	roll.requireGoneAfterTheTick(t, first, event)
	roll.requireLensLive(t, first, lb, "this build's tick", first.address)

	code, out := runDispatchCommand(t, roll.head, roll.databaseURL, "backfill-graph-store")
	t.Logf("backfill-graph-store:\n%s", out)
	if code != 0 {
		t.Fatalf("backfill-graph-store exited %d", code)
	}
	roll.requireLensLive(t, first, lb, "the backfill", first.address)

	if err := pgx.BeginFunc(ctx, roll.pool, func(tx pgx.Tx) error {
		_, err := docs.RetireDocument(ctx, tx, first.b.id, model.Actor{Kind: "user", ID: dispatchTestLogin}, "The test retires B.")
		return err
	}); err != nil {
		t.Fatalf("retire B, %s at %s: %v", first.b.id, first.address, err)
	}
	var last int
	if err := roll.pool.QueryRow(ctx, `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid`, first.b.id).Scan(&last); err != nil || last == 0 {
		t.Fatalf("read B's last version: %d (%v)", last, err)
	}
	t.Logf("B's last version is %d", last)
	roll.requireLensLive(t, first, lb, "the retirement", first.address+"@v"+strconv.Itoa(last))

	roll.startEarlierBuilds(t)
	second := roll.lensedDocument(t, "the second case", "Made again by the store's first build.md")
	free = roll.holdTheLease(t)
	removeTypedDocument(t, roll.main.process, roll.main.name, second.a)
	roll.makeB(t, second, roll.base)
	roll.requireDocumentNode(t, second, graphstore.StateLive, "A's node stands live behind B's row")
	roll.requireStatedByBsCreate(t, second, true, "cybermonklabs/legion#4173's create writes the document's node for B, stating it gone and then live")
	roll.requireAnsweredAsGone(t, second, nil)
	roll.stopEarlierBuilds(t)
	free()
	event = roll.awaitThisBuildsTick(t, second)
	roll.requireGoneAfterTheTick(t, second, event)

	roll.startEarlierBuilds(t)
	third := roll.lensedDocument(t, "the third case", "Made again over a gone node.md")
	free = roll.holdTheLease(t)
	removeTypedDocument(t, roll.base.process, roll.base.name, third.a)
	roll.requireDocumentNode(t, third, graphstore.StateGone, "cybermonklabs/legion#4173's removal states A's node gone")
	roll.makeB(t, third, roll.main)
	roll.requireDocumentNode(t, third, graphstore.StateGone, "main's create writes no node, so B's row stands behind A's gone node")
	if before := roll.sendLens(t, dispatchTestLogin, map[string]any{"on": third.address, "kind": staleLensKind}); before.status != http.StatusConflict || before.code() != "NODE_GONE" {
		t.Error(third.lensWriteFailure(before, "before", "409 NODE_GONE"))
		t.Logf("the lens write before the object pass answers %s", before)
	}
	roll.requireAnsweredAsGone(t, third, nil)
	roll.stopEarlierBuilds(t)
	free()
	event = roll.awaitThisBuildsTick(t, third)
	if state := roll.nodeState(t, graphstore.KindArtifact, third.b.ref); state != graphstore.StateLive {
		t.Errorf("the node of %s reads %s after this build's tick ran on %s, want live: the object pass writes it for the row %s",
			third.address, state, event, third.b.id)
	}
	roll.requireGoneAfterTheTick(t, third, event)
	if after := roll.sendLens(t, dispatchTestLogin, map[string]any{"on": third.address, "kind": staleLensKind}); after.status != http.StatusCreated {
		t.Error(third.lensWriteFailure(after, "after", "201"))
		t.Logf("the lens write after the object pass answers %s", after)
	}
}

type earlierBuild struct {
	name, binary string
	process      *dispatchProcess
}

type staleLensRoll struct {
	databaseURL string
	pool        *pgxpool.Pool
	main, base  *earlierBuild
	head        string
	current     *dispatchProcess
	issue       string
}

func newStaleLensRoll(t *testing.T) *staleLensRoll {
	t.Helper()
	mainCommit := testbaseline.MainCommit(t)
	baseCommit := testbaseline.Commit(t)
	requireTheStoreMigration(t, testbaseline.MainVariable, mainCommit, false)
	requireTheStoreMigration(t, testbaseline.Variable, baseCommit, true)
	databaseURL := storetest.Empty(t)
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open the run's own connections: %v", err)
	}
	t.Cleanup(pool.Close)
	roll := &staleLensRoll{
		databaseURL: databaseURL,
		pool:        pool,
		main: &earlierBuild{name: "main's build (" + mainCommit + ")",
			binary: baseBuildOf(t, mainCommit, testbaseline.MainVariable)},
		base: &earlierBuild{name: "cybermonklabs/legion#4173's build (" + baseCommit + ")",
			binary: baseBuildOf(t, baseCommit, testbaseline.Variable)},
		head: cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag),
	}
	roll.startEarlierBuilds(t)
	roll.current = startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: roll.head, SigningKey: staleLensSigningKey})
	roll.current.waitHealthy(t)
	t.Logf("this build, stamped %s, serves beside %s and %s", headBuildStamp, roll.main.name, roll.base.name)
	roll.current.createProject(t, staleLensProject, "Stale lenses")
	roll.issue, _ = createCensusIssue(t, roll.current, staleLensProject, "Documents earlier builds remove and make again",
		"# Spec\n\nThe issue whose documents two earlier builds remove and make again.\n")
	return roll
}

func requireTheStoreMigration(t *testing.T, variable, commit string, holds bool) {
	t.Helper()
	held := holdsTheStore(commit)
	switch {
	case holds && !held:
		t.Fatalf("%s names %s, whose migrations lack 20261109013400 (graph_store, %s), so it is no build of cybermonklabs/legion#4173, whose create writes the document's node and whose removal states it gone: set %s to %s, the merge commit of cybermonklabs/legion#4173 on main, as this file's run command sets it",
			variable, commit, predicateCostStoreMigration, variable, staleLensBaseCommit)
	case !holds && held:
		t.Fatalf("%s names %s, whose migrations hold 20261109013400 (graph_store, %s), so it is no build of main that writes no node: set %s to %s, the commit of main before cybermonklabs/legion#3178 added the graph store, as this file's run command sets it",
			variable, commit, predicateCostStoreMigration, variable, staleLensMainCommit)
	}
	t.Logf("%s names %s, which holds the migration that made the store: %t", variable, commit, held)
}

func (r *staleLensRoll) startEarlierBuilds(t *testing.T) {
	t.Helper()
	for _, build := range []*earlierBuild{r.main, r.base} {
		build.process = startDispatchProcessWith(t, r.databaseURL, dispatchOptions{Binary: build.binary, SigningKey: staleLensSigningKey})
		build.process.waitHealthy(t)
		t.Logf("%s serves", build.name)
	}
}

func (r *staleLensRoll) stopEarlierBuilds(t *testing.T) {
	t.Helper()
	for _, build := range []*earlierBuild{r.main, r.base} {
		stopProcess(t, build.process)
		build.process = nil
		t.Logf("%s stopped", build.name)
	}
}

func (r *staleLensRoll) holdTheLease(t *testing.T) func() {
	t.Helper()
	release := holdBlockIndexLease(t, r.pool, "this build", costLeaseWait, r.current.Output.String)
	var once sync.Once
	free := func() { once.Do(release) }
	t.Cleanup(free)
	return free
}

type staleLensNode struct {
	address, kind, id string
	lens              string
}

type staleLensWritten struct {
	Address  string `json:"address"`
	ID       string `json:"id"`
	Findings []struct {
		Address string `json:"address"`
		ID      string `json:"id"`
	} `json:"findings"`
}

func staleLensOf(written staleLensWritten) staleLensNode {
	return staleLensNode{address: written.Address, kind: graphstore.KindLens, id: written.ID, lens: written.ID}
}

func decodeStaleLens(t *testing.T, what string, answer httpAnswer) staleLensWritten {
	t.Helper()
	var written staleLensWritten
	if err := json.Unmarshal(answer.body, &written); err != nil || written.Address == "" || written.ID == "" {
		t.Fatalf("read %s as its write answered it: %v: %s", what, err, answer.body)
	}
	return written
}

type staleLensCase struct {
	name       string
	title      string
	a, b       typedDocument
	address    string
	lo, fo, lp staleLensNode
}

func (c *staleLensCase) stood() []staleLensNode { return []staleLensNode{c.lo, c.fo, c.lp} }

func (c *staleLensCase) readFailure(node staleLensNode, read, status, login string) string {
	return fmt.Sprintf("the lens %s recorded the row %s, and %s answers %s to %s while the row %s stands at %s, want 404 as for a gone node",
		node.address, c.a.id, read, status, login, c.b.id, c.address)
}

func (c *staleLensCase) lensWriteFailure(answer httpAnswer, when, want string) string {
	return fmt.Sprintf("the lens write on %s answers %s %s the object pass, want %s",
		c.address, strings.TrimSpace(fmt.Sprintf("%d %s", answer.status, answer.code())), when, want)
}

func (r *staleLensRoll) lensedDocument(t *testing.T, name, title string) *staleLensCase {
	t.Helper()
	a := makeTypedDocument(t, r.current, "this build", r.issue, title)
	c := &staleLensCase{name: name, title: title, a: a, address: "dispatch://" + r.issue + "/artifact/" + a.slug}
	invoke := func(what, login string, body map[string]any) staleLensWritten {
		t.Helper()
		answer := r.sendLens(t, login, body)
		if answer.status != http.StatusCreated {
			t.Fatalf("%s: %s", what, answer)
		}
		return decodeStaleLens(t, what, answer)
	}
	lo := invoke("the person's trade-off analysis LO on A", dispatchTestLogin, map[string]any{
		"on": c.address, "kind": staleLensKind, "findings": []string{"FO, the one finding of LO."},
	})
	if len(lo.Findings) != 1 {
		t.Fatalf("LO, %s, answers %d finding(s), want FO alone", lo.Address, len(lo.Findings))
	}
	c.lo = staleLensOf(lo)
	c.fo = staleLensNode{address: lo.Findings[0].Address, kind: refs.StoredKindOf(graphstore.KindLensBlock), id: lo.Findings[0].ID, lens: lo.ID}
	c.lp = staleLensOf(invoke("the second person's lens LP on FO", staleLensSecond, map[string]any{
		"on": c.fo.address, "kind": staleLensKind, "visibility": graphstore.VisibilityAuthor,
	}))
	if got := r.recordedRow(t, c.lo.id); got != a.id {
		t.Errorf("the lens %s on %s records the row %s, want %s, the row at the address when it was written",
			c.lo.address, c.address, staleLensRowWords(got), a.id)
	}
	t.Logf("%s: A is %s at %s, LO %s, FO %s, LP %s", name, a.id, c.address, c.lo.address, c.fo.address, c.lp.address)
	return c
}

func (r *staleLensRoll) makeB(t *testing.T, c *staleLensCase, build *earlierBuild) {
	t.Helper()
	c.b = makeTypedDocument(t, build.process, build.name, r.issue, c.title)
	if c.b.ref != c.a.ref {
		t.Fatalf("%s made B at %s, want A's address %s, so %s proves nothing", build.name, c.b.ref, c.a.ref, c.name)
	}
	t.Logf("%s: %s made B, %s, at %s", c.name, build.name, c.b.id, c.address)
}

func (r *staleLensRoll) sendLens(t *testing.T, login string, body map[string]any) httpAnswer {
	t.Helper()
	return r.current.send(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", encodeJSON(t, body), asUser(login))
}

func (r *staleLensRoll) recordedRow(t *testing.T, lens string) string {
	t.Helper()
	value, held, err := graphstore.CurrentValue(context.Background(), r.pool, graphstore.KindLens, lens, graphstore.AttributeArtifactID)
	if err != nil {
		t.Fatalf("read the artifact_id of the lens %s: %v", lens, err)
	}
	if !held {
		return ""
	}
	return value
}

func staleLensRowWords(id string) string {
	if id == "" {
		return "none"
	}
	return id
}

func (r *staleLensRoll) nodeState(t *testing.T, kind, id string) string {
	t.Helper()
	var state string
	if err := r.pool.QueryRow(context.Background(), `
		select coalesce((select state from graph_nodes where kind = $1 and id = $2), '(no node)')
	`, kind, id).Scan(&state); err != nil {
		t.Fatalf("read the node %s %s: %v", kind, id, err)
	}
	return state
}

func (r *staleLensRoll) requireDocumentNode(t *testing.T, c *staleLensCase, state, premise string) {
	t.Helper()
	if held := r.nodeState(t, graphstore.KindArtifact, c.a.ref); held != state {
		t.Fatalf("%s: the node of %s reads %s, want %s: the case's premise is that %s", c.name, c.address, held, state, premise)
	}
}

func (r *staleLensRoll) createdEvent(t *testing.T, c *staleLensCase) int64 {
	t.Helper()
	var event int64
	if err := r.pool.QueryRow(context.Background(), `
		select coalesce(max(id), 0) from events where type = 'artifact.created' and payload->'artifact'->>'id' = $1
	`, c.b.id).Scan(&event); err != nil || event == 0 {
		t.Fatalf("%s: read B's artifact.created event: %d (%v)", c.name, event, err)
	}
	return event
}

func (r *staleLensRoll) requireStatedByBsCreate(t *testing.T, c *staleLensCase, stated bool, premise string) {
	t.Helper()
	event := r.createdEvent(t, c)
	var tuples int
	if err := r.pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and source_event = $4
	`, graphstore.KindArtifact, c.b.ref, graphstore.AttributeState, event).Scan(&tuples); err != nil {
		t.Fatalf("%s: read the state tuples on %s caused by B's artifact.created event %d: %v", c.name, c.address, event, err)
	}
	if (tuples > 0) != stated {
		t.Fatalf("%s: %s holds %d state tuple(s) caused by B's artifact.created event %d: the case's premise is that %s",
			c.name, c.address, tuples, event, premise)
	}
}

type staleLensesRead struct {
	Lens   *staleLensRead  `json:"lens"`
	Lenses []staleLensRead `json:"lenses"`
	Chains []struct {
		Lenses []staleLensRead `json:"lenses"`
	} `json:"chains"`
}

type staleLensRead struct {
	Address  string  `json:"address"`
	On       *string `json:"on"`
	Findings []struct {
		Address string `json:"address"`
	} `json:"findings"`
}

func (l staleLensesRead) listed() []string {
	var addresses []string
	add := func(lenses []staleLensRead) {
		for _, lens := range lenses {
			addresses = append(addresses, lens.Address)
			for _, finding := range lens.Findings {
				addresses = append(addresses, finding.Address)
			}
		}
	}
	add(l.Lenses)
	for _, chain := range l.Chains {
		add(chain.Lenses)
	}
	return addresses
}

func (r *staleLensRoll) requireAnsweredAsGone(t *testing.T, c *staleLensCase, lb *staleLensNode) {
	t.Helper()
	for _, read := range []struct {
		login string
		node  staleLensNode
	}{{dispatchTestLogin, c.lo}, {dispatchTestLogin, c.fo}, {dispatchTestLogin, c.lp}, {staleLensSecond, c.lp}} {
		for _, route := range []string{"/api/v1/references?to=", "/api/v1/lenses?on="} {
			nobody := uuid.NewString()
			own := r.current.send(t, http.MethodGet, route+url.QueryEscape(read.node.address), "", asUser(read.login))
			nobodys := r.current.send(t, http.MethodGet, route+url.QueryEscape(strings.ReplaceAll(read.node.address, read.node.lens, nobody)), "", asUser(read.login))
			nobodysAsOwn := bytes.ReplaceAll(nobodys.body, []byte(nobody), []byte(read.node.lens))
			if own.status != http.StatusNotFound || nobodys.status != http.StatusNotFound || !bytes.Equal(own.body, nobodysAsOwn) {
				t.Error(c.readFailure(read.node, "GET "+route+read.node.address, own.String(), read.login))
				t.Logf("an address nobody wrote answers %s to %s, %s once the id is substituted", nobodys, read.login, nobodysAsOwn)
			}
		}
	}

	read := "GET /api/v1/lenses?on=" + c.address
	answer := r.current.send(t, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(c.address), "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Errorf("%s answers %s to %s, want 200", read, answer, dispatchTestLogin)
	} else {
		var lenses staleLensesRead
		if err := json.Unmarshal(answer.body, &lenses); err != nil {
			t.Fatalf("decode %s: %v: %s", read, err, answer.body)
		}
		listed := lenses.listed()
		for _, node := range c.stood() {
			if slices.Contains(listed, node.address) {
				t.Error(c.readFailure(node, read, "200 listing it in its lenses or its chains", dispatchTestLogin))
			}
		}
		if lb != nil {
			var addresses []string
			for _, lens := range lenses.Lenses {
				addresses = append(addresses, lens.Address)
			}
			if !slices.Equal(addresses, []string{lb.address}) {
				t.Errorf("%s answers the lenses %q to %s, want LB, %s, alone", read, addresses, dispatchTestLogin, lb.address)
			}
		}
	}

	for _, login := range []string{dispatchTestLogin, staleLensSecond} {
		path := "/api/v1/people/" + login + "/nodes?limit=200"
		page := r.current.send(t, http.MethodGet, path, "", asUser(login))
		if page.status != http.StatusOK {
			t.Errorf("GET %s answers %s to %s, want 200: the person page of an author, read by that author", path, page, login)
			continue
		}
		var rows struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(page.body, &rows); err != nil {
			t.Fatalf("decode GET %s: %v: %s", path, err, page.body)
		}
		listed := make([]string, 0, len(rows.Rows))
		for _, row := range rows.Rows {
			listed = append(listed, row.ID)
		}
		for _, node := range c.stood() {
			if slices.Contains(listed, node.id) {
				t.Error(c.readFailure(node, "GET "+path, "200 listing it in its rows", login))
			}
		}
	}
}

func (r *staleLensRoll) awaitThisBuildsTick(t *testing.T, c *staleLensCase) string {
	t.Helper()
	ctx := context.Background()
	event := r.createdEvent(t, c)
	words := fmt.Sprintf("B's artifact.created event %d", event)
	within := 3*docs.BlockIndexReconcileInterval + 30*time.Second
	deadline := time.Now().Add(within)
	for {
		var cursor *int64
		var owed bool
		if err := r.pool.QueryRow(ctx, `
			select (select event_id from block_index_event_cursors where build_commit = $1),
			       exists (select 1 from block_index_event_cursors where build_commit = $1 and object_nodes_owed_at is not null)
		`, headBuildStamp).Scan(&cursor, &owed); err != nil {
			t.Fatalf("read this build's block-index event cursor: %v", err)
		}
		if cursor != nil && *cursor >= event && !owed {
			t.Logf("%s: this build's tick ran on %s: its cursor reads %d and it owes no object pass", c.name, words, *cursor)
			return words
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: this build's tick did not run on %s within %s of the earlier builds' stop: its cursor reads %v and it owes the object pass: %t\n%s",
				c.name, words, within, cursor, owed, r.current.Output.String())
		}
		time.Sleep(time.Second)
	}
}

func (r *staleLensRoll) requireGoneAfterTheTick(t *testing.T, c *staleLensCase, event string) {
	t.Helper()
	for _, node := range c.stood() {
		if state := r.nodeState(t, node.kind, node.id); state != graphstore.StateGone {
			t.Errorf("%s reads %s after this build's tick ran on %s, want gone: its recorded row %s no longer stands at %s",
				node.address, state, event, c.a.id, c.address)
		}
	}
}

func (r *staleLensRoll) requireLensLive(t *testing.T, c *staleLensCase, lb staleLensNode, after, on string) {
	t.Helper()
	state := r.nodeState(t, lb.kind, lb.id)
	path := "/api/v1/lenses?on=" + url.QueryEscape(lb.address)
	answer := r.current.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
	answered := "nothing, as GET /api/v1/lenses?on=" + lb.address + " answers " + answer.String()
	if answer.status == http.StatusOK {
		var read staleLensesRead
		switch err := json.Unmarshal(answer.body, &read); {
		case err != nil:
			t.Fatalf("decode GET /api/v1/lenses?on=%s: %v: %s", lb.address, err, answer.body)
		case read.Lens == nil:
			answered = "nothing, as GET /api/v1/lenses?on=" + lb.address + " answers no lens"
		case read.Lens.On == nil:
			answered = "null"
		default:
			answered = *read.Lens.On
		}
	}
	if state != graphstore.StateLive || answered != on {
		t.Errorf("the lens %s on %s reads %s on %s after %s, want live on %s", lb.address, c.address, state, answered, after, on)
	}
}
