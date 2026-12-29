package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestRefusalGraphItemsKeepTheirCompositeIdentityAndAuthor(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	writeReasoningAs(t, rig.database, rig.issue, model.BrowserActor("bob"),
		newRisk(lens.ID, storedEnd{kind: graphstore.KindLens, id: lens.ID}, graphstore.VisibilityAuthor,
			"A private risk", "A private warning", "A private prevention"))
	createTestProject(t, rig.handler, "REFHIDDEN")
	seedExec(t, rig.database, "activate privacy without hiding the graph's issue",
		`update projects set visibility = 'private', owner = 'bob' where key = 'REFHIDDEN'`)
	s := directServer(rig.deps)
	for _, row := range []struct {
		name, reader, kind string
		want               bool
	}{
		{"visible lens", "alice", graphstore.KindLens, true},
		{"same id hidden risk", "alice", graphstore.KindRisk, false},
		{"the risk's author", "bob", graphstore.KindRisk, true},
		{"unknown kind", "alice", "future_kind", false},
		{"missing kind", "alice", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := s.requestContext(withRequestViewer(t.Context(), model.BrowserActor(row.reader)))
			readable, err := s.readsRefusalItems(ctx, []refusalItem{{Table: "graph_nodes", Kind: row.kind, ID: lens.ID}})
			if err != nil || readable != row.want {
				t.Fatalf("read %s/%s as %s = %t, %v; want %t", row.kind, lens.ID, row.reader, readable, err, row.want)
			}
		})
	}
}

func TestRefusalGraphItemsPreserveGoneAnswersAndRestoration(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	lens := rig.invoke(rig.spec, "botec", "alice", nil)
	requireTaken(t, "remove the lens", rig.post(nodePath(lens.Address, "state"), map[string]any{"state": "gone"}, "alice"), http.StatusOK)
	createTestProject(t, rig.handler, "REFHIDDEN")
	seedExec(t, rig.database, "activate privacy without hiding the graph's issue",
		`update projects set visibility = 'private', owner = 'bob' where key = 'REFHIDDEN'`)
	path := "/api/v1/issues/" + rig.issue + nodePath(lens.Address, "state")
	const key = "gone-refusal-protection"
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"state": "proposed"}, "alice", key)
	}
	first := send()
	if code, _ := refusalOf(t, first); first.Code != http.StatusConflict || code != "NODE_GONE" || !strings.Contains(first.Body.String(), lens.ID) {
		t.Fatalf("first gone write = %d %s, want NODE_GONE naming the visible lens", first.Code, first.Body)
	}
	kept, counts := graphStoredKey(t, rig.database, key), graphStoredMutationCounts(t, rig.database)
	keyedReplaySameAnswer(t, first, send(), nil)
	restore := graphStoredHideNode(t, rig.database, lens.Address, "author")
	hidden := send()
	if hidden.Code != first.Code || !replayed(hidden) || hidden.Body.String() != withheldAnswer("NODE_GONE") {
		t.Fatalf("hidden gone refusal = %d %s, want the shared withheld refusal", hidden.Code, hidden.Body)
	}
	restore()
	keyedReplaySameAnswer(t, first, send(), nil)
	if graphStoredKey(t, rig.database, key) != kept || graphStoredMutationCounts(t, rig.database) != counts {
		t.Fatal("refusal replay changed the saved answer or repeated a graph mutation")
	}
}

func TestRefusalDeployItemsKeepTheQuotedDeployNotItsReplacement(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	rig.makePrivate(t, "ITEMHIDE")
	rig.hiddenWork(t, "admit the quoted deploy's work", http.MethodPut)
	rig.land(t, itemConsumerRepo, strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40))
	for _, version := range []string{"v1", "v2"} {
		for _, block := range []string{"current", "generation"} {
			for _, hidesQuoted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/hidden_quoted_%t", version, block, hidesQuoted), func(t *testing.T) {
					rig.hiddenWork(t, "admit both deploys", http.MethodPut)
					program := fmt.Sprintf("quoted-%s-%s-%t", version, block, hidesQuoted)
					path := "/api/" + version + "/deploys"
					body := generationBody(program, strings.Repeat("a", 40), 5, "")
					body["deployed_at"] = rig.at
					quoted := dispatchRequest(t, rig.served, http.MethodPost, path, body, accessFull)
					wantStatus(t, "record quoted deploy", quoted, http.StatusCreated)
					quotedID := deployIDIn(t, version, quoted)
					refusedBody := deployBody(program, strings.Repeat("b", 40))
					refusedBody["deployed_at"] = rig.at.Add(-time.Hour)
					if block == "generation" {
						refusedBody["generation"] = 4
					}
					key := program + "-refusal"
					send := func() *httptest.ResponseRecorder {
						return keyedRequest(t, rig.served, http.MethodPost, path, refusedBody, accessFull, key)
					}
					first := send()
					if code, _ := refusalOf(t, first); first.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || replayed(first) {
						t.Fatalf("first refusal = %d %s", first.Code, first.Body)
					}
					keyedReplaySameAnswer(t, first, send(), nil)
					newBody := generationBody(program, strings.Repeat("c", 40), 6, "")
					newBody["deployed_at"] = rig.at.Add(time.Hour)
					replacement := dispatchRequest(t, rig.served, http.MethodPost, path, newBody, accessFull)
					wantStatus(t, "replace current deploy", replacement, http.StatusCreated)
					hiddenID := deployIDIn(t, version, replacement)
					if hidesQuoted {
						hiddenID = quotedID
					}
					rig.ship(t, hiddenID, 7105)
					rig.hiddenWork(t, "remove access to one deploy's shipped item", http.MethodDelete)
					before := rig.stored(t)
					again := send()
					if hidesQuoted {
						if again.Code != first.Code || !replayed(again) || again.Body.String() != withheldAnswer("DEPLOY_NOT_NEWEST") {
							t.Fatalf("hidden quoted deploy = %d %s, want shared withheld refusal", again.Code, again.Body)
						}
					} else {
						keyedReplaySameAnswer(t, first, again, nil)
					}
					if rig.stored(t) != before {
						t.Fatal("refusal replay changed deploys, events or saved keys")
					}
					rig.hiddenWork(t, "restore access to the quoted deploy", http.MethodPut)
					keyedReplaySameAnswer(t, first, send(), nil)
					var headers http.Header
					if err := rig.database.Pool.QueryRow(t.Context(), `select headers from request_keys where idempotency_key = $1`, key).Scan(&headers); err != nil {
						t.Fatal(err)
					}
					items := takeStoredRefusalItems(headers)
					if len(items) != 1 || items[0] != (refusalItem{Table: "deploys", ID: strconv.FormatInt(quotedID, 10)}) {
						t.Fatalf("captured deploys = %+v, want quoted deploy %d", items, quotedID)
					}
				})
			}
		}
	}
}

func TestBroadcastRefusalUsesTitleProtectionWithoutSessionPresence(t *testing.T) {
	t.Parallel()
	const known, unknown = "known-title-session", "unknown-title-session"
	const title = "A separately protected title"
	listener, _ := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":%q,"capabilities":["aside"]},{"session_id":%q,"title":"Unknown visible title","capabilities":["aside"]}]`, known, title, unknown))
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedBroadcastSession(t, rig, known, brokerTestProject)
	seedExec(t, rig.database, "a title protected independently of the session", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $3::text)),
		       ($4, 'Unknown visible title', now(), jsonb_build_object('kind', 'session', 'id', $4::text, 'project', $5::text))`,
		known, title, privateTestProject, unknown, brokerTestProject)
	send := func(session string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
			"body": "Report status.", "delivery": "steer", "session_ids": []string{session},
		}, "bob", "broadcast-title-"+session)
	}
	first, absent := send(known), send(unknown)
	for _, response := range []*httptest.ResponseRecorder{first, absent} {
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "BROADCAST_EMPTY" {
			t.Fatalf("first broadcast = %d %s", response.Code, response.Body)
		}
	}
	keyedReplaySameAnswer(t, first, send(known), nil)
	keyedReplaySameAnswer(t, absent, send(unknown), nil)
	var protected string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from session_titles where session_id = $1`, known).Scan(&protected); err != nil || protected != privateTestProject {
		t.Fatalf("the title's source project = %q, %v; want %s independently of its session", protected, err, privateTestProject)
	}
	rig.makePrivate(t)
	hidden := send(known)
	if hidden.Code != first.Code || !replayed(hidden) || hidden.Body.String() != withheldAnswer("BROADCAST_EMPTY") {
		t.Fatalf("hidden title on visible session = %d %s", hidden.Code, hidden.Body)
	}
	keyedReplaySameAnswer(t, absent, send(unknown), nil)
}

func TestARepeatedBroadcastWithholdsATitleOfAHiddenWriter(t *testing.T) {
	t.Parallel()
	const session, title = "reader-title-session", "Title protected by its writer"
	listener, _ := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":%q,"capabilities":["aside"]}]`, session, title))
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedBroadcastSession(t, rig, session, brokerTestProject)
	seedExec(t, rig.database, "a title whose writer belongs to another project", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $3::text))`,
		session, title, privateTestProject)
	send := func(person, key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
			"body": "Report status.", "delivery": "steer", "session_ids": []string{session},
		}, person, key)
	}
	first := send("bob", "title-before-private")
	if code, message := refusalOf(t, first); first.Code != http.StatusBadRequest || code != "BROADCAST_EMPTY" || !strings.Contains(message, title) {
		t.Fatalf("readable first title = %d %s", first.Code, first.Body)
	}
	rig.makePrivate(t)
	inside := send(brokerTestPerson, "title-inside")
	outside := send("bob", "title-outside")
	if !strings.Contains(inside.Body.String(), title) || strings.Contains(outside.Body.String(), title) ||
		!strings.Contains(outside.Body.String(), session) {
		t.Fatalf("current title: inside=%d %s outside=%d %s", inside.Code, inside.Body, outside.Code, outside.Body)
	}
	requireWithheldRefusal(t, "the saved title", send("bob", "title-before-private"), first.Code, "BROADCAST_EMPTY", "")
}
