package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func fixtureBlockDocument(t *testing.T, handler http.Handler, issue, state string) fixtureImportInput {
	t.Helper()
	body := storedSource(t, handler, "# Choices\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n")
	input := fixtureArtifact(issue, "doc", "choices.md", "choices-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
	entry := fixtureImportBlockAsk{BlockID: "q1", ID: uuid.NewString(), State: state, Author: fixtureBob, CreatedAt: importTime(1, 1)}
	switch state {
	case asks.StateAnswered:
		entry.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"REST"}, At: importTime(3, 0)}
	case asks.StateResolved:
		reason := "The source chose the transport elsewhere."
		entry.Resolution = &fixtureAskResolution{Kind: "resolved", Actor: fixtureAlice, At: importTime(3, 0), SourceReason: reason, SourceSHA256: new(fixtureDigest([]byte(reason)))}
	}
	input.BlockAsks = []fixtureImportBlockAsk{entry}
	return input
}

// Control (PRRT_kwDORFy7ds7DRca_): disable both the historical batch policy and importedEvent's
// explicit SkipPublication. Inspect every new event row, including ownerless reference events.
func TestFixtureArtifactImportExcludesEveryHistoricalEventFromTheOutbox(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	body := *input.Versions[0].SourceMarkdown + "\n:::ask{#open urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n:::ask{#resolved urgency=\"med\" multiple=\"false\"}\nWhich runtime?\n:::\n"
	input.Versions[0] = selectedText(1, body, importTime(2, 0), fixtureAlice)
	reason := "The source resolved it."
	input.BlockAsks = append(input.BlockAsks,
		fixtureImportBlockAsk{BlockID: "open", ID: uuid.NewString(), State: asks.StateOpen, CreatedAt: importTime(1, 2)},
		fixtureImportBlockAsk{BlockID: "resolved", ID: uuid.NewString(), State: asks.StateResolved, Author: fixtureBob, CreatedAt: importTime(1, 3),
			Resolution: &fixtureAskResolution{Kind: "resolved", Actor: fixtureAlice, At: importTime(3, 1), SourceReason: reason, SourceSHA256: new(fixtureDigest([]byte(reason)))}})
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	for _, sourceAsk := range input.BlockAsks {
		if got := readBlockAsk(t, handler, sourceAsk.ID); !got.CreatedAt.Equal(sourceAsk.CreatedAt) {
			t.Fatalf("block %s created_at = %s, want source %s", sourceAsk.BlockID, got.CreatedAt, sourceAsk.CreatedAt)
		}
	}
	// Exercise artifact.version for a primary and references.published for historical-only text.
	primary := readDocument(t, handler, issue.PrimaryArtifactID)
	primaryInput := fixtureArtifact(issue.Key, "doc", primary.Name, primary.Slug, selectedText(3, "# Imported spec\n", importTime(2, 0), fixtureAlice))
	primaryInput.Artifact.ID, primaryInput.Artifact.Primary = primary.ID, true
	primaryInput.Artifact.CreatedBy, primaryInput.Artifact.CreatedAt = primary.CreatedBy, primary.CreatedAt
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, primaryInput)
	history := "# History\n\nSee dispatch://" + issue.Key + ".\n"
	historical := fixtureArtifact(issue.Key, "doc", "history.md", "history-md",
		selectedText(1, history, importTime(2, 0), fixtureAlice), unselectedText(2, 100, importTime(3, 0), fixtureBob))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, historical)
	rows, err := database.Pool.Query(t.Context(), `select type, published_at is not null from events where id > $1 order by id`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var kind string
		var published bool
		if err := rows.Scan(&kind, &published); err != nil {
			t.Fatal(err)
		}
		seen[kind]++
		if !published {
			t.Errorf("historical %s event remains owed to the outbox", kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"artifact.created", "artifact.version", "ask.opened", "ask.answered", "ask.resolved", "references.published"} {
		if seen[kind] == 0 {
			t.Errorf("event control did not exercise %s: %v", kind, seen)
		}
	}
}

// Controls (PRRT_kwDORFy7ds7DRcbD): bypass answer/reason digest derivation, keep target text
// unchecked, omit unresolved references, or accept selections the parsed block does not offer.
func TestFixtureBlockAskDecisionsVerifyAndMapTheirSourceText(t *testing.T) {
	t.Parallel()
	for _, state := range []string{asks.StateAnswered, asks.StateResolved} {
		t.Run(state, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			input := fixtureBlockDocument(t, handler, issue.Key, state)
			from, copied, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
			text := "See dispatch://SRC-1/comment/" + from + " and dispatch://SRC-1/message/" + outside + "."
			digest := fixtureDigest([]byte(text))
			input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: from, Target: copied}}
			if state == asks.StateAnswered {
				input.BlockAsks[0].Answer.SourceText, input.BlockAsks[0].Answer.SourceSHA256 = &text, &digest
			} else {
				input.BlockAsks[0].Resolution.SourceReason, input.BlockAsks[0].Resolution.SourceSHA256 = text, &digest
			}
			goodDigest := digest
			digest = strings.Repeat("0", 64)
			requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
			digest = goodDigest
			if state == asks.StateAnswered {
				input.BlockAsks[0].Answer.Selected = []string{"not-an-option"}
				requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
				input.BlockAsks[0].Answer.Selected = []string{"REST"}
			} else {
				input.BlockAsks[0].Resolution.Actor.Kind = "invented"
				requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
				input.BlockAsks[0].Resolution.Actor = fixtureAlice
			}
			receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			ask := readBlockAsk(t, handler, input.BlockAsks[0].ID)
			got := ""
			if ask.Answer != nil {
				got = deref(ask.Answer.Text)
			}
			if ask.Resolution != nil {
				got = ask.Resolution.Reason
			}
			if want := strings.ReplaceAll(text, from, copied); got != want {
				t.Fatalf("decision text = %q, want verified mapped source %q", got, want)
			}
			if len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside || receipt.Unresolved[0].Kind != "message" {
				t.Fatalf("decision unresolved references = %+v, want the out-of-scope message", receipt.Unresolved)
			}
		})
	}
}

// Controls (PRRT_kwDORFy7ds7DRca_, PRRT_kwDORFy7ds7DRcbN): date block creation/decisions now,
// or drop the answer's Act while choosing the decider. Both import paths must state the same facts.
func TestFixtureBlockAndStandaloneAskDecisionsKeepSourceActorsAndTimes(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	author := model.Actor{Kind: "session", ID: "ses_fixture_source_author"}
	input.BlockAsks[0].Author = author
	act := &model.ActorAct{Session: "ses_fixture_source_answer", SessionProven: true}
	input.BlockAsks[0].Answer.Act = act
	standalone := fixtureAskBody(issue.Key, "Which transport?")
	standalone.Ask.Author, standalone.Ask.CreatedAt = author, input.BlockAsks[0].CreatedAt
	standalone.Ask.Options = []model.AskOption{{Label: "REST", Description: "Plain HTTP"}, {Label: "gRPC", Description: "Streaming"}}
	standalone.Ask.State, standalone.Ask.Answer = asks.StateAnswered, input.BlockAsks[0].Answer
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], standalone)
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	for _, id := range []string{standalone.Ask.ID, input.BlockAsks[0].ID} {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindAsk, id)
		if err != nil || !found || !node.MadeAt.Equal(input.BlockAsks[0].CreatedAt) || !node.MadeBy.SameAs(author) {
			t.Fatalf("ask creation = %+v, found=%t err=%v, want source actor/time", node, found, err)
		}
		state, held, err := graphstore.CurrentValue(t.Context(), database.Pool, graphstore.KindAsk, id, graphstore.TupleAnswerState)
		if err != nil || !held || state != asks.StateAnswered {
			t.Fatalf("ask answer_state = %q, held=%t err=%v, want answered", state, held, err)
		}
		// CurrentOut reads relations, not value tuples such as answer_state. The deciding
		// person is recorded by the same decision with its source actor and timestamp.
		facts, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindAsk, id, []string{graphstore.TupleDecidedBy})
		if err != nil || len(facts) != 1 || facts[0].ToKind != graphstore.KindPerson || facts[0].ToID != "alice" {
			t.Fatalf("ask decision facts = %+v (%v), want one deciding person alice", facts, err)
		}
		if !facts[0].At.Equal(input.BlockAsks[0].Answer.At) || facts[0].Who.ID != "alice" || !reflect.DeepEqual(facts[0].Who.Act, act) {
			t.Fatalf("ask decision actor/time = %+v, want source answer attribution including Act", facts[0])
		}
		var since time.Time
		if err := database.Pool.QueryRow(t.Context(), `select since from ask_followers where ask_id = $1::uuid and session_id = $2`, id, author.ID).Scan(&since); err != nil || !since.Equal(input.BlockAsks[0].CreatedAt) {
			t.Fatalf("ask author follow = %s (%v), want source creation time", since, err)
		}
	}
}

// Control (PRRT_kwDORFy7ds7DRcbE): omit commit_repo or bypass either shared result writer.
func TestFixtureResultImportKeepsLinkedCommitRepositoryAndRetractionTime(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	input := fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")
	input.CommitRepo = new("linked/repository")
	reason := "The source retracted this run."
	input.Retraction = &fixtureResultRetraction{SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob, CreatedAt: importTime(5, 0)}
	requireFixtureItem[fixtureResultReceipt](t, handler, fixtureResultPaths[0], input)
	stored, err := scanCheckResult(database.Pool.QueryRow(t.Context(), `select `+checkResultColumns+` from check_results where id = $1::uuid`, input.ID))
	if err != nil || deref(stored.CommitRepo) != *input.CommitRepo || !stored.CreatedAt.Equal(input.CreatedAt) {
		t.Fatalf("linked result = %+v (%v), want source repository and creation time", stored, err)
	}
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from check_result_retractions where result_id = $1::uuid`, input.ID).Scan(&at); err != nil || !at.Equal(input.Retraction.CreatedAt) {
		t.Fatalf("retraction time = %s (%v), want source time", at, err)
	}
}

// Controls (PRRT_kwDORFy7ds7DRcbG, PRRT_kwDORFy7ds7DRcbX): require an ask for a copied
// block, accept a requested ask on a copy, or fail to seed copied_from and its kept source state.
// Reparse the prepared rendering through SeedText/ReplaceText as an additional failing control:
// their upload parse strips its server-owned attributes and settlement then adds a fresh version.
func TestFixtureArtifactImportKeepsCopiedAskBlocksWithoutInventingAsks(t *testing.T) {
	t.Parallel()
	for _, state := range []string{asks.StateOpen, asks.StateAnswered, asks.StateResolved} {
		t.Run(state, func(t *testing.T) {
			handler, database, documents := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			source := fixtureBlockDocument(t, handler, issue.Key, state)
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, source)
			requireVersionsAsImported(t, handler, source.Artifact.ID, source.Versions)
			version := latestSourceVersion(t, handler, issue.Key, source.Artifact.Name)
			for _, primary := range []bool{false, true} {
				t.Run(fmt.Sprintf("primary=%t", primary), func(t *testing.T) {
					copyInput := fixtureArtifact(issue.Key, "doc", "copy.md", "copy-md", version)
					if primary {
						scaffold := readDocument(t, handler, issue.PrimaryArtifactID)
						copyInput.Artifact.ID, copyInput.Artifact.Primary = scaffold.ID, true
						copyInput.Artifact.Name, copyInput.Artifact.Slug = scaffold.Name, scaffold.Slug
						copyInput.Artifact.CreatedBy, copyInput.Artifact.CreatedAt = scaffold.CreatedBy, scaffold.CreatedAt
					}
					receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, copyInput)
					if len(receipt.OpenedBlockAsks) != 0 || !slices.Equal(receipt.Created, []string{copyInput.Artifact.ID}) {
						t.Fatalf("copied ask receipt = %+v, want no new ask", receipt)
					}
					var asksOnCopy int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks where block_artifact_id = $1::uuid`, copyInput.Artifact.ID).Scan(&asksOnCopy); err != nil || asksOnCopy != 0 {
						t.Fatalf("copy invented %d asks (%v)", asksOnCopy, err)
					}
					requireVersionsAsImported(t, handler, copyInput.Artifact.ID, copyInput.Versions)
					requireVersionMarkdown(t, handler, copyInput.Artifact.ID, version.Number, *version.SourceMarkdown)
					if text := documentMarkdown(t, handler, copyInput.Artifact.ID); !strings.Contains(text, `copied_from="`+source.BlockAsks[0].ID+`"`) {
						t.Fatalf("copy does not show its source ask: %s", text)
					}
					forceFixtureSettlement(t, database, documents, issue.Key, copyInput.Artifact.ID)
					requireVersionsAsImported(t, handler, copyInput.Artifact.ID, copyInput.Versions)
					requireVersionMarkdown(t, handler, copyInput.Artifact.ID, version.Number, *version.SourceMarkdown)
				})
			}
			bad := fixtureArtifact(issue.Key, "doc", "bad-copy.md", "bad-copy-md", version)
			bad.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: asks.StateOpen, CreatedAt: importTime(1, 0)}}
			requireFixtureRefusal(t, handler, database, fixtureImportPath, bad, http.StatusBadRequest, apicode.ArtifactInput)
		})
	}
}

// Control (PRRT_kwDORFy7ds7DRcbI): resolve only whole UUID map keys, or choose the first
// matching prefix instead of requiring exactly one same-kind match.
func TestFixtureArtifactImportMapsOnlyUnambiguousShortItemReferences(t *testing.T) {
	t.Parallel()
	for _, ambiguous := range []bool{false, true} {
		t.Run(fmt.Sprint(ambiguous), func(t *testing.T) {
			handler, _, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			source, target := "2a7f1c90-1111-4111-8111-111111111111", "9b6e2d80-2222-4222-8222-222222222222"
			body := "See dispatch://SRC-1/comment/2a7f1c90.\n"
			input := fixtureArtifact(issue.Key, "doc", "prefix.md", "prefix-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
			input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: source, Target: target}, {Kind: "message", Source: "2a7f1c90-3333-4333-8333-333333333333", Target: uuid.NewString()}}
			if ambiguous {
				input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "comment", Source: "2a7f1c90-4444-4444-8444-444444444444", Target: uuid.NewString()})
			}
			receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			want := strings.ReplaceAll(body, source[:8], target[:8])
			if ambiguous {
				want = body
			}
			requireVersionMarkdown(t, handler, input.Artifact.ID, 1, want)
			if !ambiguous && len(receipt.Unresolved) != 0 || ambiguous && (len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != source[:8]) {
				t.Fatalf("short-id receipt = %+v, ambiguous=%t", receipt.Unresolved, ambiguous)
			}
		})
	}
}

// Control (PRRT_kwDORFy7ds7DRcbK): omit the pre-write freshness check for an open block ask.
// The old path committed the artifact before settlement failed on the chosen ask identity.
func TestFixtureArtifactImportRefusesOccupiedBlockAskIdentitiesAtomically(t *testing.T) {
	t.Parallel()
	for _, retainedNodeOnly := range []bool{false, true} {
		t.Run(fmt.Sprint(retainedNodeOnly), func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			occupied := fixtureAskBody(issue.Key, "Already allocated standalone ask?")
			requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], occupied)
			if retainedNodeOnly {
				seedExec(t, database, "retain the graph identity without its ask row", `delete from asks where id = $1::uuid`, occupied.Ask.ID)
			}
			input := fixtureBlockDocument(t, handler, issue.Key, asks.StateOpen)
			input.BlockAsks[0].ID = occupied.Ask.ID
			input.IDs = occupied.IDs
			requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
			if got := importedArtifactRows(t, database, input.Artifact.ID); got != 0 {
				t.Fatalf("occupied block ask left %d artifact rows, want zero", got)
			}
		})
	}
}

// Read-side controls (PRRT_kwDORFy7ds7DRcbg, PRRT_kwDORFy7ds7DRcbm): remove the row-backed
// doc refusal, include sha256 in its absence condition, or move it after versionNotModified.
func TestOmittedBodyNumberedDocumentWithRetainedHashRefusesBeforeConditionalRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "absent-hash.md", "absent-hash-md", unselectedText(1, 80, importTime(2, 0), fixtureAlice))
	input.Versions[0].SHA256 = new(strings.Repeat("a", 64))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	// Each route names its blocks read its own way: /api/v1 takes ?blocks=true, /api/v2 ?include=blocks.
	for api, blocks := range map[string]string{"/api/v1": "?blocks=true", "/api/v2": "?include=blocks"} {
		for _, suffix := range []string{"", "?download=true", blocks} {
			request := newDispatchRequest(t, http.MethodGet, api+"/artifacts/"+input.Artifact.ID+"/versions/1"+suffix, nil, "alice")
			request.Header.Set("If-None-Match", "*")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			requireRefused(t, response, http.StatusConflict, apicode.DocumentBodyAbsent.Name())
			requireHeaders(t, "the absent document read", response.Header(), map[string]string{"ETag": "", "Cache-Control": "", "Content-Disposition": ""})
		}
	}
	var storedHash *string
	if err := database.Pool.QueryRow(t.Context(), `select sha256 from artifact_versions where artifact_id = $1::uuid and number = 1`, input.Artifact.ID).Scan(&storedHash); err != nil || deref(storedHash) != *input.Versions[0].SHA256 {
		t.Fatalf("absent document lost source metadata hash: %v (%v)", storedHash, err)
	}
}

// Control (PRRT_kwDORFy7ds7DRcbB): update handed_back_reply_id before the comment row, omit
// that update, or allow the marker on a non-ask/plain issue comment. Both rows must roll back.
func TestFixtureHandedBackReplyRequiresItsApprovalThreadAndRollsBackAtomically(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	plain := fixtureCommentBody(issue.Key, "This is not an approval reply.")
	plain.Comment.HandedBack = true
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], plain, http.StatusBadRequest, apicode.ArtifactInput)
	ask := fixtureAskBody(issue.Key, "Approve the source spec?")
	ask.Ask.Kind = "approval"
	ask.Ask.Approval = &fixtureAskApproval{Documents: []model.AskApprovalDocument{{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1}}}
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], ask)
	reply := fixtureCommentBody(issue.Key, "The reply this source hand-back answered.")
	reply.Comment.AskID, reply.Comment.HandedBack = &ask.Ask.SourceID, true
	reply.Comment.CreatedAt = ask.Ask.CreatedAt.Add(time.Second)
	reply.IDs = append(reply.IDs, ask.IDs...)
	seedExec(t, database, "fail the fixture hand-back after inserting its reply", `
		create function test_fixture_handback_failure() returns trigger language plpgsql as $$
		begin raise exception 'fixture hand-back rollback control'; end $$;
		create trigger test_fixture_handback_failure before update of handed_back_reply_id on asks
		for each row execute function test_fixture_handback_failure()`)
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], reply, http.StatusInternalServerError, apicode.InternalError)
	seedExec(t, database, "remove this test's hand-back failure", `drop trigger test_fixture_handback_failure on asks`)
	receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], reply)
	var handedBack, thread string
	if err := database.Pool.QueryRow(t.Context(), `select a.handed_back_reply_id::text, c.ask_id::text from asks a join comments c on c.id = a.handed_back_reply_id where a.id = $1::uuid`, ask.Ask.ID).Scan(&handedBack, &thread); err != nil || handedBack != receipt.ID || thread != ask.Ask.ID {
		t.Fatalf("hand-back=%s thread=%s (%v), want reply %s in ask %s", handedBack, thread, err, receipt.ID, ask.Ask.ID)
	}
}

// Control (PRRT_kwDORFy7ds7DRcbt): discard importedUUID's parsed source id and lowercase the
// caller's spelling. UUID URNs and braced inputs must still produce canonical receipts.
func TestFixtureArtifactReceiptCanonicalizesItsSourceIdentity(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "canonical.md", "canonical-md", selectedText(1, "# Canonical\n", importTime(2, 0), fixtureAlice))
	canonical := input.Artifact.SourceID
	input.Artifact.SourceID = "urn:uuid:" + strings.ToUpper(canonical)
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if receipt.Artifact.SourceID != canonical {
		t.Fatalf("source identity = %q, want canonical %s", receipt.Artifact.SourceID, canonical)
	}
	wire, err := json.Marshal(receipt)
	if err != nil || strings.Contains(string(wire), "urn:uuid:") {
		t.Fatalf("noncanonical receipt %s (%v)", wire, err)
	}
}

// Controls (PRRT_kwDORFy7ds7DRcbP, PRRT_kwDORFy7ds7DRcbU): retain the artifact hook's weaker
// parser, or let any item hook accept an unsupported actor kind or a sub-microsecond source time.
func TestFixtureHooksShareStrictActorAndMicrosecondValidation(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	for _, row := range []struct {
		name, path, record, actor string
		input                     any
	}{
		{"artifact", fixtureImportPath, "artifact", "created_by", fixtureArtifact(issue.Key, "doc", "strict.md", "strict-md", selectedText(1, "# Strict\n", importTime(2, 0), fixtureAlice))},
		{"issue", "/api/v1/issues/_test/create", "primary", "created_by", fixtureIssueInput{Project: "TEST", Title: "Strict fixture", Primary: fixtureIssuePrimary{ID: uuid.NewString(), CreatedBy: fixtureAlice, CreatedAt: importTime(1, 0)}}},
		{"ask", fixtureAskPaths[0], "ask", "author", fixtureAskBody(issue.Key, "Strict ask?")},
		{"comment", fixtureCommentPaths[0], "comment", "author", fixtureCommentBody(issue.Key, "Strict comment.")},
		{"message", fixtureMessagePaths[0], "message", "author", fixtureMessageBody(issue.Key, "Strict message.")},
		{"result", fixtureResultPaths[0], "", "actor", fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")},
	} {
		for _, invalid := range []string{"actor", "time"} {
			t.Run(row.name+"/"+invalid, func(t *testing.T) {
				wire, err := json.Marshal(row.input)
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if err := json.Unmarshal(wire, &body); err != nil {
					t.Fatal(err)
				}
				record := body
				if row.record != "" {
					record = body[row.record].(map[string]any)
				}
				if invalid == "actor" {
					record[row.actor] = map[string]any{"kind": "unsupported", "id": "alice"}
				} else {
					record["created_at"] = importTime(1, 0).Add(time.Nanosecond).Format(time.RFC3339Nano)
				}
				requireFixtureRefusal(t, handler, database, row.path, body, http.StatusBadRequest, apicode.ArtifactInput)
			})
		}
	}
}

// Control: restore the artifact hook's partial ids loop; the repeated canonical source then
// silently wins over the first target instead of refusing the whole transaction.
func TestFixtureArtifactImportRefusesRepeatedCanonicalMapSources(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "map.md", "map-md", selectedText(1, "# Map\n", importTime(2, 0), fixtureAlice))
	source := uuid.NewString()
	input.IDs = []fixtureImportIdentity{
		{Kind: "comment", Source: source, Target: uuid.NewString()},
		{Kind: "comment", Source: "urn:uuid:" + strings.ToUpper(source), Target: uuid.NewString()},
	}
	requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
	input.IDs[1].Source = uuid.NewString()
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
}

// Plan v84 controls: remove the fixture comment's resolution bypass, enqueue an attempt/recovery,
// or omit the historical batch policy on any nested event. Check imported ids, not setup events;
// a separate ordinary comment is the positive delivery/outbox control.
func TestFixtureImportIsolationSurvivesCompletionAndDrain(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	var listenerCalls atomic.Int64
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listenerCalls.Add(1)
		listener.Config.Handler.ServeHTTP(w, r)
	}))
	defer gate.Close()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: gate.URL, testHooks: true, documentTestHooks: true, settle: time.Hour, lifetime: lifetime,
	})
	documents := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "COPY", "Historical import isolation", "Selected source words.\n")
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	setupCalls := listenerCalls.Load()
	artifact := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	artifact.IDs = []fixtureImportIdentity{{Kind: "ask", Source: uuid.NewString(), Target: artifact.BlockAsks[0].ID}}
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, artifact)
	verification := fixtureVerification(t, handler, issue.Key)
	approval := fixtureAskBody(issue.Key, "Approve the imported verification?")
	approval.Ask.Kind, approval.Ask.State = "approval", asks.StateAnswered
	approval.Ask.Approval = &fixtureAskApproval{Documents: []model.AskApprovalDocument{{
		ArtifactID: verification.Artifact.ID, Name: verification.Artifact.Name,
		Version: 3, RequestedVersion: 3,
	}}}
	approval.Ask.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{docs.ApprovalOptionApprove}, At: importTime(5, 0)}
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], approval)
	comment := fixtureCommentBody(issue.Key, "[@Planner](dispatch://agent/s1) and [@HistoricalRole](dispatch://role/fixture-missing), read the source record.")
	comment.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("Selected source words.")}
	created := requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], comment)
	if len(created.Comment.Mentions) != 2 || len(created.Comment.Deliveries) != 0 {
		t.Fatalf("historical comment lost target facts or invented deliveries: %+v", created.Comment)
	}
	for _, mention := range created.Comment.Mentions {
		if mention.Delivery != "steer" || mention.SessionID != nil {
			t.Fatalf("historical target was resolved against today's runtime: %+v", mention)
		}
	}
	message := fixtureMessageBody(issue.Key, "[@Planner](dispatch://agent/s1), this is a historical message.")
	message.Message.Target = new("session:s1")
	requireFixtureItem[fixtureMessageReceipt](t, handler, fixtureMessagePaths[0], message)
	result := fixtureResultBody(t, database, issue.Key, verification.Artifact.ID, "c2")
	reason := "The source retracted its result."
	result.Retraction = &fixtureResultRetraction{SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob, CreatedAt: importTime(5, 0)}
	requireFixtureItem[fixtureResultReceipt](t, handler, fixtureResultPaths[0], result)
	ids := slices.Concat(artifact.IDs, approval.IDs, comment.IDs, message.IDs, result.IDs)
	for _, path := range fixtureCompletePaths {
		response := dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: ids}, "alice")
		if response.Code != http.StatusOK || !decodeBody[fixtureCompleteReceipt](t, response).Complete {
			t.Fatalf("complete historical fixture at %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	// Exercise the normal subsequent reconciliation paths too, not just the import response.
	forceFixtureSettlement(t, database, documents, issue.Key, artifact.Artifact.ID)
	forceFixtureSettlement(t, database, documents, issue.Key, verification.Artifact.ID)
	for range 2 {
		if _, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := documents.ReconcileReferenceExcerpts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if listenerCalls.Load() != setupCalls || len(sends()) != 0 {
		t.Fatalf("historical imports resolved or sent to today's listener: calls %d -> %d, sends %v", setupCalls, listenerCalls.Load(), sends())
	}
	// Local event/Inbox derivation and ordinary reads remain intact.
	read := readThreadComment(t, handler, comment.Comment.ID)
	if read.Body != *comment.Comment.SourceBody || len(read.Mentions) != 2 || len(read.Deliveries) != 0 {
		t.Fatalf("historical local comment read = %+v", read)
	}
	var inboxRows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from user_threads where thread_id = $1::uuid and login = 'bob'`, comment.Comment.ID).Scan(&inboxRows); err != nil || inboxRows == 0 {
		t.Fatalf("historical comment lost local thread derivation: rows=%d (%v)", inboxRows, err)
	}
	imported := []string{issue.PrimaryArtifactID, artifact.Artifact.ID, verification.Artifact.ID}
	for _, identity := range ids {
		imported = append(imported, identity.Target)
	}
	assertIsolated := func(phase string) {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select type, published_at is not null, published_destinations, attempt_count
			from events where id > $1 and (
				payload->>'id' = any($2::text[]) or payload->>'ask_id' = any($2::text[])
				or payload->>'result_id' = any($2::text[]) or payload->>'comment_id' = any($2::text[])
				or payload->>'artifact_id' = any($2::text[]) or payload->'artifact'->>'id' = any($2::text[])
				or artifact_id::text = any($2::text[]))
		`, before, imported)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := map[string]int{}
		for rows.Next() {
			var kind string
			var published bool
			var destinations []string
			var attempts int
			if err := rows.Scan(&kind, &published, &destinations, &attempts); err != nil {
				t.Fatal(err)
			}
			seen[kind]++
			if !published || len(destinations) != 0 || attempts != 0 {
				t.Errorf("%s: imported %s is dispatchable or was sent: published=%t destinations=%v attempts=%d", phase, kind, published, destinations, attempts)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"artifact.created", "ask.opened", "ask.answered", "artifact.approved", "comment.created", "result.recorded", "result.retracted"} {
			if seen[kind] == 0 {
				t.Errorf("%s: isolation proof did not exercise %s: %v", phase, kind, seen)
			}
		}
		var deliveries, fallbacks, recoveries, messageDeliveries int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from comment_deliveries where comment_id = $1::uuid),
			       (select count(*) from comment_fallback_copies where comment_id = $1::uuid),
			       (select count(*) from request_keys where recovery->>'comment_id' = $1::text),
			       (select count(*) from message_deliveries where message_id = $2::uuid)
		`, comment.Comment.ID, message.Message.ID).Scan(&deliveries, &fallbacks, &recoveries, &messageDeliveries); err != nil ||
			deliveries != 0 || fallbacks != 0 || recoveries != 0 || messageDeliveries != 0 {
			t.Fatalf("%s: historical obligations: comment deliveries=%d fallbacks=%d recoveries=%d message deliveries=%d (%v)", phase, deliveries, fallbacks, recoveries, messageDeliveries, err)
		}
	}
	assertIsolated("after import, completion and document/index reconciliation")
	ordinary := createThreadComment(t, handler, issue.Key, map[string]any{"body": "[@Planner](dispatch://agent/s1), this ordinary comment must deliver."}, "alice")
	ordinaryAttempts := settledCommentDeliveries(t, database, ordinary.ID)
	if len(ordinaryAttempts) != 1 || ordinaryAttempts[0].State != "sent" || len(sends()) != 1 {
		t.Fatalf("ordinary delivery control = %+v, sends %v", ordinaryAttempts, sends())
	}
	var ordinaryPending bool
	if err := database.Pool.QueryRow(t.Context(), `select published_at is null from events where type = 'comment.created' and payload->>'id' = $1`, ordinary.ID).Scan(&ordinaryPending); err != nil || !ordinaryPending {
		t.Fatalf("historical policy leaked to ordinary comment: pending=%t (%v)", ordinaryPending, err)
	}
	publisher := &recordingOutboxPublisher{}
	runOutboxUntilSettled(t, deps, publisher, issue.Key, comment.Comment.ID)
	if topics := publisher.topicsAbout(t, comment.Comment.ID); len(topics) != 0 {
		t.Fatalf("outbox sent historical comment to %v", topics)
	}
	if topics := publisher.topicsAbout(t, ordinary.ID); len(topics) == 0 {
		t.Fatal("ordinary outbox control published nothing")
	}
	if err := served.resumeOwedDeliveries(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopMentionSender(t, stop, served.mentions)
	assertIsolated("after outbox, mention sweep and sender drain")
	if len(sends()) != 1 {
		t.Fatalf("completion/drain sent historical work: %v", sends())
	}
}
