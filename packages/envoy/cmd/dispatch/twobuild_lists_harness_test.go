//go:build twobuild

// The harness of the two-build rows of lists in the four typed blocks (twobuild_rollback_test.go
// and twobuild_transition_test.go): the documents they seed, the numbers a page of each build
// presents on its document socket, and the writes they make through a process's API. A test
// client presents a build's numbers; no row runs the previous release's page code.

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deployHeartbeat is the registry pace of every process these rows start
// (DISPATCH_TEST_PROCESS_HEARTBEAT): the live window, and so the admission re-check's period, is
// three beats of it, so a row waits seconds, not a deployment's fifteen, for a stopped process's
// row to leave the window and for a re-check to follow a change. Both builds beat at it, so
// neither reads the other's row as stale.
const deployHeartbeat = 2 * time.Second

// deployEnv is the environment of every process of these rows: the shortened registry pace, and
// a settlement settle after a change, so a process settles a document's owed settlement only where
// a step lets it.
func deployEnv(settle time.Duration) map[string]string {
	return map[string]string{
		"DISPATCH_TEST_PROCESS_HEARTBEAT": deployHeartbeat.String(),
		"DISPATCH_TEST_SETTLE_DELAY":      settle.String(),
	}
}

// deploySeed is a document that holds no widened content: a requirement, whose base rule holds
// paragraphs alone, so a list or a heading inside it is widened content; a decision, whose base
// rule holds any block, so a list inside it is none; and a check.
const deploySeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n\n:::check{#check}\nChecked.\n:::\n"

// requirementWithList is a requirement whose block id is id holding a paragraph and a bullet list
// of one item of words: widened content.
func requirementWithList(id, words string) string {
	return ":::requirement{#" + id + "}\nRequired with a list.\n\n- " + words + "\n:::\n"
}

// widenedSeed is deploySeed with a requirement of its own after it, whose block id is id and
// whose list holds words.
func widenedSeed(id, words string) string {
	return deploySeed + "\n" + requirementWithList(id, words)
}

// thisBuildsPage is what a page of this build presents on its document socket: the numbers this
// build's processes register, its schema version and its creatable version, which a fleet of this
// build alone reads.
func thisBuildsPage() pageParameters {
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	return pageParameters{
		query:     url.Values{"schema_version": {strconv.Itoa(version)}, "schema_creatable": {strconv.Itoa(creatable)}},
		token:     strconv.Itoa(version),
		version:   version,
		creatable: creatable,
	}
}

// rollingDeploy is one row's two builds: the pair on a database of the row's own, what a page of
// each build presents, and the project the row's documents are in.
type rollingDeploy struct {
	*twoBuilds
	head, older pageParameters
	project     string
}

// newRollingDeploy opens the row's two builds and reserves processes slots for the most Dispatch
// processes it runs at once, after the lane's database template is resolved. An older page
// presents the previous build's numbers, as that build's page sends them.
func newRollingDeploy(t *testing.T, processes int) *rollingDeploy {
	t.Helper()
	b := newTwoBuilds(t)
	dispatchSlots.reserve(t, processes)
	manifest := readManifest(t, b.build.path("pmdoc", "schema", "blocks.json"))
	d := &rollingDeploy{twoBuilds: b, head: thisBuildsPage(), older: manifest.page(pageSendsCreatable(t, b.build.path("web")))}
	t.Logf("the head page presents %d/%d, an older page %d/%d; the previous release is %s", d.head.version, d.head.creatable, d.older.version, d.older.creatable, b.build.commit)
	return d
}

// document creates, through p, an issue of the row's project whose spec is seed, and answers its
// key and its spec's id.
func (d *rollingDeploy) document(t *testing.T, p *dispatchProcess, title, seed string) (string, string) {
	t.Helper()
	if d.project == "" {
		d.project = uniqueProjectKey(t, "ROLL")
		p.createProject(t, d.project, "The rolling deploy")
	}
	return p.createIssueIn(t, d.project, title, seed)
}

// editsWrite is a write of ops through the edits route, as the agent's session.
func editsWrite(t *testing.T, p *dispatchProcess, id string, ops []map[string]any) httpAnswer {
	t.Helper()
	return p.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, map[string]any{"ops": ops, "actor": rollActor()}), agentBearer())
}

// uploadWrite posts content as the document name of issue key, over the version it holds now where
// it holds one, as the agent's session, and answers the API's answer and the document's id.
func uploadWrite(t *testing.T, p *dispatchProcess, key, name, content string) (httpAnswer, string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	body := map[string]any{"name": name, "content": content, "actor": rollActor()}
	if base := p.uploadBase(t, artifacts, name); base != nil {
		body["precondition"] = base
	}
	answer := p.send(t, http.MethodPost, artifacts, jsonBody(t, body), agentBearer())
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status == http.StatusCreated {
		decodeAnswer(t, answer, &uploaded)
	}
	return answer, uploaded.Artifact.ID
}

// decodeAnswer decodes answer's body into into, failing the test where it does not decode.
func decodeAnswer(t *testing.T, answer httpAnswer, into any) {
	t.Helper()
	if err := json.Unmarshal(answer.body, into); err != nil {
		t.Fatalf("decode %s: %v", answer, err)
	}
}

// fragmentXML is the XML fragment a Proof document's tree is in.
const fragmentXML = "prosemirror"

// storedState is the document's real stored load (checkedPageStored) as XML: its decoded state.
func storedState(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	return checkedPageStored(t, database, artifactID).GetXmlFragment(fragmentXML).ToXML()
}

// awaitStored waits until the document's real stored load holds words.
func awaitStored(t *testing.T, database *store.Store, artifactID, words string) {
	t.Helper()
	testwait.Until(t, "the store to hold "+words, func() (string, bool) {
		state := storedState(t, database, artifactID)
		return state, strings.Contains(state, words)
	})
}
