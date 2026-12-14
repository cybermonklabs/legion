package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const fixtureSourceOrigin = "https://source.example"

func fixtureReplyWire(t *testing.T, value any) map[string]any {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

// fixtureQuotedPair imports a parent of kind ("comment" or "message") with body, and answers a
// wire request for a reply to it, with the parent's source id; the caller adds reply_block.
func fixtureQuotedPair(t *testing.T, handler http.Handler, issue, kind, body string) (map[string]any, string, string) {
	t.Helper()
	if kind == "comment" {
		parent := fixtureCommentBody(issue, body)
		requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[0], parent)
		reply := fixtureCommentBody(issue, "A historical reply.")
		reply.Comment.ReplyTo, reply.Comment.Answers = &parent.Comment.SourceID, &parent.Comment.SourceID
		reply.Comment.CreatedAt = importTime(5, 0)
		reply.IDs = append(reply.IDs, parent.IDs...)
		return fixtureReplyWire(t, reply), parent.Comment.SourceID, reply.Comment.ID
	}
	parent := fixtureMessageBody(issue, body)
	requireFixtureItem[fixtureMessageReceipt](t, handler, fixtureMessagePaths[0], parent)
	reply := fixtureMessageReply(parent, "A historical reply.", importTime(5, 0))
	return fixtureReplyWire(t, reply), parent.Message.SourceID, reply.Message.ID
}

func fixtureReplyBlockOf(kind, parentSource, blockID, excerpt string) map[string]any {
	return map[string]any{"node": kind + "/" + parentSource + "#" + blockID, "block_id": blockID, "text": excerpt, "removed": false}
}

// requireReplyBlockMapping holds a fixture reply's receipt to the source and copy block ids it
// returns, and the ordinary reply read to the copy's block.
func requireReplyBlockMapping(t *testing.T, handler http.Handler, kind, replyID string, response []byte, source, copied, excerpt string) {
	t.Helper()
	var receipt struct {
		Mapping *fixtureBlockMapping `json:"reply_block_mapping"`
	}
	if err := json.Unmarshal(response, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Mapping == nil || *receipt.Mapping != (fixtureBlockMapping{Source: source, Copy: copied}) {
		t.Fatalf("reply_block_mapping = %+v, want %s -> %s", receipt.Mapping, source, copied)
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+replyID, nil, "alice")
	blocks := replyBlocksIn(t, "the ordinary reply read", read.Body.Bytes(), replyID)
	if len(blocks) == 0 || blocks[0]["block_id"] != copied || blocks[0]["text"] != excerpt {
		t.Fatalf("reply blocks = %v, want %s holding %q", blocks, copied, excerpt)
	}
}

// A reply whose quoted block passes the strict check is written against the copy's id of that
// block - the source's id where it is the same, the copy's where the source's parent was edited
// into other ids - with the source's quote, and the receipt returns the mapping. Control: write
// against the source's id (comment_create.go's input.ReplyToBlock, writeFixtureMessage's
// planReplyBlock), and the remapped rows read b7, which the copy does not hold.
func TestFixtureReplyImportWritesAgainstTheCopysIDOfTheOneMatch(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message"} {
		for _, source := range []string{"b2", "b7"} {
			t.Run(fmt.Sprintf("%s source=%s", kind, source), func(t *testing.T) {
				handler, _, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Strict quoted replies", "A spec.\n")
				wire, parentSource, replyID := fixtureQuotedPair(t, handler, issue.Key, kind, "First paragraph.\n\n"+quotedTwice)
				block := fixtureReplyBlockOf(kind, parentSource, source, quotedTwice)
				block["quote"], block["occurrence"] = quotedWord, 1
				record := wire[kind].(map[string]any)
				record["reply_block"], record["source_origins"] = block, []string{fixtureSourceOrigin}
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/"+kind+"s/_test/import", wire, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("import the quoting reply: %d %s", response.Code, response.Body.String())
				}
				requireReplyBlockMapping(t, handler, kind, replyID, response.Body.Bytes(), source, "b2", quotedTwice)
				read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+replyID, nil, "alice")
				requireQuoted(t, "the ordinary reply read", read.Body.Bytes(), replyID, quoting(quotedWord, 1))
			})
		}
	}
}

// More than one copied block with the reply's excerpt is written only against the one
// copy_block_id names, the id the source's whole list answered, and that id must be a match.
// Control: take the first match without copy_block_id (chooseFixtureReplyBlock), and the first
// row writes b1.
func TestFixtureReplyImportDecidesDuplicatesOnlyByTheWholeListsID(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message"} {
		for _, row := range []struct {
			name, copied, stop string
		}{
			{"no copy_block_id", "", replyStopDuplicate},
			{"a copy id that is no match", "b3", replyStopNotAMatch},
			{"the whole list's id", "b2", ""},
		} {
			t.Run(kind+" "+row.name, func(t *testing.T) {
				handler, database, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Duplicate quoted blocks", "A spec.\n")
				wire, parentSource, replyID := fixtureQuotedPair(t, handler, issue.Key, kind, "Same words.\n\nSame words.\n\nOther words.")
				record := wire[kind].(map[string]any)
				record["reply_block"], record["source_origins"] = fixtureReplyBlockOf(kind, parentSource, "b9", "Same words."), []string{fixtureSourceOrigin}
				if row.copied != "" {
					record["copy_block_id"] = row.copied
				}
				before := fixtureState(t, database)
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/"+kind+"s/_test/import", wire, "alice")
				if row.stop == "" {
					if response.Code != http.StatusCreated {
						t.Fatalf("import: %d %s", response.Code, response.Body.String())
					}
					requireReplyBlockMapping(t, handler, kind, replyID, response.Body.Bytes(), "b9", "b2", "Same words.")
					return
				}
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), row.stop) {
					t.Fatalf("want 400 naming %s: %d %s", row.stop, response.Code, response.Body.String())
				}
				if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
					t.Fatalf("the stop changed facts from %v to %v", before, after)
				}
			})
		}
	}
}

// A reply under an ask maps by the part id copy_block_id names (the source's where none is
// named); the copied ask's option holds it, and a part the copy lacks stops.
func TestFixtureReplyImportMapsAnAskPartByItsID(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		block, copied string
		status        int
	}{
		{"b3", "", http.StatusCreated},
		{"b6", "b3", http.StatusCreated},
		{"b9", "", http.StatusBadRequest},
	} {
		t.Run(part.block+" "+part.copied, func(t *testing.T) {
			handler, _, _ := fixtureImportServer(t)
			issue := createInteractionIssue(t, handler, "COPY", "Strict ask replies", "A spec.\n")
			ask := fixtureAskBody(issue.Key, "Which transport?")
			ask.Ask.Options = []model.AskOption{{Label: "REST"}, {Label: "gRPC"}}
			requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], ask)
			reply := fixtureCommentBody(issue.Key, "On that option.")
			reply.Comment.AskID, reply.Comment.CreatedAt = &ask.Ask.SourceID, importTime(5, 0)
			reply.IDs = append(reply.IDs, ask.IDs...)
			wire := fixtureReplyWire(t, reply)
			record := wire["comment"].(map[string]any)
			record["reply_block"], record["source_origins"] = fixtureReplyBlockOf("ask", ask.Ask.SourceID, part.block, "gRPC"), []string{fixtureSourceOrigin}
			if part.copied != "" {
				record["copy_block_id"] = part.copied
			}
			response := dispatchRequest(t, handler, http.MethodPost, fixtureCommentPaths[0], wire, "alice")
			if response.Code != part.status || part.status != http.StatusCreated && !strings.Contains(response.Body.String(), replyStopAskPart) {
				t.Fatalf("part %s as %q: %d %s, want %d", part.block, part.copied, response.Code, response.Body.String(), part.status)
			}
			if part.status == http.StatusCreated {
				requireReplyBlockMapping(t, handler, "comment", reply.Comment.ID, response.Body.Bytes(), part.block, "b3", "gRPC")
			}
		})
	}
}

// Each stop refuses the reply before any write, naming the reply and the stop. Control: remove
// one stop from the check, and its row writes.
func TestFixtureReplyImportStopsEachUncheckableBlockWithoutWrites(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 470) + " " + fixtureSourceOrigin + "/issues/COPY-1 and words past the cut."
	sourceOrigins, copyOrigins := text.ServerOrigins(fixtureSourceOrigin, nil, nil), testOrigins
	if refs.BlockExcerpt(long, sourceOrigins) == refs.BlockExcerpt(long, copyOrigins) {
		t.Fatal("the long block's excerpt is the same under both origins; the origins row would prove nothing")
	}
	rows := []struct {
		name, body, block, excerpt, stop string
		change                           func(block, record map[string]any)
	}{
		{"no match", "First paragraph.\n\n" + quotedTwice, "b2", "Words the copy does not hold.", replyStopNoMatch, nil},
		{"removed", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopRemoved, func(block, _ map[string]any) { block["removed"] = true }},
		{"deleted", "First paragraph.\n\n" + quotedTwice, "b2", "", replyStopDeleted, func(block, _ map[string]any) {
			block["removed"], block["deleted_at"] = true, "2026-03-05T09:30:00Z"
		}},
		{"copy origins", long, "b1", refs.BlockExcerpt(long, sourceOrigins), replyStopOrigins, nil},
		{"a copy_block_id the one match is not", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopNotAMatch, func(_, record map[string]any) {
			record["copy_block_id"] = "b1"
		}},
		{"an empty copy_block_id", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopInput, func(_, record map[string]any) {
			record["copy_block_id"] = ""
		}},
		{"copy_block_id without reply_block", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopInput, func(_, record map[string]any) {
			delete(record, "reply_block")
			record["copy_block_id"] = "b2"
		}},
		{"no origins", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopInput, func(_, record map[string]any) { delete(record, "source_origins") }},
		{"lone quote", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopInput, func(block, _ map[string]any) { block["quote"] = quotedWord }},
		{"other post", "First paragraph.\n\n" + quotedTwice, "b2", quotedTwice, replyStopInput, nil},
	}
	for _, kind := range []string{"comment", "message"} {
		for _, row := range rows {
			t.Run(kind+" "+row.name, func(t *testing.T) {
				handler, database, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Stopped quoted replies", "A spec.\n")
				wire, parentSource, replyID := fixtureQuotedPair(t, handler, issue.Key, kind, row.body)
				if row.name == "other post" {
					parentSource = uuid.NewString()
				}
				block := fixtureReplyBlockOf(kind, parentSource, row.block, row.excerpt)
				record := wire[kind].(map[string]any)
				record["reply_block"], record["source_origins"] = block, []string{fixtureSourceOrigin}
				if row.change != nil {
					row.change(block, record)
				}
				before := fixtureState(t, database)
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/"+kind+"s/_test/import", wire, "alice")
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), replyID) || !strings.Contains(response.Body.String(), row.stop) {
					t.Fatalf("want 400 naming %s and %s: %d %s", replyID, row.stop, response.Code, response.Body.String())
				}
				if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
					t.Fatalf("the stop changed facts from %v to %v", before, after)
				}
			})
		}
	}
}
