package supervise

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	heldDecisions = `{"decisions":["LEGION-208","LEGION-209"]}`
	keptDecisions = `{"decisions":["LEGION-208"]}`
	wholeText     = "A person decided on LEGION-208 and on LEGION-209 while nobody could hear them. Read each."
	narrowedText  = "A person decided on LEGION-208 while nobody could hear it. Read it."
)

type fakeNews struct {
	Task  string         `json:"task"`
	Items []fakeNewsItem `json:"items,omitempty"`
}

type fakeNewsItem struct {
	Issue string `json:"issue"`
	Step  string `json:"step"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

func renderFakeNews(t *testing.T, news []byte) string {
	t.Helper()
	var decoded fakeNews
	if err := json.Unmarshal(news, &decoded); err != nil {
		t.Fatalf("decode the news %s: %v", news, err)
	}
	text := decoded.Task
	for _, item := range decoded.Items {
		text += fmt.Sprintf("\n\nThe approved %s of %s changed: version %d, since version %d.", item.Step, item.Issue, item.To, item.From)
	}
	return text
}

func heldEntryNews(t *testing.T) []byte {
	t.Helper()
	news, err := json.Marshal(fakeNews{Task: wholeText, Items: []fakeNewsItem{{Issue: "LEGION-208", Step: "spec", From: 4, To: 5}}})
	if err != nil {
		t.Fatal(err)
	}
	return news
}

func wantNamesExactly(t *testing.T, when, message string, news []byte) {
	t.Helper()
	if len(news) == 0 {
		t.Fatalf("%s: the delivery carries no news, want the news the held task carried (the prompt is %q)", when, message)
	}
	want := renderFakeNews(t, news)
	before, found := strings.CutSuffix(message, want)
	if !found || strings.Contains(before, "The approved spec") {
		t.Fatalf("%s: the prompt is %q, but the news the delivery carries, %s, renders %q", when, message, news, want)
	}
}

func TestANarrowedRootTaskIsSentWithTheNewsItCarriesAndCreditsOnlyThat(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.token = rootToken
	if _, err := h.store.PutClaim(h.ctx, rootClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(rootClaim())
	h.reach(StateReady)

	entry := startTask(rootToken, 30, 2, 1)
	entry.News = heldEntryNews(t)
	entry.Task, entry.Kept = renderFakeNews(t, entry.News), []byte(heldDecisions)
	h.must(entry)

	h.must(StreamTurnStart{Claim: rootToken})

	h.advance(30 * time.Second)
}
