//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const previousCLISpec = "# Decided asks\n\nThe service ships behind a flag.\n\n" +
	":::ask{#first urgency=\"med\" multiple=\"false\"}\nShip the first part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#second urgency=\"med\" multiple=\"false\"}\nShip the second part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#third urgency=\"med\" multiple=\"false\"}\nShip the third part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#fourth urgency=\"med\" multiple=\"false\"}\nShip the fourth part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n"

const answeredBeforeTheCatchUpSpec = "# An answered ask\n\nThe service ships behind a flag.\n\n" +
	":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip the service?\n\n- Ship: Now.\n- Hold: Later.\n:::\n"

var eightAskAttributes = regexp.MustCompile(` (state|answered_by|answered_at|selected|answer|invalid|copied_from|copied_from_document)="`)

var (
	previousCLIAskOpener    = regexp.MustCompile(`(?m)^[> \t-]*:{3,}ask\{[^\n]*$`)
	previousCLIAskAttribute = regexp.MustCompile(` (state|answered_by|answered_at|selected|answer|invalid|copied_from|copied_from_document)="[^"]*"`)
)

func withoutTheEightAskAttributes(markdown string) string {
	return previousCLIAskOpener.ReplaceAllStringFunc(markdown, func(line string) string {
		return previousCLIAskAttribute.ReplaceAllString(line, "")
	})
}

// If this test fails because it is brittle, delete it.
func TestThePreviousReleasesCLIRequestsApprovalOverDecidedAsksOnceTheFleetIsOneBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "PRC")
	previous.createProject(t, project, "The previous CLI")
	issue, spec := previous.createIssueIn(t, project, "Decided asks", previousCLISpec)
	first := settledAskOf(t, previous, issue, "first")
	second := settledAskOf(t, previous, issue, "second")
	third := settledAskOf(t, previous, issue, "third")
	fourth := settledAskOf(t, previous, issue, "fourth")
	answerThrough(t, previous, first, "Ship", "Ship the first now.")
	waitForNoSettlementOwed(t, ctx, builds, spec)
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(time.Second) {
		if state, _, _ := nodeAnswerOf(t, ctx, builds, first); state == asks.StateAnswered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the previous build's answer to %s never reached the ask's node", first)
		}
	}

	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)

	home := t.TempDir()
	builds.currentCLI(t).runOK(t, current, builds.currentName(), home, "doc-edit", "--issue", issue,
		"--ops-json", `[{"op":"replace","find":"behind a flag","with":"behind a switch"}]`)
	waitForNoSettlementOwed(t, ctx, builds, spec)
	proseVersion, _ := latestVersionOf(t, current, spec)

	answerThrough(t, current, second, "Hold", "Hold the second.")
	current.call(t, http.MethodPost, "/api/v1/asks/"+third+"/decline", `{"note":"Not this release."}`, http.StatusOK)
	current.call(t, http.MethodPost, "/api/v1/asks/"+fourth+"/resolve", `{"kind":"resolved","reason":"Settled in the thread."}`, http.StatusOK)
	waitForNoSettlementOwed(t, ctx, builds, spec)

	cli := builds.previousCLI()
	cli.runOK(t, current, builds.currentName(), home, "claim", "--issue", issue)
	requested := cli.run(t, current, home, "request-approval", "--issue", issue, "--summary", "Every ask of the spec is decided.")
	if requested.code != 0 {
		t.Fatalf("the previous build's CLI refused dispatch request-approval on a spec whose asks are all decided:\n%s", requested)
	}

	number, markdown := latestVersionOf(t, current, spec)
	var open []model.Ask
	getJSON(t, current, "/api/v1/issues/"+issue+"/asks?state=open", &open)
	requestedAt := -1
	for _, ask := range open {
		if ask.Kind == "approval" && ask.Approval != nil {
			if document := ask.Approval.Document(spec); document != nil {
				requestedAt = document.Version
			}
		}
	}
	if requestedAt != number {
		t.Errorf("the spec holds an open approval request at version %d, want one at its latest version %d: %+v", requestedAt, number, open)
	}
	if number <= proseVersion {
		t.Errorf("the spec's latest version is %d, want one newer than %d, the prose write's: the answer, the decline and the resolve wrote none", number, proseVersion)
	}

	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read the spec's latest version: %v\n%s", err, markdown)
	}
	for _, want := range []struct {
		block, ask, state string
	}{{"first", first, asks.StateAnswered}, {"second", second, asks.StateAnswered}, {"third", third, asks.StateResolved}, {"fourth", fourth, asks.StateResolved}} {
		node := askBlockOf(tree, want.block)
		if node == nil {
			t.Errorf("the spec's latest version holds no ask block %s:\n%s", want.block, markdown)
			continue
		}
		state, answeredBy, answeredAt := nodeAnswerOf(t, ctx, builds, want.ask)
		if state != want.state || node.Attrs.Block["state"] != state {
			t.Errorf("block %s's opener holds state %v, want its node's %q (the node holds %q)", want.block, node.Attrs.Block["state"], want.state, state)
		}
		if want.state == asks.StateAnswered && (node.Attrs.Block["answered_by"] != answeredBy || node.Attrs.Block["answered_at"] != answeredAt || answeredBy == "" || answeredAt == "") {
			t.Errorf("block %s's opener holds answered_by %v and answered_at %v, want its node's %q and %q", want.block, node.Attrs.Block["answered_by"], node.Attrs.Block["answered_at"], answeredBy, answeredAt)
		}
		if want.state != asks.StateAnswered {
			for _, name := range []string{"answered_by", "answered_at"} {
				if value, held := node.Attrs.Block[name]; held {
					t.Errorf("block %s, whose ask is %s, holds %s=%v", want.block, want.state, name, value)
				}
			}
		}
		for _, name := range []string{"selected", "answer", "invalid"} {
			if value, held := node.Attrs.Block[name]; held {
				t.Errorf("block %s's opener in version %d holds %s=%v", want.block, number, name, value)
			}
		}
	}
	text := current.documentText(t, spec)
	if eightAskAttributes.MatchString(text) {
		t.Errorf("GET /api/v1/artifacts/%s/text, read with Dispatch-Asks: 1, serves a server-owned ask attribute:\n%s", spec, text)
	}
	if want := withoutTheEightAskAttributes(markdown); text != want {
		t.Errorf("GET /api/v1/artifacts/%s/text, read with Dispatch-Asks: 1, serves\n%s\nwant the spec's version %d with none of the eight server-owned ask attributes, character for character:\n%s",
			spec, text, number, want)
	}
	t.Logf("the previous build's CLI requested approval:\n%s\nthe spec's version %d:\n%s", requested, number, markdown)
}

func TestThePreviousReleasesCLIRequestsApprovalOverAnAskItAnsweredBeforeTheCatchUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	statesAnswers := previousStatesAnswersOnAskNodes(t, ctx, builds)
	t.Logf("the %s states a person's answer on the ask's node as it records it: %t", builds.previousName(), statesAnswers)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"})
	issue, spec, ship := answeredThroughThePrevious(t, ctx, builds, "PRW", "The window before the catch-up", "An answered ask")

	answeredVersion, answeredMarkdown := latestVersionOf(t, previous, spec)
	answeredTree, err := pmdoc.ParseRendering(answeredMarkdown)
	if err != nil {
		t.Fatalf("read the spec's version %d: %v\n%s", answeredVersion, err, answeredMarkdown)
	}
	answered := askBlockOf(answeredTree, "ship")
	if answered == nil {
		t.Fatalf("the spec's version %d holds no ask block ship:\n%s", answeredVersion, answeredMarkdown)
	}
	answeredBy := stringAttr(answered, "answered_by")
	answeredAt, answeredAtErr := time.Parse(time.RFC3339Nano, stringAttr(answered, "answered_at"))
	if answered.Attrs.Block["state"] != asks.StateAnswered || answeredBy == "" || answeredAtErr != nil {
		t.Fatalf("the previous build's answer to %s settled into version %d, whose opener holds state %v, answered_by %v and answered_at %v, want the answer's:\n%s",
			ship, answeredVersion, answered.Attrs.Block["state"], answered.Attrs.Block["answered_by"], answered.Attrs.Block["answered_at"], answeredMarkdown)
	}

	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)
	nodeState, nodeAnsweredBy, nodeAnsweredAt := nodeAnswerOf(t, ctx, builds, ship)
	if statesAnswers {
		if nodeState != asks.StateAnswered {
			t.Fatalf("the %s stated the answer to the probe's ask on that ask's node, and not the answer to ask %s on its own: the node holds state %q, answered_by %q and answered_at %q, want the answer it recorded",
				builds.previousName(), ship, nodeState, nodeAnsweredBy, nodeAnsweredAt)
		}
		if at, err := time.Parse(time.RFC3339Nano, nodeAnsweredAt); nodeAnsweredBy != answeredBy || err != nil || !at.Equal(answeredAt) {
			t.Fatalf("the node of ask %s holds answered_by %q and answered_at %q, want %q and %v, which the previous build's version %d stored",
				ship, nodeAnsweredBy, nodeAnsweredAt, answeredBy, answered.Attrs.Block["answered_at"], answeredVersion)
		}
	} else if nodeState == asks.StateAnswered {
		t.Fatalf("the node of ask %s holds the previous build's answer while this build's decisions step is held: the row does not reach the window before the catch-up", ship)
	}

	home := t.TempDir()
	builds.currentCLI(t).runOK(t, current, builds.currentName(), home, "doc-edit", "--issue", issue,
		"--ops-json", `[{"op":"replace","find":"behind a flag","with":"behind a switch"}]`)
	waitForNoSettlementOwed(t, ctx, builds, spec)
	number, markdown := latestVersionOf(t, current, spec)
	if number <= answeredVersion || !strings.Contains(markdown, "behind a switch") {
		t.Fatalf("the spec's latest version is %d, want one newer than %d that holds the agent's change:\n%s", number, answeredVersion, markdown)
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read the spec's version %d: %v\n%s", number, err, markdown)
	}
	block := askBlockOf(tree, "ship")
	if block == nil {
		t.Fatalf("the spec's version %d holds no ask block ship:\n%s", number, markdown)
	}
	if block.Attrs.Block["state"] != asks.StateAnswered {
		t.Errorf("block ship's opener in version %d holds state %v, want %q, which the previous build's version %d stored (the ask's node holds state %q)",
			number, block.Attrs.Block["state"], asks.StateAnswered, answeredVersion, nodeState)
	}
	if block.Attrs.Block["answered_by"] != answeredBy {
		t.Errorf("block ship's opener in version %d holds answered_by %v, want %q, which the previous build's version %d stored", number, block.Attrs.Block["answered_by"], answeredBy, answeredVersion)
	}
	if at, err := time.Parse(time.RFC3339Nano, stringAttr(block, "answered_at")); err != nil || !at.Equal(answeredAt) {
		t.Errorf("block ship's opener in version %d holds answered_at %v, want %v, which the previous build's version %d stored", number, block.Attrs.Block["answered_at"], answered.Attrs.Block["answered_at"], answeredVersion)
	}
	for _, name := range []string{"selected", "answer", "invalid"} {
		if value, held := block.Attrs.Block[name]; held {
			t.Errorf("block ship's opener in version %d holds %s=%v", number, name, value)
		}
	}

	cli := builds.previousCLI()
	cli.runOK(t, current, builds.currentName(), home, "claim", "--issue", issue)
	requested := cli.run(t, current, home, "request-approval", "--issue", issue, "--summary", "The spec's one ask is answered.")
	if requested.code != 0 {
		t.Errorf("the previous build's CLI refused dispatch request-approval on a spec whose one ask it answered:\n%s", requested)
	}
	t.Logf("the previous build's CLI ran request-approval:\n%s\nthe spec's version %d, the previous build's answer:\n%s\nthe spec's version %d, after the agent's change:\n%s",
		requested, answeredVersion, answeredMarkdown, number, markdown)
}

func previousStatesAnswersOnAskNodes(t *testing.T, ctx context.Context, builds *twoBuilds) bool {
	t.Helper()
	_, _, ask := answeredThroughThePrevious(t, ctx, builds, "PRP", "Whether the previous build states answers on ask nodes", "An ask the previous build answers alone")
	state, _, _ := nodeAnswerOf(t, ctx, builds, ask)
	return state == asks.StateAnswered
}

func answeredThroughThePrevious(t *testing.T, ctx context.Context, builds *twoBuilds, prefix, projectName, issueTitle string) (issue, spec, ask string) {
	t.Helper()
	previous := builds.previous()
	project := uniqueProjectKey(t, prefix)
	previous.createProject(t, project, projectName)
	issue, spec = previous.createIssueIn(t, project, issueTitle, answeredBeforeTheCatchUpSpec)
	ask = settledAskOf(t, previous, issue, "ship")
	answerThrough(t, previous, ask, "Ship", "Ship it now.")
	waitForNoSettlementOwed(t, ctx, builds, spec)
	return issue, spec, ask
}

func stringAttr(node *pmdoc.Node, name string) string {
	value, _ := node.Attrs.Block[name].(string)
	return value
}

func settledAskOf(t *testing.T, p *dispatchProcess, issue, blockID string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var listed []struct {
			ID      string  `json:"id"`
			BlockID *string `json:"block_id"`
		}
		getJSON(t, p, "/api/v1/issues/"+issue+"/asks?state=all", &listed)
		for _, ask := range listed {
			if ask.BlockID != nil && *ask.BlockID == blockID {
				return ask.ID
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no ask was indexed from the block %s of %s within 30s: %+v", blockID, issue, listed)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func answerThrough(t *testing.T, p *dispatchProcess, askID, selected, text string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		jsonBody(t, map[string]any{"selected": []string{selected}, "text": text, "expected_edited_at": nil}), http.StatusOK)
}

func waitForNoSettlementOwed(t *testing.T, ctx context.Context, builds *twoBuilds, artifactID string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		time.Sleep(3 * time.Second)
		var owed bool
		if err := builds.database.Pool.QueryRow(ctx, `select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read whether %s owes a settlement: %v", artifactID, err)
		}
		if !owed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still owes a settlement after 60s", artifactID)
		}
	}
}

func latestVersionOf(t *testing.T, p *dispatchProcess, artifactID string) (int, string) {
	t.Helper()
	var artifact struct {
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID, &artifact)
	number := 0
	for _, version := range artifact.Versions {
		number = max(number, version.Number)
	}
	var version struct {
		Markdown string `json:"markdown"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number), &version)
	return number, version.Markdown
}

func askBlockOf(tree *pmdoc.Node, blockID string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" && node.ID() == blockID {
			found = node
		}
		return found == nil
	})
	return found
}

func nodeAnswerOf(t *testing.T, ctx context.Context, builds *twoBuilds, askID string) (state, answeredBy, answeredAt string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(ctx, `
		select kind, to_id from (
			select distinct on (kind, case when to_kind = 'value' then '' else to_id end) kind, to_id, asserted
			from graph_tuples where from_kind = $1 and from_id = $2 and kind = any($3)
			order by kind, case when to_kind = 'value' then '' else to_id end, seq desc) newest
		where asserted
	`, graphstore.KindAsk, askID, []string{graphstore.TupleAnswerState, graphstore.TupleAnsweredBy, graphstore.TupleAnsweredAt})
	if err != nil {
		t.Fatalf("read the node of ask %s: %v", askID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, value string
		if err := rows.Scan(&kind, &value); err != nil {
			t.Fatalf("read a tuple of the node of ask %s: %v", askID, err)
		}
		switch kind {
		case graphstore.TupleAnswerState:
			state = value
		case graphstore.TupleAnsweredBy:
			answeredBy = strings.TrimSpace(value)
		case graphstore.TupleAnsweredAt:
			answeredAt = value
		}
	}
	return state, answeredBy, answeredAt
}

func TestPreviousBuildCannotConsumeOrChangeExactEditOffers(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	_, currentSource := twoBuildCurrentSource(t)
	sameSource := builds.build.commit == currentSource
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_EXACT_EDIT_OFFERS": "on"})
	project := uniqueProjectKey(t, "CHO")
	previous.createProject(t, project, "Exact choices")
	const requirements = "# Spec\n\n:::requirement{#ship}\nShip together.\n:::\n\n" +
		":::requirement{#notes}\nPublish notes.\n:::\n\n" +
		":::requirement{#timing}\nWait for the window.\n:::\n\n" +
		":::requirement{#unrelated}\nKeep the audit log.\n:::\n"
	issue, spec := previous.createIssueIn(t, project, "Choose how to ship", requirements)
	at := "dispatch://" + issue + "/spec#b-"
	check := func(id, serves, body string) string {
		return ":::check{#" + id + ` serves="` + serves + `" when="before_merge"}` + "\n" + body + "\n:::"
	}
	sole := check("spec-only", at+"ship", "Check the release.")
	overlap := check("overlap", at+"notes "+at+"timing", "Check the notes and timing.")
	specShared := check("shared", at+"notes", "Check the notes in the spec.")
	if updated := uploadExcerptDoc(t, current, issue, "spec.md", requirements+"\n"+strings.Join([]string{sole, overlap, specShared}, "\n\n")+"\n"); updated.ID != spec {
		t.Fatalf("updated spec = %s, want %s", updated.ID, spec)
	}
	outside := uploadExcerptDoc(t, current, issue, "other.md",
		":::requirement{#notes}\nPublish the other document.\n:::\n\n"+check("outside", at+"notes", "Check the notes in another document.")+"\n")
	verificationShared := check("shared", at+"timing", "Check the timing in verification.")
	linked := check("linked", at+"notes "+at+"timing", "Check both in verification.")
	verification := uploadExcerptDoc(t, current, issue, "verification.md", "# Verification\n\n"+strings.Join([]string{
		verificationShared,
		linked,
		check("spec-only", at+"unrelated", "Check the audit log."),
		check("wrong-target", "dispatch://"+issue+"/artifact/"+outside.Slug+"#b-notes", "Check the other document."),
	}, "\n\n")+"\n")
	for _, artifact := range []string{spec, verification.ID} {
		current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	}
	issueAsks := "/api/v1/issues/" + issue + "/asks"
	offer := `{"kind":"exact_edit","question":"How should we ship?","options":[` +
		`{"label":"Split","exact_edit":{"replacements":[{"block_id":"ship","before":"Ship together.","after":"Ship separately."}]}},` +
		`{"label":"Broaden","exact_edit":{"replacements":[{"block_id":"ship","before":"Ship together.","after":"Ship separately."},` +
		`{"block_id":"notes","before":"Publish notes.","after":"Publish separate notes."},` +
		`{"block_id":"timing","before":"Wait for the window.","after":"Use separate windows."},` +
		`{"block_id":"overlap","before":"Check the notes and timing.","after":"Check the separate notes and windows."}]}},` +
		`{"label":"Keep"}]}`
	oldOfferStatus := http.StatusBadRequest
	if sameSource {
		oldOfferStatus = http.StatusConflict
	}
	if old := previous.send(t, http.MethodPost, issueAsks, offer, asUser(dispatchTestLogin)); old.status != oldOfferStatus {
		t.Fatalf("previous build must refuse to create a downgraded offer: %s", old)
	}
	if !sameSource {
		current.call(t, http.MethodPost, issueAsks, offer, http.StatusConflict)
	}
	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)
	open := func() model.Ask {
		t.Helper()
		var ask model.Ask
		created := current.call(t, http.MethodPost, issueAsks, offer, http.StatusCreated)
		if err := json.Unmarshal(created, &ask); err != nil || ask.ID == "" || ask.Options[0].ExactEdit == nil {
			t.Fatalf("missing current exact offer: %v %s", err, created)
		}
		return ask
	}
	held, retract := open(), open()
	previous = builds.startPrevious(t, nil)
	requests := []struct {
		name, method, suffix, body string
	}{
		{"edit", http.MethodPatch, "", `{"options":[{"label":"Different"}]}`},
		{"retract", http.MethodPost, "/resolve", `{"kind":"retracted","reason":"Remove it"}`},
		{"select", http.MethodPost, "/answer", `{"selected":["Split"],"expected_edited_at":null}`},
		{"free text", http.MethodPost, "/answer", `{"text":"Plain answer","expected_edited_at":null}`},
	}
	for _, r := range requests {
		t.Run(r.name, func(t *testing.T) {
			var ordinary model.Ask
			created := previous.call(t, http.MethodPost, issueAsks, `{"question":"Ordinary question","options":[{"label":"Split"}]}`, http.StatusCreated)
			if err := json.Unmarshal(created, &ordinary); err != nil || ordinary.ID == "" {
				t.Fatalf("open ordinary ask: %v %s", err, created)
			}
			previous.call(t, r.method, "/api/v1/asks/"+ordinary.ID+r.suffix, r.body, http.StatusOK)
			if sameSource && r.name == "retract" {
				previous.call(t, r.method, "/api/v1/asks/"+retract.ID+r.suffix, r.body, http.StatusOK)
				return
			}
			response := previous.send(t, r.method, "/api/v1/asks/"+held.ID+r.suffix, r.body, asUser(dispatchTestLogin))
			if response.status < 400 {
				t.Fatalf("older build consumed or edited held choice: %s", response)
			}
			var state string
			var options []byte
			if err := builds.database.Pool.QueryRow(t.Context(), `select state, options from asks where id = $1`, held.ID).Scan(&state, &options); err != nil || state != "open" || !strings.Contains(string(options), `"exact_edit"`) || !strings.Contains(string(options), "Ship separately.") {
				t.Fatalf("held choice changed: %s %s %v", state, options, err)
			}
		})
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `update asks set question = 'bypass' where id = $1`, held.ID); err == nil ||
		!strings.Contains(err.Error(), "the exact-edit ask requires a compatible server") {
		t.Fatalf("the store did not fence the held choice: %v", err)
	}
	stop(t, current)
	current = builds.startCurrent(t, nil)
	current.call(t, http.MethodPost, issueAsks, offer, http.StatusConflict)
	current.call(t, http.MethodPost, "/api/v1/asks/"+held.ID+"/decline", `{}`, http.StatusConflict)
	current.call(t, http.MethodPut, "/api/v2/asks/"+held.ID+"/state", `{"state":"resolved","reason":"Close without a choice"}`, http.StatusConflict)
	if !sameSource {
		current.call(t, http.MethodPost, "/api/v1/asks/"+retract.ID+"/resolve", requests[1].body, http.StatusOK)
	}
	var credential struct {
		Token string `json:"token"`
	}
	minted := current.call(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"Exact answer test","scopes":["person","approve"]}`, http.StatusCreated)
	if err := json.Unmarshal(minted, &credential); err != nil || credential.Token == "" {
		t.Fatal("the test owner could not create a personal token for the exact choice")
	}
	cli := builds.currentCLI(t)
	cli.token = credential.Token
	home := t.TempDir()
	read := cli.runOK(t, current, builds.currentName(), home, "read", "--ref", "dispatch://"+issue+"/ask/"+held.ID)
	if !strings.Contains(read.stdout, "Ship together.") || !strings.Contains(read.stdout, "Ship separately.") {
		t.Fatal("dispatch read did not show both sides of the exact replacement")
	}
	soleLine := "  Check " + spec + "#spec-only: " + strconv.Quote(sole)
	wantChecks := [][]string{
		{soleLine},
		{
			soleLine,
			"  Check " + spec + "#overlap: " + strconv.Quote(overlap),
			"  Check " + spec + "#shared: " + strconv.Quote(specShared),
			"  Check " + verification.ID + "#shared: " + strconv.Quote(verificationShared),
			"  Check " + verification.ID + "#linked: " + strconv.Quote(linked),
		},
		nil,
	}
	lines := strings.Split(read.stdout, "\n")
	atOption := 0
	for index, name := range []string{"Split", "Broaden", "Keep"} {
		var shown []string
		header := "- " + name
		for atOption < len(lines) && lines[atOption] != header && !strings.HasPrefix(lines[atOption], header+" (") {
			atOption++
		}
		if atOption == len(lines) {
			t.Fatalf("dispatch read did not show option %q:\n%s", name, read.stdout)
		}
		atOption++
		for atOption < len(lines) && !strings.HasPrefix(lines[atOption], "- ") && !strings.HasPrefix(lines[atOption], "State:") {
			if strings.HasPrefix(lines[atOption], "  Check ") {
				shown = append(shown, lines[atOption])
			}
			atOption++
		}
		if !slices.Equal(shown, wantChecks[index]) {
			t.Fatalf("dispatch read option %q checks = %q, want %q", name, shown, wantChecks[index])
		}
	}
	t.Logf("bundled CLI offer before selection:\n%s", read.stdout)
	answer := cli.runOK(t, current, builds.currentName(), home, "answer", "--ask", held.ID, "--option", "Split", "--edited-at", "null", "--exact-edit-version", "1")
	if !strings.Contains(answer.stdout, spec+"@v") {
		t.Fatal("dispatch answer did not print the resulting approved version")
	}
	_, markdown := latestVersionOf(t, current, spec)
	if !strings.Contains(markdown, "Ship separately.") || strings.Contains(markdown, "Ship together.") {
		t.Fatalf("exact choice after switching off offers: %q", markdown)
	}
}
