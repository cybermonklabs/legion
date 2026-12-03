package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The ask repeat check's recorded-decision tests (R1, R2 and R3 for `##` sections of an issue's
// `decisions.md`). Each case seeds stored versions of `decisions.md` the way the existing decision
// tests do and drives the ask routes as an agent session, reading the refusal bar from
// askRepeatRefuseScore and the uncut search-vector bound from decisionsUncutBytes.

func decisionVersionRef(issueKey, slug string, version int) string {
	return fmt.Sprintf("dispatch://%s/artifact/%s@v%d", issueKey, slug, version)
}

// readDecisionVersionRef parses dispatch://<KEY>/artifact/<slug>@v<n> and reads that version back
// through GET /api/v1/issues/{key}/artifacts/{slug}/versions/{n}, returning its stored markdown.
func readDecisionVersionRef(t *testing.T, handler http.Handler, ref string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(ref, "dispatch://")
	if !ok {
		t.Fatalf("decision ref %q does not start with dispatch://", ref)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[1] != "artifact" {
		t.Fatalf("decision ref %q has unexpected shape, want dispatch://<KEY>/artifact/<slug>@v<n>", ref)
	}
	issueKey := parts[0]
	slug, verStr, hasVer := strings.Cut(parts[2], "@v")
	if !hasVer || slug == "" || verStr == "" {
		t.Fatalf("decision ref %q omits @v<n>", ref)
	}
	if _, err := strconv.Atoi(verStr); err != nil {
		t.Fatalf("decision ref %q has non-integer version %q: %v", ref, verStr, err)
	}
	resp := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues/"+issueKey+"/artifacts/"+slug+"/versions/"+verStr, nil, "alice")
	if resp.Code != http.StatusOK {
		t.Fatalf("read decision ref %s: status=%d body=%s", ref, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, resp).Markdown
}

// reserveBlockForItsAuthor moves the store's node of blockID in artifactRefKey to visibility
// author for author, through the store's own writer, as reserveAskForItsAuthor reserves an ask.
func reserveBlockForItsAuthor(t *testing.T, database *store.Store, artifactRefKey, blockID string, author model.Actor) {
	t.Helper()
	ctx := context.Background()
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(author))
	if err != nil {
		t.Fatalf("visibility for author %+v: %v", author, err)
	}
	nodeID := artifactRefKey + "#" + blockID
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, "block", nodeID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no block node %s", nodeID)
		}
		if node.MadeBy.Kind != author.Kind || node.MadeBy.ID != author.ID {
			return fmt.Errorf("block node %s was made by %+v, not %+v", nodeID, node.MadeBy, author)
		}
		node.Visibility = visibility
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("reserve block %s for its author: %v", nodeID, err)
	}
}

// findBlockIDByText returns the unique block id recorded at version of artifactID whose text
// contains wantSubstring.
func findBlockIDByText(t *testing.T, database *store.Store, artifactID string, version int, wantSubstring string) string {
	t.Helper()
	requireIndexedAt(t, database, artifactID, version)
	texts := readBlockTexts(t, database, artifactID, version)
	var matches []string
	for id, body := range texts {
		if body != nil && strings.Contains(*body, wantSubstring) {
			matches = append(matches, id)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("blocks of %s@v%d matching %q = %v, want exactly one", artifactID, version, wantSubstring, matches)
	}
	return matches[0]
}

// requireDecisionCandidate checks the wire fields of a model.AskRepeatCandidate of kind decision.
func requireDecisionCandidate(t *testing.T, c askRepeatCandidateWire, wantRef, wantHeading string, wantOccurrence int, wantAt time.Time) {
	t.Helper()
	if c.Kind != "decision" {
		t.Errorf("candidate %s kind = %q, want decision", c.Ref, c.Kind)
	}
	if c.Ref != wantRef {
		t.Errorf("candidate ref = %q, want %q", c.Ref, wantRef)
	}
	if c.Heading != wantHeading {
		t.Errorf("candidate %s heading = %q, want %q", c.Ref, c.Heading, wantHeading)
	}
	if c.Occurrence != wantOccurrence {
		t.Errorf("candidate %s occurrence = %d, want %d", c.Ref, c.Occurrence, wantOccurrence)
	}
	if c.Answer != wantHeading {
		t.Errorf("candidate %s answer = %q, want heading %q", c.Ref, c.Answer, wantHeading)
	}
	if c.Question != "" {
		t.Errorf("candidate %s question = %q, want empty for decision", c.Ref, c.Question)
	}
	if c.AnsweredBy != "" {
		t.Errorf("candidate %s answered_by = %q, want empty for decision", c.Ref, c.AnsweredBy)
	}
	if !strings.HasPrefix(c.Href, "/") {
		t.Errorf("candidate %s href = %q, want a web path", c.Ref, c.Href)
	}
	parsedAt, err := time.Parse(time.RFC3339Nano, c.AnsweredAt)
	if err != nil {
		t.Errorf("candidate %s answered_at = %q: %v", c.Ref, c.AnsweredAt, err)
	} else if !wantAt.IsZero() && !parsedAt.UTC().Truncate(time.Second).Equal(wantAt.UTC().Truncate(time.Second)) {
		t.Errorf("candidate %s answered_at = %s, want %s", c.Ref, parsedAt.UTC(), wantAt.UTC())
	}
}

// decisionWorstCaseText builds markdown of exactly byteLen bytes whose words maximize Postgres's
// tsvector byte cost per input byte: 20-part hyphenated runs of distinct short alphanumeric tokens,
// which emit both the whole hyphenated lexeme and every part lexeme with positions.
func decisionWorstCaseText(byteLen int) string {
	var b strings.Builder
	b.Grow(byteLen)
	const alphabet = "bcdfghjkmnpqrstvwxyz0123456789"
	token := func(n int) string {
		// 3-char distinct non-stopword alphanumeric token (30^3 = 27,000), then 4-char if needed.
		const base = len(alphabet)
		if n < base*base*base {
			return string([]byte{
				alphabet[(n/(base*base))%base],
				alphabet[(n/base)%base],
				alphabet[n%base],
			})
		}
		n -= base * base * base
		return string([]byte{
			alphabet[(n/(base*base*base))%base],
			alphabet[(n/(base*base))%base],
			alphabet[(n/base)%base],
			alphabet[n%base],
		})
	}
	i := 0
	for b.Len() < byteLen-1 {
		part := token(i)
		sep := "-"
		if i > 0 && i%20 == 0 {
			sep = "\n\n"
		}
		if i == 0 {
			sep = ""
		}
		if b.Len()+len(sep)+len(part) > byteLen-1 {
			break
		}
		b.WriteString(sep)
		b.WriteString(part)
		i++
	}
	for b.Len() < byteLen-1 {
		b.WriteByte(' ')
	}
	if byteLen > 0 {
		b.WriteByte('\n')
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// R1: the project's recorded decisions, outside ## Replaced
// ---------------------------------------------------------------------------

// A recorded decision in an issue's decisions.md refuses a matching question on another issue of
// the project, naming the scored version's reference, the section's heading, and the time of the
// earliest stored version from which the section's text is unchanged (ChangedAt) as answered_at.
func TestCreateAskRepeatRefusesARecordedDecision(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "DECR", "Decisions owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "DECR", "Asker issue", "")

	const heading = "Persist astrolabe calibration offset across gnomon reseats"
	const body = "Keep the astrolabe calibration offset persisted across every gnomon reseat during observatory runs."
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md",
		fmt.Sprintf("## %s\n\n%s\n\n## Unrelated choice\n\nKeep the boiler pressure steady.\n", heading, body))
	v1At := versionOf(t, database, doc.ID, 1).CreatedAt

	// A second version edits only the unrelated section, so the matching section is unchanged from
	// version 1: the scored version is v2, while answered_at is v1's time (ChangedAt).
	// Move v1's created_at back so v1 and v2 have distinct timestamps even under a held clock.
	earlier := v1At.Add(-2 * time.Hour)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set created_at = $2 where artifact_id = $1 and number = 1`, doc.ID, earlier); err != nil {
		t.Fatalf("backdate version 1: %v", err)
	}
	editIssueDocument(t, handler, owner.Key, doc.Slug, []map[string]any{
		{"op": "replace", "find": "Keep the boiler pressure steady.", "with": "Keep the boiler pressure steady at noon."},
	})

	wantRef := decisionVersionRef(owner.Key, doc.Slug, 2)
	before := snapshotIssueAskOwner(t, handler, database, asker.Key, "", askRepeatSession, "alice")

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	if len(refusal.Candidates) != 1 {
		t.Fatalf("candidates = %+v, want one decision match", refusal.Candidates)
	}
	requireDecisionCandidate(t, refusal.Candidates[0], wantRef, heading, 0, earlier)
	assertAskOwnerUnchanged(t, "decision refusal", before, snapshotIssueAskOwner(t, handler, database, asker.Key, "", askRepeatSession, "alice"))

	// Negative control: an unrelated question on the same issue is created.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ2, nil), "agent-token", ""))
}

// A decisions.md whose slug is not decisions-md, found by its filename as the Decisions view finds
// it: both the refusal's and the forced ask's reference name that document's own slug and version,
// and a read of that reference answers the scored version.
func TestCreateAskRepeatLinksADecisionsDocumentFoundByItsFilename(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "FNAM", "Filename decisions owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "FNAM", "Asker issue", "")

	const heading = "Persist astrolabe calibration offset across gnomon reseats"
	const markdown = "## " + heading + "\n\nKeep the astrolabe calibration offset across every gnomon reseat during observatory runs.\n"
	// Upload under another name so the minted slug (and graph node) is not decisions-md, then set
	// its filename to decisions.md so the Decisions view finds it by filename.
	doc := uploadIssueDocument(t, handler, owner.Key, "arch-notes.md", markdown)
	if doc.Slug == "decisions-md" {
		t.Fatalf("fixture slug = %q, want a slug other than decisions-md", doc.Slug)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update artifacts set name = 'decisions.md' where id = $1`, doc.ID); err != nil {
		t.Fatalf("rename artifact row to decisions.md: %v", err)
	}

	// Premise: the Decisions view finds this document by filename under its own slug.
	view := readIssueDecisions(t, handler, owner.Key)
	wantDocRef := "dispatch://" + owner.Key + "/artifact/" + doc.Slug
	if view.Document == nil || *view.Document != wantDocRef {
		t.Fatalf("Decisions view document = %v, want %q", view.Document, wantDocRef)
	}
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	if len(refusal.Candidates) != 1 {
		t.Fatalf("candidates = %+v, want one decision match", refusal.Candidates)
	}
	requireDecisionCandidate(t, refusal.Candidates[0], wantRef, heading, 0, versionOf(t, database, doc.ID, 1).CreatedAt)
	if got := readDecisionVersionRef(t, handler, refusal.Candidates[0].Ref); !strings.Contains(got, heading) {
		t.Fatalf("read of %s answered %q, want stored version holding %q", refusal.Candidates[0].Ref, got, heading)
	}

	// Forced ask records the same slug-and-version reference in advice, event and ask reads.
	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, forcedResp)
	if created.Advice == nil || created.Advice.Suggestions == nil || len(created.Advice.Suggestions.AskedPast) != 1 ||
		created.Advice.Suggestions.AskedPast[0].Ref != wantRef {
		t.Fatalf("forced asked_past = %+v, want [%s]", created.Advice, wantRef)
	}
	_, evForced := askOpenedPayloadFor(t, handler, asker.Key, created.ID)
	if evForced == nil || len(evForced.Past) != 1 || evForced.Past[0].Ref != wantRef || evForced.Past[0].Heading != heading {
		t.Fatalf("ask.opened forced = %+v, want decision ref %s heading %q", evForced, wantRef, heading)
	}
}

// Each ## section of decisions.md is scored on its own words: words split across two sections do
// not combine to refuse a question, while a question matching one section names that section alone.
func TestCreateAskRepeatScoresEachDecisionSectionAlone(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "SECT", "Section scoring", "Spec.\n")
	asker := seedAskIssue(t, handler, "SECT", "Asker issue", "")

	// Split n distinct words across sections so every section holds at most below of the n words
	// (strictly under askRepeatRefuseScore), while the whole document holds all n words.
	n, below, atOrAbove := barBracket(t)
	if below < 1 || atOrAbove > n {
		t.Fatalf("bracket (%d, %d, %d) left no room to split words across sections", n, below, atOrAbove)
	}
	var splitDoc strings.Builder
	sectionNum := 0
	for start := 0; start < n; start += below {
		end := min(start+below, n)
		sectionNum++
		fmt.Fprintf(&splitDoc, "## Split section %d\n\n%s.\n\n", sectionNum, strings.Join(askRepeatWords[start:end], " "))
	}
	const headingWhole = "Whole matching decision"
	fmt.Fprintf(&splitDoc, "## %s\n\nBeekeeper registry stores the swarm permits for the apiary season.\n", headingWhole)

	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", splitDoc.String())

	// Split question: its words are all in the document, but split across sections so none reaches the bar.
	splitQuestion := strings.Join(askRepeatWords[:n], " ") + "?"
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(splitQuestion, nil), "agent-token", ""))

	// Positive control: a question matching one section alone refuses and names only that section.
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ3, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != headingWhole || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("candidates = %+v, want [%s %q] alone", refusal.Candidates, wantRef, headingWhole)
	}
}

// Decisions under ## Replaced are not items and never refuse an ask; a live section in the same
// document still refuses its repeat.
func TestCreateAskRepeatSkipsAReplacedDecision(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "REPL", "Replaced decisions", "Spec.\n")
	asker := seedAskIssue(t, handler, "REPL", "Asker issue", "")

	const liveHeading = "Buffer orchard weighbridge crates offline"
	const replacedHeading = "Persist astrolabe calibration offset across gnomon reseats"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(`## %s

Orchard weighbridge crates are buffered offline whenever the loading dock loses power.

## Replaced

### %s

Keep the astrolabe calibration offset persisted across gnomon reseats during observatory runs.
`, liveHeading, replacedHeading))

	// Asking the replaced decision's question is created (not refused).
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", ""))

	// Negative control: asking the live decision's question is refused naming it.
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ2, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != liveHeading || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("live decision refusal = %+v, want [%s %q]", refusal.Candidates, wantRef, liveHeading)
	}
}

// A decisions.md whose latest stored version this build's parser refuses (stored as
// TestALinkWhoseVersionTheParserRefusesStaysAsItIs stores one) gives no item: neither the whole
// version nor the live tree stands in for its sections. Every question that hits only that
// document goes in unchecked (row not_made with reason failed, not-made note), while a match on
// an answered ask of the project still refuses the ask naming that ask alone.
func TestCreateAskRepeatGoesInUncheckedOnADecisionVersionTheParserRefuses(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	owner := seedAskProjectAndIssue(t, handler, "UNPR", "Unparseable decisions", "Spec.\n")
	asker := seedAskIssue(t, handler, "UNPR", "Asker issue", "")

	// Seed decisions.md with several sections and a ## Replaced section, as api/decisions_test.go does.
	storedBody := fmt.Sprintf(`## %s

%s

## %s

Decided for the second section alone with zymurgy quorvex tanbrim velduct.

## %s

Unsure: a measurement of the hit rate would change this with pelmaris corvanth dulrique.

## Replaced

### %s

Replaced by the table above with mirabant sellowy framtoss glovence.
`, tableDecision, tableParagraph, nameDecision, cacheDecision, fileDecision)
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", storedBody)

	// Make the latest stored version unparseable by pmdoc.ParseRendering, exactly as
	// TestALinkWhoseVersionTheParserRefusesStaysAsItIs stores one: a link reference definition
	// ahead of the stored markdown under an earlier renderer stamp.
	stored := versionText(t, database, doc.ID, 1)
	refused := "[spec]: https://example.com/spec\n\n" + stored
	if _, err := pmdoc.ParseRendering(refused); err == nil {
		t.Fatalf("pmdoc reads %q; the test needs markdown it refuses", refused)
	}
	another := pmdoc.RendererVersion - 1
	storeVersionAs(t, database, doc.ID, 1, refused, &another)

	// Put an unsettled edit on the live tree that replaces one of the headings with distinct words.
	const liveOnlyHeading = "Live unsettled heading brantwick clovermast driftkell marneth"
	liveText := strings.Replace(storedBody, "## "+tableDecision, "## "+liveOnlyHeading, 1)
	if _, err := replaceDocumentText(database, deps.Docs, doc.ID, liveText, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write unsettled live edit: %v", err)
	}
	if got := len(documentVersions(t, handler, doc.ID)); got != 1 {
		t.Fatalf("live edit wrote a version (%d versions), want 1 stored version", got)
	}

	// The three questions whose words hit the stored version's vector keep the unparseable document
	// in the decisions arm's filter and so go in unchecked: not_made (reason failed) and failed note.
	for _, tc := range []struct {
		name     string
		question string
	}{
		{"repeat of a stored heading", "Should we " + tableDecision + "? " + tableParagraph},
		{"matched only across two stored sections", "Should zymurgy quorvex pelmaris corvanth dulrique tanbrim be used?"},
		{"matched only under Replaced", "Should we " + fileDecision + " with mirabant sellowy framtoss glovence?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
				askBody(tc.question, nil), "agent-token", "")
			created := requireCreatedAsk(t, resp)
			requireNoteOf(t, created, askRepeatNoteFailed)
			row := askNearCopyRowFor(t, handler, "UNPR", "alice", created.ID)
			if row.Outcome != "not_made" || deref(row.Reason) != "failed" {
				t.Errorf("%s: row outcome=%q reason=%q, want not_made / failed", tc.name, row.Outcome, deref(row.Reason))
			}
			if len(row.Candidates) != 0 {
				t.Errorf("%s: row candidates = %+v, want none", tc.name, row.Candidates)
			}
		})
	}

	// The live-only unsettled heading never stands in for the unparseable stored version: its
	// words are in no stored vector, so the decisions arm's filter does not keep the document (it
	// is short and holds no `:::ask{`), no section is read, and the check passes: created, never
	// refused, with no note and no candidates.
	t.Run("live-only unsettled heading", func(t *testing.T) {
		resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
			askBody("Should we use "+liveOnlyHeading+"?", nil), "agent-token", "")
		created := requireAnsweredAskCreate(t, resp)
		row := askNearCopyRowFor(t, handler, "UNPR", "alice", created.ID)
		if row.Outcome != "passed" || len(row.Candidates) != 0 {
			t.Errorf("live-only heading row outcome=%q candidates=%+v, want passed with none", row.Outcome, row.Candidates)
		}
	})

	// Where an answered ask of the project also matches, the ask is refused naming that ask alone.
	_, askRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+owner.Key+"/asks",
		askRepeatQ1, "Persist it after every reseat.", nil)
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); !slices.Equal(refs, []string{askRef}) {
		t.Fatalf("refusal with answered ask beside unparseable decisions.md = %v, want [%s] alone", refs, askRef)
	}
}

// A closing heading inside a quote or a callout ends the open decision at that heading's line:
// no word past that closing heading (such as an old answer under ## Replaced) is scored for the
// decision above it, while words before the closing heading still match that decision.
func TestCreateAskRepeatScoresNoWordPastTheHeadingThatClosesADecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		project  string
		markdown string
	}{
		{
			name:    "Replaced inside a quote",
			project: "CLSQ",
			markdown: "## Current\n\n" +
				"> Keep the astrolabe calibration offset persisted across gnomon reseats during observatory runs.\n>\n" +
				"> ## Replaced\n>\n" +
				"> ### Old choice\n>\n" +
				"> Buffer orchard weighbridge crates offline when the loading dock loses power.\n",
		},
		{
			name:    "Replaced inside a callout",
			project: "CLSC",
			markdown: "## Current\n\n" +
				":::callout{#c1 kind=\"note\" title=\"\"}\n" +
				"Keep the astrolabe calibration offset persisted across gnomon reseats during observatory runs.\n\n" +
				"## Replaced\n\n" +
				"### Old choice\n\n" +
				"Buffer orchard weighbridge crates offline when the loading dock loses power.\n" +
				":::\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, _ := newDuplicateTestHandler(t)
			owner := seedAskProjectAndIssue(t, handler, tc.project, "Closing heading owner", "Spec.\n")
			asker := seedAskIssue(t, handler, tc.project, "Asker issue", "")
			doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", tc.markdown)

			// Question built only from words below ## Replaced: must NOT be refused.
			requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
				askBody(askRepeatQ2, nil), "agent-token", ""))

			// Positive control: question matching the words above ## Replaced refuses citing Current.
			resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
				askBody(askRepeatQ1, nil), "agent-token", "")
			refusal := requireAskRepeatRefusal(t, resp)
			wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
			if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != "Current" || refusal.Candidates[0].Ref != wantRef {
				t.Fatalf("%s: refusal candidates = %+v, want [%s \"Current\"]", tc.name, refusal.Candidates, wantRef)
			}
		})
	}
}

// In one visible decisions.md, public heading A is followed by heading B reserved to its author
// with a paragraph under B: another session's question built from that paragraph's words is not
// refused and A is never cited; the author's same question is refused citing B, and, forced,
// records B in restricted_candidates alone.
func TestCreateAskRepeatScoresNoWordOfAReservedSectionUnderAVisibleOne(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "RSEC", "Reserved section owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "RSEC", "Asker issue", "")

	const headingA = "Public heading alpha"
	const headingB = "Author reserved heading beta"
	const secretPara = "Persist the astrolabe calibration offset across gnomon reseats during observatory runs."
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(
		"## %s\n\nOrchard weighbridge crates stay on the loading dock.\n\n## %s\n\n%s\n",
		headingA, headingB, secretPara))

	headingBBlock := findBlockIDByText(t, database, doc.ID, 1, headingB)
	reserveBlockForItsAuthor(t, database, doc.RefKey, headingBBlock, model.Actor{Kind: "user", ID: "alice"})

	aliceToken := mintPersonalToken(t, handler, "alice", "alice-agent", nil)
	bobToken := mintPersonalToken(t, handler, "bob", "bob-agent", nil)

	// Another session asks using only the paragraph under reserved heading B: created, A never cited.
	bobResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), bobToken.Token, "")
	bobCreated := requireAnsweredAskCreate(t, bobResp)
	if bobCreated.Advice != nil && bobCreated.Advice.Suggestions != nil && len(bobCreated.Advice.Suggestions.AskedPast) != 0 {
		t.Errorf("bob's create carried asked_past = %+v, want none", bobCreated.Advice.Suggestions.AskedPast)
	}
	bobCheck := askNearCopyRowFor(t, handler, "RSEC", "alice", bobCreated.ID)
	if bobCheck.Outcome != "passed" || len(bobCheck.Candidates) != 0 || len(bobCheck.RestrictedCandidates) != 0 {
		t.Errorf("bob's check row = outcome %q candidates %+v restricted %+v, want passed with no candidates",
			bobCheck.Outcome, bobCheck.Candidates, bobCheck.RestrictedCandidates)
	}

	// Author asks the same question: refused citing B.
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	aliceRefusalResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), aliceToken.Token, "")
	refusal := requireAskRepeatRefusal(t, aliceRefusalResp)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != headingB || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("author refusal = %+v, want [%s %q]", refusal.Candidates, wantRef, headingB)
	}

	// Author forces past B: B is recorded in restricted_candidates alone, absent from event/candidates.
	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), aliceToken.Token, "")
	created := requireAnsweredAskCreate(t, forcedResp)
	if created.Advice != nil && created.Advice.Suggestions != nil && len(created.Advice.Suggestions.AskedPast) != 0 {
		t.Errorf("forced create carried restricted match in asked_past = %+v, want none", created.Advice.Suggestions.AskedPast)
	}
	_, evForced := askOpenedPayloadFor(t, handler, asker.Key, created.ID)
	if evForced == nil || evForced.NotMade || len(evForced.Past) != 0 {
		t.Fatalf("ask.opened forced = %+v, want {past: []} without reserved heading B", evForced)
	}
	row := askNearCopyRowFor(t, handler, "RSEC", "alice", created.ID)
	if len(row.Candidates) != 0 {
		t.Errorf("row candidates = %+v, want none (reserved match belongs in restricted_candidates)", row.Candidates)
	}
	if len(row.RestrictedCandidates) != 1 || row.RestrictedCandidates[0].Key != wantRef || row.RestrictedCandidates[0].Title != headingB {
		t.Errorf("row restricted_candidates = %+v, want [%s %q]", row.RestrictedCandidates, wantRef, headingB)
	}
	// Bob's read of the row sees nothing of B.
	bobRow := askNearCopyRowFor(t, handler, "RSEC", "bob", created.ID)
	if len(bobRow.RestrictedCandidates) != 0 {
		t.Errorf("bob's read of row restricted_candidates = %+v, want empty", bobRow.RestrictedCandidates)
	}
}

// One visible decisions.md holds a heading reserved to its author and a visible heading: the
// author's repeat of the reserved heading is refused and, forced, records the match in
// restricted_candidates alone (absent from the event); another session's same question matches
// nothing there; both match the visible heading.
func TestCreateAskRepeatMatchesAReservedDecisionHeadingForItsAuthorAlone(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "RHDG", "Reserved heading owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "RHDG", "Asker issue", "")

	const reservedHeading = "Persist astrolabe calibration offset across gnomon reseats"
	const visibleHeading = "Buffer orchard weighbridge crates offline when dock loses power"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(
		"## %s\n\nObservatory runs keep the offset.\n\n## %s\n\nLoading dock buffers every crate.\n",
		reservedHeading, visibleHeading))

	reservedBlock := findBlockIDByText(t, database, doc.ID, 1, reservedHeading)
	reserveBlockForItsAuthor(t, database, doc.RefKey, reservedBlock, model.Actor{Kind: "user", ID: "alice"})

	aliceToken := mintPersonalToken(t, handler, "alice", "alice-agent", nil)
	bobToken := mintPersonalToken(t, handler, "bob", "bob-agent", nil)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)

	// Author's repeat of the reserved heading is refused.
	aliceRefused := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), aliceToken.Token, "")
	refusal := requireAskRepeatRefusal(t, aliceRefused)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != reservedHeading || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("author refusal = %+v, want [%s %q]", refusal.Candidates, wantRef, reservedHeading)
	}

	// Author forces past the reserved heading: restricted_candidates alone, absent from the event.
	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), aliceToken.Token, "")
	created := requireAnsweredAskCreate(t, forcedResp)
	_, evForced := askOpenedPayloadFor(t, handler, asker.Key, created.ID)
	if evForced == nil || evForced.NotMade || len(evForced.Past) != 0 {
		t.Fatalf("ask.opened forced = %+v, want {past: []} without reserved heading", evForced)
	}
	row := askNearCopyRowFor(t, handler, "RHDG", "alice", created.ID)
	if len(row.Candidates) != 0 {
		t.Errorf("row candidates = %+v, want none", row.Candidates)
	}
	if len(row.RestrictedCandidates) != 1 || row.RestrictedCandidates[0].Key != wantRef || row.RestrictedCandidates[0].Title != reservedHeading {
		t.Errorf("row restricted_candidates = %+v, want [%s %q]", row.RestrictedCandidates, wantRef, reservedHeading)
	}

	// Another session asking the reserved heading matches nothing there.
	bobResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), bobToken.Token, "")
	bobCreated := requireAnsweredAskCreate(t, bobResp)
	if bobCreated.Advice != nil && bobCreated.Advice.Suggestions != nil && len(bobCreated.Advice.Suggestions.AskedPast) != 0 {
		t.Errorf("bob's create carried asked_past = %+v, want none", bobCreated.Advice.Suggestions.AskedPast)
	}
	bobCheck := askNearCopyRowFor(t, handler, "RHDG", "alice", bobCreated.ID)
	if bobCheck.Outcome != "passed" || len(bobCheck.Candidates) != 0 || len(bobCheck.RestrictedCandidates) != 0 {
		t.Errorf("bob's check row = outcome %q candidates %+v restricted %+v, want passed with no candidates",
			bobCheck.Outcome, bobCheck.Candidates, bobCheck.RestrictedCandidates)
	}
	// Both author and another session match the visible heading.
	for name, tok := range map[string]string{"author": aliceToken.Token, "other session": bobToken.Token} {
		resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
			askBody(askRepeatQ2, nil), tok, "")
		got := requireAskRepeatRefusal(t, resp)
		if len(got.Candidates) != 1 || got.Candidates[0].Heading != visibleHeading || got.Candidates[0].Ref != wantRef {
			t.Errorf("%s repeat of visible heading = %+v, want [%s %q]", name, got.Candidates, wantRef, visibleHeading)
		}
	}
}

// Over the stored-version fixtures of decisions_test.go's cases "a heading in a quote with more of
// the quote after it" and "a heading in a footnote definition with more of the definition after
// it", a question repeating Quoted heading or Defined is refused, naming that section by heading
// and occurrence.
func TestCreateAskRepeatRefusesADecisionWhoseHeadingTheViewListsInsideAContainer(t *testing.T) {
	t.Parallel()
	shapeMarkdown := func(t *testing.T, name string) string {
		t.Helper()
		for _, shape := range decisionCutShapes {
			if shape.name == name {
				return shape.markdown
			}
		}
		t.Fatalf("decisionCutShapes has no shape named %q", name)
		return ""
	}
	for _, tc := range []struct {
		shapeName string
		project   string
		heading   string
		question  string
	}{
		{
			shapeName: "a heading in a quote with more of the quote after it",
			project:   "CTNQ",
			heading:   "Quoted heading",
			question:  "Quoted heading?",
		},
		{
			shapeName: "a heading in a footnote definition with more of the definition after it",
			project:   "CTNF",
			heading:   "Defined",
			question:  "Defined?",
		},
	} {
		t.Run(tc.shapeName, func(t *testing.T) {
			t.Parallel()
			handler, _ := newDuplicateTestHandler(t)
			owner := seedAskProjectAndIssue(t, handler, tc.project, "Container heading owner", "Spec.\n")
			asker := seedAskIssue(t, handler, tc.project, "Asker issue", "")
			doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", shapeMarkdown(t, tc.shapeName))

			// Premise: the Decisions view lists tc.heading in this fixture.
			decisionNamed(t, readIssueDecisions(t, handler, owner.Key), tc.heading)

			resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
				askBody(tc.question, nil), "agent-token", "")
			refusal := requireAskRepeatRefusal(t, resp)
			wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
			if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != tc.heading ||
				refusal.Candidates[0].Occurrence != 0 || refusal.Candidates[0].Ref != wantRef {
				t.Fatalf("%s: refusal = %+v, want [%s %q occurrence 0]", tc.shapeName, refusal.Candidates, wantRef, tc.heading)
			}
		})
	}
}

// A decisions.md longer than decisionsUncutBytes whose matching section lies past the prefix its
// stored search vector holds refuses both a long question and a short question, naming that section.
func TestCreateAskRepeatFindsADecisionPastTheStoredVectorsCut(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "PAST", "Long decisions owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "PAST", "Asker issue", "")

	const tailHeading = "Zymurgy gnomon"
	const tailBody = "Persist the astrolabe calibration offset across gnomon reseats during observatory runs."
	filler := searchtest.DistinctWords(100_000, "\n\n")
	markdown := "## Opening filler\n\n" + filler + "\n\n## " + tailHeading + "\n\n" + tailBody + "\n"
	if len(markdown) <= decisionsUncutBytes {
		t.Fatalf("fixture markdown is %d bytes, want > decisionsUncutBytes (%d)", len(markdown), decisionsUncutBytes)
	}
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", markdown)

	// Fixture premise: Postgres's search_vector cut the stored vector before the tail section.
	var storedHoldsTail bool
	if err := database.Pool.QueryRow(context.Background(),
		`select search @@ plainto_tsquery('english', $2) from document_search where artifact_id = $1`,
		doc.ID, "zymurgy astrolabe").Scan(&storedHoldsTail); err != nil {
		t.Fatalf("check document_search for tail words: %v", err)
	}
	if storedHoldsTail {
		t.Fatalf("fixture premise failed: stored document_search vector already holds the tail section words")
	}

	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)

	// Long question matching the tail section.
	longResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	longRefusal := requireAskRepeatRefusal(t, longResp)
	if len(longRefusal.Candidates) != 1 || longRefusal.Candidates[0].Heading != tailHeading || longRefusal.Candidates[0].Ref != wantRef {
		t.Fatalf("long question refusal = %+v, want [%s %q]", longRefusal.Candidates, wantRef, tailHeading)
	}

	// Short question (< 3 picked words) equal to the tail section's heading.
	shortResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody("Zymurgy gnomon?", nil), "agent-token", "")
	shortRefusal := requireAskRepeatRefusal(t, shortResp)
	if len(shortRefusal.Candidates) != 1 || shortRefusal.Candidates[0].Heading != tailHeading || shortRefusal.Candidates[0].Ref != wantRef {
		t.Fatalf("short question refusal = %+v, want [%s %q]", shortRefusal.Candidates, wantRef, tailHeading)
	}
}

// A stored decisions.md whose markdown the write parser (pmdoc.ParseForWrite) refuses — a decision
// block holding a paragraph after its reading block, as in pmdoc/decision_reading_test.go
// TestALiveDecisionKeepsItsReadingWhateverOrderItsBlocksStandIn — is still read by
// pmdoc.ParseRendering, and its matching ## section refuses a repeat.
func TestCreateAskRepeatFindsASectionInADocumentTheWriteParserRefuses(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "WPAR", "Write-refused decisions owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "WPAR", "Asker issue", "")

	// Build the exact decision block with a paragraph after its reading block that
	// TestALiveDecisionKeepsItsReadingWhateverOrderItsBlocksStandIn renders, beside a matching ## section.
	const matchingHeading = "Persist astrolabe calibration offset across gnomon reseats"
	paragraph := func(id, text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{pmdoc.BlockIDAttr: id}, Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	reading := &pmdoc.Node{
		Type:     "reading",
		Attrs:    pmdoc.Attrs{pmdoc.BlockIDAttr: "r1"},
		Children: []*pmdoc.Node{paragraph("rp", "The agent reads it as Friday.")},
	}
	decisionBlock := &pmdoc.Node{
		Type:     "decision",
		Attrs:    pmdoc.Attrs{pmdoc.BlockIDAttr: "d1", "replaced": false},
		Children: []*pmdoc.Node{paragraph("p1", "We ship on Friday."), reading, paragraph("p2", "And we say so.")},
	}
	renderedBlock, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{decisionBlock}})
	if err != nil {
		t.Fatalf("render live decision block: %v", err)
	}
	storedMarkdown := renderedBlock + "\n## " + matchingHeading + "\n\n" +
		"Keep the astrolabe calibration offset persisted across gnomon reseats during observatory runs.\n"

	// Fixture premises: ParseRendering accepts storedMarkdown, while ParseForWrite refuses it.
	if _, err := pmdoc.ParseRendering(storedMarkdown); err != nil {
		t.Fatalf("pmdoc.ParseRendering refused fixture markdown: %v", err)
	}
	if _, err := pmdoc.ParseForWrite(storedMarkdown, nil); err == nil {
		t.Fatalf("pmdoc.ParseForWrite accepted fixture markdown; test requires markdown it refuses")
	}

	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", "## Placeholder\n\nInitial.\n")
	storeVersionAs(t, database, doc.ID, 1, storedMarkdown, nil)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != matchingHeading || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("refusal candidates = %+v, want [%s %q]", refusal.Candidates, wantRef, matchingHeading)
	}
}

// A short decisions.md whose two inline-code examples holding `:::ask{` and `:::` surround a
// `## Retain backups` section: search_document_text strips everything between those tokens from
// document_search, yet the decisions arm inspects any document containing `:::ask{` and refuses
// "Retain backups?" naming that section.
func TestCreateAskRepeatFindsAHeadingBetweenTwoInlineAskExamples(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "IASK", "Inline ask examples owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "IASK", "Asker issue", "")

	const markdown = "## Format notes\n\n" +
		"Start an inline example with `:::ask{` when documenting blocks.\n\n" +
		"## Retain backups\n\n" +
		"Keep nightly backups for thirty days.\n\n" +
		"## Closing notes\n\n" +
		"Finish an inline example with `:::` on its own.\n"
	if len(markdown) > decisionsUncutBytes {
		t.Fatalf("fixture markdown is %d bytes, want short (<= decisionsUncutBytes %d)", len(markdown), decisionsUncutBytes)
	}
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", markdown)

	// Fixture premise: search_document_text stripped the section between `:::ask{` and `:::` out
	// of document_search.search, so only the `:::ask{` exception finds it.
	var storedHoldsHeading bool
	if err := database.Pool.QueryRow(context.Background(),
		`select search @@ plainto_tsquery('english', 'retain backups') from document_search where artifact_id = $1`,
		doc.ID).Scan(&storedHoldsHeading); err != nil {
		t.Fatalf("check document_search for Retain backups: %v", err)
	}
	if storedHoldsHeading {
		t.Fatalf("fixture premise failed: document_search already holds Retain backups despite surrounding :::ask{ ... :::")
	}

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody("Retain backups?", nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != "Retain backups" || refusal.Candidates[0].Ref != wantRef {
		t.Fatalf("refusal candidates = %+v, want [%s \"Retain backups\"]", refusal.Candidates, wantRef)
	}

	// Negative control: an unrelated short question is created.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody("Discard logs?", nil), "agent-token", ""))
}

// The decisions arm scores only the latest stored version of decisions.md, never unsettled live
// edits: a heading added only to the live text matches nothing, while a heading of the latest
// stored version that the live text has since changed still matches, naming that version reference
// and the time of the earliest version from which that section is unchanged.
func TestCreateAskRepeatScoresTheStoredVersionOfADecision(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	owner := seedAskProjectAndIssue(t, handler, "STOR", "Stored version owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "STOR", "Asker issue", "")

	const storedHeading = "Persist astrolabe calibration offset across gnomon reseats"
	const v1Markdown = "## " + storedHeading + "\n\n" +
		"Keep the astrolabe calibration offset across gnomon reseats during observatory runs.\n\n" +
		"## Baseline note\n\nInitial baseline.\n"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", v1Markdown)
	v1At := versionOf(t, database, doc.ID, 1).CreatedAt.Add(-3 * time.Hour)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set created_at = $2 where artifact_id = $1 and number = 1`, doc.ID, v1At); err != nil {
		t.Fatalf("backdate version 1: %v", err)
	}
	// Version 2 edits only the second section, leaving storedHeading unchanged from version 1.
	editIssueDocument(t, handler, owner.Key, doc.Slug, []map[string]any{
		{"op": "replace", "find": "Initial baseline.", "with": "Updated baseline."},
	})

	// Unsettled live edit: replaces storedHeading and adds a brand-new live-only heading.
	const liveMarkdown = "## Rewritten live heading\n\n" +
		"Completely different live words that never settled.\n\n" +
		"## Buffer orchard weighbridge crates offline\n\n" +
		"Orchard weighbridge crates are buffered offline when the loading dock loses power.\n"
	if _, err := replaceDocumentText(database, deps.Docs, doc.ID, liveMarkdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write unsettled live edit: %v", err)
	}
	if got := len(documentVersions(t, handler, doc.ID)); got != 2 {
		t.Fatalf("live edit wrote a version (%d versions), want 2 stored versions", got)
	}

	// Heading added only in the live text matches nothing.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ2, nil), "agent-token", ""))

	// Heading from the latest stored version (v2), changed in the live text, still matches, with
	// ref @v2 and answered_at from v1 (where its section has been unchanged since).
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 2)
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	if len(refusal.Candidates) != 1 {
		t.Fatalf("refusal candidates = %+v, want one decision match", refusal.Candidates)
	}
	requireDecisionCandidate(t, refusal.Candidates[0], wantRef, storedHeading, 0, v1At)
}

// One ## section longer than decisionsUncutBytes, with the question's picked words only near its
// end — once in a block of their own and once at the end of a single block longer than
// decisionsUncutBytes — is scored whole: refused, naming that section, with the same score as a
// short section holding those same words in the same project.
func TestCreateAskRepeatScoresALongSectionWhole(t *testing.T) {
	t.Parallel()
	n, _, atOrAbove := barBracket(t)
	heldCount := atOrAbove
	if heldCount == n && n-1 >= atOrAbove {
		heldCount = n - 1
	}
	heldWords := strings.Join(askRepeatWords[:heldCount], " ")
	question := strings.Join(askRepeatWords[:n], " ") + "?"

	for _, tc := range []struct {
		name      string
		project   string
		separator string
		tailJoin  string
	}{
		{"tail in a block of its own", "LNGB", "\n\n", "\n\n"},
		{"tail at the end of one block longer than decisionsUncutBytes", "LNGO", " ", " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
			shortIssue := seedAskProjectAndIssue(t, handler, tc.project, "Short decision owner", "Spec.\n")
			longIssue := seedAskIssue(t, handler, tc.project, "Long decision owner", "")
			asker := seedAskIssue(t, handler, tc.project, "Asker issue", "")

			const shortHeading = "Short reference section"
			const longHeading = "Long section scored whole"
			shortDoc := uploadIssueDocument(t, handler, shortIssue.Key, "decisions.md",
				"## "+shortHeading+"\n\n"+heldWords+".\n")
			longMarkdown := "## " + longHeading + "\n\n" +
				searchtest.DistinctWords(100_000, tc.separator) + tc.tailJoin + heldWords + ".\n"
			if len(longMarkdown) <= decisionsUncutBytes {
				t.Fatalf("fixture long section is %d bytes, want > decisionsUncutBytes (%d)", len(longMarkdown), decisionsUncutBytes)
			}
			longDoc := uploadIssueDocument(t, handler, longIssue.Key, "decisions.md", longMarkdown)
			awaitBackgroundWrites(t, served)
			refreshTermStats(t, database, tc.project)

			// Fixture premise: the long document's stored vector cut before the tail words.
			var storedHoldsTail bool
			if err := database.Pool.QueryRow(context.Background(),
				`select search @@ plainto_tsquery('english', $2) from document_search where artifact_id = $1`,
				longDoc.ID, askRepeatWords[0]+" "+askRepeatWords[1]).Scan(&storedHoldsTail); err != nil {
				t.Fatalf("check document_search for tail words: %v", err)
			}
			if storedHoldsTail {
				t.Fatalf("fixture premise failed: stored document_search already holds tail words")
			}

			resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
				askBody(question, nil), "agent-token", "")
			refusal := requireAskRepeatRefusal(t, resp)

			shortRef := decisionVersionRef(shortIssue.Key, shortDoc.Slug, 1)
			longRef := decisionVersionRef(longIssue.Key, longDoc.Slug, 1)
			gotRefs := askCandidateRefs(refusal.Candidates)
			if !slices.Contains(gotRefs, longRef) || !slices.Contains(gotRefs, shortRef) {
				t.Fatalf("%s: refusal refs = %v, want both %s and %s", tc.name, gotRefs, longRef, shortRef)
			}

			// Compare recorded scores on the refused near_copy_checks row: equal to 1e-9.
			rows := askNearCopyRowsOfKind(askNearCopyChecksV1(t, handler, tc.project, "alice").Checks, "ask")
			if len(rows) == 0 {
				t.Fatalf("%s: no near_copy_checks ask row recorded for refusal", tc.name)
			}
			var shortScore, longScore *float64
			for _, c := range rows[0].Candidates {
				switch c.Key {
				case shortRef:
					s := c.Score
					shortScore = &s
				case longRef:
					s := c.Score
					longScore = &s
				}
			}
			if shortScore == nil || longScore == nil {
				t.Fatalf("%s: refused row candidates = %+v, want scores for both %s and %s",
					tc.name, rows[0].Candidates, shortRef, longRef)
			}
			if math.Abs(*shortScore-*longScore) > 1e-9 {
				t.Fatalf("%s: long section scored %v, short section scored %v; want equal scores",
					tc.name, *longScore, *shortScore)
			}
		})
	}
}

func TestAskRepeatScoresAPickedLexemeOnceAcrossDecisionParts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	read := nearCopyReadTx{Tx: tx, Terms: nearCopyPickedTerms{
		Lexemes: []string{"orchard"}, Weights: []float64{1},
	}}
	items := []askRepeatDecisionItem{
		{pieces: []string{"## First\n\norchard."}},
		{pieces: []string{"## Second\n\norchard " + strings.Repeat("the ", decisionsUncutBytes/4+1) + "orchard."}},
	}
	scores, err := scoreAskRepeatDecisionItems(ctx, read, "orchard", items, 0)
	if err != nil {
		t.Fatal(err)
	}
	if scores[0] != 1 || scores[1] != scores[0] {
		t.Fatalf("decision scores = %v, want 1 for both sections: the same lexeme is in both parts of the second", scores)
	}
}

func TestAskRepeatDecisionReadCannotPassAfterItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake := clocktest.New(fakeClockEpoch)
	bound := nearCopyVerdictBound(t)
	served := &server{deps: Deps{Store: database, Clock: fake}, duplicateBound: bound}
	versions := []askRepeatDecisionVersion{{markdown: "No decision section in this version.\n"}}
	timing := served.runBoundedNearCopyRead(t.Context(), "ACME", askRepeatQ1, askRepeatQ1,
		func(ctx context.Context, read nearCopyReadTx) error {
			read.SetStage(nearCopyStageDecisions)
			items, unreadable, err := askRepeatDecisionSections(ctx, read.Tx, versions, nil, nil)
			if err != nil || unreadable || len(items) != 0 {
				t.Fatalf("decision walk = (%v, %t, %v), want no sections or errors", items, unreadable, err)
			}
			fake.Set(fake.Now().Add(bound))
			// No later SQL call would observe the deadline on this path.
			return nil
		})
	if timing.NotMade != nearCopyNotMadeBound || timing.ReadStage != nearCopyStageDecisions {
		t.Fatalf("read = %+v, want not made for time in the decisions stage", timing)
	}

	expired, cancel := fake.WithTimeout(t.Context(), 0)
	defer cancel()
	if _, _, err := askRepeatDecisionSections(expired, nil, versions, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("walking versions past the bound returned %v, want %v", err, context.DeadlineExceeded)
	}
}

// A worst-case text of length decisionsUncutBytes, stored as a document version, has a stored
// search vector equal to to_tsvector of the whole text (never cut by search_vector).
func TestADecisionsTextAtTheUncutLengthIsIndexedWhole(t *testing.T) {
	t.Parallel()
	if decisionsUncutBytes <= 0 {
		t.Fatalf("decisionsUncutBytes = %d, want > 0", decisionsUncutBytes)
	}
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "UNCT", "Uncut length check", "Spec.\n")
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", "## Placeholder\n\nInitial.\n")

	worst := decisionWorstCaseText(decisionsUncutBytes)
	if len(worst) != decisionsUncutBytes {
		t.Fatalf("fixture text length = %d, want decisionsUncutBytes (%d)", len(worst), decisionsUncutBytes)
	}
	storeVersionAs(t, database, doc.ID, 1, worst, nil)

	var equal bool
	var storedBytes int
	if err := database.Pool.QueryRow(context.Background(), `
		select ds.search = to_tsvector('english', search_document_text(v.markdown)),
		       octet_length(v.markdown)
		from artifact_versions v
		join document_search ds on ds.artifact_id = v.artifact_id and ds.number = v.number
		where v.artifact_id = $1 and v.number = 1
	`, doc.ID).Scan(&equal, &storedBytes); err != nil {
		t.Fatalf("compare stored search vector with to_tsvector of whole %d-byte text: %v", decisionsUncutBytes, err)
	}
	if storedBytes != decisionsUncutBytes {
		t.Fatalf("stored octet_length = %d, want %d", storedBytes, decisionsUncutBytes)
	}
	if !equal {
		t.Fatalf("stored search vector at decisionsUncutBytes (%d) differs from to_tsvector of the whole text: search_vector cut it",
			decisionsUncutBytes)
	}
}

// ---------------------------------------------------------------------------
// R3: short-text rule for decisions
// ---------------------------------------------------------------------------

// A short question (< 3 picked words) whose lexemes equal a decision section's heading is refused,
// naming that section; one whose lexemes differ from every heading by one word is created.
func TestTheAskCheckRefusesAShortQuestionEqualToADecisionHeading(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	owner := seedAskProjectAndIssue(t, handler, "SHDC", "Short decision rule", "Spec.\n")
	asker := seedAskIssue(t, handler, "SHDC", "Asker issue", "")

	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md",
		"## Zymurgy gnomon harnolo\n\nBody with extra words.\n\n"+
			"## Gnomon, zymurgy\n\nBody with other words like quorvex tanbrim.\n")
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "SHDC")

	// Differs from every heading by at least one word (even though Zymurgy gnomon harnolo holds both): created.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody("Zymurgy harnolo?", nil), "agent-token", ""))

	// Lexemes equal the heading "Gnomon, zymurgy" (order and punctuation aside): refused naming that section alone.
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody("Zymurgy gnomon?", nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Heading != "Gnomon, zymurgy" ||
		refusal.Candidates[0].Ref != wantRef || refusal.Candidates[0].Occurrence != 0 {
		t.Fatalf("short decision refusal = %+v, want [%s \"Gnomon, zymurgy\" occurrence 0] alone",
			refusal.Candidates, wantRef)
	}
}

// ---------------------------------------------------------------------------
// R1 & R2: two sections of one heading in one version; dedupe against listed ask;
// decision match formatting & read-back
// ---------------------------------------------------------------------------

// A refusal matching two sections of one heading in one version names both in its candidates and
// in its raw error text, told apart by heading and occurrence (occurrence 0 vs occurrence 1).
func TestCreateAskRepeatTellsTwoSectionsOfOneHeadingApartInItsText(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "DUPH", "Duplicate heading owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "DUPH", "Asker issue", "")

	const dupHeading = "Astrolabe calibration offset"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(`## %s

Persist the astrolabe calibration offset across gnomon reseats during observatory runs (first).

## %s

Persist the astrolabe calibration offset across gnomon reseats during observatory runs (second).
`, dupHeading, dupHeading))

	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	if len(refusal.Candidates) != 2 {
		t.Fatalf("candidates = %+v, want 2 sections of %q", refusal.Candidates, dupHeading)
	}
	occurrences := []int{}
	for _, c := range refusal.Candidates {
		if c.Kind != "decision" || c.Ref != wantRef || c.Heading != dupHeading {
			t.Errorf("candidate = %+v, want decision ref %s heading %q", c, wantRef, dupHeading)
		}
		occurrences = append(occurrences, c.Occurrence)
	}
	slices.Sort(occurrences)
	if !slices.Equal(occurrences, []int{0, 1}) {
		t.Fatalf("candidate occurrences = %v, want [0 1]", occurrences)
	}
	// Raw error text names both occurrences distinctly alongside the ref, heading and --force.
	for _, want := range []string{wantRef, dupHeading, "occurrence 0", "occurrence 1", "dispatch ask --force"} {
		if !strings.Contains(refusal.Error, want) {
			t.Errorf("refusal error text omits %q: %q", want, refusal.Error)
		}
	}
}

// One stored version holding one heading twice and a third section, all three matched: after
// force, the ask.opened event's forced.past, both ask reads (v1 and v2), the create's asked_past
// and the ask's near-copy-check row each name three decision matches, told apart by heading and
// occurrence.
func TestCreateAskForcedPastTwoSectionsOfOneVersionKeepsThemApart(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "FDUP", "Forced duplicate heading owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "FDUP", "Asker issue", "")

	const dupHeading = "Astrolabe calibration offset"
	const thirdHeading = "Observatory gnomon reseat rule"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(`## %s

Persist the astrolabe calibration offset across gnomon reseats during observatory runs (first).

## %s

Persist the astrolabe calibration offset across gnomon reseats during observatory runs (second).

## %s

Persist the astrolabe calibration offset across gnomon reseats during observatory runs (third).
`, dupHeading, dupHeading, thirdHeading))

	wantRef := decisionVersionRef(owner.Key, doc.Slug, 1)
	type matchKey struct {
		ref        string
		heading    string
		occurrence int
	}
	wantSet := []matchKey{
		{wantRef, dupHeading, 0},
		{wantRef, dupHeading, 1},
		{wantRef, thirdHeading, 0},
	}
	sortKeys := func(s []matchKey) {
		slices.SortFunc(s, func(a, b matchKey) int {
			if a.ref != b.ref {
				return strings.Compare(a.ref, b.ref)
			}
			if a.heading != b.heading {
				return strings.Compare(a.heading, b.heading)
			}
			return a.occurrence - b.occurrence
		})
	}
	sortKeys(wantSet)

	checkForcedMatches := func(where string, got []forcedAskMatchWire) {
		t.Helper()
		var keys []matchKey
		for _, m := range got {
			if m.Kind != "decision" {
				t.Errorf("%s match kind = %q, want decision", where, m.Kind)
			}
			keys = append(keys, matchKey{m.Ref, m.Heading, m.Occurrence})
		}
		sortKeys(keys)
		if !slices.Equal(keys, wantSet) {
			t.Errorf("%s = %+v, want %+v", where, keys, wantSet)
		}
	}

	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, forcedResp)

	// 1. advice.suggestions.asked_past
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("forced create omitted advice.suggestions")
	}
	var pastKeys []matchKey
	for _, c := range created.Advice.Suggestions.AskedPast {
		if c.Kind != "decision" {
			t.Errorf("asked_past kind = %q, want decision", c.Kind)
		}
		pastKeys = append(pastKeys, matchKey{c.Ref, c.Heading, c.Occurrence})
	}
	sortKeys(pastKeys)
	if !slices.Equal(pastKeys, wantSet) {
		t.Errorf("asked_past = %+v, want %+v", pastKeys, wantSet)
	}

	// 2. ask.opened event forced.past
	_, evForced := askOpenedPayloadFor(t, handler, asker.Key, created.ID)
	if evForced == nil || evForced.NotMade {
		t.Fatalf("ask.opened forced = %+v, want three decision matches without not_made", evForced)
	}
	checkForcedMatches("ask.opened forced.past", evForced.Past)

	// 3. GET /api/v1/asks/{id} and GET /api/v2/asks/{id}
	if pres, got := readAskForcedV1(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+created.ID, nil, "alice")); !pres || got == nil {
		t.Errorf("v1 ask read omitted forced")
	} else {
		checkForcedMatches("v1 ask read forced.past", got.Past)
	}
	if pres, got := readAskForcedV2(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice")); !pres || got == nil {
		t.Errorf("v2 ask read omitted forced")
	} else {
		checkForcedMatches("v2 ask read forced.past", got.Past)
	}

	// 4. near_copy_checks row
	row := askNearCopyRowFor(t, handler, "FDUP", "alice", created.ID)
	var rowKeys []matchKey
	for _, c := range row.Candidates {
		if c.Kind != "decision" {
			t.Errorf("near_copy_checks candidate kind = %q, want decision", c.Kind)
		}
		rowKeys = append(rowKeys, matchKey{c.Key, c.Title, c.Occurrence})
	}
	sortKeys(rowKeys)
	if !slices.Equal(rowKeys, wantSet) {
		t.Errorf("near_copy_checks row candidates = %+v, want %+v", rowKeys, wantSet)
	}
}

// A stored decision section citing an answered ask in an ordinary paragraph is dropped when that
// ask is already in the refusal's list; a best-scoring decision citing a sixth-ranked ask that the
// five-match limit leaves out stays listed, ahead of the top four asks.
func TestCreateAskRepeatDropsADecisionThatNamesAListedAsk(t *testing.T) {
	t.Parallel()

	t.Run("decision citing a listed ask is dropped", func(t *testing.T) {
		t.Parallel()
		handler, _ := newDuplicateTestHandler(t)
		owner := seedAskProjectAndIssue(t, handler, "DRPL", "Drop listed ask owner", "Spec.\n")
		asker := seedAskIssue(t, handler, "DRPL", "Asker issue", "")

		_, askRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+owner.Key+"/asks",
			askRepeatQ1, "Persist it after every reseat.", nil)
		uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(
			"## Persist astrolabe calibration offset\n\nDecided in %s. Keep the astrolabe calibration offset across gnomon reseats during observatory runs.\n",
			askRef))

		resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
			askBody(askRepeatQ1, nil), "agent-token", "")
		refusal := requireAskRepeatRefusal(t, resp)
		if refs := askCandidateRefs(refusal.Candidates); !slices.Equal(refs, []string{askRef}) {
			t.Fatalf("candidates = %v, want [%s] alone (decision naming the listed ask dropped)", refs, askRef)
		}
		if refusal.Candidates[0].Kind != "ask" {
			t.Fatalf("candidate kind = %q, want ask", refusal.Candidates[0].Kind)
		}
	})

	t.Run("best-scoring decision citing a sixth-ranked ask stays listed", func(t *testing.T) {
		t.Parallel()
		if askRepeatRefuseScore > 0.95 {
			t.Fatalf("askRepeatRefuseScore = %v exceeds 0.95; fixture needs 6 asks above the bar", askRepeatRefuseScore)
		}
		handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
		owner := seedAskProjectAndIssue(t, handler, "DRP6", "Drop sixth ask owner", "Spec.\n")
		asker := seedAskIssue(t, handler, "DRP6", "Asker issue", "")

		// Six answered asks over the 25 askRepeatWords: ask j omits word j, and j filler issues
		// hold word j, so score strictly rises with j: ask 5 > ask 4 > ask 3 > ask 2 > ask 1 > ask 0.
		askRefs := make([]string, 6)
		for j := range 6 {
			words := make([]string, 0, len(askRepeatWords)-1)
			for i, w := range askRepeatWords {
				if i != j {
					words = append(words, w)
				}
			}
			_, ref, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+owner.Key+"/asks",
				strings.Join(words, " ")+"?", "Settled.", nil)
			askRefs[j] = ref
		}
		// One stored decision section holds ALL 25 words (score 1.0, strictly above every ask)
		// and cites askRefs[0], the 6th-ranked ask.
		const bestHeading = "Complete rule covering every term"
		doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md", fmt.Sprintf(
			"## %s\n\nDecided in %s.\n\n%s.\n",
			bestHeading, askRefs[0], strings.Join(askRepeatWords, " ")))
		decRef := decisionVersionRef(owner.Key, doc.Slug, 1)

		var fillerTitles []string
		for j := 1; j < 6; j++ {
			for k := range j {
				fillerTitles = append(fillerTitles, fmt.Sprintf("Filler %s %d", askRepeatWords[j], k))
			}
		}
		// Pad project item count so even askRepeatWords[5] (df = 5 asks + 1 doc + 5 fillers = 11)
		// stays below max(relatedCommonFloor=10, items/10) and is picked.
		for k := range 100 {
			fillerTitles = append(fillerTitles, fmt.Sprintf("Baseline neutral item %d", k))
		}
		seedRelatedTitles(t, database, "DRP6", fillerTitles)
		awaitBackgroundWrites(t, served)
		refreshTermStats(t, database, "DRP6")

		query := strings.Join(askRepeatWords, " ") + "?"
		shares := make([]float64, len(askRefs))
		for j := range shares {
			shares[j] = pickedShare(t, served, "DRP6", query, slices.Concat(askRepeatWords[:j], askRepeatWords[j+1:]))
		}
		for j, share := range shares {
			if share < askRepeatRefuseScore+1e-3 || share >= 1-1e-6 || (j > 0 && share-shares[j-1] < 1e-6) {
				t.Fatalf("fixture: six asks' shares = %v, want each strictly in (%v, 1) and rising with j",
					shares, askRepeatRefuseScore)
			}
		}

		resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
			askBody(query, nil), "agent-token", "")
		refusal := requireAskRepeatRefusal(t, resp)
		wantOrder := []string{decRef, askRefs[5], askRefs[4], askRefs[3], askRefs[2]}
		gotOrder := askCandidateRefs(refusal.Candidates)
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("top five candidates = %v, want %v (ask 0 = %s must be left out and decision kept)",
				gotOrder, wantOrder, askRefs[0])
		}
		if refusal.Candidates[0].Kind != "decision" || refusal.Candidates[0].Heading != bestHeading {
			t.Fatalf("first candidate = %+v, want decision %q", refusal.Candidates[0], bestHeading)
		}
	})
}

// The decision half of TestCreateAskRepeatNamesEachMatchWithItsLinkAnswerAndTime: a decision match
// carries its scored version reference (reading that reference back answers the scored version),
// its heading, and its ChangedAt time; the raw error text names the ref, `decided <time>`, the
// heading and `dispatch ask --force`.
func TestCreateAskRepeatNamesADecisionMatchWithItsLinkHeadingAndTime(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	owner := seedAskProjectAndIssue(t, handler, "DFRM", "Decision formatting owner", "Spec.\n")
	asker := seedAskIssue(t, handler, "DFRM", "Asker issue", "")

	const heading = "Persist astrolabe calibration offset across gnomon reseats"
	doc := uploadIssueDocument(t, handler, owner.Key, "decisions.md",
		"## "+heading+"\n\nKeep the astrolabe calibration offset across gnomon reseats during observatory runs.\n\n"+
			"## Unrelated choice\n\nKeep the boiler steady.\n")
	decidedAt := time.Date(2026, 10, 15, 14, 30, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set created_at = $2 where artifact_id = $1 and number = 1`, doc.ID, decidedAt); err != nil {
		t.Fatalf("set version 1 timestamp: %v", err)
	}
	// Version 2 touches only the unrelated section, so the scored version is @v2 while the decision
	// section's ChangedAt remains version 1's timestamp.
	editIssueDocument(t, handler, owner.Key, doc.Slug, []map[string]any{
		{"op": "replace", "find": "Keep the boiler steady.", "with": "Keep the boiler steady at dusk."},
	})
	wantRef := decisionVersionRef(owner.Key, doc.Slug, 2)
	wantV2Markdown := versionText(t, database, doc.ID, 2)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+asker.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	refusal := requireAskRepeatRefusal(t, resp)
	if len(refusal.Candidates) != 1 {
		t.Fatalf("candidates = %+v, want one decision match", refusal.Candidates)
	}
	c := refusal.Candidates[0]
	requireDecisionCandidate(t, c, wantRef, heading, 0, decidedAt)

	// Reading the candidate's version reference answers the scored version (@v2).
	if gotMarkdown := readDecisionVersionRef(t, handler, c.Ref); gotMarkdown != wantV2Markdown {
		t.Errorf("read of %s answered %q, want stored version 2 %q", c.Ref, gotMarkdown, wantV2Markdown)
	}

	// Raw error text names the ref, "decided <time>", the heading and "dispatch ask --force".
	decidedDate := decidedAt.UTC().Format("2006-01-02")
	for _, want := range []string{wantRef, "decided ", decidedDate, heading, "dispatch ask --force"} {
		if !strings.Contains(refusal.Error, want) {
			t.Errorf("refusal error text omits %q: %q", want, refusal.Error)
		}
	}
}
