package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePrioritiesReadSendsTheStoredStatementOnlyOnTheFastPath verifies that readPriorities sends
// the stored membership statement (from priority_members) only on the fast path — an open viewer
// while no project is private — and falls back to the recursive walk (members_spread) whenever any
// project is private, even after the priority_members fill has recorded itself done.
//
// PRIV-1 advances X, PUB-2 is under PRIV-1, and PUB-3 (in_progress) is under PUB-2; PUB-1 advances
// X directly. With every project public, carol's GET /api/v1/priorities sends the stored statement,
// X counts all four issues, and PUB-3 is under X (not in work_under_no_priority). Once PRIV is made
// private, carol (who sees PUB alone) sends the walk, X counts only PUB-1, and PUB-3 is not under X
// (it appears in work_under_no_priority) so the read never tells carol that the hidden PRIV-1
// advances X.
//
// Negative control: bypassing the fast-path gate in readPriorities so the stored statement is sent
// while PRIV is private fails this test on the statement sent (and under class FP, X counts 0
// instead of 1).
func TestThePrioritiesReadSendsTheStoredStatementOnlyOnTheFastPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "carol")
	recorder := &storetest.StatementRecorder{}
	srv := newRLSServer(t, database, rlsServerConfig{requestTracer: recorder})

	for _, project := range []string{"PUB", "PRIV"} {
		srv.asOK(t, "alice", http.MethodPost, "/api/v1/projects",
			map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	const priority = "prio-rls-fast-path"
	createTestPriority(t, srv.handler, map[string]any{"id": priority, "title": "Priority for the fast-path gate"}, "alice")

	file := func(project, title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		return createdIssue(t, "file "+title, srv.as(t, "alice", http.MethodPost, "/api/v1/issues", body)).Key
	}
	priv1 := file("PRIV", "Private root advancing X", nil)
	pub1 := file("PUB", "Public issue advancing X directly", nil)
	pub2 := file("PUB", "Public child of private root", map[string]any{"parent": priv1})
	pub3 := file("PUB", "Public grandchild in flight", map[string]any{"parent": pub2})
	if priv1 != "PRIV-1" || pub1 != "PUB-1" || pub2 != "PUB-2" || pub3 != "PUB-3" {
		t.Fatalf("seeded keys = (%s, %s, %s, %s), want (PRIV-1, PUB-1, PUB-2, PUB-3)", priv1, pub1, pub2, pub3)
	}
	srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+pub3, map[string]any{"status": "in_progress"}, http.StatusOK)
	srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+priv1, map[string]any{"advances": []string{priority}}, http.StatusOK)
	srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+pub1, map[string]any{"advances": []string{priority}}, http.StatusOK)

	fillPriorityMembers(t, database)
	requirePriorityMembersRead(t, srv.served, true, true, "the fast-path gate fixture")

	readAs := func(login string) (displaymodel.Priorities, bool, bool) {
		t.Helper()
		before := len(recorder.Statements())
		body := decodeBody[displaymodel.Priorities](t, srv.asOK(t, login, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK))
		sent := recorder.Statements()[before:]
		var stored, walked bool
		for _, sql := range sent {
			if strings.Contains(sql, "from priority_members m") {
				stored = true
			}
			if strings.Contains(sql, "members_spread as (") {
				walked = true
			}
		}
		return body, stored, walked
	}
	openCount := func(body displaymodel.Priorities) int {
		for _, row := range body.Priorities {
			if row.ID == priority {
				total := 0
				for _, count := range row.Work.ByStatus {
					total += count
				}
				return total
			}
		}
		t.Fatalf("the priorities answer does not list %s", priority)
		return 0
	}
	unplacedHas := func(body displaymodel.Priorities, key string) bool {
		return slices.ContainsFunc(body.WorkUnderNoPriority.Issues, func(issue model.PriorityIssue) bool {
			return issue.Key == key
		})
	}

	// Every project public: carol's read is on the fast path, sends the stored statement, and
	// counts all four issues under X (with PUB-3 under X, not unplaced).
	publicBody, publicStored, publicWalked := readAs("carol")
	if !publicStored || publicWalked {
		t.Errorf("with every project public, carol's read sent stored=%t walked=%t, want stored=true walked=false",
			publicStored, publicWalked)
	}
	if got := openCount(publicBody); got != 4 {
		t.Errorf("with every project public, %s counts %d open issues for carol, want 4 (PRIV-1, PUB-1, PUB-2, PUB-3)", priority, got)
	}
	if unplacedHas(publicBody, pub3) {
		t.Errorf("with every project public, %s appears in work_under_no_priority for carol, want it under %s", pub3, priority)
	}

	// PRIV made private: carol sees PUB alone, her read sends the walk rather than the stored
	// statement, X counts only PUB-1, and PUB-3 is not under X (it is in work_under_no_priority).
	makeRLSPrivate(t, database, srv.deps.Events, "PRIV")
	privateBody, privateStored, privateWalked := readAs("carol")
	if privateStored || !privateWalked {
		t.Errorf("with PRIV private, carol's read sent stored=%t walked=%t, want stored=false walked=true",
			privateStored, privateWalked)
	}
	if got := openCount(privateBody); got != 1 {
		t.Errorf("with PRIV private, %s counts %d open issues for carol, want 1 (PUB-1 alone, neither PUB-2 nor PUB-3)", priority, got)
	}
	if !unplacedHas(privateBody, pub3) {
		t.Errorf("with PRIV private, %s is not in work_under_no_priority for carol: it must not inherit %s through hidden %s", pub3, priority, priv1)
	}
	// The system pool still holds the full membership of all four issues.
	var storedRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_members where priority_id = $1`, priority).Scan(&storedRows); err != nil {
		t.Fatalf("count stored rows of %s on the system pool: %v", priority, err)
	}
	if storedRows != 4 {
		t.Errorf("the system pool holds %d priority_members rows of %s, want 4", storedRows, priority)
	}
}

// TestAPriorityListForAViewerOfAPrivateProjectAnswersAsTheWalk checks that, with the fill of
// priority_members done, a listing that names an `advances` key answers a viewer off the fast
// path as the walk answers it. priority_members' policy passes its rows to the request role only
// on the fast path (model.Viewer.ReadsEveryRow), so such a viewer reads no row of the table, and
// the stored texts would drop each of its issues from the filter and list each with no `advances`
// ids. Over the corpus of production's counts (seedListCorpus), with PRD01 made private and alice
// (rlsOwner) its owner, so she sees every project and is off the fast path, each `advances` form
// the merge base comparison drives (one id, two, none, any, a keyword beside an id) is asked of
// /api/v1/issues unpaged and on two pages and of /api/v2/issues on its default page and another.
// Each request must send the walking text, and answer the bytes that text answers under alice's
// viewer on the same arguments. Each form matches issues there, and each form whose count the
// corpus was built to answers that count, so no comparison is between two empty answers and the
// walk reads every project's issues.
//
// Negative control: a listingSource that reads the fill alone (priorityMembersFilled) sends alice
// the stored or the resolved texts, and fails this test on every request, on the statement sent and
// on the answer.
func TestAPriorityListForAViewerOfAPrivateProjectAnswersAsTheWalk(t *testing.T) {
	t.Parallel()
	corpus := seedListCorpus(t)
	ctx := context.Background()
	if _, err := corpus.database.Pool.Exec(ctx, `update priority_members_fill set done = true`); err != nil {
		t.Fatalf("write the fill of priority_members done: %v", err)
	}
	t.Log(corpus.String())
	trace := &speedTrace{}
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: trace, identity: headerIdentity(corpus.database)})
	const private = "PRD01"
	makeRLSPrivate(t, corpus.database, deps.Events, private)
	requirePriorityMembersRead(t, served, true, true, "the list corpus with "+private+" private")
	viewer := personViewer(t, corpus.database, rlsOwner)
	if viewer.ReadsEveryRow() || !viewer.SeesProject(private) {
		t.Fatalf("%s's viewer reads every row = %t and sees %s = %t, want a viewer off the fast path who sees it",
			rlsOwner, viewer.ReadsEveryRow(), private, viewer.SeesProject(private))
	}
	asAlice := store.WithViewer(ctx, viewer)
	walker := &server{deps: Deps{Store: storetest.Request(t, corpus.database)}}

	largest, second, third := corpus.priorities[0], corpus.priorities[1], corpus.priorities[2]
	for _, form := range []struct {
		query string
		// total is the count the walking text's answer must carry, 0 for any count above none.
		total int
	}{
		{query: "advances=" + largest, total: listCorpusLargest},
		{query: "advances=" + largest + "&advances=" + second},
		{query: "advances=none", total: listCorpusIssues - listCorpusAdvancing},
		{query: "advances=any", total: listCorpusAdvancing},
		{query: "advances=none&advances=" + third},
		{query: "advances=any&advances=" + third, total: listCorpusAdvancing},
	} {
		for _, request := range []struct{ target, walking, keyed string }{
			{"/api/v1/issues?" + form.query, listingTextsV1.walk.unpaged, listingTextsV1.keyedWalk.unpaged},
			{"/api/v1/issues?" + form.query + "&limit=50", listingTextsV1.walk.paged, listingTextsV1.keyedWalk.paged},
			{"/api/v1/issues?" + form.query + "&limit=50&offset=100", listingTextsV1.walk.paged, listingTextsV1.keyedWalk.paged},
			{"/api/v2/issues?" + form.query, listingTextsV2.walk.paged, listingTextsV2.keyedWalk.paged},
			{"/api/v2/issues?" + form.query + "&limit=50&offset=100", listingTextsV2.walk.paged, listingTextsV2.keyedWalk.paged},
		} {
			response, sent := listingRequest(t, handler, trace, request.target)
			if sent.sql != request.keyed {
				t.Errorf("%s sent a statement that is not the walking text, to a viewer who reads no row of priority_members", request.target)
			}
			walked := viewedListingAnswer(t, asAlice, walker, request.target, request.walking, sent.arguments)
			switch {
			case walked.total == 0:
				t.Errorf("%s answers no issue in the walking text, so its comparison proves nothing", request.target)
			case form.total != 0 && walked.total != form.total:
				t.Errorf("%s answers %d issues in the walking text, want the corpus's %d", request.target, walked.total, form.total)
			}
			holdToAnswer(t, request.target, "the server's answer", "the walking text's", servedListingAnswer(t, request.target, response.Body.Bytes()), walked)
		}
	}
	t.Run("an_own_issue_below_a_hidden_parent", priorityProjectsListingGateFixture)
}

// viewedListingAnswer runs statement on s's connections under ctx's viewer, through the scan the
// route of target reads it with, and encodes the rows as that route writes them: /api/v2's page
// of the limit and offset the last two arguments bind (newPage), and /api/v1's page beside its
// count where target names one, or every row. It writes them through WriteJSON on a writer that
// carries a GET of target's sight under ctx's viewer, as the route's chain hands its handler one
// (sightedAnswers): each actor and act reads as that viewer reads it (maskAnswerActors), so an act
// naming a session the viewer does not see reads as that session alone, in both answers.
func viewedListingAnswer(t *testing.T, ctx context.Context, s *server, target, statement string, arguments []any) listAnswer {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	var cut *issuePage
	v2 := strings.HasPrefix(parsed.Path, "/api/v2/")
	if !v2 {
		if cut, err = parseIssuePage(parsed.Query()); err != nil {
			t.Fatalf("read the page of %s: %v", target, err)
		}
	}
	var (
		issues []model.IssueSummary
		total  int
	)
	if v2 || cut != nil {
		issues, total, err = s.scanIssuePage(ctx, statement, arguments)
	} else {
		issues, err = s.scanIssueSummaries(ctx, statement, arguments)
		total = len(issues)
	}
	if err != nil {
		t.Fatalf("run the listing statement of %s: %v", target, err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	response := httptest.NewRecorder()
	writer := &sightWriter{ResponseWriter: response, sight: answerSight{server: s, request: request}}
	switch {
	case v2:
		limit, limited := arguments[len(arguments)-2].(int)
		offset, offsetted := arguments[len(arguments)-1].(int)
		if !limited || !offsetted {
			t.Fatalf("%s's last two arguments are %v and %v, want its page's limit and offset", target, arguments[len(arguments)-2], arguments[len(arguments)-1])
		}
		WriteJSON(writer, http.StatusOK, newPage(issues, total, pageQuery{Limit: limit, Offset: offset}))
	case cut != nil:
		WriteJSON(writer, http.StatusOK, cut.holding(issues, total))
	default:
		WriteJSON(writer, http.StatusOK, issues)
	}
	answer := listAnswer{body: response.Body.Bytes(), total: total}
	for _, issue := range issues {
		answer.keys = append(answer.keys, issue.Key)
	}
	return answer
}

// servedListingAnswer is the answer the route of target wrote as body, with its issues' keys and
// its count: an /api/v2 page's items and total, or /api/v1's listing (answerOf).
func servedListingAnswer(t *testing.T, target string, body []byte) listAnswer {
	t.Helper()
	if !strings.HasPrefix(target, "/api/v2/") {
		return answerOf(t, body, strings.Contains(target, "limit="))
	}
	answer := listAnswer{body: body}
	var served page[model.IssueSummary]
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the page %s answered: %v", target, err)
	}
	answer.total = served.Total
	for _, issue := range served.Items {
		answer.keys = append(answer.keys, issue.Key)
	}
	return answer
}

// TestRunPriorityMembersFillRunsAsSystemWork verifies that RunPriorityMembersFill populates
// priority_members and marks priority_members_fill done even when given the request store on a bare
// context (no viewer), because it marks its context store.WithSystemWork, and that afterwards the
// stored read matches the walk.
//
// Negative control: removing store.WithSystemWork from RunPriorityMembersFill makes the request
// store refuse the fill with store.ErrNoViewer on its first statement; the test sees the logged
// failure and fails at once.
func TestRunPriorityMembersFillRunsAsSystemWork(t *testing.T) {
	// Not parallel: swaps the default logger (logtest.SetDefault) to observe a failed fill at once.
	ctx := context.Background()
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	srv := newRLSServer(t, database, rlsServerConfig{})

	srv.asOK(t, "alice", http.MethodPost, "/api/v1/projects",
		map[string]any{"key": "PUB", "name": "The PUB project"}, http.StatusCreated)
	const priority = "prio-rls-fill"
	createTestPriority(t, srv.handler, map[string]any{"id": priority, "title": "Priority for the fill test"}, "alice")
	parent := createdIssue(t, "file parent", srv.as(t, "alice", http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "PUB", "title": "Parent advancing the fill priority", "force": true})).Key
	createdIssue(t, "file child", srv.as(t, "alice", http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "PUB", "title": "Child inheriting the fill priority", "parent": parent, "force": true}))
	srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"advances": []string{priority}}, http.StatusOK)

	// Clear priority_members and reset the fill cursor, as on a store migrated before the fill ran,
	// with migration_xid below every live transaction so no parallel test blocks the wait.
	if _, err := database.Pool.Exec(ctx, `
		delete from priority_members;
		update priority_members_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8
	`); err != nil {
		t.Fatalf("reset priority_members and its fill progress: %v", err)
	}

	// Read the walk's answer before the fill runs.
	walkResp := srv.asOK(t, "alice", http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
	var walkBody displaymodel.Priorities
	if err := json.Unmarshal(walkResp.Body.Bytes(), &walkBody); err != nil {
		t.Fatalf("decode walk priorities: %v", err)
	}

	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		// Pass the request store (srv.deps.Store) on a bare context with no viewer: without
		// store.WithSystemWork in RunPriorityMembersFill, the request pool refuses the fill.
		RunPriorityMembersFill(fillCtx, srv.deps.Store)
	}()

	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	finished := testwait.Until(t, "RunPriorityMembersFill to finish on the request store", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			if len(errorLines()) > 0 {
				stopFill()
				return false, true
			}
			return false, false
		}
	})
	if !finished {
		t.Fatalf("RunPriorityMembersFill failed on the request store instead of running as system work; errors=%v", errorLines())
	}

	done, err := database.PriorityMembersFillDone(ctx)
	if err != nil || !done {
		t.Fatalf("after RunPriorityMembersFill, PriorityMembersFillDone = (%t, %v), want (true, nil)", done, err)
	}
	report, err := graphcensus.CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatalf("census priority_members after the fill: %v", err)
	}
	if !report.Equal() || report.TableCount < 2 {
		t.Fatalf("after the fill, census reports equal=%t table=%d walk=%d only_in_table=%d only_in_walk=%d, want equal with >=2 rows",
			report.Equal(), report.TableCount, report.WalkCount, report.OnlyInTable, report.OnlyInWalk)
	}

	// A fresh server over the filled store takes the stored read and matches the walk's answer.
	recorder := &storetest.StatementRecorder{}
	fresh := newRLSServer(t, database, rlsServerConfig{requestTracer: recorder})
	requirePriorityMembersRead(t, fresh.served, true, false, "the filled store")
	before := len(recorder.Statements())
	storedResp := fresh.asOK(t, "alice", http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
	var storedBody displaymodel.Priorities
	if err := json.Unmarshal(storedResp.Body.Bytes(), &storedBody); err != nil {
		t.Fatalf("decode stored priorities: %v", err)
	}
	sentStored := slices.ContainsFunc(recorder.Statements()[before:], func(sql string) bool {
		return strings.Contains(sql, "from priority_members m")
	})
	if !sentStored {
		t.Errorf("after the fill, GET /api/v1/priorities did not send the stored statement")
	}
	if walkJSON, storedJSON := mustJSON(t, walkBody), mustJSON(t, storedBody); walkJSON != storedJSON {
		t.Errorf("stored priorities answer differs from the walk:\nstored: %s\nwalk:   %s", storedJSON, walkJSON)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(b)
}
