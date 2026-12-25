package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The rule `envoy-dispatch agent-edit-share` classifies a state by, and the diagnostic it
// prints after every line of its own. The diagnostic distinguishes unknown states from
// states whose stored markdown permits a classification.
//
// The rule: a state the command reads only as its stored version's markdown is classified by
// the layout's flag on that markdown's parse; a state with no stored markdown at its cursor -
// one no version stands at, markdown the parse refuses, an update the fold cannot apply - stays
// uncertain; and where any state of the exactly classed requests is flagged by its exact class
// and not by its markdown's, a markdown class of not flagged counts as flagged for the high
// share, which is to say its request is uncertain. The guard counts that one direction: a state
// its exact class does not flag and its markdown does moves nothing. The command posts all four
// cells of the table whatever it reads from them.
//
// The diagnostic's own lines, which hold counts and shares and never a document's text, a path,
// an id or a caller:
//
//	agent-edit-share: diagnostic unknown_state before flagged=<n> not_flagged=<n> no_markdown=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state after flagged=<n> not_flagged=<n> no_markdown=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state current flagged=<n> not_flagged=<n> no_state=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state no_later_version requests=<n>
//	agent-edit-share: diagnostic exact_class flagged_markdown_flagged=<n> flagged_markdown_not_flagged=<n> not_flagged_markdown_flagged=<n> not_flagged_markdown_not_flagged=<n>
//	agent-edit-share: diagnostic exact_class no_markdown=<n> refused=<n>
//	agent-edit-share: diagnostic flagged states=<n> folded=<n> markdown=<n>
//	agent-edit-share: diagnostic flagged writer "<writer>" present=<n> alone=<n>
//	agent-edit-share: diagnostic flagged inline_html complete_values=<n>
//
// The three `unknown_state` lines are over the requests the fold alone leaves unknown - a
// request holding a state the fold did not read, whose states the fold did read do not differ -
// whatever the rule then settles them to, so one run's lines count the population the run
// before it counted. Their shares are of those requests, written as the `share` line writes a
// share. `before` and `after` are the class the layout's flag gives the parse of the stored
// markdown of the version standing at each request's two states: the before state, its before
// boundary, and the after state, the newest version cursor among its cursors - the version that
// request most plausibly wrote - or its newest cursor where none of them is a version's
// standing above the before boundary. `current` is the class of the document's state today,
// folded from its stored updates and never read from markdown. `no_later_version` counts the
// requests whose document holds no version above that after state.
//
// The `exact_class` lines are over the requests the fold classes exactly, each of whose two
// states is one row of the table: the state's exact class against the class of the same
// cursor's stored version markdown. A state no stored version stands at, and one whose markdown
// the parse refuses, is counted on the line beside the table and in no cell.
//
// The `flagged` lines are over every stored state the run read and flagged, each document's
// cursor counted once, by pmdoc.VerbatimTextWriters: the states each writer is present in,
// the states it alone flags,
// and, for an inline html node, the states whose every value is one complete tag or one closed
// comment.
//
// The same fixture holds the `narrowed` and `folded labels` lines, which the command posts
// before the diagnostic's own. The narrowed shares supply the verdict; the writer-rule
// diagnostic remains separate (its lines are listed in agent_edit_share_test.go). Under the
// contained-verbatim classification,
// a block holding text the renderer writes as it stands is marked only where the block's own
// rendering, read at its place, is refused or does not read back as the block as written. Each
// branch of the rule below has its narrowed row beside it, since the narrowed table reads the
// same two directions of disagreement as the table above.
//
// The fixture seeds its documents as TestAgentEditShareCountsAndSharesTheFlaggedEdits seeds
// theirs (seedEditCostDocument) and drives no request of its own: every line is written as the
// access log would have written it, since the shapes below - a compaction that folded the
// request's range away, an update stored past the after boundary's margin, a version written
// after the request's own and an update no fold can apply - are rows no request of this test
// makes.
//
//nolint:paralleltest // a run points the process's own stdin at the lines the command reads.
func TestAgentEditShareDiagnosticCountsTheUnknownStates(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	seedEditCostIssue(t, ctx, database)

	// The window opens two minutes before the test and runs a day, as the measurement's own
	// test opens it: every line the test writes lies inside it.
	from := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	const hours = 24
	to := from.Add(hours * time.Hour)

	// The shapes the fixture's documents are built from, each with the block a later change
	// rewrites last and the document's marker in each flagged block. `flagged` holds a code
	// block whose language "~`" does not read back: the live tree and its markdown are both
	// flagged at the narrowed flag. `added` holds the language " ~note", whose leading space
	// the parse trims, so the markdown is flagged where the live tree is not. `front` holds a
	// front-matter node that is not first and `firstFront` a first one the parser does not
	// read whole. Neither parses back as front matter: the live tree is flagged and the
	// markdown is not. `refused` holds an inline `<!--`, whose render pmdoc refuses to parse at
	// all, and `spanHTML` a code span across lines beside an inline html node that is one
	// complete tag, whose render the parse reads back flagged by neither writer.
	flagged := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostCodeBlock("~`", marker), block)
	}
	plain := func(_ string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("A document of plain text.")), block)
	}
	added := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostCodeBlock(" ~note", marker), block)
	}
	front := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("Intro.")),
			editCostFrontmatter("---\n~~~\n"+marker+"\n---"), block)
	}
	firstFront := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostFrontmatter("---\n"+marker), block)
	}
	refused := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostHTML("<!--"), editCostText(" "+marker)), block)
	}
	spanHTML := func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(
			editCostParagraph(editCostText("a\n~~~\n"+marker, pmdoc.Mark{Type: "inlineCode"})),
			editCostParagraph(editCostHTML("<span>")), block)
	}

	// Each document's version 1 is dated half an hour back, so it is the version the before
	// boundary reads (the span's start less 10 minutes 10 seconds), and a row stored beyond the
	// after boundary's margin of 15 minutes is stored 20 minutes ahead.
	const versionAgo = 30 * time.Minute
	beyondTheMargin := func() time.Time { return time.Now().UTC().Add(20 * time.Minute) }

	var order []string
	documents := map[string]editCostDocument{}
	rooms := map[string]*storedRoom{}
	seed := func(slug string, compacted bool, shape func(string, *pmdoc.Node) *pmdoc.Node) {
		t.Helper()
		marker := editCostDiagnosticMarker(slug)
		document := editCostDocument{
			slug: slug, name: slug + ".md", marker: marker, tree: shape(marker, editCostEdited(marker)),
			compacted: compacted, versionAgo: versionAgo,
		}
		id, room := seedEditCostDocument(t, ctx, database, document)
		document.id = id
		order = append(order, slug)
		documents[slug], rooms[slug] = document, room
	}
	// change writes shape into the document's room and stores the update a room's flush writes
	// at storedAt, with the version a settlement writes for it where versioned says so.
	change := func(slug string, shape func(string, *pmdoc.Node) *pmdoc.Node, storedAt time.Time, versioned bool) {
		t.Helper()
		document := documents[slug]
		tree := shape(document.marker, editCostChanged(document.marker))
		rooms[slug].commit(t, ctx, database, document.id, tree, storedAt)
		if versioned {
			appendEditCostVersion(t, ctx, database, document.id, tree,
				editCostCursor(t, ctx, database, document.id), storedAt, false)
		}
	}

	// The compacted documents: the fold reaches no state below the base, so the state the
	// before boundary stands at is read back from the markdown of the version recorded there,
	// and the after state is the base, which no version stands at.
	seed("compacted-flagged", true, flagged)
	seed("compacted-plain", true, plain)

	// The documents whose every stored update was stored past the after boundary's margin: the
	// request's one state is the version below the base, read back from its markdown.
	seed("markdown-only-flagged", true, flagged)
	seed("markdown-only-plain", true, plain)
	for _, slug := range []string{"markdown-only-flagged", "markdown-only-plain"} {
		storeUpdatesBeyondTheMargin(t, ctx, database, documents[slug].id, beyondTheMargin())
	}

	// The documents with a version after the request's own: the change the request saw is
	// versioned at a cursor inside its range, and a later change, stored past the margin, is
	// versioned above it. The later change turns a flagged document plain and a plain document
	// flagged, so the current state is no longer the state the edit left.
	seed("later-version-flagged", true, flagged)
	change("later-version-flagged", flagged, byTheStoresClock, true)
	change("later-version-flagged", plain, beyondTheMargin(), true)
	seed("later-version-plain", true, plain)
	change("later-version-plain", plain, byTheStoresClock, true)
	change("later-version-plain", flagged, beyondTheMargin(), true)

	// A compacted document whose versions hold markdown pmdoc refuses to parse, at both of the
	// request's states; one holding an update no fold can apply past the margin, which is all
	// its current state can come back as; and one holding such an update inside the request's
	// range, which is a state with no stored markdown at its cursor and leaves the request
	// uncertain whatever the table says.
	seed("refused-markdown", true, refused)
	change("refused-markdown", refused, byTheStoresClock, true)
	seed("current-refused", true, flagged)
	storeUnreadableUpdate(t, ctx, database, documents["current-refused"].id, beyondTheMargin())
	seed("unreadable-in-range", true, flagged)
	storeUnreadableUpdate(t, ctx, database, documents["unreadable-in-range"].id, byTheStoresClock)

	// The documents whose every state the fold reads, which is what gives a request an exact
	// class: one for each cell of the table, one whose after state no version stands at, one
	// whose markdown the parse refuses, and two more for the writers that flag them.
	for _, row := range []struct {
		slug      string
		shape     func(string, *pmdoc.Node) *pmdoc.Node
		versioned bool
	}{
		{"exact-agree-flagged", flagged, true},
		{"exact-disagree-flagged", front, true},
		{"exact-disagree-plain", added, true},
		{"exact-agree-plain", plain, true},
		{"exact-no-markdown", plain, false},
		{"exact-refused", refused, true},
		{"exact-first-front-matter", firstFront, true},
		{"exact-code-span-html", spanHTML, true},
	} {
		seed(row.slug, false, row.shape)
		change(row.slug, row.shape, byTheStoresClock, row.versioned)
	}
	slices.Sort(order)

	// One line per document, as the access log writes a successful agent edit of the id route.
	at := time.Now().UTC()
	const elapsed = 120 * time.Millisecond
	line := func(slug string) string {
		t.Helper()
		return requestLine{
			at: at, elapsed: elapsed, method: http.MethodPost,
			route: "/api/v1/artifacts/{id}/edits", path: "/api/v1/artifacts/" + documents[slug].id + "/edits",
			callerKind: accesslog.KindSession, caller: editCostSession, status: http.StatusOK,
		}.text(t)
	}
	lines := make([]string, 0, len(order))
	for _, slug := range order {
		lines = append(lines, line(slug))
	}

	// The documents the rows of the folded-label bracket and of the current trees' share read,
	// seeded after the lines above are built so that no line of the run names them and every
	// count of that run stands. Each stands in a day of its own at the end of this test.
	//
	//   - `folded-exact` and `folded-markdown` are one shape, two footnote definitions whose
	//     labels differ and that the parser reads as one, read once as the tree the fold gives
	//     and once as the markdown of a version alone, which answer folded alike;
	//   - `markdown-only-added` is read only as markdown the round-trip class flags, since the
	//     parse trims the leading space of its code block's language;
	//   - `markdown-only-span-html` is read only as markdown whose re-rendered parse changes a
	//     block the writer rule does not mark: unflagged for the low share, flagged for the high;
	//   - `current-trees-flagged` is plain at the states its request could have read and
	//     flagged today, the shape that carries the share by the documents' current stored
	//     trees above the bound with no uncertainty behind it;
	//   - `folded-no-state` is a document the store holds no state of, whose request no
	//     reading can decide;
	//   - `html-block-start` holds an inline html `<pre>` tag alone in its paragraph, which
	//     the renderer writes at the start of a line: a block of HTML of kind 1, which no
	//     blank line ends, so the block reads back by itself and still takes the block after
	//     it;
	//   - `markdown-only-html-block-start` is read only as markdown the round-trip class flags
	//     for its code block's language "~`", after a paragraph holding the inline html `<pre>`
	//     mid-line, which the parse keeps as inline html, a start of kind 1: the code block's
	//     fence takes in every line after it, so the paragraph stands before it;
	//   - `current-no-state` holds a version and no stored update, so its request reads the
	//     version's plain markdown and its document has no state today, and
	//     `current-refused-plain` is plain at every state its request could have read, beside
	//     an update no fold can apply stored past the margin, so the fold of its state today
	//     is refused: the current trees' high share counts each as flagged.
	folded := func(_ string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("Two spellings of one label.")),
			editCostFootnoteDefinition("note", "The first."),
			editCostFootnoteDefinition("Note", "The second."), block)
	}
	seed("folded-exact", false, folded)
	seed("folded-markdown", true, folded)
	seed("markdown-only-added", true, added)
	seed("markdown-only-span-html", true, spanHTML)
	seed("markdown-only-html-block-start", true, func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(
			editCostParagraph(editCostText("Before "), editCostHTML("<pre>"), editCostText("x"), editCostHTML("</pre>"), editCostText(" after.")),
			editCostCodeBlock("~`", marker), block)
	})
	seed("html-block-start", false, func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostHTML("<pre>"), editCostText(" "+marker)),
			editCostParagraph(editCostText("A paragraph the block of HTML would take.")), block)
	})
	seed("code-language-reads-back", false, func(marker string, block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostCodeBlock("~note", marker), block)
	})
	for _, slug := range []string{"folded-markdown", "markdown-only-added", "markdown-only-span-html", "markdown-only-html-block-start"} {
		storeUpdatesBeyondTheMargin(t, ctx, database, documents[slug].id, beyondTheMargin())
	}
	seed("current-trees-flagged", false, plain)
	change("current-trees-flagged", flagged, beyondTheMargin(), true)
	documents["folded-no-state"] = editCostDocument{
		slug: "folded-no-state", name: "folded-no-state.md", marker: editCostDiagnosticMarker("folded-no-state"),
		id: seedEditCostArtifact(t, ctx, database, "folded-no-state", "folded-no-state.md"),
	}
	noState := editCostDocument{
		slug: "current-no-state", name: "current-no-state.md", marker: editCostDiagnosticMarker("current-no-state"),
		id: seedEditCostArtifact(t, ctx, database, "current-no-state", "current-no-state.md"),
	}
	appendEditCostVersion(t, ctx, database, noState.id, plain(noState.marker, editCostEdited(noState.marker)), 1,
		time.Now().UTC().Add(-versionAgo), false)
	documents[noState.slug] = noState
	seed("current-refused-plain", false, plain)
	storeUnreadableUpdate(t, ctx, database, documents["current-refused-plain"].id, beyondTheMargin())

	code, out := runAgentEditShare(t, env, strings.Join(lines, "\n")+"\n",
		"--from", from.Format(time.RFC3339), "--hours", fmt.Sprint(hours))
	// Check the status before output assertions so a missing command fails through the
	// Job's named expected-failure marker.
	if code != 1 {
		failAsExpectedAtBase(t, editCostCheck, "TestAgentEditShareDiagnosticCountsTheUnknownStates/the fixture's exit status",
			"the run over %d lines exited %d, want 1, the status of the verdict `fail` its shares give:\n%s", len(lines), code, out)
	}

	// The counts and shares the rule gives this fixture. The table holds four states an exact
	// class flags that their markdown calls not flagged, so a markdown class of not flagged
	// leaves its request uncertain: the two compacted plain documents, the plain document with
	// a later version and the plain one read only as markdown. Nine requests are flagged - the
	// four whose markdown parse is flagged among them - three are not, and five are uncertain.
	for _, want := range []string{
		fmt.Sprintf("agent-edit-share: window from=%s to=%s hours=%d", from.Format(time.RFC3339), to.Format(time.RFC3339), hours),
		"agent-edit-share: lines read=17 requests=17 other=0",
		"agent-edit-share: request lines edits=17 other=0",
		"agent-edit-share: edit lines in_window=17 outside_window=0 other_routes=0",
		"agent-edit-share: route /api/v1/artifacts/{id}/edits lines=17",
		"agent-edit-share: status 200 lines=17",
		"agent-edit-share: unknown outcome lines=0",
		"agent-edit-share: agent edits=17 flagged=9 not_flagged=3 uncertain=5",
		"agent-edit-share: uncertain states_differ=0 unknown_state=5 no_state=0 caller_kind=0 reference=0",
		// 9 of 17 flagged, and 14 of 17 flagged or uncertain.
		"agent-edit-share: share low=0.53 high=0.82",
		"agent-edit-share: cause \"verbatim text\" flagged=9",
		"agent-edit-share: documents edited low=17 high=17",
		"agent-edit-share: flagged documents low=9 high=14",
		fmt.Sprintf("agent-edit-share: longest edit line elapsed_ms=%d", elapsed.Milliseconds()),
		"agent-edit-share: verdict fail",
		"agent-edit-share: residue a write transaction open longer than 10 minutes 10 seconds whose request's line ran no longer than 10 minutes",
		"agent-edit-share: residue a settlement, which is no request and writes no line of its own",
		"agent-edit-share: residue an update a room held unstored longer than 15 minutes after the request that saw it",
		"agent-edit-share: residue a change one process saw that another process's stored change masked before it was stored",
		// Spell out the expected line without importing its production constant, so this test
		// compiles in the Job's comparison checkout.
		"agent-edit-share: residue settlement duration: no log of the server records a settlement's duration",
	} {
		requireOutputLine(t, out, want)
	}

	// The current-tree share counts edits by each document's exact stored fold and fails
	// above 10%. Under the writer rule, nine of the
	// seventeen are flagged - the five exactly classed shapes that hold a writer and the four
	// among the nine the fold leaves unknown - six are not, and the two documents holding an
	// update no fold can apply are refused. Each document took one edit, so the share per edit
	// is the share by the documents here.
	requireOutputLine(t, out,
		"agent-edit-share: current trees documents=17 flagged=9 not_flagged=6 no_state=0 refused=2 flagged_edits=9 share=0.53")

	// The same seventeen edits at the narrowed flag. The "~`" code language, front matter,
	// refused comment and code span beside standalone HTML stay flagged; " ~note" stays
	// unmarked on the live tree. The five flagged markdown states now agree with the exact
	// class. The dangerous cell still leaves the four clean markdown requests uncertain,
	// and the unreadable-in-range request stays uncertain. The two documents whose state today
	// the fold refuses carry the current trees' high share to 11 of 17.
	//
	// The folded-label bracket cannot decide a flagged markdown state from its misread
	// parse: those five requests and the refused-markdown request enter its high share.
	for _, want := range []string{
		"agent-edit-share: narrowed agent edits=17 flagged=9 not_flagged=3 uncertain=5",
		"agent-edit-share: narrowed uncertain states_differ=0 unknown_state=5 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: narrowed share low=0.53 high=0.82",
		"agent-edit-share: narrowed flagged documents low=9 high=14",
		"agent-edit-share: narrowed states exact=26 exact_flagged=17 markdown=8 markdown_flagged=5 unread=2",
		"agent-edit-share: narrowed states other_renderer flagged=5",
		"agent-edit-share: narrowed states markdown unmarked_change=0",
		// The two documents of the `refused` shape hold an inline html `<!--`, a block of
		// HTML of kind 2 that no blank line ends, and each has two flagged exact states.
		"agent-edit-share: narrowed states flagged inline_html block_start kind_1=0 kind_2=4 kind_3=0 kind_5=0 sum=4 kind_4=0",
		"agent-edit-share: narrowed exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=6 not_flagged_markdown_flagged=2 not_flagged_markdown_not_flagged=3",
		"agent-edit-share: narrowed exact_class no_markdown=1 refused=2 dangerous=6",
		"agent-edit-share: narrowed current trees documents=17 flagged=9 not_flagged=6 no_state=0 refused=2 flagged_edits=9 unknown_edits=2 share low=0.53 high=0.65",
		"agent-edit-share: narrowed current trees unknown route /api/v1/artifacts/{id}/edits edits=2",
		"agent-edit-share: folded labels requests low=0 high=6 share low=0.00 high=0.35",
		"agent-edit-share: folded labels documents low=0 high=6",
		"agent-edit-share: folded labels undecided markdown_changed=5 no_state=0 refused=1",
		"agent-edit-share: folded labels current trees documents=17 folded=0 unfolded=15 no_state=0 refused=2 folded_edits=0 share=0.00",
		"agent-edit-share: folded labels above the bound high=0.35",
	} {
		requireOutputLine(t, out, want)
	}

	// The diagnostic itself, which stands after every line above it:
	//
	//   - before: the five documents whose before boundary holds markdown that parses back
	//     flagged, the three whose markdown is not flagged, and the one it refuses. No before
	//     boundary of this fixture stands without a version: the boundary is the last version
	//     dated before the span, or the stored base, whose state the fold reads, and a request
	//     whose every state the fold reads is not one of these nine.
	//   - after: the document read only as markdown and the one with a later version hold a
	//     version at their after state, in each form; the two compacted ones and the two
	//     holding an update no fold can apply stand at a cursor no version records; the
	//     refused one is refused at both states.
	//   - current: the fold of each document's whole stored history, which the later change of
	//     the two `later-version` documents turned over, and which an update no fold can apply
	//     refuses twice.
	//   - no_later_version: every one of the nine but the two with a version above their after
	//     state.
	//   - the table: a cell for each of the four exact documents that reach one, four more
	//     flagged states the markdown calls not flagged (the first front-matter node and the
	//     code span beside the complete tag), the no-markdown line for the document whose
	//     after state no version stands at, and the two states whose markdown the parse
	//     refuses.
	//   - the flagged states: twenty-two, of which five are the parse of a version's markdown,
	//     counted by the writer that flags them.
	diagnostic := []string{
		"agent-edit-share: diagnostic unknown_state before flagged=5 not_flagged=3 no_markdown=0 refused=1 share_flagged=0.56 share_not_flagged=0.33",
		"agent-edit-share: diagnostic unknown_state after flagged=2 not_flagged=2 no_markdown=4 refused=1 share_flagged=0.22 share_not_flagged=0.22",
		"agent-edit-share: diagnostic unknown_state current flagged=4 not_flagged=3 no_state=0 refused=2 share_flagged=0.44 share_not_flagged=0.33",
		"agent-edit-share: diagnostic unknown_state no_later_version requests=7",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=6 not_flagged_markdown_flagged=2 not_flagged_markdown_not_flagged=3",
		"agent-edit-share: diagnostic exact_class no_markdown=1 refused=2",
		"agent-edit-share: diagnostic flagged states=22 folded=17 markdown=5",
		`agent-edit-share: diagnostic flagged writer "first front matter" present=2 alone=2`,
		`agent-edit-share: diagnostic flagged writer "later front matter" present=2 alone=2`,
		`agent-edit-share: diagnostic flagged writer "inline html" present=6 alone=4`,
		`agent-edit-share: diagnostic flagged writer "attribute written as it stands" present=12 alone=12`,
		`agent-edit-share: diagnostic flagged writer "code span across lines" present=2 alone=0`,
		"agent-edit-share: diagnostic flagged inline_html complete_values=2",
	}
	printed := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(printed) < len(diagnostic) || !slices.Equal(printed[len(printed)-len(diagnostic):], diagnostic) {
		t.Errorf("the output does not end in the diagnostic's own lines\n%s\nit is:\n%s", strings.Join(diagnostic, "\n"), out)
	}

	// No line of the output holds a document's text or its id, the diagnostic's lines included.
	for slug, document := range documents {
		if strings.Contains(out, document.marker) {
			t.Errorf("the output holds the %s document's marker %q, which is its text:\n%s", slug, document.marker, out)
		}
		if strings.Contains(out, document.id) {
			t.Errorf("the output holds the %s document's id %s:\n%s", slug, document.id, out)
		}
	}

	// The rule's branches, each on a day of its own over the same documents: nine edits of a
	// document whose every state the fold reads and flags for neither side, one edit of a
	// document read partly as markdown, and the exactly classed edits that fill the table.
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
	plainEdits := func() []string {
		set := make([]string, 0, 12)
		for range 9 {
			set = append(set, line("exact-agree-plain"))
		}
		return set
	}

	// No cell of the table disagrees, so the markdown's class stands for the state it was read
	// from: the compacted plain document counts as not flagged, and the day passes.
	run("a day whose table holds no disagreeing cell",
		append(plainEdits(), line("compacted-plain"), line("exact-agree-flagged")), 0,
		"agent-edit-share: agent edits=11 flagged=1 not_flagged=10 uncertain=0",
		"agent-edit-share: uncertain states_differ=0 unknown_state=0 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: share low=0.09 high=0.09",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=18",
		// The code language does not read back, so its request stays flagged at the narrowed
		// flag and the clean markdown request stays not flagged.
		"agent-edit-share: narrowed agent edits=11 flagged=1 not_flagged=10 uncertain=0",
		"agent-edit-share: narrowed share low=0.09 high=0.09",
		"agent-edit-share: narrowed exact_class no_markdown=0 refused=0 dangerous=0",
		"agent-edit-share: verdict pass")

	// The dangerous cell alone: one exactly classed state is flagged and its markdown is not,
	// so a markdown class of not flagged counts as flagged for the high share. The same day
	// fails, though its low share and its share by current trees are at most 10%.
	run("a day whose table holds a state its exact class flags and its markdown does not",
		append(plainEdits(), line("compacted-plain"), line("exact-disagree-flagged")), 1,
		"agent-edit-share: agent edits=11 flagged=1 not_flagged=9 uncertain=1",
		"agent-edit-share: uncertain states_differ=0 unknown_state=1 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: share low=0.09 high=0.18",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=0 flagged_markdown_not_flagged=2 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=18",
		// The same cell at the narrowed flag: the later front-matter node is flagged there and
		// its markdown is not, so the compacted plain document counts as flagged for the
		// narrowed high share too.
		"agent-edit-share: narrowed agent edits=11 flagged=1 not_flagged=9 uncertain=1",
		"agent-edit-share: narrowed share low=0.09 high=0.18",
		"agent-edit-share: narrowed exact_class flagged_markdown_flagged=0 flagged_markdown_not_flagged=2 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=18",
		"agent-edit-share: narrowed exact_class no_markdown=0 refused=0 dangerous=2",
		"agent-edit-share: narrowed current trees documents=3 flagged=1 not_flagged=2 no_state=0 refused=0 flagged_edits=1 unknown_edits=0 share low=0.09 high=0.09",
		"agent-edit-share: verdict fail")

	// The other disagreeing cell moves nothing: a state its exact class does not flag whose
	// markdown does is posted and changes no class, so the same day passes again.
	run("a day whose table holds a state its markdown flags and its exact class does not",
		append(plainEdits(), line("compacted-plain"), line("exact-agree-flagged"), line("exact-disagree-plain")), 0,
		"agent-edit-share: agent edits=12 flagged=1 not_flagged=11 uncertain=0",
		"agent-edit-share: uncertain states_differ=0 unknown_state=0 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: share low=0.08 high=0.08",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=2 not_flagged_markdown_not_flagged=18",
		// The other direction at the narrowed flag, where the round-trip class flags the
		// markdown of the code block whose language the parse trims and the live tree holds no
		// marked block at all: it is posted and moves no class.
		"agent-edit-share: narrowed agent edits=12 flagged=1 not_flagged=11 uncertain=0",
		"agent-edit-share: narrowed exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=2 not_flagged_markdown_not_flagged=18",
		"agent-edit-share: narrowed exact_class no_markdown=0 refused=0 dangerous=0",
		"agent-edit-share: verdict pass")

	// A state with no stored markdown at its cursor stays uncertain, whatever the table says:
	// the document holding an update no fold can apply inside the request's range is uncertain
	// on a day whose table holds no disagreeing cell.
	run("a day holding a state with no stored markdown at its cursor",
		append(plainEdits(), line("unreadable-in-range"), line("exact-agree-flagged")), 1,
		"agent-edit-share: agent edits=11 flagged=1 not_flagged=9 uncertain=1",
		"agent-edit-share: uncertain states_differ=0 unknown_state=1 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: share low=0.09 high=0.18",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=18",
		// The narrowed flag answers it the same way: the state no reading classes leaves the
		// request uncertain on a day whose narrowed table holds no disagreeing cell.
		"agent-edit-share: narrowed agent edits=11 flagged=1 not_flagged=9 uncertain=1",
		"agent-edit-share: narrowed share low=0.09 high=0.18",
		"agent-edit-share: narrowed exact_class no_markdown=0 refused=0 dangerous=0",
		"agent-edit-share: verdict fail")

	// A writer-rule flag alone must not fail the real command entrypoint.
	run("a code language whose rendering reads back",
		[]string{line("code-language-reads-back")}, 0,
		"agent-edit-share: agent edits=1 flagged=1 not_flagged=0 uncertain=0",
		"agent-edit-share: share low=1.00 high=1.00",
		"agent-edit-share: narrowed agent edits=1 flagged=0 not_flagged=1 uncertain=0",
		"agent-edit-share: narrowed share low=0.00 high=0.00",
		"agent-edit-share: verdict pass")

	// The folded-label bracket's own rows, each a day of nine edits of a document whose every
	// state the fold reads and whose labels hold no fold, beside the one document the row is
	// about.
	//
	// The first two are one shape read two ways: the tree the fold gives, whose blocks' own
	// parses define two labels the parser reads as one, and the markdown of a version alone,
	// whose re-rendered parse gives that markdown again and so is the tree it was written
	// from. The bracket answers both the same way, and counts the day in its low share and in
	// its high one.
	foldedCounts := []string{
		"agent-edit-share: folded labels requests low=1 high=1 share low=0.10 high=0.10",
		"agent-edit-share: folded labels documents low=1 high=1",
		"agent-edit-share: folded labels undecided markdown_changed=0 no_state=0 refused=0",
		"agent-edit-share: folded labels current trees documents=2 folded=1 unfolded=1 no_state=0 refused=0 folded_edits=1 share=0.10",
	}
	run("a day whose one folded document the fold reads as a tree",
		append(plainEdits(), line("folded-exact")), 0, foldedCounts...)
	run("a day whose one folded document is read only as a version's markdown",
		append(plainEdits(), line("folded-markdown")), 0, foldedCounts...)

	// The three classes no reading decides, each in the high share alone: a state read only as
	// markdown that the round-trip class flags, whose parse is not the tree that markdown was
	// written from; a state a reading refused; and a document the store holds no state of.
	run("a day holding a state read only as markdown the round-trip class flags",
		append(plainEdits(), line("markdown-only-added")), 0,
		"agent-edit-share: folded labels requests low=0 high=1 share low=0.00 high=0.10",
		"agent-edit-share: folded labels documents low=0 high=1",
		"agent-edit-share: folded labels undecided markdown_changed=1 no_state=0 refused=0")
	run("a day holding a state whose stored markdown the parse refuses",
		append(plainEdits(), line("refused-markdown")), 0,
		"agent-edit-share: folded labels requests low=0 high=1 share low=0.00 high=0.10",
		"agent-edit-share: folded labels documents low=0 high=1",
		"agent-edit-share: folded labels undecided markdown_changed=0 no_state=0 refused=1")
	run("a day holding a request the store holds no state of",
		append(plainEdits(), line("folded-no-state")), 0,
		"agent-edit-share: folded labels requests low=0 high=1 share low=0.00 high=0.10",
		"agent-edit-share: folded labels documents low=0 high=1",
		"agent-edit-share: folded labels undecided markdown_changed=0 no_state=1 refused=0")

	// A markdown-only state whose re-rendered parse changes a block the writer rule does not
	// mark: the code span across lines holding `~~~` parses as a fence, which the writer rule
	// never marks, so the round-trip class marks no block of it and the render of its parse
	// still does not give the stored markdown back. It is not flagged for the low share and
	// flagged for the high one; the command reports the number of such states separately.
	run("a day holding a markdown state whose re-rendered parse changes only an unmarked block",
		append(plainEdits(), line("markdown-only-span-html")), 0,
		"agent-edit-share: narrowed agent edits=10 flagged=0 not_flagged=9 uncertain=1",
		"agent-edit-share: narrowed uncertain states_differ=0 unknown_state=1 no_state=0 caller_kind=0 reference=0",
		"agent-edit-share: narrowed share low=0.00 high=0.10",
		// The nine plain edits are of one document, whose two states the fold reads.
		"agent-edit-share: narrowed states exact=2 exact_flagged=0 markdown=1 markdown_flagged=0 unread=0",
		"agent-edit-share: narrowed states markdown unmarked_change=1",
		"agent-edit-share: folded labels undecided markdown_changed=1 no_state=0 refused=0")

	// The share by the documents' current stored trees carries the verdict on its own: one of
	// the nine edits is of a document plain at every state its request could have read and
	// flagged today. Its current-tree share exceeds 10% despite a zero high share, so the day
	// fails.
	run("a day whose current trees' share per edit passes 10% and whose high share does not",
		append(plainEdits()[:8], line("current-trees-flagged")), 1,
		"agent-edit-share: agent edits=9 flagged=0 not_flagged=9 uncertain=0",
		"agent-edit-share: share low=0.00 high=0.00",
		"agent-edit-share: current trees documents=2 flagged=1 not_flagged=1 no_state=0 refused=0 flagged_edits=1 share=0.11",
		"agent-edit-share: narrowed share low=0.00 high=0.00",
		"agent-edit-share: narrowed current trees documents=2 flagged=1 not_flagged=1 no_state=0 refused=0 flagged_edits=1 unknown_edits=0 share low=0.11 high=0.11",
		"agent-edit-share: verdict fail")

	// A request whose document's state today is unknown counts as flagged in the high share by
	// current trees, whatever its request read: one of nine edits is of a document holding no
	// stored update, and one of a document whose state today the fold refuses. Each request
	// read plain states alone, so the day fails on that share alone.
	for _, row := range []struct{ slug, current string }{
		{"current-no-state", "no_state=1 refused=0"},
		{"current-refused-plain", "no_state=0 refused=1"},
	} {
		run("a day one of whose nine edits is of a document whose state today is unknown: "+row.slug,
			append(plainEdits()[:8], line(row.slug)), 1,
			"agent-edit-share: narrowed agent edits=9 flagged=0 not_flagged=9 uncertain=0",
			"agent-edit-share: narrowed share low=0.00 high=0.00",
			"agent-edit-share: narrowed current trees documents=2 flagged=0 not_flagged=1 "+row.current+" flagged_edits=0 unknown_edits=1 share low=0.00 high=0.11",
			"agent-edit-share: narrowed current trees unknown route /api/v1/artifacts/{id}/edits edits=1",
			"agent-edit-share: verdict fail")
	}

	// A flagged state holding a block of HTML that outlives a blank line: the `<pre>` tag the
	// renderer writes at the start of its paragraph's line opens a block of kind 1, which runs
	// to a `</pre>` of its own and takes the paragraph after it, so the block can read back by
	// itself and still change how the next one reads. The command counts such a state by its
	// kind, and the kinds the sum holds apart from kind 4.
	run("a day holding a flagged state whose inline html opens a block of HTML outliving a blank line",
		append(plainEdits(), line("html-block-start")), 0,
		"agent-edit-share: narrowed states flagged inline_html block_start kind_1=1 kind_2=0 kind_3=0 kind_5=0 sum=1 kind_4=0")

	// The same count of a flagged state read only as its stored version's markdown: the
	// round-trip class flags it for its code block's language, and its paragraph's inline html
	// `<pre>`, which stands mid-line, is a start of kind 1.
	run("a day holding a flagged state read only as markdown whose inline html holds a start of a block of HTML",
		append(plainEdits(), line("markdown-only-html-block-start")), 0,
		"agent-edit-share: narrowed agent edits=10 flagged=1 not_flagged=9 uncertain=0",
		"agent-edit-share: narrowed states exact=2 exact_flagged=0 markdown=1 markdown_flagged=1 unread=0",
		"agent-edit-share: narrowed states flagged inline_html block_start kind_1=1 kind_2=0 kind_3=0 kind_5=0 sum=1 kind_4=0")
}

// editCostDiagnosticMarker is the word the last block and each flagged block of the diagnostic
// fixture's document named slug carry, which no line of the output may hold.
func editCostDiagnosticMarker(slug string) string {
	return "EDITCOSTDIAG" + strings.ToUpper(strings.ReplaceAll(slug, "-", ""))
}

// editCostChanged is the block a change of the diagnostic fixture's own writes over the block an
// edit changes, which carries the document's marker.
func editCostChanged(marker string) *pmdoc.Node {
	return editCostParagraph(editCostText("The block a later change left, " + marker + "."))
}

// storeUpdatesBeyondTheMargin dates every stored update of the document at storedAt, as a room
// that held them unstored until then leaves them: a request before that time has no stored
// update of its own to read, so the one state it stands at is the version below the base.
func storeUpdatesBeyondTheMargin(t *testing.T, ctx context.Context, database *store.Store, artifactID string, storedAt time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `
		update doc_updates set created_at = $2 where artifact_id = $1
	`, artifactID, storedAt); err != nil {
		t.Fatalf("store the updates of %s beyond the margin: %v", artifactID, err)
	}
}

// storeUnreadableUpdate stores, as the document's next stored update, bytes no fold can apply,
// the row the stored-order check's refusal of an update names: every state at or above it comes
// back refused, with no tree and no markdown of its own.
func storeUnreadableUpdate(t *testing.T, ctx context.Context, database *store.Store, artifactID string, storedAt time.Time) {
	t.Helper()
	unreadable := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at)
		select $1, coalesce(max(version), 0) + 1, $2, true, coalesce($3::timestamptz, now())
		from doc_updates where artifact_id = $1
	`, artifactID, unreadable, editCostTime(storedAt)); err != nil {
		t.Fatalf("store an unreadable update of %s: %v", artifactID, err)
	}
}
