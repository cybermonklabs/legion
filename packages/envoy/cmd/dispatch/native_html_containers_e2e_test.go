//go:build e2e

package main

// The live proof that the native writer keeps a paragraph's multiline HTML in its list item through
// the actual service, and of what that change does to versions, approvals and builds serving one
// database. It runs the envoy-dispatch binaries scripts/e2e/native-html-containers.sh built from
// named commits (the output candidate, the released control and, where given, the preparation, the
// pre-preparation and a legacy producer), each on Postgres databases of its own, writes the four
// witness trees of pmdoc's TestAWordsParagraphBeforeAnHTMLBlockInAnItemKeepsBothBlocks through real
// document rooms, and judges every read against this checkout's pmdoc, which it first holds to the
// output commit's files. Each assertion is one CHECK line in the evidence directory's checks.txt:
// PASS, FAIL, or UNRUN for a row whose build was not given. The rig is in
// native_html_containers_rig_e2e_test.go; scripts/e2e/docs/native-html-containers.md says what
// each line proves.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// nhcPlainMarkdown is every leg document's first text: the witness list without its HTML, which a
// room peer then turns into a witness tree.
const nhcPlainMarkdown = "Before\n\n- left\n- Zed\n- right\n\nAfter\n"

// nhcWitness is one witness tree of pmdoc's
// TestAWordsParagraphBeforeAnHTMLBlockInAnItemKeepsBothBlocks: a list whose middle item holds a
// words paragraph and a paragraph of one multiline HTML value, and in two of them a sublist after
// it. That test's mixed row is a control of the writer, not a witness, and is not here.
type nhcWitness struct {
	slug, name, html string
	sublist          bool
}

var nhcWitnesses = []nhcWitness{
	{slug: "pre", name: "pre", html: "<pre>\ncode\n</pre>"},
	{slug: "kind6-sublist", name: "kind 6 before a sublist", html: "<div>\nbody\n</div>", sublist: true},
	{slug: "kind7-sublist", name: "kind 7 before a sublist", html: "<span>\nbody\n</span>", sublist: true},
	{slug: "kind7-last", name: "kind 7 as the last child", html: "<span>\nbody\n</span>"},
}

// tree is the witness tree, built as that test builds it, block ids and all.
func (w nhcWitness) tree() *pmdoc.Node {
	children := []*pmdoc.Node{
		nhcParagraph("words", "Zed"),
		nhcWithID("html", &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(w.html)}}},
		}}),
	}
	if w.sublist {
		children = append(children, nhcBulletList("sublist", nhcListItem(false, nhcParagraph("child", "child"))))
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		nhcParagraph("before", "Before"),
		nhcBulletList("list",
			nhcListItem(false, nhcParagraph("left", "left")),
			nhcListItem(true, children...),
			nhcListItem(false, nhcParagraph("right", "right")),
		),
		nhcParagraph("after", "After"),
	}}
}

func nhcWithID(id string, node *pmdoc.Node) *pmdoc.Node {
	node.Attrs.BlockID = pmdoc.Some(id)
	return node
}

func nhcParagraph(id, text string) *pmdoc.Node {
	return nhcWithID(id, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}})
}

func nhcBulletList(id string, items ...*pmdoc.Node) *pmdoc.Node {
	return nhcWithID(id, &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: items})
}

func nhcListItem(spread bool, children ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{
		Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(spread),
	}}, Children: children}
}

// nhcInstall replaces the document with w's tree.
func nhcInstall(w nhcWitness) func(*pmdoc.Node) (*pmdoc.Node, error) {
	return func(*pmdoc.Node) (*pmdoc.Node, error) { return w.tree(), nil }
}

// The texts of the missing inputs, as every row that needs one names it.
const (
	nhcNeedsPreparation = "needs --preparation (LINUX-3832's preparation build)"
	nhcNeedsLegacy      = "needs --legacy-producer (a build from before migration 0041_document_update_classes, the only producer of authentic case-B state)"
)

func TestNativeHTMLContainers(t *testing.T) {
	run := newNHCRun(t)
	run.requireExpectedBytes(t)
	t.Run("cases", func(t *testing.T) {
		if run.mode != "rollout" {
			t.Run("service", func(t *testing.T) {
				t.Parallel()
				nhcService(t, run)
			})
		}
		if run.mode != "service" {
			t.Run("rollout", func(t *testing.T) {
				t.Parallel()
				nhcRollout(t, run)
			})
		}
	})
}

// ───── service mode ────────────────────────────────────────────────────────

// nhcService runs S1 to S7: each leg on a database of its own at once, then the lines that compare
// the output build's legs with the released control's.
func nhcService(t *testing.T, run *nhcRun) {
	output, control, legacy := run.builds["output"], run.builds["control"], run.builds["legacy-producer"]
	var witnessOutput, witnessControl *nhcWitnessRun
	var retained, caseA, caseB [2]*nhcApprovalRun
	t.Run("legs", func(t *testing.T) {
		t.Run("S1-S2 output", func(t *testing.T) {
			t.Parallel()
			witnessOutput = nhcWitnessLeg(t, run, output)
		})
		t.Run("S1-S2 control", func(t *testing.T) {
			t.Parallel()
			witnessControl = nhcWitnessLeg(t, run, control)
		})
		t.Run("S3", func(t *testing.T) {
			t.Parallel()
			nhcStampLeg(t, run, control, output)
		})
		for i, to := range []*nhcBuild{output, control} {
			t.Run("S4-S5 control-to-"+to.Role, func(t *testing.T) {
				t.Parallel()
				retained[i] = nhcApprovalLeg(t, run, "S4", nhcRetained, control, to)
			})
			t.Run("S6 control-to-"+to.Role, func(t *testing.T) {
				t.Parallel()
				caseA[i] = nhcApprovalLeg(t, run, "S6", nhcCaseA, control, to)
			})
			if legacy != nil {
				t.Run("S7 legacy-producer-to-"+to.Role, func(t *testing.T) {
					t.Parallel()
					caseB[i] = nhcApprovalLeg(t, run, "S7", nhcCaseB, legacy, to)
				})
			}
		}
	})
	t.Run("comparisons", func(t *testing.T) {
		nhcCompareVersionBlocks(t, run, witnessOutput, witnessControl)
		nhcCompareApprovals(t, run, "S5", nhcRetained, retained)
		nhcCompareApprovals(t, run, "S6", nhcCaseA, caseA)
		if legacy != nil {
			nhcCompareApprovals(t, run, "S7", nhcCaseB, caseB)
			return
		}
		checks := run.plan(t)
		for _, name := range nhcApprovalLineNames("S7", nhcCaseB, "legacy-producer-to-output") {
			run.caseBUnavailable(t, checks, name)
		}
		for _, name := range nhcApprovalLineNames("S7", nhcCaseB, "legacy-producer-to-control") {
			run.caseBUnavailable(t, checks, name)
		}
		for _, step := range nhcComparedSteps(nhcCaseB) {
			run.caseBUnavailable(t, checks, "S7/"+step+"/follows-control")
		}
	})
}

// caseBUnavailable writes name, a row that needs the legacy producer the run lacks: failed, naming
// why, where one was given and could not be built; not run, naming the input, where none was given.
func (run *nhcRun) caseBUnavailable(t *testing.T, checks *nhcChecks, name string) {
	t.Helper()
	if why := run.unbuilt["legacy-producer"]; why != "" {
		checks.verdict(t, name, []string{why}, "")
		return
	}
	checks.unrun(t, name, nhcNeedsLegacy)
}

// nhcWitnessRow is what one witness document's leg read, for the comparisons.
type nhcWitnessRow struct {
	installed nhcExpected
	want      nhcExpected
	// versions is each capture's version read with its blocks: "snapshot" and "named".
	versions map[string]nhcText
}

type nhcWitnessRun struct {
	rows map[string]*nhcWitnessRow
}

// nhcReadSteps are the reads of S1 at each point of a witness document's life, in order: right
// after the install, after an update to a later paragraph (an incremental render), after the rooms
// close (a room reload) and after the process restarts.
var nhcReadSteps = []string{
	"fresh/text", "fresh/text-blocks", "fresh/blocks", "fresh/display",
	"incremental/text-blocks",
	"reload/text", "reload/text-blocks",
	"restart/text", "restart/text-blocks", "restart/blocks", "restart/display",
}

// nhcWitnessLeg is S1 and S2 on one build: each witness tree installed through a room, read with
// and without blocks, its blocks and its display tree, then after an update to a later paragraph,
// after the rooms close and after a restart; then a snapshot and a named version of each, each read
// with its display tree and with its blocks. On the output build every read must hold the tree; on
// the control build, the negative control, the reads are kept and the text must lose a whole value
// or its holder.
func nhcWitnessLeg(t *testing.T, run *nhcRun, build *nhcBuild) *nhcWitnessRun {
	output := build.Role == "output"
	var names []string
	for _, w := range nhcWitnesses {
		if !output {
			names = append(names, "S1/"+w.slug+"/control-loses-value-or-holder")
			continue
		}
		for _, step := range nhcReadSteps {
			names = append(names, "S1/"+w.slug+"/"+step)
		}
		names = append(names, "S2/"+w.slug+"/snapshot/version", "S2/"+w.slug+"/named/version")
	}
	checks := run.plan(t, names...)
	result := &nhcWitnessRun{rows: map[string]*nhcWitnessRow{}}
	checks.step("making the leg's database")
	leg := run.newLeg(t, "S1S2-"+build.Role, build, false)
	checks.step("starting the " + build.Role + " build")
	server := leg.start(t, build)
	leg.setUp(t, server)
	ids := map[string]string{}
	peers := map[string]*nhcPeer{}
	for _, w := range nhcWitnesses {
		row := &nhcWitnessRow{versions: map[string]nhcText{}}
		result.rows[w.slug] = row
		checks.step("installing the " + w.name + " tree through a room of the " + build.Role + " build")
		id := leg.document(t, server, "witness-"+w.slug+".md", nhcPlainMarkdown)
		ids[w.slug] = id
		peer := server.dial(t, id, crdt.New())
		peers[w.slug] = peer
		peer.edit(t, "install the "+w.name+" tree", nhcInstall(w))
		peer.barrier(t)
		leg.awaitDurable(t, id, peer.doc)
		row.installed = nhcExpect(t, peer.tree(t))
		checks.step("reading the " + w.name + " document as installed")
		nhcReadAll(t, checks, server, output, "S1/"+w.slug+"/fresh", id, row.installed)
		checks.step("updating the paragraph after the list of the " + w.name + " document")
		peer.edit(t, "update the paragraph after the list", nhcAppendToLast(" edited"))
		peer.barrier(t)
		leg.awaitDurable(t, id, peer.doc)
		row.want = nhcExpect(t, peer.tree(t))
		nhcReadText(t, checks, server, output, "S1/"+w.slug+"/incremental/text-blocks", id, row.want, true, false)
	}
	checks.step("settling every document (its last peer leaves) and closing every room (the quiesce hook)")
	for _, w := range nhcWitnesses {
		leg.settle(t, peers[w.slug])
	}
	server.quiesce(t)
	for _, w := range nhcWitnesses {
		row := result.rows[w.slug]
		nhcReadText(t, checks, server, output, "S1/"+w.slug+"/reload/text", ids[w.slug], row.want, false, false)
		nhcReadText(t, checks, server, output, "S1/"+w.slug+"/reload/text-blocks", ids[w.slug], row.want, true, false)
	}
	checks.step("restarting the " + build.Role + " build")
	server.stop(t)
	server = leg.start(t, build)
	for _, w := range nhcWitnesses {
		row := result.rows[w.slug]
		reads := nhcReadAll(t, checks, server, output, "S1/"+w.slug+"/restart", ids[w.slug], row.want)
		if !output {
			nhcControlLoses(t, checks, w, row, reads)
		}
	}
	for _, w := range nhcWitnesses {
		row := result.rows[w.slug]
		id := ids[w.slug]
		checks.step("taking a snapshot of the " + w.name + " document")
		captured := map[string]int{"snapshot": server.snapshot(t, "S2-"+w.slug+"-snapshot", id, "After")}
		checks.step("naming a version of the " + w.name + " document")
		captured["named"] = server.namedVersion(t, "S2-"+w.slug+"-named", id)
		for _, capture := range []string{"snapshot", "named"} {
			name := "S2/" + w.slug + "/" + capture + "/version"
			read := server.version(t, name, id, captured[capture], false)
			row.versions[capture] = server.version(t, name+"-blocks", id, captured[capture], true)
			if !output {
				continue
			}
			var problems []string
			if read.status != http.StatusOK {
				problems = append(problems, fmt.Sprintf("version %d answered %d %s", captured[capture], read.status, read.code))
			} else {
				if read.Markdown != row.want.markdown {
					problems = append(problems, fmt.Sprintf("version %d stores %q, want the in-process rendering %q", captured[capture], read.Markdown, row.want.markdown))
				}
				problems = append(problems, nhcReadingProblems(read.Markdown, pmdoc.DisplayVersion, row.want)...)
				problems = append(problems, nhcTreeProblems(read.MarkdownTree, row.want)...)
			}
			checks.verdict(t, name, problems, fmt.Sprintf("version %d: %s", captured[capture], nhcHolds(row.want)))
		}
	}
	return result
}

// nhcReadAll makes the four reads of one point of S1: the text, the text with its blocks, the
// blocks and the text's display tree. It answers the text read and the display read.
func nhcReadAll(t *testing.T, checks *nhcChecks, server *nhcServer, output bool, prefix, id string, want nhcExpected) [2]nhcText {
	t.Helper()
	text := nhcReadText(t, checks, server, output, prefix+"/text", id, want, false, false)
	nhcReadText(t, checks, server, output, prefix+"/text-blocks", id, want, true, false)
	answer, blocks := server.blocks(t, prefix+"/blocks", id)
	if output {
		var problems []string
		if answer.status != http.StatusOK {
			problems = append(problems, "answered "+answer.String())
		} else {
			problems = nhcBlockProblems(want.markdown, blocks, want)
		}
		checks.verdict(t, prefix+"/blocks", problems, fmt.Sprintf("%d blocks, each the block, range and token of the in-process rendering", len(blocks)))
	}
	display := nhcReadText(t, checks, server, output, prefix+"/display", id, want, false, true)
	return [2]nhcText{text, display}
}

// nhcReadText reads the document's text, with its blocks where blocks is set and its display tree
// where trees is set, and on the output build holds it to the tree the room holds.
func nhcReadText(t *testing.T, checks *nhcChecks, server *nhcServer, output bool, name, id string, want nhcExpected, blocks, trees bool) nhcText {
	t.Helper()
	read := server.text(t, name, id, blocks, trees)
	if !output {
		return read
	}
	var problems []string
	switch {
	case read.status != http.StatusOK:
		problems = append(problems, fmt.Sprintf("answered %d %s", read.status, read.code))
	case blocks && read.Blocks == nil:
		problems = append(problems, "answered no blocks for ?blocks=true")
	default:
		var listed *[]nhcBlock
		if blocks {
			listed = read.Blocks
		}
		problems = nhcTextProblems(read.Markdown, read.Token, listed, want)
		if trees {
			problems = append(problems, nhcTreeProblems(read.MarkdownTree, want)...)
		}
	}
	checks.verdict(t, name, problems, nhcHolds(want))
	return read
}

// nhcControlLoses is S1's negative control on one witness: the released control's text, read as a
// reader is shown it, and the display tree the control serves after its restart, each lose a whole
// value or the holder the room's tree gives it.
func nhcControlLoses(t *testing.T, checks *nhcChecks, w nhcWitness, row *nhcWitnessRow, reads [2]nhcText) {
	t.Helper()
	name := "S1/" + w.slug + "/control-loses-value-or-holder"
	text, display := reads[0], reads[1]
	if text.status != http.StatusOK || display.status != http.StatusOK {
		checks.verdict(t, name, []string{fmt.Sprintf("the control's reads answered %d %s and %d %s", text.status, text.code, display.status, display.code)}, "")
		return
	}
	shown := nhcPlacements(nhcTreeNode(pmdoc.ReadForDisplay(text.Markdown, pmdoc.DisplayLatest)))
	var problems []string
	if slices.Equal(shown, row.want.placements) {
		problems = append(problems, fmt.Sprintf("the display reading of the control's text %q keeps every value in its holder: %s", text.Markdown, strings.Join(shown, "; ")))
	}
	var served nhcDisplayJSON
	servedErr := errors.New("the control answered no markdown_tree")
	if len(display.MarkdownTree) > 0 {
		servedErr = json.Unmarshal(display.MarkdownTree, &served)
	}
	if servedErr != nil {
		problems = append(problems, "the control's markdown_tree: "+servedErr.Error())
	} else if placed := nhcPlacements(served.node()); slices.Equal(placed, row.want.placements) {
		problems = append(problems, "the control's markdown_tree keeps every value in its holder: "+strings.Join(placed, "; "))
	}
	checks.verdict(t, name, problems, fmt.Sprintf("the control writes %q; its reading and its markdown_tree place the HTML as %s, where the room's tree places it as %s",
		text.Markdown, strings.Join(shown, "; "), strings.Join(row.want.placements, "; ")))
}

// nhcCompareVersionBlocks is S2's read of each captured version with its blocks on the output
// build: either it holds the tree, or it is the same strict refusal the released control answers,
// recorded as a refusal and never as content kept.
func nhcCompareVersionBlocks(t *testing.T, run *nhcRun, output, control *nhcWitnessRun) {
	var names []string
	for _, w := range nhcWitnesses {
		for _, capture := range []string{"snapshot", "named"} {
			names = append(names, "S2/"+w.slug+"/"+capture+"/version-blocks")
		}
	}
	checks := run.plan(t, names...)
	for _, w := range nhcWitnesses {
		for _, capture := range []string{"snapshot", "named"} {
			name := "S2/" + w.slug + "/" + capture + "/version-blocks"
			outRow, ctlRow := nhcWitnessRowOf(output, w.slug), nhcWitnessRowOf(control, w.slug)
			if outRow == nil || ctlRow == nil {
				checks.verdict(t, name, []string{"a witness leg stopped before it read this version"}, "")
				continue
			}
			out, outRead := outRow.versions[capture]
			ctl, ctlRead := ctlRow.versions[capture]
			if !outRead || !ctlRead {
				checks.verdict(t, name, []string{"a witness leg stopped before it read this version"}, "")
				continue
			}
			var problems []string
			passed := ""
			switch {
			case out.status == http.StatusOK:
				if out.Markdown != outRow.want.markdown {
					problems = append(problems, fmt.Sprintf("the version read with blocks answers %q, want the in-process rendering %q", out.Markdown, outRow.want.markdown))
				}
				problems = append(problems, nhcReadingProblems(out.Markdown, pmdoc.DisplayVersion, outRow.want)...)
				problems = append(problems, nhcTreeProblems(out.MarkdownTree, outRow.want)...)
				passed = nhcHolds(outRow.want)
			case out.status == ctl.status && out.code == ctl.code:
				passed = fmt.Sprintf("refused %d %s, as the released control refuses the same read: a strict refusal preserved, recorded as a refusal and not as content kept", out.status, out.code)
			default:
				problems = append(problems, fmt.Sprintf("the output build answers %d %s where the released control answers %d %s", out.status, out.code, ctl.status, ctl.code))
			}
			checks.verdict(t, name, problems, passed)
		}
	}
}

func nhcWitnessRowOf(run *nhcWitnessRun, slug string) *nhcWitnessRow {
	if run == nil {
		return nil
	}
	return run.rows[slug]
}

// ───── S3: render stamps ───────────────────────────────────────────────────

// nhcStamps are the renderer stamps S3 sets on a stored version, by name: older and newer than
// this renderer, and none. The matching stamp is its own step.
var nhcStamps = []string{"older", "newer", "null"}

func nhcStampValue(name string) *int {
	switch name {
	case "older":
		older := pmdoc.RendererVersion - 1
		return &older
	case "newer":
		newer := pmdoc.RendererVersion + 1
		return &newer
	case "matching":
		matching := pmdoc.RendererVersion
		return &matching
	}
	return nil
}

// nhcStampLeg is S3. The released control writes an affected document (the pre witness) and an
// unaffected one through rooms and settles each, so each latest version holds the control's
// rendering under its stamp. The output build then serves with a resident room of each, and each
// latest version's renderer stamp is set by SQL older, newer and null: each text read must render
// from the room, the affected one's answer is not the stored text of the other renderer, and every
// answer holds the consistency assertion. With the matching stamp the read may serve stored bytes:
// the control's bytes under the matching stamp are a stored text of another renderer served with
// the current token, which the consistency assertion must reject (the live negative control), and a
// version the output build writes itself must read consistent. The assertion is also proved to
// reject the pair of the control's stored text and the output build's current blocks and token.
func nhcStampLeg(t *testing.T, run *nhcRun, control, output *nhcBuild) {
	var names []string
	for _, doc := range []string{"affected", "unaffected"} {
		for _, stamp := range []string{"older", "newer", "null", "matching"} {
			names = append(names, "S3/"+doc+"/"+stamp+"/text", "S3/"+doc+"/"+stamp+"/text-blocks")
		}
	}
	names = append(names, "S3/negative-control/live-mislabelled-stamp", "S3/negative-control/stored-text-with-current-offsets")
	checks := run.plan(t, names...)
	checks.step("making the leg's database")
	leg := run.newLeg(t, "S3", control, false)
	checks.step("writing the two documents on the control build")
	ctl := leg.start(t, control)
	leg.setUp(t, ctl)
	ids := map[string]string{
		"affected":   leg.document(t, ctl, "stamp-affected.md", nhcPlainMarkdown),
		"unaffected": leg.document(t, ctl, "stamp-unaffected.md", nhcPlainMarkdown),
	}
	changes := map[string]func(*pmdoc.Node) (*pmdoc.Node, error){
		"affected":   nhcInstall(nhcWitnesses[0]),
		"unaffected": nhcAppendToLast(" unaffected"),
	}
	for _, doc := range []string{"affected", "unaffected"} {
		peer := ctl.dial(t, ids[doc], crdt.New())
		peer.edit(t, "write the "+doc+" document", changes[doc])
		peer.barrier(t)
		leg.awaitDurable(t, ids[doc], peer.doc)
		leg.settle(t, peer)
	}
	stored := map[string]nhcStoredVersion{}
	for _, doc := range []string{"affected", "unaffected"} {
		stored[doc] = leg.latestVersion(t, "S3-"+doc+"-control-version", ids[doc])
		if stored[doc].Markdown == nil {
			t.Fatalf("the control's latest version of the %s document stores no markdown", doc)
		}
	}
	ctl.stop(t)
	checks.step("serving the documents on the output build")
	out := leg.start(t, output)
	var affectedWant nhcExpected
	var affectedBlocks nhcText
	for _, doc := range []string{"affected", "unaffected"} {
		id := ids[doc]
		peer := out.dial(t, id, crdt.New())
		want := nhcExpect(t, peer.tree(t))
		controlBytes := *stored[doc].Markdown
		read := func(stamp string, blocks bool) nhcText {
			suffix := "/text"
			if blocks {
				suffix = "/text-blocks"
			}
			return out.text(t, "S3/"+doc+"/"+stamp+suffix, id, blocks, false)
		}
		judge := func(name string, answer nhcText, blocks bool, rendered bool) nhcText {
			var problems []string
			if answer.status != http.StatusOK {
				problems = append(problems, fmt.Sprintf("answered %d %s", answer.status, answer.code))
			} else {
				var listed *[]nhcBlock
				if blocks {
					listed = answer.Blocks
					if listed == nil {
						problems = append(problems, "answered no blocks for ?blocks=true")
					}
				}
				problems = append(problems, nhcTextProblems(answer.Markdown, answer.Token, listed, want)...)
				if rendered && controlBytes != want.markdown && answer.Markdown == controlBytes {
					problems = append(problems, "served the stored text of another renderer where the stamp is not this renderer's")
				}
			}
			passed := nhcHolds(want)
			if rendered && controlBytes != want.markdown {
				passed = "rendered from the room, not the stored text of the control's renderer: " + passed
			}
			checks.verdict(t, name, problems, passed)
			return answer
		}
		for _, stamp := range nhcStamps {
			checks.step("reading the " + doc + " document under the " + stamp + " stamp")
			leg.setRenderer(t, id, stored[doc].Number, nhcStampValue(stamp))
			judge("S3/"+doc+"/"+stamp+"/text", read(stamp, false), false, true)
			judged := judge("S3/"+doc+"/"+stamp+"/text-blocks", read(stamp, true), true, true)
			if doc == "affected" && stamp == "older" {
				affectedWant, affectedBlocks = want, judged
			}
		}
		checks.step("reading the " + doc + " document under the matching stamp")
		leg.setRenderer(t, id, stored[doc].Number, nhcStampValue("matching"))
		if doc == "affected" {
			mislabelled := out.text(t, "S3/negative-control/live-mislabelled-stamp", id, false, false)
			rejected := nhcTextProblems(mislabelled.Markdown, mislabelled.Token, nil, want)
			var problems []string
			switch {
			case mislabelled.status != http.StatusOK:
				problems = append(problems, fmt.Sprintf("answered %d %s", mislabelled.status, mislabelled.code))
			case mislabelled.Markdown != controlBytes:
				problems = append(problems, fmt.Sprintf("did not serve the stored bytes under the matching stamp (answered %q; the stored row: renderer %v, head %v, row %v), so no stored text of another renderer reached the assertion",
					mislabelled.Markdown, nhcIntText(stored[doc].Renderer), nhcInt64Text(stored[doc].Head), nhcStringText(stored[doc].Row)))
			case len(rejected) == 0:
				problems = append(problems, "the consistency assertion accepted the control's stored text served with the current token")
			}
			checks.verdict(t, "S3/negative-control/live-mislabelled-stamp", problems,
				"the control's stored text served under the matching stamp with the current token is rejected: "+strings.Join(rejected, "; "))
			number := out.namedVersion(t, "S3-affected-named", id)
			written := leg.latestVersion(t, "S3-affected-output-version", id)
			if written.Number != number || written.Renderer == nil || *written.Renderer != pmdoc.RendererVersion {
				t.Fatalf("the output build's named version %d is stamped %s, want renderer %d", number, nhcIntText(written.Renderer), pmdoc.RendererVersion)
			}
		}
		judge("S3/"+doc+"/matching/text", read("matching", false), false, false)
		judge("S3/"+doc+"/matching/text-blocks", read("matching", true), true, false)
		peer.close()
	}
	checks.step("proving the consistency assertion rejects another renderer's stored text with the current offsets and token")
	var problems []string
	rejected := []string{}
	switch {
	case affectedBlocks.Blocks == nil:
		problems = append(problems, "the output build's read under the older stamp answered no blocks to pair")
	case *stored["affected"].Markdown == affectedWant.markdown:
		problems = append(problems, "the control's stored text is the output build's rendering, so the pair would be no other renderer's")
	default:
		rejected = nhcTextProblems(*stored["affected"].Markdown, affectedBlocks.Token, affectedBlocks.Blocks, affectedWant)
		if len(rejected) == 0 {
			problems = append(problems, "the assertion accepted the control's stored text with the output build's current blocks and token")
		}
	}
	checks.verdict(t, "S3/negative-control/stored-text-with-current-offsets", problems,
		"the control's stored text with the output build's current blocks and token is rejected: "+strings.Join(rejected, "; "))
}

func nhcIntText(n *int) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprint(*n)
}

func nhcInt64Text(n *int64) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprint(*n)
}

func nhcStringText(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

// ───── S4 to S7: approvals across the renderer change ──────────────────────

// nhcHistory is the history of a leg's approved documents: retained (the version cursor's replay
// point is still stored), case A (a compaction folded past it), or case B (migration
// 0041_document_update_classes backfilled the cursor over an unversioned content change).
type nhcHistory int

const (
	nhcRetained nhcHistory = iota
	nhcCaseA
	nhcCaseB
)

// nhcStep is one step's outcome on a document: the versions it wrote, the document's approval after
// it, and the status of the step's own write where it has one.
type nhcStep struct {
	Name     string
	Versions int
	Approval nhcApproval
	Status   int
	Code     string
}

func (s nhcStep) String() string {
	text := fmt.Sprintf("%d version(s) written, approval %s", s.Versions, s.Approval)
	if s.Status != 0 {
		text += fmt.Sprintf(", answered %d %s", s.Status, s.Code)
	}
	return text
}

// nhcApprovalRun is one approval leg's steps, in order.
type nhcApprovalRun struct {
	label    string
	steps    []nhcStep
	complete bool
}

func (r *nhcApprovalRun) step(name string) (nhcStep, bool) {
	if r == nil {
		return nhcStep{}, false
	}
	for _, step := range r.steps {
		if step.Name == name {
			return step, true
		}
	}
	return nhcStep{}, false
}

// nhcRestoreStepNames are the steps of S5 on a document whose approval stands: a change through a
// room, its revert to the approved tree through a room, a change and its restore through the edits
// route, and an upload of the approved text, which is the supported restore of a version.
var nhcRestoreStepNames = []string{"change", "revert-to-approved", "edit", "edit-restore", "upload-restore"}

// nhcComparedSteps are the steps whose outcome on the output build must follow the released
// control's.
func nhcComparedSteps(history nhcHistory) []string {
	steps := []string{"type-and-undo"}
	if history == nhcCaseB {
		steps = append([]string{"genuine-change"}, steps...)
	}
	return append(steps, nhcRestoreStepNames...)
}

// nhcApprovalLineNames are the lines one approval leg writes itself.
func nhcApprovalLineNames(prefix string, history nhcHistory, label string) []string {
	var names []string
	if history != nhcRetained {
		names = append(names, prefix+"/"+label+"/established")
	}
	if history == nhcCaseB {
		names = append(names, prefix+"/"+label+"/genuine-change/versioned", prefix+"/"+label+"/genuine-change/approval-not-carried")
	}
	return append(names, prefix+"/"+label+"/type-and-undo/no-version", prefix+"/"+label+"/type-and-undo/approval-unchanged")
}

// nhcApproved is an approved document a leg's history made.
type nhcApproved struct {
	id, name         string
	approvedVersion  int
	approvedMarkdown string
	approvedTree     *pmdoc.Node
	cursor           int64
}

// nhcApprovalLeg is one leg of S4 and S5 (retained), S6 (case A) or S7 (case B): from writes and a
// person approves two documents under the history, and to then serves them. On the first, a room
// peer types one character and undoes it, the stored updates are waited for, a quote-anchored
// comment takes a snapshot and the rooms close, which settles the document: no version may be
// written and the approval must be unchanged. On the second the S5 steps run. In case B the
// unversioned change is a genuine change, which the first snapshot and settlement must version.
func nhcApprovalLeg(t *testing.T, run *nhcRun, prefix string, history nhcHistory, from, to *nhcBuild) *nhcApprovalRun {
	label := from.Role + "-to-" + to.Role
	checks := run.plan(t, nhcApprovalLineNames(prefix, history, label)...)
	result := &nhcApprovalRun{label: label}
	checks.step("making the leg's database")
	leg := run.newLeg(t, prefix+"-"+label, from, false)
	docs := leg.establish(t, checks, history, from, to, prefix+"/"+label)
	checks.step("starting the " + to.Role + " build")
	server := leg.start(t, to)
	first, second := docs[0], docs[1]
	if history == nhcCaseB {
		checks.step("taking a snapshot over the backfilled cursor")
		before := leg.versionCount(t, first.id)
		live := server.text(t, prefix+"-genuine-change-live", first.id, false, false)
		server.snapshot(t, prefix+"-genuine-change-snapshot", first.id, "After")
		approval := server.approval(t, prefix+"-genuine-change-approval", first.id)
		latest := leg.latestVersion(t, prefix+"-genuine-change-versions", first.id)
		step := nhcStep{Name: "genuine-change", Versions: leg.versionCount(t, first.id) - before, Approval: approval}
		result.steps = append(result.steps, step)
		var versioned []string
		if step.Versions == 0 {
			versioned = append(versioned, "no version was written for the unversioned content change: it was declared unchanged by its backfilled cursor")
		} else if latest.Markdown == nil || *latest.Markdown != live.Markdown {
			versioned = append(versioned, fmt.Sprintf("version %d stores %s, not the live text %q", latest.Number, nhcStringText(latest.Markdown), live.Markdown))
		}
		checks.verdict(t, prefix+"/"+label+"/genuine-change/versioned", versioned, step.String())
		var carried []string
		if approval.State == "approved" {
			carried = append(carried, "the approval of the text before the change stands over the changed text: "+approval.String())
		}
		checks.verdict(t, prefix+"/"+label+"/genuine-change/approval-not-carried", carried, step.String())
	}
	checks.step("typing and undoing a character through a room of the " + to.Role + " build")
	before := server.approval(t, prefix+"-type-and-undo-before", first.id)
	count := leg.versionCount(t, first.id)
	peer := server.dial(t, first.id, crdt.New())
	nhcTypeAndUndo(t, peer)
	peer.barrier(t)
	leg.awaitDurable(t, first.id, peer.doc)
	checks.step("taking a snapshot and settling it on the " + to.Role + " build")
	server.snapshot(t, prefix+"-type-and-undo-snapshot", first.id, "After")
	leg.settle(t, peer)
	after := server.approval(t, prefix+"-type-and-undo-after", first.id)
	versions := leg.versions(t, prefix+"-type-and-undo-versions", first.id)
	step := nhcStep{Name: "type-and-undo", Versions: len(versions) - count, Approval: after}
	result.steps = append(result.steps, step)
	var written []string
	if step.Versions != 0 {
		var spelled []string
		for _, version := range versions[count:] {
			spelled = append(spelled, fmt.Sprintf("version %d (renderer %s) stores %s", version.Number, nhcIntText(version.Renderer), nhcStringText(version.Markdown)))
		}
		written = append(written, fmt.Sprintf("the type-and-undo, its snapshot and its settlement wrote %d version(s) of unchanged content: %s", step.Versions, strings.Join(spelled, "; ")))
	}
	checks.verdict(t, prefix+"/"+label+"/type-and-undo/no-version", written, step.String())
	var moved []string
	if !after.equal(before) {
		moved = append(moved, fmt.Sprintf("the approval was %s and is %s", before, after))
	}
	checks.verdict(t, prefix+"/"+label+"/type-and-undo/approval-unchanged", moved, "approval "+after.String())
	result.steps = append(result.steps, nhcRestoreSteps(t, checks, leg, server, second)...)
	result.complete = true
	return result
}

// nhcRestoreSteps runs the S5 steps on doc and answers each one's outcome. Each step ends with the
// rooms closed, which settles what it changed.
func nhcRestoreSteps(t *testing.T, checks *nhcChecks, leg *nhcLeg, server *nhcServer, doc *nhcApproved) []nhcStep {
	t.Helper()
	measure := func(name string, act func() (int, string)) nhcStep {
		checks.step("running the " + name + " step on the " + server.build.Role + " build")
		count := leg.versionCount(t, doc.id)
		status, code := act()
		leg.settleThroughRoom(t, server, doc.id)
		approval := server.approval(t, name+"-approval", doc.id)
		leg.versions(t, name+"-versions", doc.id)
		return nhcStep{Name: name, Versions: leg.versionCount(t, doc.id) - count, Approval: approval, Status: status, Code: code}
	}
	throughRoom := func(what string, change func(*pmdoc.Node) (*pmdoc.Node, error)) func() (int, string) {
		return func() (int, string) {
			peer := server.dial(t, doc.id, crdt.New())
			peer.edit(t, what, change)
			peer.barrier(t)
			leg.awaitDurable(t, doc.id, peer.doc)
			leg.settle(t, peer)
			return 0, ""
		}
	}
	edit := func(name, find, with string) func() (int, string) {
		return func() (int, string) {
			body := nhcJSON(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}})
			answer := server.send(t, name, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", body, nil)
			return answer.status, answer.code()
		}
	}
	return []nhcStep{
		measure("change", throughRoom("change the paragraph after the list", nhcAppendToLast(" changed"))),
		measure("revert-to-approved", throughRoom("revert to the approved tree", func(*pmdoc.Node) (*pmdoc.Node, error) { return doc.approvedTree, nil })),
		measure("edit", edit("edit", "After", "After again")),
		measure("edit-restore", edit("edit-restore", "After again", "After")),
		measure("upload-restore", func() (int, string) {
			body := nhcJSON(t, map[string]any{"name": doc.name, "content": doc.approvedMarkdown})
			answer := server.send(t, "upload-restore", http.MethodPost, "/api/v1/issues/"+leg.issue+"/artifacts", body, nil)
			return answer.status, answer.code()
		}),
	}
}

// establish makes the leg's two approved documents under history and stops every process it
// started. Retained and case A: writer writes the pre witness through a room into each, the rooms
// close, which settles them, and the test's person approves each latest version; for case A,
// writer then types and undoes a character nine times in each, every keystroke stored in a row of
// its own, and settles it, and its compaction queue folds those 18 rows once 16 are older than
// compactTail, past the approved versions' cursors, whose replay points the fold removes. Case B:
// writer, the legacy producer, uploads each document, which writes its first version, the person
// approves it, a room peer installs the pre witness, the change is stored and the producer is
// killed before it settles; successor then boots on the database, migrates it, and migration
// 0041_document_update_classes backfills each approved version's cursor over the unversioned
// change.
func (leg *nhcLeg) establish(t *testing.T, checks *nhcChecks, history nhcHistory, writer, successor *nhcBuild, prefix string) []*nhcApproved {
	t.Helper()
	checks.step("starting the " + writer.Role + " build to write the approved documents")
	server := leg.startWith(t, writer, "")
	leg.setUp(t, server)
	docs := []*nhcApproved{{name: "approved-type-and-undo.md"}, {name: "approved-restore.md"}}
	for _, doc := range docs {
		doc.id = leg.document(t, server, doc.name, nhcPlainMarkdown)
	}
	if history == nhcCaseB {
		nhcEstablishCaseB(t, checks, leg, server, successor, docs, prefix)
		return docs
	}
	checks.step("writing the pre witness through the " + writer.Role + " build's rooms")
	for _, doc := range docs {
		peer := server.dial(t, doc.id, crdt.New())
		peer.edit(t, "install the pre tree", nhcInstall(nhcWitnesses[0]))
		peer.barrier(t)
		leg.awaitDurable(t, doc.id, peer.doc)
		doc.approvedTree = peer.tree(t)
		leg.settle(t, peer)
	}
	checks.step("approving the documents on the " + writer.Role + " build")
	for _, doc := range docs {
		server.approve(t, "approve-"+doc.name, doc.id)
		latest := leg.latestVersion(t, "approved-"+doc.name, doc.id)
		if latest.Markdown == nil {
			t.Fatalf("the approved version of %s stores no markdown", doc.name)
		}
		doc.approvedVersion, doc.approvedMarkdown, doc.cursor = latest.Number, *latest.Markdown, latest.Cursor
		if approval := server.approval(t, "approval-"+doc.name, doc.id); approval.State != "approved" {
			t.Fatalf("the approval of %s reads %s", doc.name, approval)
		}
	}
	if history == nhcCaseA {
		checks.step("storing more than the compaction queue's sixteen rows past the approved cursors on the " + writer.Role + " build")
		for _, doc := range docs {
			peer := server.dial(t, doc.id, crdt.New())
			for range nhcCompactPairs {
				peer.edit(t, "type one character", nhcAppendToLast("x"))
				peer.barrier(t)
				leg.awaitDurable(t, doc.id, peer.doc)
				peer.edit(t, "undo the character", nhcTakeTyped)
				peer.barrier(t)
				leg.awaitDurable(t, doc.id, peer.doc)
			}
			leg.settle(t, peer)
		}
		var established []string
		for _, doc := range docs {
			checks.step("waiting for the " + writer.Role + " build's compaction queue to fold " + doc.name + " past its approved version's cursor")
			folded := nhcWait(t, nhcCompactBound, "the compaction queue to fold "+doc.name+" past its approved version's cursor", func() (string, bool) {
				var below, rows int
				var low, high int64
				if err := leg.database.Pool.QueryRow(t.Context(), `
					select count(*) filter (where version <= $2), count(*), coalesce(min(version), 0), coalesce(max(version), 0)
					from doc_updates where artifact_id = $1`, doc.id, doc.cursor).Scan(&below, &rows, &low, &high); err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("%d of %d stored rows at or below the cursor %d, rows %d to %d", below, rows, doc.cursor, low, high), below == 0 && rows > 0
			})
			established = append(established, fmt.Sprintf("%s's approved version %d has the cursor %d: %s", doc.name, doc.approvedVersion, doc.cursor, folded))
		}
		checks.verdict(t, prefix+"/established", nil, "a compaction passed each approved version's cursor and removed its replay point: "+strings.Join(established, "; "))
	}
	server.stop(t)
	return docs
}

// nhcEstablishCaseB is establish's case B, from the legacy producer's uploads on.
func nhcEstablishCaseB(t *testing.T, checks *nhcChecks, leg *nhcLeg, legacy *nhcServer, successor *nhcBuild, docs []*nhcApproved, prefix string) {
	t.Helper()
	checks.step("approving the uploaded documents on the legacy producer")
	for _, doc := range docs {
		legacy.approve(t, "approve-"+doc.name, doc.id)
		if err := leg.database.Pool.QueryRow(t.Context(), `
			select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, doc.id).Scan(&doc.approvedVersion, &doc.approvedMarkdown); err != nil {
			t.Fatalf("read the approved version of %s: %v", doc.name, err)
		}
	}
	checks.step("installing the pre witness through the legacy producer's rooms, unversioned")
	for _, doc := range docs {
		peer := legacy.dial(t, doc.id, crdt.New())
		doc.approvedTree = peer.tree(t)
		peer.edit(t, "install the pre tree", nhcInstall(nhcWitnesses[0]))
		peer.barrier(t)
		leg.awaitDurable(t, doc.id, peer.doc)
	}
	legacy.kill(t)
	var problems []string
	for _, doc := range docs {
		if versions := leg.versionCount(t, doc.id); versions != doc.approvedVersion {
			problems = append(problems, fmt.Sprintf("%s holds %d versions after the producer was killed, so its change was versioned", doc.name, versions))
		}
	}
	checks.step("booting the " + successor.Role + " build on the legacy database, which migrates it")
	server := leg.startOverLegacy(t, successor)
	var established []string
	for _, doc := range docs {
		var head int64
		if err := leg.database.Pool.QueryRow(t.Context(), `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, doc.id).Scan(&head); err != nil {
			t.Fatalf("read the head of %s: %v", doc.name, err)
		}
		versions := leg.versions(t, "case-B-"+doc.name, doc.id)
		approved := versions[len(versions)-1]
		live := server.text(t, "case-B-live-"+doc.name, doc.id, false, false)
		switch {
		case approved.Number != doc.approvedVersion:
			problems = append(problems, fmt.Sprintf("%s's latest version is %d, not the approved %d", doc.name, approved.Number, doc.approvedVersion))
		case approved.Cursor != head:
			problems = append(problems, fmt.Sprintf("%s's approved version %d has the cursor %d, not the head %d the backfill covers", doc.name, approved.Number, approved.Cursor, head))
		case live.status != http.StatusOK || live.Markdown == doc.approvedMarkdown:
			problems = append(problems, fmt.Sprintf("%s's live text (%d) is the approved text, so no unversioned content change stands behind the cursor", doc.name, live.status))
		}
		established = append(established, fmt.Sprintf("%s's approved version %d has the backfilled cursor %d over the unversioned change to %q", doc.name, approved.Number, approved.Cursor, live.Markdown))
	}
	checks.verdict(t, prefix+"/established", problems, strings.Join(established, "; "))
	server.stop(t)
}

// nhcCompareApprovals writes, for each compared step, whether the output build's leg had the
// outcome the released control's leg had: the versions written, the approval's state, whether it
// was carried, and the status of the step's own write. The retained history's type-and-undo is
// S4's step and its line is named for S4; the rest are named for prefix.
func nhcCompareApprovals(t *testing.T, run *nhcRun, prefix string, history nhcHistory, legs [2]*nhcApprovalRun) {
	steps := nhcComparedSteps(history)
	line := func(step string) string {
		if history == nhcRetained && step == "type-and-undo" {
			return "S4/" + step + "/follows-control"
		}
		return prefix + "/" + step + "/follows-control"
	}
	var names []string
	for _, step := range steps {
		names = append(names, line(step))
	}
	checks := run.plan(t, names...)
	for _, name := range steps {
		out, outRan := legs[0].step(name)
		ctl, ctlRan := legs[1].step(name)
		var problems []string
		switch {
		case !outRan:
			problems = append(problems, "the output build's leg stopped before this step")
		case !ctlRan:
			problems = append(problems, "the released control's leg stopped before this step")
		case out.Versions != ctl.Versions || out.Approval.State != ctl.Approval.State ||
			(out.Approval.CarriesVersion != nil) != (ctl.Approval.CarriesVersion != nil) || out.Status != ctl.Status || out.Code != ctl.Code:
			problems = append(problems, fmt.Sprintf("the output build: %s; the released control: %s", out, ctl))
		}
		checks.verdict(t, line(name), problems, fmt.Sprintf("both builds: %s", out))
	}
}

// ───── rollout mode ────────────────────────────────────────────────────────

// nhcCoexistenceSteps are the steps of a coexistence leg, each on the approved pre witness while
// both builds serve it with a resident room and a retained client each: b types and undoes a
// character, snapshots and settles over a's stamp; b names a version, which writes one under its
// own stamp; a types and undoes, snapshots and settles over b's stamp; and the two snapshot in turn.
var nhcCoexistenceSteps = []string{"b-over-a", "b-named-version", "a-over-b", "alternate-snapshots"}

// nhcRollout runs R1 to R3: R1 and R2 need the preparation build, and R2's case B the legacy
// producer as well; R3 runs the pre-preparation build (the released control where none is given)
// beside the output build, the wrong deployment order, whose churn or approval loss the no-churn
// and approval assertions must reject.
func nhcRollout(t *testing.T, run *nhcRun) {
	pre := run.builds["pre-preparation"]
	if pre == nil {
		pre = run.builds["control"]
	}
	preparation, output, legacy := run.builds["preparation"], run.builds["output"], run.builds["legacy-producer"]
	histories := []struct {
		name    string
		history nhcHistory
	}{{"retained", nhcRetained}, {"case-A", nhcCaseA}, {"case-B", nhcCaseB}}
	t.Run("legs", func(t *testing.T) {
		t.Run("R1", func(t *testing.T) {
			t.Parallel()
			missing := ""
			if preparation == nil {
				missing = nhcNeedsPreparation
			}
			nhcCoexistenceLeg(t, run, "R1/pre-preparation-beside-preparation/retained", nhcRetained, pre, preparation, missing)
		})
		for _, h := range histories {
			t.Run("R2 "+h.name, func(t *testing.T) {
				t.Parallel()
				switch {
				case preparation == nil:
					nhcCoexistenceLeg(t, run, "R2/preparation-beside-output/"+h.name, h.history, preparation, output, nhcNeedsPreparation)
				case h.history == nhcCaseB && legacy == nil:
					nhcCoexistenceLeg(t, run, "R2/preparation-beside-output/"+h.name, h.history, preparation, output, nhcNeedsLegacy)
				default:
					nhcCoexistenceLeg(t, run, "R2/preparation-beside-output/"+h.name, h.history, preparation, output, "")
				}
			})
		}
		t.Run("R3", func(t *testing.T) {
			t.Parallel()
			name := "R3/pre-preparation-beside-output/rejected"
			checks := run.plan(t, name)
			coexistence := nhcCoexistence(t, run, checks, "R3", nhcRetained, pre, output)
			found := coexistence.violations()
			var problems []string
			if len(found) == 0 {
				problems = append(problems, "the wrong deployment order wrote no renderer-only version and kept the approval at every step, so the no-churn and approval assertions rejected nothing: "+coexistence.String())
			}
			checks.verdict(t, name, problems, fmt.Sprintf("the %s build (%s) beside the output build: the no-churn and approval assertions reject the order: %s",
				pre.Role, pre.Commit, strings.Join(found, "; ")))
		})
	})
}

// nhcCoexistenceRun is one coexistence leg's steps.
type nhcCoexistenceRun struct {
	steps []nhcStep
}

// violations is every step that wrote a version of unchanged content or left the approval other
// than approved: the churn and approval loss a correct deployment order never shows.
func (r *nhcCoexistenceRun) violations() []string {
	var found []string
	for _, step := range r.steps {
		if step.Name != "b-named-version" && step.Versions != 0 {
			found = append(found, fmt.Sprintf("%s wrote %d version(s) of unchanged content", step.Name, step.Versions))
		}
		if step.Approval.State != "approved" {
			found = append(found, fmt.Sprintf("%s left the approval %s", step.Name, step.Approval))
		}
	}
	return found
}

func (r *nhcCoexistenceRun) String() string {
	var steps []string
	for _, step := range r.steps {
		steps = append(steps, step.Name+": "+step.String())
	}
	return strings.Join(steps, "; ")
}

// nhcCoexistenceLeg is R1 or one history of R2: every step must write no version of unchanged
// content and keep the approval. Where missing names an input the leg lacks, each of its lines is
// UNRUN naming it, but a case-B leg whose legacy producer was given and could not be built fails
// each line naming why (caseBUnavailable).
func nhcCoexistenceLeg(t *testing.T, run *nhcRun, prefix string, history nhcHistory, a, b *nhcBuild, missing string) {
	var names []string
	for _, step := range nhcCoexistenceSteps {
		names = append(names, prefix+"/"+step)
	}
	checks := run.plan(t, names...)
	if missing != "" {
		for _, name := range names {
			if missing == nhcNeedsLegacy {
				run.caseBUnavailable(t, checks, name)
				continue
			}
			checks.unrun(t, name, missing)
		}
		return
	}
	coexistence := nhcCoexistence(t, run, checks, prefix, history, a, b)
	for _, step := range coexistence.steps {
		var problems []string
		if step.Name != "b-named-version" && step.Versions != 0 {
			problems = append(problems, fmt.Sprintf("wrote %d version(s) of unchanged content", step.Versions))
		}
		if step.Approval.State != "approved" {
			problems = append(problems, "left the approval "+step.Approval.String())
		}
		checks.verdict(t, prefix+"/"+step.Name, problems, step.String())
	}
}

// nhcCoexistence runs the coexistence steps with a and b serving one database at once over one NATS
// server, on a document whose history was made as an approval leg's is (establish, with the legacy
// producer writing case B and a migrating it).
func nhcCoexistence(t *testing.T, run *nhcRun, checks *nhcChecks, prefix string, history nhcHistory, a, b *nhcBuild) *nhcCoexistenceRun {
	t.Helper()
	writer := a
	if history == nhcCaseB {
		writer = run.builds["legacy-producer"]
	}
	// Both builds serve at once, so the leg holds two process slots before its first start.
	dispatchSlots.reserve(t, 2)
	result := &nhcCoexistenceRun{}
	checks.step("making the leg's database")
	leg := run.newLeg(t, prefix, writer, true)
	doc := leg.establish(t, checks, history, writer, a, prefix)[0]
	checks.step("starting the " + a.Role + " and " + b.Role + " builds on one database")
	serverA := leg.start(t, a)
	serverB := leg.start(t, b)
	peerA := serverA.dial(t, doc.id, crdt.New())
	peerB := serverB.dial(t, doc.id, crdt.New())
	measure := func(name string, act func()) {
		checks.step("running the " + name + " step")
		count := leg.versionCount(t, doc.id)
		act()
		approval := serverB.approval(t, name+"-approval", doc.id)
		leg.versions(t, name+"-versions", doc.id)
		result.steps = append(result.steps, nhcStep{Name: name, Versions: leg.versionCount(t, doc.id) - count, Approval: approval})
	}
	// typeOver types and undoes through one build's retained client, waits for the other build's
	// client to hold it and for the stored updates, takes a snapshot on that build, and settles the
	// document there: the client leaves, which is its room's last peer, and returns with the copy it
	// kept, as a browser's tab reconnects.
	typeOver := func(server *nhcServer, peer **nhcPeer, other *nhcPeer) func() {
		return func() {
			nhcTypeAndUndo(t, *peer)
			(*peer).barrier(t)
			other.awaitHolds(t, *peer)
			leg.awaitDurable(t, doc.id, (*peer).doc)
			server.snapshot(t, server.label+"-snapshot", doc.id, "After")
			kept := (*peer).doc
			(*peer).close()
			leg.awaitSettled(t, doc.id)
			*peer = server.dial(t, doc.id, kept)
		}
	}
	measure("b-over-a", typeOver(serverB, &peerB, peerA))
	measure("b-named-version", func() { serverB.namedVersion(t, "b-named-version", doc.id) })
	measure("a-over-b", typeOver(serverA, &peerA, peerB))
	measure("alternate-snapshots", func() {
		serverB.snapshot(t, "alternate-b", doc.id, "After")
		serverA.snapshot(t, "alternate-a", doc.id, "After")
	})
	peerA.close()
	peerB.close()
	return result
}
