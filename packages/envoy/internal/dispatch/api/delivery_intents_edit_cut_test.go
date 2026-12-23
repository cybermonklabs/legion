package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAReadAtACutBeforeAnEditShowsNoMentionTheEditAdded: the edit of a comment that adds a
// mention writes that mention's comment_mentions row, dated by its added_at, so a read of the
// comment at a cut between its create and the edit shows the mention the create made alone, and a
// read after the edit - now, or at a cut past it - shows both (dispatch://INFRA-7343, plan v9,
// W2 and W3, the shapes table's comment_mentions row; the past-time read of comment_mentions,
// asof.CutReadTables). The comment's create mentions one session through its mentions member,
// and the edit's body names a second (text.ExtractAt).
func TestAReadAtACutBeforeAnEditShowsNoMentionTheEditAdded(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "CUT")
	first, added := "session:"+asOfListenerSession, "session:s-added"
	comment := world.comment(t, map[string]any{
		"body": "A comment that names one session at its create.", "mentions": []map[string]any{{"target": first}},
	})
	beforeEdit := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, beforeEdit.Time())
	asOfWrite(t, world.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "A comment that names one session at its create, and [another](dispatch://agent/s-added) since its edit."}, "alice")
	afterEdit := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, afterEdit.Time())

	both := slices.Sorted(slices.Values([]string{first, added}))
	for _, version := range []string{"v1", "v2"} {
		if got := world.commentMentionsNow(t, version, comment); !slices.Equal(got, both) {
			t.Fatalf("the %s comment list after the edit reads the comment's mentions %q, want %q: the edit that adds a mention writes its comment_mentions row (dispatch://INFRA-7343's W3)",
				version, got, both)
		}
	}
	read := "/api/v1/issues/" + world.issue + "/comments"
	if got := world.commentMentionsAt(t, read, comment, afterEdit); !slices.Equal(got, both) {
		t.Errorf("GET %s at a cut after the edit reads the comment's mentions %q, want %q", read, got, both)
	}
	if got := world.commentMentionsAt(t, read, comment, beforeEdit); !slices.Equal(got, []string{first}) {
		t.Errorf("GET %s at a cut between the comment's create and its edit reads its mentions %q, want %q alone: "+
			"the read at a cut keeps a mention only where it was added at or before the cut (comment_mentions.added_at, dispatch://INFRA-7343's W2 and W3)",
			read, got, []string{first})
	}
}

func TestMeInboxReplyMentionsRespectTheCutBeforeAndAfterEdit(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "IMNT")
	ask := decodeBody[model.Ask](t, asOfSessionWrite(t, world.handler, http.MethodPost,
		"/api/v1/issues/"+world.issue+"/asks", map[string]any{"question": "Who was mentioned at the read cutoff?"})).ID
	first, added := "session:"+asOfListenerSession, "session:s-added"
	reply := world.comment(t, map[string]any{
		"body": "The first mention.", "ask_id": ask, "mentions": []map[string]any{{"target": first}},
	})
	beforeEdit := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, beforeEdit.Time())
	asOfWrite(t, world.handler, http.MethodPatch, "/api/v1/comments/"+reply,
		map[string]any{"body": "The first mention and [one more](dispatch://agent/s-added)."}, "alice")
	afterEdit := takeCut()

	for _, target := range []string{"/api/v1/inbox?assignee=me", "/api/v2/me/inbox"} {
		t.Run(target, func(t *testing.T) {
			for _, row := range []struct {
				cut  asof.Cut
				want []string
			}{{beforeEdit, []string{first}}, {afterEdit, slices.Sorted(slices.Values([]string{first, added}))}} {
				doc, _ := world.readAt(t, target, row.cut)
				posts := postsByID(doc)[reply]
				if len(posts) != 1 {
					t.Fatalf("the inbox at %s holds the reply %d times, want once", row.cut, len(posts))
				}
				mentions, _ := posts[0].object["mentions"].([]any)
				got := make([]string, 0, len(mentions))
				for _, value := range mentions {
					mention, _ := value.(map[string]any)
					session, _ := mention["target"].(string)
					got = append(got, session)
				}
				slices.Sort(got)
				if !slices.Equal(got, row.want) {
					t.Errorf("inbox reply at %s mentions %q, want %q", row.cut, got, row.want)
				}
			}
		})
	}
}

// listedCommentMentions is the comment of a comment list read, by its id, with the target of each
// of its mentions.
type listedCommentMentions struct {
	ID       string `json:"id"`
	Mentions []struct {
		Target string `json:"target"`
	} `json:"mentions"`
}

// commentMentionsNow is the targets of comment's mentions, sorted, as the comment list of version
// names them now: GET /api/v1/issues/{key}/comments, whose answer is the list, or GET
// /api/v2/issues/{key}/comments, whose answer is a page of it.
func (w *asOfThreadWorld) commentMentionsNow(t *testing.T, version, comment string) []string {
	t.Helper()
	if version == "v1" {
		read := "/api/v1/issues/" + w.issue + "/comments"
		return mentionTargetsOf(t, read, readDecoded[[]listedCommentMentions](t, w.handler, read), comment)
	}
	read := "/api/v2/issues/" + w.issue + "/comments?limit=200"
	return mentionTargetsOf(t, read, readDecoded[struct {
		Items []listedCommentMentions `json:"items"`
	}](t, w.handler, read).Items, comment)
}

// commentMentionsAt is the targets of comment's mentions, sorted, as the v1 list read names them
// at cut.
func (w *asOfThreadWorld) commentMentionsAt(t *testing.T, read, comment string, cut asof.Cut) []string {
	t.Helper()
	response := dispatchRequest(t, w.handler, http.MethodGet, withAsOf(t, read, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as of %s: status=%d body=%s", read, cut, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s as of %s: %s is %q: the route answered the present", read, cut, contracts.DispatchAsOfHeader, named)
	}
	return mentionTargetsOf(t, read, decodeBody[[]listedCommentMentions](t, response), comment)
}

// mentionTargetsOf is the targets of comment's mentions in listed, sorted.
func mentionTargetsOf(t *testing.T, read string, listed []listedCommentMentions, comment string) []string {
	t.Helper()
	index := slices.IndexFunc(listed, func(listed listedCommentMentions) bool { return listed.ID == comment })
	if index < 0 {
		t.Fatalf("GET %s lists no comment %s", read, comment)
	}
	var targets []string
	for _, mention := range listed[index].Mentions {
		targets = append(targets, mention.Target)
	}
	return slices.Sorted(slices.Values(targets))
}
