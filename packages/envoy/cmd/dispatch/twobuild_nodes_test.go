//go:build twobuild

// The node half of the two-build suite: what a document's node is left as when the build before
// this one creates or removes a document beside this build during a roll, whichever of the two
// writers of document nodes that build is (twobuild_harness_test.go holds the harness every half
// starts its builds with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// A document's node is addressed by its ref_key. The test first reads, before this build starts,
// which of three builds the previous build is (previousDocumentRemoval), and holds each order to
// what that build leaves. A build before the deleted mark removes a document of an issue that
// nobody wrote in, and that removal deletes the row. Such a build from before document nodes
// writes no document node and states none gone. Such a build from document nodes on, such as the
// newest release CI's dispatch-two-builds job pairs this tree with, writes a document's node in
// the transaction that makes its row and states it gone in the one that removes it. This build's
// delete keeps the row and marks it deleted, and states nothing of the node (api's
// deleteArtifactAs), and so does the delete of a build of the deleted mark, such as this tree
// built as the previous build in the merge group's dispatch-two-builds-same. That build removes no
// row, so beside it the orders of a removal have nothing to order and skip, and the delete's row
// covers the pairing.
//
// So this build's delete leaves the census nothing to name beside any of the three: the node stays
// live behind the row the delete marked, as a deleted comment's node stays behind its row, and
// every read of the node reads the row's mark beside it.
//
// Beside a build that writes no node, the orders of the previous build's removal and a create
// that a roll can mix leave a node the census has to name, each with its cure:
//
//   - This build makes a document, writing its node, and the previous build removes it: the node
//     stands live behind no row. The census names it orphaned, and the backfill, which reads no
//     node no row stands behind, leaves it as it is. This build's block-index tick, in the object
//     pass it runs once the previous build has stopped, states it gone as the removal of a build
//     that writes document nodes would have (graphcensus's StateOrphanedGone), and the census
//     then names it no more.
//   - The previous build removes this build's document and this build makes it again: the create
//     finds the orphaned node at the free address and states it gone, then live, under its own
//     event, and the census names nothing.
//   - The previous build removes this build's document and makes it again itself: the live node is
//     the first row's, by its create event, so the second row stands behind another row's node.
//     Whichever of this build's two object passes reaches the row first states the node gone, then
//     live, under the second row's own event, with no backfill run.
//
// The tick runs under the block-index lease, which both builds' processes compete for each period,
// and a period the previous build serves is one this build's tick waits out: while both serve, the
// tick cures the third order's row only in a period this build happens to win. The decisions step
// takes no block-index lease: it ticks every block-index interval under a lock of its own, and
// while a process of another build serves, each tick reads whether a row stands unmarked and runs
// phase 1 where one does, so it can cure that row before the previous build stops. The tick and
// the decisions step start together at boot and each waits its interval after its own pass, so
// either can reach the row first, and the other then finds no row left to write. So the test
// reads its cure once the previous build has stopped, as the end of a roll stops it: the decisions
// step may have cured it by then, and this build's next tick serves the period, finds the fleet
// alone after another build or joins its build's cursor, and runs the object pass. The first order
// runs first, since the backfill it runs would cure that row too, and every census read before the
// end reads only the lines that name its own row. The cure is read three ways: the row's node is
// live, the census names no row at all, and this build's two passes together wrote at least the
// row's node (the tick's object_nodes= and the decisions step's rows= of kind=artifact), with no
// backfill run after that row was made.
//
// Beside a build that writes document nodes, no order leaves this build anything to cure: the
// previous build's removal states the node gone and its create states it live under the row's own
// event, as this build's create does. Each order reads its node and the census's lines naming its
// row right after the order's last write, with no backfill run and neither of this build's passes
// waited for: the first order's node is gone and named orphaned by no census, the second's and
// third's live, and once the previous build stops the census names no project row or node at all.
//
// The delete's row has its control in this build's delete stating the node gone, as the removal
// before it did: the node then reads gone behind the row the delete marked. Each order beside a
// build that writes no node has its control too. The third order's is both of this build's passes
// taken out - the tick's object pass out of docs' ReconcileBlockIndex and backfillObjectNodes out
// of graphcensus's BackfillAsks - after which the census names the row gone for as long as the
// test waits. The first's is this file run in a tree from before document nodes, where that tree's
// removal states nothing gone and the census prints no orphaned field, so it fails at its first
// census. The second's is the gone step taken out of this build's create (api's storeArtifact): the
// node then keeps the removed row's live statement, and the census names the new row gone.
func TestTwoBuildsLeaveADocumentsNodeTheCensusNamesAndItsCureClears(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	removal := previousDocumentRemoval(t, builds)
	t.Logf("the %s's delete of a document nobody wrote in %s", builds.previousName(), removal)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	t.Logf("the %s serves beside the %s", builds.previousName(), builds.currentName())
	project := uniqueProjectKey(t, "NODE")
	current.createProject(t, project, "Two builds' document nodes")
	issue, _ := createDocument(t, current, project, "Documents two builds remove and make", "The spec.\n")
	// skipBesideADelete skips an order of a removal by the previous build where that build's
	// delete keeps the row, as this build's does.
	skipBesideADelete := func(t *testing.T) {
		t.Helper()
		if removal == deleteKeepsTheRow {
			t.Skipf("the %s deletes a document as this build does: it keeps the row, marks it deleted and leaves its node live. It removes no row, so no order of a removal by it and a create leaves the census anything to name. The row \"this build deletes a document, and its row and its live node stay\" covers this pairing.",
				builds.previousName())
		}
	}
	writesNodes := removal != removalWritesNoNode
	// The rows this build cures, read once the previous build has stopped.
	var forTheTick []string

	t.Run("this build makes a document and the previous build removes it", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeUntouchedDocument(t, current, issue, "Removed by the previous build.md")
		requireDocumentNodeState(t, builds, document.ref, graphstore.StateLive)
		deleteDocument(t, previous, document)
		if writesNodes {
			requireDocumentNodeState(t, builds, document.ref, graphstore.StateGone)
			census := runTwoBuildStoreCensus(t, builds)
			requireProjectLine(t, census, "artifact", "orphaned=0")
			requireIncompleteLinesNaming(t, census, document.ref)
			return
		}
		orphaned := "artifact " + document.ref + ": orphaned; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone"
		census := runTwoBuildStoreCensus(t, builds)
		requireProjectLine(t, census, "artifact", "orphaned=1")
		if !requireIncompleteLinesNaming(t, census, document.ref, orphaned) {
			t.FailNow()
		}
		runCurrentCommand(t, builds, []int{0}, "backfill-graph-store")
		requireDocumentNodeState(t, builds, document.ref, graphstore.StateLive)
		requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), document.ref, orphaned)
	})

	t.Run("this build deletes a document, and its row and its live node stay", func(t *testing.T) {
		deleted := makeUntouchedDocument(t, current, issue, "Deleted here.md")
		deleteDocument(t, current, deleted)
		requireDocumentMarkedDeleted(t, builds, deleted.id)
		requireDocumentNodeState(t, builds, deleted.ref, graphstore.StateLive)
		requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), deleted.ref)
	})

	t.Run("the previous build removes this build's document and this build makes it again", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeUntouchedDocument(t, current, issue, "Made again here.md")
		deleteDocument(t, previous, document)
		again := makeUntouchedDocument(t, current, issue, "Made again here.md")
		if again.ref != document.ref {
			t.Fatalf("this build made the document at %s, want the removed one's address %s, so this row proves nothing", again.ref, document.ref)
		}
		requireDocumentNodeState(t, builds, again.ref, graphstore.StateLive)
		requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), again.ref)
	})

	t.Run("the previous build removes this build's document and makes it again", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeUntouchedDocument(t, current, issue, "Made again there.md")
		deleteDocument(t, previous, document)
		again := makeUntouchedDocument(t, previous, issue, "Made again there.md")
		if again.ref != document.ref {
			t.Fatalf("the %s made the document at %s, want the removed one's address %s, so this row proves nothing",
				builds.previousName(), again.ref, document.ref)
		}
		// Beside a build that writes document nodes, the node is live and the census names nothing
		// of the row. Beside one that writes none, the row is left for this build to cure.
		if writesNodes {
			requireDocumentNodeState(t, builds, again.ref, graphstore.StateLive)
			requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), again.ref)
			return
		}
		forTheTick = append(forTheTick, again.ref)
	})

	t.Run("the previous build stops and this build cures what it left", func(t *testing.T) {
		// Beside a build that writes no node, the third order left a row for this build to cure;
		// beside one that writes them, none.
		want := 1
		if writesNodes {
			want = 0
		}
		if len(forTheTick) != want {
			t.Fatalf("the orders left %d row(s) for this build to cure, want %d", len(forTheTick), want)
		}
		t.Logf("before the previous build stops, the census names %q", incompleteLines(runTwoBuildStoreCensus(t, builds)))
		var commits []string
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(commit || ' heartbeat ' || round(extract(epoch from now() - heartbeat_at))::text || 's ago' order by started_at), '{}')
			from server_processes
		`).Scan(&commits); err != nil {
			t.Fatalf("read the registry: %v", err)
		}
		t.Logf("the registry holds %q", commits)
		stop(t, previous)
		if writesNodes {
			if lines := incompleteLines(runTwoBuildStoreCensus(t, builds)); len(lines) > 0 {
				t.Errorf("once the %s, which writes document nodes, stopped, the census names %q, want nothing: no order beside it leaves this build a row to cure",
					builds.previousName(), lines)
			}
			return
		}
		for _, ref := range forTheTick {
			awaitThisBuildsCure(t, builds, ref)
		}
		objectNodes := regexp.MustCompile(`\bobject_nodes=([0-9]+)\b`)
		documentRows := regexp.MustCompile(`\bkind=artifact\b.*\brows=([0-9]+)\b`)
		var ticks, steps []string
		written := 0
		for _, line := range strings.Split(current.Output.String(), "\n") {
			var field []string
			switch {
			case strings.Contains(line, `msg="dispatch: block index"`):
				ticks = append(ticks, line)
				field = objectNodes.FindStringSubmatch(line)
			case strings.Contains(line, `msg="dispatch: decisions step stated rows written before this release on the store"`):
				if field = documentRows.FindStringSubmatch(line); field != nil {
					steps = append(steps, line)
				}
			}
			if field != nil {
				count, _ := strconv.Atoi(field[1])
				written += count
			}
		}
		t.Logf("this build's block-index ticks: %q", ticks)
		t.Logf("this build's decisions step's document rows: %q", steps)
		if written < len(forTheTick) {
			t.Errorf("this build's block-index ticks (object_nodes=) and its decisions step's phase 1 (rows= of kind=artifact) wrote %d node(s) in all, want at least the %d the orders left: no envoy-dispatch backfill-graph-store ran after those rows were made, so this build's own passes have to be what cured them",
				written, len(forTheTick))
		}
	})
}

// documentRemoval is what the previous build's delete of a document nobody wrote in leaves of the
// row and its node (previousDocumentRemoval), as the line the test logs reads it.
type documentRemoval string

const (
	// removalWritesNoNode is a build before document nodes: it removes the row and leaves no
	// node.
	removalWritesNoNode documentRemoval = "removes the row and states no node"
	// removalStatesNodeGone is a build from document nodes until the deleted mark: it removes the
	// row and states its node gone.
	removalStatesNodeGone documentRemoval = "removes the row and states its node gone"
	// deleteKeepsTheRow is a build of the deleted mark, as this one is: it keeps the row, marks it
	// deleted and states nothing of its node.
	deleteKeepsTheRow documentRemoval = "keeps the row, marks it deleted and leaves its node live"
)

// previousDocumentRemoval answers which of three builds the previous build is, by what its delete
// of a document nobody wrote in leaves. Through that build it makes a project and an issue of its
// own, makes an untouched document of the issue and reads the node at its address, then deletes
// the document and reads the node and the row: a build from before document nodes leaves no node
// either time and no row, one from document nodes until the deleted mark leaves the node live,
// then gone, and no row, and one of the deleted mark leaves the node live both times and the row
// marked deleted. Any other answer is none of the three, and fails the test. It runs while the
// previous build's process is the only one live, before this build starts, so no pass of this
// build (its block-index tick, its decisions step's phase 1) can have written or stated the
// probe's node.
//
// The probe's issue stays, since no route removes an issue, and so does the probe's row beside a
// build of the deleted mark, marked deleted with its node live. Beside a build that writes
// document nodes, the issue and its spec hold their nodes from their create, as the row's own
// issue does. Beside one that writes none, they hold none, and this tree's backfill-graph-store
// writes them before this build starts: otherwise this build's boot, whose decisions step runs
// phase 1 before it serves, would write the spec's node and log it on the step's kind=artifact
// line, whose rows= the last subtest counts as a pass's cure of the rows the orders left.
// Whichever build it is, the census names nothing of the probe.
func previousDocumentRemoval(t *testing.T, builds *twoBuilds) documentRemoval {
	t.Helper()
	previous := builds.previous()
	project := uniqueProjectKey(t, "NWR")
	previous.createProject(t, project, "Which build the previous build is")
	issue, _ := createDocument(t, previous, project, "A document the previous build makes and deletes alone", "The spec.\n")
	probe := makeUntouchedDocument(t, previous, issue, "Which build the previous build is.md")
	made := documentNodeState(t, builds, probe.ref)
	deleteDocument(t, previous, probe)
	left := documentNodeState(t, builds, probe.ref)
	stands, marked := documentRow(t, builds, probe.id)
	switch {
	case !stands && made == noDocumentNode && left == noDocumentNode:
		runCurrentCommand(t, builds, []int{0}, "backfill-graph-store")
		return removalWritesNoNode
	case !stands && made == graphstore.StateLive && left == graphstore.StateGone:
		return removalStatesNodeGone
	case marked && made == graphstore.StateLive && left == graphstore.StateLive:
		return deleteKeepsTheRow
	}
	t.Fatalf("the %s left the node of a document it made %s, and %s once it deleted the document, its row standing %t and marked deleted %t; want no node both times and no row, from a build before document nodes, the node live then gone and no row, from one that writes them before the deleted mark, or the node live both times and the row marked deleted, from one of the deleted mark",
		builds.previousName(), made, left, stands, marked)
	return ""
}

// untouchedDocument is a document made by typing a title and never written in, the one kind the
// removal of a build before the deleted mark removes: its id and the address its node is written
// under.
type untouchedDocument struct{ id, ref string }

// makeUntouchedDocument makes one of the issue's documents through p by typing its title.
func makeUntouchedDocument(t *testing.T, p *dispatchProcess, issue, name string) untouchedDocument {
	t.Helper()
	made := p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, map[string]string{"name": name}), http.StatusCreated)
	var answer struct {
		Artifact struct {
			ID     string `json:"id"`
			RefKey string `json:"ref_key"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(made, &answer); err != nil || answer.Artifact.ID == "" || answer.Artifact.RefKey == "" {
		t.Fatalf("make %q on %s: %v: %s", name, issue, err, made)
	}
	return untouchedDocument{id: answer.Artifact.ID, ref: answer.Artifact.RefKey}
}

// deleteDocument sends the delete of the document through p (DELETE /api/v1/artifacts/{id}),
// which answers 204: a build before the deleted mark removes the row, and this build, as every
// build of the mark, keeps the row and marks it deleted.
func deleteDocument(t *testing.T, p *dispatchProcess, document untouchedDocument) {
	t.Helper()
	p.call(t, http.MethodDelete, "/api/v1/artifacts/"+document.id, "", http.StatusNoContent)
}

// documentRow reads whether the artifacts row of the document id stands, and whether it carries
// the deleted mark: deleted_at and deleted_by, both set.
func documentRow(t *testing.T, builds *twoBuilds, id string) (stands, marked bool) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from artifacts where id = $1),
			exists (select 1 from artifacts where id = $1 and deleted_at is not null and deleted_by is not null)
	`, id).Scan(&stands, &marked); err != nil {
		t.Fatalf("read the row of document %s: %v", id, err)
	}
	return stands, marked
}

// requireDocumentMarkedDeleted fails unless the row of the document id stands, marked deleted, as
// this build's delete leaves it.
func requireDocumentMarkedDeleted(t *testing.T, builds *twoBuilds, id string) {
	t.Helper()
	if stands, marked := documentRow(t, builds, id); !stands || !marked {
		t.Errorf("after this build's delete the row of document %s stands %t and is marked deleted %t, want it kept and marked",
			id, stands, marked)
	}
}

// noDocumentNode is what documentNodeState reads for an address the store holds no node at.
const noDocumentNode = "(no node)"

// documentNodeState is the state the store holds the document node at ref in, noDocumentNode
// where it holds none.
func documentNodeState(t *testing.T, builds *twoBuilds, ref string) string {
	t.Helper()
	var held string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce((select state from graph_nodes where kind = $1 and id = $2), $3)
	`, graphstore.KindArtifact, ref, noDocumentNode).Scan(&held); err != nil {
		t.Fatalf("read the node of %s: %v", ref, err)
	}
	return held
}

// requireDocumentNodeState fails unless the store holds the document node at ref in state, or
// holds none when state is noDocumentNode.
func requireDocumentNodeState(t *testing.T, builds *twoBuilds, ref, state string) {
	t.Helper()
	if held := documentNodeState(t, builds, ref); held != state {
		t.Errorf("the node of %s is %s, want %s", ref, held, state)
	}
}

// awaitThisBuildsCure waits, for at most three block-index intervals and a margin, until the store
// holds the live node of the row at ref and the census names no project row or node at all. The
// test calls it once the previous build has stopped. No backfill is run: this build's own passes,
// the block-index tick's object pass and the decisions step's phase 1, are the cure, and the
// decisions step's can land before the stop. It fails naming what the census still names once the
// wait is over.
func awaitThisBuildsCure(t *testing.T, builds *twoBuilds, ref string) {
	t.Helper()
	deadline := time.Now().Add(3*docs.BlockIndexReconcileInterval + 30*time.Second)
	for {
		census := runTwoBuildStoreCensus(t, builds)
		held := documentNodeState(t, builds, ref)
		if held == graphstore.StateLive && len(incompleteLines(census)) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("this build left the node of %s %s and the census naming %q after a wait of %s, with no backfill run: neither the block-index tick's object pass nor the decisions step's phase 1 cured it",
				ref, held, incompleteLines(census), 3*docs.BlockIndexReconcileInterval+30*time.Second)
		}
		time.Sleep(5 * time.Second)
	}
}

// incompleteLinesNaming is every `census: project incomplete` line of the census that names the
// document at ref, without that head.
func incompleteLinesNaming(census, ref string) []string {
	var lines []string
	for _, line := range incompleteLines(census) {
		if strings.HasPrefix(line, "artifact "+ref+": ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireIncompleteLinesNaming fails the test, and answers false, unless the census named exactly
// want as incomplete of the document at ref, in that order; lines naming other rows are not read.
func requireIncompleteLinesNaming(t *testing.T, census, ref string, want ...string) bool {
	t.Helper()
	got := incompleteLinesNaming(census, ref)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the census named %q as incomplete of %s, want %q:\n%s", got, ref, want, census)
		return false
	}
	return true
}

// runTwoBuildStoreCensus runs this tree's `envoy-dispatch census --store` and answers what it printed. It
// takes exit 0, a census that passed, and exit 1, one that refused: on a database holding no role,
// page or person the store census refuses those kinds for having no row to check, which says
// nothing of a document's node. Exit 2 is a census that could not be taken and printed no report,
// and fails the test, as does a report holding no line for the document kind: a cure is read from
// the report alone.
func runTwoBuildStoreCensus(t *testing.T, builds *twoBuilds) string {
	t.Helper()
	census := runCurrentCommand(t, builds, []int{0, 1}, "census", "--store")
	if !strings.Contains(census, "\ncensus: project kind=artifact ") && !strings.HasPrefix(census, "census: project kind=artifact ") {
		t.Fatalf("the census printed no project line for documents, so it read no document node:\n%s", census)
	}
	return census
}

// runCurrentCommand runs this tree's envoy-dispatch with args against the pair's database and
// answers its output, failing the test unless it exits with one of wants.
func runCurrentCommand(t *testing.T, builds *twoBuilds, wants []int, args ...string) string {
	t.Helper()
	return runCommand(t, builds, wants, strings.Join(args, " "), exec.Command(builds.binary, args...))
}

func runCommand(t *testing.T, builds *twoBuilds, wants []int, shown string, command *exec.Cmd) string {
	t.Helper()
	command.Env = append(command.Environ(), "DATABASE_URL="+builds.databaseURL(t))
	output, err := command.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		t.Fatalf("run %s: %v", shown, err)
	}
	if !slices.Contains(wants, code) {
		t.Fatalf("%s exited %d, want one of %v:\n%s", shown, code, wants, output)
	}
	return string(output)
}

// requireProjectLine fails unless the census printed a `census: project kind=<kind>` line holding
// every field of want.
func requireProjectLine(t *testing.T, census, kind string, want ...string) {
	t.Helper()
	for _, line := range strings.Split(census, "\n") {
		if !strings.HasPrefix(line, "census: project kind="+kind+" ") {
			continue
		}
		fields := strings.Fields(line)
		for _, field := range want {
			if !slices.Contains(fields, field) {
				t.Errorf("the census's %s line reads %q, want %s", kind, line, field)
			}
		}
		return
	}
	t.Errorf("the census printed no line for the project kind %s:\n%s", kind, census)
}

// incompleteLines is every `census: project incomplete` line of the census, without that head.
func incompleteLines(census string) []string {
	var lines []string
	for _, line := range strings.Split(census, "\n") {
		if rest, ok := strings.CutPrefix(line, "census: project incomplete "); ok {
			lines = append(lines, rest)
		}
	}
	return lines
}
