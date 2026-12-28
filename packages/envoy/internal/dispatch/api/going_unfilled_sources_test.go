package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func withoutTriggers(t *testing.T, database *store.Store, write func(tx pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		return write(tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func emptySourceKeys(t *testing.T, database *store.Store, table, id string) {
	t.Helper()
	columns := slices.Clone(store.RowSecurityClasses.KeyColumns(table))
	if store.RowSecurityClasses[table].Writer {
		columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	withoutTriggers(t, database, func(tx pgx.Tx) error {
		emptied, err := tx.Exec(t.Context(), `update `+table+` set `+strings.Join(columns, " = null, ")+` = null where id::text = $1`, id)
		if err == nil && emptied.RowsAffected() != 1 {
			err = fmt.Errorf("emptied the keys of %d rows of %s, want one", emptied.RowsAffected(), table)
		}
		return err
	})
}

func requireSourceProject(t *testing.T, database *store.Store, table, id, want string) {
	t.Helper()
	var project *string
	if err := database.Pool.QueryRow(t.Context(), `select `+store.RowSecurityClasses[table].KeyColumn()+` from `+table+` where id::text = $1`, id).Scan(&project); err != nil || deref(project) != want {
		t.Fatalf("the source in %s stores the project %q, %v; want %q", table, deref(project), err, want)
	}
}

func addBeforeKeys(p *goingCopyProtection, source displaymodel.SearchProtection) {
	if deref(source.Project) != "" {
		p.projects = append(p.projects, *source.Project)
	} else if source.Owner != nil {
		p.addParties(source.Parties)
	}
	p.projects = append(p.projects, source.TargetProjectKeys...)
	if source.TargetOwnerRequired {
		p.addParties(source.TargetParties)
	}
}

type sourceRunner struct {
	rig      *privateProjectRig
	client   agentwire.Client
	requests *store.Store
}

func newSourceRunner(t *testing.T, rig *privateProjectRig) *sourceRunner {
	t.Helper()
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return &sourceRunner{rig: rig, client: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}, requests: storetest.Request(t, rig.database)}
}

type sourceRun struct {
	*sourceRunner
	id, token string
}

func (r *sourceRunner) start(t *testing.T) sourceRun {
	t.Helper()
	created := r.rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{Words: "Describe the launch"}, "", ""), "bob"))
	requireTaken(t, "create the run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	claim, err := r.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "source-keys"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	return sourceRun{sourceRunner: r, id: id, token: claim.Run.LeaseToken}
}

func replyFrame(t *testing.T, words string) agentwire.Frame {
	t.Helper()
	data, err := json.Marshal(map[string]string{"text": words})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.Frame{Name: goingReplyFrame, Data: data}
}

func (r sourceRun) reply(t *testing.T, words string) error {
	t.Helper()
	_, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: r.id, LeaseToken: r.token, Step: 1, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{}`), Frames: []agentwire.Frame{replyFrame(t, words)}})
	return err
}

func (r sourceRun) write(t *testing.T, words string) {
	t.Helper()
	if _, err := r.client.Frames(t.Context(), agentwire.FramesRequest{Run: r.id, LeaseToken: r.token, Frames: []agentwire.Frame{replyFrame(t, words)}}); err != nil {
		t.Fatalf("write the copied words: %v", err)
	}
}

func (r sourceRun) read(t *testing.T, tool, arguments string) string {
	t.Helper()
	answer, err := r.client.Call(t.Context(), agentwire.CallRequest{Run: r.id, LeaseToken: r.token, Kind: agentwire.KindRoute, Tool: tool, Arguments: json.RawMessage(arguments)})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("read %s %s = %d %s, %v", tool, arguments, answer.Status, answer.Body, err)
	}
	result, err := json.Marshal(map[string]string{"result": string(answer.Body)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: r.id, LeaseToken: r.token, Step: 1, Kind: agentwire.StepTool, Body: result}); err != nil {
		t.Fatalf("save the answer of %s: %v", tool, err)
	}
	return string(answer.Body)
}

func (r sourceRun) end(t *testing.T) {
	t.Helper()
	if err := r.client.End(t.Context(), agentwire.EndRequest{Run: r.id, LeaseToken: r.token, State: agentwire.StateDone}); err != nil {
		t.Fatalf("end the run: %v", err)
	}
}

func (r sourceRun) copied(t *testing.T) []string {
	t.Helper()
	var projects []string
	if err := r.rig.database.Pool.QueryRow(t.Context(), `select coalesce(copied_project_keys, '{}') from going_runs where id = $1::uuid`, r.id).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	return projects
}

func (r sourceRun) requireRead(t *testing.T, what string, readable bool) {
	t.Helper()
	get := func(id string) *httptest.ResponseRecorder {
		return r.rig.serve(withPerson(brokerRequest(t, http.MethodGet, commandBarRuns+"/"+id, nil, "", ""), "bob"))
	}
	run, missing := get(r.id), get(missingResult)
	var stored int
	if err := r.requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}),
		`select (select count(*) from going_run_steps where run_id = $1::uuid) + (select count(*) from going_run_events where run_id = $1::uuid)`, r.id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if readable {
		if run.Code != http.StatusOK || stored == 0 {
			t.Errorf("%s: bob reads the run as %d with %d stored rows, want 200 and its rows", what, run.Code, stored)
		}
		return
	}
	if missing.Code != http.StatusNotFound || run.Code != missing.Code || run.Body.String() != missing.Body.String() || stored != 0 {
		t.Errorf("%s: bob reads the run as %d %s with %d stored rows; a missing run answers %d %s", what, run.Code, run.Body, stored, missing.Code, missing.Body)
	}
}

type keptRun struct {
	what     string
	run      sourceRun
	readable bool
}

func requireRunsOncePrivate(t *testing.T, rig *privateProjectRig, runs []keptRun) {
	t.Helper()
	rig.makePrivate(t)
	for _, kept := range runs {
		kept.run.requireRead(t, kept.what, kept.readable)
	}
}

// TestARunKeepsTheProjectOfASourceFromBeforeTheKeys: the key fill has not started. A reply that links a source copies
// it through the worker's step; no reply links a direct message or a file of a conversation, so those take the function
// that every collector uses.
func TestARunKeepsTheProjectOfASourceFromBeforeTheKeys(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	runner := newSourceRunner(t, rig)
	issue := rig.issue(t, privateTestProject, "The launch", nil)
	upload := multipartRequest(t, rig.handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "launch.md"}, "launch.md", "text/markdown", []byte("The launch window.\n"), "alice")
	requireTaken(t, "upload the document", upload, http.StatusCreated)
	document := decodeBody[artifactUploadResponse](t, upload).Artifact
	question := rig.openAsk(t, issue)
	comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
	message := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "The launch message."}, "alice"))
	const direct, file, version = "9e000000-0000-4000-8000-000000000001", "9e000000-0000-4000-8000-000000000002", "9e000000-0000-4000-8000-000000000003"
	const writer = `{"kind":"session","id":"ses-launch","project":"` + privateTestProject + `"}`
	seedExec(t, rig.database, "a direct message", `insert into messages (id, target, author, body) values ($1, 'session:ses-reader', $2, 'The direct launch message.')`, direct, writer)
	seedExec(t, rig.database, "a file of a conversation", `insert into artifacts (id, session_id, slug, name, kind, created_by, ref_key)
		values ($1, 'ses-launch', 'launch', 'launch.txt', 'file', $2, 'agent/ses-launch/launch')`, file, writer)
	seedExec(t, rig.database, "the file's version", `insert into artifact_versions (id, artifact_id, number, authors) values ($1, $2, 1, jsonb_build_array($3::jsonb))`, version, file, writer)

	var runs []keptRun
	ctx := store.WithSystemWork(t.Context())
	pool := rig.served.deps.Store.Pool
	for _, source := range []struct{ name, table, id, link string }{
		{"a question", "asks", question, "dispatch://" + issue + "/ask/" + question},
		{"a document", "artifacts", document.ID, "dispatch://" + issue + "/artifact/" + document.Slug},
		{"a comment", "comments", comment, "dispatch://" + issue + "/comment/" + comment},
		{"a message on an issue", "messages", message, "dispatch://" + issue + "/message/" + message},
		{"a direct message", "messages", direct, ""},
		{"a file of a conversation", "artifacts", file, ""},
	} {
		empty := func() {
			emptySourceKeys(t, rig.database, source.table, source.id)
			if source.id == file {
				emptySourceKeys(t, rig.database, "artifact_versions", version)
			}
			requireSourceProject(t, rig.database, source.table, source.id, "")
		}
		unknown := store.SourceOf(source.table, source.id, displaymodel.SearchProtection{})
		words := "The run read " + source.name + "."

		empty()
		control := runner.start(t)
		var before goingCopyProtection
		addBeforeKeys(&before, unknown)
		if err := keepGoingCopyProtection(ctx, pool, keepGoingRunProtection, control.id, before); err != nil {
			t.Fatal(err)
		}
		control.write(t, words)
		control.end(t)
		runs = append(runs, keptRun{"control: " + source.name, control, true})

		empty()
		run := runner.start(t)
		if source.link != "" {
			if err := run.reply(t, "It is all described [plainly here]("+source.link+")."); err != nil {
				t.Fatalf("reply with a link to %s: %v", source.name, err)
			}
		} else {
			var protection goingCopyProtection
			protection.add(unknown)
			if err := rig.served.fillGoingSources(ctx, &protection); err != nil {
				t.Fatalf("fill %s: %v", source.name, err)
			}
			if err := keepGoingCopyProtection(ctx, pool, keepGoingRunProtection, run.id, protection); err != nil {
				t.Fatalf("keep a copy of %s: %v", source.name, err)
			}
			run.write(t, words)
		}
		if got := run.copied(t); !slices.Equal(got, []string{privateTestProject}) {
			t.Errorf("the run that copied %s names the projects %v, want the source's own", source.name, got)
		}
		requireSourceProject(t, rig.database, source.table, source.id, privateTestProject)
		run.end(t)
		runs = append(runs, keptRun{source.name, run, false})
	}
	requireRunsOncePrivate(t, rig, runs)
}

// TestARunKeepsTheProjectThatAnOldWriterNotedElsewhere: the key fill is paused, and the message itself notes no project.
// The control stores the keys of such a message without its writer's session, and then a run copies it.
func TestARunKeepsTheProjectThatAnOldWriterNotedElsewhere(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	runner := newSourceRunner(t, rig)
	seedExec(t, rig.database, "the pause of the key fill", `update key_fill_control set paused = true`)
	const copied, alone = "9e000000-0000-4000-8000-000000000011", "9e000000-0000-4000-8000-000000000012"
	withoutTriggers(t, rig.database, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at)
			select n, 'issue.updated', jsonb_build_object('kind', 'session', 'id', 'ses-old') || noted, '{}', false, '2020-01-01'::timestamptz + n * interval '1 second'
			from (values (1, '{}'::jsonb), (2, jsonb_build_object('project', $1::text))) entry (n, noted)`, privateTestProject)
		return err
	})
	for _, id := range []string{copied, alone} {
		withoutTriggers(t, rig.database, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into messages (id, target, author, body)
				values ($1, 'session:ses-reader', '{"kind":"session","id":"ses-old"}', 'The direct launch message.')`, id)
			return err
		})
	}
	ctx := store.WithSystemWork(t.Context())
	keep := func(run sourceRun, source displaymodel.SearchProtection) {
		t.Helper()
		var protection goingCopyProtection
		protection.add(source)
		if err := rig.served.fillGoingSources(ctx, &protection); err != nil {
			t.Fatalf("fill the message: %v", err)
		}
		if err := keepGoingCopyProtection(ctx, rig.served.deps.Store.Pool, keepGoingRunProtection, run.id, protection); err != nil {
			t.Fatalf("keep a copy of the message: %v", err)
		}
	}

	seedExec(t, rig.database, "the keys of the message alone", `update messages set body = body where id = $1`, alone)
	requireSourceProject(t, rig.database, "messages", alone, "")
	control := runner.start(t)
	owner := "session:ses-old"
	keep(control, store.SourceOf("messages", alone, displaymodel.SearchProtection{Owner: &owner, TargetProjectKeys: []string{}}))
	if got := control.copied(t); len(got) != 0 {
		t.Errorf("control: the run names the projects %v, want none", got)
	}
	control.end(t)

	run := runner.start(t)
	keep(run, store.SourceOf("messages", copied, displaymodel.SearchProtection{}))
	run.write(t, "The run read an old message.")
	if got := run.copied(t); !slices.Equal(got, []string{privateTestProject}) {
		t.Errorf("the run that copied the message names the projects %v, want the one that its writer noted", got)
	}
	requireSourceProject(t, rig.database, "messages", copied, privateTestProject)
	run.end(t)
	requireRunsOncePrivate(t, rig, []keptRun{{"a message of an old writer", run, false}})
}

// TestARunKeepsTheMarkOfAMessageWhoseQuestionIsNotThere: while everything is public a run copies what a message says of a
// question that is not stored, and the copy has to stay closed like the message once something is hidden.
func TestARunKeepsTheMarkOfAMessageWhoseQuestionIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	run := newSourceRunner(t, rig).start(t)
	issue := rig.issue(t, brokerTestProject, "The launch", nil)
	const message, question = "9e000000-0000-4000-8000-000000000021", "9e000000-0000-4000-8000-000000000022"
	seedExec(t, rig.database, "a message about a question that is not there", `insert into messages (id, issue_key, author, body)
		values ($1, $2, '{"kind":"system","id":"dispatch-reviewer"}', 'Write question ' || $3 || ' again, so that a reader understands it.')`, message, issue, question)
	if err := run.reply(t, "It is all described [plainly here](dispatch://"+issue+"/message/"+message+")."); err != nil {
		t.Fatalf("reply with a link to the message: %v", err)
	}
	copied := run.copied(t)
	if slices.Sort(copied); !slices.Equal(copied, []string{store.NobodyTarget, brokerTestProject}) {
		t.Errorf("the run that copied the message names the projects %v, want the message's own and %s", copied, store.NobodyTarget)
	}
}

// TestARunKeepsNoCopyOfASourceThatCannotBeFilled: a transaction that holds the source ends the step with an error, and
// the same step succeeds once it has ended.
func TestARunKeepsNoCopyOfASourceThatCannotBeFilled(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	runner := newSourceRunner(t, rig)
	issue := rig.issue(t, privateTestProject, "The launch", nil)
	comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
	emptySourceKeys(t, rig.database, "comments", comment)
	run := runner.start(t)
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `select from comments where id = $1 for update`, comment); err != nil {
		t.Fatal(err)
	}
	words := "It is all described [plainly here](dispatch://" + issue + "/comment/" + comment + ")."
	requireAgentCode(t, run.reply(t, words), agentwire.CodeCallFailed)
	if kept := countRows(t, rig.database, `select (select count(*) from going_run_steps where run_id = $1::uuid)
		+ (select count(*) from going_run_events where run_id = $1::uuid and name = 'reply')`, run.id); kept != 0 {
		t.Errorf("the refused step kept %d rows, want none", kept)
	}
	if got := run.copied(t); len(got) != 0 {
		t.Errorf("the refused step names the projects %v, want none", got)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := run.reply(t, words); err != nil {
		t.Fatalf("the same step after the holder ended: %v", err)
	}
	if got := run.copied(t); !slices.Equal(got, []string{privateTestProject}) {
		t.Errorf("the second try names the projects %v, want the source's own", got)
	}
}

// TestOnlyASearchWhoseHitsARunCopiesFillsThem holds the short card's search to the owner rules of its own route.
func TestOnlyASearchWhoseHitsARunCopiesFillsThem(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	issue := rig.issue(t, privateTestProject, "The launch", nil)
	comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The astrolabium calibration comment."}, "alice").ID
	emptySourceKeys(t, rig.database, "comments", comment)
	plain := rig.serve(withPerson(brokerRequest(t, http.MethodGet, "/api/v1/search?q=astrolabium+calibration", nil, "", ""), "bob"))
	requireTaken(t, "search without a run", plain, http.StatusOK)
	if !strings.Contains(plain.Body.String(), comment) {
		t.Fatalf("the plain search did not find the comment: %s", plain.Body)
	}
	requireSourceProject(t, rig.database, "comments", comment, "")

	const asking = "/api/v2/going-requests"
	rules := slices.Clone(everyRouteOwnerRules)
	for _, route := range rig.served.routes() {
		if route.Method == http.MethodPost && route.Pattern == asking {
			rules = append(rules, route.OwnerRules...)
		}
	}
	system := store.WithSystemWork(t.Context())
	question, err := rig.served.recordGoingRequest(system, model.Actor{Kind: "user", ID: "bob"}, brokerTestProject, "Explain the calibration")
	if err != nil {
		t.Fatal(err)
	}
	caller := model.BrowserActor("bob")
	answering := store.WithOwnerRules(rig.served.requestContext(withRequestViewer(t.Context(), caller)), "POST "+asking, rules)
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, asking, nil))
	hits, err := rig.served.goingSearchForRequest(origin, "", question.Author, caller, question.ID)(answering, "astrolabium calibration")
	if err != nil || !slices.ContainsFunc(hits, func(hit going.Hit) bool { return hit.Kind == "comment" && hit.ID == comment }) {
		t.Fatalf("the card's search = %+v, %v; want the comment", hits, err)
	}
	requireSourceProject(t, rig.database, "comments", comment, privateTestProject)
	if _, err := appendGoingEvent(system, rig.database.Pool, question.ID, going.Text(hits[0].Snippet)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(system, rig.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	stream := func(id string) *httptest.ResponseRecorder {
		return rig.serve(withPerson(brokerRequest(t, http.MethodGet, asking+"/"+id+"/stream", nil, "", ""), "bob"))
	}
	requireTaken(t, "read the card before the project is private", stream(question.ID), http.StatusOK)
	rig.makePrivate(t)
	if hidden, missing := stream(question.ID), stream(missingResult); hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("the card answers %d %s once its hit is private; a missing card answers %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

// TestAPlanKeepsTheProjectOfAQuestionFromBeforeTheKeys: the plan's transaction holds the run, so the question is
// filled between two tries of it.
func TestAPlanKeepsTheProjectOfAQuestionFromBeforeTheKeys(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the question is filled first", true: "control: the question needs no protection"}[control], func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			runner := newSourceRunner(t, rig)
			shown := rig.issue(t, brokerTestProject, "The public target", nil)
			question := rig.openAsk(t, rig.issue(t, privateTestProject, "The launch", nil))
			emptySourceKeys(t, rig.database, "asks", question)
			run := runner.start(t)
			ctx := store.WithSystemWork(t.Context())
			proposal := agentwire.PlanProposal{Summary: "Rename the public target", Changes: []agentwire.PlanChange{e4Rename(t, shown, "The proposed title")}}
			tries := 0
			if err := rig.served.withGoingSources(ctx, func() error {
				tries++
				return goingrun.WithLeasedPlan(ctx, rig.database.Pool, run.id, run.token, func(tx pgx.Tx) (int, error) {
					held, err := goingrun.Read(ctx, tx, run.id, "bob")
					if err != nil {
						return 0, err
					}
					backend, err := rig.served.goingPlanBackend(ctx, tx, model.BrowserActor("bob"))
					if err != nil {
						return 0, err
					}
					if _, err := backend.ask(ctx, question); err != nil {
						return 0, err
					}
					if control {
						backend.protection = goingCopyProtection{}
						addBeforeKeys(&backend.protection, displaymodel.SearchProtection{})
					}
					plan, _, err := goingplan.KeepPlan(ctx, tx, run.id, "bob", 1, proposal, func() (goingplan.Plan, error) {
						return goingplan.Build(ctx, held, proposal, backend)
					})
					if err != nil {
						return 0, err
					}
					return plan.Number, keepGoingPlanProtection(ctx, tx, run.id, plan.Number, backend.protection)
				}, func(pgx.Tx) error { return nil })
			}); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 2, true: 1}[control]; tries != want {
				t.Errorf("the plan was tried %d times, want %d", tries, want)
			}
			rig.makePrivate(t)
			want := http.StatusNotFound
			if control {
				want = http.StatusOK
			}
			requireTaken(t, "read the plan once its question is private",
				rig.serve(withPerson(brokerRequest(t, http.MethodGet, commandBarRuns+"/"+run.id+"/plan", nil, "", ""), "bob")), want)
		})
	}
}

type replacedRoster struct{ sessions atomic.Value }

func (l *replacedRoster) serve(t *testing.T) string {
	t.Helper()
	l.sessions.Store(`[]`)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(l.sessions.Load().(string)))
	}))
	testcleanup.Add(t, envoy.Close)
	return envoy.URL
}

// TestARostersTitlesAreCopiedOnlyWithTheirProtection: a session from before the release has no row until the fill
// reads its events. One that wrote nothing gets no row at all, so the run names it by its id alone.
func TestARostersTitlesAreCopiedOnlyWithTheirProtection(t *testing.T) {
	t.Parallel()
	roster := &replacedRoster{}
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	claimed := rig.issue(t, brokerTestProject, "A public claim", nil)
	withoutTriggers(t, rig.database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at)
			select 900000 + n, 'session.updated', jsonb_build_object('kind', 'session', 'id', id, 'project', $1::text, 'origin', jsonb_build_object('session_title', title)),
				'{}', false, '2026-01-01' from (values (1, 'ses-listed', 'The listed launch'), (2, 'ses-gone', 'The departed launch')) old (n, id, title)`, privateTestProject); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into session_titles (session_id, title, titled_at) values ('ses-gone', 'The departed launch', '2026-01-01')`)
		return err
	})
	var runs []keptRun
	for _, session := range []struct {
		what, listed, claim, shows, omits string
		private                           bool
	}{
		{"a listed session without a row", `[{"session_id":"ses-listed","title":"The listed launch","last_seen":100}]`, "", "The listed launch", "The departed launch", true},
		{"a session without a row or an event", `[{"session_id":"ses-silent","title":"The silent launch","last_seen":100}]`, "", "ses-silent", "The silent launch", false},
		{"the stored title of a departed session", `[]`, "ses-gone", "The departed launch", "The listed launch", true},
	} {
		roster.sessions.Store(session.listed)
		expireStoredRoster(t, rig.served)
		if session.claim != "" {
			seedExec(t, rig.database, "the departed session's claim", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, claimed, session.claim)
		}
		run := runner.start(t)
		if body := run.read(t, agentwire.ReadRoster, `{}`); !strings.Contains(body, session.shows) || strings.Contains(body, session.omits) {
			t.Errorf("%s: the roster holds %s, want %q without %q", session.what, body, session.shows, session.omits)
		}
		if got := run.copied(t); slices.Contains(got, privateTestProject) != session.private {
			t.Errorf("%s: the run names the projects %v, want %s among them: %t", session.what, got, privateTestProject, session.private)
		}
		run.end(t)
		runs = append(runs, keptRun{session.what, run, !session.private})
	}
	requireRunsOncePrivate(t, rig, runs)
}

// TestARunKeepsNoProjectOfASessionThatItsRosterLeftOut: the roster shows a run at most 50 sessions, and lists more. The
// control reads a roster that shows the same session, and keeps its project.
func TestARunKeepsNoProjectOfASessionThatItsRosterLeftOut(t *testing.T) {
	t.Parallel()
	const leftOut = "zz-past-the-cut"
	roster := &replacedRoster{}
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	seedExec(t, rig.database, "the sessions", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		select 'ses-' || lpad(n::text, 2, '0'), $1::text, true, array[$1::text] from generate_series(1, 50) n
		union all select $3::text, $2::text, true, array[$2::text]`, brokerTestProject, privateTestProject, leftOut)
	last := `{"session_id":"` + leftOut + `","title":"The hidden launch","last_seen":300}`
	rows := []string{last}
	for n := range 50 {
		rows = append(rows, fmt.Sprintf(`{"session_id":"ses-%02d","title":"An open launch","last_seen":200}`, n+1))
	}
	read := func(run sourceRun) string {
		t.Helper()
		answer, err := run.client.Call(t.Context(), agentwire.CallRequest{Run: run.id, LeaseToken: run.token, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("read the roster = %d %s, %v", answer.Status, answer.Body, err)
		}
		return string(answer.Body)
	}
	var runs []keptRun
	for _, listed := range []struct {
		what, sessions string
		shown          bool
	}{
		{"control: a roster that shows the session", "[" + last + "]", true},
		{"a roster that leaves the session out", "[" + strings.Join(rows, ",") + "]", false},
	} {
		roster.sessions.Store(listed.sessions)
		expireStoredRoster(t, rig.served)
		run := runner.start(t)
		if body := read(run); strings.Contains(body, leftOut) != listed.shown {
			t.Fatalf("%s: the roster holds %s, naming %s: want %t", listed.what, body, leftOut, listed.shown)
		}
		run.write(t, "The launches are listed.")
		if got := run.copied(t); slices.Contains(got, privateTestProject) != listed.shown {
			t.Errorf("%s: the run names the projects %v, want %s among them: %t", listed.what, got, privateTestProject, listed.shown)
		}
		runs = append(runs, keptRun{listed.what, run, !listed.shown})
	}
	requireRunsOncePrivate(t, rig, runs)
	if body := read(runs[1].run); strings.Contains(body, leftOut) {
		t.Errorf("once the project is private, the roster holds %s", body)
	}
}

// TestEveryReadOfTheAgentKeepsTheProjectsThatItsAnswerShows goes over the routes that goingAgentReadRoute admits, so a
// route added there fails until it has its reads here. A read that shows nothing says that no answer of the route holds
// an item of a project.
func TestEveryReadOfTheAgentKeepsTheProjectsThatItsAnswerShows(t *testing.T) {
	t.Parallel()
	roster := &replacedRoster{}
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	const goal = "launch-goal"
	requireTaken(t, "write the priority", rig.asPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": goal, "title": "Launch"}), http.StatusCreated)
	hidden := rig.issue(t, privateTestProject, "The hidden launch", nil)
	below := rig.issue(t, brokerTestProject, "Below the launch", map[string]any{"parent": hidden})
	blocked := rig.issue(t, brokerTestProject, "Blocked by the launch", map[string]any{"blocked_by": []string{hidden}})
	seedExec(t, rig.database, "the listed session", `insert into agent_sessions (id, target_project_keys) values ('ses-launch', array[$1::text])`, privateTestProject)
	roster.sessions.Store(`[{"session_id":"ses-launch","title":"The launch session","last_seen":100}]`)
	expireStoredRoster(t, rig.served)
	for snapshot, project := range map[int]string{904: privateTestProject, 905: brokerTestProject} {
		seedLaunchPad(t, rig.database, project, snapshot)
	}
	change := func(fields map[string]any) func() {
		return func() {
			requireTaken(t, fmt.Sprintf("change the hidden issue: %v", fields), rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, fields), http.StatusOK)
		}
	}

	type read struct {
		what, tool, arguments string
		before                func()
		shows                 string
	}
	reads := map[string][]read{
		"/api/v1/whoami": {{what: "the caller alone", tool: "dispatch_whoami"}},
		"/api/v1/limits": {{what: "the server's limits", tool: "dispatch_limits"}},
		"/api/v1/agents": {{what: "a session's title", tool: agentwire.ReadRoster, shows: "The launch session"}},
		"/api/v2/priorities": {
			{what: "work under no priority", tool: "dispatch_priorities", before: change(map[string]any{"status": "in_progress"}), shows: `"` + privateTestProject + `":1`},
			{what: "work under a priority", tool: "dispatch_priorities", before: change(map[string]any{"advances": []string{goal}}), shows: `"in_progress":1`},
			{what: "work of a priority in the backlog", tool: "dispatch_priorities", before: change(map[string]any{"status": "backlog"}), shows: `"` + goal + `":1`},
		},
		"/api/v2/issues/{key}": {
			{what: "an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + hidden + `"}`, shows: "The hidden launch"},
			{what: "the issue above an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + below + `"}`, shows: hidden},
			{what: "the blocker of an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + blocked + `"}`, shows: hidden},
		},
		"/api/v2/projects/{key}/issues": {
			{what: "the issues of a project", tool: agentwire.ReadProgress, arguments: `{"project":"` + privateTestProject + `"}`, shows: "The hidden launch"},
			{what: "the parent and the blocker of listed issues", tool: agentwire.ReadProgress, arguments: `{"project":"` + brokerTestProject + `"}`, shows: hidden},
		},
		"/api/v2/projects/{key}/architecture": {
			{what: "the components of a project", tool: agentwire.ReadArchitecture, arguments: `{"project":"` + privateTestProject + `"}`, shows: "The launch pad"},
			{what: "an issue of no component, below a priority that its row does not show", tool: agentwire.ReadArchitecture, before: change(map[string]any{"priority": 1}), arguments: `{"project":"` + brokerTestProject + `"}`},
			{what: "the parent of an issue under a component", tool: agentwire.ReadArchitecture, before: func() {
				requireTaken(t, "attach the issue", patchComponents(t, rig.handler, below, map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)
			}, arguments: `{"project":"` + brokerTestProject + `"}`, shows: hidden},
		},
	}
	under := rig.served.agentReads
	var served atomic.Value
	rig.served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		under.ServeHTTP(w, r)
		served.Store(r.Pattern)
	})
	var runs []keptRun
	for _, route := range rig.served.routes() {
		if route.Method != http.MethodGet || !goingAgentReadRoute(route.Pattern) {
			continue
		}
		if len(reads[route.Pattern]) == 0 {
			t.Errorf("the agent may read %s, and this test reads no answer of it", route.Pattern)
		}
		for _, read := range reads[route.Pattern] {
			if read.before != nil {
				read.before()
			}
			run := runner.start(t)
			arguments := read.arguments
			if arguments == "" {
				arguments = `{}`
			}
			body := run.read(t, read.tool, arguments)
			if got := served.Load(); got != http.MethodGet+" "+route.Pattern {
				t.Errorf("%s: the agent read %v, want %s", read.what, got, route.Pattern)
			}
			if !strings.Contains(body, read.shows) {
				t.Errorf("%s: %s answers %s, want %q", read.what, route.Pattern, body, read.shows)
			}
			if got := run.copied(t); slices.Contains(got, privateTestProject) != (read.shows != "") {
				t.Errorf("%s: the run names the projects %v after %s, want %s among them: %t", read.what, got, route.Pattern, privateTestProject, read.shows != "")
			}
			run.end(t)
			runs = append(runs, keptRun{route.Pattern + ", " + read.what, run, read.shows == ""})
		}
	}
	requireRunsOncePrivate(t, rig, runs)
}
