//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const plannedChildWriter = "7a5969af083f634b7d189a758c6760cabd0dbead"

type plannedChildFixture struct {
	Complete    bool   `json:"complete"`
	Form        string `json:"form"`
	Writer      string `json:"writer"`
	Project     string `json:"project"`
	Parent      string `json:"parent"`
	Child       string `json:"child"`
	Task        string `json:"task"`
	Artifact    string `json:"artifact"`
	Version     int    `json:"version"`
	Generation  uint64 `json:"generation"`
	StepID      string `json:"step_id"`
	Attempt     int    `json:"attempt"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	PullRequest int    `json:"pull_request"`
	OwedStart   int64  `json:"owed_start"`
}

type upgradeHistory struct {
	Implementation stepRecordRead `json:"implementation"`
	Tester         stepRecordRead `json:"tester"`
	Report         string         `json:"report"`
	ReportBody     string         `json:"report_body"`
}

func composedUpgrade(t *testing.T) {
	input := os.Getenv("LEGION_E2E_COMPOSED_UPGRADE_INPUT")
	if input == "" {
		t.Fatal("UNKNOWN upgrade input: the two-release harness's planned-child captures were not supplied")
	}
	var fixture plannedChildFixture
	body, err := os.ReadFile(filepath.Join(input, "planned-child-operations.json"))
	if err != nil || json.Unmarshal(body, &fixture) != nil || !fixture.Complete || fixture.Form != "planned-child" || fixture.Writer != plannedChildWriter ||
		fixture.Parent == "" || fixture.Child == "" || fixture.Parent == fixture.Child || fixture.Task == "" || fixture.Artifact == "" ||
		fixture.Version != 1 || fixture.Generation == 0 || fixture.StepID == "" || fixture.Attempt != 1 || fixture.Branch == "" ||
		fixture.Head == "" || fixture.PullRequest == 0 || fixture.OwedStart == 0 || fixture.Project == "" {
		t.Fatalf("UNKNOWN upgrade input: incomplete earlier-writer planned-child receipt (%v)", err)
	}
	root, bus := liveCLICheckout(t), os.Getenv(liveNATSURLEnv)
	dsn := testdb.Database(t, "legion_composition_upgrade")
	dispatchDSN := testdb.PlainDatabase(t, "dispatch_composition_upgrade")
	restoreCompositionDump(t, dsn, filepath.Join(input, "planned-child-daemon.dump"))
	restoreCompositionDump(t, dispatchDSN, filepath.Join(input, "planned-child-dispatch.dump"))
	daemonDB, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(daemonDB.Close)
	boardDB, err := store.Open(t.Context(), dispatchDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boardDB.Close)
	versions := func(db *store.Store, table string) int {
		t.Helper()
		var n int
		if err := db.Pool().QueryRow(t.Context(), "select count(*) from "+table).Scan(&n); err != nil || n == 0 {
			t.Fatalf("no earlier migrations found in %s: %v", table, err)
		}
		return n
	}
	oldDaemon, oldDispatch := versions(daemonDB, "schema_version"), versions(boardDB, "schema_migrations")
	var waiting bool
	if err := daemonDB.Pool().QueryRow(t.Context(), `select exists(select 1 from issues p join issues c on c.parent=p.key
		join issue_plans v on v.issue=c.key and v.generation=c.generation join outbox o on o.issue=c.key
		where p.key=$1 and p.phase='awaiting_children' and c.key=$2 and c.generation=$3 and o.id=$4
		and o.kind='supervise' and o.payload->>'op'='start' and o.payload->>'role'='tester'
		and v.version=$5 and v.artifact_id=$6)`,
		fixture.Parent, fixture.Child, fixture.Generation, fixture.OwedStart, fixture.Version, fixture.Artifact).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("UNKNOWN upgrade input: earlier plan, wait, or owed start not found: %v", err)
	}
	history := readUpgradeHistory(t, boardDB, fixture)
	composedCapture(t, "upgrade-earlier-step-records.json", history)
	board := newScratchDispatch(t, root, testbuild.EnvoyBinary(t, "./cmd/dispatch"), dispatchDSN, t.TempDir())
	board.natsURL = bus
	board.env = sharedScratchBroker().dispatchEnv()
	board.log = evidenceFile(t, filepath.Join(composedEvidence(t), "upgrade-dispatch.log"))
	if _, err := testnatsstream.Provision([]string{bus}, testnatsstream.Settings{Environment: environLookup(board.env)}); err != nil {
		t.Fatalf("provision upgraded Dispatch's bus: %v", err)
	}
	t.Cleanup(func() { board.stop() })
	board.start()
	newDispatch := versions(boardDB, "schema_migrations")
	composedRetainedChild(t, board, dsn, fixture, history)
	newDaemon := versions(daemonDB, "schema_version")
	if newDaemon <= oldDaemon || newDispatch <= oldDispatch {
		t.Fatalf("feature binaries did not migrate both writer stores forward: daemon %d -> %d, Dispatch %d -> %d", oldDaemon, newDaemon, oldDispatch, newDispatch)
	}
	migrations := map[string][2]int{"daemon_migrations": {oldDaemon, newDaemon}, "dispatch_migrations": {oldDispatch, newDispatch}}
	if !t.Run("identity on upgraded stores", func(t *testing.T) { composedIdentityOn(t, board, dsn) }) {
		return
	}
	if !t.Run("takeover on upgraded stores", func(t *testing.T) {
		runComposedUnplannedTakeover(t, bootComposedTakeover(t, board, daemonDB, dsn), migrations)
	}) {
		return
	}
	composedCapture(t, "upgrade-complete.json", map[string]any{
		"case": "upgrade", "complete": true, "retained": fixture, "migrations": migrations,
		"same_upgraded_stores": []string{"identity", "unplanned-takeover"},
	})
}

func readUpgradeHistory(t *testing.T, boardDB *store.Store, fixture plannedChildFixture) upgradeHistory {
	t.Helper()
	var history upgradeHistory
	var implementation, tester []byte
	if err := boardDB.Pool().QueryRow(t.Context(), `
		select i.attributes || jsonb_build_object('id', i.id), s.attributes || jsonb_build_object('id', s.id), h.id::text, h.body
		from workflow_nodes i join workflow_nodes s on s.kind='step' and s.attributes->>'issue'=$2
			and s.attributes->>'generation'=$3 and s.attributes->>'task'=$4 and s.attributes->>'step'='2'
		join handoffs h on h.id::text=i.attributes->>'report' and h.issue_key=$2 and h.phase='implement' and h.version=1
		where i.kind='step' and i.id=$1 and i.attributes->>'issue'=$2`,
		fixture.StepID, fixture.Child, strconv.FormatUint(fixture.Generation, 10), fixture.Task,
	).Scan(&implementation, &tester, &history.Report, &history.ReportBody); err != nil {
		t.Fatalf("UNKNOWN upgrade input: original implementation and tester records: %v", err)
	}
	if err := json.Unmarshal(implementation, &history.Implementation); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(tester, &history.Tester); err != nil {
		t.Fatal(err)
	}
	if run := history.Implementation; run.Task != fixture.Task || run.Generation != fixture.Generation || run.Step != 1 || run.Role != "implementer" ||
		run.Result != "passed" || run.Session == "" || run.StartedAt == nil || run.EndedAt == nil ||
		run.EndCommit == nil || *run.EndCommit != fixture.Head || history.Report == "" || history.ReportBody == "" {
		t.Fatalf("UNKNOWN upgrade input: original implementation was not completed at the saved head: %+v", run)
	}
	if run := history.Tester; run.ID == "" || run.Role != "tester" || run.Result != "" || run.EndedAt != nil ||
		run.StartedAt == nil || run.StartCommit == nil || *run.StartCommit != fixture.Head {
		t.Fatalf("UNKNOWN upgrade input: original tester record is not open at the saved head: %+v", run)
	}
	return history
}

func composedRetainedChild(t *testing.T, board *scratchDispatch, dsn string, fixture plannedChildFixture, history upgradeHistory) {
	t.Helper()
	cfg := workflowConfig(t, board.natsURL)
	cfg.PostgresDSN, cfg.Project, cfg.DispatchURL = dsn, fixture.Project, board.base
	cfg.Projects = map[string]config.Project{fixture.Project: {}}
	proof := newLiveProofWithConfig(t, cfg, false, false)
	proof.cfg.DispatchURL = board.base
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board,
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}}
	r.walkIssue = walkIssue{key: fixture.Child, number: fixture.PullRequest}
	r.github.open(fixture.Branch, fixture.PullRequest)
	r.heldOutbox.hold(fixture.Child, record.OutboxKindSupervise)
	r.boot()
	defer func() { r.d.stop() }()
	if got := r.d.state().Issues[fixture.Parent]; got.Phase != phase.AwaitingChildren {
		t.Fatalf("the earlier parent lost its open child's wait: %+v", got)
	}
	assertUpgradeWait(t, r, fixture)
	assertUpgradePosition(t, r, fixture)
	composedCapture(t, "upgrade-retained-before-resume.json", readRetainedUpgradeSteps(t, r, fixture, history, ""))
	assertUpgradeReferences(t, r, fixture, history)
	assertUpgradeIndependentTask(t, r, fixture)
	if launches := upgradeTesterLaunches(r, fixture.Child); launches != 0 {
		t.Fatalf("the retained tester launched before the earlier delivery was released: %d", launches)
	}
	if tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at=now() where issue=$1 and id=$2`, fixture.Child, fixture.OwedStart); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier writer's delivery was lost before replay: %s %v", tag, err)
	}
	r.heldOutbox.releaseKind(fixture.Child, record.OutboxKindSupervise)
	c := r.workerOf(fixture.Child, claim.RoleTester)
	c.take()
	composedCapture(t, "upgrade-retained-before-completion.json", readRetainedUpgradeSteps(t, r, fixture, history, ""))
	assertUpgradePosition(t, r, fixture)
	req := api.HandoffCompleteRequest{Summary: "The earlier implementation passes.", Commit: fixture.Head,
		Verdict: "pass", Report: r.report(c.session, "test")}
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("finish the earlier writer's owed test: %d %s", status, body)
	}
	c.endTurn()
	after := readRetainedUpgradeSteps(t, r, fixture, history, c.session)
	composedCapture(t, "upgrade-retained-after-resume.json", after)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the earlier writer's queued delivery to finish", func() bool {
		var remaining bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox where id=$1)`, fixture.OwedStart).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		return !remaining
	})
	if launches := upgradeTesterLaunches(r, fixture.Child); launches != 1 {
		t.Fatalf("the earlier writer's tester delivery launched %d times, want once", launches)
	}
	boots := func() int {
		t.Helper()
		var n int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
			where source='daemon' and event_id like $1`, "boot:"+fixture.Project+":%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := boots()
	r.restart()
	r.waitBoots(before + 1)
	restarted := readRetainedUpgradeSteps(t, r, fixture, history, c.session)
	if !reflect.DeepEqual(after.find("step", 2, 1), restarted.find("step", 2, 1)) {
		t.Fatalf("restart changed the resumed tester's completion: %+v -> %+v", after.records(), restarted.records())
	}
	if launches := upgradeTesterLaunches(r, fixture.Child); launches != 0 {
		t.Fatalf("restart duplicated the retained tester execution: %d new launches", launches)
	}
	var queued int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue=$1
		and kind='supervise' and payload->>'op'='start' and payload->>'role'='tester'`,
		fixture.Child).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("restart queued new tester starts for the retained child: %d (%v)", queued, err)
	}
	composedCapture(t, "upgrade-retained-after-restart.json", map[string]any{
		"after_restart": restarted, "tester_launches": []int{1, 0},
	})
	assertUnsupportedUpgradeWrite(t, r, fixture)
}

func upgradeTesterLaunches(r *ownerStepsRig, child string) int {
	n := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == child && call.Spec.Role == claim.RoleTester {
			n++
		}
	}
	return n
}

func assertUpgradePosition(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture) {
	t.Helper()
	var position, version int
	var branch, artifact string
	var steps []string
	err := r.st.Pool().QueryRow(t.Context(), `select t.position,v.version,t.branch,v.artifact_id,
		array(select s.role from plan_steps s where (s.issue,s.generation,s.task)=(t.issue,t.generation,t.task) order by s.position)
		from issues i join plan_tasks t on (t.issue,t.generation)=(i.key,i.generation)
		join issue_plans v on (v.issue,v.generation,v.version)=(t.issue,t.generation,t.plan_version)
		where i.key=$1 and i.generation=$2 and t.task=$3`, fixture.Child, fixture.Generation, fixture.Task,
	).Scan(&position, &version, &branch, &artifact, &steps)
	if err != nil || position != 2 || version != fixture.Version || branch != fixture.Branch || artifact != fixture.Artifact ||
		!slices.Equal(steps, []string{"implementer", "tester"}) {
		t.Fatalf("migration changed the child plan or its saved position: position %d version %d branch %q artifact %q steps %v (%v)", position, version, branch, artifact, steps, err)
	}
}

func readRetainedUpgradeSteps(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture, history upgradeHistory, testerSession string) stepRecordsRead {
	t.Helper()
	var seen stepRecordsRead
	r.waitStepsOf(fixture.Child, "the earlier writer's step identity and completion after upgrade", func(read stepRecordsRead) error {
		old := read.find("step", 1, fixture.Attempt)
		tester := read.find("step", 2, 1)
		var implementations, testers int
		for _, row := range read.records() {
			if row.Role == "implementer" && row.Kind == "step" {
				implementations++
			}
			if row.Role == "tester" && row.Kind == "step" {
				testers++
			}
		}
		want := history.Implementation
		if implementations != 1 || testers != 1 || old.Issue != fixture.Child || old.ID != want.ID || old.Task != fixture.Task ||
			old.Generation != fixture.Generation || old.Role != "implementer" || old.Result != "passed" || old.Session != want.Session ||
			old.StartedAt == nil || !old.StartedAt.Equal(*want.StartedAt) || old.EndedAt == nil || !old.EndedAt.Equal(*want.EndedAt) ||
			old.EndCommit == nil || *old.EndCommit != fixture.Head {
			return fmt.Errorf("migration lost the retained step identity or completion: want %s, read %+v", fixture.StepID, read.records())
		}
		if tester.Issue != fixture.Child || tester.ID != history.Tester.ID || tester.Task != fixture.Task || tester.Generation != fixture.Generation ||
			tester.Role != "tester" || tester.StartedAt == nil || !tester.StartedAt.Equal(*history.Tester.StartedAt) ||
			tester.StartCommit == nil || *tester.StartCommit != fixture.Head ||
			(testerSession == "" && (tester.Result != "" || tester.EndedAt != nil)) ||
			(testerSession != "" && (tester.Result != "passed" || tester.EndedAt == nil || tester.Session != testerSession ||
				tester.EndCommit == nil || *tester.EndCommit != fixture.Head)) {
			return fmt.Errorf("replay lost or duplicated the retained tester run %s (completion session %q): %+v", history.Tester.ID, testerSession, read.records())
		}
		seen = read
		return nil
	})
	return seen
}

func assertUpgradeReferences(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture, history upgradeHistory) {
	t.Helper()
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	if previous == "" {
		t.Fatal("upgrade requires the previous client checkout")
	}
	person := &personHandoverRig{t: t, baseURL: r.dispatch.base}
	for _, client := range []struct{ name, root string }{{"previous", previous}, {"current", liveCLICheckout(t)}} {
		shell := cliShell{t: t, dir: t.TempDir(), session: "upgrade-" + client.name + "-reader", base: r.dispatch.base,
			token: person.mintPersonalToken("upgrade-"+client.name+"-reader", "person")}
		read := func(args ...string) string {
			t.Helper()
			out, code := shell.bun(nil, dispatchCLI(client.root), args...)
			if code != 0 {
				t.Fatalf("%s client cannot resolve %v: exit %d %s %s", client.name, args, code, out.stdout, out.stderr)
			}
			return string(out.stdout)
		}
		children := read("read", "--ref", "dispatch://"+fixture.Parent+"/children")
		if !strings.Contains(children, "\n- "+fixture.Child+": ") {
			t.Fatalf("%s client lost the earlier parent's link to %s: %s", client.name, fixture.Child, children)
		}
		plan := read("doc-read", "--ref", "dispatch://"+fixture.Child+"/artifact/plan-md@v"+strconv.Itoa(fixture.Version))
		if !strings.Contains(plan, strings.TrimSpace(planOf("implementer", "tester"))) {
			t.Fatalf("%s client lost the earlier child's published plan: %s", client.name, plan)
		}
		handoff := read("handoff-read", "--issue", fixture.Child, "--phase", "implement", "--version", "1")
		if !strings.Contains(handoff, history.Report) || !strings.Contains(handoff, strings.TrimSpace(history.ReportBody)) {
			t.Fatalf("%s client lost the earlier implementation's published report: %s", client.name, handoff)
		}
		steps := read("steps", "--issue", fixture.Child)
		if !cliWorkflowAttempt(steps, fixture.Task, "implementer", "1", "passed") {
			t.Fatalf("%s client cannot read the retained implementation: %s", client.name, steps)
		}
		composedCapture(t, "upgrade-"+client.name+"-steps-cli.json", steps)
		composedCapture(t, "upgrade-"+client.name+"-references.json", map[string]string{"children": children, "plan": plan, "handoff": handoff})
	}
}

func assertUpgradeWait(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture) {
	t.Helper()
	var owner, start string
	var children []string
	if err := r.st.Pool().QueryRow(t.Context(), `select children_wait_owner, children_wait_start, children_wait_children
		from issues where key=$1`, fixture.Parent).Scan(&owner, &start, &children); err != nil ||
		owner != "default" || start != "planning" || !slices.Equal(children, []string{fixture.Child}) {
		t.Fatalf("the earlier parent's default task lost its wait at planning on %s: owner %q start %q children %v (%v)", fixture.Child, owner, start, children, err)
	}
}

func assertUpgradeIndependentTask(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture) {
	t.Helper()
	const task = "independent"
	// The captured child is an ordinary child. Only the new task has a child view.
	markdown := textPlan("default", "", "The project's default steps.") + "\n" +
		":::plan_task{#independent owner=\"architect\"}\nDocument the serialization format.\n:::\n"
	doc := r.documentOf(fixture.Parent, "plan.md", markdown)
	// The earlier architect's process is not part of either database dump.
	token := r.tokenOf(fixture.Parent, claim.RoleArchitect)
	var launching bool
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launching = true
			break
		}
	}
	if !launching {
		held := r.d.claim(token)
		if held.Locator == nil {
			t.Fatalf("the earlier parent's architect %s has no restorable process: %+v", token, held)
		}
		r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs})
	}
	owner := r.workerOf(fixture.Parent, claim.RoleArchitect)
	owner.ownTurn()
	if status, body := r.registerPlanAs(owner, fixture.Parent, doc, 1); status != http.StatusOK {
		t.Fatalf("select a plan adding unrelated work to the waiting parent: %d %s", status, body)
	}
	owner.endTurn()
	var parentRun stepRecordRead
	r.waitStepsOf(fixture.Parent, "the unrelated task's first step while the earlier child remains open", func(read stepRecordsRead) error {
		for _, row := range read.records() {
			if row.Issue == fixture.Parent && row.Task == task && row.Role == "sub-owner" && row.Step == 1 &&
				row.Attempt == 1 && row.ID != "" && row.StartedAt != nil {
				parentRun = row
				return nil
			}
		}
		return fmt.Errorf("no first attempt of %s on %s: %+v", task, fixture.Parent, read.records())
	})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the unrelated task's actual launch", func() bool {
		return slices.ContainsFunc(r.issueLaunches(fixture.Parent), func(call string) bool {
			return strings.HasSuffix(call, " "+parentRun.Role)
		})
	})
	var view string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the newly selected inline task's child to appear in the ordinary child list", func() bool {
		var listed struct {
			Children []struct{ Key string } `json:"children"`
		}
		if err := r.personRead("/api/v2/issues/"+fixture.Parent+"?exclude=artifacts&include=children", &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Children) != 2 {
			return false
		}
		var foundOldChild bool
		for _, child := range listed.Children {
			if child.Key == fixture.Child {
				foundOldChild = true
			} else {
				view = child.Key
			}
		}
		return foundOldChild && view != ""
	})
	var childRead stepRecordsRead
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		var err error
		childRead, err = r.readStepsOf(view)
		if err != nil {
			t.Fatal(err)
		}
		childRun := childRead.find("step", 1, 1)
		return childRead.Issue == view && childRun.ID == parentRun.ID && childRun.Issue == fixture.Parent &&
			childRun.Task == task && childRun.Role == parentRun.Role && childRun.Generation == parentRun.Generation
	}) {
		t.Fatalf("upgraded parent and child view disagree on the canonical run: %s/%s is %+v; %s read %+v",
			fixture.Parent, task, parentRun, view, childRead.records())
	}
	parentRead, err := r.readStepsOf(fixture.Parent)
	if err != nil || !slices.ContainsFunc(parentRead.Tasks, func(row stepTaskRead) bool { return row.Task == task && row.View == view }) {
		t.Fatalf("the upgraded parent does not link its one child view %s: %+v (%v)", view, parentRead, err)
	}
	if launches := r.issueLaunches(view); len(launches) != 0 {
		t.Fatalf("the upgraded child view launched independent work: %v", launches)
	}
	assertUpgradeWait(t, r, fixture)
	if got := r.d.state().Issues[fixture.Child].Phase; got != phase.Testing {
		t.Fatalf("the earlier child left testing before the unrelated task started: %s", got)
	}
	composedCapture(t, "upgrade-independent-task.json", map[string]any{"still_waiting_on": fixture.Child, "parent": parentRun, "view": childRead})
}

func assertUnsupportedUpgradeWrite(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture) {
	t.Helper()
	selectedAndOwner := func() string {
		t.Helper()
		var held string
		if err := r.st.Pool().QueryRow(t.Context(), `select jsonb_build_object('tree',i.tree,'parent',i.parent,'generation',i.generation,
			'plans',(select jsonb_agg(to_jsonb(p) order by to_jsonb(p)::text) from issue_plans p where p.issue=i.key),
			'owner',(select jsonb_agg(token order by token) from claims where issue=i.key and role='architect'),
			'manager',(select to_jsonb(m) from issue_managers m where m.issue=i.key),
			'bindings',(select jsonb_agg(to_jsonb(b) order by b.child) from sub_workflows b where b.child=i.key or b.issue=i.key),
			'reservations',(select jsonb_agg(to_jsonb(t) order by t.operation) from take_ins t where t.issue=i.key))::text
			from issues i where key=$1`, fixture.Child).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	before := selectedAndOwner()
	r.editPlan(fixture.Artifact, map[string]any{
		"op": "insert", "after": "end",
		"markdown": ":::plan_task{#unrunnable owner=\"unavailable-role\"}\nThe deployment defines no such role.\n:::\n",
	}, fixture.Version+1)
	owner := r.workerOf(fixture.Parent, claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.registerPlanAs(owner, fixture.Child, fixture.Artifact, fixture.Version+1)
	owner.endTurn()
	wantWorkflowRefusal(t, status, body, "PLAN_REFUSED", "unavailable-role", "unrunnable")
	if after := selectedAndOwner(); after != before {
		t.Fatalf("unsupported write changed ownership or selected plan: %s -> %s", before, after)
	}
	composedCapture(t, "upgrade-unsupported-write.json", map[string]any{"status": status, "body": body, "unchanged": json.RawMessage(before)})
}

func restoreCompositionDump(t *testing.T, dsn, file string) {
	t.Helper()
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("UNKNOWN upgrade input: absent or empty %s", filepath.Base(file))
	}
	c, err := pgconn.ParseConfig(dsn)
	if err != nil || c.Database == "" || (c.Host != "127.0.0.1" && c.Host != "localhost" && c.Host != "::1") {
		t.Fatal("upgrade restore requires a named database on the isolated loopback PostgreSQL server")
	}
	cmd := exec.CommandContext(t.Context(), "pg_restore", "--no-owner", "--no-acl", "--no-password", "--exit-on-error", "--dbname", c.Database, file)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "PGHOST=" + c.Host,
		"PGPORT=" + strconv.Itoa(int(c.Port)), "PGUSER=" + c.User, "PGPASSWORD=" + c.Password,
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		text := string(output)
		if c.Password != "" {
			text = strings.ReplaceAll(text, c.Password, "<redacted>")
		}
		t.Fatalf("restore %s: %v\n%s", filepath.Base(file), err, text)
	}
}
