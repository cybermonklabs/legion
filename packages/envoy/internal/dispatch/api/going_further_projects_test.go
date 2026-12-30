package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestARunKeepsTheFurtherProjectOfAConversation: what a session wrote, and what was sent to it, takes the project that
// the session used, beside the session's own project. A run that copies such words takes both, so once the used one is
// private its asker loses the run with that project. A run reads as an agent, which sees no private project, so it
// copies while the project is being prepared.
func TestARunKeepsTheFurtherProjectOfAConversation(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	runner := newSourceRunner(t, rig)
	seedMember(t, rig.database, rig.deps, "bob", "full", privateTestProject)
	seedExec(t, rig.database, "begin to make the project private", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, 1, 'preparing', 'alice', now())`, privateTestProject)
	const session = "ses-launch"
	useSession(t, rig.database, session, brokerTestPerson, privateTestProject)
	seedExec(t, rig.database, "the session's own project", `update agent_sessions set project_key = $2, placed_by_broker = true where id = $1`,
		session, brokerTestProject)
	both := []string{brokerTestProject, privateTestProject}

	writer := mustSessionUseJSON(t, provenActor(session))
	file := insertedID(t, rig.database, `insert into artifacts (session_id, slug, name, kind, created_by, ref_key)
		values ($1, 'calibration', 'calibration.md', 'file', $2, 'agent/' || $1::text || '/calibration')`, session, writer)
	seedExec(t, rig.database, "the file's version", `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'The file explains the calibration.', jsonb_build_array($2::jsonb))`, file, writer)
	seedExec(t, rig.database, "the file's block", `insert into document_block_texts (artifact_id, block_id, version, text)
		values ($1, 'first', 1, 'The file explains the calibration.')`, file)
	comment := insertedID(t, rig.database, `insert into comments (artifact_id, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'The comment on the astrolabium calibration.')`, file)
	question := insertedID(t, rig.database, `insert into asks (artifact_id, author, question)
		values ($1, '{"kind":"user","id":"alice"}', 'Which calibration does the file explain?')`, file)
	message := insertedID(t, rig.database, `insert into messages (target, author, body)
		values ('session:' || $1::text, '{"kind":"user","id":"alice"}', 'The message on the calibration.')`, session)
	for table, id := range map[string]string{"artifacts": file, "comments": comment, "asks": question, "messages": message} {
		var project *string
		var further []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select `+store.RowSecurityClasses[table].KeyColumn()+`, target_project_keys from `+table+` where id = $1::uuid`, id).Scan(&project, &further); err != nil ||
			deref(project) != brokerTestProject || !slices.Equal(further, []string{privateTestProject}) {
			t.Fatalf("the row in %s stores the project %q and the further projects %v, %v; want %s and %s", table, deref(project), further, err, brokerTestProject, privateTestProject)
		}
	}
	system := store.WithSystemWork(t.Context())
	pool := rig.served.deps.Store.Pool
	caller := model.BrowserActor("bob")
	viewer, err := access.Resolve(system, pool, caller)
	if err != nil {
		t.Fatal(err)
	}
	const asking = "/api/v2/going-requests"
	rules := slices.Clone(everyRouteOwnerRules)
	for _, route := range rig.served.routes() {
		if route.Method == http.MethodPost && route.Pattern == asking {
			rules = append(rules, route.OwnerRules...)
		}
	}
	asBob := store.WithOwnerRules(rig.served.requestContext(withRequestViewer(t.Context(), caller)), "POST "+asking, rules)

	var runs []sourceRun
	copies := func(what string, read func(run sourceRun) error) {
		t.Helper()
		run := runner.start(t)
		if err := read(run); err != nil {
			t.Fatalf("copy %s: %v", what, err)
		}
		if got := run.copied(t); !slices.Equal(got, both) {
			t.Errorf("the run that copied %s names the projects %v, want %v", what, got, both)
		}
		run.write(t, "The run read "+what+".")
		run.end(t)
		runs = append(runs, run)
	}
	for _, linked := range []struct {
		what string
		read func(items *goingAnswerItems) (string, bool)
	}{
		{"the file's name", func(items *goingAnswerItems) (string, bool) {
			return items.DocumentName("agent/"+session, "calibration")
		}},
		{"the comment", func(items *goingAnswerItems) (string, bool) { return items.ItemText("comment", "", comment) }},
		{"the question", func(items *goingAnswerItems) (string, bool) { return items.ItemText("ask", "", question) }},
		{"the message", func(items *goingAnswerItems) (string, bool) { return items.ItemText("message", "", message) }},
	} {
		copies(linked.what, func(run sourceRun) error {
			items := &goingAnswerItems{ctx: system, q: pool, run: run.id, reader: refs.VisibilityArg(caller), visibility: access.VisibilityArgument(viewer)}
			if words, found := linked.read(items); !found || words == "" {
				t.Errorf("the run finds no words of %s", linked.what)
			}
			if len(items.unfilled) != 0 {
				t.Errorf("the run copied %s without the keys of %v", linked.what, items.unfilled)
			}
			return items.err
		})
	}
	copies("a passage of the file", func(run sourceRun) error {
		hit := going.Hit{Kind: "document", ID: file, Block: "first"}
		texts, _, protection, err := rig.served.goingItemBodies(asBob, []going.Hit{hit}, contracts.GoingHitRuneMax)
		if err != nil {
			return err
		}
		if texts[hit.Key()].Passage == "" {
			t.Errorf("the run finds no passage of the file: %v", texts)
		}
		return keepGoingCopyProtection(system, pool, keepGoingRunProtection, run.id, protection)
	})

	card, err := rig.served.recordGoingRequest(system, model.Actor{Kind: "user", ID: "bob"}, brokerTestProject, "Explain the calibration")
	if err != nil {
		t.Fatal(err)
	}
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, asking, nil))
	hits, err := rig.served.goingSearchForRequest(origin, "", card.Author, caller, card.ID)(asBob, "astrolabium calibration")
	if err != nil || !slices.ContainsFunc(hits, func(hit going.Hit) bool { return hit.Kind == "comment" && hit.ID == comment }) {
		t.Fatalf("the card's search = %+v, %v; want the comment", hits, err)
	}
	var copied []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select copied_project_keys from going_requests where id = $1::uuid`, card.ID).Scan(&copied); err != nil || !slices.Equal(copied, both) {
		t.Errorf("the card whose search found the comment names the projects %v, %v; want %v", copied, err, both)
	}

	rig.makePrivate(t)
	for _, run := range runs {
		requireTaken(t, "bob reads a run that copied from the private project",
			rig.serve(withPerson(brokerRequest(t, http.MethodGet, commandBarRuns+"/"+run.id, nil, "", ""), "bob")), http.StatusOK)
	}
	seedExec(t, rig.database, "take bob off the private project",
		`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = 'bob'`, privateTestProject)
	for _, run := range runs {
		run.requireRead(t, "bob lost the private project", false)
	}
}
