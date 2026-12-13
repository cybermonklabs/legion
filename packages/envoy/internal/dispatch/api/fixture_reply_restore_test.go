package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func fixtureRestoreWire(t *testing.T, value any) map[string]any {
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

// fixtureInventory is a source /blocks answer for a one-paragraph post whose block the source
// numbered id after earlier edits: the copy must keep id, never a fresh b1.
func fixtureInventory(kind, sourceID, body, id string) model.ItemBlocks {
	inventory := model.ItemBlocks{Item: model.GraphNode{Kind: kind, ID: sourceID}, Indexed: true,
		Blocks: []model.ItemBlock{{ID: id, Type: "paragraph", Text: body, From: 0, To: len(body)}}}
	if kind == "comment" {
		inventory.Revision = new(3)
	}
	return inventory
}

// Control: index a fixture with Align's fresh ids, stamp answers from the thread, recheck the quote
// against the parent's current text, or drop the parent's edit mark.
func TestFixtureReplyRestoresCanonicalOwnerAndHistoricalNullAnswers(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message"} {
		for _, nullAnswers := range []bool{false, true} {
			for _, edited := range []bool{false, true} {
				if kind == "message" && nullAnswers {
					continue
				}
				t.Run(fmt.Sprintf("%s null-answers=%t edited=%t", kind, nullAnswers, edited), func(t *testing.T) {
					handler, database, _ := fixtureImportServer(t)
					issue := createInteractionIssue(t, handler, "COPY", "Canonical source blocks", "A spec.\n")
					rootSource, parentSource, replySource := uuid.NewString(), uuid.NewString(), uuid.NewString()
					rootID, parentID, replyID := uuid.NewString(), uuid.NewString(), uuid.NewString()
					ids := []fixtureImportIdentity{{Kind: kind, Source: rootSource, Target: rootID}, {Kind: kind, Source: parentSource, Target: parentID}, {Kind: kind, Source: replySource, Target: replyID}}
					body := "The parent changed; its earlier alpha is no longer here."
					inventory := fixtureInventory(kind, parentSource, body, "b7")
					editedAt := importTime(4, 5)
					var parent, reply map[string]any
					path := fixtureCommentPaths[0]
					if kind == "comment" {
						root := fixtureCommentBody(issue.Key, "The thread root owns no quoted block.")
						root.Comment.SourceID, root.Comment.ID, root.IDs = rootSource, rootID, ids
						requireFixtureItem[fixtureCommentReceipt](t, handler, path, root)
						input := fixtureCommentBody(issue.Key, body)
						input.Comment.SourceID, input.Comment.ID, input.IDs = parentSource, parentID, ids
						input.Comment.ReplyTo, input.Comment.Answers = &rootSource, &rootSource
						input.Comment.CreatedAt = importTime(4, 1)
						parent = fixtureRestoreWire(t, input)
						next := fixtureCommentBody(issue.Key, "The imported historical reply.")
						next.Comment.SourceID, next.Comment.ID, next.IDs = replySource, replyID, ids
						next.Comment.ReplyTo = &rootSource
						if !nullAnswers {
							next.Comment.Answers = &parentSource
						}
						next.Comment.CreatedAt = importTime(4, 2)
						reply = fixtureRestoreWire(t, next)
					} else {
						path = fixtureMessagePaths[0]
						input := fixtureMessageBody(issue.Key, body)
						input.Message.SourceID, input.Message.ID, input.IDs = parentSource, parentID, ids
						input.Message.CreatedAt = importTime(4, 1)
						parent = fixtureRestoreWire(t, input)
						next := fixtureMessageReply(input, "The imported historical reply.", importTime(4, 2))
						next.Message.SourceID, next.Message.ID, next.IDs = replySource, replyID, ids
						reply = fixtureRestoreWire(t, next)
					}
					parent[kind].(map[string]any)["source_blocks"] = inventory
					block := map[string]any{"node": kind + "/" + parentSource + "#b7", "block_id": "b7", "text": body, "removed": false,
						"quote": "historical words no longer in the parent", "occurrence": 0}
					if edited {
						parent[kind].(map[string]any)["edited_at"] = editedAt
						block["edited_at"] = editedAt
					}
					response := dispatchRequest(t, handler, http.MethodPost, path, parent, "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("restore parent inventory: %d %s", response.Code, response.Body.String())
					}
					reply[kind].(map[string]any)["reply_block"] = block
					reply[kind].(map[string]any)["reply_parent_blocks"] = inventory
					response = dispatchRequest(t, handler, http.MethodPost, path, reply, "alice")
					if response.Code != http.StatusCreated {
						t.Fatalf("restore historical reply: %d %s", response.Code, response.Body.String())
					}
					read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+replyID, nil, "alice")
					if read.Code != http.StatusOK {
						t.Fatalf("read restored reply: %d %s", read.Code, read.Body.String())
					}
					requireQuoted(t, "ordinary reply reader", read.Body.Bytes(), replyID, quoting("historical words no longer in the parent", 0))
					replyBlocks := replyBlocksIn(t, "ordinary reply reader", read.Body.Bytes(), replyID)
					wantEdited := any(nil)
					if edited {
						wantEdited = timestampValue(editedAt)
					}
					if len(replyBlocks) == 0 || replyBlocks[0]["node"] != kind+"/"+parentID+"#b7" || replyBlocks[0]["block_id"] != "b7" ||
						replyBlocks[0]["text"] != body || replyBlocks[0]["removed"] != false || replyBlocks[0]["edited_at"] != wantEdited {
						t.Fatalf("restored relation = %v, want edited_at %v", replyBlocks, wantEdited)
					}
					if kind == "comment" {
						got := readThreadComment(t, handler, replyID)
						if deref(got.ReplyTo) != rootID || nullAnswers && got.Answers != nil || !nullAnswers && deref(got.Answers) != parentID {
							t.Fatalf("nesting changed: reply_to=%v answers=%v", got.ReplyTo, got.Answers)
						}
					}
					blocks := decodeBody[model.ItemBlocks](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+parentID+"/blocks", nil, "alice"))
					if !blocks.Indexed || len(blocks.Blocks) != 1 || blocks.Blocks[0].ID != "b7" {
						t.Fatalf("canonical copied inventory = %+v", blocks)
					}
					var edges int
					if err := database.Pool.QueryRow(t.Context(), `
						select count(*) from graph_edges where from_kind = $1 and from_id = $2 and kind = 'replies_to' and to_id = $3
					`, kind, replyID, kind+"/"+parentID+"#b7").Scan(&edges); err != nil || edges != 1 {
						t.Fatalf("canonical graph relation count=%d error=%v", edges, err)
					}
				})
			}
		}
	}
}

// Control: drop any one refusal; each leaves the reply or its relation written.
func TestFixtureReplyRefusesUnsupportedOrUnmappedStateWithoutWrites(t *testing.T) {
	t.Parallel()
	states := []string{"missing inventory", "unrestored parent", "unmapped owner", "other owner", "removed", "deleted", "edit mark", "ask part", "lone quote"}
	for _, kind := range []string{"comment", "message"} {
		for _, state := range states {
			t.Run(kind+" "+state, func(t *testing.T) {
				handler, database, _ := fixtureImportServer(t)
				issue := createInteractionIssue(t, handler, "COPY", "Refused historical target", "A spec.\n")
				parentSource, parentID, otherSource := uuid.NewString(), uuid.NewString(), uuid.NewString()
				body := "A parent."
				inventory := fixtureInventory(kind, parentSource, body, "b4")
				ids := []fixtureImportIdentity{{Kind: kind, Source: parentSource, Target: parentID}, {Kind: kind, Source: otherSource, Target: uuid.NewString()}}
				var parentWire, wire map[string]any
				path := fixtureCommentPaths[0]
				if kind == "comment" {
					parent := fixtureCommentBody(issue.Key, body)
					parent.Comment.SourceID, parent.Comment.ID, parent.IDs = parentSource, parentID, ids
					parentWire = fixtureRestoreWire(t, parent)
					reply := fixtureCommentBody(issue.Key, "A refused reply.")
					reply.Comment.ReplyTo, reply.Comment.Answers = &parentSource, &parentSource
					reply.Comment.CreatedAt = importTime(4, 2)
					reply.IDs = append(reply.IDs, ids...)
					wire = fixtureRestoreWire(t, reply)
				} else {
					path = fixtureMessagePaths[0]
					parent := fixtureMessageBody(issue.Key, body)
					parent.Message.SourceID, parent.Message.ID, parent.IDs = parentSource, parentID, ids
					parentWire = fixtureRestoreWire(t, parent)
					reply := fixtureMessageReply(parent, "A refused reply.", importTime(4, 2))
					wire = fixtureRestoreWire(t, reply)
				}
				if state != "unrestored parent" {
					parentWire[kind].(map[string]any)["source_blocks"] = inventory
				}
				if response := dispatchRequest(t, handler, http.MethodPost, path, parentWire, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("import parent: %d %s", response.Code, response.Body.String())
				}
				block := map[string]any{"node": kind + "/" + parentSource + "#b4", "block_id": "b4", "text": body, "removed": false}
				row := wire[kind].(map[string]any)
				row["reply_parent_blocks"] = inventory
				switch state {
				case "missing inventory":
					delete(row, "reply_parent_blocks")
				case "unmapped owner":
					block["node"] = kind + "/" + uuid.NewString() + "#b4"
				case "other owner":
					block["node"] = kind + "/" + otherSource + "#b4"
				case "removed":
					block["removed"] = true
				case "deleted":
					block["removed"], block["deleted_at"], block["text"] = true, time.Date(2026, 3, 5, 9, 30, 0, 0, time.UTC), ""
				case "edit mark":
					block["edited_at"] = importTime(4, 5)
				case "ask part":
					block["node"] = "ask/" + parentSource + "#b4"
				case "lone quote":
					block["quote"] = "A parent"
				}
				row["reply_block"] = block
				before := fixtureState(t, database)
				response := dispatchRequest(t, handler, http.MethodPost, path, wire, "alice")
				if response.Code < 400 || response.Code >= 500 || !strings.Contains(response.Body.String(), row["id"].(string)) {
					t.Fatalf("refusal must name the reply: %d %s", response.Code, response.Body.String())
				}
				if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
					t.Fatalf("refusal changed facts from %v to %v", before, after)
				}
			})
		}
	}
}
