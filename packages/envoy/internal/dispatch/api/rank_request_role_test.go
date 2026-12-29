package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	rankOutsider = "erin@example.com"
	rankLimited  = "carol@example.com"
)

type rankReader struct {
	login   string
	insider bool
}

var rankReaders = []rankReader{{brokerTestPerson, true}, {rankOutsider, false}, {rankLimited, false}}

func newRankRig(t *testing.T) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, rankOutsider, "full", "")
	seedMember(t, rig.database, rig.deps, rankLimited, "restricted", brokerTestProject)
	return rig
}

func routesOnRequests(t *testing.T, database *store.Store, served *server, names ...string) http.Handler {
	t.Helper()
	deps := served.deps
	deps.Store = storetest.Request(t, database)
	onRequests := map[string]http.HandlerFunc{}
	for _, route := range directServer(deps).routes() {
		onRequests[route.Method+" "+route.Pattern] = route.Handler
	}
	mux := http.NewServeMux()
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		answer := onRequests[name]
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.callerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", name, err)
				return
			}
			answer(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})))
		}
		mux.HandleFunc(name, served.routeHandler(route))
	}
	return mux
}

func rankOutsiderOn(t *testing.T, rig *privateProjectRig) (*store.Pool, store.Viewer) {
	t.Helper()
	return storetest.Request(t, rig.database).Pool, store.Viewer{Person: rankOutsider, Sees: []string{brokerTestProject}, Open: true}
}

func TestTheRankOrderReadCountsAnIssueThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	a := rig.issue(t, brokerTestProject, "First on the board", nil)
	b := rig.issue(t, brokerTestProject, "Second on the board", nil)
	c := rig.issue(t, brokerTestProject, "Last on the board", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden and first of all", map[string]any{"blocked_by": []string{c}})
	for key, rank := range map[string]string{a: "m", b: "n", c: "o", hidden: "a"} {
		setBoardRank(t, rig.database, key, rank)
	}
	seedExec(t, rig.database, "three issues to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b, hidden})
	rig.makePrivate(t)
	requireTaken(t, "move the last issue to todo", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"status": "todo"}), http.StatusOK)
	published := rankOrderPublications(t, rig.database, brokerTestProject)
	if len(published) == 0 {
		t.Fatal("the move published no order")
	}
	committed := published[len(published)-1].Payload.RankOrder
	if want := []string{c, a, b}; !slices.Equal(committed.Keys, want) {
		t.Fatalf("the published order is %v, want %v", committed.Keys, want)
	}

	seedExec(t, rig.database, "close the stored revisions to requests", `alter table delivery_rank_project_revisions enable row level security`)
	handler := routesOnRequests(t, rig.database, rig.served, "GET /api/v2/projects/{key}/rank-order")
	for _, reader := range rankReaders {
		answer := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+brokerTestProject+"/rank-order", nil, reader.login)
		requireTaken(t, "read the order as "+reader.login, answer, http.StatusOK)
		read := decodeBody[projectRankOrderAnswer](t, answer)
		if read.Revision != committed.Revision || !slices.Equal(read.Keys, committed.Keys) {
			t.Errorf("%s reads %+v, want the published order %v at revision %d", reader.login, read, committed.Keys, committed.Revision)
		}
		if strings.Contains(answer.Body.String(), privateTestProject) {
			t.Errorf("%s reads the name of the private project: %s", reader.login, answer.Body)
		}
		own := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+privateTestProject+"/rank-order", nil, reader.login)
		if !reader.insider {
			requireTaken(t, "read the private project's order as "+reader.login, own, http.StatusNotFound)
			continue
		}
		requireTaken(t, "read the private project's order as "+reader.login, own, http.StatusOK)
		if read := decodeBody[projectRankOrderAnswer](t, own); !slices.Equal(read.Keys, []string{hidden}) {
			t.Errorf("%s reads the private project's order %v, want %v", reader.login, read.Keys, []string{hidden})
		}
	}

	requests, outsider := rankOutsiderOn(t, rig)
	ctx := store.WithViewer(t.Context(), outsider)
	if err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, brokerTestProject)
		if err == nil && slices.Equal(order.Keys, committed.Keys) {
			t.Errorf("with the reader's own rights the order is %v too, so this test cannot tell whose rights read it", order.Keys)
		}
		return err
	}); err != nil {
		t.Fatalf("read the order with the reader's own rights: %v", err)
	}
}

func TestARankOrderReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/projects/" + privateTestProject + "/rank-order"
	for _, test := range []struct {
		login       string
		neverSigned bool
	}{
		{"the server's login", false}, {"a request", false},
		{"the server's login", true}, {"a request", true},
	} {
		name := test.login + " for a member"
		if test.neverSigned {
			name = test.login + " for the token of a person who never signed in"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			token := ""
			if test.neverSigned {
				token = personalTokenOwnedBy(t, rig.database, snapshotReader, model.ScopePerson)
			} else {
				seedSnapshotReader(t, rig.database)
			}
			key := rig.issue(t, privateTestProject, "In the order that the reader loses", nil)
			seedExec(t, rig.database, "an issue to do", `update issues set status = 'todo' where key = $1`, key)
			handler := rig.handler
			if test.login == "a request" {
				handler = routesOnRequests(t, rig.database, rig.served, "GET /api/v2/projects/{key}/rank-order")
			}
			read := func(reader string) *httptest.ResponseRecorder {
				if reader == snapshotReader && test.neverSigned {
					return tokenRequest(t, handler, http.MethodGet, path, nil, token, "")
				}
				return dispatchRequest(t, handler, http.MethodGet, path, nil, reader)
			}
			requireOrder := func(reader string) {
				t.Helper()
				answer := read(reader)
				requireTaken(t, "read the order as "+reader, answer, http.StatusOK)
				if order := decodeBody[projectRankOrderAnswer](t, answer); !slices.Equal(order.Keys, []string{key}) {
					t.Fatalf("%s reads the order %v, want %v", reader, order.Keys, []string{key})
				}
			}
			requireOrder(snapshotReader)

			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			hook.armed.Store(true)
			lost := read(snapshotReader)
			if !hook.ran.Load() {
				t.Fatalf("the read asked nothing of what its caller sees, so nothing was taken from it: %d %s", lost.Code, lost.Body)
			}
			if lost.Code != http.StatusNotFound || !strings.Contains(lost.Body.String(), "PROJECT_NOT_FOUND") || strings.Contains(lost.Body.String(), key) {
				t.Errorf("%s, who lost %s after the gate, reads %d %s, want 404 PROJECT_NOT_FOUND", snapshotReader, privateTestProject, lost.Code, lost.Body)
			}
			requireOrder(brokerTestPerson)
		})
	}
}

func TestAPlanAnnouncesTheMergeThatItBindsToAnIssueThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			enablePlannedBlockerDelivery(t, rig.database)
			rig.serveRepositoryRead(protectedDeliveryRepo)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), protectedDeliveryRepo)
			joined := newRule7Issue(t, rig, "Merged into the bound pull request")
			seedExec(t, rig.database, "a private project", `
				insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`)
			seedExec(t, rig.database, "its issue to do", `
				insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('HID-1', 'HID', 1, 'Hidden', 'todo', '{"kind":"user","id":"alice"}', 'a')`)
			seedExec(t, rig.database, "its blocker", `insert into issue_links (issue_key, kind, target_key) values ('HID-1', 'blocked_by', $1)`, joined)
			now := time.Now().UTC()
			bound := delivery.PullRequestHead{
				Repo: protectedDeliveryRepo, Number: 73, HeadSHA: deliveryHeadSHA(73), HeadRef: "legion/work-73", BaseRef: "main",
				State: "merged", MergeCommitSHA: strings.Repeat("9b", 20), MergedAt: &now, AttributionSource: "none",
				VerifiedHeadRepository: protectedDeliveryRepo, EventAt: &now, CheckedAt: &now,
			}
			source := bound
			source.Number, source.HeadSHA, source.HeadRef, source.MergeCommitSHA = 74, deliveryHeadSHA(74), "legion/work-74", bound.HeadSHA
			source.IssueKey, source.AttributionSource, source.AttributionComplete = &joined, "title", true
			for _, head := range []delivery.PullRequestHead{bound, source} {
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, withTestPullIDs(head)); err != nil {
					t.Fatalf("store %s#%d: %v", head.Repo, head.Number, err)
				}
			}
			rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			wantStatus(t, "read the hidden issue as the plan's writer", rig.serve(rig.request(t, apiRoute{routeRow: routeRow{
				Method: http.MethodGet, Pattern: "/api/v2/issues/HID-1",
			}}, tourRequest{As: rig.daemon}, "")), http.StatusNotFound)
			type hidden struct{ Revision, Notices int64 }
			readHidden := func() (read hidden) {
				t.Helper()
				if err := rig.database.Pool.QueryRow(t.Context(), `select `+store.StoredProjectRankRevision("'HID'")+`,
					(select count(*) from events where issue_key = 'HID-1' and type = $1)`, model.IssueEligibilityChangedEventType).
					Scan(&read.Revision, &read.Notices); err != nil {
					t.Fatal(err)
				}
				return read
			}
			before := readHidden()

			answer := httptest.NewRecorder()
			routesOnRequests(t, rig.database, rig.served, "PUT /api/"+version+"/issues/{key}/plans/{id}").ServeHTTP(answer,
				rig.request(t, apiRoute{routeRow: routeRow{
					Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + "/plans/" + uuid.NewString(),
				}}, tourRequest{As: rig.daemon, Body: map[string]any{
					"source": "default", "generation": 2,
					"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": protectedDeliveryRepo, "pull_request": bound.Number}},
				}}, ""))
			wantStatus(t, "select a plan that binds the merge", answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), "HID") {
				t.Errorf("the plan's answer names the hidden project: %s", answer.Body)
			}
			if after := readHidden(); after.Notices != before.Notices+1 || after.Revision <= before.Revision {
				t.Errorf("the hidden issue has %d notices and its project's order revision %d, want one more than %d and a later one than %d",
					after.Notices, after.Revision, before.Notices, before.Revision)
			}
		})
	}
}

func TestARequestsMergePublishesTheOrderOfAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, rights := range []struct {
		name, change string
		published    bool
	}{
		{"with the function's owner's rights", "", true},
		{"with the writer's rights", `alter function delivery_rank_queue_inputs() security invoker;
			grant execute on function delivery_rank_order_projects(text[]) to dispatch_app;
			grant select, insert, update, delete on delivery_rank_order_wakes to dispatch_app`, false},
	} {
		t.Run(rights.name, func(t *testing.T) {
			t.Parallel()
			rig := newRankRig(t)
			enablePlannedBlockerDelivery(t, rig.database)
			blocker := rig.issue(t, brokerTestProject, "Blocks a hidden issue", nil)
			first := rig.issue(t, privateTestProject, "Hidden and waiting", map[string]any{"blocked_by": []string{blocker}})
			second := rig.issue(t, privateTestProject, "Hidden and behind it", nil)
			for key, rank := range map[string]string{blocker: "c", first: "a", second: "b"} {
				setBoardRank(t, rig.database, key, rank)
			}
			seedExec(t, rig.database, "three issues to do", `update issues set status = 'todo' where key = any($1)`, []string{blocker, first, second})
			rig.makePrivate(t)
			seedExec(t, rig.database, "forget the orders staged so far", `delete from delivery_rank_order_wakes`)
			if rights.change != "" {
				seedExec(t, rig.database, "give the trigger "+rights.name, rights.change)
			}
			before := len(rankOrderPublications(t, rig.database, privateTestProject))

			requests, outsider := rankOutsiderOn(t, rig)
			if _, err := requests.Exec(store.WithViewer(t.Context(), outsider), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete)
				values ($1, 7, $2, 'legion/work', 'main', 'merged', $3, $4, true)`,
				protectedDeliveryRepo, deliveryHeadSHA(7), strings.Repeat("9b", 20), blocker); err != nil {
				t.Fatalf("store the merge as a request: %v", err)
			}
			deps := rig.served.deps
			deps.Store = storetest.Request(t, rig.database)
			publisher := directServer(deps)
			for more := true; more; {
				var err error
				if more, err = publisher.publishPendingRankOrder(t.Context()); err != nil {
					t.Fatalf("publish the staged orders: %v", err)
				}
			}

			published := rankOrderPublications(t, rig.database, privateTestProject)[before:]
			if !rights.published {
				if len(published) != 0 {
					t.Fatalf("the merge published %+v for the private project, so this test cannot tell whose rights staged it", published)
				}
				return
			}
			if want := []string{first, second}; len(published) != 1 || !slices.Equal(published[0].Payload.RankOrder.Keys, want) {
				t.Fatalf("the merge published %+v for the private project, want one order %v", published, want)
			}
		})
	}
}

func TestARunOfAListReadsTheRankRevisionsOfItsReader(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	revised := rig.issue(t, brokerTestProject, "Holds a revision", nil)
	unrevised := rig.issue(t, brokerTestProject, "Holds no revision", nil)
	hidden := rig.issue(t, privateTestProject, "Holds a hidden revision", nil)
	rig.makePrivate(t)
	storeRankRevisions(t, rig, map[string]int64{revised: 4100041, hidden: 9700097})
	requests := storetest.Request(t, rig.database).Pool
	seen := map[string]int64{revised: 4100041, unrevised: 0}
	every := maps.Clone(seen)
	every[hidden] = 9700097
	for _, reader := range []struct {
		name   string
		pool   *store.Pool
		viewer store.Viewer
		want   map[string]int64
	}{
		{"a member off the private project", requests, store.Viewer{Person: rankOutsider, Sees: []string{brokerTestProject}, Open: true}, seen},
		{"a member of the private project", requests, store.Viewer{Person: brokerTestPerson, Sees: []string{brokerTestProject, privateTestProject}, Open: true}, every},
		{"the server's own login", rig.database.Pool, store.Viewer{}, every},
	} {
		ctx := store.WithViewer(t.Context(), reader.viewer)
		keys := slices.Sorted(maps.Keys(reader.want))
		run := newIssueRun(keys)
		if err := pgx.BeginTxFunc(ctx, reader.pool, readOneSnapshot, func(tx pgx.Tx) error {
			batch := &pgx.Batch{}
			run.queue(batch)
			return tx.SendBatch(ctx, batch).Close()
		}); err != nil {
			t.Fatalf("%s reads a run: %v", reader.name, err)
		}
		got := map[string]int64{}
		for index, key := range keys {
			var row issueSummaryRow
			run.fill(index+1, brokerTestProject, &row)
			got[key] = *row.issue.RankRevision
		}
		if !maps.Equal(got, reader.want) {
			t.Errorf("%s reads the revisions %v, want %v", reader.name, got, reader.want)
		}
	}
}

func TestIssueReadsAnswerTheRankRevisionsThatTheirReaderSees(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	revised := rig.issue(t, brokerTestProject, "Holds a revision", nil)
	unrevised := rig.issue(t, brokerTestProject, "Holds no revision", nil)
	hidden := rig.issue(t, privateTestProject, "Holds a hidden revision", nil)
	rig.makePrivate(t)
	storeRankRevisions(t, rig, map[string]int64{revised: 4100041, hidden: 9700097})
	seen := map[string]int64{revised: 4100041, unrevised: 0}
	every := maps.Clone(seen)
	every[hidden] = 9700097
	handler := routesOnRequests(t, rig.database, rig.served, "GET /api/v2/issues", "GET /api/v1/issues/{key}", "GET /api/v2/issues/{key}")
	for _, reader := range rankReaders {
		want := seen
		if reader.insider {
			want = every
		}
		for _, target := range []string{"/api/v2/issues", "/api/v2/issues?sort=rank", "/api/v2/issues?status=triage"} {
			answer := dispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
			requireTaken(t, "read "+target+" as "+reader.login, answer, http.StatusOK)
			var listed struct{ Items []displaymodel.IssueSummary }
			if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode %s: %v", target, err)
			}
			got := map[string]int64{}
			for _, issue := range listed.Items {
				if issue.RankRevision == nil {
					t.Fatalf("%s answers %s with no revision: %s", target, issue.Key, answer.Body)
				}
				got[issue.Key] = *issue.RankRevision
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s as %s answers the revisions %v, want %v", target, reader.login, got, want)
			}
		}
		for key, revision := range want {
			for _, version := range []string{"v1", "v2"} {
				target := "/api/" + version + "/issues/" + key
				answer := dispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
				requireTaken(t, "read "+target+" as "+reader.login, answer, http.StatusOK)
				read := decodeBody[struct {
					RankRevision *int64 `json:"rank_revision"`
				}](t, answer)
				if read.RankRevision == nil || *read.RankRevision != revision {
					t.Errorf("%s as %s answers %s, want the revision %d", target, reader.login, answer.Body, revision)
				}
			}
		}
	}
}

func storeRankRevisions(t *testing.T, rig *privateProjectRig, revisions map[string]int64) {
	t.Helper()
	seedExec(t, rig.database, "forget the revisions of the setup", `delete from delivery_rank_issue_revisions`)
	for key, revision := range revisions {
		seedExec(t, rig.database, "the revision of "+key, `insert into delivery_rank_issue_revisions (issue_key, revision) values ($1, $2)`, key, revision)
	}
	seedExec(t, rig.database, "close the stored revisions to requests", `alter table delivery_rank_issue_revisions enable row level security`)
}
