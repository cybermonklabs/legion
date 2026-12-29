package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type nativeParityStepPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
}

func nativeParitySteps(t *testing.T, rig taskWorkflowRig, reader tourCaller) nativeParityStepPage {
	t.Helper()
	return decodeBody[nativeParityStepPage](t, wantStatus(t, "read dedicated steps", rig.call(t, http.MethodGet, "/steps?limit=200", reader, nil), http.StatusOK))
}

func checkNativeStepListParity(t *testing.T, rig taskWorkflowRig, reader tourCaller, steps nativeParityStepPage, checkQueries func(string)) {
	t.Helper()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + legionProjectOf(rig.issue.Key) + "/issues"} {
		request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{
			As: reader, Query: url.Values{"key": {rig.issue.Key}, "include": {"steps"}},
		}, "")
		response := rig.serve(request.WithContext(context.WithValue(request.Context(), countedRead{}, true)))
		page := decodeBody[struct {
			Items []includedStepsRow `json:"items"`
		}](t, wantStatus(t, path, response, http.StatusOK))
		if len(page.Items) != 1 || page.Items[0].Key != rig.issue.Key || page.Items[0].Steps == nil || page.Items[0].StepCount == nil {
			t.Fatalf("%s did not return steps and step_count for the fixture issue: %s", path, response.Body)
		}
		row := page.Items[0]
		if *row.StepCount != steps.Total {
			t.Errorf("%s counted %d steps, want dedicated total %d", path, *row.StepCount, steps.Total)
		}
		if !slices.Equal(rawTexts(*row.Steps), rawTexts(steps.Items)) {
			got, want := runIDs(t, path, *row.Steps), runIDs(t, "dedicated steps", steps.Items)
			t.Errorf("%s returned %d steps starting %v, want %d starting %v with the dedicated route's record bodies and order", path, len(got), got[:min(2, len(got))], len(want), want[:min(2, len(want))])
		}
		if checkQueries != nil {
			checkQueries(path)
		}
	}
}

func checkHistoricalStepVisits(t *testing.T, rig taskWorkflowRig, trace *returnedRows, expected int) func(string) {
	t.Helper()
	trace.take()
	return func(path string) {
		t.Helper()
		var reads []returnedStatement
		for _, statement := range trace.take() {
			if readsRunNodes(statement) {
				reads = append(reads, statement)
			}
		}
		if len(reads) != 1 {
			t.Fatalf("%s sent %d queries reading historical payloads, want 1", path, len(reads))
		}
		var plan []byte
		if err := rig.database.Pool.QueryRow(t.Context(),
			"explain (analyze, buffers, timing off, format json) "+reads[0].sql, reads[0].args...).Scan(&plan); err != nil {
			t.Fatalf("%s: explain the mounted run query: %v", path, err)
		}
		var visits float64
		var found bool
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, plan)) {
			if node.Relation == "workflow_nodes" {
				found = true
				visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			}
		}
		if !found || visits != float64(expected) {
			t.Errorf("%s visited %.0f workflow node rows (scan present: %t), want %d historical payloads:\n%s", path, visits, found, expected, plan)
		}
	}
}

func TestIssueListsKeepNativeStepsInTheirOrderedPrefix(t *testing.T) {
	t.Parallel()
	trace := &returnedRows{}
	rig := tracedStepParityRig(t, trace)
	rig.setPlan(t, graphTask("early"), graphTask("history"), graphTask("duplicate"))
	team := uuid.NewString()
	early := rig.take(t, "early", team)
	rig.confirm(t, early, team, rig.worker(t, "native-prefix-early"))
	duplicate := rig.take(t, "duplicate", team)
	rig.confirm(t, duplicate, team, rig.worker(t, "native-prefix-duplicate"))
	reader := tourPerson("alice")
	before := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated native-only steps", before.Items); before.Total != 2 || !slices.Equal(ids, []string{early, duplicate}) {
		t.Fatalf("both launched attempts must appear before the historical runs are written, got %v of %d", ids, before.Total)
	}
	write := func(id, task string, at time.Time) {
		t.Helper()
		wantStatus(t, "write a historical step", rig.call(t, http.MethodPut, "/steps/"+id, rig.daemon, map[string]any{
			"task": task, "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": at,
		}), http.StatusOK)
	}
	wantIDs := []string{early}
	for index := range 204 {
		id := uuid.NewString()
		write(id, "history", stepStart.Add(time.Duration(index)*time.Minute))
		if index < 199 {
			wantIDs = append(wantIDs, id)
		}
	}
	write(duplicate, "duplicate", stepStart)
	steps := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated mixed steps", steps.Items); steps.Total != 206 || !slices.Equal(ids, wantIDs) {
		t.Fatalf("dedicated steps returned %d rows of %d, want the early native run followed by 199 historical runs and an exact total of 206", len(ids), steps.Total)
	}
	checkNativeStepListParity(t, rig, reader, steps, checkHistoricalStepVisits(t, rig, trace, 199))
}

func tracedStepParityRig(t *testing.T, trace pgx.QueryTracer) taskWorkflowRig {
	t.Helper()
	tour := newRouteTourTracing(t, trace)
	issue := tour.issue(t)
	return taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
}

func takeNativeStepFromPrivateTeam(t *testing.T, source taskWorkflowRig) (taker taskWorkflowRig, team, attempt string) {
	t.Helper()
	source.setPlan(t, graphTask("work"))
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team = activeTaskTeam(t, source.routeTour)
	takerProject := legionProjectOf(taker.issue.Key)
	seedExec(t, source.database, "make the executing project private", `update projects set visibility = 'private' where key = $1`, takerProject)
	const architect = "native-private-team-architect"
	wantStatus(t, "record the taking team's architect", taker.call(t, http.MethodPut,
		"/role-holder-session-set", taker.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architect}},
		}), http.StatusOK)
	take := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")
	take["architect_session"] = architect
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the source task from the private team", source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, take), http.StatusOK))
	return taker, team, grant.Attempt
}

func TestIssueListsKeepNativeAttemptsBehindTheTeamSightRule(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	taker, team, attempt := takeNativeStepFromPrivateTeam(t, source)
	outsider := outageByItsDaemon(t, source.routeTour, source.project(t), nil).As
	wantStatus(t, "verify denied reads of the private team's issue", taker.call(t, http.MethodGet, "/workflow", outsider, nil), http.StatusNotFound)
	worker := taker.worker(t, "native-private-team-worker")
	wantStatus(t, "confirm the private team's launch", source.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, taker.daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.launchRevision(t, attempt)}), http.StatusOK)
	for _, test := range []struct {
		name   string
		reader tourCaller
		want   []string
	}{
		{"executing team may see its attempt", taker.daemon, []string{attempt}},
		{"unrelated daemon cannot see the team attempt", outsider, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := nativeParitySteps(t, source, test.reader)
			if ids := runIDs(t, "dedicated native team steps", steps.Items); steps.Total != len(test.want) || !slices.Equal(ids, test.want) {
				t.Fatalf("dedicated steps returned %v of %d, want %v", ids, steps.Total, test.want)
			}
			checkNativeStepListParity(t, source, test.reader, steps, nil)
		})
	}
}

type nativeStepViewerReadKey struct{}

type nativeStepViewerRead struct{ afterTheViewerRead }

func (h *nativeStepViewerRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nativeStepViewerReadKey{}) != h {
		return ctx
	}
	return h.afterTheViewerRead.TraceQueryStart(ctx, conn, data)
}

func TestNativeStepsHideLaunchAfterExecutingProjectGrantRevocation(t *testing.T) {
	t.Parallel()
	for _, route := range []struct{ name, pattern string }{
		{"global", "/issues"},
		{"project", "/projects/{key}/issues"},
		{"dedicated", "/issues/{key}/steps"},
	} {
		t.Run(route.name, func(t *testing.T) {
			hook := &nativeStepViewerRead{}
			source := tracedStepParityRig(t, hook)
			taker, team, attempt := takeNativeStepFromPrivateTeam(t, source)
			seedSnapshotReader(t, source.database)
			reader := tourPerson(snapshotReader)
			grantPath := "/api/v2/projects/" + legionProjectOf(taker.issue.Key) + "/access/persons/" + url.PathEscape(reader.Login)
			wantStatus(t, "read the executing team's issue before the grant", taker.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			wantStatus(t, "grant access to the executing project", dispatchRequest(t, source.handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
			wantStatus(t, "read the executing team's issue with the grant", taker.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusOK)

			mounted := source.requireMounted(t, http.MethodGet, route.pattern)
			key, query := source.issue.Key, url.Values{"key": {source.issue.Key}, "include": {"steps"}}
			switch route.name {
			case "project":
				key = legionProjectOf(key)
			case "dedicated":
				query = url.Values{"limit": {"200"}}
			}
			request := func(caller tourCaller) *http.Request {
				return source.request(t, mounted, tourRequest{As: caller, Path: map[string]string{"key": key}, Query: query}, "")
			}
			readPage := func(what string, response *httptest.ResponseRecorder) nativeParityStepPage {
				t.Helper()
				wantStatus(t, what, response, http.StatusOK)
				if route.name == "dedicated" {
					return decodeBody[nativeParityStepPage](t, response)
				}
				list := decodeBody[struct {
					Items []includedStepsRow `json:"items"`
				}](t, response)
				if len(list.Items) != 1 || list.Items[0].Key != source.issue.Key || list.Items[0].Steps == nil || list.Items[0].StepCount == nil {
					t.Fatalf("%s did not return the source issue with steps and step_count: %s", what, response.Body)
				}
				row := list.Items[0]
				return nativeParityStepPage{Items: *row.Steps, Total: *row.StepCount}
			}
			if before := readPage("read source steps before confirmation", source.serve(request(reader))); before.Total != 0 || len(before.Items) != 0 {
				t.Fatalf("before confirmation got %d of %d steps, want zero", len(before.Items), before.Total)
			}

			worker := taker.worker(t, "native-after-grant-revocation-worker")
			launch := source.requestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, taker.daemon,
				map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.launchRevision(t, attempt)})
			confirmations := 0
			hook.act = func() {
				wantStatus(t, "revoke access to the executing project", dispatchRequest(t, source.handler, http.MethodDelete, grantPath, nil, "alice"), http.StatusOK)
				wantStatus(t, "confirm the launch after revocation", source.serve(launch), http.StatusOK)
				confirmations++
			}
			racing := request(reader)
			hook.armed.Store(true)
			revoked := source.serve(racing.WithContext(context.WithValue(racing.Context(), nativeStepViewerReadKey{}, hook)))
			retained := readPage("read source steps with retained access", source.serve(request(taker.daemon)))
			if !hook.ran.Load() || confirmations != 1 {
				t.Fatalf("the viewer-read hook completed %d launch confirmations, want one", confirmations)
			}
			if retained.Total != 1 || len(retained.Items) != 1 {
				t.Fatalf("retained reader got %d of %d steps, want one", len(retained.Items), retained.Total)
			}
			var step model.StepRecord
			if err := json.Unmarshal(retained.Items[0], &step); err != nil {
				t.Fatal(err)
			}
			if step.ID != attempt || step.Session != worker.Token {
				t.Fatalf("retained reader did not get attempt %s with worker %s: %s", attempt, worker.Token, retained.Items[0])
			}
			if persisted := countRows(t, source.database, `
				select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2 and session <> ''`,
				source.issue.Key, attempt); persisted != 1 {
				t.Fatalf("persisted %d launches with worker sessions for attempt %s, want one", persisted, attempt)
			}
			wantStatus(t, "read the executing team's issue after revocation", taker.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			hidden := readPage("read source steps with revoked executing-project access", revoked)
			body := revoked.Body.String()
			if hidden.Total != 0 || len(hidden.Items) != 0 || strings.Contains(body, attempt) || strings.Contains(body, worker.Token) {
				t.Errorf("revoked reader got %d of %d steps, want zero and no mention of attempt %s or worker %s: %s",
					len(hidden.Items), hidden.Total, attempt, worker.Token, body)
			}
		})
	}
}

func TestIssueListsKeepTheNativeReportOnItsAcceptingLaunch(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "retro", "role": "retro"})
	team := uuid.NewString()
	attempt := rig.take(t, "retro", team)
	worker := rig.worker(t, "native-report-worker")
	binding := rig.confirm(t, attempt, team, worker)
	const summary = "Reviewed the launch"
	const reason = "The work matched the plan."
	input := map[string]any{"launch": 1, "binding_id": binding, "summary": summary, "rating": 4, "rating_reason": reason}
	saved := decodeBody[struct {
		ID string `json:"id"`
	}](t, wantStatus(t, "accept a native retro report", rig.serve(rig.reportRequest(t, attempt, worker, input, uuid.NewString())), http.StatusOK))
	var accepted time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select created_at from events where issue_key = $1 and type = 'workflow.report.accepted'
			and payload->>'receipt' = $2 and payload->>'run' = $3`, rig.issue.Key, saved.ID, attempt).Scan(&accepted); err != nil {
		t.Fatalf("read the acceptance event for the mounted submission: %v", err)
	}
	seedExec(t, rig.database, "record distinct types for both launches", `
		update workflow_task_attempts set task = task || '{"launch_role_types":{"1":"quick-retro","2":"full-retro"}}'
		where issue_key = $1 and id = $2`, rig.issue.Key, attempt)
	seedExec(t, rig.database, "record the reported launch's own end and model", `
		update workflow_run_launches set ended_at = $3, execution_model = 'reported-model', retired = true
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.issue.Key, attempt, stepStart)
	seedExec(t, rig.database, "record a later launch without a standing report", `
		insert into workflow_run_launches
		    (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, execution_model)
		select issue_key, run_id, 2, task, kind, place, start_no, 'unreported-worker', gen_random_uuid(), 'unreported-model'
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, rig.issue.Key, attempt)
	reader := tourPerson("alice")
	steps := nativeParitySteps(t, rig, reader)
	if steps.Total != 1 || len(steps.Items) != 1 {
		t.Fatalf("dedicated route returned %d of %d records, want exactly one reported attempt", len(steps.Items), steps.Total)
	}
	var step model.StepRecord
	if err := json.Unmarshal(steps.Items[0], &step); err != nil {
		t.Fatal(err)
	}
	if step.ID != attempt || step.Session != worker.Token || step.Type != "quick-retro" || step.Model != "reported-model" ||
		step.Report == nil || *step.Report != summary || step.Rating == nil || *step.Rating != 4 ||
		step.RatingReason == nil || *step.RatingReason != reason || step.EndedAt == nil || !step.EndedAt.Equal(accepted) {
		t.Fatalf("dedicated step lost the standing report or used another launch or end time: %s", steps.Items[0])
	}
	checkNativeStepListParity(t, rig, reader, steps, nil)
}

func TestIssueListsReadMixedPagesInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	tour := newRouteTourTracing(t, counter)
	project := tour.project(t)
	daemon := outageByItsDaemon(t, tour, project, nil).As
	want := map[string][]string{}
	titles := []string{"Tune the parser", "Upgrade the database", "Publish a release", "Review the artwork"}
	for _, title := range titles {
		key := createProjectIssue(t, tour.handler, project, title, "")
		rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: key}, daemon: daemon}
		rig.setPlan(t, graphTask("work"), map[string]any{"id": "tail", "role": "retro", "needs": []string{}})
		team := uuid.NewString()
		tail := rig.take(t, "tail", team)
		worker := rig.worker(t, "native-tail-"+key)
		binding := rig.confirm(t, tail, team, worker)
		wantStatus(t, "accept the native-only task's report", rig.serve(rig.reportRequest(t, tail, worker, map[string]any{
			"launch": 1, "binding_id": binding, "summary": "Reviewed the work",
		}, uuid.NewString())), http.StatusOK)
		attempt := rig.take(t, "work", team)
		rig.confirm(t, attempt, team, rig.worker(t, "native-mixed-"+key))
		historical := uuid.NewString()
		wantStatus(t, "write a historical step of the same task", rig.call(t, http.MethodPut, "/steps/"+historical, rig.daemon, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": stepStart,
		}), http.StatusOK)
		seedExec(t, rig.database, "read a plan version that no longer lists either task", `
			update workflow_tuples set to_id = '[]'
			where from_kind = 'plan' and kind = 'tasks' and to_kind = 'value' and asserted
				and from_id = (select plan_id from workflow_task_attempts where issue_key = $1 and id = $2)`,
			key, attempt)
		want[key] = []string{historical, attempt, tail}
	}
	for _, path := range []string{"/api/v2/issues?project=" + project, "/api/v2/projects/" + project + "/issues"} {
		var counts []int
		for _, size := range []int{1, len(titles)} {
			target := withQuery(path, "include=steps&limit="+strconv.Itoa(size))
			counter.takeBatched()
			page := decodeBody[struct {
				Items []includedStepsRow `json:"items"`
			}](t, wantStatus(t, target, countedGet(t, tour.handler, target), http.StatusOK))
			if len(page.Items) != size {
				t.Fatalf("%s returned %d issues, want %d", target, len(page.Items), size)
			}
			for _, row := range page.Items {
				if row.StepCount == nil || *row.StepCount != 3 || row.Steps == nil || !slices.Equal(runIDs(t, target, *row.Steps), want[row.Key]) {
					t.Fatalf("%s lost the step order for %s: want history, its native attempt, then the native-only task", target, row.Key)
				}
			}
			direct, batched := counter.takeBatched()
			count := len(batched)
			for _, statement := range direct {
				if !strings.HasPrefix(statement, "batch of ") {
					count++
				}
			}
			reportReads := 0
			for _, statement := range append(direct, batched...) {
				if strings.Contains(statement, "from events") && strings.Contains(statement, "payload->>'receipt'") {
					reportReads++
				}
			}
			if reportReads != 1 {
				t.Errorf("%s sent %d acceptance-event statements, want one for %d reported issues", target, reportReads, size)
			}
			counts = append(counts, count)
		}
		if counts[0] == 0 || counts[0] != counts[1] {
			t.Errorf("%s sent %v statements for one and four mixed issues, want the same nonzero number", path, counts)
		}
	}
}

func TestIssueListsKeepCountingHistoryWhenNativeAttemptsFillThePage(t *testing.T) {
	t.Parallel()
	trace := &returnedRows{}
	rig := tracedStepParityRig(t, trace)
	rig.setPlan(t, graphTask("native"), graphTask("history"))
	team := uuid.NewString()
	first := rig.take(t, "native", team)
	rig.confirm(t, first, team, rig.worker(t, "native-full-page"))
	var later []string
	err := rig.database.Pool.QueryRow(t.Context(), `
		with copies as materialized (
			select gen_random_uuid() as id, spread.n
			from generate_series(1, 202) as spread(n)
		), attempts as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select a.issue_key, c.id, a.task_key, a.task_id, a.team_run, a.team_project, a.plan_id,
				a.plan_version, a.task, a.started_at + c.n * interval '1 second'
			from workflow_task_attempts a cross join copies c
			where a.issue_key = $1 and a.id = $2::uuid
			returning id
		), launches as (
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, execution_model, placement, agent_key, durable_reports)
			select l.issue_key, a.id, l.launch, l.task, l.kind, l.place, l.start_no + c.n, l.session,
				gen_random_uuid(), l.execution_model, l.placement, l.agent_key, l.durable_reports
			from workflow_run_launches l cross join attempts a join copies c on c.id = a.id
			where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1
			returning run_id
		)
		select array_agg(l.run_id::text order by c.n)
		from launches l join copies c on c.id = l.run_id`, rig.issue.Key, first).Scan(&later)
	if err != nil || len(later) != 202 {
		t.Fatalf("seed 202 later attempts: inserted %d launches, error %v", len(later), err)
	}
	reader := tourPerson("alice")
	before := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated steps before writing history", before.Items); before.Total != 203 ||
		!slices.Equal(ids, append([]string{first}, later[:199]...)) {
		t.Fatalf("dedicated steps returned %d rows of %d before history, want the first 200 of 203 native attempts", len(ids), before.Total)
	}
	for _, id := range []string{first, uuid.NewString()} {
		wantStatus(t, "write a historical step", rig.call(t, http.MethodPut, "/steps/"+id, rig.daemon, map[string]any{
			"task": "history", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": stepStart,
		}), http.StatusOK)
	}
	steps := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated native prefix after writing history", steps.Items); steps.Total != 204 ||
		!slices.Equal(ids, later[:200]) {
		t.Fatalf("dedicated steps returned %d rows of %d, want 200 later native attempts and both historical runs in the total of 204", len(ids), steps.Total)
	}
	for index, item := range steps.Items {
		var record model.StepRecord
		if err := json.Unmarshal(item, &record); err != nil || record.Attempt != index+2 {
			t.Fatalf("dedicated native record %d has attempt %d, want %d after removing the first attempt: %v", index, record.Attempt, index+2, err)
		}
	}
	checkNativeStepListParity(t, rig, reader, steps, checkHistoricalStepVisits(t, rig, trace, 0))

	seedExec(t, rig.database, "select a positional plan node while preserving its saved task versions", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks}', '[{"id":"native","steps":["implementer"]}]')
		where kind = 'plan' and id = (select plan_id from workflow_task_attempts where issue_key = $1 and id = $2)`,
		rig.issue.Key, first)
	steps = nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated native prefix with a positional plan node", steps.Items); steps.Total != 204 ||
		!slices.Equal(ids, later[:200]) {
		t.Fatalf("dedicated steps returned %d rows of %d after selecting a positional plan node", len(ids), steps.Total)
	}
	for index, item := range steps.Items {
		var record model.StepRecord
		if err := json.Unmarshal(item, &record); err != nil || record.Attempt != index+1 {
			t.Fatalf("dedicated native record %d has attempt %d, want %d after excluding the historical twin before projection: %v", index, record.Attempt, index+1, err)
		}
	}
	checkNativeStepListParity(t, rig, reader, steps, checkHistoricalStepVisits(t, rig, trace, 0))
}
