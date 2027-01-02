//go:build twobuild

package main

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const previousCLISpec = "# Decided asks\n\nThe service ships behind a flag.\n\n" +
	":::ask{#first urgency=\"med\" multiple=\"false\"}\nShip the first part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#second urgency=\"med\" multiple=\"false\"}\nShip the second part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#third urgency=\"med\" multiple=\"false\"}\nShip the third part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n\n" +
	":::ask{#fourth urgency=\"med\" multiple=\"false\"}\nShip the fourth part?\n\n- Ship: Now.\n- Hold: Later.\n:::\n"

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
	env := map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "200ms"}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "PRC")
	previous.createProject(t, project, "The previous CLI")
	issue, spec := previous.createIssueIn(t, project, "Decided asks", previousCLISpec)
	first := blockAskOf(t, previous, issue, "first")
	second := blockAskOf(t, previous, issue, "second")
	third := blockAskOf(t, previous, issue, "third")
	fourth := blockAskOf(t, previous, issue, "fourth")
	answerThrough(t, previous, first, "Ship", "Ship the first now.")
	waitForSettlementOwed(t, builds.database, spec, false)
	testwait.Until(t, "the previous build's answer to "+first+" to reach the ask's node", func() (string, bool) {
		state, _, _ := nodeAnswerOf(t, ctx, builds, first)
		return state, state == asks.StateAnswered
	})

	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)

	home := t.TempDir()
	builds.currentCLI(t).runOK(t, current, builds.currentName(), home, "doc-edit", "--issue", issue,
		"--ops-json", `[{"op":"replace","find":"behind a flag","with":"behind a switch"}]`)
	waitForSettlementOwed(t, builds.database, spec, false)
	proseVersion, prose := latestVersionOf(t, current, spec)
	if !strings.Contains(prose, "behind a switch") {
		t.Fatalf("the settled prose edit is missing from version %d:\n%s", proseVersion, prose)
	}

	answerThrough(t, current, second, "Hold", "Hold the second.")
	current.call(t, http.MethodPost, "/api/v1/asks/"+third+"/decline", `{"note":"Not this release."}`, http.StatusOK)
	resolveThrough(t, current, fourth, "Settled in the thread.")
	waitForSettlementOwed(t, builds.database, spec, false)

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

func answerThrough(t *testing.T, p *dispatchProcess, askID, selected, text string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		jsonBody(t, map[string]any{"selected": []string{selected}, "text": text, "expected_edited_at": nil}), http.StatusOK)
}

func resolveThrough(t *testing.T, p *dispatchProcess, askID, reason string) {
	t.Helper()
	p.call(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", jsonBody(t, map[string]any{"state": "resolved", "reason": reason}), http.StatusOK)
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
