//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var docReadToken = regexp.MustCompile(`(?m)^Document token: (\S+)$`)

func docReadAskOpeners(printed string) map[string]pmdoc.BlockValues {
	openers := map[string]pmdoc.BlockValues{}
	for _, line := range previousCLIAskOpener.FindAllString(printed, -1) {
		_, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(line, "> \t-"))
		if id, _ := attrs[pmdoc.BlockIDAttr].(string); opens && id != "" {
			openers[id] = attrs
		}
	}
	return openers
}

type decidedAsk struct {
	block, ask, state, words string
}

// Only this build serves. Through it an agent writes a spec that holds four asks, and a person
// answers two of them, resolves the third and leaves the fourth open. What the previous build's
// `dispatch doc-read` of the spec prints depends on whether that build reads a person's answer from
// the server, which the row reads from the version of the block manifest the build ships
// (previousReadsAnswersFromTheServer), never from its commit. A build that reads answers from the
// blocks, as the release before this one does, prints the state, the answerer and the time of each
// answered ask on its block's opening line, equal to the ask's node, the state of the resolved ask,
// no state on the open ask, and no answer's words on any block. A build that reads answers from the
// server, as this tree built as the previous build in dispatch_twobuild_same_test does, prints
// what this build's own read prints. This build's `dispatch doc-read` of the same spec
// prints none of the eight server-owned attributes on any block, and each answer in its trailer from
// the asks member. Both reads print the same token.
func TestThePreviousReleasesDocReadReadsWhichAsksAreDecided(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	fromTheServer := previousReadsAnswersFromTheServer(t, builds.build)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "PDR")
	current.createProject(t, project, "The previous doc-read")
	home := t.TempDir()
	created := builds.currentCLI(t).runOK(t, current, builds.currentName(), home,
		"issue", "--project", project, "--title", "Decided asks read", "--spec", previousCLISpec, "--force")
	issue := key(t, project, created.stdout)
	var read servedIssue
	getJSON(t, current, "/api/v1/issues/"+issue, &read)
	spec := read.PrimaryArtifactID
	first := settledAskOf(t, current, issue, "first")
	second := settledAskOf(t, current, issue, "second")
	third := settledAskOf(t, current, issue, "third")
	settledAskOf(t, current, issue, "fourth")

	answerThrough(t, current, first, "Ship", "Ship the first now.")
	answerThrough(t, current, second, "Hold", "Hold the second.")
	current.call(t, http.MethodPost, "/api/v1/asks/"+third+"/resolve", `{"kind":"resolved","reason":"Settled in the thread."}`, http.StatusOK)
	waitForNoSettlementOwed(t, ctx, builds, spec)

	want := []decidedAsk{
		{"first", first, asks.StateAnswered, "Ship the first now."},
		{"second", second, asks.StateAnswered, "Hold the second."},
		{"third", third, asks.StateResolved, ""},
		{"fourth", "", "", ""},
	}
	answered := map[string][2]string{}
	for _, ask := range want {
		if ask.state != asks.StateAnswered {
			continue
		}
		state, answeredBy, answeredAt := nodeAnswerOf(t, ctx, builds, ask.ask)
		if state != asks.StateAnswered || answeredBy == "" || answeredAt == "" {
			t.Fatalf("the node of ask %s (block %s) holds state %q, answered_by %q and answered_at %q, want the person's answer", ask.ask, ask.block, state, answeredBy, answeredAt)
		}
		answered[ask.block] = [2]string{answeredBy, answeredAt}
	}

	previousRead := builds.previousCLI().runOK(t, current, builds.currentName(), home, "doc-read", "--issue", issue)
	if fromTheServer {
		requireReadFromTheAsksMember(t, "the previous build's", previousRead.stdout, want, answered)
	} else {
		requireReadFromTheKeptForm(t, previousRead.stdout, want, answered)
	}
	currentRead := builds.currentCLI(t).runOK(t, current, builds.currentName(), home, "doc-read", "--issue", issue)
	requireReadFromTheAsksMember(t, "this build's", currentRead.stdout, want, answered)

	previousToken, currentToken := docReadToken.FindStringSubmatch(previousRead.stdout), docReadToken.FindStringSubmatch(currentRead.stdout)
	if previousToken == nil || currentToken == nil || previousToken[1] != currentToken[1] {
		t.Errorf("the previous build's dispatch doc-read prints the token %q and this build's %q, want one token whichever form the reader read", previousToken, currentToken)
	}
	t.Logf("the previous build's dispatch doc-read (it reads answers from the server: %t):\n%s\nthis build's dispatch doc-read:\n%s",
		fromTheServer, previousRead.stdout, currentRead.stdout)
}

func requireReadFromTheKeptForm(t *testing.T, printed string, want []decidedAsk, answered map[string][2]string) {
	t.Helper()
	openers := docReadAskOpeners(printed)
	for _, ask := range want {
		attrs, held := openers[ask.block]
		if !held {
			t.Errorf("the previous build's dispatch doc-read prints no ask block %s:\n%s", ask.block, printed)
			continue
		}
		switch state, stated := attrs["state"]; {
		case ask.state == "" && stated:
			t.Errorf("the previous build's dispatch doc-read prints the open ask block %s with state=%v, want no state, as the release before reads an open ask", ask.block, state)
		case ask.state != "" && !stated:
			t.Errorf("the previous build's dispatch doc-read prints the ask block %s with no state, want state=%q, as its node holds it", ask.block, ask.state)
		case ask.state != "" && state != ask.state:
			t.Errorf("the previous build's dispatch doc-read prints the ask block %s with state=%v, want state=%q, as its node holds it", ask.block, state, ask.state)
		}
		if node, wanted := answered[ask.block]; wanted && (attrs["answered_by"] != node[0] || attrs["answered_at"] != node[1]) {
			t.Errorf("the previous build's dispatch doc-read prints the ask block %s with answered_by=%v and answered_at=%v, want its node's %q and %q", ask.block, attrs["answered_by"], attrs["answered_at"], node[0], node[1])
		}
		for _, name := range []string{"selected", "answer", "invalid"} {
			if value, held := attrs[name]; held {
				t.Errorf("the previous build's dispatch doc-read prints the ask block %s with %s=%v, want no answer's words on any block", ask.block, name, value)
			}
		}
	}
}

func requireReadFromTheAsksMember(t *testing.T, reader, printed string, want []decidedAsk, answered map[string][2]string) {
	t.Helper()
	openers := docReadAskOpeners(printed)
	for _, ask := range want {
		attrs, held := openers[ask.block]
		if !held {
			t.Errorf("%s dispatch doc-read prints no ask block %s:\n%s", reader, ask.block, printed)
			continue
		}
		for _, name := range []string{"state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document"} {
			if value, held := attrs[name]; held {
				t.Errorf("%s dispatch doc-read prints the ask block %s with %s=%v, want none of the eight server-owned ask attributes on any block", reader, ask.block, name, value)
			}
		}
		node, wanted := answered[ask.block]
		if !wanted {
			continue
		}
		id, _ := json.Marshal(ask.block)
		quoted, _ := json.Marshal(ask.words)
		if line := fmt.Sprintf("Answered %s by %s at %s: %s", id, node[0], node[1], quoted); !strings.Contains(printed, line) {
			t.Errorf("%s dispatch doc-read prints no line opening %q, the answer the asks member holds:\n%s", reader, line, printed)
		}
	}
}

func previousReadsAnswersFromTheServer(t *testing.T, build previousBuild) bool {
	t.Helper()
	left, declared := pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "decision"}.Versions()
	if !declared {
		t.Fatal("this build's schema declares no decision type, whose since is the version at which answers left the markdown")
	}
	return readManifest(t, build.path("pmdoc", "schema", "blocks.json")).Version >= left.Since
}
