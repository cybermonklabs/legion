package api

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// longSpecRunes is the length, in characters, of the spec the tests below write: past the start of
// the spec an issue's text at text version 2 holds (embedding_issue_spec_runes, L), so its cut shows.
const longSpecRunes = 40000

// longSpec is a spec of exactly longSpecRunes characters: paragraphs that each hold a character of
// two bytes, so a cut by bytes and a cut by characters fall in different places.
func longSpec() string {
	const paragraph = "Requirement: the café's next set embeds the start of this spec.\n\n"
	runes := []rune(strings.Repeat(paragraph, longSpecRunes/utf8.RuneCountInString(paragraph)+1))
	return string(runes[:longSpecRunes])
}

// issueWithLongSpec writes, through POST /api/v1/issues, an issue under title with longSpec as its
// spec, while a set of the new store at text version 2 is live, and answers the database, the
// issue's key, the set's id and the spec as its primary document stores it.
func issueWithLongSpec(t *testing.T, title string) (*store.Store, string, int64, string) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	next := registerVectorSet(t, database, itemblocks.TextTwo, 1024)
	issue := createInteractionIssue(t, handler, "IVEC", title, longSpec())
	var stored *string
	if err := database.Pool.QueryRow(context.Background(), `select issue_embedding_spec($1)`, issue.Key).Scan(&stored); err != nil {
		t.Fatalf("read the spec of %s: %v", issue.Key, err)
	}
	if stored == nil || utf8.RuneCountInString(*stored) < longSpecRunes {
		t.Fatalf("the spec of %s is stored as %d characters, want the %d written", issue.Key, utf8.RuneCountInString(deref(stored)), longSpecRunes)
	}
	return database, issue.Key, next, *stored
}

// The issue's text the next set queues, at text version 2, holds the issue's key and title and
// exactly the first L characters of a spec of 40,000 (embedding_issue_spec_runes): "<key>:
// <title>", a blank line, and that start of the spec, no more (RC2 of dispatch://INFRA-5538, the
// check cc-issue-vector). The embeddings store's row of the same issue keeps main's text, the title
// and the whole spec.
//
// The control is the issue text of main queued for the next set too: it holds no key and the whole
// spec, and both comparisons fail.
func TestTheNextSetsIssueTextHoldsKeyTitleAndTheSpecsStart(t *testing.T) {
	t.Parallel()
	const title = "Hold the key, the title and the start of the spec"
	database, key, next, spec := issueWithLongSpec(t, title)
	ctx := context.Background()
	var length int
	if err := database.Pool.QueryRow(ctx, `select embedding_issue_spec_runes()`).Scan(&length); err != nil {
		t.Fatal(err)
	}
	if length <= 0 || length >= utf8.RuneCountInString(spec) {
		t.Fatalf("L is %d, want a start of the %d-character spec shorter than all of it", length, utf8.RuneCountInString(spec))
	}
	var queued string
	if err := database.Pool.QueryRow(ctx,
		`select text_snapshot from embedding_set_rows where set_id = $1 and kind = 'issue' and id = $2`, next, key).Scan(&queued); err != nil {
		t.Fatalf("read the issue's text the next set queued: %v", err)
	}
	if want := key + ": " + title + "\n\n" + string([]rune(spec)[:length]); queued != want {
		t.Errorf("the next set queued %d characters for the issue, starting %q and ending %q; want %d, the key, the title and the first %d characters of the spec",
			utf8.RuneCountInString(queued), text.HeadRunes(queued, 80), tailRunes(queued, 80), utf8.RuneCountInString(want), length)
	}
	var main string
	if err := database.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind = 'issue' and id = $1`, key).Scan(&main); err != nil {
		t.Fatalf("read the issue's text the embeddings store queued: %v", err)
	}
	if want := title + "\n\n" + spec; main != want {
		t.Errorf("the embeddings store queued %d characters for the issue, want main's text, the title and the whole spec, %d", utf8.RuneCountInString(main), utf8.RuneCountInString(want))
	}
}

// tailRunes is the last n characters of value, or all of it.
func tailRunes(value string, n int) string {
	runes := []rune(value)
	return string(runes[max(0, len(runes)-n):])
}

// The answerer is still shown the whole spec: the text it is given for an issue hit
// (goingItemText) is issue_embedding_text, the title and the whole spec, while the set at text
// version 2 embeds only its start (RC2 and its Design's "The issue's vector").
//
// The control is the answerer's issue arm reading embedding_issue_text at text version 2: it is
// shown the first L characters of the spec, and the end of the spec is missing below.
func TestTheAnswerersIssueTextStillHoldsTheWholeSpec(t *testing.T) {
	t.Parallel()
	const title = "Show the answerer the whole spec"
	database, key, _, spec := issueWithLongSpec(t, title)
	texts, err := goingItemText(context.Background(), database.Pool, []going.Hit{{Kind: "issue", ID: key}}, 2*longSpecRunes)
	if err != nil {
		t.Fatalf("read the answerer's text of %s: %v", key, err)
	}
	shown := texts[going.Hit{Kind: "issue", ID: key}.Key()]
	if want := title + "\n\n" + spec; shown != want {
		t.Errorf("the answerer is shown %d characters for the issue, ending %q; want the title and the whole spec, %d characters, ending %q",
			utf8.RuneCountInString(shown), tailRunes(shown, 80), utf8.RuneCountInString(want), tailRunes(want, 80))
	}
}

// The issue's text at text version 2 fits the chosen model's input limit at its longest: the
// longest key (a project key of 10 characters, ProjectKeyPattern, a hyphen and an issue number of
// 10 digits), the longest title (contracts.IssueTitleMax UTF-16 units, so as many characters when
// each is one unit) and L characters of a longer spec, counted as the client counts what it sends.
// Until the harness chooses the model (task 11 of the plan), the chosen model is the current one,
// Cohere Embed v4, whose client cuts every text to embed.MaxInputRunes characters before it sends
// it (text.HeadRunes): the text must reach the model whole, with nothing cut from the spec's start.
//
// The control is an L of embed.MaxInputRunes: the text passes the limit by the key and the title.
func TestTheIssueTextAtLFitsTheChosenModelsLimit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const key = "ABCDEFGHIJ-2147483647"
	title := strings.Repeat("é", contracts.IssueTitleMax)
	spec := strings.Repeat("ü", 2*embed.MaxInputRunes)
	var issueText string
	if err := database.Pool.QueryRow(context.Background(),
		`select embedding_issue_text(2::smallint, $1, $2, $3)`, key, title, spec).Scan(&issueText); err != nil {
		t.Fatalf("read the issue's text at text version 2: %v", err)
	}
	if !strings.HasPrefix(issueText, key+": "+title+"\n\n") {
		t.Fatalf("the issue's text at text version 2 starts %q, want the key and the title first", text.HeadRunes(issueText, 40))
	}
	if runes := utf8.RuneCountInString(issueText); runes > embed.MaxInputRunes || text.HeadRunes(issueText, embed.MaxInputRunes) != issueText {
		t.Errorf("the longest issue text at text version 2 is %d characters, past the %d the Cohere Embed v4 client sends of one text", runes, embed.MaxInputRunes)
	}
}
