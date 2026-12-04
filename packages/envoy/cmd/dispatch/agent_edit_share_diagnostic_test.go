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

// The diagnostic `envoy-dispatch agent-edit-share` prints after every line of its own, which the
// architect asked for once the first run of the measurement came back `inconclusive` with 12,787
// of 13,224 agent edits counted `unknown_state`
// (dispatch://INFRA-7453/comment/018bb0cd-0044-4da7-a9cf-ca9ae2cdb7f1 and
// dispatch://INFRA-7453/comment/da07355f-7dfb-4fb9-9519-b82106c91f72). It holds counts and
// shares alone, as every line before it does, and changes no line, count, share or verdict the
// command printed before it:
//
//	agent-edit-share: diagnostic unknown_state before flagged=<n> not_flagged=<n> no_markdown=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state after flagged=<n> not_flagged=<n> no_markdown=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state current flagged=<n> not_flagged=<n> no_state=<n> refused=<n> share_flagged=<n> share_not_flagged=<n>
//	agent-edit-share: diagnostic unknown_state no_later_version requests=<n>
//	agent-edit-share: diagnostic exact_class flagged_markdown_flagged=<n> flagged_markdown_not_flagged=<n> not_flagged_markdown_flagged=<n> not_flagged_markdown_not_flagged=<n>
//	agent-edit-share: diagnostic exact_class no_markdown=<n> refused=<n>
//
// The three `unknown_state` lines are over the requests the run counts under that reason, one
// count per request in each, and their shares are of those requests, written as the `share` line
// above writes a share. `before` and `after` are the class the layout's flag gives the parse of
// the stored markdown of the version standing at each request's two states: the before state,
// its before boundary, and the after state, the newest version cursor among its cursors - the
// version that request most plausibly wrote - or its newest cursor where no version stands above
// the before boundary. `current` is the class of the document's state today, folded from its
// stored updates and never read from markdown. `no_later_version` counts the requests whose
// document holds no version above that after state, whose current tree is therefore the state
// the edit left, apart from the margins the measurement cannot see.
//
// The `exact_class` lines are over the requests whose class is exact, flagged or not flagged,
// each of whose two states is one row of the table: the state's exact class, the flag of the
// tree the fold read, against the class of the same cursor's stored version markdown. A state no
// stored version stands at, and one whose markdown the parse refuses, is counted on the line
// beside the table and in no cell.
//
// The fixture seeds its documents as TestAgentEditShareCountsAndSharesTheFlaggedEdits seeds
// theirs (seedEditCostDocument) and drives no request of its own: every line is written as the
// access log would have written it, since the shapes below - a compaction that folded the
// request's range away, an update stored past the after boundary's margin, a version written
// after the request's own and an update no fold can apply - are rows no request of this test
// makes.
//
// Its fourteen documents are the paths a state is known through, each in a flagged and a
// not-flagged form:
//
//   - two compacted, whose state at the before boundary is read back from the markdown of the
//     version standing below the base;
//   - two whose every stored update was stored past the after boundary's margin, so that the one
//     state the request reads is that markdown;
//   - two with a version after the request's own, written at a cursor above the after boundary,
//     whose current state is no longer the state the edit left;
//   - one whose version markdown pmdoc refuses to parse, and one holding an update no fold can
//     apply, which is what the document's current state comes back as;
//   - six whose every state the fold reads, which is what gives a request an exact class: one of
//     each cell of the table, one whose after state no version stands at, and one whose markdown
//     the parse refuses.
func TestAgentEditShareDiagnosticCountsTheUnknownStates(t *testing.T) {
	// Not parallel: a run points the process's own stdin at the lines the command reads.
	ctx := context.Background()
	database := storetest.Open(t)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	seedEditCostIssue(t, ctx, database)

	// The window opens two minutes before the test and runs a day, as the measurement's own
	// test opens it: every line the test writes lies inside it.
	from := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	const hours = 24
	to := from.Add(hours * time.Hour)

	// The five shapes the fixture's documents are built from, each with the block a later
	// change rewrites last. `flagged` holds a code block whose language the renderer writes
	// right after the fence it chose, which the parse of that render reads back as the same
	// language: the live tree and the markdown both flagged. `added` holds the language
	// " ~note", whose leading space the parse trims, so the markdown is flagged where the live
	// tree is not. `front` holds a front-matter node that is not first, which never parses back
	// as one: the live tree is flagged and the markdown is not. `refused` holds an inline
	// `<!--`, whose render pmdoc refuses to parse at all.
	flagged := func(block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostCodeBlock("~note", "x := 1"), block)
	}
	plain := func(block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("A document of plain text.")), block)
	}
	added := func(block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostCodeBlock(" ~note", "x := 1"), block)
	}
	front := func(block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostText("Intro.")),
			editCostFrontmatter("---\n~~~\n---"), block)
	}
	refused := func(block *pmdoc.Node) *pmdoc.Node {
		return editCostDoc(editCostParagraph(editCostHTML("<!--")), block)
	}

	// Each document's version 1 is dated half an hour back, so it is the version the before
	// boundary reads (the span's start less 10 minutes 10 seconds), and a row stored beyond the
	// after boundary's margin of 15 minutes is stored 20 minutes ahead.
	const versionAgo = 30 * time.Minute
	beyondTheMargin := func() time.Time { return time.Now().UTC().Add(20 * time.Minute) }

	var order []string
	documents := map[string]editCostDocument{}
	rooms := map[string]*storedRoom{}
	seed := func(slug string, compacted bool, shape func(*pmdoc.Node) *pmdoc.Node) {
		t.Helper()
		marker := editCostDiagnosticMarker(slug)
		document := editCostDocument{
			slug: slug, name: slug + ".md", marker: marker, tree: shape(editCostEdited(marker)),
			compacted: compacted, versionAgo: versionAgo,
		}
		id, room := seedEditCostDocument(t, ctx, database, document)
		document.id = id
		order = append(order, slug)
		documents[slug], rooms[slug] = document, room
	}
	// change writes shape into the document's room and stores the update a room's flush writes
	// at storedAt, with the version a settlement writes for it where versioned says so.
	change := func(slug string, shape func(*pmdoc.Node) *pmdoc.Node, storedAt time.Time, versioned bool) {
		t.Helper()
		document := documents[slug]
		tree := shape(editCostChanged(document.marker))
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
	// request's states, and one holding an update no fold can apply, which is all its current
	// state can come back as.
	seed("refused-markdown", true, refused)
	change("refused-markdown", refused, byTheStoresClock, true)
	seed("current-refused", true, flagged)
	storeUnreadableUpdate(t, ctx, database, documents["current-refused"].id, beyondTheMargin())

	// The documents whose every state the fold reads, which is what gives a request an exact
	// class: one for each cell of the table, one whose after state no version stands at, and
	// one whose markdown the parse refuses.
	for slug, shape := range map[string]func(*pmdoc.Node) *pmdoc.Node{
		"exact-agree-flagged":    flagged,
		"exact-disagree-flagged": front,
		"exact-disagree-plain":   added,
		"exact-agree-plain":      plain,
		"exact-no-markdown":      plain,
		"exact-refused":          refused,
	} {
		seed(slug, false, shape)
		change(slug, shape, byTheStoresClock, slug != "exact-no-markdown")
	}
	slices.Sort(order)

	// One line per document, as the access log writes a successful agent edit of the id route.
	at := time.Now().UTC()
	const elapsed = 120 * time.Millisecond
	lines := make([]string, 0, len(order))
	for _, slug := range order {
		lines = append(lines, requestLine{
			at: at, elapsed: elapsed, method: http.MethodPost,
			route: "/api/v1/artifacts/{id}/edits", path: "/api/v1/artifacts/" + documents[slug].id + "/edits",
			callerKind: accesslog.KindSession, caller: editCostSession, status: http.StatusOK,
		}.text(t))
	}

	code, out := runAgentEditShare(t, env, strings.Join(lines, "\n")+"\n",
		"--from", from.Format(time.RFC3339), "--hours", fmt.Sprint(hours))
	// The first assertion: the subcommand's exit status. The base knows no `agent-edit-share`
	// and answers 2 with its unknown-subcommand message, which is the failure the verification
	// Job's outcome list holds for this test.
	if code != 1 {
		failAsExpectedAtBase(t, editCostCheck, "TestAgentEditShareDiagnosticCountsTheUnknownStates/the fixture's exit status",
			"the run over %d lines exited %d, want 1, the status of the verdict `fail` its shares give:\n%s", len(lines), code, out)
	}

	// Every line the command printed before this change, which the diagnostic leaves as it
	// was: the fourteen lines are fourteen agent edits of one route and one status, three of
	// them flagged by the states the fold read, three not flagged, and eight counted
	// `unknown_state`.
	for _, want := range []string{
		fmt.Sprintf("agent-edit-share: window from=%s to=%s hours=%d", from.Format(time.RFC3339), to.Format(time.RFC3339), hours),
		"agent-edit-share: lines read=14 requests=14 other=0",
		"agent-edit-share: request lines edits=14 other=0",
		"agent-edit-share: edit lines in_window=14 outside_window=0 other_routes=0",
		"agent-edit-share: route /api/v1/artifacts/{id}/edits lines=14",
		"agent-edit-share: status 200 lines=14",
		"agent-edit-share: agent edits=14 flagged=3 not_flagged=3 uncertain=8",
		"agent-edit-share: uncertain states_differ=0 unknown_state=8 no_state=0 caller_kind=0 non_200=0 reference=0",
		// 3 of 14 flagged, and 11 of 14 flagged or uncertain.
		"agent-edit-share: share low=0.21 high=0.79",
		"agent-edit-share: cause \"verbatim text\" flagged=3",
		"agent-edit-share: documents edited low=14 high=14",
		"agent-edit-share: flagged documents low=3 high=11",
		fmt.Sprintf("agent-edit-share: longest edit line elapsed_ms=%d", elapsed.Milliseconds()),
		"agent-edit-share: verdict fail",
		"agent-edit-share: residue a write transaction open longer than 10 minutes 10 seconds whose request's line ran no longer than 10 minutes",
		"agent-edit-share: residue a settlement, which is no request and writes no line of its own",
		"agent-edit-share: residue an update a room held unstored longer than 15 minutes after the request that saw it",
		"agent-edit-share: residue a change one process saw that another process's stored change masked before it was stored",
		"agent-edit-share: residue settlement duration: " + agentEditSettlementDuration,
	} {
		requireOutputLine(t, out, want)
	}

	// The diagnostic itself, which stands after every line above it:
	//
	//   - before: the four flagged documents whose before boundary holds markdown that parses
	//     back flagged, the three plain ones, and the refused one. No before boundary of this
	//     fixture stands without a version: the boundary is the last version dated before the
	//     span, or the stored base, whose state the fold reads, and a request whose every state
	//     the fold reads is counted under no reason at all.
	//   - after: the two `markdown-only` documents and the two with a later version hold a
	//     version at their after state; the two compacted ones and the one holding an
	//     unreadable update stand at the base, which no version records; the refused one is
	//     refused at both states.
	//   - current: the fold of each document's whole stored history, which the later change of
	//     the two `later-version` documents turned over, and which the unreadable update
	//     refuses.
	//   - no_later_version: every one of the eight but the two with a version above their after
	//     state.
	//   - the table: one cell for each of the four exact documents, a cell and the no-markdown
	//     line for the one whose after state no version stands at, and two refusals.
	diagnostic := []string{
		"agent-edit-share: diagnostic unknown_state before flagged=4 not_flagged=3 no_markdown=0 refused=1 share_flagged=0.50 share_not_flagged=0.38",
		"agent-edit-share: diagnostic unknown_state after flagged=2 not_flagged=2 no_markdown=3 refused=1 share_flagged=0.25 share_not_flagged=0.25",
		"agent-edit-share: diagnostic unknown_state current flagged=4 not_flagged=3 no_state=0 refused=1 share_flagged=0.50 share_not_flagged=0.38",
		"agent-edit-share: diagnostic unknown_state no_later_version requests=6",
		"agent-edit-share: diagnostic exact_class flagged_markdown_flagged=2 flagged_markdown_not_flagged=2 not_flagged_markdown_flagged=2 not_flagged_markdown_not_flagged=3",
		"agent-edit-share: diagnostic exact_class no_markdown=1 refused=2",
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
}

// editCostDiagnosticMarker is the word the last block of the diagnostic fixture's document named
// slug carries, which no line of the output may hold.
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
// the row the stored-order check's refusal of an update names: the document's current state
// comes back refused, with no tree.
func storeUnreadableUpdate(t *testing.T, ctx context.Context, database *store.Store, artifactID string, storedAt time.Time) {
	t.Helper()
	unreadable := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at)
		select $1, coalesce(max(version), 0) + 1, $2, true, $3::timestamptz
		from doc_updates where artifact_id = $1
	`, artifactID, unreadable, storedAt); err != nil {
		t.Fatalf("store an unreadable update of %s: %v", artifactID, err)
	}
}
