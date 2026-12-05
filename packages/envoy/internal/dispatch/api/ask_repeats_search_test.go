package api

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The ask check is the issue check's search over other items (R3), so what it holds of that
// search is held here by comparing the two: the same term picker and share-of-weight score, and
// the same rule for a short text.

// A new text scores the same against an answered ask as against an issue that holds the same
// words, in two projects with equal term statistics. Each candidate holds its words in one item
// (the issue in its title, the ask in its question) and each project holds the same fillers, so
// every word of the text has the same document frequency in both (three of them two, the rest
// one), and the two projects hold as many items as each other; the candidate holds all the
// words but the last, so its score is a share below one that both checks record, each against
// its own floor.
func TestTheAskCheckScoresAnAnsweredAskAsTheIssueCheckScoresAnIssue(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	const issueProject, askProject = "SCRI", "SCRA"
	n := len(askRepeatWords)
	held := strings.Join(askRepeatWords[:n-1], " ")
	text := strings.Join(askRepeatWords, " ")

	createDuplicateTestProject(t, handler, issueProject)
	candidate := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": issueProject, "title": held, "force": true,
	}))
	owner := seedAskProjectAndIssue(t, handler, askProject, "Owner of the answered ask", "")
	_, answeredRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+owner.Key+"/asks", held+"?", "Settled.", nil)
	// The same fillers in both: three words of the text a second time, and its last word.
	for _, project := range []string{issueProject, askProject} {
		for _, title := range []string{
			"Filler " + strings.Join(askRepeatWords[:3], " "),
			"Filler " + askRepeatWords[n-1],
		} {
			requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": project, "title": title, "force": true}))
		}
	}
	// Equal totals: the project that holds fewer items is padded with title-only issue rows, one
	// item each, whose words the text does not hold.
	awaitBackgroundWrites(t, served)
	issueItems := refreshTermStats(t, database, issueProject)
	askItems := refreshTermStats(t, database, askProject)
	padded, fewer := askProject, issueItems-askItems
	if askItems > issueItems {
		padded, fewer = issueProject, askItems-issueItems
	}
	if fewer > 0 {
		titles := make([]string, fewer)
		for index := range titles {
			titles[index] = fmt.Sprintf("Padding %d about zorblax", index)
		}
		seedRelatedTitles(t, database, padded, titles)
		awaitBackgroundWrites(t, served)
		issueItems = refreshTermStats(t, database, issueProject)
		askItems = refreshTermStats(t, database, askProject)
	}
	if issueItems != askItems {
		t.Fatalf("could not equalise the projects' item counts: %d and %d", issueItems, askItems)
	}

	newIssue := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": issueProject, "title": text, "force": true,
	}))
	newAsk := requireCreatedAsk(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+owner.Key+"/asks",
		askBody(text, map[string]any{"force": true}), "agent-token", ""))

	var issueScore, askScore *float64
	for _, row := range askNearCopyChecksV1(t, handler, issueProject, "alice").Checks {
		if row.Kind != "ask" && deref(row.Issue) == newIssue.Key {
			for _, found := range row.Candidates {
				if found.Key == candidate.Key {
					issueScore = &found.Score
				}
			}
		}
	}
	for _, row := range askNearCopyChecksV1(t, handler, askProject, "alice").Checks {
		if row.Kind == "ask" && deref(row.Ask) == newAsk.ID {
			for _, found := range row.Candidates {
				if found.Key == answeredRef {
					askScore = &found.Score
				}
			}
		}
	}
	if issueScore == nil {
		t.Fatalf("the issue check's row of %s names no candidate %s", newIssue.Key, candidate.Key)
	}
	// The fixture's premise: equal statistics weigh the held words alike in both projects, and
	// the share is one the issue check records and both checks reach.
	issueShare := pickedShare(t, served, issueProject, text, askRepeatWords[:n-1])
	askShare := pickedShare(t, served, askProject, text, askRepeatWords[:n-1])
	if math.Abs(issueShare-askShare) > 1e-9 || math.Abs(issueShare-*issueScore) > 1e-9 ||
		issueShare >= 1 || issueShare < max(askRepeatRefuseScore, duplicateNudgeScore) {
		t.Fatalf("fixture: the held words' share is %v in %s and %v in %s, and the issue check recorded %v, want one share in [%v, 1)",
			issueShare, issueProject, askShare, askProject, *issueScore, max(askRepeatRefuseScore, duplicateNudgeScore))
	}
	if askScore == nil {
		t.Fatalf("the ask check recorded no row of kind ask for ask %s that names candidate %s", newAsk.ID, answeredRef)
	}
	if math.Abs(*issueScore-*askScore) > 1e-9 {
		t.Fatalf("the text scores %v against the issue and %v against the answered ask, want one score", *issueScore, *askScore)
	}
}

// A question of fewer than three picked words is judged on equal words alone, as a short issue
// title is: an answered ask with the same words refuses it, and one that holds them and a word
// more (which a share would score at one) does not.
func TestTheAskCheckRefusesAShortQuestionOnlyOnEqualWords(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "SHRT", "Short question rule", "Spec.\n")
	path := "/api/v1/issues/" + issue.Key + "/asks"
	const short = "Zymurgy gnomon?"

	seedAnsweredAskOn(t, handler, path, "Zymurgy gnomon harnolo?", "Kept.", nil)
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "SHRT")
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, path, askBody(short, nil), "agent-token", ""))

	// The same words in another order, answered: the question is refused, naming that ask alone.
	_, sameRef, _ := seedAnsweredAskOn(t, handler, path, "Gnomon, zymurgy?", "Settled.", nil)
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "SHRT")
	body := requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost, path, askBody(short, nil), "agent-token", ""))
	if refs := askCandidateRefs(body.Candidates); !slices.Equal(refs, []string{sameRef}) {
		t.Fatalf("candidates = %v, want [%s] alone", refs, sameRef)
	}
}
