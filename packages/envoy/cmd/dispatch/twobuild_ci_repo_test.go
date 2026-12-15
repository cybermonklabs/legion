//go:build twobuild

// The ci_repo half of the two-build suite: what each build's document writes and settlement do
// with a check block's ci_repo, on the database both share (twobuild_harness_test.go holds the
// harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rules each build's settlement names in the block.invalid it posts for a repaired check, as
// the previous release words them: a check carrying ci_repo carries ci_check, and a check CI
// proves carries no run.
const (
	twoBuildCIRepoNeedsCICheck = "ci_repo names the repository whose CI runs ci_check, so a check carrying ci_repo carries ci_check"
	twoBuildCICheckNoRun       = "a check proved by CI carries no run"
)

// ciRepoSeed is the Verification document each row uploads: an ordinary check, and a check CI
// proves that keeps every rule.
const ciRepoSeed = ":::check{#c-ordinary run=\"Read the source head.\"}\nThe source head is checked.\n:::\n\n" +
	":::check{#c-ci ci_check=\"go-test\" negative_control=\"Break the build and watch the run fail.\"}\nThe build passes.\n:::\n"

// settledCheck is what a settled version's check block carries of the attributes the rules of
// ci_check and ci_repo read, trimmed as the rules read them (docs.CheckAttributesOf).
type settledCheck struct {
	CICheck, CIRepo, Run string
}

// blockInvalid is one block.invalid event of an issue: the block it names and the rule.
type blockInvalid struct {
	BlockID, Reason string
}

// ciRepoSettlement is what a settlement left: the version it wrote, the renderer of the build that
// wrote it (pmdoc.RendererVersion), its check blocks by id, and every block.invalid of the issue,
// oldest first.
type ciRepoSettlement struct {
	version  int
	renderer int
	checks   map[string]settledCheck
	invalid  []blockInvalid
}

// A browser peer can give a check block ci_repo, which no build's editor creates yet: the room
// takes the update and settlement judges it. The previous release holds a check that carries
// ci_repo to carrying ci_check, so its settlement deletes ci_repo from an ordinary check, and
// deletes ci_repo with the ci_check of a check whose ci_check breaks a rule, each with one
// block.invalid. While both builds serve one database, and after a rollback, the previous build
// settles every document this tree wrote, so a ci_repo this tree keeps is one the previous build
// deletes later, posting block.invalid for an edit nobody made then. This tree's settlement must
// therefore repair such a peer write as the previous build does, and leave the previous build
// nothing to repair.
//
// The control is the same peer write through the previous build's own room: its settlement is the
// one this tree's must match, and it shows each probe sees the attribute it reads. The previous
// build's settlements are judged only where it holds the rule, which its binary says: it holds the
// rule's own words (twoBuildCIRepoNeedsCICheck). A release that keeps such a ci_repo does not, and
// beside it this tree's settlement is held to the rule alone.
func TestBothBuildsSettleACheckCarryingCIRepoAlike(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "150ms"}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "CIR")
	current.createProject(t, project, "Check repositories across builds")
	holdsRule := builds.judgesPrevious(t, builds.build.holds(t, "envoy-dispatch", twoBuildCIRepoNeedsCICheck),
		"the rule that a check carrying ci_repo carries ci_check: its envoy-dispatch holds no such words")

	// The peer gives both checks ci_repo, and the check CI proves a run, which breaks a rule of
	// ci_check, and adds a paragraph so the settlement writes a version.
	peerEdit := func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		edited := 0
		for _, child := range fragment.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok || element.NodeName != "check" {
				continue
			}
			id, _ := element.GetAttribute("blockId")
			switch id {
			case "c-ordinary":
				element.SetAttributeValue(txn, "ci_repo", "acme/legion")
			case "c-ci":
				element.SetAttributeValue(txn, "ci_repo", "acme/legion")
				element.SetAttributeValue(txn, "run", "Read it.")
			default:
				continue
			}
			edited++
		}
		if edited != 2 {
			return fmt.Errorf("the live document holds %d of the checks c-ordinary and c-ci", edited)
		}
		appendYParagraph(txn, fragment, "Settled.")
		return nil
	}

	settledBy := map[*dispatchProcess]ciRepoSettlement{}
	rendererOf := map[*dispatchProcess]int{}
	artifacts := map[*dispatchProcess]string{}
	issues := map[*dispatchProcess]string{}
	servers := []*dispatchProcess{current}
	if holdsRule {
		servers = []*dispatchProcess{previous, current}
	}
	for _, server := range servers {
		seed := uploadCIRepoSeed(t, builds, server, project)
		issues[server], artifacts[server], rendererOf[server] = seed.key, seed.artifactID, seed.renderer
		settledBy[server] = settleBrowserEdit(t, builds.database, server, seed.key, seed.artifactID, "Settled.", peerEdit)
	}
	if rendererOf[current] != pmdoc.RendererVersion {
		t.Fatalf("this tree's upload was written by renderer %d, want this tree's %d", rendererOf[current], pmdoc.RendererVersion)
	}
	// writtenBy fails the test unless the version a settlement wrote carries the renderer of the
	// build expected to settle it, where the two builds' renderers tell them apart.
	writtenBy := func(settled ciRepoSettlement, server *dispatchProcess, what string) {
		t.Helper()
		if rendererOf[previous] == rendererOf[current] {
			t.Logf("both builds render as %d, so the version of %s does not name the build that wrote it", rendererOf[current], what)
			return
		}
		if settled.renderer != rendererOf[server] {
			t.Fatalf("version %d of %s was written by renderer %d, want the %s's %d: another build settled it",
				settled.version, what, settled.renderer, builds.buildName(server), rendererOf[server])
		}
	}

	want := map[string]settledCheck{
		"c-ordinary": {Run: "Read the source head."},
		"c-ci":       {Run: "Read it."},
	}
	wantInvalid := []blockInvalid{
		{BlockID: "c-ordinary", Reason: twoBuildCIRepoNeedsCICheck},
		{BlockID: "c-ci", Reason: twoBuildCICheckNoRun},
	}
	sortInvalid := func(events []blockInvalid) []blockInvalid {
		return slices.SortedFunc(slices.Values(events), func(a, b blockInvalid) int { return strings.Compare(a.BlockID, b.BlockID) })
	}
	for _, server := range servers {
		got := settledBy[server]
		name := builds.buildName(server)
		writtenBy(got, server, "the "+name+"'s settlement of the peer's write")
		if !maps.Equal(got.checks, want) {
			t.Errorf("the %s settled the peer's checks as %+v, want %+v: a check carrying ci_repo carries ci_check, as the previous release holds", name, got.checks, want)
		}
		if !slices.Equal(sortInvalid(got.invalid), sortInvalid(wantInvalid)) {
			t.Errorf("the %s posted block.invalid %+v for the peer's write, want %+v", name, got.invalid, wantInvalid)
		}
	}

	// The previous build then settles the document this tree settled, as it does for a later edit
	// while both serve and after a rollback: it finds nothing to repair, deletes nothing and posts
	// no block.invalid.
	if !holdsRule {
		return
	}
	key, artifactID := issues[current], artifacts[current]
	before := settledBy[current]
	after := settleBrowserEdit(t, builds.database, previous, key, artifactID, "Read again.", func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		appendYParagraph(txn, fragment, "Read again.")
		return nil
	})
	writtenBy(after, previous, "the previous build's settlement of the document this tree settled")
	if !maps.Equal(after.checks, before.checks) {
		t.Errorf("the previous build's settlement changed the checks this tree settled from %+v to %+v", before.checks, after.checks)
	}
	if len(after.invalid) > len(before.invalid) {
		t.Errorf("the previous build's settlement of the document this tree settled posted block.invalid %+v after this tree's %+v", after.invalid[len(before.invalid):], before.invalid)
	}
}

// A write through either build's API that leaves a check carrying ci_repo and no ci_check is
// refused alike, 400 INVALID_CI_CHECK naming the rule, in a document that already holds ci_repo,
// so a write the previous build refuses lands through neither: a retype that takes ci_check from a
// check carrying both, and an insert of an ordinary check carrying ci_repo. A write that keeps
// the check CI proves as it was is taken by both, the control that the document takes writes.
// The previous build's answers are judged, and its writes sent, only where it holds the rule
// (TestBothBuildsSettleACheckCarryingCIRepoAlike); beside a release that keeps such a ci_repo, the
// writes go through this tree alone and are held to the rule.
func TestBothBuildsRefuseAWriteLeavingCIRepoWithoutCICheck(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "150ms"}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "CIW")
	current.createProject(t, project, "Check repository writes across builds")
	writers := []*dispatchProcess{current}
	if builds.judgesPrevious(t, builds.build.holds(t, "envoy-dispatch", twoBuildCIRepoNeedsCICheck),
		"the rule that a check carrying ci_repo carries ci_check: its envoy-dispatch holds no such words") {
		writers = []*dispatchProcess{previous, current}
	}

	// The peer gives the check CI proves ci_repo, which keeps every rule, so both builds keep it.
	seed := uploadCIRepoSeed(t, builds, current, project)
	key, artifactID := seed.key, seed.artifactID
	seeded := settleBrowserEdit(t, builds.database, current, key, artifactID, "Scoped.", func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		for _, child := range fragment.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "check" {
				if id, _ := element.GetAttribute("blockId"); id == "c-ci" {
					element.SetAttributeValue(txn, "ci_repo", "acme/legion")
					appendYParagraph(txn, fragment, "Scoped.")
					return nil
				}
			}
		}
		return errors.New("the live document holds no check c-ci")
	})
	if got := seeded.checks["c-ci"]; got.CICheck != "go-test" || got.CIRepo != "acme/legion" || len(seeded.invalid) != 0 {
		t.Fatalf("the seed's check c-ci settled as %+v with block.invalid %+v, want ci_check go-test and ci_repo acme/legion kept", got, seeded.invalid)
	}

	edit := func(op map[string]any) string { return jsonBody(t, map[string]any{"ops": []map[string]any{op}}) }
	refusal := `check %s (ci_repo \"acme/legion\"): ` + twoBuildCIRepoNeedsCICheck
	for _, write := range []struct {
		name, body, block string
	}{
		{"a retype taking ci_check from the check carrying both", edit(map[string]any{
			"op": "retype", "block": "c-ci", "type": "check",
			"attributes": map[string]any{"negative_control": "Break the build and watch the run fail.", "ci_repo": "acme/legion"},
		}), "c-ci"},
		{"an insert of an ordinary check carrying ci_repo", edit(map[string]any{
			"op": "insert", "after": "end",
			"markdown": ":::check{#c-new ci_repo=\"acme/legion\" run=\"Read the source head.\"}\nThe source head is read.\n:::\n",
		}), "c-new"},
	} {
		for _, server := range writers {
			answer := server.send(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", write.body, asUser(dispatchTestLogin))
			body := string(answer.body)
			if answer.status != http.StatusBadRequest || !strings.Contains(body, "INVALID_CI_CHECK") || !strings.Contains(body, fmt.Sprintf(refusal, write.block)) {
				t.Errorf("%s through the %s answered %d %s, want 400 INVALID_CI_CHECK naming %q",
					write.name, builds.buildName(server), answer.status, body, fmt.Sprintf(refusal, write.block))
			}
		}
	}
	for _, server := range writers {
		appendParagraph(t, server, artifactID, "Taken by the "+builds.buildName(server)+".")
	}
	_, markdown, _ := latestVersion(t, builds.database, artifactID)
	if checks := checksOf(t, markdown); checks["c-ci"] != (settledCheck{CICheck: "go-test", CIRepo: "acme/legion"}) || len(checks) != 2 {
		t.Errorf("after the refused writes and the two taken ones the document's checks are %+v, want c-ci as seeded and no check c-new:\n%s", checks, markdown)
	}
}

// ciRepoSeeded is a document uploadCIRepoSeed seeded: its issue's key, its id, and the renderer
// version its first version carries, the renderer of the build that took the upload in its own
// request.
type ciRepoSeeded struct {
	key, artifactID string
	renderer        int
}

// uploadCIRepoSeed creates an issue in project through server and uploads ciRepoSeed as its
// Verification document there, and returns it once the upload's settlement has run.
func uploadCIRepoSeed(t *testing.T, builds *twoBuilds, server *dispatchProcess, project string) ciRepoSeeded {
	t.Helper()
	key, _ := server.createIssueIn(t, project, "Checks the "+builds.buildName(server)+" settles", "A spec.")
	raw := server.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		jsonBody(t, map[string]string{"name": "verification.md", "content": ciRepoSeed}), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(raw, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("decode the uploaded verification.md %s: %v", raw, err)
	}
	seeded := ciRepoSeeded{key: key, artifactID: uploaded.Artifact.ID}
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce(renderer_version, 0) from artifact_versions where artifact_id = $1 and number = 1
	`, seeded.artifactID).Scan(&seeded.renderer); err != nil {
		t.Fatalf("read the renderer of the uploaded verification.md: %v", err)
	}
	waitForSettlementOwed(t, builds.database, seeded.artifactID, false)
	return seeded
}

// settleBrowserEdit opens a writable browser peer on artifactID's room on server, sends edit in one
// update, and returns what settlement left once a version holds marker and no settlement is owed.
func settleBrowserEdit(t *testing.T, database *store.Store, server *dispatchProcess, key, artifactID, marker string, edit func(*crdt.Transaction, *crdt.YXmlFragment) error) ciRepoSettlement {
	t.Helper()
	_, held, _ := latestVersion(t, database, artifactID)
	address := server.documentURL(artifactID)
	peer := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, crdt.New())
	defer peer.Close()
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil || scope != writableScope {
		t.Fatalf("the browser peer on %s was admitted %q (%v), want %q:\n%s", address, scope, err, writableScope, server.Output.String())
	}
	if err := peer.AwaitText(t, markdown, held); err != nil {
		t.Fatalf("%v:\n%s", err, server.Output.String())
	}
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var editErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) { editErr = edit(txn, fragment) }); err != nil || editErr != nil {
		t.Fatalf("the browser peer's edit: %v %v", err, editErr)
	}
	var settled ciRepoSettlement
	testwait.Until(t, "a settled version holding "+strconv.Quote(marker), func() (string, bool) {
		if settlementOwed(t, database, artifactID) {
			return "a settlement owed", false
		}
		if err := database.Pool.QueryRow(context.Background(), `
			select number, coalesce(markdown, ''), coalesce(renderer_version, 0)
			from artifact_versions where artifact_id = $1 order by number desc limit 1
		`, artifactID).Scan(&settled.version, &held, &settled.renderer); err != nil {
			t.Fatalf("read the document's latest version: %v", err)
		}
		return fmt.Sprintf("version %d", settled.version), strings.Contains(held, marker)
	})
	settled.checks = checksOf(t, held)
	settled.invalid = blockInvalidEvents(t, database, key)
	return settled
}

// checksOf is each check block of markdown by its id.
func checksOf(t *testing.T, markdown string) map[string]settledCheck {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the settled version: %v:\n%s", err, markdown)
	}
	checks := map[string]settledCheck{}
	for _, node := range tree.Children {
		if node.Type == "check" {
			attributes := docs.CheckAttributesOf(node)
			checks[node.ID()] = settledCheck{CICheck: attributes.CICheck, CIRepo: attributes.CIRepo, Run: attributes.Run}
		}
	}
	return checks
}

// blockInvalidEvents is every block.invalid event of the issue key, oldest first.
func blockInvalidEvents(t *testing.T, database *store.Store, key string) []blockInvalid {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(payload->>'block_id', ''), coalesce(payload->>'reason', '')
		from events where issue_key = $1 and type = 'block.invalid' order by seq`, key)
	if err != nil {
		t.Fatalf("read the block.invalid events of %s: %v", key, err)
	}
	defer rows.Close()
	var events []blockInvalid
	for rows.Next() {
		var event blockInvalid
		if err := rows.Scan(&event.BlockID, &event.Reason); err != nil {
			t.Fatalf("scan a block.invalid event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block.invalid events of %s: %v", key, err)
	}
	return events
}

// appendYParagraph appends a paragraph holding text at the end of fragment, in txn.
func appendYParagraph(txn *crdt.Transaction, fragment *crdt.YXmlFragment, text string) {
	paragraph := crdt.NewYXmlElement("paragraph")
	fragment.InsertElement(txn, len(fragment.Children()), paragraph)
	content := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, content)
	content.Insert(txn, 0, text, nil)
}
