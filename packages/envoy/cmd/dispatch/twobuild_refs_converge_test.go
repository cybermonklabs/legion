//go:build twobuild

// The reference half of the two-build suite: the stored edges of this build's one rule for a
// mention - the document is the one source of a mention inside an ask block, and a bare key or a
// `#id` a text writes in code is held by no index - converge on what this build writes, from text
// the previous build wrote and indexed by the rule before it (twobuild_harness_test.go holds the
// harness both halves start their builds with).
//
// Each row writes the same two texts twice, once on each build, over target issues of its own,
// so the edges of the previous build's records are compared with the edges of this build's
// records of the same text, table by table, and each target's backlink count with its twin's.
// The counts are recorded while both builds serve, before anything converges them, so the
// failure says what the previous build's rule wrote. The one test holds both rows, each on a
// database of its own: the edges converge after this build's `rebuild-refs`, and they converge
// with no command run at all, by this build's drain of the one-source queue alone.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// convergeProject is the project the rows of this file write their issues in.
const convergeProject = "CONV"

// convergeDocument is a document whose ask block's question names ask, whose option names
// option, and whose last paragraph writes code, a bare key in a code span, which no index
// holds. The `#q1` block is the one source of the two keys its question and its option write.
func convergeDocument(ask, option, code string) string {
	return "Context for the decision.\n\n" +
		":::ask{#q1}\n" +
		"Which way for " + ask + "?\n\n" +
		"* Follow " + option + ": the way it points\n" +
		"* Hold: wait here\n" +
		":::\n\n" +
		"Shown, not written: `" + code + "`.\n"
}

// convergeComment is a comment body writing one key in prose and one in a code span.
func convergeComment(bare, code string) string {
	return "Plain " + bare + " stands alone, while `" + code + "` is shown, not written.\n"
}

// convergeSources is one build's records of the two texts: the document holding the ask block,
// the ask settlement opened for that block, and the comment.
type convergeSources struct {
	name     string
	issue    string
	document string
	ask      string
	comment  string
	// targets are the issues the two texts name, in one order on both builds: the key the ask
	// block's question writes, the key its option writes, the key the comment writes in prose,
	// and the two keys written in code, which no index may hold.
	targets []string
}

// writeConvergeSources writes the two texts through p and answers the records they made, with
// target issues of their own created through p too. Every issue is forced past the duplicate
// check: the rows write one shape of text twice on purpose.
func writeConvergeSources(t *testing.T, builds *twoBuilds, p *dispatchProcess, name string) convergeSources {
	t.Helper()
	askKey := createConvergeIssue(t, p, name+": the key an ask block's question names")
	optionKey := createConvergeIssue(t, p, name+": the key an ask block's option names")
	bareKey := createConvergeIssue(t, p, name+": the key a comment writes in prose")
	documentCode := createConvergeIssue(t, p, name+": the key a document writes in code")
	commentCode := createConvergeIssue(t, p, name+": the key a comment writes in code")
	issue, document := createDocument(t, p, convergeProject, name+": a decision and a key in code",
		convergeDocument(askKey, optionKey, documentCode))
	waitForSettled(t, builds, document)
	ask := awaitConvergeBlockAsk(t, builds, document)
	comment := createConvergeComment(t, p, issue, convergeComment(bareKey, commentCode))
	return convergeSources{
		name: name, issue: issue, document: document, ask: ask, comment: comment,
		targets: []string{askKey, optionKey, bareKey, documentCode, commentCode},
	}
}

// createConvergeIssue creates an issue of convergeProject with no spec text of its own, forced
// past the duplicate check, and answers its key: a target the texts above name.
func createConvergeIssue(t *testing.T, p *dispatchProcess, title string) string {
	t.Helper()
	created := p.call(t, http.MethodPost, "/api/v1/issues",
		jsonBody(t, map[string]any{"project": convergeProject, "title": title, "force": true}), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the target issue %q: %v: %s", title, err, created)
	}
	return issue.Key
}

// createConvergeComment writes body as a comment on the issue through p and answers its id.
func createConvergeComment(t *testing.T, p *dispatchProcess, issueKey, body string) string {
	t.Helper()
	created := p.call(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments",
		jsonBody(t, map[string]any{"body": body}), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &comment); err != nil || comment.ID == "" {
		t.Fatalf("create the comment on %s: %v: %s", issueKey, err, created)
	}
	return comment.ID
}

// awaitConvergeBlockAsk waits for the ask settlement opened for the document's one ask block and
// answers its id. The settlement runs in the writing build's own process, so the wait is on the
// row rather than on a clock.
func awaitConvergeBlockAsk(t *testing.T, builds *twoBuilds, artifactID string) string {
	t.Helper()
	var found string
	testwait.Until(t, "the settlement to open the ask of the document's ask block", func() (string, bool) {
		asks := queryRows(t, builds, "read the document's block asks",
			`select id::text from asks where block_artifact_id = $1::uuid and block_id = 'q1'`, artifactID)
		if len(asks) == 1 {
			found = asks[0]
			return found, true
		}
		return fmt.Sprintf("%d asks", len(asks)), false
	})
	return found
}

// convergeEdges is every edge the sources of one build hold, table by table, each row as
// `<table> <to kind> <to id>` and sorted: the source ids and the block ids differ between the
// two builds' records, so the rows compare what the edges point at and from which table.
func convergeEdges(t *testing.T, builds *twoBuilds, sources convergeSources) []string {
	t.Helper()
	return queryRows(t, builds, "read the edges of "+sources.name+"'s sources", `
		select 'refs artifact ' || to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1
		union all
		select 'block_refs ' || to_kind || ' ' || to_id from block_refs where artifact_id = $1::uuid
		union all
		select 'refs ask ' || to_kind || ' ' || to_id from refs where from_kind = 'ask' and from_id = $2
		union all
		select 'ask_block_refs ' || to_kind || ' ' || to_id from ask_block_refs where ask_id = $2::uuid
		union all
		select 'refs comment ' || to_kind || ' ' || to_id from refs where from_kind = 'comment' and from_id = $3
		union all
		select 'comment_block_refs ' || to_kind || ' ' || to_id from comment_block_refs where comment_id = $3::uuid
		order by 1
	`, sources.document, sources.ask, sources.comment)
}

// convergeEdgesWithoutTargets is convergeEdges with each of the build's own target keys replaced
// by its place in the list, so the rows of the two builds' records read alike: each build's
// texts name targets of its own.
func convergeEdgesWithoutTargets(t *testing.T, builds *twoBuilds, sources convergeSources) []string {
	t.Helper()
	rows := convergeEdges(t, builds, sources)
	for index, row := range rows {
		for place, target := range sources.targets {
			row = strings.ReplaceAll(row, target, fmt.Sprintf("<target %d>", place))
		}
		rows[index] = row
	}
	slices.Sort(rows)
	return rows
}

// convergeBacklinkCounts is the referenced_by_count the current build reads for each of the
// build's targets, in the targets' order.
func convergeBacklinkCounts(t *testing.T, p *dispatchProcess, sources convergeSources) []int {
	t.Helper()
	counts := make([]int, 0, len(sources.targets))
	for _, key := range sources.targets {
		var issue struct {
			ReferencedByCount int `json:"referenced_by_count"`
		}
		getJSON(t, p, "/api/v1/issues/"+key, &issue)
		counts = append(counts, issue.ReferencedByCount)
	}
	return counts
}

// rebuildRefsOnCurrent runs this tree's `envoy-dispatch rebuild-refs` against the pair's
// database, as an operator would during a roll, and returns what it printed. It is
// rebuildRefsOnPrevious for the other build's binary.
func (b *twoBuilds) rebuildRefsOnCurrent(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), b.executable.path, "rebuild-refs")
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + b.databaseURL(t), "DISPATCH_SERVER_URL=" + referenceServerURL,
	}
	output, err := runTwoBuildCommand(t, b.executable, cmd)
	if err != nil {
		t.Fatalf("this build's rebuild-refs: %v\n%s", err, output)
	}
	return string(output)
}

// awaitBlockIndexesDrained waits until no document and no item is owed a block index, which is
// what this build's own reconciliation drains after rebuild-refs marked them all owed. Its one
// bound is the test binary's deadline: the block index drains on its own interval
// (docs.BlockIndexReconcileInterval, 30 s), and a rebuild marks every record of the database.
//
// What it counts of the documents is the backlog the block index's own tick counts
// (docs' ReconcileBlockIndex): a document no block-aware build has indexed (version null) and
// one carrying a mark this build's pass lists (refs.OwedMarkListed), which is what rebuild-refs
// leaves on every document it re-indexed - it writes each source's own references and leaves
// the blocks to the block index it marks owed, so a wait that read the null versions alone
// would answer before one block edge of the rebuild had been written.
//
// The read answers one text column, one row per value, which is what queryRows reads: the line
// that names what is owed, then `true` or `false` for whether all of it is drained.
func awaitBlockIndexesDrained(t *testing.T, builds *twoBuilds) {
	t.Helper()
	testwait.Until(t, "this build's block index to owe nothing after rebuild-refs", func() (string, bool) {
		owed := queryRows(t, builds, "read what the block index owes", `
			with counted as (
				select (select count(*) from document_block_versions b
				        where b.version is null or `+refs.OwedMarkListed("b", "$1::integer")+`) as documents,
				       (select count(*) from ask_block_state where owed_at is not null) as asks,
				       (select count(*) from comment_block_state where owed_at is not null) as comments,
				       (select count(*) from message_block_state where owed_at is not null) as messages
			), lines as (
				select 1 as place,
				       'documents ' || documents::text || ', asks ' || asks::text
				    || ', comments ' || comments::text || ', messages ' || messages::text as value
				from counted
				union all
				select 2, (documents + asks + comments + messages = 0)::text from counted
			)
			select value from lines order by place
		`, refs.BlockIndexMarkingRule)
		return owed[0], owed[1] == "true"
	})
}

// awaitConverged waits until the edges and the backlink counts of the previous build's records
// are the ones this build wrote for the same texts, which is what row (b) waits for: this
// build's drain runs on its own interval, under a lease of this build's own that no process of
// the previous build takes (docs.RefsDrainsLease), while a process of the previous build may
// re-index one of those sources meanwhile, so the row waits on the records rather than on a
// clock. Its one bound is the test binary's deadline.
func awaitConverged(t *testing.T, builds *twoBuilds, p *dispatchProcess, row string, previous, current convergeSources) {
	t.Helper()
	testwait.Until(t, "this build's drain to converge the edges of the "+previous.name+"'s records after "+row, func() (string, bool) {
		gotEdges := convergeEdgesWithoutTargets(t, builds, previous)
		wantEdges := convergeEdgesWithoutTargets(t, builds, current)
		if !slices.Equal(gotEdges, wantEdges) {
			return fmt.Sprintf("the %s's records hold\n%s\nwhere this build's records of the same text hold\n%s",
				previous.name, strings.Join(gotEdges, "\n"), strings.Join(wantEdges, "\n")), false
		}
		gotCounts := convergeBacklinkCounts(t, p, previous)
		wantCounts := convergeBacklinkCounts(t, p, current)
		if !slices.Equal(gotCounts, wantCounts) {
			return fmt.Sprintf("the backlink counts of the %s's targets are %v, where this build's are %v",
				previous.name, gotCounts, wantCounts), false
		}
		return "converged", true
	})
}

// createConvergeProject creates the project both rows write their issues in, through p.
func createConvergeProject(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if created := p.call(t, http.MethodPost, "/api/v1/projects",
		jsonBody(t, map[string]string{"key": convergeProject, "name": "Convergence"}), http.StatusCreated); len(created) == 0 {
		t.Fatal("create the project the rows write in: no body")
	}
}

// editConvergeComment rewrites the comment's body through p, as a person's edit does.
func editConvergeComment(t *testing.T, p *dispatchProcess, commentID, body string) {
	t.Helper()
	p.call(t, http.MethodPatch, "/api/v1/comments/"+commentID, jsonBody(t, map[string]any{"body": body}), http.StatusOK)
}

// convergeCommentInCode is convergeComment with the bare key moved into a code span of the same
// paragraph: the edit row (b) makes, which moves no edge row of any build. Every edge writer
// keeps a standing edge as its row, so the previous build's index of this text inserts nothing
// and deletes nothing, and the write of the comment is what owes the queue
// (migration 20261203001001).
func convergeCommentInCode(bare, code string) string {
	return "Plain `" + bare + "` stands alone, while `" + code + "` is shown, not written.\n"
}

// The two builds converge the stored edges of this build's one rule for a mention, each row on a
// database of its own:
//
//   - Row (a): the previous build writes a document whose ask block names two issues and whose
//     last paragraph writes a key in code, and a comment writing one key in prose and one in
//     code; this build writes the same two texts over targets of its own. While both builds
//     serve, the previous build's records hold the edges of the rule before this one - the ask's
//     own question and option edges, and the edges of the keys in code - which the row records.
//     This build then runs `rebuild-refs` and drains the block indexes it marked owed, and every
//     edge row of those sources and each backlink count comes to equal this build's own. The row
//     waits for that last step rather than reading it once: a block index this build marked owed
//     is one a process of the previous build may take first, with the rule it knows, and what
//     such a pass writes back owes the one-source queue again (migrations
//     20261203001005-20261203001009), which this build's drain then converges.
//   - Row (b): the same two texts, and no command run at all. This build's drain of the
//     one-source queue (refs_one_source_owed, migrations 20261203001000-20261203001010) converges
//     every source on its own. The previous build then moves an indexed bare key of its comment
//     into a code span of the same paragraph, which moves no edge row, and this build's drain
//     converges that comment too, from the row the comment's own write owes.
func TestTwoBuildsConvergeTheEdgesOfAnAskBlockAndOfCodeAfterRebuildRefs(t *testing.T) {
	t.Run("after rebuild-refs", func(t *testing.T) {
		builds := newTwoBuilds(t)
		previousProcess := builds.startPrevious(t, referenceEnv())
		currentProcess := builds.startCurrent(t, referenceEnv())
		createConvergeProject(t, currentProcess)

		previous := writeConvergeSources(t, builds, previousProcess, builds.previousName())
		current := writeConvergeSources(t, builds, currentProcess, builds.currentName())
		t.Logf("while both builds serve, the %s's records hold the edges\n%s\nand this build's records hold\n%s",
			previous.name, strings.Join(convergeEdgesWithoutTargets(t, builds, previous), "\n"),
			strings.Join(convergeEdgesWithoutTargets(t, builds, current), "\n"))

		t.Logf("this build's rebuild-refs: %s", strings.TrimSpace(builds.rebuildRefsOnCurrent(t)))
		awaitBlockIndexesDrained(t, builds)
		awaitConverged(t, builds, currentProcess, "this build's rebuild-refs and the drain after it", previous, current)
	})

	t.Run("by the drain alone", func(t *testing.T) {
		builds := newTwoBuilds(t)
		previousProcess := builds.startPrevious(t, referenceEnv())
		currentProcess := builds.startCurrent(t, referenceEnv())
		createConvergeProject(t, currentProcess)

		previous := writeConvergeSources(t, builds, previousProcess, builds.previousName())
		current := writeConvergeSources(t, builds, currentProcess, builds.currentName())
		t.Logf("while both builds serve, the %s's records hold the edges\n%s\nand this build's records hold\n%s",
			previous.name, strings.Join(convergeEdgesWithoutTargets(t, builds, previous), "\n"),
			strings.Join(convergeEdgesWithoutTargets(t, builds, current), "\n"))

		awaitConverged(t, builds, currentProcess, "the writes of both builds, with no command run", previous, current)

		editConvergeComment(t, previousProcess, previous.comment,
			convergeCommentInCode(previous.targets[2], previous.targets[4]))
		editConvergeComment(t, currentProcess, current.comment,
			convergeCommentInCode(current.targets[2], current.targets[4]))
		awaitConverged(t, builds, currentProcess,
			"the "+previous.name+" moved an indexed bare key into a code span of the same paragraph", previous, current)
	})
}
