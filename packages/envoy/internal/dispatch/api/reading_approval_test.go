package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	readingProse       = "The service ships behind a flag."
	readingDecisionOne = "We chose REST."
	readingDecisionTwo = "We chose Postgres."
	readingReason      = "A client that needs streaming would change it."
	readingCertainty   = ` uncertainty="medium" uncertainty_reason="` + readingReason + `"`
	readingOfOne       = "The agent reads it as REST for every service."
	readingQuestion    = "Which transport do we expose?"
	readingOpenWords   = "Which region goes first?"
	readingAskWithout  = ":::ask{#a2 urgency=\"med\" multiple=\"false\"}\n" + readingOpenWords + "\n:::\n"
	readingStillOpen   = "Which store holds the queue?"
	readingOpenAsk     = ":::ask{#a3 urgency=\"low\" multiple=\"false\"}\n" + readingStillOpen + "\n\n- Postgres: The one we run\n- Redis: The faster one\n:::\n"
	readingDeclined    = "Who owns the rollout?"
	readingDeclinedAsk = ":::ask{#a4 urgency=\"high\" multiple=\"false\"}\n" + readingDeclined + "\n\n- Ops: The ops team\n- Dev: The service team\n:::\n"
	readingDeclineNote = "Not mine to choose: ask the design lead."
	readingSpec        = "# Plan\n\n" + readingProse + "\n\n" +
		"::::decision{#d1" + readingCertainty + "}\n" + readingDecisionOne + "\n\n:::reading{#r1}\n" + readingOfOne + "\n:::\n::::\n\n" +
		":::decision{#d2}\n" + readingDecisionTwo + "\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n" + readingQuestion + "\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
		readingAskWithout + "\n" + readingOpenAsk + "\n" + readingDeclinedAsk
	readingOfTwo    = "The agent reads it as Postgres for every store."
	readingOfAnswer = "The agent reads the answer as the quiet region first."
)

func readingCarrySentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the readings of its decisions and of its answered asks, which change no decision, were the whole change since it.", from)
}

func readingAndAttributeCarrySentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the readings of its decisions and of its answered asks, which change no decision, and the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it.", from)
}

type readingFixture struct {
	issueKey, artifactID string
	approval             model.ArtifactReview
	open, declined       string
}

func approvedReadingSpec(t *testing.T, handler http.Handler, database *store.Store, title string) readingFixture {
	t.Helper()
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "spec": readingSpec, "force": true, "actor": sessionActor(),
	})
	requireAgentWrite(t, "the agent's issue "+title, created, http.StatusCreated)
	issue := decodeBody[model.Issue](t, created)
	asks := readingAsksOpened(t, handler, issue.Key, map[string]string{
		"a1": readingQuestion, "a2": readingOpenWords, "a3": readingStillOpen, "a4": readingDeclined,
	})
	answerDecisionBlock(t, handler, asks["a1"], "alice", []string{"REST"}, "", nil)
	answerDecisionBlock(t, handler, asks["a2"], "alice", []string{}, "The quiet one, East.", nil)
	if declined := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["a4"]+"/decline",
		map[string]any{"note": readingDeclineNote}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("alice declines a4: status=%d body=%s", declined.Code, declined.Body.String())
	}
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	requireDecidedByNode(t, database, "the agent's decision d1", spec.address("d1"), graphstore.KindSession, decidingSession)
	requireValue(t, database, spec.address("d1"), refs.ValueUncertainty, "medium")
	requireValue(t, database, spec.address("d1"), refs.ValueUncertaintyReason, readingReason)
	awaitSettled(t, database, issue.PrimaryArtifactID)
	approval := reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	return readingFixture{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, approval: approval, open: asks["a3"], declined: asks["a4"]}
}

func readingAsksOpened(t *testing.T, handler http.Handler, issueKey string, questions map[string]string) map[string]string {
	t.Helper()
	ids := make(map[string]string, len(questions))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the asks of %s: status=%d body=%s", issueKey, listed.Code, listed.Body.String())
		}
		for _, ask := range decodeBody[[]model.Ask](t, listed) {
			if ask.BlockID == nil {
				continue
			}
			if question, asked := questions[*ask.BlockID]; asked && ask.Question == question && ask.State == "open" {
				ids[*ask.BlockID] = ask.ID
			}
		}
		if len(ids) == len(questions) {
			return ids
		}
		if time.Now().After(deadline) {
			t.Fatalf("settlement opened the asks %v on %s, want one for each block of %v", ids, issueKey, questions)
		}
	}
}

func requireOpenAndDeclinedAsks(t *testing.T, handler http.Handler, fixture readingFixture, number int, markdown string) {
	t.Helper()
	stored := askServerAttribute.ReplaceAllString(markdown, "")
	for _, block := range []string{readingOpenAsk, readingDeclinedAsk} {
		if written := askServerAttribute.ReplaceAllString(block, ""); !strings.Contains(stored, written) {
			t.Fatalf("version %d reads\n%s\nwant it holding the ask block\n%s\nbut for its server-owned attributes", number, markdown, written)
		}
	}
	if open := readBlockAsk(t, handler, fixture.open); open.State != "open" {
		t.Fatalf("a3 reads %q at version %d, want it still open", open.State, number)
	}
	declined := readBlockAsk(t, handler, fixture.declined)
	if declined.State != "resolved" || declined.Resolution == nil || declined.Resolution.Kind != model.AskResolutionDeclined ||
		declined.Resolution.Reason != readingDeclineNote {
		t.Fatalf("a4 reads %q with the resolution %+v at version %d, want it declined with the note %q", declined.State, declined.Resolution, number, readingDeclineNote)
	}
}

func replacedOnce(t *testing.T, markdown, old, with string) string {
	t.Helper()
	if count := strings.Count(markdown, old); count != 1 {
		t.Fatalf("the spec holds %q %d times, want once:\n%s", old, count, markdown)
	}
	return strings.Replace(markdown, old, with, 1)
}

type readingWrite struct {
	name        string
	upload      func(t *testing.T, markdown string) string
	edit        []map[string]string
	rewritesAsk bool
	holds       string
	drops       string
}

func (write readingWrite) carryReasons(from int, upload bool) []string {
	if !upload && !write.rewritesAsk {
		return []string{readingCarrySentence(from)}
	}
	return []string{readingAndAttributeCarrySentence(from), attributeRemovalChainSentence(from, from+1)}
}

func attributeRemovalChainSentence(from, carriedTo int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the server-owned attributes of its ask blocks, which hold no answer, were the whole change since version %d, which that approval was carried to.", from, carriedTo)
}

var readingWrites = []readingWrite{
	{
		name: "a reading added under a decision",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, ":::decision{#d2 replaced=\"false\"}\n"+readingDecisionTwo+"\n:::\n",
				"::::decision{#d2 replaced=\"false\"}\n"+readingDecisionTwo+"\n\n:::reading{#r2}\n"+readingOfTwo+"\n:::\n::::\n")
		},
		edit: []map[string]string{replaceOp(readingDecisionTwo,
			"::::decision{#d2}\n"+readingDecisionTwo+"\n\n:::reading{#r2}\n"+readingOfTwo+"\n:::\n::::")},
		holds: ":::reading{#r2}\n" + readingOfTwo + "\n:::\n",
	},
	{
		name: "a reading added inside an answered ask",
		upload: func(t *testing.T, markdown string) string {
			opened := replacedOnce(t, markdown, ":::ask{#a2 ", "::::ask{#a2 ")
			return replacedOnce(t, opened, readingOpenWords+"\n:::\n",
				readingOpenWords+"\n\n:::reading{#r3}\n"+readingOfAnswer+"\n:::\n::::\n")
		},
		edit: []map[string]string{replaceOp(readingOpenWords,
			"::::ask{#a2 urgency=\"med\" multiple=\"false\"}\n"+readingOpenWords+"\n\n:::reading{#r3}\n"+readingOfAnswer+"\n:::\n::::")},
		rewritesAsk: true,
		holds:       ":::reading{#r3}\n" + readingOfAnswer + "\n:::\n",
	},
	{
		name: "a reading added inside the answered ask that offers options",
		upload: func(t *testing.T, markdown string) string {
			opened := replacedOnce(t, markdown, ":::ask{#a1 ", "::::ask{#a1 ")
			return replacedOnce(t, opened, "Streaming\n:::\n",
				"Streaming\n\n:::reading{#r4}\n"+readingOfAnswer+"\n:::\n::::\n")
		},
		holds: ":::reading{#r4}\n" + readingOfAnswer + "\n:::\n",
	},
	{
		name: "a reading's text edited",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, "for every service.", "for every public service.")
		},
		edit:  []map[string]string{replaceOp("for every service.", "for every public service.")},
		holds: "The agent reads it as REST for every public service.",
		drops: readingOfOne,
	},
	{
		name: "a reading removed",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, "::::decision{#d1"+readingCertainty+" replaced=\"false\"}\n"+readingDecisionOne+"\n\n:::reading{#r1}\n"+readingOfOne+"\n:::\n::::\n",
				":::decision{#d1"+readingCertainty+" replaced=\"false\"}\n"+readingDecisionOne+"\n:::\n")
		},
		edit:  []map[string]string{{"op": "delete", "block": "r1"}},
		holds: ":::decision{#d1" + readingCertainty + " replaced=\"false\"}\n" + readingDecisionOne + "\n:::\n",
		drops: readingOfOne,
	},
}

var supersedingWrites = []readingWrite{
	{name: "the decision's own words changed", edit: []map[string]string{replaceOp(readingDecisionOne, "We chose gRPC.")}},
	{name: "prose outside any reading changed", edit: []map[string]string{replaceOp(readingProse, "The service ships behind a flag and a canary.")}},
	{name: "the decision's words and the prose changed at once, beside a reading", edit: []map[string]string{
		replaceOp(readingDecisionOne, "We chose gRPC."),
		replaceOp(readingProse, "The service ships behind a flag and a canary."),
		replaceOp("for every service.", "for every public service."),
	}},
	{name: "a reading retyped into a decision", edit: []map[string]string{{"op": "retype", "block": "r1", "type": "decision"}}},
}

func writeReadingSpec(t *testing.T, handler http.Handler, database *store.Store, fixture readingFixture, write readingWrite, upload bool, versions int) *testWriteAdvice {
	t.Helper()
	first, latest := fixture.approval.Version+1, fixture.approval.Version+versions
	var advice *testWriteAdvice
	if upload {
		uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/artifacts", map[string]any{
			"actor": sessionActor(), "name": "spec.md", "content": write.upload(t, documentMarkdown(t, handler, fixture.artifactID)),
			"precondition": uploadBase(t, handler, fixture.artifactID),
		})
		advice = adviceFromResponse(t, uploaded.Code, uploaded.Body.String())
		waitForArtifactVersion(t, handler, fixture.artifactID, first)
	} else {
		advice = agentEdit(t, handler, fixture.artifactID, first, write.edit...)
	}
	awaitSettled(t, database, fixture.artifactID)
	if stored := documentVersions(t, handler, fixture.artifactID); stored[len(stored)-1].Number != latest {
		t.Fatalf("%s: once the spec owes no settlement its latest version is %d, want %d: the write stores %d versions past the approved version %d",
			write.name, stored[len(stored)-1].Number, latest, versions, fixture.approval.Version)
	}
	for version := first; version <= latest; version++ {
		stored := versionMarkdown(t, handler, fixture.artifactID, version)
		if !strings.Contains(stored, write.holds) || write.drops != "" && strings.Contains(stored, write.drops) {
			t.Fatalf("%s: version %d reads back as\n%s\nwant it holding %q and not %q", write.name, version, stored, write.holds, write.drops)
		}
		requireOpenAndDeclinedAsks(t, handler, fixture, version, stored)
	}
	return advice
}

func requireApprovedAtTheCurrentVersion(t *testing.T, handler http.Handler, fixture readingFixture, advice *testWriteAdvice, reasons []string, what string) {
	t.Helper()
	approved, written := fixture.approval.Version, fixture.approval.Version+len(reasons)
	reviews := documentReviews(t, handler, fixture.artifactID)
	reached := 0
	for _, review := range reviews {
		if review.State == "approved" {
			reached = review.Version
			break
		}
	}
	got := readApproval(t, handler, fixture.artifactID)
	if got.Approval == nil || got.Approval.State != "approved" || got.Approval.Version == nil || *got.Approval.Version != got.Approval.LatestVersion {
		state, at, latest := "none", 0, 0
		if got.Approval != nil {
			state, latest = got.Approval.State, got.Approval.LatestVersion
			if got.Approval.Version != nil {
				at = *got.Approval.Version
			}
		}
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers the approval %s at version %d with the latest version %d, so the current version is not approved: the carry reached version %d, and the person must approve version %d again",
			what, fixture.artifactID, state, at, latest, reached, latest)
	}
	if got.Approval.LatestVersion != written {
		t.Fatalf("%s: the latest version is %d, want %d, the last of the %d versions the write stored", what, got.Approval.LatestVersion, written, len(reasons))
	}
	var person *servedReview
	for index := range reviews {
		if reviews[index].ID == fixture.approval.ID {
			person = &reviews[index]
		}
	}
	if person == nil || person.Version != approved || person.State != "approved" || len(reviews) != len(reasons)+1 {
		t.Fatalf("%s: the reviews are %+v, want the person's approval %s still standing at version %d and one carry for each of the %d versions the write stored",
			what, reviews, fixture.approval.ID, approved, len(reasons))
	}
	for offset, reason := range reasons {
		version := approved + 1 + offset
		carried := reviews[len(reasons)-1-offset]
		if carried.ID == fixture.approval.ID || carried.Version != version || carried.State != "approved" || string(carried.Actor) != string(person.Actor) ||
			carried.Reason == nil || *carried.Reason != reason {
			recorded := "<none>"
			if carried.Reason != nil {
				recorded = *carried.Reason
			}
			t.Fatalf("%s: the review of version %d is %+v (reason %q), want the carry approving it as %s with the reason %q",
				what, version, carried, recorded, person.Actor, reason)
		}
	}
	if advice.SupersededApproval != nil {
		t.Fatalf("%s: the write's advice reports the superseded approval %+v, want none: its version carries the approval", what, advice.SupersededApproval)
	}
}

func requireSupersededByTheWrite(t *testing.T, handler http.Handler, fixture readingFixture, advice *testWriteAdvice, what string) {
	t.Helper()
	approved := fixture.approval.Version
	got := readApproval(t, handler, fixture.artifactID)
	if got.Approval == nil {
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers no approval state at all", what, fixture.artifactID)
	}
	if got.Approval.State == "approved" && got.Approval.Version != nil && *got.Approval.Version == got.Approval.LatestVersion {
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers the latest version %d approved, want no approval of it: the write changed more than a reading",
			what, fixture.artifactID, got.Approval.LatestVersion)
	}
	if superseded := advice.SupersededApproval; superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 || superseded.ApprovedBy != "alice" {
		t.Fatalf("%s: the write's advice reports the superseded approval %+v, want alice's approval of version %d superseded by version %d",
			what, advice.SupersededApproval, approved, approved+1)
	}
}

// A person approves the fixture spec at a version - the agent's decision with its level of
// certainty, its reason and a reading under it, beside an answered ask, an open one and a declined
// one with a note (approvedReadingSpec) - and a session writes a reading under one of its
// decisions and reads the document back once it owes no settlement; the four reads after the
// write find the current version approved (requireApprovedAtTheCurrentVersion), the open and the
// declined ask standing in each version that carries (requireOpenAndDeclinedAsks). The same holds
// for a reading added inside the person's answered ask, an edit of a reading's text and the
// removal of one, each written as an upload of the whole document and as an edit of it (the
// reading inside the ask that offers options as an upload alone: readingWrites). A write that
// writes a decided ask's block from the agent's text stores two versions, each carried
// (readingWrite.carryReasons). Four writes still supersede the approval: the decision's own
// words, prose outside any reading, both at once beside a reading, and a reading retyped into a
// decision (requireSupersededByTheWrite).
// If this test fails because it is brittle, delete it.
func TestAReadingKeepsAPersonsApprovalOfTheCurrentSpec(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "TEST project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issues := 0
	fixture := func(t *testing.T) readingFixture {
		t.Helper()
		issues++
		return approvedReadingSpec(t, handler, database, fmt.Sprintf("Reading fixture %d", issues))
	}
	for _, write := range readingWrites {
		for _, upload := range []bool{true, false} {
			if !upload && write.edit == nil {
				continue
			}
			how := "an edit of the document"
			if upload {
				how = "an upload of the whole document"
			}
			t.Run(write.name+", by "+how, func(t *testing.T) {
				spec := fixture(t)
				reasons := write.carryReasons(spec.approval.Version, upload)
				advice := writeReadingSpec(t, handler, database, spec, write, upload, len(reasons))
				requireApprovedAtTheCurrentVersion(t, handler, spec, advice, reasons, write.name+", by "+how)
				t.Logf("%s, by %s: version %d reads approved, carried from the person's approval of version %d",
					write.name, how, spec.approval.Version+len(reasons), spec.approval.Version)
			})
		}
	}
	for _, write := range supersedingWrites {
		t.Run(write.name, func(t *testing.T) {
			spec := fixture(t)
			advice := agentEdit(t, handler, spec.artifactID, spec.approval.Version+1, write.edit...)
			requireSupersededByTheWrite(t, handler, spec, advice, write.name)
			t.Logf("%s: version %d supersedes the person's approval of version %d", write.name, spec.approval.Version+1, spec.approval.Version)
		})
	}
}
