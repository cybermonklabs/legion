//go:build twobuild

package main

import (
	"context"
	"errors"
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

func TestTwoBuildsLeaveADocumentsNodeTheCensusNamesAndItsCureClears(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	removal := previousDocumentRemoval(t, builds)
	t.Logf("the %s's delete of a document nobody wrote in %s", builds.previousName(), removal)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	t.Logf("the %s serves beside the %s", builds.previousName(), builds.currentName())
	project := uniqueProjectKey(t, "NODE")
	current.createProject(t, project, "Two builds' document nodes")
	issue, _ := createDocument(t, current, project, "Documents two builds remove and make", "The spec.\n")
	skipBesideADelete := func(t *testing.T) {
		t.Helper()
		if removal == deleteKeepsTheRow {
			t.Skipf("the %s deletes a document by keeping the row, marking it deleted and leaving its node live. It removes no row, so no order of a removal by it and a create leaves the census anything to name.",
				builds.previousName())
		}
	}
	writesNodes := removal != removalWritesNoNode
	var forTheTick []string

	t.Run("this build makes a document and the previous build removes it", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeTypedDocument(t, current, builds.currentName(), issue, "Removed by the previous build.md")
		requireDocumentNodeState(t, builds, document.ref, graphstore.StateLive)
		removeTypedDocument(t, previous, builds.previousName(), document)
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

	t.Run("this build removes an untouched document, its row goes and its node is stated gone", func(t *testing.T) {
		removed := makeTypedDocument(t, current, builds.currentName(), issue, "Removed here.md")
		removeTypedDocument(t, current, builds.currentName(), removed)
		var row, marked bool
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from artifacts where id = $1::uuid),
			       exists (select 1 from artifact_deletions where artifact_id = $1::uuid)
		`, removed.id).Scan(&row, &marked); err != nil {
			t.Fatalf("read the row of %s: %v", removed.id, err)
		}
		if row || marked {
			t.Fatalf("after this build's delete of the untouched document %s its row stands %t and artifact_deletions holds it %t, want neither: this build removes the row and writes no delete mark",
				removed.id, row, marked)
		}
		requireDocumentNodeState(t, builds, removed.ref, graphstore.StateGone)
		requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), removed.ref)
	})

	t.Run("the previous build removes this build's document and this build makes it again", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeTypedDocument(t, current, builds.currentName(), issue, "Made again here.md")
		removeTypedDocument(t, previous, builds.previousName(), document)
		again := makeTypedDocument(t, current, builds.currentName(), issue, "Made again here.md")
		if again.ref != document.ref {
			t.Fatalf("this build made the document at %s, want the removed one's address %s, so this row proves nothing", again.ref, document.ref)
		}
		requireDocumentNodeState(t, builds, again.ref, graphstore.StateLive)
		requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), again.ref)
	})

	t.Run("the previous build removes this build's document and makes it again", func(t *testing.T) {
		skipBesideADelete(t)
		document := makeTypedDocument(t, current, builds.currentName(), issue, "Made again there.md")
		removeTypedDocument(t, previous, builds.previousName(), document)
		again := makeTypedDocument(t, previous, builds.previousName(), issue, "Made again there.md")
		if again.ref != document.ref {
			t.Fatalf("the %s made the document at %s, want the removed one's address %s, so this row proves nothing",
				builds.previousName(), again.ref, document.ref)
		}
		if writesNodes {
			requireDocumentNodeState(t, builds, again.ref, graphstore.StateLive)
			requireIncompleteLinesNaming(t, runTwoBuildStoreCensus(t, builds), again.ref)
			return
		}
		forTheTick = append(forTheTick, again.ref)
	})

	t.Run("the previous build stops and this build cures what it left", func(t *testing.T) {
		if !writesNodes && len(forTheTick) != 1 {
			t.Fatalf("the orders left %d row(s) for this build to cure, want 1", len(forTheTick))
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

type documentRemoval string

const (
	removalWritesNoNode   documentRemoval = "removes the row and states no node"
	removalStatesNodeGone documentRemoval = "removes the row and states its node gone"
	deleteKeepsTheRow     documentRemoval = "keeps the row, marks it deleted and leaves its node live"
)

func previousDocumentRemoval(t *testing.T, builds *twoBuilds) documentRemoval {
	t.Helper()
	previous := builds.previous()
	project := uniqueProjectKey(t, "NWR")
	previous.createProject(t, project, "Which build the previous build is")
	issue, _ := createDocument(t, previous, project, "A document the previous build makes and deletes alone", "The spec.\n")
	probe := makeTypedDocument(t, previous, builds.previousName(), issue, "Which build the previous build is.md")
	made := documentNodeState(t, builds, probe.ref)
	removeTypedDocument(t, previous, builds.previousName(), probe)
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

func documentRow(t *testing.T, builds *twoBuilds, id string) (stands, marked bool) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from artifacts where id = $1),
			exists (select 1 from artifact_deletions where artifact_id = $1 and deleted_at is not null and deleted_by is not null)
	`, id).Scan(&stands, &marked); err != nil {
		t.Fatalf("read the row of document %s: %v", id, err)
	}
	return stands, marked
}

const noDocumentNode = "(no node)"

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

func requireDocumentNodeState(t *testing.T, builds *twoBuilds, ref, state string) {
	t.Helper()
	if held := documentNodeState(t, builds, ref); held != state {
		t.Errorf("the node of %s is %s, want %s", ref, held, state)
	}
}

func awaitThisBuildsCure(t *testing.T, builds *twoBuilds, ref string) {
	t.Helper()
	deadline := time.Now().Add(3*docs.BlockIndexReconcileInterval + 30*time.Second)
	for {
		held := documentNodeState(t, builds, ref)
		expired := time.Now().After(deadline)
		if held == graphstore.StateLive || expired {
			census := runTwoBuildStoreCensus(t, builds)
			if held == graphstore.StateLive && len(incompleteLines(census)) == 0 {
				return
			}
			if expired {
				t.Fatalf("this build left the node of %s %s and the census naming %q after a wait of %s, with no backfill run: neither the block-index tick's object pass nor the decisions step's phase 1 cured it",
					ref, held, incompleteLines(census), 3*docs.BlockIndexReconcileInterval+30*time.Second)
			}
		}
		time.Sleep(time.Second)
	}
}

func incompleteLinesNaming(census, ref string) []string {
	var lines []string
	for _, line := range incompleteLines(census) {
		if strings.HasPrefix(line, "artifact "+ref+": ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func requireIncompleteLinesNaming(t *testing.T, census, ref string, want ...string) bool {
	t.Helper()
	got := incompleteLinesNaming(census, ref)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the census named %q as incomplete of %s, want %q:\n%s", got, ref, want, census)
		return false
	}
	return true
}

func runTwoBuildStoreCensus(t *testing.T, builds *twoBuilds) string {
	t.Helper()
	census := runCurrentCommand(t, builds, []int{0, 1}, "census", "--store")
	if !strings.Contains(census, "\ncensus: project kind=artifact ") && !strings.HasPrefix(census, "census: project kind=artifact ") {
		t.Fatalf("the census printed no project line for documents, so it read no document node:\n%s", census)
	}
	return census
}

func runCurrentCommand(t *testing.T, builds *twoBuilds, wants []int, args ...string) string {
	t.Helper()
	return runCommand(t, builds, wants, strings.Join(args, " "), exec.Command(builds.executable.path, args...))
}

func runCommand(t *testing.T, builds *twoBuilds, wants []int, shown string, command *exec.Cmd) string {
	t.Helper()
	command.Env = append(command.Environ(), "DATABASE_URL="+builds.databaseURL(t))
	output, err := runTwoBuildCommand(t, builds.executable, command)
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

func incompleteLines(census string) []string {
	var lines []string
	for _, line := range strings.Split(census, "\n") {
		if rest, ok := strings.CutPrefix(line, "census: project incomplete "); ok {
			lines = append(lines, rest)
		}
	}
	return lines
}

func legionPlanted474() {
	x := 474
	x = x // planted 474
	_ = x
}
