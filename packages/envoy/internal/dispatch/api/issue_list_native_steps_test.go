package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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
	mounted := rig.requireMounted(t, http.MethodGet, "/issues/{key}/steps")
	request := rig.request(t, mounted, tourRequest{
		As: reader, Path: map[string]string{"key": rig.issue.Key}, Query: url.Values{"limit": {"200"}},
	}, "")
	return decodeBody[nativeParityStepPage](t, wantStatus(t, "read dedicated steps", rig.serve(request), http.StatusOK))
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

func explainMountedStepRead(t *testing.T, rig taskWorkflowRig, path string, read returnedStatement) []byte {
	t.Helper()
	var plan []byte
	if err := rig.database.Pool.QueryRow(t.Context(),
		"explain (analyze, buffers, verbose, timing off, format json) "+read.sql, read.args...).Scan(&plan); err != nil {
		t.Fatalf("%s: explain the mounted step query: %v", path, err)
	}
	return plan
}

func checkHistoricalStepVisits(t *testing.T, rig taskWorkflowRig, path string, statements []returnedStatement, expected int) {
	t.Helper()
	var reads []returnedStatement
	for _, statement := range statements {
		if readsRunNodes(statement) {
			reads = append(reads, statement)
		}
	}
	if len(reads) != 1 {
		t.Fatalf("%s sent %d queries reading historical payloads, want 1", path, len(reads))
	}
	plan := explainMountedStepRead(t, rig, path, reads[0])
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

var nativeAttemptBodyColumn = regexp.MustCompile(`\b([a-zA-Z_][a-zA-Z_0-9]*)\.(task|fix_check)\b`)

func checkNativeStepMetadataReads(t *testing.T, path, phase string, read returnedStatement, nodes []explaintest.Node, payloadAlias string, minimum int) {
	t.Helper()
	metadata := map[string]bool{}
	var visits float64
	for _, node := range nodes {
		switch {
		case node.Relation == "workflow_task_attempt_keys":
			visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			metadata[node.Alias] = true
		case node.Relation == "workflow_task_attempts" && node.Alias != payloadAlias:
			t.Errorf("%s %s plan scans the attempt body table as %s before the bound", path, phase, node.Alias)
			metadata[node.Alias] = true
		}
	}
	if visits < float64(minimum) {
		t.Errorf("%s %s plan visited %.0f narrow attempt rows, want at least %d", path, phase, visits, minimum)
	}
	for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(read.sql, -1) {
		if metadata[ref[1]] {
			t.Errorf("%s %s query reads attempt payload %s before the bound", path, phase, ref[0])
		}
	}
	for _, node := range nodes {
		if node.Loops == 0 {
			continue
		}
		if node.TempWrittenBlocks > 0 {
			t.Errorf("%s %s plan wrote %.0f temporary blocks at %s", path, phase, node.TempWrittenBlocks, node.Type)
		}
		for _, expr := range node.Output {
			for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(expr, -1) {
				if metadata[ref[1]] {
					t.Errorf("%s %s plan exposes attempt payload %s in %s Output before the bound", path, phase, ref[0], node.Type)
				}
			}
		}
		for _, expr := range []string{node.Filter, node.JoinFilter, node.IndexCond, node.RecheckCond, node.HashCond, node.MergeCond} {
			for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(expr, -1) {
				if metadata[ref[1]] {
					t.Errorf("%s %s plan evaluates attempt payload %s before the bound: %s", path, phase, ref[0], expr)
				}
			}
		}
	}
}

func checkNativeStepPayloadReads(t *testing.T, rig taskWorkflowRig, path string, statements []returnedStatement, attempts, wantTwins int) {
	t.Helper()
	var reads, counts, twins []returnedStatement
	for _, statement := range statements {
		if !strings.Contains(statement.sql, "workflow_task_attempt_keys") &&
			!strings.Contains(statement.sql, "workflow_task_attempts") {
			continue
		}
		switch {
		case strings.Contains(statement.sql, "with picked as materialized"):
			reads = append(reads, statement)
		case strings.Contains(statement.sql, "count(*) as runs"):
			counts = append(counts, statement)
		case strings.Contains(statement.sql, "b(issue text, task text, started timestamptz, id uuid)"):
			twins = append(twins, statement)
		default:
			t.Errorf("%s sent an unclassified attempt query:\n%s", path, statement.sql)
		}
	}
	if len(reads) != 1 {
		t.Errorf("%s sent %d queries reading native attempt payloads, want 1", path, len(reads))
		return
	}
	if len(counts) != 1 {
		t.Errorf("%s sent %d native count queries, want 1", path, len(counts))
	} else {
		countPlan := explainMountedStepRead(t, rig, path, counts[0])
		countNodes := explaintest.Nodes(t, explaintest.OnePlan(t, countPlan))
		checkNativeStepMetadataReads(t, path, "count", counts[0], countNodes, "", attempts)
	}
	if len(twins) != wantTwins {
		t.Errorf("%s sent %d historical-twin queries, want %d", path, len(twins), wantTwins)
	}
	for _, twin := range twins {
		if twin.rows != 1 {
			t.Errorf("%s historical twins query returned %d rows, want the fixture's one twin", path, twin.rows)
		}
		twinPlan := explainMountedStepRead(t, rig, path, twin)
		checkNativeStepMetadataReads(t, path, "twins", twin, explaintest.Nodes(t, explaintest.OnePlan(t, twinPlan)), "", 1)
	}
	read := reads[0]
	plan := explainMountedStepRead(t, rig, path, read)
	var visits float64
	scans := 0
	indexed := true
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, plan))
	checkNativeStepMetadataReads(t, path, "picker", read, nodes, "a", 200)
	var picked, limited, keysRead float64
	for _, node := range nodes {
		inPicker := node.SubplanName == "CTE picked"
		for parent := node.Parent; !inPicker && parent >= 0; parent = nodes[parent].Parent {
			inPicker = nodes[parent].SubplanName == "CTE picked"
		}
		switch {
		case node.SubplanName == "CTE picked":
			picked += node.Rows * node.Loops
		case inPicker && node.Type == "Limit" && node.Rows == 200 && node.Loops == 1:
			limited += node.Rows
		case node.Type == "CTE Scan" && node.CTE == "picked":
			keysRead += node.Rows * node.Loops
		case node.Relation == "workflow_task_attempts" && node.Alias == "a":
			scans++
			indexed = indexed && !inPicker && node.Type == "Index Scan" && node.Index == "workflow_task_attempts_pkey" &&
				strings.Contains(node.IndexCond, "issue_key = p.issue") && strings.Contains(node.IndexCond, "id = p.id") &&
				node.Filter == "" && node.RecheckCond == ""
			visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		}
	}
	if read.rows != 200 || visits != 200 || scans != 1 || !indexed || picked != 200 || limited != 200 || keysRead != 200 {
		t.Errorf("%s returned %d native payload rows after %.0f capped keys (%.0f picked, %.0f read), and visited %.0f bodies in %d attempt scans (all keyed after picking: %t), want 200 keys and 200 indexed body visits:\n%s",
			path, read.rows, limited, picked, keysRead, visits, scans, indexed, plan)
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
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + legionProjectOf(rig.issue.Key) + "/issues"} {
		request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{
			As: reader, Query: url.Values{"include": {"steps"}, "limit": {"0"}},
		}, "")
		requireRefused(t, rig.serve(request), http.StatusBadRequest, "INVALID_LIMIT")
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
	trace.take()
	checkNativeStepListParity(t, rig, reader, steps, func(path string) {
		checkHistoricalStepVisits(t, rig, path, trace.take(), 199)
	})
	t.Run("reference lookup in the same snapshot", checkNativeStepReferenceSnapshot)
}

type nativeStepRefReadKey struct{}

type nativeStepRefRead struct{ afterTheViewerRead }

func (h *nativeStepRefRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nativeStepRefReadKey{}) == h &&
		strings.Contains(data.SQL, "from issue_external_links where lower(url)") {
		return context.WithValue(ctx, viewerReadKey{}, true)
	}
	return ctx
}

func checkNativeStepReferenceSnapshot(t *testing.T) {
	const ref = "example-org/example-repo#4242"
	const link = "https://github.com/example-org/example-repo/issues/4242"
	const before = "title while the reference is attached"
	const after = "title written after removing the reference"
	const firstOwner, nextOwner = "alice@example.com", "bob@example.com"
	type billedIssue struct {
		includedStepsRow
		BillingOwner *string `json:"billing_owner_email"`
	}
	for _, routeStatus := range []string{"", "no_holder"} {
		t.Run("status="+routeStatus, func(t *testing.T) {
			hook := &nativeStepRefRead{}
			rig := tracedStepParityRig(t, hook)
			rig.setPlan(t, graphTask("work"))
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			rig.confirm(t, attempt, team, rig.worker(t, "reference-snapshot-worker"))
			if routeStatus != "" {
				wantStatus(t, "set the issue's route", dispatchRequest(t, rig.handler, http.MethodPatch,
					"/api/v1/issues/"+rig.issue.Key, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
			}
			seedExec(t, rig.database, "make the fixture project public",
				`update projects set visibility = 'public' where key = $1`, legionProjectOf(rig.issue.Key))
			seedExec(t, rig.database, "name and assign the issue before removing the reference",
				`update issues set title = $2, assignee = $3 where key = $1`, rig.issue.Key, before, firstOwner)
			seedExec(t, rig.database, "attach the reference", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, rig.issue.Key, link)
			query := url.Values{"ref": {ref}, "key": {rig.issue.Key}, "include": {"steps", "billing_owner_email"}}
			if routeStatus != "" {
				query.Set("route_status", routeStatus)
			}
			mounted := rig.requireMounted(t, http.MethodGet, "/issues")
			request := func() *http.Request {
				return rig.request(t, mounted, tourRequest{As: tourPerson("alice"), Query: query}, "")
			}
			hook.act = func() {
				seedExec(t, rig.database, "replace the title and remove the reference together", `
					with removed as (delete from issue_external_links where issue_key = $1 and url = $2 returning issue_key)
					update issues set title = $3, assignee = $4 where key in (select issue_key from removed)`, rig.issue.Key, link, after, nextOwner)
			}
			hook.armed.Store(true)
			racing := request()
			response := wantStatus(t, "list the issue across a reference change", rig.serve(racing.WithContext(
				context.WithValue(racing.Context(), nativeStepRefReadKey{}, hook))), http.StatusOK)
			if !hook.ran.Load() {
				t.Fatal("the reference read did not release the concurrent update")
			}
			if !strings.Contains(response.Body.String(), before) || strings.Contains(response.Body.String(), after) {
				t.Errorf("reference lookup and issue title came from different snapshots: %s", response.Body)
			}
			page := decodeBody[logPage[billedIssue]](t, response)
			if page.Total == nil || *page.Total != 1 || len(page.Items) != 1 {
				t.Fatalf("the list did not keep the snapshot's linked issue: %s", response.Body)
			}
			row := page.Items[0]
			if row.Key != rig.issue.Key || row.Steps == nil || row.StepCount == nil || *row.StepCount != 1 ||
				!slices.Equal(runIDs(t, "reference snapshot", *row.Steps), []string{attempt}) {
				t.Errorf("the linked issue's snapshot did not include its native attempt: %s", response.Body)
			}
			if row.BillingOwner == nil || *row.BillingOwner != firstOwner {
				t.Errorf("the linked issue's snapshot did not keep its billing owner: %s", response.Body)
			}
			gone := decodeBody[logPage[includedStepsRow]](t, wantStatus(t, "read the reference after removal", rig.serve(request()), http.StatusOK))
			if gone.Total == nil || *gone.Total != 0 || len(gone.Items) != 0 {
				t.Errorf("the removed reference still listed issues: %+v", gone)
			}
			query.Del("ref")
			visible := wantStatus(t, "read the issue directly after removal", rig.serve(request()), http.StatusOK)
			visiblePage := decodeBody[logPage[billedIssue]](t, visible)
			if !strings.Contains(visible.Body.String(), after) || len(visiblePage.Items) != 1 ||
				visiblePage.Items[0].BillingOwner == nil || *visiblePage.Items[0].BillingOwner != nextOwner {
				t.Errorf("the independently visible issue did not get its new title and billing owner: %s", visible.Body)
			}
		})
	}
}

func requireNativeParityStepIDs(t *testing.T, what string, steps nativeParityStepPage, want []string) {
	t.Helper()
	if ids := runIDs(t, what, steps.Items); steps.Total != len(want) || !slices.Equal(ids, want) {
		t.Fatalf("%s returned step IDs %v of %d, want %v of %d", what, ids, steps.Total, want, len(want))
	}
}

func seedNativeParityRerun(t *testing.T, rig taskWorkflowRig, reader tourCaller) (ids []string, worker string) {
	t.Helper()
	rig.setPlan(t, graphTask("work"))
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	rig.confirm(t, attempt, team, rig.worker(t, "first-launch-"+rig.issue.Key))
	path := "/runs/" + attempt + "/launches/"
	wantStatus(t, "retire the first native launch", rig.call(t, http.MethodDelete, path+"1?cancel=true", rig.daemon, nil), http.StatusOK)
	rerun := rig.worker(t, "rerun-launch-"+rig.issue.Key)
	wantStatus(t, "confirm the second native launch", rig.call(t, http.MethodPut, path+"2"+durableReportBind, rig.daemon, map[string]any{
		"team_run": team, "session": rerun.Token, "binding_id": uuid.NewString(), "readiness_revision": rig.launchRevision(t, attempt),
	}), http.StatusOK)

	const tied = "00000000-0000-0000-0000-000000000001"
	seedExec(t, rig.database, "record a second native attempt with the same start time", `
		with held as (
			update workflow_task_attempts set started_at = $4
			where issue_key = $1 and id = $2::uuid
			returning issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at
		), tied as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select issue_key, $3::uuid, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at
			from held returning id
		)
		insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select l.issue_key, tied.id, l.launch, tied.id::text, l.kind, l.place, l.start_no, $5, gen_random_uuid()
		from workflow_run_launches l cross join tied
		where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		rig.issue.Key, attempt, tied, stepStart, "tied-attempt-"+rig.issue.Key)

	writeHistory := func(id string, started time.Time) {
		t.Helper()
		wantStatus(t, "write a historical step", rig.call(t, http.MethodPut, "/steps/"+id, rig.daemon, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": started,
		}), http.StatusOK)
	}
	history := uuid.NewString()
	writeHistory(history, stepStart.Add(-2*time.Minute))
	writeHistory(attempt, stepStart.Add(-time.Minute))
	requireNativeParityStepIDs(t, "dedicated steps before deleting the historical twin", nativeParitySteps(t, rig, reader),
		[]string{history, attempt, tied})

	seedExec(t, rig.database, "delete the historical step node", `delete from workflow_nodes where kind = 'step' and id = $1`, attempt)
	if edges := countRows(t, rig.database, `
		select count(*) from workflow_tuples where from_kind = 'step' and from_id = $1 and kind = 'part_of'
			and to_kind = 'issue' and to_id = $2 and asserted`, attempt, rig.issue.Key); edges != 1 {
		t.Fatalf("the deleted historical step still needs one ownership edge, got %d", edges)
	}
	return []string{history, tied, attempt}, rerun.Token
}

func TestIssueListsMatchDedicatedStepsAcrossPagesAfterDeletingHistoricalTwins(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	project := tour.project(t)
	daemon := outageByItsDaemon(t, tour, project, nil).As
	reader := tourPerson("alice")
	const pageSize = 20
	keys := make([]string, pageSize+1)
	for index := range keys {
		key := createProjectIssue(t, tour.handler, project, "Step parity issue "+strconv.Itoa(index+1), "")
		setBoardRank(t, tour.database, key, string(rune('a'+index)))
		keys[index] = key
	}

	wantIDs := map[string][]string{}
	dedicated := make(map[string]nativeParityStepPage, len(keys))
	for index, key := range keys {
		rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: key}, daemon: daemon}
		var worker string
		if index == 0 || index == pageSize {
			wantIDs[key], worker = seedNativeParityRerun(t, rig, reader)
		}
		steps := nativeParitySteps(t, rig, reader)
		requireNativeParityStepIDs(t, "dedicated steps for "+key, steps, wantIDs[key])
		if worker != "" {
			for index, item := range steps.Items[1:] {
				var record model.StepRecord
				if err := json.Unmarshal(item, &record); err != nil {
					t.Fatalf("decode native step for %s: %v", key, err)
				}
				if record.Attempt != index+1 || record.StartedAt == nil || !record.StartedAt.Equal(stepStart) {
					t.Fatalf("native step for %s did not have tied start %s and attempt ordinal %d: %s", key, stepStart, index+1, item)
				}
				if index == 1 && (record.Session != worker || record.Result != "") {
					t.Fatalf("rerun step for %s did not use the active second launch with worker %s: %s", key, worker, item)
				}
			}
		}
		dedicated[key] = steps
	}

	for _, pattern := range []string{"/issues", "/projects/{key}/issues"} {
		mounted := tour.requireMounted(t, http.MethodGet, pattern)
		for _, offset := range []int{0, 20} {
			query := url.Values{
				"include": {"steps"}, "sort": {"rank"}, "limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)},
			}
			if pattern == "/issues" {
				query.Set("project", project)
			}
			request := tour.request(t, mounted, tourRequest{
				As: reader, Path: map[string]string{"key": project}, Query: query,
			}, "")
			target := request.URL.RequestURI()
			page := decodeBody[logPage[includedStepsRow]](t, wantStatus(t, target, tour.serve(request), http.StatusOK))
			wantKeys := keys[offset:min(offset+pageSize, len(keys))]
			if page.Total == nil || *page.Total != len(keys) || page.Limit != pageSize || page.Offset != offset || len(page.Items) != len(wantKeys) {
				t.Fatalf("%s returned page %+v, want %d of %d issues at limit %d offset %d",
					target, page, len(wantKeys), len(keys), pageSize, offset)
			}
			for index, row := range page.Items {
				if row.Key != wantKeys[index] || row.Steps == nil || row.StepCount == nil {
					t.Fatalf("%s row %d did not return issue %s with steps and step_count: %+v", target, index, wantKeys[index], row)
				}
				listed := nativeParityStepPage{Items: *row.Steps, Total: *row.StepCount}
				requireNativeParityStepIDs(t, target+" issue "+row.Key, listed, wantIDs[row.Key])
				if own := dedicated[row.Key]; listed.Total != own.Total || !slices.Equal(rawTexts(listed.Items), rawTexts(own.Items)) {
					t.Errorf("%s step records or total for %s differ from the dedicated route:\nlist: %s of %d\ndedicated: %s of %d",
						target, row.Key, listed.Items, listed.Total, own.Items, own.Total)
				}
			}
		}
	}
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
	checkNativeStepGrantRevocation(t, false)
}

func TestNativeStepsHideLaunchAfterSourceProjectGrantRevocation(t *testing.T) {
	t.Parallel()
	checkNativeStepGrantRevocation(t, true)
}

func checkNativeStepGrantRevocation(t *testing.T, sourceGrant bool) {
	t.Helper()
	const lateTitle = "title written after revocation"
	type listCase struct {
		name, pattern    string
		filtered, routed bool
	}
	routes := []listCase{
		{"global", "/issues", true, false},
		{"project", "/projects/{key}/issues", true, false},
		{"dedicated", "/issues/{key}/steps", false, false},
	}
	if sourceGrant {
		routes = append(routes,
			listCase{"global-plain", "/issues", false, false},
			listCase{"project-plain", "/projects/{key}/issues", false, false},
			listCase{"global-filtered-status", "/issues", true, true},
			listCase{"project-filtered-status", "/projects/{key}/issues", true, true},
			listCase{"global-plain-status", "/issues", false, true},
			listCase{"project-plain-status", "/projects/{key}/issues", false, true},
		)
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			hook := &nativeStepViewerRead{}
			source := tracedStepParityRig(t, hook)
			executor := source
			var team, attempt string
			if sourceGrant {
				source.setPlan(t, graphTask("work"))
				team = uuid.NewString()
				attempt = source.take(t, "work", team)
				seedExec(t, source.database, "make the source project private",
					`update projects set visibility = 'private' where key = $1`, legionProjectOf(source.issue.Key))
			} else {
				executor, team, attempt = takeNativeStepFromPrivateTeam(t, source)
			}
			seedSnapshotReader(t, source.database)
			reader := tourPerson(snapshotReader)
			grantPath := "/api/v2/projects/" + legionProjectOf(executor.issue.Key) + "/access/persons/" + url.PathEscape(reader.Login)
			wantStatus(t, "read the private project's issue before the grant", executor.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			wantStatus(t, "grant access to the private project", dispatchRequest(t, source.handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
			wantStatus(t, "read the private project's issue with the grant", executor.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusOK)

			mounted := source.requireMounted(t, http.MethodGet, route.pattern)
			key, query := source.issue.Key, url.Values{"include": {"steps"}, "limit": {"20"}}
			if route.filtered {
				query.Set("key", source.issue.Key)
			}
			visible := ""
			switch route.pattern {
			case "/issues":
				query.Set("project", legionProjectOf(key))
				if sourceGrant {
					project := source.project(t)
					visible = createProjectIssue(t, source.handler, project, "Issue still visible after revocation", "")
					query.Add("project", project)
					if route.filtered {
						query.Add("key", visible)
					}
				}
			case "/projects/{key}/issues":
				key = legionProjectOf(key)
			case "/issues/{key}/steps":
				query = url.Values{"limit": {"200"}}
			}
			if route.routed {
				query.Set("route_status", "no_holder")
				for _, issue := range []string{source.issue.Key, visible} {
					if issue != "" {
						wantStatus(t, "give the fixture issue a route", dispatchRequest(t, source.handler, http.MethodPatch,
							"/api/v1/issues/"+issue, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
					}
				}
			}
			request := func(caller tourCaller) *http.Request {
				return source.request(t, mounted, tourRequest{As: caller, Path: map[string]string{"key": key}, Query: query}, "")
			}
			readPage := func(what string, response *httptest.ResponseRecorder) nativeParityStepPage {
				t.Helper()
				wantStatus(t, what, response, http.StatusOK)
				if route.pattern == "/issues/{key}/steps" {
					return decodeBody[nativeParityStepPage](t, response)
				}
				list := decodeBody[struct {
					Items []includedStepsRow `json:"items"`
				}](t, response)
				for _, row := range list.Items {
					if row.Key == source.issue.Key && row.Steps != nil && row.StepCount != nil {
						return nativeParityStepPage{Items: *row.Steps, Total: *row.StepCount}
					}
				}
				t.Fatalf("%s did not return the source issue with steps and step_count: %s", what, response.Body)
				return nativeParityStepPage{}
			}
			if before := readPage("read source steps before confirmation", source.serve(request(reader))); before.Total != 0 || len(before.Items) != 0 {
				t.Fatalf("before confirmation got %d of %d steps, want zero", len(before.Items), before.Total)
			}

			worker := executor.worker(t, "native-after-grant-revocation-worker")
			launch := source.requestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, executor.daemon,
				map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.launchRevision(t, attempt)})
			confirmations := 0
			revoke := func() {
				wantStatus(t, "revoke access to the private project", dispatchRequest(t, source.handler, http.MethodDelete, grantPath, nil, "alice"), http.StatusOK)
			}
			hook.act = func() {
				revoke()
				if sourceGrant {
					seedExec(t, source.database, "change the source issue's title after revocation",
						`update issues set title = $2 where key = $1`, source.issue.Key, lateTitle)
				}
				wantStatus(t, "confirm the launch after revocation", source.serve(launch), http.StatusOK)
				confirmations++
			}
			race := func() *httptest.ResponseRecorder {
				hook.ran.Store(false)
				hook.armed.Store(true)
				racing := request(reader)
				response := source.serve(racing.WithContext(context.WithValue(racing.Context(), nativeStepViewerReadKey{}, hook)))
				if !hook.ran.Load() {
					t.Fatal("the viewer-read hook did not revoke the grant")
				}
				return response
			}
			revoked := race()
			if confirmations != 1 {
				t.Fatalf("the viewer-read hook completed %d launch confirmations, want one", confirmations)
			}
			retainedResponse := source.serve(request(executor.daemon))
			if sourceGrant && route.pattern != "/issues/{key}/steps" && !strings.Contains(retainedResponse.Body.String(), lateTitle) {
				t.Fatalf("retained reader did not see the title written after revocation: %s", retainedResponse.Body)
			}
			retained := readPage("read source steps with retained access", retainedResponse)
			if retained.Total != 1 || len(retained.Items) != 1 {
				t.Fatalf("retained reader got %d of %d steps, want one", len(retained.Items), retained.Total)
			}
			var step model.StepRecord
			if err := json.Unmarshal(retained.Items[0], &step); err != nil {
				t.Fatal(err)
			}
			if step.Issue != source.issue.Key || step.ID != attempt || step.Session != worker.Token {
				t.Fatalf("retained reader did not get issue %s, attempt %s, and worker %s: %s",
					source.issue.Key, attempt, worker.Token, retained.Items[0])
			}
			if persisted := countRows(t, source.database, `
				select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2 and session <> ''`,
				source.issue.Key, attempt); persisted != 1 {
				t.Fatalf("persisted %d launches with worker sessions for attempt %s, want one", persisted, attempt)
			}
			wantStatus(t, "read the private project's issue after revocation", executor.call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			body := revoked.Body.String()
			if strings.Contains(body, attempt) || strings.Contains(body, worker.Token) {
				t.Errorf("revoked reader saw attempt %s or worker %s: %s", attempt, worker.Token, body)
			}
			if sourceGrant {
				requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 0, revoked)
				if route.pattern != "/issues/{key}/steps" {
					wantStatus(t, "restore access before the offset read", dispatchRequest(t, source.handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
					query.Set("offset", "20")
					hook.act = revoke
					if route.name == "global-plain" {
						query.Set("sort", "rank")
						setBoardRank(t, source.database, source.issue.Key, "z")
						setBoardRank(t, source.database, visible, "y")
						for index := range 20 {
							earlier := createProjectIssue(t, source.handler, legionProjectOf(visible), "Earlier visible issue "+strconv.Itoa(index+1), "")
							setBoardRank(t, source.database, earlier, string(rune('a'+index)))
						}
						before := readPage("read the source attempt on the second page", source.serve(request(reader)))
						requireNativeParityStepIDs(t, "source attempt on the second page", before, []string{attempt})
						response := wantStatus(t, "read the second page through revocation", race(), http.StatusOK)
						page := decodeBody[logPage[includedStepsRow]](t, response)
						if page.Total == nil || *page.Total != 21 || page.Offset != 20 || len(page.Items) != 1 || page.Items[0].Key != visible {
							t.Fatalf("the second page should retain only the last visible issue: %s", response.Body)
						}
						for _, withheld := range []string{lateTitle, attempt, worker.Token} {
							if strings.Contains(response.Body.String(), withheld) {
								t.Errorf("the second page exposed a revoked issue detail: %s", response.Body)
							}
						}
					} else {
						requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 20, race())
					}
				}
				if route.name == "project" {
					wantStatus(t, "restore access before the blank-key read", dispatchRequest(t, source.handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
					query.Del("offset")
					query.Set("key", " ")
					requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 0, race())
				}
				return
			}
			hidden := readPage("read source steps with revoked executing-project access", revoked)
			if hidden.Total != 0 || len(hidden.Items) != 0 {
				t.Errorf("revoked reader got %d of %d steps, want zero: %s", len(hidden.Items), hidden.Total, body)
			}
		})
	}
}

func requireNativeSourceStepsHidden(t *testing.T, pattern, title, visible string, offset int, response *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(response.Body.String(), title) {
		t.Errorf("revoked reader received the title written after revocation: %s", response.Body)
	}
	refusal := ""
	switch pattern {
	case "/issues/{key}/steps":
		refusal = "ISSUE_NOT_FOUND"
	case "/projects/{key}/issues":
		refusal = "PROJECT_NOT_FOUND"
	}
	if refusal != "" {
		requireRefused(t, response, http.StatusNotFound, refusal)
		fields := decodeBody[map[string]json.RawMessage](t, response)
		for _, field := range []string{"items", "total", "steps", "step_count"} {
			if _, present := fields[field]; present {
				t.Errorf("the revoked read's refusal contains %s: %s", field, response.Body)
			}
		}
		return
	}
	page := decodeBody[logPage[includedStepsRow]](t, wantStatus(t, "read with revoked source access", response, http.StatusOK))
	wantTotal := 0
	if visible != "" {
		wantTotal = 1
	}
	wantRows := wantTotal
	if offset != 0 {
		wantRows = 0
	}
	if page.Total == nil || *page.Total != wantTotal || page.Offset != offset || len(page.Items) != wantRows {
		t.Fatalf("revoked reader got an unexpected issue page at offset %d: %s", offset, response.Body)
	}
	for _, row := range page.Items {
		if row.Key != visible || row.Steps == nil || len(*row.Steps) != 0 || row.StepCount == nil || *row.StepCount != 0 {
			t.Errorf("the page should retain only the visible issue and its empty steps: %s", response.Body)
		}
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
			select ('00000000-0000-0000-0000-' || lpad(spread.n::text, 12, '0'))::uuid as id, spread.n
			from generate_series(202, 1, -1) as spread(n)
		), attempts as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select a.issue_key, c.id, a.task_key, a.task_id, a.team_run, a.team_project, a.plan_id,
				a.plan_version, a.task, a.started_at + least(c.n, 198) * interval '1 second'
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
	checkLists := func(steps nativeParityStepPage, twins int) {
		t.Helper()
		trace.take()
		checkNativeStepListParity(t, rig, reader, steps, func(path string) {
			statements := trace.take()
			checkNativeStepPayloadReads(t, rig, path, statements, len(later)+1, twins)
			checkHistoricalStepVisits(t, rig, path, statements, 0)
		})
	}
	checkLists(steps, 1)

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
	checkLists(steps, 0)
}
