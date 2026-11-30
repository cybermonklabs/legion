package api

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The readers whose stored read each writer group's check holds to Q: alice, the author of the
// rig's node reserved for its author, bob and carol, who wrote no such node, and a credential that
// proves nobody, which binds null.
var (
	backlinkWriterAlice   = model.Actor{Kind: "user", ID: "alice"}
	backlinkWriterNobody  = model.Actor{}
	backlinkWriterReaders = []model.Actor{backlinkWriterAlice, {Kind: "user", ID: "bob"}, {Kind: "user", ID: "carol"}, backlinkWriterNobody}
)

// backlinkWriterRig is one writer group's check: a server with the test hooks mounted over a
// database of its own, project ACME's issues written through it, and a worker of the count kept in
// the background over that database, which the check passes itself, as no test server runs the
// mark loop. hub has a child, child, whose issue node is reserved for alice, its author, through
// POST /api/v1/_test/node-visibility, so hub's count has a part of alice's own; other is an issue
// nothing links into, and host the issue the groups write their comments, messages and asks on.
type backlinkWriterRig struct {
	handler                 http.Handler
	database                *store.Store
	worker                  *refs.BacklinkWorker
	hub, child, other, host string
}

func newBacklinkWriterRig(t *testing.T) *backlinkWriterRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	createReferenceAPIProject(t, handler, "ACME")
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	issue := func(title, parent string) string {
		t.Helper()
		input := map[string]string{"project": "ACME", "title": title}
		if parent != "" {
			input["parent"] = parent
		}
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created).Key
	}
	rig := &backlinkWriterRig{handler: handler, database: database}
	rig.hub = issue("Hub", "")
	rig.child = issue("Private child", rig.hub)
	rig.other = issue("Elsewhere", "")
	rig.host = issue("Discussion", "")
	if reserved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/node-visibility", map[string]string{
		"kind": "issue", "id": rig.child, "visibility": "author",
	}, "alice"); reserved.Code != http.StatusNoContent {
		t.Fatalf("reserve %s's node for its author: status=%d body=%s", rig.child, reserved.Code, reserved.Body.String())
	}
	if public, alice := rig.q(t, rig.hub, backlinkWriterNobody), rig.q(t, rig.hub, backlinkWriterAlice); alice == public {
		t.Fatalf("%s's Q is %d for alice and for every reader alike: the seed holds no node reserved for its author that counts", rig.hub, public)
	}
	ctx := context.Background()
	identity := refs.NewBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition: the catalog holds a counted function this build's migrations did not make")
	}
	rig.worker = &refs.BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-test", Logger: slog.New(slog.DiscardHandler)}
	return rig
}

// q is Q(who) of issue: the base's statement, bound as the oracle binds it.
func (r *backlinkWriterRig) q(t *testing.T, issue string, who model.Actor) int {
	t.Helper()
	return refstest.BacklinkCount(t, r.database.Pool, issue, refs.VisibilityArg(who))
}

// settle passes the worker until it settles: no raw mark it has not taken and no issue mark of
// its definition, seen from a connection of the pool after each pass.
func (r *backlinkWriterRig) settle(t *testing.T) {
	t.Helper()
	refstest.SettleBacklinks(t, r.database.Pool, func(ctx context.Context) error {
		_, err := r.worker.Pass(ctx)
		return err
	}, r.worker.Definition)
}

// requireKept holds the group's write to the count: it moved issue's Q(who) from before, so the
// check compares counts the write changed, and once the worker settles, every issue's stored
// first part is Q(NULL), each author's part Q(a) − Q(NULL), and each reader's stored read Q(a).
func (r *backlinkWriterRig) requireKept(t *testing.T, issue string, who model.Actor, before int) {
	t.Helper()
	if after := r.q(t, issue, who); after == before {
		t.Fatalf("the write left %s's Q(%+v) at %d: the check would hold nothing the write moved", issue, who, before)
	}
	r.settle(t)
	refstest.RequireBacklinkCountsAreQ(t, r.database.Pool, refstest.BacklinkReads{
		Credential: refs.VisibilityArg,
		Stored: func(ctx context.Context, issue, definition string, who model.Actor) (int, bool, error) {
			read, err := refs.ReadStoredBacklinkCount(ctx, r.database.Pool, issue, definition, who)
			return read.Count, read.Stored, err
		},
	}, r.worker.Definition, backlinkWriterReaders)
}

// TestEveryWriterGroupKeepsQ holds R4's "every writer keeps the count" over one writer of each
// group of the writers' matrix that the API drives, each through its own route on a rig of its
// own, whose seed holds a node reserved for its author: A4 reparents alice's private child of hub
// onto other, so hub loses alice's part and other gains one; C4 edits a comment and D3 an issue
// message, each citing other, to cite hub; E3 answers an ask with a text citing hub, which adds
// the ask's answer part; F1 replies to a block of a comment whose index an older build left owed
// and whose stored text cites hub where its index cites other, so the reply's write indexes the
// parent and moves its citation, with no event naming hub. Each write moves a Q, and once the
// worker settles every stored count is Q.
func TestEveryWriterGroupKeepsQ(t *testing.T) {
	t.Parallel()
	t.Run("A4-reparent", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkWriterRig(t)
		rig.settle(t)
		before := rig.q(t, rig.hub, backlinkWriterAlice)
		if moved := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.child, map[string]any{
			"parent": rig.other,
		}, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("reparent %s onto %s: status=%d body=%s", rig.child, rig.other, moved.Code, moved.Body.String())
		}
		rig.requireKept(t, rig.hub, backlinkWriterAlice, before)
	})
	t.Run("C4-edit-comment", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkWriterRig(t)
		comment := createThreadComment(t, rig.handler, rig.host, map[string]any{"body": "Waiting on dispatch://" + rig.other + "."}, "alice")
		rig.settle(t)
		before := rig.q(t, rig.hub, backlinkWriterNobody)
		requireEdit(t, "edit the comment", editCommentAs(t, rig.handler, comment.ID, "Waiting on dispatch://"+rig.hub+".", nil, nil))
		rig.requireKept(t, rig.hub, backlinkWriterNobody, before)
	})
	t.Run("D3-edit-message", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkWriterRig(t)
		message := createIssueMessage(t, rig.handler, rig.host, map[string]any{"body": "Waiting on dispatch://" + rig.other + "."}, "alice")
		rig.settle(t)
		before := rig.q(t, rig.hub, backlinkWriterNobody)
		editIssueMessage(t, rig.handler, message.ID, "Waiting on dispatch://"+rig.hub+".", "alice")
		rig.requireKept(t, rig.hub, backlinkWriterNobody, before)
	})
	t.Run("E3-answer-ask-with-citation", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkWriterRig(t)
		opened := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.host+"/asks", map[string]any{
			"question": "Which issue goes first?",
		}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
		}
		ask := decodeBody[writtenRecord](t, opened).ID
		rig.settle(t)
		before := rig.q(t, rig.hub, backlinkWriterNobody)
		if answered := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
			"text": "dispatch://" + rig.hub + " goes first.",
		}, "alice"); answered.Code != http.StatusOK {
			t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
		}
		rig.requireKept(t, rig.hub, backlinkWriterNobody, before)
	})
	t.Run("F1-reply-repairs-parent", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkWriterRig(t)
		parent := createThreadComment(t, rig.handler, rig.host, map[string]any{"body": "Waiting on dispatch://" + rig.other + "."}, "alice")
		// What an older build's write leaves: the comment's stored text moved on and its index
		// owed, still holding the citation of the text before.
		if _, err := rig.database.Pool.Exec(context.Background(), `update comments set body = $2 where id = $1`,
			parent.ID, "Waiting on dispatch://"+rig.hub+"."); err != nil {
			t.Fatalf("write the parent's newer text: %v", err)
		}
		oweCommentIndex(t, rig.database, parent.ID)
		rig.settle(t)
		before := rig.q(t, rig.hub, backlinkWriterNobody)
		createThreadComment(t, rig.handler, rig.host, map[string]any{"body": "Noted.", "reply_to": parent.ID, "reply_to_block": "b1"}, "alice")
		rig.requireKept(t, rig.hub, backlinkWriterNobody, before)
	})
}
