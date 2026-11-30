package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// refusedTasksExtract is this package's copy of the four statements docs/kubernetes.md gives under
// "Rolling back the release whose owner does a step of any role", in its part that parks each
// issue whose plan the release before refuses: the list, the acts, the unpublished count and the
// check. internal/textcheck's TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock holds the copy to
// the guide's block; this file reads the copy alone, so the guide stays out of this package's CI
// filter.
const refusedTasksExtract = "owner_steps_refused_tasks_extract.txt"

// refusedTasksStatements are the four statements of refusedTasksExtract, in the guide's order.
type refusedTasksStatements struct {
	list, acts, unpublished, check string
}

// readRefusedTasksStatements reads the four statements under the extract's `#` header: each ends
// with a line that ends with ";", and a copy of another count stops the test by name.
func readRefusedTasksStatements(t *testing.T) refusedTasksStatements {
	t.Helper()
	raw, err := os.ReadFile(refusedTasksExtract)
	if err != nil {
		t.Fatalf("read %s: %v", refusedTasksExtract, err)
	}
	body := string(raw)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	var statements []string
	for _, statement := range strings.SplitAfter(strings.TrimSpace(body), ";\n") {
		if statement = strings.TrimSpace(statement); statement != "" {
			statements = append(statements, statement)
		}
	}
	if len(statements) != 4 {
		t.Fatalf("%s holds %d statements under its header, want four: the list, the acts, the unpublished count and the check", refusedTasksExtract, len(statements))
	}
	return refusedTasksStatements{list: statements[0], acts: statements[1], unpublished: statements[2], check: statements[3]}
}

// The two projects of the database: rollBack, whose daemon rolls back, and stays, whose daemon does
// not.
const (
	rollBack = "ACME"
	stays    = "DEMO"
)

// refusedRepo is the repository every issue here is on.
const refusedRepo = "sjawhar/legion"

// refusedRepositories serves refusedRepo at main, the repository every issue here is on.
type refusedRepositories struct{}

func (refusedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	return workflow.Resolution{Repo: resolved, DefaultBranch: "main", GitHubRepo: resolved}, nil
}

// givenAt is the moment the plan fixture of minute n was given: each version is given a minute
// after the one before, so a line names its version's time.
var givenBase = time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)

func givenAt(minute int) time.Time { return givenBase.Add(time.Duration(minute) * time.Minute) }

// issueFixture is one issue of the database and of the fake Dispatch. recorded is whether the
// daemon's record holds it; status is the status the record and the fake Dispatch hold, and
// label whether the fake Dispatch shows the label legion on it.
type issueFixture struct {
	key, parent string
	recorded    bool
	at          phase.Phase
	hold        *record.Hold
	status      string
	generation  uint64
	label       bool
}

// planFixture is one version of a plan, written as register_plan writes an owner's (source
// owner, with the document's version and the giver's token) and as the first step writes the
// default steps (source default, version 0, no document and no giver), with its one task where
// it stands. givers are the issues whose architects gave the version, the one the store added
// last first; minute is when each was given, in order.
type planFixture struct {
	issue      string
	generation uint64
	version    int
	source     string
	steps      string
	state      record.TaskState
	place      record.TaskPlace
	givers     []string
	minute     int
	roles      []record.PlanRole
}

// architectOf is the token of key's own architect, the owner of its task.
func architectOf(t *testing.T, key string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(strings.Split(key, "-")[0])
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// agentOf is the token of the agent named name on key.
func agentOf(t *testing.T, key string, name claim.Agent) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(strings.Split(key, "-")[0])
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(project, key, name)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// refusedRig is the database the statements run over, the engine and admission of this release
// that take a person's status write on it as the daemon does, and the fake Dispatch the operator
// reads and acts in.
type refusedRig struct {
	t         *testing.T
	st        *store.Store
	records   *record.Postgres
	engine    *workflow.Engine
	admission *admit.Admission
	dispatch  map[string]*issueFixture
	seq       map[string]int64
	sql       refusedTasksStatements
}

func newRefusedRig(t *testing.T) *refusedRig {
	t.Helper()
	st := store.EmptyStore(t)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	records := record.NewStore()
	log := slog.New(slog.DiscardHandler)
	engine := workflow.New(records, workflow.Config{Project: rollBack, Repositories: refusedRepositories{},
		Steps: config.DesignGateRootIssues.Steps(), Clock: time.Now}, log)
	// The admission's cap is no slot, so the pass that ends each fact the daemon takes starts no
	// waiting root, and what the statements read after the acts is what the acts wrote.
	rig := &refusedRig{t: t, st: st, records: records, engine: engine, admission: admit.New(records, engine, 0, rollBack, log),
		dispatch: map[string]*issueFixture{}, seq: map[string]int64{}, sql: readRefusedTasksStatements(t)}
	// A fake of the two tables of Dispatch's database the unpublished count reads, in a schema of
	// its own, which the count runs on alone (unpublished).
	rig.exec(`create schema dispatch_fake;
		create table dispatch_fake.artifacts (id uuid primary key, issue_key text, project_key text, slug text not null);
		create table dispatch_fake.events (id bigserial primary key, issue_key text, artifact_id uuid, project_key text,
			payload jsonb not null default '{}', published_at timestamptz, next_attempt_at timestamptz)`)
	return rig
}

func (r *refusedRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *refusedRig) write(what string, put func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), put); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

// issue records the fixture where it is recorded, at its generation, its tree its root's, and
// puts it in the fake Dispatch either way.
func (r *refusedRig) issue(f issueFixture) {
	r.t.Helper()
	copied := f
	r.dispatch[f.key] = &copied
	r.seq[f.key] = 1
	if !f.recorded {
		return
	}
	r.putRecord(f, r.treeOf(f.key))
}

// treeOf is the root of key's tree in the fake Dispatch.
func (r *refusedRig) treeOf(key string) string {
	for {
		f := r.dispatch[key]
		if f == nil || f.parent == "" {
			return key
		}
		key = f.parent
	}
}

func (r *refusedRig) putRecord(f issueFixture, tree string) {
	r.t.Helper()
	var parent *string
	if f.parent != "" {
		parent = &f.parent
	}
	issue := record.Issue{Key: f.key, Repo: refusedRepo, DefaultBranch: "main", GitHubRepo: refusedRepo,
		Project: strings.Split(f.key, "-")[0], Tree: tree, Parent: parent, Title: f.key, Phase: f.at, Hold: f.hold,
		Generation: f.generation, Status: f.status, DispatchStatus: f.status, Rank: "U", LastDispatchSeq: 1, HandedOver: f.label}
	r.write("record "+f.key, func(ctx context.Context, tx pgx.Tx) error { return r.records.PutIssue(ctx, tx, issue) })
}

// plan writes the fixture's version and its task "a" (or the default steps' "default").
func (r *refusedRig) plan(f planFixture) {
	r.t.Helper()
	words, err := plan.ParseSteps(f.steps)
	if err != nil {
		r.t.Fatalf("parse %q: %v", f.steps, err)
	}
	roles := plan.BuiltinRoles()
	for _, role := range f.roles {
		roles[role.Role] = plan.RoleDef{Name: role.Role, Type: role.Type}
	}
	task, block := "a", "The owner's task."
	version := record.PlanVersion{Issue: f.issue, Generation: f.generation, Version: f.version, Source: f.source, GivenAt: givenAt(f.minute)}
	if f.source == record.PlanSourceOwner {
		version.ArtifactID = "plan-" + f.issue
		version.GivenBy = architectOf(r.t, f.givers[len(f.givers)-1])
	} else {
		task, block = "default", "The project's default steps."
	}
	rows := make([]record.PlanStep, len(words))
	for i, word := range words {
		agent := claim.Agent(word.Role)
		switch word.Key {
		case "owner":
			agent = ""
		case "":
		default:
			agent = claim.Agent(word.Key)
		}
		rows[i] = record.PlanStep{Issue: f.issue, Generation: f.generation, Task: task, Position: i + 1, Role: word.Role,
			Type: roles[word.Role].Type, AgentKey: word.Key, Agent: agent}
	}
	planTask := record.PlanTask{Issue: f.issue, Generation: f.generation, Task: task, PlanVersion: f.version, BlockText: block,
		StepsByDefault: f.source == record.PlanSourceDefault, State: f.state, Place: f.place}
	if f.state == record.TaskStopped {
		planTask.StoppedReason = "its owner stopped it"
	}
	r.write("plan of "+f.issue, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, version, []record.PlanTask{planTask}, rows); err != nil {
			return err
		}
		if len(f.roles) > 0 {
			if err := r.records.PutPlanRoles(ctx, tx, f.issue, f.generation, f.version, f.roles); err != nil {
				return err
			}
		}
		// Each later giver is added as register_plan adds one, a minute after the one before.
		for i := len(f.givers) - 2; i >= 0; i-- {
			if _, err := r.records.AddPlanGiver(ctx, tx, f.issue, f.generation, f.version, architectOf(r.t, f.givers[i]),
				givenAt(f.minute+len(f.givers)-1-i)); err != nil {
				return err
			}
		}
		return nil
	})
}

// group writes key's draw into a variant whose plan is word, as the draw writes it.
func (r *refusedRig) group(key, word string) {
	r.t.Helper()
	drawn := givenBase
	r.write("draw of "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutAssignments(ctx, tx, key, []record.Assignment{{Experiment: "how", Unit: "issue",
			Variant: word + "-arm", Mode: "random", DrawnAt: &drawn, Plan: word}})
		return err
	})
}

// openRetro opens the retro after the close of key's run 1, its agent agent, as the close opens it.
func (r *refusedRig) openRetro(key string, agent claim.Token) {
	r.t.Helper()
	tree := r.treeOf(key)
	started := givenBase.Add(time.Hour)
	r.write("retro of "+key, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, key, 1, tree, started); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, key, 1, tree, started.Add(time.Minute)); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(ctx, tx, key, 1, tree, started.Add(2*time.Minute),
			started.Add(time.Minute+workflow.RetroAfterCloseBound), agent, 0)
	})
}

// reportRetro ends the retro after the close of key's run 1 by its agent's report: the fact the
// report routes build and apply, the owner's complete_step on the done issue and a worker's
// handoff_complete alike (api's complete_step.go and handoff.go: intake.RetroReport with the
// reporting claim, the run and the plan's rating), taken through intake.ApplyFact with the engine
// under the routes' own event id, so the engine ends the run's retro as it ends one on a report.
func (r *refusedRig) reportRetro(key string, agent claim.Token) {
	r.t.Helper()
	fact := intake.RetroReport{Issue: key, Claim: agent, Generation: 1, PlanRating: record.PlanRating{Rating: 4, Reason: "The plan fit the work."}}
	result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", fmt.Sprintf("retro-after-close:%s:%d", key, 1), fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("the report of %s's retro: %v", key, err)
	}
	if result.Refusal != nil || result.Duplicate {
		r.t.Fatalf("the report of %s's retro was not taken: %#v", key, result)
	}
}

// listedLine is one line of the list: its issue, task, state, place, the issue's phase and status,
// the step and the reason, the generation of the task's version, the issue's own generation, when
// the version was given, its givers, the giver the store added last first, and the issue's group.
type listedLine struct {
	issue, task, state, place, at, status, step, reason string
	generation                                          int64
	own, givenAt                                        string
	givers                                              []string
	group                                               string
}

// String renders the line whole: what the test asserts of each.
func (l listedLine) String() string {
	return fmt.Sprintf("%s %s %s %q %s %q step=%s %q gen=%d own=%s given_at=%s givers=%v group=%q",
		l.issue, l.task, l.state, l.place, l.at, l.status, l.step, l.reason, l.generation, l.own, l.givenAt, l.givers, l.group)
}

// listLine is the line the test expects: givers are the issues whose architects gave the version,
// the one the store added last first, and minute is when that one gave it.
func listLine(issue, task, state, place, at, status, step, reason string, generation int, own string, minute int, givers []string, group string, t *testing.T) string {
	tokens := make([]string, len(givers))
	for i, giver := range givers {
		tokens[i] = string(architectOf(t, giver))
	}
	return listedLine{issue: issue, task: task, state: state, place: place, at: at, status: status, step: step, reason: reason,
		generation: int64(generation), own: own, givenAt: givenAt(minute).Format(time.RFC3339), givers: tokens, group: group}.String()
}

// listed runs the list statement and reads each line, in the statement's order.
func (r *refusedRig) listed() []listedLine {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), project(r.sql.list))
	if err != nil {
		r.t.Fatalf("run the list: %v", err)
	}
	var lines []listedLine
	for rows.Next() {
		var l listedLine
		var step *int32
		var own *int64
		var given time.Time
		var givenBy string
		var earlier []string
		if err := rows.Scan(&l.issue, &l.task, &l.state, &l.place, &l.at, &l.status, &step, &l.reason, &l.generation, &own, &given, &givenBy, &earlier, &l.group); err != nil {
			r.t.Fatalf("scan a line of the list: %v", err)
		}
		l.step, l.own, l.givenAt = deref(step), deref(own), given.UTC().Format(time.RFC3339)
		l.givers = []string{}
		if givenBy != "" {
			l.givers = append(l.givers, givenBy)
		}
		l.givers = append(l.givers, earlier...)
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the list: %v", err)
	}
	return lines
}

// list is each line of the list rendered (listedLine.String), sorted.
func (r *refusedRig) list() []string {
	r.t.Helper()
	var lines []string
	for _, line := range r.listed() {
		lines = append(lines, line.String())
	}
	slices.Sort(lines)
	return lines
}

// project is statement with the project that rolls back put in.
func project(statement string) string { return strings.ReplaceAll(statement, "<PROJECT>", rollBack) }

// dispatchRead is one issue's read, as the operator fills <DISPATCH_READS> from `dispatch read`.
type dispatchRead struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Label  bool   `json:"label"`
	Parent string `json:"parent"`
}

// reads fills <DISPATCH_READS> as the guide has the operator fill it: the read of each issue that
// holds a listed line, and of each issue beneath one, of any project, in the fake Dispatch.
func (r *refusedRig) reads() string {
	r.t.Helper()
	keys := map[string]bool{}
	for _, line := range r.listed() {
		keys[line.issue] = true
	}
	for grew := true; grew; {
		grew = false
		for key, f := range r.dispatch {
			if f.parent != "" && keys[f.parent] && !keys[key] {
				keys[key], grew = true, true
			}
		}
	}
	read := []dispatchRead{}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		f := r.dispatch[key]
		read = append(read, dispatchRead{Key: key, Status: f.status, Label: f.label, Parent: f.parent})
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(encoded)
}

// intakePending is <INTAKE_PENDING>: the four counts and the store read's answer.
type intakePending struct {
	Unpublished   int    `json:"unpublished"`
	NumPending    int    `json:"num_pending"`
	NumAckPending int    `json:"num_ack_pending"`
	GiveUps       int    `json:"give_ups"`
	Store         string `json:"store"`
}

// act is one row of the acts statement.
type act struct {
	issue, act string
}

// acts runs the acts statement over reads.
func (r *refusedRig) acts(reads string) []act {
	r.t.Helper()
	statement := strings.ReplaceAll(project(r.sql.acts), "<DISPATCH_READS>", reads)
	rows, err := r.st.Pool().Query(context.Background(), statement)
	if err != nil {
		r.t.Fatalf("run the acts: %v", err)
	}
	var acts []act
	for rows.Next() {
		var seq int64
		var a act
		if err := rows.Scan(&seq, &a.issue, &a.act); err != nil {
			r.t.Fatalf("scan an act: %v", err)
		}
		if seq != int64(len(acts)+1) {
			r.t.Fatalf("act %s %s is at %d, want %d: the acts are numbered in their order", a.issue, a.act, seq, len(acts)+1)
		}
		acts = append(acts, a)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the acts: %v", err)
	}
	return acts
}

// check runs the check over reads and pending, and renders each line it selects with its
// selected_by.
func (r *refusedRig) check(reads string, pending intakePending) []string {
	r.t.Helper()
	encoded, err := json.Marshal(pending)
	if err != nil {
		r.t.Fatal(err)
	}
	statement := strings.ReplaceAll(strings.ReplaceAll(project(r.sql.check), "<DISPATCH_READS>", reads), "<INTAKE_PENDING>", string(encoded))
	rows, err := r.st.Pool().Query(context.Background(), statement)
	if err != nil {
		r.t.Fatalf("run the check: %v", err)
	}
	var lines []string
	for rows.Next() {
		var issue, task, reason *string
		var generation *int64
		var step *int32
		var selected []string
		if err := rows.Scan(&issue, &generation, &task, &step, &reason, &selected); err != nil {
			r.t.Fatalf("scan a line of the check: %v", err)
		}
		lines = append(lines, checkLine(deref(issue), deref(generation), deref(task), deref(step), deref(reason), selected...))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the check: %v", err)
	}
	return lines
}

func deref[T any](v *T) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(*v)
}

// checkLine renders a line of the check.
func checkLine(issue, generation, task, step, reason string, selected ...string) string {
	return fmt.Sprintf("%s gen=%s %s step=%s %q selected_by=%v", issue, generation, task, step, reason, selected)
}

// unpublished runs the unpublished count over the rows of the fake of Dispatch's events.
func (r *refusedRig) unpublished() int {
	r.t.Helper()
	var count int
	r.write("count the unpublished events", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local search_path to dispatch_fake"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, project(r.sql.unpublished)).Scan(&count)
	})
	return count
}

// giveUps is the project's open give-ups, as read_state's intake line counts them.
func (r *refusedRig) giveUps() int {
	r.t.Helper()
	open := 0
	r.write("read the open give-ups", func(ctx context.Context, tx pgx.Tx) error {
		giveUps, err := r.records.OpenIntakeGiveUps(ctx, tx, rollBack, 0)
		for _, consumer := range giveUps.Consumers {
			open += consumer.Open
		}
		return err
	})
	return open
}

// moveStatus is a person's status write in the fake Dispatch, which refuses a parent's backlog
// while a child of it is open, as Dispatch's parent-status rule does, and a fact of it the daemon
// takes through its intake (intake.ApplyFact, the engine and admission) where the project is the
// one this daemon serves. It answers whether Dispatch took the write.
func (r *refusedRig) moveStatus(key, status string) bool {
	r.t.Helper()
	f := r.dispatch[key]
	if parked(status) {
		for _, child := range r.dispatch {
			if child.parent == key && !parked(child.status) {
				return false
			}
		}
	}
	f.status = status
	r.seq[key]++
	if !strings.HasPrefix(key, rollBack+"-") {
		return true
	}
	fact := intake.DispatchIssue{Key: key, Seq: r.seq[key], Type: "issue.updated", Status: status, Title: key, Parent: f.parent,
		Rank: "U", HandedOver: f.label, ResolvedRepo: refusedRepo,
		RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse(refusedRepo), DefaultBranch: "main"}}
	if _, err := intake.ApplyFact(context.Background(), r.st.Pool(), "dispatch", fmt.Sprintf("%s-%d", key, r.seq[key]), fact, r.engine, r.admission); err != nil {
		r.t.Fatalf("the daemon's take of %s's %s: %v", key, status, err)
	}
	return true
}

// parked is whether status is one the parent-status rule counts as not open.
func parked(status string) bool {
	return slices.Contains([]string{"triage", "backlog", "icebox", "done"}, status)
}

// carryOut carries out acts in their order against the fake Dispatch, each move by a person's
// status write the daemon takes and each label by an edit in the fake Dispatch, but the acts of
// held, and a label act of an issue whose move Dispatch refused. It answers the keys whose move
// Dispatch refused.
func (r *refusedRig) carryOut(acts []act, held ...string) []string {
	r.t.Helper()
	var refused []string
	for _, a := range acts {
		if slices.Contains(held, a.issue) || slices.Contains(refused, a.issue) {
			continue
		}
		switch a.act {
		case "move to backlog":
			if !r.moveStatus(a.issue, "backlog") {
				refused = append(refused, a.issue)
			}
		case "take the label legion off":
			r.dispatch[a.issue].label = false
		default:
			r.t.Fatalf("the acts give %q for %s, which is no act the guide names", a.act, a.issue)
		}
	}
	return refused
}

// assertLines fails where got is not want, line for line, naming each line apart.
func assertLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	var b strings.Builder
	for _, line := range want {
		if !slices.Contains(got, line) {
			fmt.Fprintf(&b, "\n  missing: %s", line)
		}
	}
	for _, line := range got {
		if !slices.Contains(want, line) {
			fmt.Fprintf(&b, "\n  extra:   %s", line)
		}
	}
	if b.Len() == 0 {
		b.WriteString("\n  the same lines in another order")
	}
	t.Fatalf("%s:%s", what, b.String())
}

// drainFake is the test's hold on what the intake's store answers: uncounted makes the Dispatch
// consumer's info count nothing pending, as a reading taken before the stream's own goroutine
// raised it does, and failStore makes every read of a stored message fail.
type drainFake struct {
	uncounted, failStore bool
}

// drainJetStream is a JetStream whose notification stream is drainStream: every other call is the
// server's.
type drainJetStream struct {
	jetstream.JetStream
	fake *drainFake
}

func (j drainJetStream) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := j.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return drainStream{Stream: stream, fake: j.fake}, nil
}

// drainStream is the stream the intake reads its consumer's info and its stored messages from.
type drainStream struct {
	jetstream.Stream
	fake *drainFake
}

func (s drainStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	consumer, err := s.Stream.Consumer(ctx, name)
	if err != nil {
		return nil, err
	}
	return drainConsumer{Consumer: consumer, fake: s.fake}, nil
}

func (s drainStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.fake.failStore {
		return nil, errors.New("the stored-message get was not answered within its bound")
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

// drainConsumer is the Dispatch consumer, whose info counts nothing pending where the fake says
// the stream has not counted its message yet.
type drainConsumer struct {
	jetstream.Consumer
	fake *drainFake
}

func (c drainConsumer) CachedInfo() *jetstream.ConsumerInfo {
	info := *c.Consumer.CachedInfo()
	if c.fake.uncounted {
		info.NumPending, info.NumAckPending = 0, 0
	}
	return &info
}

// refusedIntake is the project's intake: its consumers on a stream of their own, read through the
// fake, and the client that publishes to the stream and takes from the consumer.
type refusedIntake struct {
	consumers *intake.Consumers
	js        jetstream.JetStream
	fake      *drainFake
}

// dispatchConsumer is the durable the intake reads Dispatch's events with.
const dispatchConsumer = "legion-go-" + rollBack + "-dispatch"

// newIntake opens the project's intake consumers over a fresh notification stream.
func (r *refusedRig) newIntake(js jetstream.JetStream) *refusedIntake {
	r.t.Helper()
	ctx := context.Background()
	if err := js.DeleteStream(ctx, "ENVOY_NOTIFICATIONS"); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		r.t.Fatalf("delete the notification stream: %v", err)
	}
	testnats.CreateStream(r.t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	fake := &drainFake{}
	consumers, err := intake.OpenConsumers(ctx, drainJetStream{JetStream: js, fake: fake}, r.st.Pool(), intake.ConsumerSpec{
		Project: rollBack, Repositories: []ghrepo.Repository{ghrepo.MustParse(refusedRepo)}, AckWait: time.Hour,
		Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		r.t.Fatalf("open the intake consumers: %v", err)
	}
	return &refusedIntake{consumers: consumers, js: js, fake: fake}
}

// publish publishes a Dispatch event of key on the issue family the Dispatch consumer hears, and
// waits until the stream has stored it.
func (in *refusedIntake) publish(t *testing.T, key, kind string) {
	t.Helper()
	if _, err := in.js.Publish(context.Background(), "notifications.dispatch.issue."+key+"."+kind, []byte(`{}`)); err != nil {
		t.Fatalf("publish %s's %s: %v", key, kind, err)
	}
}

// counts is the Dispatch consumer's num_pending and num_ack_pending, as `nats consumer info` gives
// them, read through the fake.
func (in *refusedIntake) counts(t *testing.T) (int, int) {
	t.Helper()
	stream, err := drainJetStream{JetStream: in.js, fake: in.fake}.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(context.Background(), dispatchConsumer)
	if err != nil {
		t.Fatal(err)
	}
	info := consumer.CachedInfo()
	return int(info.NumPending), int(info.NumAckPending)
}

// waitCounts waits until the server counts pending and ackPending on the Dispatch consumer.
func (in *refusedIntake) waitCounts(t *testing.T, pending, ackPending int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, gotAck := in.counts(t)
		if got == pending && gotAck == ackPending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Dispatch consumer counts %d pending and %d awaiting an ack, want %d and %d", got, gotAck, pending, ackPending)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// take takes one message from the Dispatch consumer, acknowledging it where ack is true.
func (in *refusedIntake) take(t *testing.T, ack bool) {
	t.Helper()
	stream, err := in.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(context.Background(), dispatchConsumer)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	if err != nil {
		t.Fatalf("take a message: %v", err)
	}
	for message := range batch.Messages() {
		if ack {
			if err := message.DoubleAck(context.Background()); err != nil {
				t.Fatalf("acknowledge the message: %v", err)
			}
		}
	}
}

// drainRead is the guide's drain read: the unpublished count over the fake of Dispatch's events,
// the Dispatch consumer's two counts, the store read by the daemon's own store-confirmed rule
// (Consumers.ReconcilePosition) where both are 0, and the open give-ups.
func (r *refusedRig) drainRead(in *refusedIntake) intakePending {
	r.t.Helper()
	pending := intakePending{Unpublished: r.unpublished(), GiveUps: r.giveUps(), Store: "none"}
	pending.NumPending, pending.NumAckPending = in.counts(r.t)
	if pending.NumPending == 0 && pending.NumAckPending == 0 {
		position, err := in.consumers.ReconcilePosition(context.Background())
		if err != nil {
			r.t.Fatalf("read the Dispatch consumer's position: %v", err)
		}
		if !position.Idle {
			pending.Store = "message"
		}
	}
	return pending
}

// TestTheTasksTheReleaseBeforeRefusesAreListedForItsProjectAlone runs the list, the acts and the
// check of the guide's part that parks each issue whose plan the release before refuses
// (refusedTasksExtract), and its unpublished count over a fake of Dispatch's events, over a
// database of two projects: ACME, which rolls back, and DEMO, which does not. Its plans are
// written as register_plan writes an owner's and as the first step writes the default steps, and
// its draws as the draw writes them. Each fixture is a case of the listing rule: every task of
// every version in force, of every generation, whose plan the release before refuses and that is
// not done, and each done task of an owner's version.
//
// The test fills <DISPATCH_READS> from its fake Dispatch, as the guide has the operator fill it,
// and carries out each act the acts give, in their order, each move by a person's status write
// that the daemon takes through its intake and each label by an edit in the fake Dispatch, so a
// change to the guide's selection changes what the test observes. It fills <INTAKE_PENDING> by the
// guide's drain read over the project's intake consumers on a NATS server of the test's own pool,
// read through ReconcilePosition, the unpublished count over its fake of Dispatch's events, and the
// open give-ups of read_state, and runs the check in four stages, each asserting the exact lines
// with their selected_by and whether the rollback clears; then seven runs of the fourth stage with
// the intake not drained in one way each, and a database whose list gives no line, with a close
// pending in the intake. Its NATS server is its own while it runs (testnats.JetStream), so it runs
// beside the package's other tests.
func TestTheTasksTheReleaseBeforeRefusesAreListedForItsProjectAlone(t *testing.T) {
	t.Parallel()
	r := newRefusedRig(t)
	js := testnats.JetStream(t)

	todo, testingStatus := "todo", workflow.PhaseStatus(phase.Testing)
	stoppedAtTesting := &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	for _, f := range []issueFixture{
		{key: "ACME-1", recorded: true, at: phase.Testing, status: testingStatus, generation: 1, label: true},
		{key: "ACME-2", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-26", parent: "ACME-2", status: todo, label: true},
		{key: "ACME-3", recorded: true, at: phase.Held, hold: stoppedAtTesting, status: testingStatus, generation: 1, label: true},
		{key: "ACME-4", recorded: true, at: phase.Implementing, status: workflow.PhaseStatus(phase.Implementing), generation: 1, label: true},
		{key: "ACME-5", recorded: true, at: phase.Testing, status: testingStatus, generation: 1, label: true},
		{key: "ACME-6", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-7", recorded: true, at: phase.Implementing, status: workflow.PhaseStatus(phase.Implementing), generation: 2, label: true},
		{key: "ACME-30", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-8", recorded: true, at: phase.Admitted, status: todo, generation: 2, label: true},
		{key: "ACME-21", parent: "ACME-8", recorded: true, at: phase.Admitted, status: todo, generation: 1},
		{key: "ACME-22", parent: "ACME-30", recorded: true, at: phase.Admitted, status: todo, generation: 1},
		{key: "ACME-9", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-10", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-11", recorded: true, at: phase.Held, hold: stoppedAtTesting, status: testingStatus, generation: 1, label: true},
		{key: "ACME-12", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-13", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-14", recorded: true, at: phase.Held, hold: stoppedAtTesting, status: testingStatus, generation: 1, label: true},
		{key: "ACME-15", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-16", parent: "ACME-30", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-17", recorded: true, at: phase.Admitted, status: todo, generation: 2, label: true},
		{key: "ACME-18", parent: "ACME-30", status: todo},
		{key: "ACME-19", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-20", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-23", recorded: true, at: phase.Admitted, status: "backlog", generation: 1, label: true},
		{key: "ACME-24", parent: "ACME-30", recorded: true, at: phase.Done, status: todo, generation: 1, label: true},
		{key: "ACME-25", recorded: true, at: phase.Admitted, status: "backlog", generation: 1, label: true},
		{key: "ACME-27", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "DEMO-3", parent: "ACME-27", status: todo, label: true},
		{key: "ACME-29", recorded: true, at: phase.Admitted, status: "backlog", generation: 1},
		{key: "ACME-28", parent: "ACME-29", recorded: true, at: phase.Admitted, status: "icebox", generation: 1, label: true},
		{key: "ACME-32", status: "backlog"},
		{key: "ACME-31", parent: "ACME-32", status: "triage", label: true},
		{key: "ACME-34", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "DEMO-1", recorded: true, at: phase.Testing, status: testingStatus, generation: 1, label: true},
		{key: "DEMO-2", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
	} {
		r.issue(f)
	}

	atStep := func(n int) record.TaskPlace { return record.TaskPlace{Kind: record.PlaceStep, Position: n} }
	none := record.TaskPlace{}
	owner, byDefault := record.PlanSourceOwner, record.PlanSourceDefault
	coder := []record.PlanRole{{Issue: "ACME-10", Generation: 1, Role: "coder", PlanVersion: 1, Type: plan.TypeImplementation, Prompt: "Write the code."}}
	for _, f := range []planFixture{
		{issue: "ACME-1", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskRunning, place: atStep(1), givers: []string{"ACME-1"}, minute: 1},
		{issue: "ACME-2", generation: 1, version: 1, source: owner, steps: "implementer:owner reviewer", state: record.TaskWaiting, place: none, givers: []string{"ACME-2"}, minute: 2},
		{issue: "ACME-3", generation: 1, version: 1, source: owner, steps: "implementer tester acceptance", state: record.TaskStopped, place: atStep(2), givers: []string{"ACME-3"}, minute: 3},
		{issue: "ACME-4", generation: 1, source: byDefault, steps: "implementer tester reviewer acceptance:owner", state: record.TaskRunning, place: atStep(1), minute: 4},
		{issue: "ACME-5", generation: 1, source: byDefault, steps: "tester", state: record.TaskRunning, place: atStep(1), minute: 5},
		{issue: "ACME-6", generation: 1, source: byDefault, steps: "tester", state: record.TaskDone, place: none, minute: 6},
		{issue: "ACME-7", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-7"}, minute: 7},
		{issue: "ACME-7", generation: 2, source: byDefault, steps: "implementer tester reviewer acceptance:owner", state: record.TaskRunning, place: atStep(1), minute: 8},
		{issue: "ACME-8", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-8"}, minute: 9},
		{issue: "ACME-8", generation: 2, version: 2, source: owner, steps: "implementer tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-21"}, minute: 10},
		{issue: "ACME-9", generation: 1, version: 1, source: owner, steps: "implementer reviewer acceptance:x", state: record.TaskWaiting, place: none, givers: []string{"ACME-9"}, minute: 11},
		{issue: "ACME-10", generation: 1, version: 1, source: owner, steps: "implementer coder", state: record.TaskWaiting, place: none, givers: []string{"ACME-10"}, minute: 12, roles: coder},
		{issue: "ACME-11", generation: 1, source: byDefault, steps: "tester", state: record.TaskStopped, place: atStep(1), minute: 13},
		{issue: "ACME-12", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-12"}, minute: 14},
		{issue: "ACME-13", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-13"}, minute: 15},
		{issue: "ACME-14", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskStopped, place: atStep(1), givers: []string{"ACME-14"}, minute: 16},
		{issue: "ACME-15", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-22", "ACME-15"}, minute: 17},
		{issue: "ACME-16", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-16"}, minute: 19},
		{issue: "ACME-17", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-17"}, minute: 20},
		{issue: "ACME-18", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-18"}, minute: 21},
		{issue: "ACME-19", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-19"}, minute: 22},
		{issue: "ACME-20", generation: 1, version: 1, source: owner, steps: "implementer:x reviewer:owner implementer:y", state: record.TaskDone, place: none, givers: []string{"ACME-20"}, minute: 23},
		{issue: "ACME-34", generation: 1, version: 1, source: owner, steps: "implementer reviewer", state: record.TaskDone, place: none, givers: []string{"ACME-34"}, minute: 24},
		{issue: "ACME-23", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-23"}, minute: 25},
		// ACME-24 left the workflow with its task waiting, so the task is left, the one state of a
		// task the store takes beside an issue at done (record.PhaseAt); its tree's return set it
		// back to todo with its phase done.
		{issue: "ACME-24", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskLeft, place: none, givers: []string{"ACME-24"}, minute: 26},
		{issue: "ACME-25", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-25"}, minute: 27},
		{issue: "ACME-27", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-27"}, minute: 28},
		{issue: "ACME-28", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-28"}, minute: 29},
		{issue: "ACME-31", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-31"}, minute: 30},
		{issue: "DEMO-1", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskRunning, place: atStep(1), givers: []string{"DEMO-1"}, minute: 31},
		{issue: "DEMO-2", generation: 1, version: 1, source: owner, steps: "implementer:x reviewer:owner implementer:y", state: record.TaskDone, place: none, givers: []string{"DEMO-2"}, minute: 32},
	} {
		r.plan(f)
	}
	r.group("ACME-12", "owner")
	r.group("ACME-13", "default")
	r.group("ACME-14", "default")
	r.openRetro("ACME-19", architectOf(t, "ACME-19"))
	r.openRetro("ACME-20", agentOf(t, "ACME-20", "y"))
	r.openRetro("ACME-34", agentOf(t, "ACME-34", "implementer"))
	r.openRetro("DEMO-2", agentOf(t, "DEMO-2", "y"))
	// ACME-23's spec was approved by a person after its move to backlog, while its status and its
	// label still matched: the handover's todo is queued.
	r.write("queue ACME-23's handover", func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("ACME-23", record.PersonHandoverStatusWrite("todo", "backlog"), time.Now())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	})

	// The lines the list gives in every stage but where a stage changes an issue's record.
	both := func(issue, state, place, at, status string, generation int, own string, minute int, givers []string, group string) []string {
		return []string{
			listLine(issue, "a", state, place, at, status, "", "no step implementer", generation, own, minute, givers, group, t),
			listLine(issue, "a", state, place, at, status, "1", "tester with no step implementer before it", generation, own, minute, givers, group, t),
		}
	}
	defaults := func(issue, state, place, at, status string, minute int) []string {
		return []string{
			listLine(issue, "default", state, place, at, status, "", "no step implementer", 1, "1", minute, nil, "", t),
			listLine(issue, "default", state, place, at, status, "1", "tester with no step implementer before it", 1, "1", minute, nil, "", t),
		}
	}
	listed := func(lines ...[]string) []string { return slices.Concat(lines...) }
	firstList := listed(
		both("ACME-1", "running", "step 1", "testing", testingStatus, 1, "1", 1, []string{"ACME-1"}, ""),
		both("ACME-12", "waiting", "none", "admitted", todo, 0, "1", 14, []string{"ACME-12"}, "owner"),
		both("ACME-13", "waiting", "none", "admitted", todo, 0, "1", 15, []string{"ACME-13"}, "default"),
		both("ACME-14", "stopped", "step 1", "held", testingStatus, 1, "1", 16, []string{"ACME-14"}, "default"),
		both("ACME-15", "waiting", "none", "admitted", todo, 1, "1", 18, []string{"ACME-22", "ACME-15"}, ""),
		both("ACME-16", "done", "none", "done", "done", 1, "1", 19, []string{"ACME-16"}, ""),
		both("ACME-17", "done", "none", "admitted", todo, 1, "2", 20, []string{"ACME-17"}, ""),
		both("ACME-18", "waiting", "none", "not recorded", "", 0, "", 21, []string{"ACME-18"}, ""),
		both("ACME-19", "done", "none", "done", "done", 1, "1", 22, []string{"ACME-19"}, ""),
		[]string{listLine("ACME-2", "a", "waiting", "none", "admitted", todo, "1", "implementer:owner, the key owner on a role but acceptance", 1, "1", 2, []string{"ACME-2"}, "", t)},
		[]string{listLine("ACME-20", "a", "done", "none", "done", "done", "2", "reviewer:owner, the key owner on a role but acceptance", 1, "1", 23, []string{"ACME-20"}, "", t)},
		both("ACME-23", "waiting", "none", "admitted", "backlog", 0, "1", 25, []string{"ACME-23"}, ""),
		both("ACME-24", "left", "none", "done", todo, 1, "1", 26, []string{"ACME-24"}, ""),
		both("ACME-25", "waiting", "none", "admitted", "backlog", 1, "1", 27, []string{"ACME-25"}, ""),
		both("ACME-27", "waiting", "none", "admitted", todo, 1, "1", 28, []string{"ACME-27"}, ""),
		both("ACME-28", "waiting", "none", "admitted", "icebox", 1, "1", 29, []string{"ACME-28"}, ""),
		[]string{listLine("ACME-3", "a", "stopped", "step 2", "held", testingStatus, "3", "acceptance with no key", 1, "1", 3, []string{"ACME-3"}, "", t)},
		both("ACME-31", "waiting", "none", "not recorded", "", 0, "", 30, []string{"ACME-31"}, ""),
		defaults("ACME-5", "running", "step 1", "testing", testingStatus, 5),
		both("ACME-7", "waiting", "none", "implementing", workflow.PhaseStatus(phase.Implementing), 0, "2", 7, []string{"ACME-7"}, ""),
		both("ACME-8", "waiting", "none", "admitted", todo, 1, "2", 9, []string{"ACME-8"}, ""),
		[]string{listLine("ACME-9", "a", "waiting", "none", "admitted", todo, "3", "acceptance:x, a key on acceptance but owner", 1, "1", 11, []string{"ACME-9"}, "", t)},
		[]string{listLine("ACME-10", "a", "waiting", "none", "admitted", todo, "2", "coder of the type implementation after the step implementer", 1, "1", 12, []string{"ACME-10"}, "", t)},
		defaults("ACME-11", "stopped", "step 1", "held", testingStatus, 13),
	)
	slices.Sort(firstList)

	// ACME-8's generation-1 line stands whether ACME-21, whose architect gave its generation-2
	// version, is a member of ACME-8's tree or has moved to ACME-30's.
	assertLines(t, "the list while ACME-21 is a member of ACME-8's tree", r.list(), firstList)
	r.dispatch["ACME-21"].parent = "ACME-30"
	r.putRecord(*r.dispatch["ACME-21"], "ACME-30")
	assertLines(t, "the list once ACME-21 moved to ACME-30's tree", r.list(), firstList)

	// The check's lines: each listed line of issue, with selected.
	linesOf := func(issue string, selected ...string) []string {
		var lines []string
		for _, line := range r.listed() {
			if line.issue == issue {
				lines = append(lines, checkLine(issue, fmt.Sprint(line.generation), line.task, line.step, line.reason, selected...))
			}
		}
		if len(lines) == 0 {
			t.Fatalf("%s holds no listed line", issue)
		}
		return lines
	}
	retroLine := func(issue string, selected ...string) []string {
		return []string{checkLine(issue, "1", "", "", "", selected...)}
	}
	sortedCheck := func(reads string, pending intakePending) []string {
		lines := r.check(reads, pending)
		slices.Sort(lines)
		return lines
	}
	inIntake := r.newIntake(js)
	drained := r.drainRead(inIntake)
	if drained != (intakePending{Store: "none"}) {
		t.Fatalf("the drain read of an idle intake gives %+v, want every count 0 and no stored message", drained)
	}

	// First stage: ACME-21 moved, nothing else done, and no daemon running.
	inWorkflow := []string{"in_workflow", "record_status", "status", "label"}
	var first []string
	for _, issue := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-5", "ACME-7", "ACME-8", "ACME-9", "ACME-10", "ACME-11", "ACME-12",
		"ACME-13", "ACME-14", "ACME-15", "ACME-17", "ACME-27"} {
		first = append(first, linesOf(issue, inWorkflow...)...)
	}
	first = slices.Concat(first,
		linesOf("ACME-19", "open_retro"), linesOf("ACME-20", "open_retro"), retroLine("ACME-34", "open_retro"),
		linesOf("ACME-23", "label", "queued_write"), linesOf("ACME-24", "record_status", "status", "label"),
		linesOf("ACME-25", "label"), linesOf("ACME-28", "label"), linesOf("ACME-31", "label"), linesOf("ACME-18", "status"))
	slices.Sort(first)
	assertLines(t, "the check of the first stage", sortedCheck(r.reads(), drained), first)

	// The same check with <DISPATCH_READS> empty selects ACME-16 besides, each listed line by
	// missing_key in place of its read's status and label.
	var unread []string
	for _, issue := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-5", "ACME-7", "ACME-8", "ACME-9", "ACME-10", "ACME-11", "ACME-12",
		"ACME-13", "ACME-14", "ACME-15", "ACME-17", "ACME-27"} {
		unread = append(unread, linesOf(issue, "in_workflow", "record_status", "missing_key")...)
	}
	unread = slices.Concat(unread,
		linesOf("ACME-19", "missing_key", "open_retro"), linesOf("ACME-20", "missing_key", "open_retro"), retroLine("ACME-34", "open_retro"),
		linesOf("ACME-23", "missing_key", "queued_write"), linesOf("ACME-24", "record_status", "missing_key"),
		linesOf("ACME-16", "missing_key"), linesOf("ACME-18", "missing_key"), linesOf("ACME-25", "missing_key"),
		linesOf("ACME-28", "missing_key"), linesOf("ACME-31", "missing_key"))
	slices.Sort(unread)
	assertLines(t, "the check of the first stage with no read", sortedCheck("[]", drained), unread)

	// Second stage: the acts, carried out in their order, but ACME-18's move, held back.
	acts := r.acts(r.reads())
	wantActs := []act{}
	for _, issue := range []string{"ACME-26"} {
		wantActs = append(wantActs, act{issue, "move to backlog"}, act{issue, "take the label legion off"})
	}
	for _, issue := range []string{"ACME-1", "ACME-10", "ACME-11", "ACME-12", "ACME-13", "ACME-14", "ACME-15", "ACME-17", "ACME-18", "ACME-2",
		"ACME-23", "ACME-24", "ACME-25", "ACME-27", "ACME-28", "ACME-3", "ACME-31", "ACME-5", "ACME-7", "ACME-8", "ACME-9"} {
		switch issue {
		case "ACME-18":
			wantActs = append(wantActs, act{issue, "move to backlog"})
		case "ACME-23", "ACME-25", "ACME-28", "ACME-31":
			wantActs = append(wantActs, act{issue, "take the label legion off"})
		default:
			wantActs = append(wantActs, act{issue, "move to backlog"}, act{issue, "take the label legion off"})
		}
	}
	if !slices.Equal(acts, wantActs) {
		t.Fatalf("the acts give:\n%v\nwant:\n%v", acts, wantActs)
	}
	demo3 := *r.dispatch["DEMO-3"]
	if refused := r.carryOut(acts, "ACME-18"); !slices.Equal(refused, []string{"ACME-27"}) {
		t.Fatalf("Dispatch refused the moves of %v, want ACME-27's alone, whose child DEMO-3 of another project is open", refused)
	}
	for key, want := range map[string]issueFixture{
		"ACME-28": {status: "icebox"}, "ACME-31": {status: "triage"}, "ACME-23": {status: "backlog"}, "ACME-25": {status: "backlog"},
		"ACME-27": {status: todo, label: true}, "ACME-18": {status: todo}, "ACME-26": {status: "backlog"},
		"ACME-16": {status: "done", label: true}, "ACME-19": {status: "done", label: true}, "ACME-20": {status: "done", label: true},
	} {
		if got := r.dispatch[key]; got.status != want.status || got.label != want.label {
			t.Fatalf("after the acts, Dispatch shows %s at %s with the label %t, want %s with the label %t", key, got.status, got.label, want.status, want.label)
		}
	}
	if *r.dispatch["DEMO-3"] != demo3 {
		t.Fatalf("the acts changed DEMO-3, an issue of another project: %+v, want %+v", *r.dispatch["DEMO-3"], demo3)
	}
	second := slices.Concat(linesOf("ACME-27", inWorkflow...), linesOf("ACME-19", "open_retro"), linesOf("ACME-20", "open_retro"),
		retroLine("ACME-34", "open_retro"), linesOf("ACME-23", "queued_write"), linesOf("ACME-18", "status"))
	slices.Sort(second)
	assertLines(t, "the check of the second stage", sortedCheck(r.reads(), r.drainRead(inIntake)), second)

	// Third stage: DEMO-3 closed by DEMO's own act, ACME-27 then moved and its label taken off,
	// each open retro ended by its agent's report (the owner of ACME-19 by its rated complete_step,
	// y of ACME-20 and the implementer of ACME-34 by their handoff_complete), and ACME-23's queued
	// write finished by this release's outbox without a write, since its label is gone
	// (personHandoverStands).
	r.moveStatus("DEMO-3", "done")
	if refused := r.carryOut(r.acts(r.reads()), "ACME-18"); len(refused) != 0 {
		t.Fatalf("Dispatch refused the moves of %v once DEMO-3 closed", refused)
	}
	r.reportRetro("ACME-19", architectOf(t, "ACME-19"))
	r.reportRetro("ACME-20", agentOf(t, "ACME-20", "y"))
	r.reportRetro("ACME-34", agentOf(t, "ACME-34", "implementer"))
	r.exec(`delete from outbox where kind = 'dispatch_status' and issue = 'ACME-23'`)
	third := linesOf("ACME-18", "status")
	assertLines(t, "the check of the third stage", sortedCheck(r.reads(), r.drainRead(inIntake)), third)

	// Fourth stage: ACME-18 moved, the act held back since the second stage.
	r.carryOut(r.acts(r.reads()))
	if got := r.dispatch["ACME-18"].status; got != "backlog" {
		t.Fatalf("ACME-18 stands at %s after its act, want backlog", got)
	}
	fourthReads := r.reads()
	assertLines(t, "the check of the fourth stage", sortedCheck(fourthReads, r.drainRead(inIntake)), nil)
	// Every line stays listed, since the list reads no Dispatch status: each moved issue's line at
	// backlog, as the daemon took the move (its issue done, a task it ran left), ACME-23's and
	// ACME-25's at backlog, ACME-28's at icebox, ACME-16's, ACME-19's and ACME-20's as done, and
	// the lines of ACME-18 and ACME-31, which the daemon never recorded, as in the first stage.
	fourthList := listed(
		both("ACME-1", "left", "step 1", "done", "backlog", 1, "1", 1, []string{"ACME-1"}, ""),
		both("ACME-12", "waiting", "none", "done", "backlog", 0, "1", 14, []string{"ACME-12"}, "owner"),
		both("ACME-13", "waiting", "none", "done", "backlog", 0, "1", 15, []string{"ACME-13"}, "default"),
		both("ACME-14", "left", "step 1", "done", "backlog", 1, "1", 16, []string{"ACME-14"}, "default"),
		both("ACME-15", "left", "none", "done", "backlog", 1, "1", 18, []string{"ACME-22", "ACME-15"}, ""),
		both("ACME-16", "done", "none", "done", "done", 1, "1", 19, []string{"ACME-16"}, ""),
		both("ACME-17", "done", "none", "done", "backlog", 1, "2", 20, []string{"ACME-17"}, ""),
		both("ACME-18", "waiting", "none", "not recorded", "", 0, "", 21, []string{"ACME-18"}, ""),
		both("ACME-19", "done", "none", "done", "done", 1, "1", 22, []string{"ACME-19"}, ""),
		[]string{listLine("ACME-2", "a", "left", "none", "done", "backlog", "1", "implementer:owner, the key owner on a role but acceptance", 1, "1", 2, []string{"ACME-2"}, "", t)},
		[]string{listLine("ACME-20", "a", "done", "none", "done", "done", "2", "reviewer:owner, the key owner on a role but acceptance", 1, "1", 23, []string{"ACME-20"}, "", t)},
		both("ACME-23", "waiting", "none", "admitted", "backlog", 0, "1", 25, []string{"ACME-23"}, ""),
		both("ACME-24", "left", "none", "done", "backlog", 1, "1", 26, []string{"ACME-24"}, ""),
		both("ACME-25", "waiting", "none", "admitted", "backlog", 1, "1", 27, []string{"ACME-25"}, ""),
		both("ACME-27", "left", "none", "done", "backlog", 1, "1", 28, []string{"ACME-27"}, ""),
		both("ACME-28", "waiting", "none", "admitted", "icebox", 1, "1", 29, []string{"ACME-28"}, ""),
		[]string{listLine("ACME-3", "a", "left", "step 2", "done", "backlog", "3", "acceptance with no key", 1, "1", 3, []string{"ACME-3"}, "", t)},
		both("ACME-31", "waiting", "none", "not recorded", "", 0, "", 30, []string{"ACME-31"}, ""),
		defaults("ACME-5", "left", "step 1", "done", "backlog", 5),
		both("ACME-7", "waiting", "none", "done", "backlog", 0, "2", 7, []string{"ACME-7"}, ""),
		both("ACME-8", "waiting", "none", "done", "backlog", 1, "2", 9, []string{"ACME-8"}, ""),
		[]string{listLine("ACME-9", "a", "left", "none", "done", "backlog", "3", "acceptance:x, a key on acceptance but owner", 1, "1", 11, []string{"ACME-9"}, "", t)},
		[]string{listLine("ACME-10", "a", "left", "none", "done", "backlog", "2", "coder of the type implementation after the step implementer", 1, "1", 12, []string{"ACME-10"}, "", t)},
		defaults("ACME-11", "left", "step 1", "done", "backlog", 13),
	)
	slices.Sort(fourthList)
	assertLines(t, "the list of the fourth stage", r.list(), fourthList)

	// Seven runs of the fourth stage's state, the intake not drained in one way alone in each: the
	// check selects every listed line by intake_pending alone, until the intake drains again.
	var everyLine []string
	for _, line := range r.listed() {
		everyLine = append(everyLine, checkLine(line.issue, fmt.Sprint(line.generation), line.task, line.step, line.reason, "intake_pending"))
	}
	slices.Sort(everyLine)
	for _, run := range []struct {
		name    string
		undrain func(in *refusedIntake)
		redrain func(in *refusedIntake)
	}{
		{"a status event of a moved issue committed in Dispatch and not yet published",
			func(*refusedIntake) {
				r.exec(`insert into dispatch_fake.events (issue_key, payload) values ('ACME-1', '{"type": "issue.updated"}')`)
			},
			func(*refusedIntake) { r.exec(`update dispatch_fake.events set published_at = now()`) }},
		{"one message not taken",
			func(in *refusedIntake) { in.publish(t, "ACME-1", "issue.updated"); in.waitCounts(t, 1, 0) },
			func(in *refusedIntake) { in.take(t, true); in.waitCounts(t, 0, 0) }},
		{"one message taken and not acknowledged",
			func(in *refusedIntake) {
				in.publish(t, "ACME-1", "issue.updated")
				in.take(t, false)
				in.waitCounts(t, 0, 1)
			},
			func(in *refusedIntake) { in.fake.uncounted = false; *in = *r.newIntake(js) }},
		{"one open give-up of the project",
			func(*refusedIntake) {
				r.exec(`insert into intake_failures (project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at,
					deliveries, given_up_at, give_up_reason) values ('ACME', $1, 'notifications.dispatch.issue.ACME-1.issue.updated', 1, now(),
					'{}', now(), now(), 5, now(), 'bound')`, dispatchConsumer)
			},
			func(*refusedIntake) { r.exec(`update intake_failures set closed_at = now(), closed_how = 'applied'`) }},
		{"a status event of the unlabelled child ACME-18 stored after the consumer's delivered sequence, with all four counts 0",
			func(in *refusedIntake) {
				in.publish(t, "ACME-18", "issue.updated")
				in.waitCounts(t, 1, 0)
				in.fake.uncounted = true
			},
			func(in *refusedIntake) { in.fake.uncounted = false; in.take(t, true); in.waitCounts(t, 0, 0) }},
		{"a store read that fails",
			func(in *refusedIntake) { in.fake.failStore = true },
			func(in *refusedIntake) { in.fake.failStore = false }},
		{"an unpublished version of the project's merge-hold document as the only pending event",
			func(*refusedIntake) {
				r.exec(`insert into dispatch_fake.artifacts (id, project_key, slug) values ('00000000-0000-0000-0000-000000000001', 'ACME', 'merge-holds-md')`)
				r.exec(`insert into dispatch_fake.events (artifact_id, project_key, payload)
					values ('00000000-0000-0000-0000-000000000001', 'ACME', '{"type": "artifact.version"}')`)
			},
			func(*refusedIntake) { r.exec(`update dispatch_fake.events set published_at = now()`) }},
	} {
		run.undrain(inIntake)
		pending := r.drainRead(inIntake)
		assertLines(t, "the check of the fourth stage with "+run.name+fmt.Sprintf(" (%+v)", pending), sortedCheck(fourthReads, pending), everyLine)
		run.redrain(inIntake)
		assertLines(t, "the check of the fourth stage once the intake drained after "+run.name, sortedCheck(fourthReads, r.drainRead(inIntake)), nil)
	}

	// A database of ACME on which the list gives no line, with the close of an issue of
	// implementer:x reviewer implementer:y pending in its intake, whose retro the close owes to y:
	// the check selects a line of its own by intake_pending alone, until the intake drains.
	empty := newRefusedRig(t)
	empty.issue(issueFixture{key: "ACME-40", recorded: true, at: phase.Reviewing, status: workflow.PhaseStatus(phase.Reviewing), generation: 1, label: true})
	empty.plan(planFixture{issue: "ACME-40", generation: 1, version: 1, source: owner, steps: "implementer:x reviewer implementer:y",
		state: record.TaskRunning, place: atStep(2), givers: []string{"ACME-40"}, minute: 40})
	if lines := empty.list(); len(lines) != 0 {
		t.Fatalf("the list of the database with no refused task gives:\n%s", strings.Join(lines, "\n"))
	}
	emptyIntake := empty.newIntake(js)
	emptyIntake.publish(t, "ACME-40", "issue.updated")
	emptyIntake.waitCounts(t, 1, 0)
	assertLines(t, "the check over a list with no line while a close is pending", empty.check("[]", empty.drainRead(emptyIntake)),
		[]string{checkLine("", "", "", "", "", "intake_pending")})
	emptyIntake.take(t, true)
	emptyIntake.waitCounts(t, 0, 0)
	assertLines(t, "the check over a list with no line once the intake drained", empty.check("[]", empty.drainRead(emptyIntake)), nil)
}
