package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestTheAskReadsBindTheReadersCredentialAsJSON(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ASKCRED", "Read an ask as different callers", "A spec.")
	issueAsks := "/api/v1/issues/" + issue.Key + "/asks"
	opened := dispatchRequest(t, handler, http.MethodPost, issueAsks, map[string]any{
		"question": "Which day?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}},
	}, "alice")
	requireRoundTripSeedResponse(t, opened, http.StatusCreated, "open Alice's ask")
	ask := decodeBody[model.Ask](t, opened)
	reply := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Monday works.", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "bob")
	block := model.ReplyBlock{Node: "ask/" + ask.ID + "#b2", Ref: askPartRef(issue.Key, ask.ID, "b2"), BlockID: "b2", Text: "Monday"}
	requireReplyBlock(t, "write the reply", reply.ReplyBlock, &block)

	document := createProjectDocument(t, handler, "ASKCRED", "Private note", "A note for the author.\n")
	ctx := t.Context()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, document.RefKey)
	if err != nil || !held {
		t.Fatalf("read document node: held=%t err=%v", held, err)
	}
	author := model.Actor{Kind: "user", ID: "alice", Proven: true}
	// The store's writer takes no document reserved for its author (graphstore.AdmitAuthorOnly),
	// while the backlink count's read of a citing document binds the predicate all the same, so
	// the document is seeded reserved as a writer would have stored it.
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, kind, to_kind, to_id)
			values ('artifact', $1, 'mentions', 'ask', $2)`, document.ID, ask.ID)
		return err
	}); err != nil {
		t.Fatalf("reserve the citing document for Alice: %v", err)
	}
	cut := databaseCut(t, database)

	for _, reader := range []struct {
		name, login string
		actor       model.Actor
		backlinks   int
	}{
		{"other person", "bob", model.Actor{Kind: "user", ID: "bob", Proven: true}, 0},
		{"author", "alice", author, 1},
		{"no proved author", "", model.Actor{}, 0},
	} {
		t.Run(reader.name, func(t *testing.T) {
			// The sequential read is the oracle for the credential's count.
			counts, err := refs.BacklinkCounts(ctx, database.Pool, reader.actor, "ask", []string{ask.ID}, refs.AskBacklinkExclusions)
			if err != nil || counts[ask.ID] != reader.backlinks {
				t.Fatalf("sequential backlink count: got %v, %v, want %d", counts, err, reader.backlinks)
			}
			get := func(t *testing.T, target string) *httptest.ResponseRecorder {
				t.Helper()
				if reader.login == "" {
					return agentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
				}
				return dispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
			}
			for _, atCut := range []bool{false, true} {
				where := func(t *testing.T, path string) string {
					if atCut {
						return withAsOf(t, path, cut)
					}
					return path
				}
				check := func(t *testing.T, response *httptest.ResponseRecorder, place, threadPlace string, got model.Ask, thread *askThread) {
					t.Helper()
					if got.ID != ask.ID || thread == nil || len(thread.Replies) != 1 || thread.Replies[0].ID != reply.ID {
						t.Fatalf("expected the ask and its reply: %s", response.Body.String())
					}
					wantBlock := block
					if atCut {
						absent := response.Header().Get(contracts.DispatchAsOfAbsentHeader)
						if got.ReferencedByCount != nil || !namesAbsent(absent, place+"/referenced_by_count") {
							t.Fatalf("the cut did not omit the backlink count: absent=%q body=%s", absent, response.Body.String())
						}
						if !namesAbsent(absent, threadPlace+"/replies/0/reply_block/text") {
							t.Fatalf("the cut did not omit the block's text: %q", absent)
						}
						wantBlock.Text = ""
					} else if got.ReferencedByCount == nil || *got.ReferencedByCount != counts[ask.ID] {
						t.Fatalf("backlink count: want %d, body=%s", counts[ask.ID], response.Body.String())
					}
					quoted := thread.Replies[0].ReplyBlock
					if quoted == nil {
						t.Fatalf("the reply did not carry its block: %s", response.Body.String())
					}
					requireReplyBlock(t, "read the ask's reply", &quoted.ReplyBlock, &wantBlock)
				}

				response := get(t, where(t, "/api/v1/asks/"+ask.ID))
				requireRoundTripSeedResponse(t, response, http.StatusOK, "read one ask")
				single := decodeBody[askRead](t, response)
				check(t, response, "/ask", "", single.Ask.Ask, &single.askThread)

				response = get(t, where(t, issueAsks+"?thread=1"))
				requireRoundTripSeedResponse(t, response, http.StatusOK, "list issue asks")
				listed := decodeBody[[]issueAskRow](t, response)
				requireSeedCount(t, "issue asks", len(listed), 1)
				check(t, response, "/0", "/0/thread", listed[0].Ask, listed[0].Thread)

				response = get(t, where(t, "/api/v1/inbox?project=ASKCRED"))
				if reader.login == "" {
					assertScopeRefused(t, "Inbox without the person scope", response, "person")
					continue
				}
				requireRoundTripSeedResponse(t, response, http.StatusOK, "read the Inbox")
				inbox := decodeBody[[]inboxAsk](t, response)
				requireSeedCount(t, "Inbox asks", len(inbox), 1)
				check(t, response, "/0", "/0/thread", inbox[0].Ask, &inbox[0].Thread)
			}
		})
	}
}

func namesAbsent(header, place string) bool {
	segments := strings.Split(place, "/")
	for _, pointer := range strings.Split(header, ",") {
		named := strings.Split(strings.TrimSpace(pointer), "/")
		if len(named) != len(segments) {
			continue
		}
		match := true
		for index := range named {
			if named[index] != "*" && named[index] != segments[index] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
