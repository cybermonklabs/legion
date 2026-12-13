package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var fixtureCommentPaths = []string{"/api/v1/comments/_test/import", "/api/v2/_test/comments/import"}

func fixtureCommentBody(issue, body string) fixtureCommentInput {
	source, target := uuid.NewString(), uuid.NewString()
	return fixtureCommentInput{
		Issue: &issue,
		Comment: fixtureCommentRecord{
			SourceID: source, ID: target, Author: fixtureBob, CreatedAt: importTime(4, 0),
			SourceBody: &body, SourceSHA256: fixtureDigest([]byte(body)),
		},
		IDs: []fixtureImportIdentity{{Kind: "comment", Source: source, Target: target}},
	}
}

// Control: mint an id in writeComment's fixture branch, or let queueCommentRow read its clock.
// The rejecting triggers observe the initial writes, so a later provenance/body patch cannot pass.
func TestFixtureCommentImportUsesChosenIdentityAuthorAndTimeBeforeItsFirstWrites(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureCommentPaths {
		for _, documentOwned := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s document=%t", path, documentOwned), func(t *testing.T) {
				handler, database, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Mapped comments", "The selected words stay put.\n")
				input := fixtureCommentBody(issue.Key, "The original comment body.")
				parentKind, parentID := "issue", issue.Key
				parentRef := "dispatch://" + issue.Key
				if documentOwned {
					document := createProjectDocument(t, handler, "COPY", "notes.md", "The selected words stay put.\n")
					input.Issue, input.Artifact = nil, &document.ID
					parentKind, parentID = "artifact", document.ID
					parentRef = "dispatch://COPY/artifact/" + document.Slug
				}
				author, err := json.Marshal(input.Comment.Author)
				if err != nil {
					t.Fatal(err)
				}
				seedExec(t, database, "the expected initial comment", `
					create table test_fixture_comment (id text, author jsonb, made_at timestamptz, body text, inserted integer default 0)
				`)
				seedExec(t, database, "the comment's expected provenance", `
					insert into test_fixture_comment (id, author, made_at, body) values ($1, $2, $3, $4)
				`, input.Comment.ID, author, input.Comment.CreatedAt, *input.Comment.SourceBody)
				seedExec(t, database, "rejecting first-insertion and later-patch triggers", `
					create function test_fixture_comment_node() returns trigger language plpgsql as $$
					declare wanted test_fixture_comment%rowtype;
					begin
					  select * into strict wanted from test_fixture_comment;
					  if new.kind = 'comment' then
					    if new.id <> wanted.id or new.made_by <> wanted.author or new.made_at <> wanted.made_at
					       or new.project_key <> 'COPY' or exists(select 1 from comments where id::text = wanted.id) then
					      raise exception 'wrong initial comment node provenance or order';
					    end if;
					    update test_fixture_comment set inserted = inserted + 1;
					  end if;
					  return new;
					end $$;
					create trigger test_fixture_comment_node after insert on graph_nodes
					  for each row execute function test_fixture_comment_node();
					create function test_fixture_comment_row() returns trigger language plpgsql as $$
					declare wanted test_fixture_comment%rowtype;
					begin
					  select * into strict wanted from test_fixture_comment;
					  if new.id::text <> wanted.id or new.author <> wanted.author or new.created_at <> wanted.made_at
					     or new.body <> wanted.body or not exists(select 1 from graph_nodes where kind = 'comment'
					       and id = wanted.id and made_by = wanted.author and made_at = wanted.made_at) then
					    raise exception 'wrong initial comment row identity, body, provenance or node order';
					  end if;
					  return new;
					end $$;
					create trigger zz_fixture_comment_row before insert or update of id, author, created_at, body on comments
					  for each row execute function test_fixture_comment_row()
				`)
				receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, path, input)
				comment := readThreadComment(t, handler, input.Comment.ID)
				if receipt.SourceID != input.Comment.SourceID || receipt.ID != input.Comment.ID || receipt.Comment.ID != comment.ID ||
					!slices.Equal(receipt.Created, []string{comment.ID}) || len(receipt.AllocatedNotCreated) != 0 ||
					receipt.SourceSHA256 != input.Comment.SourceSHA256 || receipt.StoredSHA256 != input.Comment.SourceSHA256 {
					t.Errorf("creation receipt = %+v, want the actual chosen identity and checked/stored digests", receipt)
				}
				if comment.ID != input.Comment.ID || !reflect.DeepEqual(comment.Author, input.Comment.Author) ||
					!comment.CreatedAt.Equal(input.Comment.CreatedAt) || comment.Body != *input.Comment.SourceBody ||
					deref(comment.IssueKey) != deref(input.Issue) || deref(comment.ArtifactID) != deref(input.Artifact) || comment.Resolved {
					t.Fatalf("consumer comment = %+v, want the mapped open creation with source provenance", comment)
				}
				node := readNode(t, handler, parentRef+"/comment/"+comment.ID)
				if !sameInstant(node.MadeAt, &input.Comment.CreatedAt) || !slices.Equal(actorNames(node.MadeBy), []string{"user:bob"}) ||
					node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID {
					t.Fatalf("consumer node facts = %s, want source provenance and %s %s", factsOf(node), parentKind, parentID)
				}
				created := commentCreatedEvent(t, database, comment.ID)
				requireObjectNode(t, database, "comment", comment.ID, "comment", "COPY", nil, created)
				for _, tuple := range tuplesTheWriteAppended(t, database, "comment", comment.ID) {
					if tuple.FromKind == "comment" && (!tuple.At.Equal(input.Comment.CreatedAt) || tuple.SourceEvent != created) {
						t.Errorf("tuple = %+v, want the historical creation time under its own event", tuple)
					}
				}
				var inserted int
				if err := database.Pool.QueryRow(t.Context(), `select inserted from test_fixture_comment`).Scan(&inserted); err != nil || inserted != 1 {
					t.Fatalf("initial chosen-node insertions = %d (%v), want one", inserted, err)
				}
			})
		}
	}
}

// Control: let an imported comment's reference insert use the transaction clock. Its historical
// citation would then resolve a suggestion recorded after the source comment. A historical
// message stays historical too, while an ordinary comment still acts on the suggestion now.
func TestFixtureCommentImportKeepsHistoricalCitationsBeforeLaterSuggestions(t *testing.T) {
	t.Parallel()
	for version, path := range fixtureCommentPaths {
		t.Run(path, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{
				testHooks: true, documentTestHooks: true, settle: time.Hour,
			})
			srv := directServer(deps)
			issue := createInteractionIssue(t, handler, "COPY", "Historical citations", "The spec.\n")
			target := createOutcomeIssue(t, handler, "COPY", "The cited destination")
			body := "See dispatch://" + target + "."
			comment := fixtureCommentBody(issue.Key, body)
			message := fixtureMessageBody(issue.Key, body)
			message.Message.CreatedAt = comment.Comment.CreatedAt.Add(time.Second)
			// The suggestion belongs to alice, not the copied author bob: an import's ordinary
			// comment.created event must not resolve it through the unrelated override rule.
			suggestedAt := seedOutcomeSuggestion(t, database, issue.Key, target, fixtureAlice)
			if !comment.Comment.CreatedAt.Before(suggestedAt) || !message.Message.CreatedAt.Before(suggestedAt) {
				t.Fatal("the imported citations must genuinely predate the suggestion")
			}
			requireFixtureItem[fixtureCommentReceipt](t, handler, path, comment)
			requireFixtureItem[fixtureMessageReceipt](t, handler, fixtureMessagePaths[version], message)
			if err := sweepSuggestionOutcomes(t, srv); err != nil {
				t.Fatalf("judge the historical citations: %v", err)
			}
			if outcome := readSuggestionOutcome(t, srv, issue.Key, target); outcome.Outcome != "ignored" {
				t.Fatalf("historical citation outcome = %+v, want ignored", outcome)
			}
			for _, item := range []struct {
				kind, id string
				at       time.Time
			}{
				{"comment", comment.Comment.ID, comment.Comment.CreatedAt},
				{"message", message.Message.ID, message.Message.CreatedAt},
			} {
				var referenceAt time.Time
				if err := database.Pool.QueryRow(t.Context(), `
					select created_at from refs
					 where from_kind = $1 and from_id = $2 and to_kind = 'issue' and to_id = $3
				`, item.kind, item.id, target).Scan(&referenceAt); err != nil {
					t.Fatalf("read the imported %s's reference time: %v", item.kind, err)
				}
				if !referenceAt.Equal(item.at) {
					t.Errorf("imported %s reference time = %s, want source time %s", item.kind, referenceAt, item.at)
				}
			}
			// Ordinary references use the transaction clock, not the comment row's later clock read.
			// Bound that clock by database readings before and after the request.
			var beforeOrdinary time.Time
			if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&beforeOrdinary); err != nil {
				t.Fatalf("read the ordinary write's lower clock bound: %v", err)
			}
			ordinary := createThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
			var referenceAt, afterOrdinary time.Time
			if err := database.Pool.QueryRow(t.Context(), `
				select created_at, clock_timestamp() from refs
				 where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2
			`, ordinary.ID, target).Scan(&referenceAt, &afterOrdinary); err != nil {
				t.Fatalf("read the ordinary comment's reference time: %v", err)
			}
			if referenceAt.Before(beforeOrdinary) || referenceAt.After(afterOrdinary) || !referenceAt.After(suggestedAt) {
				t.Fatalf("ordinary reference time = %s, want within request clock bounds [%s, %s] and after suggestion %s",
					referenceAt, beforeOrdinary, afterOrdinary, suggestedAt)
			}
			if err := sweepSuggestionOutcomes(t, srv); err != nil {
				t.Fatalf("judge the ordinary citation: %v", err)
			}
			if outcome := readSuggestionOutcome(t, srv, issue.Key, target); outcome.Outcome != "acted_on" ||
				outcome.Detail != "cited from a comment on the source" {
				t.Fatalf("ordinary citation outcome = %+v, want acted_on by its comment citation", outcome)
			}
		})
	}
}

// Control: use only already-created ids in DeriveFixtureItemBody, skip its source digest, or
// derive a document again after creating comments. The document is imported before its target.
func TestFixtureCommentImportConsumesTheWholeMapWithoutRewritingEarlierDocuments(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureCommentBody(issue.Key, "")
	futureSource, futureTarget, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
	input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "comment", Source: futureSource, Target: futureTarget})
	source := "A future reply dispatch://" + issue.Key + "/comment/" + futureSource + "#b-b1\r\n\r\nOutside dispatch://" + issue.Key + "/comment/" + outside + "."
	input.Comment.SourceBody, input.Comment.SourceSHA256 = &source, fixtureDigest([]byte(source))
	markdown := storedSource(t, handler, "# Earlier document\n\nSee dispatch://"+issue.Key+"/comment/"+input.Comment.SourceID+".\n")
	document := fixtureArtifact(issue.Key, "doc", "earlier.md", "earlier-md", selectedText(3, markdown, importTime(2, 0), fixtureAlice))
	document.IDs = input.IDs
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, document)
	before := documentVersions(t, handler, document.Artifact.ID)
	receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], input)
	wantBody := strings.ReplaceAll(strings.ReplaceAll(source, futureSource, futureTarget), "\r\n", "\n")
	if receipt.Comment.Body != wantBody || receipt.SourceSHA256 != fixtureDigest([]byte(source)) ||
		receipt.StoredSHA256 != fixtureDigest([]byte(wantBody)) || receipt.StoredSHA256 == receipt.SourceSHA256 ||
		len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside || len(receipt.Protected) != 0 ||
		!slices.Equal(receipt.AllocatedNotCreated, []string{futureTarget}) {
		t.Fatalf("whole-map receipt = %+v, want derived future reference, distinct digests and preserved unresolved reference", receipt)
	}
	future := fixtureCommentBody(issue.Key, "The target is created later at its preassigned id.")
	future.Comment.SourceID, future.Comment.ID, future.IDs = futureSource, futureTarget, input.IDs
	future.Comment.CreatedAt = importTime(4, 1)
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[1], future)
	if after := documentVersions(t, handler, document.Artifact.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("creating mapped comments rewrote earlier document versions from %+v to %+v", before, after)
	}
	requireVersionMarkdown(t, handler, document.Artifact.ID, 3, strings.ReplaceAll(markdown, input.Comment.SourceID, input.Comment.ID))
	links := graphEdges(t, handler, url.Values{"to": {"dispatch://" + issue.Key + "/comment/" + input.Comment.ID}, "kind": {"mentions"}})
	if len(links.Edges) == 0 {
		t.Fatal("the earlier document's reference does not resolve to the subsequently created comment")
	}
	blocks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+input.Comment.ID+"/blocks", nil, "alice")
	indexed := decodeBody[model.ItemBlocks](t, blocks)
	if blocks.Code != http.StatusOK || !indexed.Indexed || len(indexed.Blocks) != 2 {
		t.Fatalf("mapped comment blocks = %d %s, want the stored derived body indexed", blocks.Code, blocks.Body.String())
	}
	if got := readThreadComment(t, handler, input.Comment.ID).Body; got != wantBody {
		t.Fatalf("body readback = %q, want %q", got, wantBody)
	}
}

// Control: do not pass the chosen id to resolveAnchor/queueCommentRow, or omit the source
// dependency map/normalized-thread agreement. Source answers keeps the actual nested parent.
func TestFixtureCommentImportKeepsAnchorsNestedRepliesAndAskTurns(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Mapped threads", "The selected words stay put.\n")
	root := fixtureCommentBody(issue.Key, "The anchored root.")
	quote := "selected words"
	root.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: &quote}
	before := documentVersions(t, handler, issue.PrimaryArtifactID)
	rootReceipt := requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], root)
	anchor := readThreadComment(t, handler, root.Comment.ID).Anchor
	if anchor == nil || anchor.MarkID != root.Comment.ID || anchor.ArtifactID != issue.PrimaryArtifactID || anchor.Quote != quote || anchor.Orphaned {
		t.Fatalf("chosen comment anchor = %+v, want its chosen mark on the selected document", anchor)
	}
	if rootReceipt.Comment.Anchor == nil || rootReceipt.Comment.Anchor.MarkID != root.Comment.ID {
		t.Fatalf("creation receipt lost its chosen mark: %+v", rootReceipt)
	}
	if after := documentVersions(t, handler, issue.PrimaryArtifactID); !reflect.DeepEqual(after, before) {
		t.Fatalf("a comment quote changed document text/version history from %+v to %+v", before, after)
	}
	reply := fixtureCommentBody(issue.Key, "First reply.")
	reply.Comment.ReplyTo = &root.Comment.SourceID
	reply.IDs = append(reply.IDs, root.IDs...)
	reply.Comment.CreatedAt = importTime(4, 1)
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], reply)
	nested := fixtureCommentBody(issue.Key, "Nested reply.")
	nested.Comment.ReplyTo, nested.Comment.Answers = &root.Comment.SourceID, &reply.Comment.SourceID
	nested.IDs = append(nested.IDs, reply.IDs...)
	nested.Comment.CreatedAt = importTime(4, 2)
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[1], nested)
	read := readThreadComment(t, handler, nested.Comment.ID)
	if deref(read.ReplyTo) != root.Comment.ID || deref(read.Answers) != reply.Comment.ID || read.AskID != nil {
		t.Fatalf("nested consumer reply = %+v, want root %s and actual parent %s", read, root.Comment.ID, reply.Comment.ID)
	}
	askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
	sourceAsk := uuid.NewString()
	underAsk := fixtureCommentBody(issue.Key, "A historical progress note.")
	underAsk.Comment.Author = model.Actor{Kind: "session", ID: "fixture-source-session"}
	underAsk.Comment.AskID, underAsk.Comment.Turn = &sourceAsk, new("agent")
	underAsk.IDs = append(underAsk.IDs, fixtureImportIdentity{Kind: "ask", Source: sourceAsk, Target: askID})
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], underAsk)
	clarification := fixtureCommentBody(issue.Key, "Clarifying that progress note.")
	clarification.Comment.AskID, clarification.Comment.Answers = &sourceAsk, &underAsk.Comment.SourceID
	clarification.IDs = append(clarification.IDs, underAsk.IDs...)
	clarification.Comment.CreatedAt = importTime(4, 3)
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], clarification)
	read = readThreadComment(t, handler, clarification.Comment.ID)
	if deref(read.AskID) != askID || read.ReplyTo != nil || deref(read.Answers) != underAsk.Comment.ID || deref(read.Turn) != "agent" {
		t.Fatalf("ask reply consumer = %+v, want its mapped ask, actual parent and ordinary turn", read)
	}
	askRead := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	thread := decodeBody[struct {
		Replies []model.Comment `json:"replies"`
	}](t, askRead)
	if askRead.Code != http.StatusOK || len(thread.Replies) != 2 || thread.Replies[0].ID != underAsk.Comment.ID || thread.Replies[1].ID != clarification.Comment.ID {
		t.Fatalf("ask thread consumer = %d %s, want both chosen replies", askRead.Code, askRead.Body.String())
	}
	// A later explicit resolution is an ordinary act, separate from the source state import.
	resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.Comment.ID+"/resolve", map[string]any{}, "alice")
	if resolved.Code != http.StatusOK || !readThreadComment(t, handler, root.Comment.ID).Resolved {
		t.Fatalf("ordinary resolve of the imported root = %d %s", resolved.Code, resolved.Body.String())
	}
	if commentCreatedEvent(t, database, root.Comment.ID) == 0 {
		t.Fatal("the imported comment has no ordinary creation event")
	}
}

// Control: drop the source SHA comparison. Invalid ask-card text would then win over the
// digest refusal, or a valid body would reach reference derivation and creation.
func TestFixtureCommentImportChecksSourceBytesBeforeParsingOrWriting(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Source checks", "A selected quote.\n")
	for _, source := range []string{"A verified ordinary body.", ":::ask{#a1}\nUnverified ask words.\n:::\n"} {
		input := fixtureCommentBody(issue.Key, source)
		input.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("selected quote")}
		input.Comment.SourceSHA256 = strings.Repeat("0", 64)
		before := fixtureState(t, database)
		response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], input, "alice")
		expectRefusal(t, "source bytes", response, http.StatusBadRequest, apicode.ArtifactInput.Name(), "SHA-256")
		if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
			t.Fatalf("wrong digest changed facts from %v to %v", before, after)
		}
	}
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], fixtureCommentBody(issue.Key, "A verified ordinary body."))
}

// Control: remove the strict nested decoder, metadata validation or map agreement. None of these
// refusals may leave even a node, mark, reference index, event or pending delivery behind.
func TestFixtureCommentImportRefusesInvalidMetadataAndUnknownMembersAtomically(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Strict comment imports", "A selected quote.\n")
	for _, row := range []struct {
		name   string
		change func(map[string]any)
		code   apicode.Code
	}{
		{"chosen id", func(b map[string]any) { b["comment"].(map[string]any)["id"] = "bad" }, apicode.ArtifactInput},
		{"source author", func(b map[string]any) {
			b["comment"].(map[string]any)["author"] = map[string]any{"kind": "user", "id": " "}
		}, apicode.ArtifactInput},
		{"source author kind", func(b map[string]any) { b["comment"].(map[string]any)["author"].(map[string]any)["kind"] = "nobody" }, apicode.ArtifactInput},
		{"source time", func(b map[string]any) { delete(b["comment"].(map[string]any), "created_at") }, apicode.ArtifactInput},
		{"source body", func(b map[string]any) { delete(b["comment"].(map[string]any), "source_body") }, apicode.ArtifactInput},
		{"source digest", func(b map[string]any) { delete(b["comment"].(map[string]any), "source_sha256") }, apicode.ArtifactInput},
		{"map missing", func(b map[string]any) { b["ids"] = []any{} }, apicode.ArtifactInput},
		{"map mismatch", func(b map[string]any) { b["comment"].(map[string]any)["id"] = uuid.NewString() }, apicode.ArtifactInput},
		{"map repeated", func(b map[string]any) { b["ids"] = append(b["ids"].([]any), b["ids"].([]any)[0]) }, apicode.ArtifactInput},
		{"top target body", func(b map[string]any) { b["body"] = "Caller target text" }, apicode.InvalidJSON},
		{"nested target body", func(b map[string]any) { b["comment"].(map[string]any)["body"] = "Caller target text" }, apicode.InvalidJSON},
		{"nested actor", func(b map[string]any) { b["comment"].(map[string]any)["author"].(map[string]any)["unexpected"] = true }, apicode.InvalidJSON},
		{"nested map", func(b map[string]any) { b["ids"].([]any)[0].(map[string]any)["unexpected"] = true }, apicode.InvalidJSON},
		{"resolution type", func(b map[string]any) { b["comment"].(map[string]any)["resolved"] = "true" }, apicode.InvalidJSON},
		{"unresolved resolver", func(b map[string]any) { b["comment"].(map[string]any)["resolved_by"] = fixtureAlice }, apicode.ArtifactInput},
		{"unresolved time", func(b map[string]any) { b["comment"].(map[string]any)["resolved_at"] = importTime(5, 0) }, apicode.ArtifactInput},
		{"resolver kind", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_by"] = true, map[string]any{"kind": "nobody", "id": "resolver"}
		}, apicode.ArtifactInput},
		{"resolver id", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_by"] = true, map[string]any{"kind": "user", "id": " "}
		}, apicode.ArtifactInput},
		{"nested resolver", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_by"] = true, map[string]any{"kind": "user", "id": "resolver", "quiet": true}
		}, apicode.InvalidJSON},
		{"resolution before creation", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_at"] = true, importTime(3, 0)
		}, apicode.ArtifactInput},
		{"resolution submicrosecond", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_at"] = true, importTime(5, 0).Add(time.Nanosecond)
		}, apicode.ArtifactInput},
		{"resolution zero time", func(b map[string]any) {
			row := b["comment"].(map[string]any)
			row["resolved"], row["resolved_at"] = true, time.Time{}
		}, apicode.ArtifactInput},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := fixtureCommentBody(issue.Key, "Strict source text.")
			wire, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(wire, &body); err != nil {
				t.Fatal(err)
			}
			row.change(body)
			before := fixtureState(t, database)
			response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], body, "alice")
			requireRefused(t, response, http.StatusBadRequest, row.code.Name())
			if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("invalid metadata changed facts from %v to %v", before, after)
			}
		})
	}
}

// Control: skip fixture.validate or normalizeCommentThreadTarget's owner check. The occupied
// record remains byte-for-byte the same; a second source cannot consume its mapped target.
func TestFixtureCommentImportRefusesCollisionsOwnersAndThreadMismatches(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Comment boundaries", "A selected quote.\n")
	other := decodeBody[model.Issue](t, created(t, "create the other owner", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": "COPY", "title": "The other comment owner"}, "alice")))
	root := fixtureCommentBody(issue.Key, "The first mapped root.")
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], root)
	original := readThreadComment(t, handler, root.Comment.ID)
	collision := fixtureCommentBody(other.Key, "A different source must not overwrite the target.")
	collision.Comment.ID, collision.IDs[0].Target = root.Comment.ID, root.Comment.ID
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], collision, http.StatusBadRequest, apicode.ArtifactInput)
	if read := readThreadComment(t, handler, root.Comment.ID); !reflect.DeepEqual(read, original) {
		t.Fatalf("collision changed the occupied comment from %+v to %+v", original, read)
	}
	cross := fixtureCommentBody(other.Key, "Cross-owner reply.")
	cross.Comment.ReplyTo = &root.Comment.SourceID
	cross.IDs = append(cross.IDs, root.IDs...)
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], cross, http.StatusBadRequest, apicode.InvalidComment)
	missing := fixtureCommentBody(issue.Key, "A mapped dependency not yet created.")
	missingSource := uuid.NewString()
	missing.Comment.ReplyTo = &missingSource
	missing.IDs = append(missing.IDs, fixtureImportIdentity{Kind: "comment", Source: missingSource, Target: uuid.NewString()})
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], missing, http.StatusBadRequest, apicode.InvalidComment)
	another := fixtureCommentBody(issue.Key, "An unrelated root in the same owner.")
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], another)
	mismatch := fixtureCommentBody(issue.Key, "Its answers field names a different thread.")
	mismatch.Comment.ReplyTo, mismatch.Comment.Answers = &root.Comment.SourceID, &another.Comment.SourceID
	mismatch.IDs = append(mismatch.IDs, root.IDs...)
	mismatch.IDs = append(mismatch.IDs, another.IDs...)
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], mismatch, http.StatusBadRequest, apicode.ArtifactInput)
	wrongOwner := fixtureCommentBody(issue.Key, "Both owner fields.")
	wrongOwner.Artifact = &issue.PrimaryArtifactID
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], wrongOwner, http.StatusBadRequest, apicode.ArtifactInput)
	wrongAnchor := fixtureCommentBody(issue.Key, "Wrong anchor owner.")
	wrongAnchor.Comment.Anchor = &model.AnchorInput{Artifact: other.PrimaryArtifactID, Quote: new("quote")}
	before := fixtureState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], wrongAnchor, "alice")
	if response.Code < 400 || response.Code >= 500 {
		t.Fatalf("cross-owner anchor = %d %s, want a client refusal", response.Code, response.Body.String())
	}
	if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("cross-owner anchor changed facts from %v to %v", before, after)
	}
}

// Control: remove TestHook, RequireTestHooks or the authentication check. Invalid JSON must not
// win over any of these guards, and historical author metadata authorizes nobody.
func TestFixtureCommentImportKeepsBothHookGuardsAndAuthenticationBeforeDecoding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                           string
		global, service, authenticated bool
		status                         int
		code                           string
	}{
		{"global off", false, true, true, http.StatusNotFound, ""},
		{"service off", true, false, true, http.StatusNotFound, apicode.TestHooksOff.Name()},
		{"unauthenticated", true, true, false, http.StatusUnauthorized, apicode.NoIdentity.Name()},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: row.global, documentTestHooks: row.service, settle: time.Hour})
			before := fixtureState(t, database)
			for _, path := range fixtureCommentPaths {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				if row.authenticated {
					request.Header.Set("X-Dispatch-User", "alice")
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != row.status || row.code != "" && !strings.Contains(response.Body.String(), row.code) ||
					row.code == "" && strings.Contains(response.Body.String(), apicode.TestHooksOff.Name()) {
					t.Fatalf("guard at %s = %d %s, want %d %s", path, response.Code, response.Body.String(), row.status, row.code)
				}
			}
			if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("guard refusal changed facts from %v to %v", before, after)
			}
		})
	}
}

// Control: commit any part of the mapped write before its ledger commits. The seam fails after
// node, row, mark, references and events have all been queued and run, inside the real route.
func TestFixtureCommentImportRollsBackAllFactsOnCommitFailure(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureCommentPaths {
		t.Run(path, func(t *testing.T) {
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, documentTestHooks: true, settle: time.Hour})
			issue := createInteractionIssue(t, handler, "COPY", "Atomic mapped creation", "A selected quote.\n")
			input := fixtureCommentBody(issue.Key, "This transaction is refused after its writes.")
			input.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("selected quote")}
			input.Comment.Resolved, input.Comment.ResolvedBy, input.Comment.ResolvedAt = true, &fixtureAlice, new(importTime(5, 0))
			served.beforeCommentCommit = func(_ context.Context, events []model.Event) error {
				seen := false
				for _, event := range events {
					if payload, ok := event.Payload.(model.CommentEventPayload); ok && payload.ID == input.Comment.ID {
						seen = true
						requireFixtureCommentResolution(t, payload.Comment, input.Comment)
						if !event.SkipPublication {
							t.Error("the uncommitted resolved fixture event is dispatchable")
						}
					}
				}
				if !seen {
					t.Error("the rollback control reached no resolved historical creation event")
				}
				return errors.New("fixture rollback control")
			}
			before := fixtureState(t, database)
			response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("injected rollback = %d %s, want 500", response.Code, response.Body.String())
			}
			if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("rollback left facts: before %v after %v", before, after)
			}
			served.beforeCommentCommit = nil
			receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, path, input)
			requireFixtureCommentResolution(t, receipt.Comment, input.Comment)
			requireFixtureCommentResolution(t, readThreadComment(t, handler, input.Comment.ID), input.Comment)
		})
	}
}

// Control: use fixture metadata on the ordinary nil branch, or add an id/creation override to
// commentInput. Both ordinary versions still generate identities and use the caller and clock.
func TestFixtureCommentImportLeavesOrdinaryCreationUnchanged(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Ordinary comments stay ordinary", "A spec.\n")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/issues/" + issue.Key + "/comments"
		before := time.Now().UTC()
		response := pressedAs(t, handler, http.MethodPost, path, map[string]any{"body": "Ordinary\r\ntext."}, "alice", nil, uuid.NewString())
		if response.Code != http.StatusCreated {
			t.Fatalf("ordinary create = %d %s", response.Code, response.Body.String())
		}
		comment := decodeBody[model.Comment](t, response)
		read := readThreadComment(t, handler, comment.ID)
		if _, err := uuid.Parse(read.ID); err != nil || !read.Author.SameAs(fixtureAlice) || read.CreatedAt.Before(before) || read.Body != "Ordinary\ntext." {
			t.Fatalf("ordinary consumer comment = %+v (%v), want generated identity, caller and current clock", read, err)
		}
		fixture := fixtureCommentBody(issue.Key, "Ordinary input cannot choose fixture provenance.")
		overrides := map[string]any{
			"body": *fixture.Comment.SourceBody, "id": fixture.Comment.ID, "fixture_id": fixture.Comment.ID,
			"created_at": fixture.Comment.CreatedAt, "author": fixture.Comment.Author,
		}
		written := pressedAs(t, handler, http.MethodPost, path, overrides, "alice", nil, uuid.NewString())
		if written.Code != http.StatusCreated {
			t.Fatalf("ordinary create with ignored unknown metadata = %d %s", written.Code, written.Body.String())
		}
		ordinary := readThreadComment(t, handler, decodeBody[model.Comment](t, written).ID)
		if ordinary.ID == fixture.Comment.ID || !ordinary.Author.SameAs(fixtureAlice) ||
			ordinary.CreatedAt.Before(before) || ordinary.Body != *fixture.Comment.SourceBody {
			t.Fatalf("ordinary creation took fixture-only provenance: %+v", ordinary)
		}
	}
}

// Control: let the graph upsert reuse a retained node, or skip OrdersAt for a fresh mapped id.
func TestFixtureCommentImportRefusesRetainedNodesAndUnorderableClocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Retained comment identities", "A spec.\n")
	nodeCollision := fixtureCommentBody(issue.Key, "The source cannot replace retained provenance.")
	seedExec(t, database, "a retained comment node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('comment', $1, 'comment', 'project', 'gone', '{}', $2,
		        '{"kind":"user","id":"alice"}', 0, 'COPY')
	`, nodeCollision.Comment.ID, importTime(2, 0))
	original, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, "comment", nodeCollision.Comment.ID)
	if err != nil || !found {
		t.Fatalf("read retained node: found=%t err=%v", found, err)
	}
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], nodeCollision, http.StatusBadRequest, apicode.ArtifactInput)
	after, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, "comment", nodeCollision.Comment.ID)
	if err != nil || !found || !reflect.DeepEqual(after, original) {
		t.Fatalf("retained node changed: before %+v after %+v (%v)", original, after, err)
	}
	clock := fixtureCommentBody(issue.Key, "The source predates a retained statement.")
	seedExec(t, database, "a retained comment statement without a node", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('comment', $1, 'state', 'value', 'gone', $2, '{"kind":"user","id":"alice"}', 0, true)
	`, clock.Comment.ID, importTime(5, 0))
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], clock, http.StatusBadRequest, apicode.ArtifactInput)
	clock.Comment.CreatedAt = importTime(6, 0)
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], clock)
}

// Control: parse an absent document as empty live text, or read the owner's document body for an
// unanchored comment. Ordinary owner/anchor rules distinguish the two paths.
func TestFixtureCommentImportNeverTreatsAnUnselectedDocumentBodyAsEmpty(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureArtifact(issue.Key, "doc", "omitted.md", "omitted-md", unselectedText(1, 80, importTime(2, 0), fixtureAlice))
	document.Issue, document.Project = nil, &issue.Project
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, document)
	input := fixtureCommentBody(issue.Key, "A comment can exist without reading the unselected document.")
	input.Issue, input.Artifact = nil, &document.Artifact.ID
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], input)
	anchored := fixtureCommentBody(issue.Key, "An anchor cannot substitute an empty document.")
	anchored.Issue, anchored.Artifact = nil, &document.Artifact.ID
	anchored.Comment.Anchor = &model.AnchorInput{Artifact: document.Artifact.ID, Quote: new("source words")}
	before := fixtureState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], anchored, "alice")
	requireRefused(t, response, http.StatusConflict, apicode.DocumentBodyAbsent.Name())
	if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("an absent-body anchor changed facts from %v to %v", before, after)
	}
	requireVersionRefused(t, handler, document.Artifact.ID, 1, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
}

// Control: rewrite replacements a second time, restrict the map to comments, or require targets
// to have been created. No ask wording is protected in an item body.
func TestFixtureCommentImportDerivesAllReferenceKindsOnceFromTheWholeMap(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureCommentBody(issue.Key, "")
	first, second, secondCopy := uuid.NewString(), uuid.NewString(), uuid.NewString()
	ask, askCopy, message, messageCopy := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	input.IDs = append(input.IDs,
		fixtureImportIdentity{Kind: "comment", Source: first, Target: second},
		fixtureImportIdentity{Kind: "comment", Source: second, Target: secondCopy},
		fixtureImportIdentity{Kind: "ask", Source: ask, Target: askCopy},
		fixtureImportIdentity{Kind: "message", Source: message, Target: messageCopy},
	)
	source := fmt.Sprintf("dispatch://%s/comment/%s dispatch://%s/comment/%s dispatch://%s/ask/%s dispatch://%s/message/%s#b-b1",
		issue.Key, first, issue.Key, second, issue.Key, ask, issue.Key, message)
	input.Comment.SourceBody, input.Comment.SourceSHA256 = &source, fixtureDigest([]byte(source))
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], input)
	want := fmt.Sprintf("dispatch://%s/comment/%s dispatch://%s/comment/%s dispatch://%s/ask/%s dispatch://%s/message/%s#b-b1",
		issue.Key, second, issue.Key, secondCopy, issue.Key, askCopy, issue.Key, messageCopy)
	if read := readThreadComment(t, handler, input.Comment.ID); read.Body != want {
		t.Fatalf("one-pass whole-map consumer body = %q, want %q", read.Body, want)
	}
}

// Historical comments keep their event, source author and derived target/default mode, but create
// no live mention attempt. Ordinary mention delivery has an independent control below.
// Control: let a fixture resolve or enqueue mentions, or omit its batch's historical event policy.
func TestFixtureCommentImportRetainsHistoryWithoutMentionDelivery(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, testHooks: true, documentTestHooks: true, settle: time.Hour,
	})
	issue := createInteractionIssue(t, handler, "COPY", "Mapped mention semantics", "A spec.\n")
	input := fixtureCommentBody(issue.Key, "[@Planner](dispatch://agent/s1) please read this copied comment.")
	wrong := input
	wrong.Comment.SourceSHA256 = strings.Repeat("0", 64)
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], wrong, http.StatusBadRequest, apicode.ArtifactInput)
	if len(sends()) != 0 {
		t.Fatal("a wrong-digest comment reached the listener")
	}
	receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], input)
	if len(receipt.Comment.Mentions) != 1 || receipt.Comment.Mentions[0].Target != "session:s1" ||
		receipt.Comment.Mentions[0].Delivery != "steer" || receipt.Comment.Mentions[0].SessionID != nil ||
		len(receipt.Comment.Deliveries) != 0 {
		t.Fatalf("historical mention receipt = %+v, want target/default mode without a fabricated resolution or attempt", receipt.Comment)
	}
	var attempts int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from comment_deliveries where comment_id = $1::uuid`, input.Comment.ID).Scan(&attempts); err != nil || attempts != 0 || len(sends()) != 0 {
		t.Fatalf("historical mention attempts=%d (%v), sends=%v, want none", attempts, err, sends())
	}
	requireFixtureEventsPublished(t, database, input.Comment.ID, 1)
	if actor := latestEventActor(t, database, issue.Key, "comment.created"); !actor.SameAs(input.Comment.Author) {
		t.Fatalf("mapped creation event actor = %+v, want source author %+v", actor, input.Comment.Author)
	}
}

// Control: discard the historical comment.created row or its derived comment_mentions facts.
// An explicit delivery must be able to create the first real attempt later, on a fresh request.
func TestFixtureCommentImportAllowsLaterExplicitDelivery(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database, deps := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, testHooks: true, documentTestHooks: true, settle: time.Hour,
	})
	issue := createInteractionIssue(t, handler, "COPY", "Explicit historical delivery", "A spec.\n")
	input := fixtureCommentBody(issue.Key, "[@Planner](dispatch://agent/s1) please read the source record.")
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], input)
	if len(sends()) != 0 {
		t.Fatalf("import sent a historical comment: %v", sends())
	}
	runOutboxBeside(t, deps, acceptingPublisher{})
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+input.Comment.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("explicit historical delivery: %d %s", response.Code, response.Body.String())
	}
	attempts := settledCommentDeliveries(t, database, input.Comment.ID)
	if len(attempts) != 1 || attempts[0].Attempt != 1 || attempts[0].State != "sent" || len(sends()) != 1 {
		t.Fatalf("explicit delivery = %+v, sends=%v, want one real first attempt", attempts, sends())
	}
}

// Control: key the hook through the ordinary comment replayer, which answers a comment rather
// than this hook's receipt, or create another row on a repeat.
func TestFixtureCommentImportKeepsItsReceiptOnAKeyedRepeat(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	for _, path := range fixtureCommentPaths {
		input := fixtureCommentBody(issue.Key, "A keyed mapped creation.")
		key := uuid.NewString()
		first := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		repeated := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		if first.Code != http.StatusCreated || repeated.Code != http.StatusCreated || first.Body.String() != repeated.Body.String() {
			t.Fatalf("keyed receipt at %s: first %d %s, repeat %d %s", path, first.Code, first.Body.String(), repeated.Code, repeated.Body.String())
		}
		receipt := decodeBody[fixtureCommentReceipt](t, repeated)
		if receipt.ID != input.Comment.ID || receipt.SourceID != input.Comment.SourceID ||
			readThreadComment(t, handler, input.Comment.ID).Body != *input.Comment.SourceBody {
			t.Fatalf("keyed repeat lost its mapped receipt or stored comment: %+v", receipt)
		}
		var creations int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from events where type = 'comment.created' and payload->>'id' = $1
		`, input.Comment.ID).Scan(&creations); err != nil || creations != 1 {
			t.Fatalf("keyed creation events = %d (%v), want one", creations, err)
		}
	}
}

// Control: accept duplicate targets, drop kind validation or skip the copied ask's owner check.
func TestFixtureCommentImportRefusesAmbiguousMapsAndCrossOwnerAsks(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Map and ask boundaries", "A spec.\n")
	repeated := fixtureCommentBody(issue.Key, "Two sources cannot own one target.")
	repeated.IDs = append(repeated.IDs, fixtureImportIdentity{Kind: "comment", Source: uuid.NewString(), Target: repeated.Comment.ID})
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], repeated, http.StatusBadRequest, apicode.ArtifactInput)
	unknown := fixtureCommentBody(issue.Key, "A map cannot invent another item kind.")
	unknown.IDs = append(unknown.IDs, fixtureImportIdentity{Kind: "question", Source: uuid.NewString(), Target: uuid.NewString()})
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], unknown, http.StatusBadRequest, apicode.ArtifactInput)
	other := decodeBody[model.Issue](t, created(t, "create the ask's owner", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": "COPY", "title": "The other ask owner"}, "alice")))
	ask := createIssueAsk(t, handler, other.Key, "Which scope?")
	sourceAsk := uuid.NewString()
	cross := fixtureCommentBody(issue.Key, "An ask from another owner.")
	cross.Comment.AskID = &sourceAsk
	cross.IDs = append(cross.IDs, fixtureImportIdentity{Kind: "ask", Source: sourceAsk, Target: ask})
	requireFixtureRefusal(t, handler, database, fixtureCommentPaths[0], cross, http.StatusBadRequest, apicode.InvalidComment)
}

// A mark-id anchor on an imported document whose current body was not selected is refused as an
// absent body, not as a missing mark or a document outside the schema, and commits no comment,
// mark, version or event. The same unknown mark on a selected body keeps the ordinary
// missing-mark answer (the paired case).
// Control: remove VerifyMark's requireMarkableBody call (the absent document answers DOC_SCHEMA).
func TestFixtureCommentImportRefusesAMarkIDAnchorOnAnUnselectedDocumentBody(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	for _, row := range []struct {
		name     string
		versions []fixtureImportVersion
		status   int
		code     apicode.Code
	}{
		{"unselected current body", []fixtureImportVersion{unselectedText(1, 80, importTime(2, 0), fixtureAlice)},
			http.StatusConflict, apicode.DocumentBodyAbsent},
		{"selected current body", []fixtureImportVersion{selectedText(1, storedSource(t, handler, "The selected words stay put.\n"), importTime(2, 0), fixtureAlice)},
			http.StatusConflict, apicode.AnchorMissing},
	} {
		t.Run(row.name, func(t *testing.T) {
			slug := strings.ReplaceAll(row.name, " ", "-") + "-md"
			document := fixtureArtifact(issue.Key, "doc", slug+".md", slug, row.versions...)
			document.Issue, document.Project = nil, &issue.Project
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, document)
			anchored := fixtureCommentBody(issue.Key, "A mark-id anchor names no text the copy holds.")
			anchored.Issue, anchored.Artifact = nil, &document.Artifact.ID
			anchored.Comment.Anchor = &model.AnchorInput{Artifact: document.Artifact.ID, MarkID: new("m-not-in-the-copy")}
			before := fixtureState(t, database)
			response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], anchored, "alice")
			requireRefused(t, response, row.status, row.code.Name())
			if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused mark-id anchor changed facts from %v to %v", before, after)
			}
		})
	}
}

// Control: update handed_back_reply_id before the comment row, omit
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

func requireFixtureCommentResolution(t *testing.T, got model.Comment, source fixtureCommentRecord) {
	t.Helper()
	if got.Resolved != source.Resolved || !reflect.DeepEqual(got.ResolvedBy, source.ResolvedBy) ||
		deref(got.ResolvedAt) != deref(timestampPtr(source.ResolvedAt)) ||
		(got.ResolvedAt == nil) != (source.ResolvedAt == nil) {
		t.Fatalf("resolution = resolved:%t by:%+v at:%v, want source resolved:%t by:%+v at:%v",
			got.Resolved, got.ResolvedBy, got.ResolvedAt, source.Resolved, source.ResolvedBy, source.ResolvedAt)
	}
}

// Controls: omit the shared queued resolution mutation, fill missing metadata from the caller
// or clock, publish historical events, or create a version while projecting the resolved mark.
func TestFixtureCommentImportPreservesResolutionStateAndNullableMetadata(t *testing.T) {
	t.Parallel()
	resolver := model.Actor{Kind: "user", ID: "historical-resolver", Proven: true,
		Act: &model.ActorAct{Session: "historical-resolving-session", SessionProven: true}}
	at := importTime(5, 17)
	for _, path := range fixtureCommentPaths {
		for _, state := range []struct {
			name     string
			resolved bool
			by       *model.Actor
			at       *time.Time
		}{
			{"open", false, nil, nil},
			{"resolved", true, &resolver, &at},
			{"no metadata", true, nil, nil},
			{"only resolver", true, &resolver, nil},
			{"only time", true, nil, &at},
		} {
			t.Run(path+"/"+state.name, func(t *testing.T) {
				handler, database, documents := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Historical comment resolution", "A selected quote.\n")
				input := fixtureCommentBody(issue.Key, "The resolved source record.")
				input.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("selected quote")}
				input.Comment.Resolved, input.Comment.ResolvedBy, input.Comment.ResolvedAt = state.resolved, state.by, state.at
				before := documentVersions(t, handler, issue.PrimaryArtifactID)
				eventClock := databaseNow(t, database.Pool)
				receipt := requireFixtureItem[fixtureCommentReceipt](t, handler, path, input)
				requireFixtureCommentResolution(t, receipt.Comment, input.Comment)
				requireFixtureCommentResolution(t, readThreadComment(t, handler, input.Comment.ID), input.Comment)
				if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, input.Comment.ID); projection["resolved"] != state.resolved {
					t.Fatalf("imported mark resolution=%v, want source %t", projection["resolved"], state.resolved)
				}
				var nullBy, nullAt bool
				if err := database.Pool.QueryRow(t.Context(), `
					select resolved_by is null, resolved_at is null from comments where id = $1::uuid
				`, input.Comment.ID).Scan(&nullBy, &nullAt); err != nil ||
					nullBy != (state.by == nil) || nullAt != (state.at == nil) {
					t.Fatalf("SQL NULL resolution metadata = %t/%t (%v), want %t/%t", nullBy, nullAt, err, state.by == nil, state.at == nil)
				}
				var payloadJSON []byte
				var loggedAt time.Time
				if err := database.Pool.QueryRow(t.Context(), `
					select payload, created_at from events where type = 'comment.created' and payload->>'id' = $1
				`, input.Comment.ID).Scan(&payloadJSON, &loggedAt); err != nil {
					t.Fatal(err)
				}
				var payload model.CommentEventPayload
				if err := json.Unmarshal(payloadJSON, &payload); err != nil {
					t.Fatal(err)
				}
				requireFixtureCommentResolution(t, payload.Comment, input.Comment)
				if !payload.CreatedAt.Equal(input.Comment.CreatedAt) || loggedAt.Before(eventClock) {
					t.Fatalf("source creation=%s event clock=%s, want source %s and a local event since %s",
						payload.CreatedAt, loggedAt, input.Comment.CreatedAt, eventClock)
				}
				requireFixtureEventsPublished(t, database, input.Comment.ID, 1)
				forceFixtureSettlement(t, database, documents, issue.Key, issue.PrimaryArtifactID)
				requireFixtureCommentResolution(t, readThreadComment(t, handler, input.Comment.ID), input.Comment)
				if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, input.Comment.ID); projection["resolved"] != state.resolved {
					t.Fatalf("settled mark resolution=%v, want source %t", projection["resolved"], state.resolved)
				}
				if after := documentVersions(t, handler, issue.PrimaryArtifactID); !reflect.DeepEqual(after, before) {
					t.Fatalf("resolution import/settlement added a version: before=%+v after=%+v", before, after)
				}
			})
		}
	}
}

// Controls: replay an imported reply as an ordinary new reply, or stop ordinary replies from
// reopening their root. No follow-up resolve may be needed to restore the source root's state.
func TestFixtureCommentImportKeepsResolvedRootsWhenImportingHistoricalReplies(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureCommentPaths {
		t.Run(path, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createInteractionIssue(t, handler, "COPY", "Historical resolved thread", "A selected quote.\n")
			root := fixtureCommentBody(issue.Key, "The source's resolved root.")
			root.Comment.Resolved, root.Comment.ResolvedBy, root.Comment.ResolvedAt = true, &fixtureAlice, new(importTime(5, 0))
			root.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("selected quote")}
			requireFixtureItem[fixtureCommentReceipt](t, handler, path, root)
			reply := fixtureCommentBody(issue.Key, "The source's earlier reply.")
			reply.Comment.ReplyTo, reply.Comment.Answers = &root.Comment.SourceID, &root.Comment.SourceID
			reply.Comment.CreatedAt = importTime(4, 1)
			reply.IDs = append(reply.IDs, root.IDs...)
			requireFixtureItem[fixtureCommentReceipt](t, handler, path, reply)
			requireFixtureCommentResolution(t, readThreadComment(t, handler, root.Comment.ID), root.Comment)
			if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, root.Comment.ID); projection["resolved"] != true {
				t.Fatalf("historical reply reopened its source root's mark: %+v", projection)
			}
			requireFixtureEventsPublished(t, database, root.Comment.ID, 1)
			createThreadComment(t, handler, issue.Key, map[string]any{
				"body": "A later explicit ordinary reply.", "reply_to": root.Comment.ID,
			}, "alice")
			root.Comment.Resolved, root.Comment.ResolvedBy, root.Comment.ResolvedAt = false, nil, nil
			requireFixtureCommentResolution(t, readThreadComment(t, handler, root.Comment.ID), root.Comment)
			if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, root.Comment.ID); projection["resolved"] != false {
				t.Fatalf("ordinary reply did not reopen the imported root's mark: %+v", projection)
			}
			if actor := latestEventActor(t, database, issue.Key, "comment.reopened"); !actor.SameAs(fixtureAlice) {
				t.Fatalf("ordinary reopen actor = %+v, want the explicit replier", actor)
			}
		})
	}
}

// An import is historical, but a later explicit resolution is an authorized ordinary act.
// Control: leak the historical policy into it, retain source resolver/time instead of the new
// act, or remove ordinary routing to the retained source thread author.
func TestFixtureCommentImportAllowsLaterExplicitResolution(t *testing.T) {
	t.Parallel()
	for index, path := range fixtureCommentPaths {
		t.Run(path, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{
				testHooks: true, documentTestHooks: true, settle: time.Hour,
			})
			issue := createInteractionIssue(t, handler, "COPY", "Explicit later resolution", "A selected quote.\n")
			input := fixtureCommentBody(issue.Key, "A historically resolved source thread.")
			input.Comment.Author = model.Actor{Kind: "session", ID: "s1"}
			input.Comment.Resolved = true
			input.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("selected quote")}
			requireFixtureItem[fixtureCommentReceipt](t, handler, path, input)
			requireFixtureEventsPublished(t, database, input.Comment.ID, 1)
			clock := databaseNow(t, database.Pool)
			method, ordinaryPath := http.MethodPost, "/api/v1/comments/"+input.Comment.ID+"/resolve"
			body := map[string]any{}
			if index == 1 {
				method, ordinaryPath = http.MethodPut, "/api/v2/comments/"+input.Comment.ID+"/state"
				body["state"] = "resolved"
			}
			response := dispatchRequest(t, handler, method, ordinaryPath, body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("explicit ordinary resolution: %d %s", response.Code, response.Body.String())
			}
			stored := readThreadComment(t, handler, input.Comment.ID)
			if !stored.Resolved || stored.ResolvedBy == nil || !stored.ResolvedBy.SameAs(fixtureAlice) || stored.ResolvedAt == nil {
				t.Fatalf("explicit resolution lost its actor/time: %+v", stored)
			}
			at, err := time.Parse(time.RFC3339Nano, *stored.ResolvedAt)
			if err != nil || at.Before(clock) || at.After(databaseNow(t, database.Pool)) {
				t.Fatalf("explicit resolved_at=%v (%v), want the new transaction clock since %s", stored.ResolvedAt, err, clock)
			}
			var pending bool
			if err := database.Pool.QueryRow(t.Context(), `
				select published_at is null from events where type = 'comment.resolved' and payload->>'id' = $1
			`, input.Comment.ID).Scan(&pending); err != nil || !pending {
				t.Fatalf("explicit resolution event pending=%t (%v), want ordinary outbox admission", pending, err)
			}
			if actor := latestEventActor(t, database, issue.Key, "comment.resolved"); !actor.SameAs(fixtureAlice) {
				t.Fatalf("explicit resolution event actor=%+v, want its authorized caller", actor)
			}
			publisher := &recordingOutboxPublisher{}
			runOutboxUntilSettled(t, deps, publisher, issue.Key, input.Comment.ID)
			if topics := publisher.topicsAbout(t, input.Comment.ID); !slices.Contains(topics, contracts.LegacyAgentSubject("s1")) {
				t.Fatalf("explicit resolution topics=%v, want the retained historical author s1", topics)
			}
		})
	}
}
