package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (m whoMaker) shown(state string, version, latest int) map[string]any {
	shown := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": 5, "at": basisAt(5).Format(time.RFC3339Nano),
		"carries_version": nil}
	if m.kind != nil {
		shown["kind"] = *m.kind
	}
	if m.carries != nil {
		shown["carries_version"] = *m.carries
	}
	if m.actor.Kind != "" || m.actor.ID != "" {
		shown["by"] = map[string]any{"kind": m.actor.Kind, "id": m.actor.ID}
	}
	return shown
}

func (m whoMaker) listed(state string, version int, at time.Time) map[string]any {
	review := map[string]any{"id": docID(fmt.Sprint(state, version, m.actor, at)), "version": version, "state": state, "actor": map[string]any{"kind": m.actor.Kind, "id": m.actor.ID},
		"created_at": at.Format(time.RFC3339Nano), "reason": nil, "carries_version": nil}
	if m.kind != nil {
		review["kind"] = *m.kind
	}
	if m.carries != nil {
		review["carries_version"] = *m.carries
	}
	if state == "changes_requested" {
		review["reason"] = "name the rollback path"
	}
	return review
}

func reviewList(reviews ...map[string]any) string {
	raw, err := json.Marshal(dispatchtest.Page(nil, reviews))
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func awaitingShown(latest int, ask string) map[string]any {
	return map[string]any{"state": "awaiting", "latest_version": latest, "ask_id": ask, "waiting_on": "human"}
}

func draftShown(latest int) map[string]any {
	return map[string]any{"state": "draft", "latest_version": latest}
}

type registerCell struct {
	root  string
	body  map[string]any
	docs  []string
	want  string
	lines map[string]int
	actor string
}

var registerReads = []string{"approval", "reviews", "nearer", "ancestor", "ancestor_reviews"}

func docID(name string) string {
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

func registerBody(doc string, version int, basis string, basisVersion int) map[string]any {
	body := map[string]any{"artifactId": docID(doc), "version": version, "step": "spec"}
	if basis != "" {
		body["basisArtifactId"], body["basisVersion"], body["reason"] = docID(basis), basisVersion, "This root delivers r1 of its ancestor."
	}
	return body
}

func registerGateRows(t *testing.T, makers []whoMaker) {
	r := newBusRig(t)
	r.board.blocks = []dispatch.DocumentBlock{{ID: "r1", Type: dispatch.RequirementBlockType, Text: "**R1.** The first requirement."}}
	person := makers[0]
	session := whoMakers()[3]
	app := whoMakers()[4]
	ancestor, sibling := r.key(1), r.key(2)
	r.board.placeParked(ancestor, "in_progress", docID("spec-ok"))
	r.board.approvals.showBody(docID("spec-ok"), artifactShown(ancestor, person.shown("approved", 1, 1)))
	verification := docID("verification")
	r.board.documentBlocks = map[string][]dispatch.DocumentBlock{verification: {{ID: "k1", Type: record.CheckBlockType,
		Attributes: map[string]string{"serves": specBlock(ancestor, "r1"), "surface": "api"}, Text: "The check k1."}}}
	r.board.documents = string(dispatchtest.RawPage(fmt.Appendf(nil, `[{"id":%q,"slug":"verification-md","kind":"doc","primary":false,"role":"verification","latest_version":1,"version_count":1}]`, verification)))
	r.board.placeParked(sibling, "in_progress", docID("spec-sibling"))
	var roots []string
	root := func(key, parent string) string {
		r.seedRoot(r.rootAt(key, phase.Admitted))
		// The first architect of an admitted issue starts only while the issue holds its slot.
		holdSlot(r.t, r.st.Pool(), key)
		r.board.place(key, "in_progress", parent, true)
		r.architectClaim(key)
		roots = append(roots, key)
		return key
	}
	show := func(doc, issue string, approval map[string]any, reviews string) {
		r.board.approvals.showBody(docID(doc), artifactShown(issue, approval))
		if reviews != "" {
			r.board.showReviews(docID(doc), reviews)
		}
	}
	lines := func(m whoMaker, reads ...string) map[string]int {
		counts := map[string]int{}
		if !m.person {
			for _, read := range reads {
				counts[read]++
			}
		}
		return counts
	}
	at := func(n int) time.Time { return basisAt(n) }

	type scenario struct {
		name  string
		cells []registerCell
	}
	scenarios := []scenario{
		{name: "another issue's document"}, {name: "a version above Dispatch's latest"},
		{name: "a standing ancestor approval at another version"}, {name: "a stale ancestor approval"}, {name: "a sibling's document"},
		{name: "an open request on a version the maker approved"}, {name: "an open request on 5 whose newest review is the maker's approval of 4"},
		{name: "an open request on 5 whose reviews are a person's changes request and the maker's approval of 4"},
		{name: "the root's own approval read, going on to a basis"}, {name: "the root awaiting, its newest review the maker's approval of an older version"},
		{name: "a standing ancestor approval at the named version"}, {name: "a nearer ancestor's approval"},
	}
	for i, m := range makers {
		n := strconv.Itoa(i)
		refused, onOwn, awaiting, named := root(r.key(100+10*i+1), ancestor), root(r.key(100+10*i+2), ancestor), root(r.key(100+10*i+3), ancestor),
			root(r.key(100+10*i+4), ancestor)
		nearer := r.key(100 + 10*i + 6)
		r.board.placeParked(nearer, "in_progress", docID("near-"+n))
		r.board.place(nearer, "in_progress", ancestor, true)
		throughNearer := root(r.key(100+10*i+5), nearer)
		actor := m.actor.Name()
		show("own-"+n, refused, draftShown(1), reviewList())
		show("other-"+n, sibling, m.shown("approved", 1, 1), "")
		scenarios[0].cells = append(scenarios[0].cells, registerCell{root: refused, body: registerBody("other-"+n, 1, "", 0), docs: []string{"other-" + n},
			want: "ARTIFACT_NOT_ON_ISSUE", lines: lines(m, "approval"), actor: actor})
		show("high-"+n, refused, m.shown("approved", 1, 1), "")
		scenarios[1].cells = append(scenarios[1].cells, registerCell{root: refused, body: registerBody("high-"+n, 2, "", 0), docs: []string{"high-" + n},
			want: "VERSION_NOT_IN_DISPATCH", lines: lines(m, "approval"), actor: actor})
		show("mismatch-"+n, ancestor, m.shown("approved", 2, 2), "")
		scenarios[2].cells = append(scenarios[2].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "mismatch-"+n, 1),
			docs: []string{"own-" + n, "mismatch-" + n}, want: "BASIS_VERSION_MISMATCH", lines: lines(m, "ancestor"), actor: actor})
		show("stale-"+n, ancestor, m.shown("stale", 1, 2), "")
		scenarios[3].cells = append(scenarios[3].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "stale-"+n, 2),
			docs: []string{"own-" + n, "stale-" + n}, want: "BASIS_NOT_APPROVED", lines: lines(m, "ancestor"), actor: actor})
		show("sibling-"+n, sibling, m.shown("approved", 1, 1), "")
		scenarios[4].cells = append(scenarios[4].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "sibling-"+n, 1),
			docs: []string{"own-" + n, "sibling-" + n}, want: "BASIS_NOT_ON_CHAIN", lines: lines(m, "ancestor"), actor: actor})
		show("request-"+n, ancestor, awaitingShown(5, "ask-request-"+n), reviewList(m.listed("approved", 5, at(6))))
		scenarios[5].cells = append(scenarios[5].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "request-"+n, 5),
			docs: []string{"own-" + n, "request-" + n}, want: "BASIS_REQUEST_NOT_OPEN", lines: lines(m, "ancestor_reviews"), actor: actor})
		show("pending-"+n, ancestor, awaitingShown(5, "ask-pending-"+n), reviewList(m.listed("approved", 4, at(6))))
		scenarios[6].cells = append(scenarios[6].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "pending-"+n, 5),
			docs: []string{"own-" + n, "pending-" + n}, want: "200", lines: lines(m, "ancestor_reviews"), actor: actor})
		show("changes-"+n, ancestor, awaitingShown(5, "ask-changes-"+n), reviewList(person.listed("changes_requested", 4, at(7)), m.listed("approved", 4, at(6))))
		scenarios[7].cells = append(scenarios[7].cells, registerCell{root: refused, body: registerBody("own-"+n, 1, "changes-"+n, 5),
			docs: []string{"own-" + n, "changes-" + n}, want: "200", lines: lines(m, "ancestor_reviews"), actor: actor})
		show("root-own-"+n, onOwn, m.shown("approved", 1, 1), reviewList(m.listed("approved", 1, at(5))))
		want := lines(m, "approval", "reviews")
		if m.person {
			want = map[string]int{}
		}
		scenarios[8].cells = append(scenarios[8].cells, registerCell{root: onOwn, body: registerBody("root-own-"+n, 1, "spec-ok", 1),
			docs: []string{"root-own-" + n}, want: "200", lines: want, actor: actor})
		show("root-awaiting-"+n, awaiting, awaitingShown(2, "ask-root-awaiting-"+n), reviewList(m.listed("approved", 1, at(5))))
		scenarios[9].cells = append(scenarios[9].cells, registerCell{root: awaiting, body: registerBody("root-awaiting-"+n, 2, "spec-ok", 1),
			docs: []string{"root-awaiting-" + n}, want: "200", lines: lines(m, "reviews"), actor: actor})
		show("own-named-"+n, named, draftShown(1), reviewList())
		show("named-"+n, ancestor, m.shown("approved", 1, 1), "")
		namedWant := "BASIS_NOT_BY_PERSON"
		if m.person {
			namedWant = "200"
		}
		scenarios[10].cells = append(scenarios[10].cells, registerCell{root: named, body: registerBody("own-named-"+n, 1, "named-"+n, 1),
			docs: []string{"own-named-" + n, "named-" + n}, want: namedWant, lines: lines(m, "ancestor"), actor: actor})
		show("own-nearer-"+n, throughNearer, draftShown(1), reviewList())
		show("near-"+n, nearer, m.shown("approved", 1, 1), "")
		scenarios[11].cells = append(scenarios[11].cells, registerCell{root: throughNearer, body: registerBody("own-nearer-"+n, 1, "spec-ok", 1),
			docs: []string{"own-nearer-" + n, "near-" + n}, want: "BASIS_NOT_NEAREST", lines: lines(m, "nearer"), actor: actor})
	}
	sessionStale := session.shown("stale", 3, 4)
	d23 := []struct {
		name    string
		reviews string
		lines   map[string]int
	}{
		{name: "the same session's approval in the approval read and the reviews read", reviews: reviewList(session.listed("approved", 3, basisAt(5))),
			lines: map[string]int{"approval": 1, "reviews": 1}},
		{name: "a session's approval in the approval read and an App's newer one in the reviews read",
			reviews: reviewList(app.listed("approved", 4, basisAt(8)), session.listed("approved", 3, basisAt(5))), lines: map[string]int{"approval": 1, "reviews": 1}},
		{name: "two approvals by the same session of one version, one in each read", reviews: reviewList(session.listed("approved", 3, basisAt(6))),
			lines: map[string]int{"approval": 1, "reviews": 1}},
	}
	var d23Cells []registerCell
	for i, row := range d23 {
		key := root(r.key(50+i), ancestor)
		doc := "d23-" + strconv.Itoa(i)
		show(doc, key, sessionStale, row.reviews)
		d23Cells = append(d23Cells, registerCell{root: key, body: registerBody(doc, 4, "spec-ok", 1), docs: []string{doc}, want: "200", lines: row.lines})
	}
	two := root(r.key(60), ancestor)
	show("own-two", two, draftShown(1), reviewList())
	show("two-refused", ancestor, awaitingShown(5, "ask-two-refused"), reviewList(session.listed("approved", 4, basisAt(6)), app.listed("approved", 3, basisAt(5))))
	show("two-persons", ancestor, awaitingShown(5, "ask-two-persons"), reviewList(person.listed("approved", 4, basisAt(6)), person.listed("approved", 3, basisAt(5))))
	twoCells := []registerCell{
		{root: two, body: registerBody("own-two", 1, "two-refused", 5), docs: []string{"own-two", "two-refused"}, want: "200", lines: map[string]int{"ancestor_reviews": 2}},
		{root: two, body: registerBody("own-two", 1, "two-persons", 5), docs: []string{"own-two", "two-persons"}, want: "200", lines: map[string]int{}},
	}

	r.boot()
	architects := map[string]busArchitect{}
	for _, key := range roots {
		architects[key] = r.registerArchitect(key)
	}
	run := func(t *testing.T, cell registerCell) {
		t.Helper()
		status, code := r.registerGate(t, architects[cell.root], cell.body)
		got := code
		if status == http.StatusOK {
			got = "200"
		}
		counts := map[string]int{}
		for _, read := range registerReads {
			for _, doc := range cell.docs {
				for _, line := range r.lines(intake.NotAPersonsApprovalLine, map[string]any{"read": read, "artifact": docID(doc)}) {
					counts[read]++
					if cell.actor != "" && fmt.Sprint(line["actor"]) != cell.actor {
						t.Errorf("line %q = %v, want it to name %q", intake.NotAPersonsApprovalLine, line, cell.actor)
					}
				}
			}
		}
		if got != cell.want {
			t.Fatalf("register_gate %v = %d %s, want %s; the rule's lines by read %v", cell.body, status, got, cell.want, counts)
		}
		for _, read := range registerReads {
			if counts[read] != cell.lines[read] {
				t.Fatalf("lines %q with read %s = %d, want %d (all reads: %v)", intake.NotAPersonsApprovalLine, read, counts[read], cell.lines[read], counts)
			}
		}
	}
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			for i, cell := range s.cells {
				t.Run(makers[i].name, func(t *testing.T) { run(t, cell) })
			}
		})
	}
	for i, row := range d23 {
		t.Run(row.name, func(t *testing.T) { run(t, d23Cells[i]) })
	}
	t.Run("an open request whose reviews hold two approvals that are no person's", func(t *testing.T) { run(t, twoCells[0]) })
	t.Run("an open request whose reviews hold two persons' approvals", func(t *testing.T) { run(t, twoCells[1]) })
}
