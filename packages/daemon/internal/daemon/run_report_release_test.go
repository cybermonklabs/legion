package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type releasedReportWant struct {
	unknown     bool
	conclusion  string
	disposition record.CheckRunDisposition
	counts      [7]int
	overBudget  bool
	censusLost  bool
}

type releasedReportObservation struct {
	head       string
	generation int64
	details    any
	counts     any
	want       releasedReportWant

	kept []record.CheckRunDetail

	superseded string
	silent     bool
}

type releasedReportCase struct {
	name         string
	number       int
	early        bool
	observations []releasedReportObservation
}

func toldReports(observations []releasedReportObservation) []releasedReportObservation {
	return slices.DeleteFunc(slices.Clone(observations), func(observation releasedReportObservation) bool { return observation.silent })
}

func releasedReportPair(conclusion string, disposition record.CheckRunDisposition) []record.CheckRunDetail {
	group := record.GroupFailed
	switch conclusion {
	case "success":
		group = record.GroupPassed
	case "cancelled":
		group = record.GroupCancelled
	}
	return []record.CheckRunDetail{
		{Name: "test", ID: 101, Status: "completed", Conclusion: conclusion, Group: group, Disposition: disposition,
			AppID: 15368, CheckSuiteID: "501", Workflow: "experiment-tests", WorkflowPath: ".github/workflows/experiment-tests.yaml",
			WorkflowRunID: "701", WorkflowEvent: "pull_request", RunAttempt: 1, URL: "https://example.test/runs/101"},
		{Name: "test", ID: 102, Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionCurrent,
			AppID: 15368, CheckSuiteID: "502", Workflow: "grade-tests", WorkflowPath: ".github/workflows/grade-tests.yaml",
			WorkflowRunID: "702", WorkflowEvent: "pull_request", RunAttempt: 1, URL: "https://example.test/runs/102"},
	}
}

func releasedReportOverflow() []record.CheckRunDetail {
	details := releasedReportPair("failure", record.DispositionCurrent)
	details = append(details,
		record.CheckRunDetail{Name: "zz-cancelled", ID: 103, Status: "completed", Conclusion: "cancelled", Group: record.GroupCancelled, Disposition: record.DispositionCurrent},
		record.CheckRunDetail{Name: "zz-unresolved", ID: 104, Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionUnresolved})
	for i := range 150 {
		details = append(details, record.CheckRunDetail{Name: fmt.Sprintf("zz-pass-%03d-%s", i, strings.Repeat("x", 80)), ID: int64(200 + i),
			Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionCurrent})
	}
	for i, run := range []record.CheckRunDetail{
		{Status: "completed", Conclusion: "failure", Group: record.GroupFailed, Disposition: record.DispositionCurrent},
		{Status: "completed", Conclusion: "cancelled", Group: record.GroupCancelled, Disposition: record.DispositionCurrent},
		{Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionUnresolved},
		{Status: "queued", Group: record.GroupQueued, Disposition: record.DispositionCurrent},
		{Status: "in_progress", Group: record.GroupRunning, Disposition: record.DispositionCurrent},
		{Status: "completed", Conclusion: "neutral", Group: record.GroupSkipped, Disposition: record.DispositionCurrent},
		{Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionCurrent},
	} {
		run.Name, run.ID = "zz-"+strings.Repeat("x", 9000), int64(1000+i)
		details = append(details, run)
	}
	return details
}

func releasedReportCases() []releasedReportCase {
	green := map[string]any{"passed": 20, "failed": 0, "cancelled": 0, "skipped": 0, "queued": 0, "running": 0, "unresolved": 0}
	mixed := releasedReportWant{conclusion: "failure", disposition: record.DispositionCurrent, counts: [7]int{1, 1, 0, 0, 0, 0, 0}}
	passed := releasedReportWant{conclusion: "success", disposition: record.DispositionCurrent, counts: [7]int{2, 0, 0, 0, 0, 0, 0}}
	cancelled := releasedReportWant{conclusion: "cancelled", disposition: record.DispositionCurrent, counts: [7]int{1, 0, 1, 0, 0, 0, 0}}
	unresolved := releasedReportWant{conclusion: "failure", disposition: record.DispositionUnresolved, counts: [7]int{1, 0, 0, 0, 0, 0, 1}}
	unknown := releasedReportWant{unknown: true}
	lost := releasedReportPair("failure", record.DispositionUnresolved)
	lost[1].Disposition = record.DispositionUnresolved
	return []releasedReportCase{
		{name: "settled before release", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
		}},
		{name: "a failure an earlier check notice reported", early: true, observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
		}},
		{name: "green legacy with empty details", observations: []releasedReportObservation{
			{generation: 1, details: []any{}, counts: green, want: unknown},
		}},
		{name: "green legacy with absent details", observations: []releasedReportObservation{
			{generation: 1, counts: green, want: unknown},
		}},
		{name: "green legacy with null details", observations: []releasedReportObservation{
			{generation: 1, details: json.RawMessage("null"), counts: green, want: unknown},
		}},
		{name: "green legacy with unreadable details", observations: []releasedReportObservation{
			{generation: 1, details: "all green", counts: green, want: unknown},
		}},
		{name: "settled while released with absent counts", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), want: mixed},
		}},
		{name: "mixed details with null counts", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: json.RawMessage("null"), want: mixed},
		}},
		{name: "mixed details with string counts", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: "all green", want: mixed},
		}},
		{name: "mixed details with unreadable object counts", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: map[string]any{"passed": "unreadable", "failed": 0}, want: mixed},
		}},
		{name: "cancelled run", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("cancelled", record.DispositionCurrent), counts: green, want: cancelled},
		}},
		{name: "unresolved run", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionUnresolved), counts: green, want: unresolved},
		}},
		{name: "detail-only meaningful change", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("success", record.DispositionCurrent), counts: green, want: passed},
			{generation: 2, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
		}},
		{name: "incomplete run census then its recovery", observations: []releasedReportObservation{
			{generation: 1, details: lost, counts: green,
				want: releasedReportWant{conclusion: "failure", disposition: record.DispositionUnresolved, counts: [7]int{0, 0, 0, 0, 0, 0, 2}, censusLost: true}},
			{generation: 2, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
		}},
		{name: "name-level refresh of a superseded run", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("success", record.DispositionCurrent), counts: green, want: passed, superseded: "cancelled"},
			{generation: 2, details: releasedReportPair("success", record.DispositionCurrent), counts: green, want: passed, superseded: "failure", silent: true},
			{generation: 3, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed, superseded: "failure"},
		}},
		{name: "settlement that leaves out a held failure", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
			{generation: 2, details: releasedReportPair("failure", record.DispositionCurrent)[1:], counts: green, want: unresolved,
				kept: releasedReportPair("failure", record.DispositionUnresolved)},
			{generation: 3, details: releasedReportPair("failure", record.DispositionCurrent)[1:], counts: green, want: unresolved, silent: true,
				kept: releasedReportPair("failure", record.DispositionUnresolved)},
			{generation: 4, details: releasedReportPair("cancelled", record.DispositionCurrent), counts: green, want: cancelled},
		}},
		{name: "newer legacy-only downgrade", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
			{generation: 2, counts: green, want: unknown},
		}},
		{name: "both details and counts corrupt", observations: []releasedReportObservation{
			{generation: 1, details: []any{map[string]any{"id": 101}}, counts: "all green", want: unknown},
		}},
		{name: "over-budget notice", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportOverflow(), counts: green,
				want: releasedReportWant{conclusion: "failure", disposition: record.DispositionCurrent, counts: [7]int{152, 2, 2, 1, 1, 1, 2}, overBudget: true}},
		}},
		{name: "head and version fence", observations: []releasedReportObservation{
			{generation: 1, details: releasedReportPair("failure", record.DispositionCurrent), counts: green, want: mixed},
			{head: strings.Repeat("b", 40), generation: 1, counts: green, want: unknown},
			{head: strings.Repeat("b", 40), generation: 2, details: releasedReportPair("cancelled", record.DispositionCurrent), counts: green, want: cancelled},
		}},
	}
}

func releasedReportPayload(number int, observation releasedReportObservation) map[string]any {
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	payload := map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(number), "sha": observation.head,
		"generation": observation.generation, "snapshot": fmt.Sprintf("%s-%d", observation.head, observation.generation),
		"check_runs": []map[string]any{{"name": "test", "id": 102, "conclusion": "success", "app_id": 15368}},
		"passed":     group("test"), "failed": group(), "cancelled": group(), "skipped": group(), "queued": group(), "running": group(),
	}
	if observation.superseded != "" {
		payload["check_runs"] = []map[string]any{{"name": "test", "id": 301, "conclusion": observation.superseded, "app_id": 15368}}
		payload["passed"], payload["superseded_run_ids"] = group(), []int64{301}
		payload[map[string]string{"failure": "failed", "cancelled": "cancelled"}[observation.superseded]] = group("test")
	}
	if observation.details != nil {
		payload["check_run_details"] = observation.details
	}
	if observation.counts != nil {
		payload["run_counts"] = observation.counts
	}
	return payload
}

func releasedReportSubject(number int) string {
	return "notifications.github." + strings.ReplaceAll(liveRepo, "/", ".") + ".pr." + strconv.Itoa(number) + ".checks"
}

func releasedReportJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func publishReleasedReport(t *testing.T, rig *idleWakeRig, subject, eventID string, payload map[string]any) {
	t.Helper()
	rig.publish(subject, "github", eventID, string(releasedReportJSON(t, payload)))
	idleRigEventually(t, "the settlement event "+eventID+" applied through intake", func() bool {
		var applied bool
		if err := rig.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'github' and event_id = $1)`, eventID).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
}

func replayReleasedReport(t *testing.T, rig *idleWakeRig, seq uint64, subject, eventID string, payload map[string]any, want intake.ReplayOutcome) {
	t.Helper()
	at := time.Now().UTC()
	envelope := releasedReportJSON(t, map[string]any{
		"event_id": eventID, "source": "github", "source_event_id": eventID + "-source", "topic": subject,
		"dedupe_key": eventID, "issued_at": at.UnixMilli(), "payload_summary": "checks settled",
		"payload": string(releasedReportJSON(t, payload)), "trace_id": eventID + "-trace",
	})
	var given record.IntakeFailure
	records := record.NewStore()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := records.NoteFailure(ctx, tx, record.IntakeMessage{
			Project: rig.cfg.Project, Consumer: "legion-go-" + rig.cfg.Project + "-github", Subject: subject,
			StreamSeq: seq, StoredAt: at.Add(-time.Hour), Payload: envelope, EventSource: "github", EventID: eventID,
		}, 2, "the settlement handler failed", at.Add(-time.Minute))
		if err != nil {
			return err
		}
		var changed bool
		given, changed, err = records.GiveUpIntakeMessage(ctx, tx, rig.cfg.Project, failure.ID, record.GiveUpBound, "the settlement handler failed", at)
		if err == nil && !changed {
			return fmt.Errorf("settlement failure %d was not given up", failure.ID)
		}
		return err
	}); err != nil {
		t.Fatalf("persist settlement %s for intake replay: %v", eventID, err)
	}
	status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/intake/replay",
		api.OperatorIntakeReplayRequest{IntakeSelection: api.IntakeSelection{GiveUp: given.ID}}, true)
	var answer api.IntakeReplayResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || len(answer.Replayed) != 1 ||
		answer.Replayed[0].ID != given.ID || answer.Replayed[0].Outcome != want {
		t.Fatalf("replay settlement %s: HTTP %d %s, want give-up %d %s", eventID, status, body, given.ID, want)
	}
}

func releasedReportEarlyNotice(number int, head string) string {
	return fmt.Sprintf("The CI job for check \"k1\" failed for %s#%d at %s.", liveRepo, number, head)
}

func publishEarlyCheckFailure(t *testing.T, rig *idleWakeRig, issue idleRigIssue, number int, head string) {
	t.Helper()
	rig.publishDispatch("notifications.dispatch.issue."+issue.key+".check.state_changed", map[string]any{
		"issue_key": issue.key, "project": rig.cfg.Project, "seq": readIssue(t, rig.pool, issue.key).LastDispatchSeq + 1,
		"type": "check.state_changed", "actor": map[string]string{"kind": "system", "id": "dispatch"}, "notify": false,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"issue": issue.key, "repo": liveRepo, "head": head, "pull_requests": []int{number}, "checks": []string{"k1"},
			"check": "k1", "check_version": 1, "state": "no", "reason": "fail", "roles": []string{}, "results": []string{},
			"ci_case": "failure", "failed_ci_run_ids": []int64{101}, "serial": 1,
		},
	})
	idleRigEventually(t, "the early notice of the failed check", func() bool {
		var queued bool
		if err := rig.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'check-failure-delivery'
			and event_id like $1)`, "%:"+head+"/%ci-run:101").Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued
	})
}

func assertEarlyNotice(t *testing.T, messages []idleRigMessage, tc releasedReportCase, role claim.Role) {
	t.Helper()
	want, count := 0, 0
	if tc.early && role == claim.RoleImplementer {
		want = 1
	}
	for _, message := range messages {
		text := releasedReportInboxText(t, message.Text)
		if !strings.HasPrefix(text, releasedReportEarlyNotice(tc.number, tc.observations[0].head)) {
			continue
		}
		count++
		if strings.Contains(text, "run 101") || strings.Contains(text, "experiment-tests") {
			t.Fatalf("the early notice names the failed run, so %s tests nothing: %s", tc.name, text)
		}
	}
	if count != want {
		t.Fatalf("%s received %d early notices of the failed check for %s, want %d", role, count, tc.name, want)
	}
}

func releasedReportPrefix(number int) string {
	return fmt.Sprintf("Pull request %s#%d: CI settled at ", liveRepo, number)
}

func releasedReportRows(t *testing.T, rig *idleWakeRig, issue string, number int) map[string]int {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select payload->>'role', count(*) from outbox
		where issue = $1 and kind = 'role_message' and starts_with(payload->>'body', $2)
		group by payload->>'role'`, issue, releasedReportPrefix(number))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var role string
		var count int
		if err := rows.Scan(&role, &count); err != nil {
			t.Fatal(err)
		}
		counts[role] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

func assertReleasedReportStored(t *testing.T, rig *idleWakeRig, issue string, number int, observation releasedReportObservation) {
	t.Helper()
	var pr *record.PullRequest
	if err := store.TransactWith(t.Context(), rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = rig.records.PullRequestByNumber(ctx, tx, liveRepo, number)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if pr == nil {
		t.Fatalf("pull request #%d was not stored", number)
	}
	snapshot := fmt.Sprintf("%s-%d", observation.head, observation.generation)
	if pr.Issue != issue || pr.HeadSHA != observation.head || pr.CheckedHead != observation.head ||
		pr.Generation != observation.generation || pr.Snapshot != snapshot || pr.Report == nil ||
		pr.Report.Head != observation.head || pr.Report.Generation != observation.generation || pr.Report.Snapshot != snapshot {
		t.Errorf("stored pull request #%d = %+v, want head %s generation %d snapshot %s with its own persisted report", number, pr, observation.head, observation.generation, snapshot)
		return
	}
	runID, conclusion, failing, cancelled := int64(102), record.RunSucceeded, 0, 0
	switch observation.superseded {
	case "failure":
		runID, conclusion, failing = 301, record.RunFailed, 1
	case "cancelled":
		runID, conclusion, cancelled = 301, record.RunCancelled, 1
	}
	if len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Name != "test" || pr.CheckRuns[0].ID != runID ||
		pr.CheckRuns[0].Conclusion != conclusion || len(pr.Failing) != failing || len(pr.Cancelled) != cancelled {
		t.Fatalf("stored legacy projection of #%d = runs %+v, failed %v, cancelled %v; want run %d alone as %s", number, pr.CheckRuns, pr.Failing, pr.Cancelled, runID, conclusion)
	}
	if pr.Report.Unknown != observation.want.unknown {
		t.Errorf("stored report of #%d = %+v, want unknown=%t", number, pr.Report, observation.want.unknown)
		return
	}
	if observation.want.unknown {
		if len(pr.Report.Details) != 0 {
			t.Errorf("unknown report of #%d retained stale details: %+v", number, pr.Report)
		}
	} else {
		details := observation.kept
		if details == nil {
			details = observation.details.([]record.CheckRunDetail)
		}
		if len(pr.Report.Details) != len(details) {
			t.Errorf("stored report of #%d has %d distinct runs, want %d", number, len(pr.Report.Details), len(details))
			return
		}
		found := map[int64]record.CheckRunDetail{}
		for _, run := range pr.Report.Details {
			found[run.ID] = run
		}
		if len(found) != len(details) || found[101].Name != "test" || found[101].Conclusion != observation.want.conclusion ||
			found[101].Disposition != observation.want.disposition || found[101].Workflow != "experiment-tests" || found[101].WorkflowRunID != "701" ||
			found[102].Name != "test" || found[102].Conclusion != "success" || found[102].Workflow != "grade-tests" || found[102].WorkflowRunID != "702" {
			t.Errorf("stored distinct run identities of #%d = %+v", number, pr.Report.Details)
		}
	}
	remembered := false
	for _, settled := range pr.SettledHeads {
		if settled.Head == observation.head {
			remembered = settled.Generation == observation.generation && settled.Snapshot == snapshot && reflect.DeepEqual(settled.Report, pr.Report)
		}
	}
	if !remembered {
		t.Errorf("head memory of #%d = %+v, want the accepted report retained at %s", number, pr.SettledHeads, snapshot)
	}
}

var releasedReportEntry = regexp.MustCompile(`"([^"]+)" ([a-z_]+) \(([^)]*)\)`)
var releasedReportCount = regexp.MustCompile(`([0-9]+) (passed|failed|cancelled|skipped|queued|running|unresolved)\b`)

func releasedReportCounts(t *testing.T, text string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, match := range releasedReportCount.FindAllStringSubmatch(text, -1) {
		if _, duplicate := counts[match[2]]; duplicate {
			t.Fatalf("duplicate outcome %s in counts %q", match[2], text)
		}
		count, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatal(err)
		}
		counts[match[2]] = count
	}
	return counts
}

func releasedReportInboxText(t *testing.T, text string) string {
	t.Helper()
	if strings.HasPrefix(text, `"`) {
		var body string
		if err := json.Unmarshal([]byte(text), &body); err != nil {
			t.Fatalf("decode the Envoy inbox's report payload: %v", err)
		}
		return body
	}
	return text
}

func assertReleasedReportNotice(t *testing.T, text string, number int, observation releasedReportObservation) {
	t.Helper()
	if !strings.HasPrefix(text, releasedReportPrefix(number)+observation.head) {
		t.Fatalf("notice = %q, want pull request #%d at its own head %s", text, number, observation.head)
	}
	lower := strings.ToLower(text)
	if observation.want.unknown {
		if !strings.Contains(lower, "unknown") || strings.Contains(lower, "run counts:") || strings.Contains(text, "experiment-tests") || strings.Contains(text, "workflow run 701") || strings.Contains(text, "run 101,") {
			t.Fatalf("notice = %q, want unknown without another version's detailed failed run", text)
		}
		if shown := []rune(lower); !strings.Contains(string(shown[:min(len(shown), 159)]), "unknown") {
			t.Fatalf("notice = %q, want its first 159 characters, all an inbox shows, to call the result unknown", text)
		}
		return
	}
	found := map[int64][]string{}
	listedPasses := 0
	for _, entry := range releasedReportEntry.FindAllStringSubmatch(text, -1) {
		if entry[2] == "success" {
			listedPasses++
		}
		for _, id := range []int64{101, 102, 103, 104} {
			if strings.HasPrefix(entry[3], "run "+strconv.FormatInt(id, 10)+",") {
				if _, duplicate := found[id]; duplicate {
					t.Fatalf("run %d was listed twice in %q", id, text)
				}
				found[id] = entry
			}
		}
	}
	first, second := found[101], found[102]
	other := "success"
	if observation.want.censusLost {
		other = "unresolved"
	}
	if len(first) == 0 || len(second) == 0 || first[1] != "test" || second[1] != "test" || second[2] != other ||
		!strings.Contains(first[3], `"experiment-tests"`) || !strings.Contains(first[3], "workflow run 701") ||
		!strings.Contains(second[3], `"grade-tests"`) || !strings.Contains(second[3], "workflow run 702") {
		t.Fatalf("notice = %q, want both same-named runs 101/102 with their own workflow names, workflow run ids, and outcomes", text)
	}
	word := observation.want.conclusion
	if observation.want.disposition == record.DispositionUnresolved {
		word = "unresolved"
		if !strings.Contains(first[3], "observed "+observation.want.conclusion) {
			t.Fatalf("run 101 lost its observed conclusion in %q", text)
		}
	}
	if first[2] != word || observation.want.conclusion != "success" && strings.Index(text, first[0]) > strings.Index(text, second[0]) {
		t.Fatalf("notice = %q, want run 101 reported as %s before the successful run", text, word)
	}
	_, summary, ok := strings.Cut(text, "; run counts: ")
	if !ok {
		t.Fatalf("notice has no derived run counts: %s", text)
	}
	got := releasedReportCounts(t, summary)
	if said := strings.Index(text, "incomplete"); (observation.want.counts[6] > 0) != (said >= 0) ||
		said > strings.Index(text, first[0]) || said > releasedReportCount.FindStringIndex(text)[0] {
		t.Fatalf("notice = %q, want it to call the result incomplete, before any run or count, only beside an unresolved run", text)
	}
	outcomes := []string{"passed", "failed", "cancelled", "skipped", "queued", "running", "unresolved"}
	if len(got) != len(outcomes) {
		t.Fatalf("notice counts = %v, want all seven outcomes: %s", got, text)
	}
	for i, outcome := range outcomes {
		if got[outcome] != observation.want.counts[i] {
			t.Fatalf("notice counts %s=%d, want %d derived from the run details: %s", outcome, got[outcome], observation.want.counts[i], text)
		}
	}
	if !observation.want.overBudget {
		return
	}
	_, omitted, ok := strings.Cut(text, "; not listed: ")
	if !ok {
		t.Fatalf("over-budget notice omitted no outcome counts: %s", text)
	}
	omitted, _, ok = strings.Cut(omitted, "; run counts: ")
	if !ok {
		t.Fatalf("over-budget notice has no complete counts after its omitted counts: %s", text)
	}
	left := releasedReportCounts(t, omitted)
	if len(left) != 7 || left["failed"] != 1 || left["cancelled"] != 1 || left["unresolved"] != 1 ||
		left["queued"] != 1 || left["running"] != 1 || left["skipped"] != 1 || left["passed"] <= 0 || left["passed"] != 152-listedPasses {
		t.Fatalf("omitted outcomes = %v after listing %d successful runs, want each oversized outcome plus every omitted success: %s", left, listedPasses, text)
	}
	if len(found[103]) == 0 || found[103][2] != "cancelled" || len(found[104]) == 0 || found[104][2] != "unresolved" {
		t.Fatalf("bounded notice lost its cancelled or unresolved identity: %s", text)
	}
	_, listing, _ := strings.Cut(text, observation.head)
	listing, _, _ = strings.Cut(listing, ". Nothing moved on it:")
	if len(listing) > 8<<10 {
		t.Fatalf("run and status listing has %d bytes, want at most 8192", len(listing))
	}
}

func TestRunReportsReachAProjectReleasedWorkerAfterBoot(t *testing.T) {
	t.Parallel()
	cases := releasedReportCases()
	for i := range cases {
		cases[i].number = 4200 + i
		for j := range cases[i].observations {
			if cases[i].observations[j].head == "" {
				cases[i].observations[j].head = idleRigHead(fmt.Sprintf("%02d-%s", i, cases[i].name))
			}
		}
	}
	var deliveryReady atomic.Bool
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, noWakeJitter: true, podLoadSettle: idleRigFastPodLoadSettle,
		projectSecretsOnWrite: true, seededLaunchersOnly: true, unpacedKubeRequests: true, outboxSweep: idleRigTick,
		releaseTiming: projectReleaseTiming{deliveryNow: func(claim.Token) time.Time {
			at := time.Now()
			if deliveryReady.Load() {
				return at.Add(config.ClaimFirstTurnBound + roleTakenMargin)
			}
			return at
		}},
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue("reports")
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, tc := range cases {
					if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
						Issue: issue.key, Repo: liveRepo, Number: tc.number, Branch: "legion/" + issue.key,
						HeadSHA: tc.observations[0].head, HeadUpdatedAt: time.Now().Add(-time.Hour).UTC(), State: record.PullRequestOpen,
					}); err != nil {
						return err
					}
				}
				for _, statement := range []string{
					`create function released_report_hold() returns trigger language plpgsql as $$
						begin new.next_at = greatest(new.next_at, now() + interval '1 hour'); return new; end $$`,
					`create trigger released_report_hold before insert on outbox for each row
						when (new.kind = 'role_message') execute function released_report_hold()`,
				} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the reporting pull requests and hold their notice delivery dates: %v", err)
			}
		},
	}, idleRigSeed{name: "reports", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect}})
	rig.launchAll()
	issue := rig.issue("reports")
	rig.awaitReportsSinceLastTurn()
	before := readIssue(t, rig.pool, issue.key)
	if before == nil || before.Phase != phase.Implementing || len(before.Running) != 1 || before.Running[0].Role != claim.RoleImplementer {
		t.Fatalf("initial running issue = %+v, want its implementer still at the implementing step", before)
	}
	starts := rig.watchStarts()
	checkUnmoved := func() {
		t.Helper()
		now := readIssue(t, rig.pool, issue.key)
		if now == nil || now.Phase != before.Phase || now.Generation != before.Generation || !reflect.DeepEqual(now.Running, before.Running) {
			t.Fatalf("settlement changed phase or running step: before %+v, after %+v", before, now)
		}
		seen, err := starts.seen()
		if err != nil {
			t.Fatal(err)
		}
		for _, rows := range seen {
			for _, row := range rows {
				if row.issue == issue.key {
					t.Fatalf("settlement queued a start instead of reporting without a start: %+v", row)
				}
			}
		}
	}
	checkQueued := func(tc releasedReportCase, count int) {
		t.Helper()
		rows := releasedReportRows(t, rig, issue.key, tc.number)
		if len(rows) != 2 || rows[string(rig.roleToken(issue, claim.RoleImplementer))] != count || rows[string(rig.roleToken(issue, claim.RoleArchitect))] != count {
			t.Fatalf("%s: generated notices per recipient = %v, want %d each for implementer and architect", tc.name, rows, count)
		}
	}
	baseline := cases[0]
	baselinePayload := releasedReportPayload(baseline.number, baseline.observations[0])
	publishReleasedReport(t, rig, releasedReportSubject(baseline.number), "released-report-before-release", baselinePayload)
	assertReleasedReportStored(t, rig, issue.key, baseline.number, baseline.observations[0])
	checkQueued(baseline, 1)
	checkUnmoved()

	registered := map[claim.Role]int{}
	for _, role := range issue.roles {
		registered[role] = rig.agents.role(issue.key, string(role)).Registered
	}
	started := rig.startRelease("30s")
	release, _ := rig.awaitReleaseFinished()
	if release.ID != started.ID || releaseLine(t, release, issue.pod).Outcome != api.ReleaseDeletedClean || rig.kube.sandbox(issue.pod) != nil {
		t.Fatalf("explicit project release = %+v, want the reporting worker's clean pod deleted", release)
	}
	for _, role := range issue.roles {
		token := rig.roleToken(issue, role)
		line := releaseClaimLine(t, release, token)
		if line.Ended != api.ReleasedClaimStopped || !line.BootStarts || !rig.claimReleaseStopped(token) {
			t.Fatalf("release claim %s = %+v, want it explicitly stopped and owed a boot start", token, line)
		}
	}

	seq := uint64(1000000)
	for i, tc := range cases {
		if i == 0 {
			continue
		}
		if tc.early {
			publishEarlyCheckFailure(t, rig, issue, tc.number, tc.observations[0].head)
		}
		for j, observation := range tc.observations {
			if j > 0 && observation.head != tc.observations[j-1].head {
				publishReleasedReport(t, rig, "notifications.github."+strings.ReplaceAll(liveRepo, "/", ".")+".pr."+strconv.Itoa(tc.number),
					fmt.Sprintf("released-report-head-moved-%d", tc.number), map[string]any{
						"kind": "pr", "repo": liveRepo, "number": strconv.Itoa(tc.number), "action": "synchronize",
						"head_ref": "legion/" + issue.key, "head_repo": liveRepo, "before": tc.observations[j-1].head,
						"head_sha": observation.head, "sender": "legion-implementer[bot]", "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
					})
			}
			payload := releasedReportPayload(tc.number, observation)
			eventID := fmt.Sprintf("released-report-%d-%d", tc.number, j)
			if strings.HasPrefix(tc.name, "settled while released") {
				publishReleasedReport(t, rig, releasedReportSubject(tc.number), eventID, payload)
			} else {
				seq++
				replayReleasedReport(t, rig, seq, releasedReportSubject(tc.number), eventID, payload, intake.ReplayApplied)
			}
			assertReleasedReportStored(t, rig, issue.key, tc.number, observation)
			checkQueued(tc, len(toldReports(tc.observations[:j+1])))
			checkUnmoved()
		}
		if len(tc.observations) > 1 {
			older := tc.observations[0]
			if older.head != tc.observations[len(tc.observations)-1].head {
				older.generation = 99
			}
			seq++
			replayReleasedReport(t, rig, seq, releasedReportSubject(tc.number), fmt.Sprintf("released-report-stale-%d", tc.number),
				releasedReportPayload(tc.number, older), intake.ReplayApplied)
			last := tc.observations[len(tc.observations)-1]
			assertReleasedReportStored(t, rig, issue.key, tc.number, last)
			checkQueued(tc, len(toldReports(tc.observations)))
			if last.generation > 1 {
				older.head, older.generation = last.head, last.generation-1
				seq++
				replayReleasedReport(t, rig, seq, releasedReportSubject(tc.number), fmt.Sprintf("released-report-older-version-%d", tc.number),
					releasedReportPayload(tc.number, older), intake.ReplayApplied)
				assertReleasedReportStored(t, rig, issue.key, tc.number, last)
				checkQueued(tc, len(toldReports(tc.observations)))
			}
		}
	}
	publishReleasedReport(t, rig, releasedReportSubject(baseline.number), "released-report-unchanged-redelivery", baselinePayload)
	seq++
	replayReleasedReport(t, rig, seq, releasedReportSubject(baseline.number), "released-report-before-release", baselinePayload, intake.ReplayAlreadyApplied)
	checkQueued(baseline, 1)
	checkUnmoved()
	for _, role := range issue.roles {
		seen := rig.agents.role(issue.key, string(role))
		if seen.Registered != registered[role] {
			t.Fatalf("settlements restarted %s before a boot: registrations %d, want %d", role, seen.Registered, registered[role])
		}
		for _, message := range seen.Messages {
			if strings.Contains(message.Text, ": CI settled at ") {
				t.Fatalf("report reached %s before its released worker returned: %+v", role, message)
			}
		}
		rig.agents.setPlan(issue.key, string(role), idleRigPlan{TakeTurn: true})
	}
	rig.dueNow(issue.key, record.OutboxKindRoleMessage)
	idleRigEventually(t, "the explicit project release retaining its generated CI notices", func() bool {
		for _, row := range rig.outboxRowsOf(issue.key, record.OutboxKindRoleMessage) {
			if strings.Contains(row.lastError, api.ProjectReleaseHeldSentence) && row.attempts == 0 {
				return true
			}
		}
		return false
	})

	rig.stopDaemon()
	for _, tc := range cases {
		checkQueued(tc, len(toldReports(tc.observations)))
	}
	restarted := time.Now().UTC()
	rig.restart()
	for _, role := range issue.roles {
		token := rig.roleToken(issue, role)
		idleRigEventually(t, "the boot starting and registering the released "+string(role), func() bool {
			return rig.agents.role(issue.key, string(role)).Registered > registered[role] && idleRigWorking(rig.api.claim(token))
		})
	}
	listener := notify.New(rig.listener.url, "")
	for _, role := range issue.roles {
		token := rig.roleToken(issue, role)
		idleRigEventually(t, "the restarted "+string(role)+" holding its real Envoy role", func() bool {
			holder, err := listener.RoleHolder(t.Context(), string(token))
			return err == nil && holder.Session != "" && holder.Session == rig.api.claim(token).Session && holder.State == notify.StateLive
		})
	}
	deliveryReady.Store(true)
	if _, err := rig.pool.Exec(t.Context(), `drop trigger released_report_hold on outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `drop function released_report_hold()`); err != nil {
		t.Fatal(err)
	}
	wantMessages := 0
	for _, tc := range cases {
		wantMessages += len(toldReports(tc.observations))
	}
	for _, role := range issue.roles {
		idleRigEventually(t, "all retained CI reports reaching the restarted "+string(role)+" inbox", func() bool {
			rig.dueNow(issue.key, record.OutboxKindRoleMessage)
			count := 0
			for _, message := range rig.agents.messages(issue.key, string(role)) {
				if strings.Contains(message.Text, ": CI settled at ") {
					count++
				}
			}
			return count >= wantMessages
		})
	}
	idleRigEventually(t, "all delivered reporting notices leaving the outbox", func() bool {
		rig.dueNow(issue.key, record.OutboxKindRoleMessage)
		return len(rig.outboxRowsOf(issue.key, record.OutboxKindRoleMessage)) == 0
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertReleasedReportStored(t, rig, issue.key, tc.number, tc.observations[len(tc.observations)-1])
			for _, role := range issue.roles {
				seen := rig.agents.role(issue.key, string(role))
				var messages []idleRigMessage
				for _, message := range seen.Messages {
					if strings.HasPrefix(releasedReportInboxText(t, message.Text), releasedReportPrefix(tc.number)) {
						messages = append(messages, message)
					}
				}
				told := toldReports(tc.observations)
				if len(messages) != len(told) {
					t.Fatalf("%s received %d reports, want exactly %d across redelivery and stale observations: %+v", role, len(messages), len(told), messages)
				}
				for i, message := range messages {
					if message.At.Before(restarted) || message.At.Before(seen.RegisteredAt) || message.Session != seen.Session {
						t.Fatalf("%s received report at %s on session %q, before boot %s or registration %s on %q", role, message.At, message.Session, restarted, seen.RegisteredAt, seen.Session)
					}
					assertReleasedReportNotice(t, releasedReportInboxText(t, message.Text), tc.number, told[i])
				}
				assertEarlyNotice(t, seen.Messages, tc, role)
			}
		})
	}
	for _, line := range []string{
		"outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
		"outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
		"outbox role message finished undelivered: the listener's own NATS grant denied the forward",
	} {
		if count := rig.logged(line, map[string]string{"issue": issue.key}); count != 0 {
			t.Errorf("the daemon ended %d retained reporting notices undelivered: %s", count, line)
		}
	}
	for _, role := range issue.roles {
		if publishes := rig.listener.publishesTo(notify.RoleTopicPrefix + string(rig.roleToken(issue, role))); len(publishes) < wantMessages {
			t.Errorf("real Envoy listener recorded %d publishes to %s, want at least %d retained CI reports", len(publishes), role, wantMessages)
		}
	}
	after := readIssue(t, rig.pool, issue.key)
	if after == nil || after.Phase != before.Phase || after.Generation != before.Generation || !reflect.DeepEqual(after.Running, before.Running) {
		t.Fatalf("report delivery moved the issue or its running step: before %+v, after %+v", before, after)
	}
}

func TestRunReportsReachContinuouslyWorkingRecipients(t *testing.T) {
	t.Parallel()
	cases := releasedReportCases()
	for i := range cases {
		cases[i].number = 5200 + i
		for j := range cases[i].observations {
			if cases[i].observations[j].head == "" {
				cases[i].observations[j].head = idleRigHead(fmt.Sprintf("working-%02d-%s", i, cases[i].name))
			}
		}
	}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, noWakeJitter: true, podLoadSettle: idleRigFastPodLoadSettle,
		projectSecretsOnWrite: true, seededLaunchersOnly: true, unpacedKubeRequests: true, outboxSweep: idleRigTick,
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue("working-reports")
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, tc := range cases {
					if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
						Issue: issue.key, Repo: liveRepo, Number: tc.number, Branch: "legion/" + issue.key,
						HeadSHA: tc.observations[0].head, HeadUpdatedAt: time.Now().Add(-time.Hour).UTC(), State: record.PullRequestOpen,
					}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		},
	}, idleRigSeed{name: "working-reports", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect}, plan: &idleRigPlan{HoldsTurn: true}})
	rig.launchAll()
	issue := rig.issue("working-reports")
	t.Cleanup(func() { rig.agents.releaseTurn(issue.key, string(claim.RoleImplementer)) })
	listener := notify.New(rig.listener.url, "")
	stored := func(role claim.Role) supervise.Claim {
		t.Helper()
		var result supervise.Claim
		if err := store.TransactWith(t.Context(), rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			result, err = store.ClaimTx(ctx, tx, rig.roleToken(issue, role))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := readIssue(t, rig.pool, issue.key)
	if before == nil || before.Phase != phase.Implementing || len(before.Running) != 1 || before.Running[0].Role != claim.RoleImplementer {
		t.Fatalf("initial running issue = %+v, want its implementer still at the implementing step", before)
	}
	claims := map[claim.Role]supervise.Claim{}
	recipients := map[claim.Role]idleRigRole{}
	for _, role := range issue.roles {
		idleRigEventually(t, "the registered "+string(role)+" and implementer in its original held turn", func() bool {
			held := stored(role)
			recipient := rig.agents.role(issue.key, string(role))
			holder, err := listener.RoleHolder(t.Context(), string(rig.roleToken(issue, role)))
			working := role != claim.RoleImplementer || held.State == supervise.StateWorking && !held.LastTurnStart.IsZero() && rig.agents.heldTurns(issue.key, string(role)) == 1
			return working && err == nil && holder.State == notify.StateLive && holder.Session != "" &&
				holder.Session == held.Session && holder.Session == recipient.Session && recipient.Registered > 0
		})
		claims[role] = stored(role)
		recipients[role] = rig.agents.role(issue.key, string(role))
	}
	pod := rig.kube.podUIDOf(issue.pod)
	starts := rig.watchStarts()
	seq := uint64(2000000)
	for _, tc := range cases {
		if tc.early {
			publishEarlyCheckFailure(t, rig, issue, tc.number, tc.observations[0].head)
		}
		for j, observation := range tc.observations {
			if j > 0 && observation.head != tc.observations[j-1].head {
				publishReleasedReport(t, rig, "notifications.github."+strings.ReplaceAll(liveRepo, "/", ".")+".pr."+strconv.Itoa(tc.number),
					fmt.Sprintf("working-head-%d-%d", tc.number, j), map[string]any{
						"kind": "pr", "repo": liveRepo, "number": strconv.Itoa(tc.number), "action": "synchronize",
						"head_ref": "legion/" + issue.key, "head_repo": liveRepo, "before": tc.observations[j-1].head,
						"head_sha": observation.head, "sender": "legion-implementer[bot]", "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
					})
			}
			payload := releasedReportPayload(tc.number, observation)
			eventID := fmt.Sprintf("working-report-%d-%d", tc.number, j)
			if j == 0 {
				publishReleasedReport(t, rig, releasedReportSubject(tc.number), eventID, payload)
			} else {
				seq++
				replayReleasedReport(t, rig, seq, releasedReportSubject(tc.number), eventID, payload, intake.ReplayApplied)
			}
			told := len(toldReports(tc.observations[:j+1]))
			for _, role := range issue.roles {
				var matching []idleRigMessage
				idleRigEventually(t, "the generated CI notice reaching the original "+string(role)+" inbox", func() bool {
					matching = nil
					rig.dueNow(issue.key, record.OutboxKindRoleMessage)
					for _, message := range rig.agents.messages(issue.key, string(role)) {
						if strings.HasPrefix(releasedReportInboxText(t, message.Text), releasedReportPrefix(tc.number)) {
							matching = append(matching, message)
						}
					}
					return len(matching) >= told
				})
				if len(matching) != told {
					t.Fatalf("%s received %d reports for %s, want %d: %+v", role, len(matching), tc.name, told, matching)
				}
				message := matching[told-1]
				if message.Session != claims[role].Session || message.At.Before(claims[role].LastTurnStart) ||
					message.At.Before(recipients[role].RegisteredAt) {
					t.Fatalf("%s received the report outside its original registered session or turn: %+v", role, message)
				}
				assertReleasedReportNotice(t, releasedReportInboxText(t, message.Text), tc.number, observation)
			}
			assertReleasedReportStored(t, rig, issue.key, tc.number, observation)
		}
		last := tc.observations[len(tc.observations)-1]
		publishReleasedReport(t, rig, releasedReportSubject(tc.number), fmt.Sprintf("working-duplicate-%d", tc.number), releasedReportPayload(tc.number, last))
		if len(tc.observations) > 1 {
			older := tc.observations[0]
			if older.head != last.head {
				older.generation = 99
			}
			seq++
			replayReleasedReport(t, rig, seq, releasedReportSubject(tc.number), fmt.Sprintf("working-stale-%d", tc.number),
				releasedReportPayload(tc.number, older), intake.ReplayApplied)
		}
		assertReleasedReportStored(t, rig, issue.key, tc.number, last)
	}
	idleRigEventually(t, "all working-recipient reporting notices leaving the outbox", func() bool {
		rig.dueNow(issue.key, record.OutboxKindRoleMessage)
		return len(rig.outboxRowsOf(issue.key, record.OutboxKindRoleMessage)) == 0
	})
	after := readIssue(t, rig.pool, issue.key)
	if after == nil || after.Phase != before.Phase || after.Generation != before.Generation || !reflect.DeepEqual(after.Running, before.Running) {
		t.Fatalf("report delivery moved the issue or its running step: before %+v, after %+v", before, after)
	}
	seen, err := starts.seen()
	if err != nil {
		t.Fatal(err)
	}
	for _, rows := range seen {
		for _, row := range rows {
			if row.issue == issue.key {
				t.Fatalf("settlement queued a worker start: %+v", row)
			}
		}
	}
	for _, role := range issue.roles {
		held := stored(role)
		recipient := rig.agents.role(issue.key, string(role))
		if held.Session != claims[role].Session || recipient.Session != recipients[role].Session ||
			recipient.Registered != recipients[role].Registered || len(recipient.Prompts) != len(recipients[role].Prompts) ||
			rig.kube.podUIDOf(issue.pod) != pod {
			t.Fatalf("%s changed its session, process, pod or prompt count: before %+v, after %+v", role, claims[role], held)
		}
		if role == claim.RoleImplementer && (held.State != supervise.StateWorking ||
			!held.LastTurnStart.Equal(claims[role].LastTurnStart) || !held.LastTurnEnd.Equal(claims[role].LastTurnEnd) ||
			rig.agents.heldTurns(issue.key, string(role)) != 1) {
			t.Fatalf("implementer left its original working turn: before %+v, after %+v", claims[role], held)
		}
		for _, tc := range cases {
			count := 0
			for _, message := range recipient.Messages {
				if strings.HasPrefix(releasedReportInboxText(t, message.Text), releasedReportPrefix(tc.number)) {
					count++
				}
			}
			if want := len(toldReports(tc.observations)); count != want {
				t.Fatalf("%s received %d notices for %s, want %d", role, count, tc.name, want)
			}
			assertEarlyNotice(t, recipient.Messages, tc, role)
		}
	}
}
