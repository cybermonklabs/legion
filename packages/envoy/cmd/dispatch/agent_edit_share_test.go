package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// `envoy-dispatch agent-edit-share` measures, before this issue merges, the share of a day's
// agent edits whose document held text that the seventh case of R1 names.
// It reads `DATABASE_URL` and
// the access log's lines on stdin, writes nothing, and prints counts and shares, never a
// document's text, a path, an id or a caller.
//
// This is the output the two tests below read, one line per fact, each line under the command's
// name as `census` and `stored-order` write theirs (cmd/dispatch/census.go, storedorder.go). The
// head's command is written to it:
//
//	agent-edit-share: window from=<RFC 3339> to=<RFC 3339> hours=<n>
//	agent-edit-share: lines read=<n> requests=<n> other=<n>
//	agent-edit-share: request lines edits=<n> other=<n>
//	agent-edit-share: edit lines in_window=<n> outside_window=<n> other_routes=<n>
//	agent-edit-share: route <route pattern> lines=<n>
//	agent-edit-share: status <status> lines=<n>
//	agent-edit-share: agent edits=<A> flagged=<F> not_flagged=<N> uncertain=<U>
//	agent-edit-share: uncertain states_differ=<n> unknown_state=<n> no_state=<n> caller_kind=<n> non_200=<n> reference=<n>
//	agent-edit-share: share low=<F over A> high=<F plus U over A>
//	agent-edit-share: cause "<cause>" flagged=<n>
//	agent-edit-share: documents edited low=<n> high=<n>
//	agent-edit-share: flagged documents low=<n> high=<n>
//	agent-edit-share: current trees documents=<n> flagged=<n> not_flagged=<n> no_state=<n> refused=<n> flagged_edits=<n> share=<n>
//	agent-edit-share: longest edit line elapsed_ms=<n>
//	agent-edit-share: verdict <pass|fail|inconclusive>
//	agent-edit-share: residue <each of the four cases the measurement cannot see, one line each>
//	agent-edit-share: residue settlement duration: <the longest settlement of the window, or that no log of the server records one>
//	agent-edit-share: narrowed agent edits=<A> flagged=<F> not_flagged=<N> uncertain=<U>
//	agent-edit-share: narrowed uncertain states_differ=<n> unknown_state=<n> no_state=<n> caller_kind=<n> non_200=<n> reference=<n>
//	agent-edit-share: narrowed share low=<F over A> high=<F plus U over A>
//	agent-edit-share: narrowed flagged documents low=<n> high=<n>
//	agent-edit-share: narrowed states exact=<n> exact_flagged=<n> markdown=<n> markdown_flagged=<n> unread=<n>
//	agent-edit-share: narrowed states other_renderer flagged=<n>
//	agent-edit-share: narrowed states markdown unmarked_change=<n>
//	agent-edit-share: narrowed states flagged inline_html block_start kind_1=<n> kind_2=<n> kind_3=<n> kind_5=<n> sum=<n> kind_4=<n>
//	agent-edit-share: narrowed exact_class flagged_markdown_flagged=<n> flagged_markdown_not_flagged=<n> not_flagged_markdown_flagged=<n> not_flagged_markdown_not_flagged=<n>
//	agent-edit-share: narrowed exact_class no_markdown=<n> refused=<n> dangerous=<n>
//	agent-edit-share: narrowed current trees documents=<n> flagged=<n> not_flagged=<n> no_state=<n> refused=<n> flagged_edits=<n> share=<n>
//	agent-edit-share: folded labels requests low=<n> high=<n> share low=<n> high=<n>
//	agent-edit-share: folded labels documents low=<n> high=<n>
//	agent-edit-share: folded labels undecided markdown_changed=<n> no_state=<n> refused=<n>
//	agent-edit-share: folded labels current trees documents=<n> folded=<n> unfolded=<n> no_state=<n> refused=<n> folded_edits=<n> share=<n>
//	agent-edit-share: folded labels above the bound high=<n>: … (only where that share passes 1%)
//
// The `narrowed` lines are the same agent edits read at the narrowed flag of R1's seventh case,
// which supplies the verdict. The writer-rule lines above remain diagnostic. A block holding
// text the renderer writes as it stands is marked there only where the block's own rendering,
// read at its place, is refused or does not read back as the block as written. Each class,
// reason and share is the one the lines above write, read at that flag. `narrowed states`
// counts the stored states behind them, each document's cursor once, by how each was read, with the
// markdown states whose re-rendered parse changes only a block the writer rule does not mark
// counted apart (`unmarked_change`), since such a state is not flagged for the low share and
// flagged for the high one (Verification document v37's `c-edit-cost`: a block that did not
// read back can lose its writer's mark in the parse), and with the flagged states whose inline
// html holds the start of a block of HTML that no blank line ends counted by the kind
// CommonMark gives that start, the sum of kinds 1, 2, 3 and 5 beside them and kind 4, a
// declaration, beside the sum: such a block reads back
// by itself and still takes the block after it, and the count is of the starts held, whether
// or not the value closes the block it opens. `narrowed exact_class` is the two-by-two of the
// stored version markdown's class against the exact narrowed class over every state of each
// request the fold classes exactly, with the dangerous cell - an exactly classed state flagged
// whose markdown is not - posted apart; and `narrowed current trees` is the class of every
// edited document's state today, with the agent edits of a flagged document and their share of
// the window's own.
//
// The `folded labels` lines are the bracket of R1's first case, two labels the parser reads as
// one, which marks no block of the seventh case: its low share is the requests a reading
// proved folded and its high share adds every request no reading can decide, counted by its
// reason. A state the fold read
// as a tree, and one read only as markdown the render of its own parse gives back, are
// decided by the labels the blocks of that render define; a markdown state that render
// changes, a state a reading refused and a request with no state at all are not. Its own
// `current trees` line is the same reading of each edited document's state today.
//
// One `route` line per agent edit route with a line in the window and one `status` line per
// status those lines hold, both over the window's edit lines alone, each in the order the route
// table and the statuses ascend. `request lines` counts every line whose `msg` is `dispatch:
// request` by whether it is an edit line, so its `other` holds the writes the command keeps only
// an `elapsed_ms` of and every other route's requests. `other_routes` counts, of those, the
// `POST` lines of another route ending in `/edits`, which are no edit lines and of which the
// command reads nothing but their route, so every one read is counted, inside the window or
// outside it. A request uncertain for more than one
// reason counts under the first of its reasons in the order the `uncertain` line names them, and
// `unknown_state` is a state the command cannot flag: one read back from a version's markdown
// and one no fold reaches. `longest edit line` is the longest `elapsed_ms` of the window's edit
// lines. Each share is written to two decimals, F over A for the low one and F plus U over A for
// the high. The verdict reads the narrowed shares: `pass` where the high share is at most 10%
// and so is the share by the documents' current stored trees, `fail` where the low share or
// that current-trees share is above 10%, and `inconclusive` otherwise and wherever a write
// line read ran longer than 10 minutes. The exit status is 0 for `pass`, 1 for `fail`, 3 for `inconclusive` and 2 where the
// command could not run. The `current trees` line counts each edited document's state today by
// the writer rule, one count per document, and its share is per agent edit: each request under
// the class of its own document's tree (Verification document v37's `c-edit-cost`).
//
// The `--print-filter` mode prints the `gcloud logging read` filter of the same window and
// nothing else, and reads no line at all. The `--tally` mode reads the `dispatch: agent edit`
// lines instead, and its own output is beside its test, in agent_edit_tally_test.go.
//
// The rows seed their documents as the guard tests of the plan's section 9 seed theirs: a tree
// written into the room's stored base through pmdoc.Update, which is how a document holding text
// the base's read-back would refuse comes to stand in the store, and the markdown the renderer
// writes for it as version 1. Each is then edited in another block through the API's edits route,
// in this process, against the same test database (routerFor, this package's in-process router,
// which cmd/dispatch's other router tests use), and each edit's line is built from that request's
// own times. A row whose shape no request of this test can make - a browser's commit, a
// settlement's version, an upload that commits after the request, a status the route does not
// answer, a line outside the window - is written as the rows the command reads: the stored
// update a room's flush writes, the version a settlement writes, and the line the access log
// would have written, built from the plain document's own request.
func TestAgentEditShareCountsAndSharesTheFlaggedEdits(t *testing.T) {
	// Not parallel: a run points the process's own stdin at the lines the command reads.
	ctx := context.Background()
	database := storetest.Open(t)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	seedEditCostIssue(t, ctx, database)

	// The window opens two minutes before the test and runs a day: every request the test makes
	// lies inside it, and a line across either end still has the documents' stored history
	// between its boundaries.
	from := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	const hours = 24
	to := from.Add(hours * time.Hour)

	documents := editCostDocuments()
	rooms := make(map[string]*storedRoom, len(documents))
	for name, document := range documents {
		id, room := seedEditCostDocument(t, ctx, database, document)
		document.id, rooms[name] = id, room
		documents[name] = document
	}
	id := func(name string) string { return documents[name].id }
	marker := func(name string) string { return documents[name].marker }
	editPath := func(name string) string { return "/api/v1/artifacts/" + id(name) + "/edits" }

	// The lines the run reads, in the order the log holds them, and the window's edit lines
	// among them, whose longest elapsed_ms the output names.
	var lines []string
	var windowEdits []requestLine
	keep := func(line requestLine, windowEdit bool) {
		lines = append(lines, line.text(t))
		if windowEdit {
			windowEdits = append(windowEdits, line)
		}
	}
	// Every edit this test drives, with the status its request answered: each row below counts
	// its request as an agent edit, which a status other than 200 would not be.
	type answeredEdit struct {
		name   string
		status int
	}
	var answered []answeredEdit
	request := func(name, route, path string, ops ...map[string]any) requestLine {
		t.Helper()
		status, began, ended := editThroughTheRoute(t, router, path, ops...)
		answered = append(answered, answeredEdit{name, status})
		return requestLine{
			at: ended, elapsed: ended.Sub(began), method: http.MethodPost,
			route: route, path: path, callerKind: accesslog.KindSession, caller: editCostSession, status: status,
		}
	}
	const (
		idRoute   = "/api/v1/artifacts/{id}/edits"
		slugRoute = "/api/v1/issues/{key}/artifacts/{slug}/edits"
		edited    = "the block as the edit leaves it"
	)
	replace := func(find, with string) map[string]any {
		return map[string]any{"op": "replace", "find": find, "with": with}
	}
	noOp := func(name string) map[string]any { return replace(marker(name), marker(name)) }

	// A no-op edit of a flagged document, which writes no version: the states before and after
	// it are the same flagged document, so it counts as flagged. It runs before that document's
	// own edit, while the marker it finds still stands.
	versionsBeforeTheNoOp := editCostVersions(t, ctx, database, id("html"))
	keep(request("the no-op edit of a flagged document", idRoute, editPath("html"), noOp("html")), true)
	versionsAfterTheNoOp := editCostVersions(t, ctx, database, id("html"))

	// The plain document's edit, which is not flagged, and the edit of each document holding
	// text a writer the seventh case of R1 names wrote, each of them flagged.
	plainLine := request("plain", idRoute, editPath("plain"), replace(marker("plain"), edited))
	keep(plainLine, true)
	for _, name := range editCostFlaggedDocuments {
		keep(request(name, idRoute, editPath(name), replace(marker(name), edited)), true)
	}

	// Removing a seeded misread commits a flagged-to-clean transition. An edit cannot create
	// this inline html node, since a write that introduces a misread is refused.
	versionsBeforeTheDeletion := editCostVersions(t, ctx, database, id("states-differ"))
	keep(request("states-differ", idRoute, editPath("states-differ"),
		map[string]any{"op": "delete", "block": documents["states-differ"].tree.Children[1].ID()}), true)
	versionsAfterTheDeletion := editCostVersions(t, ctx, database, id("states-differ"))

	// Mid-line tags read back: this separate insert is a clean control at the narrowed flag.
	spanLine := request("span-control", idRoute, editPath("span-control"),
		replace(marker("span-control"), edited),
		map[string]any{"op": "insert", "after": "end", "markdown": "A line holding <span>x</span>.\n"})
	keep(spanLine, true)

	// A no-op edit of a plain document while a browser commit adding an inline html node waits
	// in the room, versioned a settle delay later: the first version after the request is
	// flagged, and the request's own classes differ.
	waiting := documents["browser-waiting"]
	keep(request("browser-waiting", idRoute, editPath("browser-waiting"), noOp("browser-waiting")), true)
	rooms["browser-waiting"].commit(t, ctx, database, waiting.id, waiting.after, byTheStoresClock)
	appendEditCostVersion(t, ctx, database, waiting.id, waiting.after, editCostCursor(t, ctx, database, waiting.id), byTheStoresClock, false)

	// A browser commit that adds an inline html node, a no-op edit while it stands, and a
	// browser commit that removes it before the one settlement: both boundaries are plain and a
	// stored state between them is flagged.
	masked := documents["masked-browser"]
	rooms["masked-browser"].commit(t, ctx, database, masked.id, masked.after, byTheStoresClock)
	keep(request("masked-browser", idRoute, editPath("masked-browser"), noOp("masked-browser")), true)
	rooms["masked-browser"].commit(t, ctx, database, masked.id, masked.tree, byTheStoresClock)
	appendEditCostVersion(t, ctx, database, masked.id, masked.tree, editCostCursor(t, ctx, database, masked.id), byTheStoresClock, false)

	// An upload of plain text over a flagged document that begins before the widened span and
	// commits after it, with a no-op edit in between and a later plain version: the before
	// boundary reaches back past the upload's start, where the document was flagged.
	upload := documents["upload-across"]
	keep(request("upload-across", idRoute, editPath("upload-across"), noOp("upload-across")), true)
	rooms["upload-across"].commit(t, ctx, database, upload.id, upload.after, byTheStoresClock)
	appendEditCostVersion(t, ctx, database, upload.id, upload.after, editCostCursor(t, ctx, database, upload.id), byTheStoresClock, false)

	// A no-op edit on one process that sees a browser change adding an inline html node, a named
	// version written on another process at the older cursor before the change is stored, and
	// the change stored after it within 15 minutes: a stored state up to the after boundary is
	// flagged.
	late := documents["late-stored"]
	cursorBeforeTheChange := editCostCursor(t, ctx, database, late.id)
	keep(request("late-stored", idRoute, editPath("late-stored"), noOp("late-stored")), true)
	appendEditCostVersion(t, ctx, database, late.id, late.tree, cursorBeforeTheChange, byTheStoresClock, true)
	storedLate := time.Now().UTC().Add(time.Minute)
	rooms["late-stored"].commit(t, ctx, database, late.id, late.after, storedLate)

	// The slug route, whose request's document is unknown whatever it resolves to: the route
	// tries the slug first and falls back to a filename, and a rename changes a filename and
	// keeps the slug.
	keep(request("slug", slugRoute, editCostSlugPath(documents["slug"].slug), replace(marker("slug"), edited)), true)

	// The lines no request of this test makes, each built from the plain document's line: its
	// path, its times and its elapsed, with the one field its row is about changed.
	at := func(after time.Duration) time.Time { return plainLine.at.Add(after) }
	like := func(change func(*requestLine)) requestLine {
		line := plainLine
		change(&line)
		return line
	}
	// The four documents whose updates a compaction folded past the request's range: no fold
	// reaches the version the before boundary reads, so what the request saw cannot be flagged.
	for index, name := range editCostCompactedDocuments {
		keep(like(func(line *requestLine) {
			line.path, line.at = editPath(name), at(time.Duration(index+1)*time.Second)
		}), true)
	}
	// A document the store holds no state of.
	keep(like(func(line *requestLine) { line.path, line.at = editPath("no-state"), at(5*time.Second) }), true)
	// A caller that is no agent session: a person's call, and a personal token's.
	keep(like(func(line *requestLine) {
		line.callerKind, line.caller, line.at = accesslog.KindUser, "alice@example.com", at(6*time.Second)
	}), true)
	keep(like(func(line *requestLine) {
		line.callerKind, line.caller, line.at = accesslog.KindToken, "alice@example.com", at(7*time.Second)
	}), true)
	// An anchor-only edit without a summary whose COMMIT failed, which answers a server error
	// with no version written, and a line whose client closed before the answer: neither
	// outcome is proved or disproved by the versions its span holds.
	keep(like(func(line *requestLine) {
		line.status, line.at = http.StatusInternalServerError, at(8*time.Second)
	}), true)
	keep(like(func(line *requestLine) {
		line.status, line.at = accesslog.StatusClientClosed, at(9*time.Second)
	}), true)
	// A 409 whose span holds a durable version of its document by its caller, the agent session
	// whose edit above wrote it: a refusal rolls back, so this is no agent edit.
	keep(like(func(line *requestLine) { line.status, line.at = http.StatusConflict, at(10*time.Second) }), true)
	// A request across each end of the window counts; one whose span ends before the window and
	// one whose span starts after it do not.
	keep(like(func(line *requestLine) { line.at, line.elapsed = from.Add(time.Second), 30*time.Second }), true)
	keep(like(func(line *requestLine) { line.at, line.elapsed = to.Add(30*time.Second), time.Minute }), true)
	keep(like(func(line *requestLine) { line.at = from.Add(-5 * time.Minute) }), false)
	keep(like(func(line *requestLine) { line.at, line.elapsed = to.Add(5*time.Minute), time.Second }), false)
	// The other slug-route lines: one resolved by a filename that changed hands after the
	// request, one whose slug another document took after it, and one that resolves to nothing.
	for index, reference := range []string{"moved.md", "taken-slug", "no-such-document"} {
		keep(like(func(line *requestLine) {
			line.route, line.path = slugRoute, editCostSlugPath(reference)
			line.at = at(time.Duration(index+11) * time.Second)
		}), true)
	}
	// The filename and the slug the two lines above named change hands once the requests are
	// over, so neither of today's rows shows the document its request resolved.
	renameEditCostArtifact(t, ctx, database, documents["filename-moved"].id, "moved-away.md")
	renameEditCostArtifact(t, ctx, database, documents["slug-taken"].id, "taken-elsewhere.md")
	seedEditCostArtifact(t, ctx, database, "filename-taker", "moved.md")
	seedEditCostArtifact(t, ctx, database, "taken-slug", "taken-taker.md")

	// A POST of another route, a POST of another route ending in `/edits` - a route no build of
	// this tree mounts, which the command counts by its route and reads no document of - a write
	// that is no edit, the shape a PUT line of production has, which the command keeps only the
	// elapsed_ms of, and a line of another message.
	keep(like(func(line *requestLine) {
		line.route, line.path = "/api/v1/issues/{key}/comments", "/api/v1/issues/"+editCostIssue+"/comments"
		line.at = at(20 * time.Second)
	}), false)
	keep(like(func(line *requestLine) {
		line.route = "/api/v2/issues/{key}/artifacts/{slug}/edits"
		line.path = "/api/v2/issues/" + editCostIssue + "/artifacts/a-document/edits"
		line.at = at(23 * time.Second)
	}), false)
	writeLine := requestLine{
		at: at(21 * time.Second), elapsed: 1234 * time.Millisecond, method: http.MethodPut,
		route: "/api/v1/artifacts/{id}", path: "/api/v1/artifacts/" + id("plain"),
		callerKind: accesslog.KindUser, caller: "alice@example.com", status: http.StatusOK,
	}
	keep(writeLine, false)
	lines = append(lines, otherMessageLine(t, at(22*time.Second)))

	code, out := runAgentEditShare(t, env, strings.Join(lines, "\n")+"\n",
		"--from", from.Format(time.RFC3339), "--hours", fmt.Sprint(hours))
	// The first assertion: the subcommand's exit status. The base knows no `agent-edit-share`
	// and answers 2 with its unknown-subcommand message, which is the failure the verification
	// Job's outcome list holds for this test.
	if code != 1 {
		failAsExpectedAtBase(t, editCostCheck, "TestAgentEditShareCountsAndSharesTheFlaggedEdits/the counted line set's exit status",
			"the run over %d lines exited %d, want 1, the status of the verdict `fail` its shares give:\n%s", len(lines), code, out)
	}
	for _, edit := range answered {
		if edit.status != http.StatusOK {
			t.Fatalf("the edit of the %s document answered %d, want 200: the row below counts its request as an agent edit", edit.name, edit.status)
		}
	}
	if versionsAfterTheNoOp != versionsBeforeTheNoOp {
		t.Errorf("the no-op edit of the flagged document wrote %d version(s), and its row reads the states before and after a request that writes none",
			versionsAfterTheNoOp-versionsBeforeTheNoOp)
	}
	if versionsAfterTheDeletion != versionsBeforeTheDeletion+1 {
		t.Errorf("deleting the misread wrote %d version(s), want one committed version",
			versionsAfterTheDeletion-versionsBeforeTheDeletion)
	}
	// The narrowed flag of each boundary state. The states are read through docs.TreesAtVersions
	// and classed by agentEditNarrowedFlag, which the base does not hold, so that read stands in
	// agent_edit_share_narrowed_test.go, a file the Job does not copy onto the base tree and whose
	// init sets agentEditShareNarrowedStates. The base's run has already failed on its exit
	// status above.
	if agentEditShareNarrowedStates == nil {
		t.Fatal("no narrowed boundary-state reader is linked into this test binary: agent_edit_share_narrowed_test.go sets it")
	}
	for name, want := range map[string]struct{ before, after bool }{
		"states-differ": {before: true, after: false},
		"span-control":  {before: false, after: false},
	} {
		var before, after int64
		if err := database.Pool.QueryRow(ctx, `
			select min(doc_update_version), max(doc_update_version) from artifact_versions where artifact_id = $1
		`, id(name)).Scan(&before, &after); err != nil {
			t.Fatalf("read the %s request's version cursors: %v", name, err)
		}
		states, err := agentEditShareNarrowedStates(ctx, database, id(name), []int64{before, after})
		if err != nil {
			t.Fatalf("read the %s request's boundary trees: %v", name, err)
		}
		for at, boundary := range []struct {
			name string
			want bool
		}{{"before", want.before}, {"after", want.after}} {
			flag := states[at]
			if !flag.known || flag.flagged != boundary.want {
				t.Errorf("%s %s state: known=%t flagged=%t, want known and flagged=%t",
					name, boundary.name, flag.known, flag.flagged, boundary.want)
			}
		}
	}

	longest := time.Duration(0)
	for _, line := range windowEdits {
		longest = max(longest, line.elapsed)
	}
	for _, want := range []string{
		fmt.Sprintf("agent-edit-share: window from=%s to=%s hours=%d", from.Format(time.RFC3339), to.Format(time.RFC3339), hours),
		"agent-edit-share: lines read=36 requests=35 other=1",
		"agent-edit-share: request lines edits=32 other=3",
		"agent-edit-share: edit lines in_window=30 outside_window=2 other_routes=1",
		"agent-edit-share: route /api/v1/artifacts/{id}/edits lines=26",
		"agent-edit-share: route /api/v1/issues/{key}/artifacts/{slug}/edits lines=4",
		"agent-edit-share: status 200 lines=27",
		"agent-edit-share: status 409 lines=1",
		"agent-edit-share: status 499 lines=1",
		"agent-edit-share: status 500 lines=1",
		// The 409 is no agent edit, so 29 of the window's 30 edit lines are: the six flagged
		// documents' edits and the no-op edit of one of them are flagged, the plain document's
		// edit and the two lines across the window's ends are not, and nineteen are uncertain.
		// The separate span insert adds a broad transition, but no narrowed transition.
		"agent-edit-share: agent edits=29 flagged=7 not_flagged=3 uncertain=19",
		// The `compacted-language` document's states differ under the rule of `c-edit-cost`
		// (Verification document v30): a state the command reads only as its stored version's
		// markdown is classified by the layout's flag on that markdown's parse, and that
		// document's live code block holds the language " ~note", which the fold does not flag
		// while the parse of its version's markdown, whose leading space the parse trims, is
		// flagged. So it counts under states_differ and not under unknown_state, where it
		// counted while such a state had no class at all. The other three compacted documents
		// stay under unknown_state: this run's table holds a state an exact class flags that
		// its markdown calls not flagged, so a markdown class of not flagged counts as flagged
		// for the high share.
		"agent-edit-share: uncertain states_differ=7 unknown_state=3 no_state=1 caller_kind=2 non_200=2 reference=4",
		// 7 of 29 flagged, and 26 of 29 flagged or uncertain.
		"agent-edit-share: share low=0.24 high=0.90",
		"agent-edit-share: cause \"verbatim text\" flagged=7",
		// Eighteen documents took an id route, and each of the four slug-route requests is a
		// document the command cannot name; six of the eighteen are flagged and twelve more
		// are uncertain.
		"agent-edit-share: documents edited low=18 high=22",
		"agent-edit-share: flagged documents low=6 high=22",
		// The share by the documents' current stored trees, per agent edit: twelve of the
		// eighteen documents hold a writer today, and thirteen of the 29 agent edits are of
		// one of them, since the `html` document took two. The document the store holds no
		// state of stands under no_state (Verification document v37's `c-edit-cost`).
		"agent-edit-share: current trees documents=18 flagged=12 not_flagged=5 no_state=1 refused=0 flagged_edits=13 share=0.45",
		fmt.Sprintf("agent-edit-share: longest edit line elapsed_ms=%d", longest.Milliseconds()),
		"agent-edit-share: verdict fail",
		"agent-edit-share: residue a write transaction open longer than 10 minutes 10 seconds whose request's line ran no longer than 10 minutes",
		"agent-edit-share: residue a settlement, which is no request and writes no line of its own",
		"agent-edit-share: residue an update a room held unstored longer than 15 minutes after the request that saw it",
		"agent-edit-share: residue a change one process saw that another process's stored change masked before it was stored",
	} {
		requireOutputLine(t, out, want)
	}

	// The narrowed verdict counts seven flagged requests: the no-op and edit of `html`,
	// and the five other flagged documents' edits. The code language "~`" does not read back,
	// while the separate "~note" row below does. The deletion of inline html `~~~` leaves
	// one flagged and one clean state, so it remains under states_differ; the separate
	// mid-line <span> insert is clean at both states. Four requests are not flagged and
	// eighteen are uncertain, six because their states differ.
	//
	// The two new span-control states make 31 exact states. Twenty are flagged, including
	// both code-language states and the deletion's before state. Three states are read only
	// as markdown, one flagged and unstamped, and one is refused. The exact-class table
	// holds two flagged states whose markdown is flagged, twelve in the dangerous cell and
	// seven agreeing clean states. Eleven current documents are flagged, accounting for
	// twelve of the 29 requests. The two markdown states whose parse changes only unmarked
	// blocks remain uncertain: compacted-html and compacted-front-matter.
	//
	// No state of the window holds two labels the parser reads as one. The requests the
	// bracket cannot decide are the three compacted documents whose markdown its render
	// changes, the compacted one whose markdown the parse refuses, the document the store
	// holds no state of and the four slug-route lines, whose document the command cannot
	// name: nine of the 29, which puts the high share above 1%.
	for _, want := range []string{
		"agent-edit-share: narrowed agent edits=29 flagged=7 not_flagged=4 uncertain=18",
		"agent-edit-share: narrowed uncertain states_differ=6 unknown_state=3 no_state=1 caller_kind=2 non_200=2 reference=4",
		"agent-edit-share: narrowed share low=0.24 high=0.86",
		"agent-edit-share: narrowed flagged documents low=6 high=21",
		"agent-edit-share: narrowed states exact=31 exact_flagged=20 markdown=3 markdown_flagged=1 unread=1",
		"agent-edit-share: narrowed states other_renderer flagged=1",
		"agent-edit-share: narrowed states markdown unmarked_change=2",
		// The `compacted-refused` document's inline html `<!--` opens a block of HTML of kind
		// 2, which no blank line ends: its one flagged state holds that start, and no other
		// flagged state of the window holds one, since `~~~` and `<span>` open none.
		"agent-edit-share: narrowed states flagged inline_html block_start kind_1=0 kind_2=1 kind_3=0 kind_5=0 sum=1 kind_4=0",
		"agent-edit-share: narrowed exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=12 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=7",
		"agent-edit-share: narrowed exact_class no_markdown=0 refused=0 dangerous=12",
		"agent-edit-share: narrowed current trees documents=18 flagged=11 not_flagged=6 no_state=1 refused=0 flagged_edits=12 share=0.41",
		"agent-edit-share: folded labels requests low=0 high=9 share low=0.00 high=0.31",
		"agent-edit-share: folded labels documents low=0 high=9",
		"agent-edit-share: folded labels undecided markdown_changed=3 no_state=5 refused=1",
		"agent-edit-share: folded labels current trees documents=18 folded=0 unfolded=17 no_state=1 refused=0 folded_edits=0 share=0.00",
		"agent-edit-share: folded labels above the bound high=0.31: the counts go to the architect before R1's narrowed words go up",
	} {
		requireOutputLine(t, out, want)
	}
	if !strings.Contains(out, "agent-edit-share: residue settlement duration: ") {
		t.Errorf("the output holds no settlement-duration residue line:\n%s", out)
	}

	// No line of the output holds a document's text, a path, an id or a caller.
	for name, document := range documents {
		if strings.Contains(out, document.marker) {
			t.Errorf("the output holds the %s document's marker %q, which is its text:\n%s", name, document.marker, out)
		}
		if strings.Contains(out, document.id) {
			t.Errorf("the output holds the %s document's id %s:\n%s", name, document.id, out)
		}
	}
	for _, secret := range []string{editCostSession, "alice@example.com", editCostSlugPath(documents["slug"].slug), editPath("plain")} {
		if strings.Contains(out, secret) {
			t.Errorf("the output holds %q, which is a path or a caller:\n%s", secret, out)
		}
	}

	// The verdict and its exit status on the other line sets. A day whose high share is at most
	// 10% passes; the same day is inconclusive once a write line that is not an edit line, or an
	// edit line, ran longer than 10 minutes, and so is a day one slug-route line moves the high
	// share past 10% with the low share below it. The counted set above is the `fail` row.
	run := func(what string, set []string, want int, holds ...string) {
		t.Helper()
		code, out := runAgentEditShare(t, env, strings.Join(set, "\n")+"\n",
			"--from", from.Format(time.RFC3339), "--hours", fmt.Sprint(hours))
		if code != want {
			t.Errorf("%s exited %d, want %d:\n%s", what, code, want, out)
			return
		}
		for _, line := range holds {
			requireOutputLine(t, out, line)
		}
	}
	withoutSpan := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return line == spanLine.text(t) })
	run("the same requests without the clean span insert", withoutSpan, 1,
		"agent-edit-share: agent edits=28 flagged=7 not_flagged=3 uncertain=18",
		"agent-edit-share: uncertain states_differ=6 unknown_state=3 no_state=1 caller_kind=2 non_200=2 reference=4",
		"agent-edit-share: narrowed agent edits=28 flagged=7 not_flagged=3 uncertain=18",
		"agent-edit-share: narrowed uncertain states_differ=6 unknown_state=3 no_state=1 caller_kind=2 non_200=2 reference=4",
		"agent-edit-share: verdict fail")
	plainCopies := func(count int) []string {
		set := make([]string, 0, count+1)
		for i := range count {
			set = append(set, like(func(line *requestLine) { line.at = at(time.Duration(i+30) * time.Second) }).text(t))
		}
		return set
	}
	flaggedLine := windowEdits[slices.IndexFunc(windowEdits, func(line requestLine) bool {
		return line.path == editPath("html")
	})]
	passing := append(plainCopies(19), flaggedLine.text(t))
	run("a day of 20 agent edits, one of them flagged", passing, 0,
		"agent-edit-share: share low=0.05 high=0.05",
		"agent-edit-share: narrowed share low=0.05 high=0.05", "agent-edit-share: verdict pass")

	longWrite := writeLine
	longWrite.elapsed = 10*time.Minute + time.Millisecond
	run("the same day with a write line that is no edit line and ran past 10 minutes",
		append(slices.Clone(passing), longWrite.text(t)), 3, "agent-edit-share: verdict inconclusive")

	longEdit := like(func(line *requestLine) { line.at, line.elapsed = at(time.Minute), 10*time.Minute+time.Millisecond })
	run("the same day with an edit line that ran past 10 minutes",
		append(slices.Clone(passing), longEdit.text(t)), 3, "agent-edit-share: verdict inconclusive")

	unresolved := like(func(line *requestLine) {
		line.route, line.path, line.at = slugRoute, editCostSlugPath("no-such-document"), at(2*time.Minute)
	})
	run("a day of nine agent edits whose one slug-route line moves the high share past 10%",
		append(plainCopies(8), unresolved.text(t)), 3,
		"agent-edit-share: share low=0.00 high=0.11",
		"agent-edit-share: narrowed share low=0.00 high=0.11", "agent-edit-share: verdict inconclusive")

	run("one id-route success and one slug-route success",
		append(plainCopies(1), unresolved.text(t)), 3, "agent-edit-share: documents edited low=1 high=2")

	// Each narrowed rule has a request of its own, so an aggregate count cannot hide a
	// misclassified state. The compacted row has only markdown at its older cursor.
	for _, row := range []struct {
		name      string
		block     *pmdoc.Node
		compacted bool
		want      string
		code      int
		extra     []string
	}{
		{
			name:  "mid-line-span",
			block: editCostParagraph(editCostText("Before "), editCostHTML("<span>"), editCostText(" after.")),
			want:  "agent-edit-share: narrowed agent edits=1 flagged=0 not_flagged=1 uncertain=0",
		},
		{
			name:  "code-language-reads-back",
			block: editCostCodeBlock("~note", "code"),
			want:  "agent-edit-share: narrowed agent edits=1 flagged=0 not_flagged=1 uncertain=0",
			extra: []string{"agent-edit-share: agent edits=1 flagged=1 not_flagged=0 uncertain=0"},
		},
		{
			name:  "inline-fence",
			block: editCostParagraph(editCostHTML("~~~")),
			want:  "agent-edit-share: narrowed agent edits=1 flagged=1 not_flagged=0 uncertain=0",
			code:  1,
		},
		{
			name: "markdown-longer-fence", block: editCostCodeBlock("~`", "code"), compacted: true,
			want:  "agent-edit-share: narrowed agent edits=1 flagged=1 not_flagged=0 uncertain=0",
			code:  1,
			extra: []string{"agent-edit-share: narrowed states exact=1 exact_flagged=1 markdown=1 markdown_flagged=1 unread=0"},
		},
		{
			name:  "disagreement",
			block: editCostCodeBlock(" ~note", "code"),
			want:  "agent-edit-share: narrowed agent edits=1 flagged=0 not_flagged=1 uncertain=0",
			extra: []string{"agent-edit-share: narrowed exact_class flagged_markdown_flagged=0 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=1 not_flagged_markdown_not_flagged=0"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := editCostDocument{
				slug: "narrowed-" + row.name, name: "narrowed-" + row.name + ".md",
				marker: "EDITCOSTNARROWED", compacted: row.compacted, versionAgo: 30 * time.Minute,
				tree: editCostDoc(row.block, editCostEdited("EDITCOSTNARROWED")),
			}
			artifactID, _ := seedEditCostDocument(t, ctx, database, document)
			line := like(func(line *requestLine) {
				line.path, line.at = "/api/v1/artifacts/"+artifactID+"/edits", at(time.Minute)
			})
			code, out := runAgentEditShare(t, env, line.text(t)+"\n", "--from", from.Format(time.RFC3339), "--hours", fmt.Sprint(hours))
			if code != row.code {
				t.Fatalf("the %s entrypoint exited %d, want %d:\n%s", row.name, code, row.code, out)
			}
			verdict := "pass"
			if row.code == 1 {
				verdict = "fail"
			}
			requireOutputLine(t, out, "agent-edit-share: verdict "+verdict)
			requireOutputLine(t, out, row.want)
			for _, want := range row.extra {
				requireOutputLine(t, out, want)
			}
		})
	}
}

// agentEditShareNarrowedStates reads artifactID's stored trees at cursors and classes each by the
// narrowed flag. Only the head holds that read and that flag (docs.TreesAtVersions,
// agentEditNarrowedFlag), so agent_edit_share_narrowed_test.go, which the Job copies onto no base
// tree, sets it; at the base it is nil.
var agentEditShareNarrowedStates func(ctx context.Context, database *store.Store, artifactID string, cursors []int64) ([]agentEditShareNarrowedState, error)

// agentEditShareNarrowedState is one boundary state's narrowed class: whether the flag knows the
// state, and whether it flags it.
type agentEditShareNarrowedState struct{ known, flagged bool }

// The filter `--print-filter` prints runs from 15 minutes before the window to 15 minutes after
// it, the bound a keyed write's line can lie outside the window by, and selects the `dispatch:
// request` lines of the writes of Dispatch's own container alone. The call of the plan's section
// 18 pipes it into `gcloud logging read`, so the bounds have one source, which this test holds.
func TestAgentEditSharePrintsItsFilter(t *testing.T) {
	// Not parallel: a run points the process's own stdin at the lines the command reads.
	const (
		from = "2026-11-30T04:00:00Z"
		// The lines the command keeps none of: the filter's range is the only reader of its
		// input, and --print-filter reads no line at all.
		outside = "2026-11-29T00:00:00Z"
	)
	code, out := runAgentEditShare(t, nil, "a line no filter run reads\n", "--print-filter", "--from", from, "--hours", "24")
	if code != 0 {
		failAsExpectedAtBase(t, editCostCheck, "TestAgentEditSharePrintsItsFilter/the filter's exit status",
			"--print-filter exited %d, want 0:\n%s", code, out)
	}
	filter := strings.TrimRight(out, "\n")
	if strings.Contains(filter, "\n") {
		t.Fatalf("--print-filter wrote more than the filter:\n%s", out)
	}
	for _, want := range []string{
		`resource.type="k8s_container"`,
		`resource.labels.namespace_name="dispatch"`,
		`resource.labels.container_name="envoy-dispatch"`,
		`msg=\"dispatch: request\"`,
		`timestamp>="2026-11-30T03:45:00Z"`,
		`timestamp<"2026-12-01T04:15:00Z"`,
	} {
		if !strings.Contains(filter, want) {
			t.Errorf("the filter holds no %s:\n%s", want, filter)
		}
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if !strings.Contains(filter, "method="+method) {
			t.Errorf("the filter selects no %s line:\n%s", method, filter)
		}
	}
	for _, term := range []string{"method=GET", "method=HEAD", "method=OPTIONS", outside} {
		if strings.Contains(filter, term) {
			t.Errorf("the filter holds %s, so it selects more than the window's writes:\n%s", term, filter)
		}
	}
	if strings.Count(filter, "timestamp>=") != 1 || strings.Count(filter, "timestamp<") != 1 {
		t.Errorf("the filter does not bound its range once at each end:\n%s", filter)
	}
}

// editCostIssue is the issue the rows' documents belong to, and editCostProject its project.
const (
	editCostProject = "EDIT"
	editCostIssue   = "EDIT-1"
	// editCostSession is the agent session whose bearer drives each edit, as the line's caller.
	editCostSession = "ses_edit_cost_0123456789"
)

// editCostFlaggedDocuments are the documents holding text a writer the seventh case of R1 names
// wrote, one for each writer.
var editCostFlaggedDocuments = []string{"html", "later-front-matter", "first-front-matter", "code-language", "link-title", "code-span"}

// editCostCompactedDocuments are the documents a compaction folded past the request's range, the
// four shapes the plan's section 18 names: an inline html node, a front-matter node that is not
// first, an inline `<!--` whose rendering pmdoc refuses, and a code block whose language is
// " ~note", a flag the reparse adds where the live tree holds none.
var editCostCompactedDocuments = []string{"compacted-html", "compacted-front-matter", "compacted-refused", "compacted-language"}

// editCostDocument is one document a row of the share reads: the tree seeded into its room, the
// marker word its text carries, which no output line may hold, and how the store holds it.
type editCostDocument struct {
	slug string
	// name is the document's filename, which a slug route's reference can resolve by.
	name string
	// marker is the word the document's last block carries and the edit replaces.
	marker string
	// tree is the document seeded as the room's stored base, written through pmdoc.Update: a
	// document holding text the renderer writes as it stands never comes back from its own
	// markdown, so it is seeded as a tree and not parsed.
	tree *pmdoc.Node
	// after is the document a commit of the row's own writes over tree: a browser's change, or
	// an upload's.
	after *pmdoc.Node
	// compacted seeds the document as a compaction left it: the stored base is the update
	// version 2 the fold was written to, and the version below it is gone, so that version's
	// state comes back from its markdown and its flag is unknown.
	compacted bool
	// versionAgo dates version 1 that far back, so it is the version the before boundary reads
	// (the span's start less 10 minutes 10 seconds).
	versionAgo time.Duration
	// stateless seeds the artifact alone, with no stored update and no version, so the request
	// has no state to read.
	stateless bool
	id        string
}

// editCostDocuments are the rows' documents. The shapes holding text the seventh case of R1
// names are the verbatim shapes of the plan's section 9 (pmdoc's verbatimShapes), each with the
// block the edit changes after it.
func editCostDocuments() map[string]editCostDocument {
	plain := func(marker string) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("A document of plain text.")), editCostEdited(marker))
	}
	withHTML := func(marker string) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("A document of plain text.")), editCostEdited(marker),
			editCostParagraph(editCostHTML("<span>x</span>")))
	}
	link := func(title, marker string) *pmdoc.Node {
		return editCostDoc(editCostParagraph(
			editCostText("Before "),
			editCostText("the link", pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://example.com"), Title: pmdoc.Some(title)}}}),
			editCostText(" after."),
		), editCostEdited(marker))
	}
	documents := map[string]editCostDocument{
		"plain":        {marker: "EDITCOSTPLAIN", tree: plain("EDITCOSTPLAIN")},
		"span-control": {marker: "EDITCOSTSPANCONTROL", tree: plain("EDITCOSTSPANCONTROL")},
		"states-differ": {marker: "EDITCOSTDIFFER",
			tree: editCostDoc(editCostParagraph(editCostText("Before the misread.")),
				editCostParagraph(editCostHTML("~~~")), editCostEdited("EDITCOSTDIFFER"))},
		"html": {marker: "EDITCOSTHTML",
			tree: editCostDoc(editCostParagraph(editCostHTML("~~~")), editCostEdited("EDITCOSTHTML"))},
		"later-front-matter": {marker: "EDITCOSTLATERFRONT",
			tree: editCostDoc(editCostParagraph(editCostText("Intro.")), editCostFrontmatter("---\n~~~\n---"), editCostEdited("EDITCOSTLATERFRONT"))},
		"first-front-matter": {marker: "EDITCOSTFIRSTFRONT",
			tree: editCostDoc(editCostFrontmatter("---\nx"), editCostEdited("EDITCOSTFIRSTFRONT"), &pmdoc.Node{Type: "hr"}, editCostParagraph(editCostText("Last.")))},
		"code-language": {marker: "EDITCOSTLANGUAGE",
			tree: editCostDoc(editCostCodeBlock("~`", "x := 1"), editCostEdited("EDITCOSTLANGUAGE"))},
		"link-title": {marker: "EDITCOSTTITLE", tree: link("a\n~~~\nb", "EDITCOSTTITLE")},
		"code-span": {marker: "EDITCOSTSPAN",
			tree: editCostDoc(editCostParagraph(editCostText("a\n~~~\nb", pmdoc.Mark{Type: "inlineCode"})), editCostEdited("EDITCOSTSPAN"))},
		// The browser commit this one's room holds at the request is stored after it, and the
		// version carrying it is written a settle delay later.
		"browser-waiting": {marker: "EDITCOSTWAITING", tree: plain("EDITCOSTWAITING"), after: withHTML("EDITCOSTWAITING"), versionAgo: 30 * time.Minute},
		// The commit that adds the inline html node stands only between two stored commits, so
		// neither boundary shows it.
		"masked-browser": {marker: "EDITCOSTMASKED", tree: plain("EDITCOSTMASKED"), after: withHTML("EDITCOSTMASKED"), versionAgo: 30 * time.Minute},
		// The upload writes plain text over a flagged document, and its version lands after the
		// request its own transaction began before.
		"upload-across": {marker: "EDITCOSTUPLOAD", versionAgo: 30 * time.Minute,
			tree:  editCostDoc(editCostParagraph(editCostHTML("~~~")), editCostEdited("EDITCOSTUPLOAD")),
			after: plain("EDITCOSTUPLOAD")},
		// The browser change this one saw is stored a minute after the request, below the after
		// boundary's margin of 15 minutes.
		"late-stored": {marker: "EDITCOSTLATE", tree: plain("EDITCOSTLATE"), after: withHTML("EDITCOSTLATE")},
		"compacted-html": {marker: "EDITCOSTCOMPACTEDHTML", compacted: true, versionAgo: 30 * time.Minute,
			tree: editCostDoc(editCostParagraph(editCostHTML("~~~")), editCostEdited("EDITCOSTCOMPACTEDHTML"))},
		"compacted-front-matter": {marker: "EDITCOSTCOMPACTEDFRONT", compacted: true, versionAgo: 30 * time.Minute,
			tree: editCostDoc(editCostParagraph(editCostText("Intro.")), editCostFrontmatter("---\n~~~\n---"), editCostEdited("EDITCOSTCOMPACTEDFRONT"))},
		"compacted-refused": {marker: "EDITCOSTCOMPACTEDREFUSED", compacted: true, versionAgo: 30 * time.Minute,
			tree: editCostDoc(editCostParagraph(editCostHTML("<!--")), editCostEdited("EDITCOSTCOMPACTEDREFUSED"))},
		"compacted-language": {marker: "EDITCOSTCOMPACTEDLANGUAGE", compacted: true, versionAgo: 30 * time.Minute,
			tree: editCostDoc(editCostCodeBlock(" ~note", "x := 1"), editCostEdited("EDITCOSTCOMPACTEDLANGUAGE"))},
		"no-state": {marker: "EDITCOSTNOSTATE", tree: plain("EDITCOSTNOSTATE"), stateless: true},
		"slug":     {marker: "EDITCOSTSLUG", tree: plain("EDITCOSTSLUG")},
		// The filename the slug route's second line names, which this document loses after the
		// request, and the filename the third names, which another document's slug takes.
		"filename-moved": {name: "moved.md", marker: "EDITCOSTMOVED", tree: plain("EDITCOSTMOVED")},
		"slug-taken":     {name: "taken-slug", marker: "EDITCOSTTAKEN", tree: plain("EDITCOSTTAKEN")},
	}
	for name, document := range documents {
		document.slug = name
		if document.name == "" {
			document.name = name + ".md"
		}
		documents[name] = document
	}
	return documents
}

// The nodes the rows' documents are built from.
func editCostDoc(blocks ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: blocks}
}

func editCostParagraph(children ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: children}
}

func editCostText(value string, marks ...pmdoc.Mark) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: value, Marks: marks}
}

func editCostFrontmatter(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "frontmatter", Children: []*pmdoc.Node{editCostText(value)}}
}

func editCostHTML(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

func editCostCodeBlock(language string, body string) *pmdoc.Node {
	return &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some(language)}}, Children: []*pmdoc.Node{editCostText(body)}}
}

// editCostFootnoteDefinition is a footnote definition of label holding one paragraph of text,
// which the renderer writes `[^label]: text`: two definitions whose labels differ and fold to
// one key are R1's first case, which the folded-label bracket counts.
func editCostFootnoteDefinition(label, text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "footnote_definition", Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some(label)}},
		Children: []*pmdoc.Node{editCostParagraph(editCostText(text))}}
}

// editCostEdited is the block an edit changes, which carries the document's marker.
func editCostEdited(marker string) *pmdoc.Node {
	return editCostParagraph(editCostText("The block the edit changes, " + marker + "."))
}

// editCostSlugPath is the path a request of the issue slug route takes, for a slug or a filename.
func editCostSlugPath(reference string) string {
	return "/api/v1/issues/" + editCostIssue + "/artifacts/" + reference + "/edits"
}

// seedEditCostIssue seeds the project and the issue the rows' documents belong to.
func seedEditCostIssue(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('` + editCostProject + `', 'Edit cost', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
		 values ('` + editCostIssue + `', '` + editCostProject + `', 1, 'The edit cost measurement', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issue: %v", err)
		}
	}
}

// storedRoom is a document as the test holds it beside the store: the ygo document its stored
// updates fold to, which a commit of the test's own is written from.
type storedRoom struct {
	doc      *crdt.Doc
	fragment *crdt.YXmlFragment
}

// commit writes tree into the room and stores the update it makes as the document's next stored
// update, the row a room's flush writes (docs/flush.go), at storedAt, the store's own clock where
// it is zero. It is how a row writes a commit no request of this test makes: a browser's, or an
// upload's.
func (room *storedRoom) commit(t *testing.T, ctx context.Context, database *store.Store, artifactID string, tree *pmdoc.Node, storedAt time.Time) {
	t.Helper()
	pmdoc.EnsureBlockIDs(tree)
	var written error
	var update []byte
	unsubscribe := room.doc.OnUpdate(func(encoded []byte, _ any) { update = append([]byte(nil), encoded...) })
	room.doc.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, room.fragment, tree) })
	unsubscribe()
	if written != nil || update == nil {
		t.Fatalf("commit into the room of %s: %v", artifactID, written)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at)
		select $1, coalesce(max(version), 0) + 1, $2, true, coalesce($3::timestamptz, now())
		from doc_updates where artifact_id = $1
	`, artifactID, update, editCostTime(storedAt)); err != nil {
		t.Fatalf("store the commit of %s: %v", artifactID, err)
	}
}

// appendEditCostVersion writes the version a settlement writes for tree at cursor, the stored
// update it was rendered from, created at createdAt (the store's own clock where it is zero) and
// named where the version is one a caller named.
func appendEditCostVersion(t *testing.T, ctx context.Context, database *store.Store, artifactID string, tree *pmdoc.Node, cursor int, createdAt time.Time, named bool) {
	t.Helper()
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the version of %s: %v", artifactID, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version, created_at, named, authors)
		select $1, coalesce(max(number), 0) + 1, $2, $3, coalesce($4::timestamptz, now()), $5, $6::jsonb
		from artifact_versions where artifact_id = $1
	`, artifactID, markdown, cursor, editCostTime(createdAt), named,
		`[{"kind":"session","id":"`+editCostSession+`"}]`); err != nil {
		t.Fatalf("write the version of %s: %v", artifactID, err)
	}
}

// byTheStoresClock is the time a row a helper writes takes from the store itself: the zero time,
// which leaves its created_at to now(), as every row a request writes takes it.
var byTheStoresClock time.Time

// editCostTime is at as a statement's parameter, and nil for the zero time, which leaves the row
// to the store's own clock.
func editCostTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}

// editCostCursor is the document's newest stored update, the cursor a version written now
// records.
func editCostCursor(t *testing.T, ctx context.Context, database *store.Store, artifactID string) int {
	t.Helper()
	var cursor int
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&cursor); err != nil {
		t.Fatalf("read the stored cursor of %s: %v", artifactID, err)
	}
	return cursor
}

// editCostVersions is how many versions the document has.
func editCostVersions(t *testing.T, ctx context.Context, database *store.Store, artifactID string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return versions
}

// seedEditCostArtifact writes one document row of the issue, with no stored update of its own:
// the document that takes a filename or a slug another request named.
func seedEditCostArtifact(t *testing.T, ctx context.Context, database *store.Store, slug, name string) string {
	t.Helper()
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, $3, $4, 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`, editCostIssue, editCostProject, slug, name).Scan(&artifactID); err != nil {
		t.Fatalf("seed the %s document: %v", slug, err)
	}
	return artifactID
}

// renameEditCostArtifact gives the document another filename, as a rename does, which keeps its
// slug.
func renameEditCostArtifact(t *testing.T, ctx context.Context, database *store.Store, artifactID, name string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `update artifacts set name = $2 where id = $1::uuid`, artifactID, name); err != nil {
		t.Fatalf("rename %s: %v", artifactID, err)
	}
}

// seedEditCostDocument writes document into the store as the guard tests of the plan's section 9
// write theirs: the artifact row, the tree as the room's stored base (pmdoc.Update, the seam a
// write the base's read-back would refuse is seeded through) and the markdown the renderer writes
// for that tree as version 1. A compacted document is seeded as a compaction left it: its base is
// the update version 2 the fold was written to, and its one version records the update version 1
// that is gone, which no fold reaches. A stateless document gets the artifact row alone. It
// returns the artifact's id and the room the test keeps beside the store.
func seedEditCostDocument(t *testing.T, ctx context.Context, database *store.Store, document editCostDocument) (string, *storedRoom) {
	t.Helper()
	artifactID := seedEditCostArtifact(t, ctx, database, document.slug, document.name)
	if document.stateless {
		return artifactID, nil
	}
	pmdoc.EnsureBlockIDs(document.tree)
	room := &storedRoom{doc: crdt.New()}
	room.fragment = room.doc.GetXmlFragment("prosemirror")
	var written error
	room.doc.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, room.fragment, document.tree) })
	if written != nil {
		t.Fatalf("write the %s document into its room: %v", document.slug, written)
	}
	version := 1
	if document.compacted {
		version = 2
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, $3, true)
	`, artifactID, version, crdt.EncodeStateAsUpdateV1(room.doc, nil)); err != nil {
		t.Fatalf("seed the %s document's stored base: %v", document.slug, err)
	}
	var createdAt time.Time
	if document.versionAgo > 0 {
		createdAt = time.Now().UTC().Add(-document.versionAgo)
	}
	appendEditCostVersion(t, ctx, database, artifactID, document.tree, 1, createdAt, false)
	return artifactID, room
}

// editThroughTheRoute sends ops to path as an agent session does, through the shared agent token
// the boot environment names, and returns the status and the times the request began and ended,
// which are the times its access-log line holds.
func editThroughTheRoute(t *testing.T, router http.Handler, path string, ops ...map[string]any) (status int, began, ended time.Time) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"ops":   ops,
		"actor": map[string]string{"kind": "session", "id": editCostSession},
	})
	if err != nil {
		t.Fatalf("encode the edit of %s: %v", path, err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://dispatch.test"+path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	began = time.Now().UTC()
	router.ServeHTTP(response, request)
	ended = time.Now().UTC()
	if response.Code != http.StatusOK {
		t.Logf("the edit of %s answered %d %.300s", path, response.Code, response.Body.String())
	}
	return response.Code, began, ended
}

// requireOutputLine fails t unless out holds want as a line of its own.
func requireOutputLine(t *testing.T, out, want string) {
	t.Helper()
	if !slices.Contains(strings.Split(strings.TrimRight(out, "\n"), "\n"), want) {
		t.Errorf("the output holds no line %q:\n%s", want, out)
	}
}
