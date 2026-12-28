package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAbsentHeldProjectGoingKeepsAuthorOnlyReadsAndNoProjectPrivacy(t *testing.T) {
	t.Parallel()
	const answerText = "Observed answer under a missing held project."
	answerer := &fakeAnswerer{frames: []going.Event{
		going.Text(answerText),
		going.End(7, 0),
	}}
	rig := newBrokerTokenRigOn(t, testServerOptions{answerer: answerer})
	caller := newBrokerCaller(t)
	const token = "a-token-holding-missing-brk"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedMember(t, rig.database, rig.deps, brokerTestPerson, "full", "")
	seedMember(t, rig.database, rig.deps, "carol@example.com", "full", "")
	seedMember(t, rig.database, rig.deps, "dave@example.com", "restricted", "")

	var brkExists bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from projects where key = $1)`, brokerTestProject).Scan(&brkExists); err != nil || brkExists {
		t.Fatalf("fixture project %s exists=%t (%v), want absent", brokerTestProject, brkExists, err)
	}

	response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/going-requests", token, map[string]any{
		"words": "What is going on across Dispatch?",
	}))
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/going-requests with absent held project: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	created := decodeBody[askedRun](t, response)
	if created.Project != "" {
		t.Fatalf("created request project = %q, want empty", created.Project)
	}

	var storedProject, storedOwner, writerProject, writerOrigin string
	var storedParties []string
	var writerDecides bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(project_key, ''), coalesce(owner, ''), parties, coalesce(writer_project, ''), writer_decides, coalesce(writer_origin, '')
		from going_requests where id = $1::uuid
	`, created.ID).Scan(&storedProject, &storedOwner, &storedParties, &writerProject, &writerDecides, &writerOrigin); err != nil {
		t.Fatal(err)
	}
	if storedProject != "" || storedOwner != "session:"+brokerTestSession || !slices.Equal(storedParties, []string{"person:" + brokerTestPerson}) ||
		writerProject != brokerTestProject || !writerDecides || writerOrigin != "missing-project" {
		t.Fatalf("stored going_request project=%q owner=%q parties=%q writer_project=%q writer_decides=%t writer_origin=%q, want no project, the session as owner, its person as the only party, origin=missing-project",
			storedProject, storedOwner, storedParties, writerProject, writerDecides, writerOrigin)
	}

	goingRoutesRig{handler: rig.handler, server: rig.served, database: rig.database}.awaitTerminal(t, created.ID)

	streamPath := "/api/v2/going-requests/" + created.ID + "/stream"
	refsPath := "/api/v1/references?to=" + url.QueryEscape("dispatch://interaction/"+created.ID)

	for _, surface := range []string{streamPath, refsPath} {
		own := rig.serve(caller.presenting(t, http.MethodGet, surface, token, nil))
		if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), answerText) {
			t.Fatalf("author GET %s: status=%d body=%s, want 200 containing answer", surface, own.Code, own.Body.String())
		}
		for _, other := range []string{"carol@example.com", "dave@example.com"} {
			denied := rig.serve(withPerson(brokerRequest(t, http.MethodGet, surface, nil, "", ""), other))
			if denied.Code != http.StatusNotFound || strings.Contains(denied.Body.String(), answerText) {
				t.Fatalf("non-author %s GET %s: status=%d body=%s, want 404 without answer text", other, surface, denied.Code, denied.Body.String())
			}
		}
	}

	requests := storetest.Request(t, rig.database)
	countRow := func(viewer store.Viewer) int {
		t.Helper()
		var n int
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select count(*) from going_requests where id = $1::uuid`, created.ID).Scan(&n); err != nil {
			t.Fatalf("count going_requests as %+v: %v", viewer, err)
		}
		return n
	}
	if n := countRow(store.Viewer{Person: brokerTestPerson, Open: false}); n != 1 {
		t.Fatalf("limited author party count = %d, want 1", n)
	}
	if n := countRow(store.Viewer{Person: "dave@example.com", Open: false}); n != 0 {
		t.Fatalf("limited non-party raw count = %d, want 0", n)
	}
}

// TestARunLeavesOutAProjectThatDoesNotExist: an agent's token can name a project that Dispatch does not have. The control
// is a run that keeps the name: its worker is refused, and once a project is private its own person finds no run.
func TestARunLeavesOutAProjectThatDoesNotExist(t *testing.T) {
	t.Parallel()
	const missing = "NOPE"
	for _, later := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run("a "+later+" project takes the name later", func(t *testing.T) {
			t.Parallel()
			roster := &replacedRoster{}
			rig := newPrivateProjectRig(t, testServerOptions{envoyURL: roster.serve(t)})
			runner := newSourceRunner(t, rig)
			for session, projects := range map[string][]string{"ses-launch": {brokerTestProject, missing}, "ses-secret": {privateTestProject}} {
				if _, err := store.RecordSessionUse(t.Context(), rig.database.Pool, store.SessionUse{Session: session, Person: "carol", Projects: projects, Broker: true}); err != nil {
					t.Fatalf("record the use of %s: %v", session, err)
				}
			}
			roster.sessions.Store(`[{"session_id":"ses-launch","title":"The open launch","last_seen":100},
				{"session_id":"ses-secret","title":"The hidden launch","last_seen":100}]`)
			expireStoredRoster(t, rig.served)
			status := func(run sourceRun) int {
				return rig.serve(withPerson(brokerRequest(t, http.MethodGet, commandBarRuns+"/"+run.id, nil, "", ""), "bob")).Code
			}

			readRoster := func(run sourceRun) (string, error) {
				answer, err := run.client.Call(t.Context(), agentwire.CallRequest{Run: run.id, LeaseToken: run.token, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
				if err == nil && answer.Status != http.StatusOK {
					err = fmt.Errorf("the roster answers %d %s", answer.Status, answer.Body)
				}
				return string(answer.Body), err
			}

			control := runner.start(t)
			if _, err := readRoster(control); err != nil {
				t.Fatal(err)
			}
			seedExec(t, rig.database, "a copy that keeps the missing name",
				`update going_runs set copied_project_keys = array_append(copied_project_keys, $2::text) where id = $1::uuid`, control.id, missing)
			if _, err := readRoster(control); err == nil {
				t.Error("control: the worker of the run that keeps the missing name goes on, want a refusal")
			}

			run := runner.start(t)
			body, err := readRoster(run)
			if err != nil {
				t.Fatal(err)
			}
			for _, title := range []string{"The open launch", "The hidden launch"} {
				if !strings.Contains(body, title) {
					t.Fatalf("the roster holds %s, want %q", body, title)
				}
			}
			require := func(when string, want int) {
				t.Helper()
				if got := run.copied(t); !slices.Equal(got, []string{brokerTestProject, privateTestProject}) {
					t.Errorf("%s: the run names the projects %v, want %s and %s", when, got, brokerTestProject, privateTestProject)
				}
				if code := status(run); code != want {
					t.Errorf("%s: bob reads the run as %d, want %d", when, code, want)
				}
			}
			if _, err := readRoster(run); err != nil {
				t.Errorf("the worker reads on: %v", err)
			}
			run.write(t, "The run goes on.")
			run.end(t)
			require("every project is public", http.StatusOK)

			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			rig.makePrivate(t)
			seedMember(t, rig.database, rig.deps, "bob", "full", privateTestProject)
			require("bob sees the private project", http.StatusOK)
			if code := status(control); code != http.StatusNotFound {
				t.Errorf("control: bob, who sees both of its projects, reads the run that keeps the missing name as %d, want 404", code)
			}

			requireTaken(t, "create the project of the missing name",
				rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": missing, "name": "Later"}), http.StatusCreated)
			if later == model.ProjectPrivate {
				accessWrite(t, rig.database, "make the later project private", func(tx pgx.Tx) error {
					if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, missing, brokerTestPerson, by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, missing, model.ProjectPrivate, by, noWaitRestriction)
					return err
				})
			}
			require("a project has the name", http.StatusOK)

			seedExec(t, rig.database, "take bob off the private project",
				`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = 'bob'`, privateTestProject)
			require("bob lost the private project", http.StatusNotFound)
		})
	}
}

// TestAHiddenProjectStaysInACopy: with the caller's rights, a hidden project looks like a name that no project has.
func TestAHiddenProjectStaysInACopy(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	rig.makePrivate(t)
	requests := storetest.Request(t, rig.database)
	asBob := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true})
	copied := goingCopyProtection{projects: []string{"NOPE", privateTestProject, brokerTestProject}}
	want := []string{brokerTestProject, privateTestProject}

	if got, err := copied.existingProjects(asBob, requests.Pool); err != nil || !slices.Equal(got, want) {
		t.Errorf("on the pool, bob's copy keeps %v, %v; want %v", got, err, want)
	}
	seedExec(t, rig.database, "an agent of the private project", `insert into agent_sessions (id, project_key, placed_by_broker) values ('agent-in-a-copy', $1, true)`, privateTestProject)
	var named goingCopyProtection
	if err := named.addAgents([]byte(`[{"kind":"session","id":"agent-in-a-copy"},{"kind":"session","id":"agent-without-a-row"}]`)); err != nil {
		t.Fatal(err)
	}
	if got, err := named.existingProjects(asBob, requests.Pool); err != nil || !slices.Equal(got, []string{privateTestProject}) {
		t.Errorf("a copy that names an agent keeps %v, %v; want the project that is stored for the agent, %s", got, err, privateTestProject)
	}
	tx, err := requests.Pool.Begin(asBob)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(asBob)
	if got, err := copied.existingProjects(asBob, tx); err != nil || !slices.Equal(got, want) {
		t.Errorf("in a transaction, bob's copy keeps %v, %v; want %v", got, err, want)
	}
	var seen []string
	if err := tx.QueryRow(asBob, copiedProjectsQuery, copied.projects, []string{"agent-in-a-copy"}).Scan(&seen); err != nil || !slices.Equal(seen, []string{brokerTestProject}) {
		t.Errorf("control: with bob's own rights the same question answers %v, %v; want %s alone", seen, err, brokerTestProject)
	}
}
