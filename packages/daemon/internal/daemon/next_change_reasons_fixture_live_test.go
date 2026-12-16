//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const reasonA = "c-a"
const reasonB = "c-b"
const reasonC2 = "c2c2c2c2c2" + "c2c2c2c2c2" + "c2c2c2c2c2" + "c2c2c2c2c2"

type reasonFixture struct {
	t                                                                  *testing.T
	run                                                                *reasonRun
	name, project, key, dsn, natsURL, listenerURL, dir, base, evidence string
	st                                                                 *store.Store
	records                                                            record.Store
	scratch                                                            *scratchDispatch
	graph                                                              *doneByChecksGitHub
	gate                                                               *reasonGate
	stopDaemon                                                         func()
	notices                                                            *noticeListener
	firstA                                                             string
	bResult                                                            string
	aID                                                                int64
	commands                                                           []string
}

func newReasonFixture(t *testing.T, r *reasonRun, name string) *reasonFixture {
	t.Helper()
	f := &reasonFixture{t: t, run: r, name: name, project: "NR" + randomSuffix(t)[:6], records: record.NewStore(), evidence: filepath.Join(r.evidence, name)}
	if err := os.Mkdir(f.evidence, 0700); err != nil {
		t.Fatal(err)
	}
	// Each subtest takes the external broker afresh. Its cleanup resets consumers and streams
	// only after this case's daemon and Dispatch have stopped and their clients have closed.
	f.natsURL = testnats.URL(t)
	js, err := jetstream.New(testnats.Connect(t, f.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	f.graph = newDoneByChecksGitHub(t)
	f.scratch = startScratchDispatchOn(t, scratchDispatchOptions{root: r.root, natsURL: f.natsURL, github: f.dispatchGitHub(), log: evidenceFile(t, filepath.Join(f.evidence, "dispatch.log"))})
	f.person("POST", "/api/v1/projects", map[string]string{"key": f.project, "name": "Same-read reasons"}, 201, nil)
	f.person("PUT", "/api/v1/projects/"+f.project+"/default-repository", map[string]string{"repo": liveRepo}, 200, nil)
	f.person("PUT", "/api/v1/settings/delivery", map[string]any{"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"}, "pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson}}, 200, nil)
	var made struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	f.person("POST", "/api/v1/issues", map[string]string{"project": f.project, "title": "A new check joins the same change", "spec": "Checks A and B must pass.\n"}, 201, &made)
	f.key = made.Key
	if f.key == "" || made.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created incomplete issue %+v", made)
	}
	f.person("POST", "/api/v1/artifacts/"+made.PrimaryArtifactID+"/reviews", map[string]string{"state": "approved"}, 201, nil)
	verification := "# Verification\n\n"
	for _, check := range []string{reasonA, reasonB} {
		verification += ":::check{#" + check + " surface=\"cli\" when=\"after_merge\" run=\"fixture check " + check + "\"}\nThe check passes.\n:::\n\n"
	}
	f.person("POST", "/api/v1/issues/"+f.key+"/artifacts", map[string]string{"name": "verification.md", "content": verification}, 201, nil)
	f.graph.open(doneByChecksPull, claim.IssueBranch(f.key), stepRecordsHead)
	f.graph.merge(doneByChecksPull, doneByChecksMergeCommit)
	f.firstA = f.result(reasonA, "fail", doneByChecksMergeCommit)
	initial := f.answer("a-fail")
	f.cliResults("a-fail", initial)
	f.requireCheck(initial, reasonA, "no", "fail", f.firstA)
	if mainMergeCommit(f.block(initial, reasonA)) != doneByChecksMergeCommit {
		t.Fatal("Dispatch's actual initial answer does not retain merge M")
	}
	// Patch last, so the seeded mirror/cursor is after all setup events.
	f.person("PATCH", "/api/v1/issues/"+f.key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, 200, &made.createdIssue)
	f.dsn = testDSN(t)
	f.st, err = store.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.st.Close)
	f.notices = newNoticeListener()
	listener := httptest.NewServer(f.notices)
	f.listenerURL = listener.URL
	t.Cleanup(listener.Close)
	f.seed(made.createdIssue, made.PrimaryArtifactID, initial)
	f.gate = newReasonGate(t, f.scratch.base, f.key)
	f.startDaemon()
	return f
}

// The small HTTP body duplicates recordCheck because its receiver requires a whole registered
// stepRecordsRig. Neither that rig's in-process boot nor its fake runtime may judge this daemon.
func (f *reasonFixture) request(method, path string, body any, agent bool) (int, []byte) {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	header, value := "X-Dispatch-User", handoffRecordsUser
	if agent {
		header, value = "Authorization", "Bearer "+f.scratch.token
	}
	f.commands = append(f.commands, method+" "+path+" "+string(data))
	return reasonRead(f.t, &http.Client{Timeout: 8 * time.Second}, method, f.scratch.base+path, header, value, bytes.NewReader(data))
}

func (f *reasonFixture) person(method, path string, body any, want int, into any) {
	f.t.Helper()
	status, data := f.request(method, path, body, false)
	if status != want {
		f.t.Fatalf("%s %s = HTTP %d %s, want %d", method, path, status, data, want)
	}
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *reasonFixture) result(check, verdict, commit string) string {
	f.t.Helper()
	status, data := f.request("POST", "/api/v1/issues/"+f.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": "ses_reason_fixture"}, "check": check, "verdict": verdict, "commit": commit,
		"surface": "cli", "run": "fixture check " + check, "observed": "fixture observed " + verdict, "negative_control": "the broken fixture fails this check",
	}, true)
	if status != 201 {
		f.t.Fatalf("record %s %s at %s: HTTP %d %s", check, verdict, commit, status, data)
	}
	var got struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &got); err != nil || got.Result.ID == "" {
		f.t.Fatalf("decode actual result response %s: %v", data, err)
	}
	reasonWrite(f.t, filepath.Join(f.evidence, "result-"+got.Result.ID+".json"), data)
	return got.Result.ID
}

func (f *reasonFixture) answer(name string) dispatch.IssueResults {
	f.t.Helper()
	status, data := f.request("GET", "/api/v1/issues/"+f.key+"/results", nil, true)
	reasonWrite(f.t, filepath.Join(f.evidence, name+"-response.json"), data)
	if status != 200 {
		f.t.Fatalf("direct Dispatch results: HTTP %d %s", status, data)
	}
	var got dispatch.IssueResults
	if err := json.Unmarshal(data, &got); err != nil {
		f.t.Fatal(err)
	}
	if got.Issue != f.key || len(got.Checks) != 2 {
		f.t.Fatalf("real results answer %+v, want both fixture checks", got)
	}
	return got
}

func (f *reasonFixture) block(got dispatch.IssueResults, id string) dispatch.CheckBlock {
	f.t.Helper()
	for _, b := range got.Checks {
		if b.BlockID == id {
			return b
		}
	}
	f.t.Fatalf("computed answer omits %s: %+v", id, got)
	return dispatch.CheckBlock{}
}

func (f *reasonFixture) requireCheck(got dispatch.IssueResults, id, answer, reason, result string) {
	f.t.Helper()
	b := f.block(got, id)
	if b.PassStands.Answer != answer || b.PassStands.Reason != reason || result != "" && !slices.Contains(b.PassStands.Results, result) {
		f.t.Fatalf("%s computed %+v, want %s/%s deciding %s", id, b.PassStands, answer, reason, result)
	}
	if mainMergeCommit(b) != doneByChecksMergeCommit {
		f.t.Fatalf("%s basis lost retained merge M: %+v", id, b.ComparedWith)
	}
}

// A claim read by project must use the claims store's spelling, not the Dispatch project key.
func (f *reasonFixture) projectToken() string {
	f.t.Helper()
	project, err := claim.ProjectToken(f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	return project
}

func (f *reasonFixture) token(role claim.Role) claim.Token {
	f.t.Helper()
	token, err := claim.NewToken(f.projectToken(), f.key, role)
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

func (f *reasonFixture) seed(made createdIssue, spec string, initial dispatch.IssueResults) {
	t := f.t
	at := time.Now().UTC().Add(-time.Hour)
	from := phase.Implementing
	if f.name == "accepted" {
		from = phase.Retro
	}
	entered := at.Add(-time.Minute)
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: f.key, Tree: f.key, Project: f.project, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
			Title: "A new check joins the same change", Rank: made.Rank, Phase: phase.Held, Hold: &record.Hold{From: from}, Status: "in_progress", DispatchStatus: "in_progress",
			Generation: 2, TreeGeneration: 1, NextChange: 2, NextChanges: 1, NextChangeFollows: doneByChecksPull, HandedOver: true, LastDispatchSeq: made.LastSeq, CloseWaitSince: &entered}
		if err := recordtest.WriteIssue(ctx, tx, f.records, issue); err != nil {
			return err
		}
		merge := record.Merge{Number: doneByChecksPull, Head: stepRecordsHead, SHA: doneByChecksMergeCommit, Base: "main", Repo: liveRepo, MergedAt: at.Add(-time.Hour)}
		written, err := f.records.PutMergeSnapshot(ctx, tx, f.key, merge)
		if err == nil && !written {
			err = fmt.Errorf("the retained merge snapshot %+v of %s was not written", merge, f.key)
		}
		if err != nil {
			return err
		}
		approved := 1
		if err := f.records.PutGate(ctx, tx, record.DesignGate{Issue: f.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		f.aID, err = f.records.PutDefect(ctx, tx, record.Defect{Issue: f.key, Generation: 1, Kind: record.DefectKindCheck, Check: reasonA, Result: f.firstA, Head: doneByChecksMergeCommit, Text: "Check A failed at M.", ReportedAt: at, CarriedBy: 2})
		if err != nil {
			return err
		}
		answer, err := json.Marshal(record.CheckReadAnswer{Results: initial})
		if err != nil {
			return err
		}
		if _, err = f.records.PutCheckRead(ctx, tx, record.CheckRead{Issue: f.key, Generation: 2, ReadAt: at.Add(time.Second), RecordedAt: at.Add(2 * time.Second), Answer: answer}); err != nil {
			return err
		}
		defaults := config.Project{}.RunsByDefault()
		steps := make([]record.PlanStep, len(defaults))
		position := 0
		for i, step := range defaults {
			steps[i] = record.PlanStep{Issue: f.key, Generation: 2, Task: stepplan.DefaultTask, Position: i + 1, Role: step.Role, AgentKey: step.Key, Type: record.BuiltinDeployment.Roles[step.Role].Type}
			if step.Role == string(claim.RoleImplementer) {
				position = i + 1
			}
		}
		if position == 0 {
			return fmt.Errorf("default plan has no implementer")
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
		phasePlace := position
		if from == phase.Retro {
			place = record.TaskPlace{Kind: record.PlaceRetro}
			phasePlace = 0
		}
		typ := string(record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type)
		if from == phase.Retro {
			typ = ""
		}
		if err := f.records.PutPlan(ctx, tx, record.PlanVersion{Issue: f.key, Generation: 2, Version: 0, Source: record.PlanSourceDefault, GivenAt: at},
			[]record.PlanTask{{Issue: f.key, Generation: 2, Task: stepplan.DefaultTask, BlockText: "The project's default steps.", StepsByDefault: true, State: record.TaskWaiting}}, steps); err != nil {
			return err
		}
		task, err := recordtest.TaskOf(ctx, tx, f.records, f.key, 2, stepplan.DefaultTask)
		if err != nil {
			return err
		}
		if err := f.records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
			return err
		}
		if err := f.records.HoldTask(ctx, tx, task, ""); err != nil {
			return err
		}
		// The issue stands held on its plan's task rows, so it is written there once they are; that
		// write is the whole record, so the wait goes on after it.
		if err := f.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}); err != nil {
			return err
		}
		wait := record.StoredWait{Entered: entered, NextChange: &record.WaitChange{Generation: 2, Since: at, Reasons: []record.WaitReason{{ID: f.aID, Kind: record.DefectKindCheck, Check: reasonA, Text: "Check A failed at M.", Since: at}}}}
		encoded, err := json.Marshal(wait)
		if err != nil {
			return err
		}
		// PutStanding does not write the merge snapshot. Update only the wait here.
		if _, err = tx.Exec(ctx, `update issues set close_wait=$2 where key=$1`, f.key, encoded); err != nil {
			return err
		}
		if _, err := f.records.StartRun(ctx, tx, task, place, record.RunStart{
			Claim: f.token(claim.RoleImplementer), StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "Work on the open change.", Given: "Work on the open change."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(f.key, 2, ref.Place(), ref.Starts()), Task: stepplan.DefaultTask, Kind: place.Kind, Step: place.Position, Role: string(claim.RoleImplementer), Type: typ, Agent: string(f.token(claim.RoleImplementer)), Generation: 2, StartedAt: &at}
			},
		}); err != nil {
			return err
		}
		if err := f.records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.key, Role: claim.RoleImplementer, Claim: f.token(claim.RoleImplementer), StepTask: stepplan.DefaultTask, StepPlace: phasePlace,
			Entry: 1, EntryTask: "Work on the open change.", EntryRaisedAt: at}); err != nil {
			return err
		}
		if err := f.records.PutSlot(ctx, tx, record.Slot{Issue: f.key, Index: 0, AdmittedAt: at}); err != nil {
			return err
		}
		if f.name == "own-PR" {
			pull := stepRecordsPullRequest(f.key, doneByChecksPull+1)
			pull.HeadSHA = "aaaaaaaaaa" + "aaaaaaaaaa" + "aaaaaaaaaa" + "aaaaaaaaaa"
			f.graph.open(pull.Number, pull.Branch, pull.HeadSHA)
			if err := f.records.PutPullRequest(ctx, tx, pull); err != nil {
				return err
			}
		}
		return f.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: f.key, Project: f.project, Seq: made.LastSeq, Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry([]string{}), Labels: record.Carry([]string{"legion"}), Rank: record.Carry(made.Rank)})
	})
	project := f.projectToken()
	if _, err := f.st.OpenTreeLifecycle(t.Context(), project, f.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		generation := uint64(2)
		if role == claim.RoleArchitect {
			generation = 1
		}
		entry := int64(0)
		if role == claim.RoleImplementer {
			entry = 1
		}
		token := f.token(role)
		if _, err := f.st.AdmitClaim(t.Context(), supervise.Claim{Token: token, Project: project, Tree: f.key, Issue: f.key, Role: role, Generation: 1, ServingGeneration: generation,
			State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator, GivenEntry: entry, ServedEntry: entry, PluginContract: f.run.contract}); err != nil {
			t.Fatal(err)
		}
		f.notices.holds(string(token), "ses_"+string(role))
	}
}

func (f *reasonFixture) transact(fn func(context.Context, pgx.Tx) error) {
	f.t.Helper()
	if err := store.Transact(f.t.Context(), f.st.Pool(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reasonFixture) awaitResult(id string) {
	f.t.Helper()
	var event doneByChecksEvent
	// Real events are read directly from Dispatch. Only their committed intake marks count.
	if !testwait.Holds(6*time.Second, 5*time.Millisecond, func() bool {
		if event.ID == 0 {
			var events []doneByChecksEvent
			f.person("GET", "/api/v1/issues/"+f.key+"/events?limit=200", nil, 200, &events)
			for _, got := range events {
				var payload struct {
					ResultID string `json:"result_id"`
				}
				if got.Type == "result.recorded" && json.Unmarshal(got.Payload, &payload) == nil && payload.ResultID == id {
					event = got
					break
				}
			}
			if event.ID == 0 {
				return false
			}
		}
		var applied bool
		err := f.st.Pool().QueryRow(f.t.Context(), `select exists(select 1 from processed_events where source='dispatch' and event_id=$1)`, fmt.Sprintf("dispatch-%d", event.ID)).Scan(&applied)
		if err != nil {
			f.t.Fatal(err)
		}
		return applied
	}) {
		f.t.Fatalf("result %s has no committed real DispatchResultChanged fact", id)
	}
	reasonJSON(f.t, filepath.Join(f.evidence, "event-"+id+".json"), event)
}

func (f *reasonFixture) saveCommands() {
	reasonWrite(f.t, filepath.Join(f.evidence, "requests.txt"), []byte(strings.Join(f.commands, "\n")+"\n"))
}

func (f *reasonFixture) cliResults(name string, want dispatch.IssueResults) {
	f.t.Helper()
	argv := []string{"results", "--issue", f.key, "--json"}
	f.commands = append(f.commands, "bun "+dispatchCLI(f.run.root)+" "+strings.Join(argv, " "))
	out, code := (cliShell{t: f.t, dir: f.t.TempDir(), session: "ses_reason_fixture", base: f.scratch.base, token: f.scratch.token}).bun(nil, dispatchCLI(f.run.root), argv...)
	reasonWrite(f.t, filepath.Join(f.evidence, name+"-cli.json"), out.stdout)
	reasonWrite(f.t, filepath.Join(f.evidence, name+"-cli.stderr"), out.stderr)
	if code != 0 {
		f.t.Fatalf("real dispatch results exited %d: %s", code, out.stderr)
	}
	var got dispatch.IssueResults
	if err := json.Unmarshal(out.stdout, &got); err != nil {
		f.t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		f.t.Fatalf("real dispatch results differs from direct HTTP: %+v / %+v", got, want)
	}
}
