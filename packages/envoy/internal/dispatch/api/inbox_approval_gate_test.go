package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type gateSeed struct {
	project, parent    string
	gated              bool   // the issue is a root of a project with both steps
	spec, verification string // empty means no document (except the spec, always present)
}

type gateSeededLine struct {
	step, document, state string
	latest                int
}

type gateSeeded struct {
	issue model.Issue
	lines []gateSeededLine
}

// seedGateIssue puts one open ask of the issue in the Inbox. When the spec awaits approval,
// that request is the ask; otherwise it is a separate question.
func seedGateIssue(t *testing.T, handler http.Handler, seed gateSeed, title string) gateSeeded {
	t.Helper()
	input := map[string]any{"project": seed.project, "title": title, "spec": "# Spec\n\n" + title + ".\n"}
	if seed.parent != "" {
		input["parent"] = seed.parent
	}
	issue := asOfIssue(t, handler, input)
	document := func(step, name, state string) gateSeededLine {
		line := gateSeededLine{step: step, state: state}
		if state == "" {
			return line
		}
		line.document, line.latest = issue.PrimaryArtifactID, 1
		if name != "" {
			line.document = uploadIssueDocument(t, handler, issue.Key, name, "# Document\n\n"+title+".\n").ID
		}
		switch state {
		case "approved", "stale":
			reviewDocument(t, handler, line.document, "alice", "approved", "")
		case "changes_requested":
			reviewDocument(t, handler, line.document, "alice", state, "Name the rollback path.")
		}
		if state == "stale" {
			reviseDocument(t, handler, line.document, title+".", "A later paragraph.", 2)
			line.latest = 2
		}
		return line
	}
	verification := document(model.GatedStepCriteria, "verification.md", seed.verification)
	primary := document(model.GatedStepSpec, "", seed.spec)
	if seed.spec == "awaiting" {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
			"actor": sessionActor(), "summary": "The spec is ready to read.", "include_verification": seed.verification == "awaiting",
		})
		requireGateStatus(t, response, http.StatusCreated)
	} else {
		createIssueAsk(t, handler, issue.Key, "What does the reader need to check for "+title+"?")
	}
	if seed.gated {
		return gateSeeded{issue: issue, lines: []gateSeededLine{primary, verification}}
	}
	primary.step = ""
	return gateSeeded{issue: issue, lines: []gateSeededLine{primary}}
}

func seedGateReply(t *testing.T, handler http.Handler, issue, kind string) string {
	t.Helper()
	owner := "/api/v1/issues/" + issue
	switch kind {
	case "ask":
		asked := dispatchRequest(t, handler, http.MethodPost, owner+"/asks", map[string]any{
			"question": "May it ship?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, "alice")
		requireGateStatus(t, asked, http.StatusCreated)
		id := decodeBody[model.Ask](t, asked).ID
		requireGateStatus(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"selected": []string{"Yes"}}, "bob"), http.StatusOK)
		return id
	case "message":
		root := createIssueMessage(t, handler, issue, map[string]any{"body": "Ready to ship?"}, "alice")
		createIssueMessage(t, handler, issue, map[string]any{"body": "Ready.", "in_reply_to": root.ID}, "bob")
		return root.ID
	case "comment":
		root := createThreadComment(t, handler, issue, map[string]any{"body": "Ready to ship?"}, "alice")
		createThreadComment(t, handler, issue, map[string]any{"body": "Ready.", "reply_to": root.ID}, "bob")
		return root.ID
	default:
		t.Fatalf("unknown gate fixture row kind %q", kind)
		return ""
	}
}

type gateReadRow struct {
	ID       string `json:"id"`
	ThreadID string `json:"thread_id"`
	Kind     string `json:"kind"`
	Issue    *struct {
		Key string `json:"key"`
	} `json:"issue"`
	Gate json.RawMessage `json:"approval_gate"`
}

func requireGateStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status=%d, want %d: %s", response.Code, want, response.Body.String())
	}
}

func gateRows(t *testing.T, response *httptest.ResponseRecorder, target string) []gateReadRow {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	switch {
	case strings.HasPrefix(target, "/api/v1/inbox"):
		return decodeBody[[]gateReadRow](t, response)
	case strings.HasPrefix(target, "/api/v2/me/threads"):
		return decodeBody[struct {
			Items []gateReadRow `json:"items"`
		}](t, response).Items
	default:
		return decodeBody[struct {
			Rows []gateReadRow `json:"rows"`
		}](t, response).Rows
	}
}

func readIssueApprovalGate(t *testing.T, handler http.Handler, key string) json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	requireGateStatus(t, response, http.StatusOK)
	return decodeBody[gateReadRow](t, response).Gate
}

func requireSeededGate(t *testing.T, surface string, seeded gateSeeded, gate json.RawMessage) {
	t.Helper()
	var lines []displaymodel.ApprovalGateLine
	if err := json.Unmarshal(gate, &lines); err != nil {
		t.Fatalf("%s: %s has no readable gate: %v, body %s", surface, seeded.issue.Key, err, gate)
	}
	got := make([]gateSeededLine, len(lines))
	for index, line := range lines {
		got[index].step = line.Step
		if line.ArtifactID != nil {
			got[index].document = *line.ArtifactID
		}
		if line.Approval != nil {
			got[index].state = line.Approval.State
			got[index].latest = line.Approval.LatestVersion
		}
	}
	if !slices.Equal(got, seeded.lines) {
		t.Fatalf("%s: %s gate = %+v, want %+v", surface, seeded.issue.Key, got, seeded.lines)
	}
}

// gateVersionProbe holds reads of artifact_versions to a max(number) of one document's rows,
// served by the (artifact_id, number) index, not a scan of versions to choose the latest in Go.
var gateVersionProbe = regexp.MustCompile(`\(select max\((\w+)\.number\) from artifact_versions (\w+) where (\w+)\.artifact_id = \w+\.id\)`)

func versionReads(texts []string) (probes int, beside []string) {
	for _, text := range texts {
		rest := gateVersionProbe.ReplaceAllStringFunc(strings.Join(strings.Fields(text), " "), func(probe string) string {
			aliases := gateVersionProbe.FindStringSubmatch(probe)
			if aliases[1] != aliases[2] || aliases[3] != aliases[2] {
				return probe
			}
			probes++
			return "(the probe)"
		})
		for {
			at := strings.Index(rest, "artifact_versions")
			if at < 0 {
				break
			}
			beside = append(beside, rest[max(0, at-160):min(len(rest), at+160)])
			rest = rest[at+len("artifact_versions"):]
		}
	}
	return probes, beside
}

func createGateProjects(t *testing.T, handler http.Handler) {
	t.Helper()
	createReferenceAPIProject(t, handler, "GATE")
	// Deliberately differ from GatedStepsKnown so the reads must keep the stored order.
	publishGatedSteps(t, handler, "GATE", []string{model.GatedStepSpec, model.GatedStepCriteria})
	createReferenceAPIProject(t, handler, "FREE")
}

// Each surface reads the same kinds at 3 and 12 rows, including an answer row in both Replies
// pages. Every row's gate has the expected steps and states, and exactly the issue read's bytes.
// Count both individual statements and round trips so an N+1 read fails even inside one batch.
func TestTheInboxReadsCarryTheGateInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, _ := newTestServer(t, options)
	createGateProjects(t, handler)

	seeded := map[string]gateSeeded{}
	var threads []string
	add := func(seed gateSeed, title, kind string) string {
		t.Helper()
		item := seedGateIssue(t, handler, seed, title)
		key := item.issue.Key
		seeded[key] = item
		threads = append(threads, inboxDismissReplyPrefix+seedGateReply(t, handler, key, kind))
		return key
	}
	add(gateSeed{project: "FREE", spec: "approved"}, "An approved spec", "comment")
	root := add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "awaiting"},
		"A root under request", "ask")
	add(gateSeed{project: "GATE", parent: root, spec: "changes_requested"}, "A child sent back", "message")

	type sent struct {
		trips, batched, statements []string
	}
	read := func() map[string]sent {
		t.Helper()
		issueGates := map[string]json.RawMessage{}
		for key, want := range seeded {
			gate := readIssueApprovalGate(t, handler, key)
			requireSeededGate(t, "issue detail", want, gate)
			issueGates[key] = gate
		}
		counts := map[string]sent{}
		readPage := func(target string, kinds ...string) {
			t.Helper()
			rows := gateRows(t, countedGet(t, handler, target), target)
			trips, batched := counter.takeBatched()
			statements := slices.Clone(batched)
			for _, trip := range trips {
				if !strings.HasPrefix(trip, "batch of ") {
					statements = append(statements, trip)
				}
			}
			counts[target] = sent{trips, batched, statements}
			if len(rows) != len(seeded) {
				t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(seeded))
			}
			seen := map[string]bool{}
			seenKinds := map[string]bool{}
			for _, row := range rows {
				if row.Issue == nil {
					t.Fatalf("GET %s returned a row without an issue: %+v", target, row)
				}
				key := row.Issue.Key
				if _, ok := seeded[key]; !ok || seen[key] {
					t.Fatalf("GET %s returned an unexpected or repeated issue %s", target, key)
				}
				seen[key], seenKinds[row.Kind] = true, true
				requireSeededGate(t, target, seeded[key], row.Gate)
				if !bytes.Equal(row.Gate, issueGates[key]) {
					t.Fatalf("GET %s: %s gate = %s; issue detail answered %s", target, key, row.Gate, issueGates[key])
				}
			}
			if len(seenKinds) != len(kinds) {
				t.Fatalf("GET %s returned kinds %v, want %v", target, seenKinds, kinds)
			}
			for _, kind := range kinds {
				if !seenKinds[kind] {
					t.Fatalf("GET %s returned no %q row", target, kind)
				}
			}
		}
		readPage("/api/v1/inbox", "question", "approval")
		readPage("/api/v1/me/replies?state=inbox", "ask", "comment", "message")
		readPage("/api/v2/me/threads?state=inbox", "ask", "comment", "message")
		if got := dismissRows(t, handler, database, "alice", threads...); got != len(threads) {
			t.Fatalf("dismissed %d threads, want %d", got, len(threads))
		}
		readPage("/api/v1/me/replies?state=dismissed", "ask", "comment", "message")
		readPage("/api/v2/me/threads?state=dismissed", "ask", "comment", "message")
		if got := restoreRows(t, handler, "alice", threads...); got != len(threads) {
			t.Fatalf("restored %d threads, want %d", got, len(threads))
		}
		return counts
	}

	three := read()
	add(gateSeed{project: "FREE", spec: "draft"}, "A spec nobody asked about", "comment")
	add(gateSeed{project: "FREE", spec: "awaiting", verification: "draft"}, "An ungated spec under request", "ask")
	add(gateSeed{project: "FREE", spec: "changes_requested", verification: "approved"}, "An ungated spec sent back", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "draft"}, "A root nobody asked about", "comment")
	add(gateSeed{project: "GATE", gated: true, spec: "approved", verification: "approved"}, "A root approved on all steps", "ask")
	add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "approved"}, "A root whose spec waits", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "stale", verification: "changes_requested"}, "A root changed after approval", "comment")
	add(gateSeed{project: "GATE", parent: root, spec: "approved"}, "An approved child", "ask")
	add(gateSeed{project: "GATE", parent: root, spec: "draft", verification: "draft"}, "A child nobody asked about", "message")
	twelve := read()
	for target, small := range three {
		large := twelve[target]
		if len(small.statements) != len(large.statements) || len(small.trips) != len(large.trips) {
			t.Fatalf("GET %s: 3 rows took %d statements in %d round trips; 12 rows took %d statements in %d round trips, want the same",
				target, len(small.statements), len(small.trips), len(large.statements), len(large.trips))
		}
		for _, measured := range []sent{small, large} {
			probes, beside := versionReads(measured.statements)
			if probes != 1 || len(beside) != 0 {
				t.Errorf("GET %s read artifact_versions with %d max(number) probes and other reads %q; want one probe and no version histories", target, probes, beside)
			}
			for _, statement := range []string{inboxsql.GateVersions, inboxsql.GateReviews, inboxsql.GateOpenAsks} {
				n := 0
				for _, batched := range measured.batched {
					if batched == statement {
						n++
					}
				}
				if n != 1 {
					t.Errorf("GET %s batched %d copies of a gate statement, want one: %s", target, n, statement)
				}
			}
		}
		t.Logf("GET %s: 3 and 12 rows each took %d statements in %d round trips", target, len(small.statements), len(small.trips))
	}
}

func TestTheInboxGateReadsOneReviewPerDocumentWithHistory(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createGateProjects(t, handler)
	seeded := seedGateIssue(t, handler, gateSeed{
		project: "GATE", gated: true, spec: "draft", verification: "draft",
	}, "Two gate documents with review histories")
	documents := make([]string, 0, len(seeded.lines))
	for _, line := range seeded.lines {
		documents = append(documents, line.document)
	}
	const history = 1000
	seedExec(t, database, "a long review history per gate document", `
		insert into artifact_reviews (artifact_id, version, state, actor, event_seq)
		select d.id::uuid, 1, 'approved', '{"kind":"user","id":"alice"}', n
		from unnest($1::text[]) as d(id) cross join generate_series(1, $2::int) as series(n)
	`, documents, history)
	seedExec(t, database, "review statistics", `analyze artifact_reviews`)

	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the gate plans: %v", err)
	}
	defer connection.Release()
	generic := func(name, statement string) json.RawMessage {
		return explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement,
			[]string{"text[]"}, []string{"array['" + seeded.issue.Key + "']::text[]"})
	}
	const reviewIndex = "artifact_reviews_by_artifact_event_seq"
	want := float64(len(documents))
	check := func(t testing.TB, name string, plan json.RawMessage) {
		t.Helper()
		nodes := explaintest.Nodes(t, plan)
		var visits, rows float64
		keyed := true
		for _, node := range nodes {
			if node.Relation == "artifact_reviews" && strings.HasSuffix(node.Type, " Scan") {
				visits += node.Loops
				rows += rowsVisitedByScan(node)
				keyed = keyed && node.Index == reviewIndex && strings.Contains(node.IndexCond, "artifact_id")
			}
		}
		t.Logf("%s: %.0f review rows read in %.0f visits with %d reviews per document", name, rows, visits, history)
		if visits != want || rows != want || !keyed {
			t.Errorf("%s: want one keyed %s probe reading one review per document; read %.0f in %.0f visits, keyed=%t:\n%s",
				name, reviewIndex, rows, visits, keyed, plan)
		}
		if top := nodes[0]; top.Rows*top.Loops != want {
			t.Errorf("%s: answered %.0f reviews, want %.0f", name, top.Rows*top.Loops, want)
		}
	}
	custom := explaintest.AnalyzedPlanUnder(t, ctx, connection, inboxsql.GateReviews, nil, []string{seeded.issue.Key})
	check(t, "custom plan", custom)
	check(t, "generic plan", generic("gate_reviews", inboxsql.GateReviews))

	// The old query also returned one review per document, but it read the histories first.
	control := generic("gate_reviews_control", inboxsql.GateArtifactsTerms+latestReviewsSelect+
		`array(select id from gate_artifacts where kind = 'doc')`+latestReviewsOrder)
	top := explaintest.Nodes(t, control)[0]
	if top.Rows*top.Loops != want {
		t.Fatalf("the DISTINCT ON control answered %.0f reviews, want %.0f like the gate", top.Rows*top.Loops, want)
	}
	explaintest.RequireControlFails(t, "gate reviews", "DISTINCT ON", "reading the history from reading only the newest review",
		control, func(t testing.TB) { check(t, "DISTINCT ON control", control) })
}

// The replies read sends its page in one batch and, once the page is cut, the page's details in
// one more (readMyReplies): the answers of its ask rows, the approval gates of its issue rows and
// the stored titles of its Agent rows' sessions. A page that holds no issue row reads no gate,
// and an empty page still sends the answers and the titles over empty lists, so the read sends
// the same statements whatever the page holds.
func TestTheRepliesPageBatchesGateAndStoredSessionTitlesTogether(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	seed := seedInboxReadOn(t, options)
	const target = "/api/v1/me/replies?kind=reply,agent&state=inbox&limit=10"
	const titleQuery = "from session_titles "
	read := func(target string) (displaymodel.MyRepliesResponse, []string, []string) {
		t.Helper()
		response := countedGet(t, seed.handler, target)
		requireGateStatus(t, response, http.StatusOK)
		trips, batched := counter.takeBatched()
		return decodeBody[displaymodel.MyRepliesResponse](t, response), trips, batched
	}
	// details is the last batch's statements, which must be want, with the title statement last;
	// trips holds that batch and the page's, and the title statement never runs on its own.
	details := func(trips, batched, want []string) []string {
		t.Helper()
		if len(batched) < len(want)+1 || !slices.Equal(batched[len(batched)-len(want)-1:len(batched)-1], want) ||
			!strings.Contains(batched[len(batched)-1], titleQuery) {
			t.Fatalf("want the page's details batch to end with %q and the title statement; got %q", want, batched)
		}
		var batches []string
		for _, trip := range trips {
			if strings.Contains(trip, titleQuery) {
				t.Fatalf("the title lookup ran on its own: %q", trips)
			}
			if strings.HasPrefix(trip, "batch of ") {
				batches = append(batches, trip)
			}
		}
		if len(batches) != 2 || batches[1] != "batch of "+strconv.Itoa(len(want)+1)+" statements" {
			t.Fatalf("want the page's batch and one details batch of %d statements, got %q", len(want)+1, trips)
		}
		return slices.DeleteFunc(trips, func(sql string) bool { return strings.HasPrefix(sql, "batch of ") })
	}
	mixed := func(name string) []string {
		t.Helper()
		page, trips, batched := read(target)
		agent := slices.IndexFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == seed.agent })
		issue := slices.IndexFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == seed.first })
		if agent < 0 || page.Rows[agent].Session == nil || page.Rows[agent].Session.Name != name ||
			issue < 0 || len(page.Rows[issue].ApprovalGate) == 0 {
			t.Fatalf("want the titled Agent row %q and an issue row with its gate: %+v", name, page.Rows)
		}
		return details(trips, batched, []string{inboxsql.MyReplyAnswers, inboxsql.GateReviews, inboxsql.GateOpenAsks, inboxsql.GateVersions})
	}
	mixed("s1") // A session that never stamped a title is shown by its ID.
	const title = "The canary checker"
	seedExec(t, database, "the Agent session's stored title",
		`insert into session_titles (session_id, title, titled_at) values ('s1', $1, now())`, title)
	withoutBatch := mixed(title)

	empty, trips, batched := read(target + "&offset=10")
	if len(empty.Rows) != 0 || empty.Total == 0 {
		t.Fatalf("want an empty cut of a mixed list: rows=%d total=%d", len(empty.Rows), empty.Total)
	}
	if unbatched := details(trips, batched, []string{inboxsql.MyReplyAnswers}); !slices.Equal(unbatched, withoutBatch) {
		t.Fatalf("the empty cut of a mixed list must read no gate and send what the full page sends besides: trips=%q, want %q",
			unbatched, withoutBatch)
	}
}

func TestAnIssueUnderAnIssueOfAnotherProjectIsARootOfItsOwnProjectsGate(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createGateProjects(t, handler)
	elsewhere := seedGateIssue(t, handler, gateSeed{project: "FREE", spec: "approved"}, "A parent in another project")
	own := seedGateIssue(t, handler, gateSeed{project: "GATE", gated: true, spec: "approved", verification: "approved"}, "A parent in its own project")
	cases := []gateSeeded{
		elsewhere, own,
		seedGateIssue(t, handler, gateSeed{project: "GATE", parent: elsewhere.issue.Key, gated: true, spec: "awaiting", verification: "draft"}, "A root under another project's issue"),
		seedGateIssue(t, handler, gateSeed{project: "GATE", parent: own.issue.Key, spec: "changes_requested", verification: "draft"}, "A child under its own project's issue"),
		seedGateIssue(t, handler, gateSeed{project: "FREE", parent: own.issue.Key, spec: "draft"}, "An ungated issue under the gating project's issue"),
	}
	issueGates := map[string]json.RawMessage{}
	for _, want := range cases {
		key := want.issue.Key
		seedGateReply(t, handler, key, "comment")
		gate := readIssueApprovalGate(t, handler, key)
		requireSeededGate(t, "issue detail", want, gate)
		issueGates[key] = gate
	}
	for _, target := range []string{"/api/v1/inbox", "/api/v1/me/replies?state=inbox"} {
		rows := gateRows(t, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != len(cases) {
			t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(cases))
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if row.Issue == nil {
				t.Fatalf("GET %s returned a row with no issue: %+v", target, row)
			}
			key := row.Issue.Key
			if want := issueGates[key]; seen[key] || want == nil || !bytes.Equal(row.Gate, want) {
				t.Fatalf("GET %s: %s's gate = %s, want %s once", target, key, row.Gate, want)
			}
			seen[key] = true
		}
	}
}

func TestOnlyIssueRowsInTheInboxAndDismissedCarryApprovalGates(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	handler := seed.handler
	document := createProjectDocument(t, handler, "TEST", "Checklist", "# Checklist\n\nOne check.\n")
	projectAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Is the check current?")
	issueAsk := createIssueAsk(t, handler, seed.firstIssue, "Is the issue ready?")
	askRows := gateRows(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice"), "/api/v1/inbox")
	if len(askRows) != 2 {
		t.Fatalf("Inbox has %d asks, want one of a project document and one of an issue", len(askRows))
	}
	wantAsks := map[string]bool{projectAsk: false, issueAsk: true}
	for _, row := range askRows {
		want, held := wantAsks[row.ID]
		delete(wantAsks, row.ID)
		if !held || (row.Gate != nil) != want {
			t.Errorf("unexpected Inbox ask or gate: %s/%s has gate %s", row.Kind, row.ID, row.Gate)
		}
	}
	read := func(path, state string, want map[string]bool) {
		t.Helper()
		target := path + "?kind=reply,agent&state=" + state
		rows := gateRows(t, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != len(want) {
			t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(want))
		}
		for _, row := range rows {
			gate, held := want[row.ThreadID]
			delete(want, row.ThreadID)
			if !held || (row.Gate != nil) != gate {
				t.Errorf("GET %s: unexpected row or gate: %s/%s has gate %s", target, row.Kind, row.ThreadID, row.Gate)
			}
		}
	}
	paths := []string{"/api/v1/me/replies", "/api/v2/me/threads"}
	for _, path := range paths {
		read(path, "unread", map[string]bool{seed.first: false, seed.second: false, seed.other: false, seed.document: false, seed.agent: false})
		read(path, "inbox", map[string]bool{seed.first: true, seed.second: true, seed.other: true, seed.document: false, seed.agent: false})
	}
	if n := dismissRows(t, handler, seed.database, "alice", inboxDismissReplyPrefix+seed.first, inboxDismissReplyPrefix+seed.document, inboxDismissAgentPrefix+seed.agent); n != 3 {
		t.Fatalf("dismissed %d threads, want an issue, a project document and an Agent thread", n)
	}
	for _, path := range paths {
		read(path, "dismissed", map[string]bool{seed.first: true, seed.document: false, seed.agent: false})
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+seed.firstIssue, nil, "alice")
	requireGateStatus(t, response, http.StatusOK)
	if gate := decodeBody[gateReadRow](t, response).Gate; gate != nil {
		t.Errorf("v2 issue detail answered approval_gate %s, want the key absent", gate)
	}
}

func TestMyRepliesApprovalGatesUseThePageSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("from user_threads u")
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
	const project = "SNAP"
	createReferenceAPIProject(t, handler, project)
	seeded := seedGateIssue(t, handler, gateSeed{project: project, spec: "draft"}, "A gate that moves between reads")
	seedGateReply(t, handler, seeded.issue.Key, "comment")
	commits.Arm(func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = $2`,
			[]string{model.GatedStepCriteria}, project); err != nil {
			t.Fatalf("change the gate after reading the reply row: %v", err)
		}
	})
	const target = "/api/v1/me/replies?state=inbox"
	read := func() json.RawMessage {
		t.Helper()
		rows := gateRows(t, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != 1 || rows[0].Issue == nil || rows[0].Issue.Key != seeded.issue.Key {
			t.Fatalf("GET %s: rows = %+v, want the reply row of %s", target, rows, seeded.issue.Key)
		}
		return rows[0].Gate
	}
	during := read()
	if !commits.Fired() {
		t.Fatal("the gate update did not commit between the page read and its gate read")
	}
	requireSeededGate(t, "read that started before the gate changed", seeded, during)
	seeded.lines = []gateSeededLine{{step: model.GatedStepCriteria}}
	requireSeededGate(t, "next read", seeded, read())
}

// batchedCommitBetweenReads is commits on the statements of a batch too: the replies read sends
// its page as a batch (readMyReplies), whose statements a pool reports to a batch tracer alone,
// one by one as their results are read, so the commit lands once the page is read and before the
// batch of its details is sent.
type batchedCommitBetweenReads struct{ *storetest.CommitBetweenReads }

func (batchedCommitBetweenReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c batchedCommitBetweenReads) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	ctx = c.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL, Args: data.Args})
	c.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (batchedCommitBetweenReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A stored list that holds the retired `decisions` step reads without it in the gate, as every
// read of a stored list does (gatedStepsWithout): the issue read and the Inbox draw no line of
// that step, and a list of that step alone gates the spec.
func TestTheApprovalGateReadsAStoredListWithoutTheDecisionsStep(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, held := range []struct {
		project string
		stored  []string
	}{
		{"GATEHELD", []string{inboxsql.RetiredDecisionsStep, model.GatedStepSpec, model.GatedStepCriteria}},
		{"GATEALONE", []string{inboxsql.RetiredDecisionsStep}},
	} {
		createReferenceAPIProject(t, handler, held.project)
		if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = $2`, held.stored, held.project); err != nil {
			t.Fatalf("store %v on %s as the release before published it: %v", held.stored, held.project, err)
		}
		seeded := seedGateIssue(t, handler, gateSeed{project: held.project, gated: true, spec: "draft", verification: "draft"},
			"A root of a project that stores "+strings.Join(held.stored, ", "))
		if len(held.stored) == 1 {
			seeded.lines = seeded.lines[:1]
		}
		requireSeededGate(t, "issue detail", seeded, readIssueApprovalGate(t, handler, seeded.issue.Key))
		rows := gateRows(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice"), "/api/v1/inbox")
		row := slices.IndexFunc(rows, func(row gateReadRow) bool { return row.Issue != nil && row.Issue.Key == seeded.issue.Key })
		if row < 0 {
			t.Fatalf("the Inbox holds no row of %s: %+v", seeded.issue.Key, rows)
		}
		requireSeededGate(t, "Inbox", seeded, rows[row].Gate)
	}
}
