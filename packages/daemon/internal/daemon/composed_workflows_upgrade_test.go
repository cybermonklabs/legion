//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
		where p.key=$1 and p.phase='awaiting_children' and c.key=$2 and c.generation=$3 and o.id=$4 and o.kind='supervise')`,
		fixture.Parent, fixture.Child, fixture.Generation, fixture.OwedStart).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("UNKNOWN upgrade input: earlier plan, wait, or owed start not found: %v", err)
	}
	board := newScratchDispatch(t, root, testbuild.EnvoyBinary(t, "./cmd/dispatch"), dispatchDSN, t.TempDir())
	board.natsURL = bus
	board.env = sharedScratchBroker().dispatchEnv()
	board.log = evidenceFile(t, filepath.Join(composedEvidence(t), "upgrade-dispatch.log"))
	t.Cleanup(func() { board.stop() })
	board.start()
	newDispatch := versions(boardDB, "schema_migrations")
	composedRetainedChild(t, board, dsn, fixture)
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

func composedRetainedChild(t *testing.T, board *scratchDispatch, dsn string, fixture plannedChildFixture) {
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
	r.boot()
	defer r.d.stop()
	if got := r.d.state().Issues[fixture.Parent]; got.Phase != phase.AwaitingChildren {
		t.Fatalf("the earlier parent lost its open child's wait: %+v", got)
	}
	readHistory := func(wantTester bool) stepRecordsRead {
		t.Helper()
		var seen stepRecordsRead
		r.waitStepsOf(fixture.Child, "the earlier writer's step identity and completion after upgrade", func(read stepRecordsRead) error {
			old, tester := false, false
			for _, row := range read.records() {
				if row.ID == fixture.StepID && row.Task == fixture.Task && row.Generation == fixture.Generation &&
					row.Step == 1 && row.Attempt == fixture.Attempt && row.Result == "passed" {
					old = true
				}
				if row.Task == fixture.Task && row.Role == "tester" && row.Attempt == 1 && row.Result == "passed" {
					tester = true
				}
			}
			if !old || (wantTester && !tester) {
				return fmt.Errorf("migration lost the retained step identity or completion: want %s and tester passed=%t, read %+v", fixture.StepID, wantTester, read.records())
			}
			seen = read
			return nil
		})
		return seen
	}
	composedCapture(t, "upgrade-retained-before-resume.json", readHistory(false))
	if text := compositionStepsCLI(t, board.base, fixture.Child); !cliWorkflowAttempt(text, fixture.Task, "implementer", "1", "passed") {
		t.Fatalf("current client cannot read the retained step: %s", text)
	}
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	person := &personHandoverRig{t: t, baseURL: board.base}
	shell := cliShell{t: t, dir: t.TempDir(), session: "upgrade-previous-reader", base: board.base,
		token: person.mintPersonalToken("upgrade-previous-reader", "person")}
	out, code := shell.bun(nil, dispatchCLI(previous), "steps", "--issue", fixture.Child)
	if code != 0 || !cliWorkflowAttempt(string(out.stdout), fixture.Task, "implementer", "1", "passed") {
		t.Fatalf("previous client cannot read the retained implementation: exit %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "upgrade-previous-steps-cli.json", string(out.stdout))
	if tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at=now() where issue=$1 and id=$2`, fixture.Child, fixture.OwedStart); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the earlier writer's delivery was lost before replay: %s %v", tag, err)
	}
	c := r.workerOf(fixture.Child, claim.RoleTester)
	c.take()
	req := api.HandoffCompleteRequest{Summary: "The earlier implementation passes.", Commit: fixture.Head,
		Verdict: "pass", Report: r.report(c.session, "test")}
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("finish the earlier writer's owed test: %d %s", status, body)
	}
	c.endTurn()
	composedCapture(t, "upgrade-retained-after-resume.json", readHistory(true))
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the earlier writer's queued delivery to finish", func() bool {
		var remaining bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox where id=$1)`, fixture.OwedStart).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		return !remaining
	})
	assertUnsupportedUpgradeWrite(t, r, fixture)
}

func assertUnsupportedUpgradeWrite(t *testing.T, r *ownerStepsRig, fixture plannedChildFixture) {
	t.Helper()
	selectedAndOwner := func() string {
		t.Helper()
		var held string
		if err := r.st.Pool().QueryRow(t.Context(), `select jsonb_build_object('tree',i.tree,'parent',i.parent,'generation',i.generation,
			'plans',(select jsonb_agg(to_jsonb(p) order by to_jsonb(p)::text) from issue_plans p where p.issue=i.key),
			'owner',(select jsonb_agg(token order by token) from claims where issue=i.key and role='architect'))::text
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
	wantWorkflowRefusal(t, status, body, "unavailable-role", "unrunnable")
	if after := selectedAndOwner(); after != before {
		t.Fatalf("unsupported write changed ownership or selected plan: %s -> %s", before, after)
	}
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
