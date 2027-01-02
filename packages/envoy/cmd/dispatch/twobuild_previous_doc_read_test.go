//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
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
	first := blockAskOf(t, current, issue, "first")
	second := blockAskOf(t, current, issue, "second")
	third := blockAskOf(t, current, issue, "third")
	blockAskOf(t, current, issue, "fourth")

	answerThrough(t, current, first, "Ship", "Ship the first now.")
	answerThrough(t, current, second, "Hold", "Hold the second.")
	current.call(t, http.MethodPost, "/api/v1/asks/"+third+"/resolve", `{"kind":"resolved","reason":"Settled in the thread."}`, http.StatusOK)
	waitForSettlementOwed(t, builds.database, spec, false)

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

	previousServerOwned := askServerAttributesOf(t, readManifest(t, builds.build.path("pmdoc", "schema", "blocks.json")))
	previousRead := builds.previousCLI().runOK(t, current, builds.currentName(), home, "doc-read", "--issue", issue)
	if fromTheServer {
		requireReadFromTheAsksMember(t, "the previous build's", previousServerOwned, previousRead.stdout, want, answered)
	} else {
		requireReadFromTheKeptForm(t, previousServerOwned, previousRead.stdout, want, answered)
	}
	currentRead := builds.currentCLI(t).runOK(t, current, builds.currentName(), home, "doc-read", "--issue", issue)
	requireReadFromTheAsksMember(t, "this build's", pmdoc.ServerAttributes("ask"), currentRead.stdout, want, answered)

	previousToken, currentToken := docReadToken.FindStringSubmatch(previousRead.stdout), docReadToken.FindStringSubmatch(currentRead.stdout)
	if previousToken == nil || currentToken == nil || previousToken[1] != currentToken[1] {
		t.Errorf("the previous build's dispatch doc-read prints the token %q and this build's %q, want one token whichever form the reader read", previousToken, currentToken)
	}
	t.Logf("the previous build's dispatch doc-read (it reads answers from the server: %t):\n%s\nthis build's dispatch doc-read:\n%s",
		fromTheServer, previousRead.stdout, currentRead.stdout)
}

func askServerAttributesOf(t *testing.T, manifest blockManifest) []string {
	t.Helper()
	var names []string
	for _, typ := range manifest.Types {
		if typ.Name != "ask" {
			continue
		}
		for name, attribute := range typ.Attributes {
			if attribute.Server {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		t.Fatalf("the block manifest of version %d declares no server-owned attribute of an ask, so no read of the ask blocks can be checked against it", manifest.Version)
	}
	slices.Sort(names)
	return names
}

func requireReadFromTheKeptForm(t *testing.T, serverOwned []string, printed string, want []decidedAsk, answered map[string][2]string) {
	t.Helper()
	openers := docReadAskOpeners(printed)
	for _, ask := range want {
		attrs, held := openers[ask.block]
		if !held {
			t.Errorf("the previous build's dispatch doc-read prints no ask block %s:\n%s", ask.block, printed)
			continue
		}
		kept := map[string]string{}
		if ask.state != "" {
			kept["state"] = ask.state
		}
		if node, wanted := answered[ask.block]; wanted {
			kept["answered_by"], kept["answered_at"] = node[0], node[1]
		}
		for _, name := range serverOwned {
			value, held := attrs[name]
			wanted, isWanted := kept[name]
			if held != isWanted || isWanted && value != wanted {
				t.Errorf("the previous build's dispatch doc-read prints the ask block %s with %s=%v (held %t), want %q (held %t): the form the release before reads, from the ask's node",
					ask.block, name, value, held, wanted, isWanted)
			}
		}
	}
}

func requireReadFromTheAsksMember(t *testing.T, reader string, serverOwned []string, printed string, want []decidedAsk, answered map[string][2]string) {
	t.Helper()
	if len(serverOwned) == 0 {
		t.Fatalf("%s block manifest declares no server-owned attribute of an ask, so no read of the ask blocks can be checked against it", reader)
	}
	openers := docReadAskOpeners(printed)
	for _, ask := range want {
		attrs, held := openers[ask.block]
		if !held {
			t.Errorf("%s dispatch doc-read prints no ask block %s:\n%s", reader, ask.block, printed)
			continue
		}
		for _, name := range serverOwned {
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
	var current blockManifest
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &current); err != nil {
		t.Fatalf("decode this build's block manifest: %v", err)
	}
	left, declared := current.declared()["decision"]
	if !declared {
		t.Fatal("this build's schema declares no decision type, whose since is the version at which answers left the markdown")
	}
	since, _ := left.numbers()
	return readManifest(t, build.path("pmdoc", "schema", "blocks.json")).Version >= since
}
