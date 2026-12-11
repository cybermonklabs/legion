package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const refusedTasksExtract = "owner_steps_refused_tasks_extract.txt"
const rollBack, refusedRepo = "ACME", "acme/widgets"
const dispatchConsumer = "legion-go-" + rollBack + "-dispatch"

type refusedTasksStatements struct{ list, acts, unpublished, check string }

func readRefusedTasksStatements(t *testing.T) refusedTasksStatements {
	t.Helper()
	body := store.ExtractBlock(t, refusedTasksExtract)
	var statements []string
	for _, statement := range strings.SplitAfter(strings.TrimSpace(body), ";\n") {
		if statement = strings.TrimSpace(statement); statement != "" {
			statements = append(statements, statement)
		}
	}
	if len(statements) != 4 {
		t.Fatalf("%s has %d statements, want four", refusedTasksExtract, len(statements))
	}
	return refusedTasksStatements{statements[0], statements[1], statements[2], statements[3]}
}

type refusedRepositories struct{}

func (refusedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	return workflow.Resolution{Repo: resolved, DefaultBranch: "main", GitHubRepo: resolved}, nil
}

var givenBase = time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)

func givenAt(minute int) time.Time { return givenBase.Add(time.Duration(minute) * time.Minute) }

type issueFixture struct {
	key, parent string
	recorded    bool
	at          phase.Phase
	hold        *record.Hold
	status      string
	generation  uint64
	label       bool
}

// planFixture is one plan of issue at generation, at version. earlier, where set, is the steps of
// the version before it, written first, given a minute before it: a plan replaced before its first
// step, whose later version's agents are named over the earlier version's rows (record.NameAgents),
// as register_plan names a later version's. A later version keeps where each task of the version
// before stands (record.Store.PutPlan), so the earlier version's task is written at the state and
// the place the fixture names.
type planFixture struct {
	issue         string
	generation    uint64
	version       int
	source, steps string
	earlier       string
	state         record.TaskState
	place         record.TaskPlace
	givers        []string
	minute        int
	roles         []record.PlanRole
}

func architectOf(t *testing.T, key string) claim.Token {
	t.Helper()
	return agentOf(t, key, claim.Agent(claim.RoleArchitect))
}
func agentOf(t *testing.T, key string, name claim.Agent) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(strings.SplitN(key, "-", 2)[0])
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(project, key, name)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// storeRig is what this package's external rigs write through: the test, a store on a clone of the
// migrated database (store.MigratedStore), and the record store.
type storeRig struct {
	t       *testing.T
	st      *store.Store
	records *record.Postgres
}

func newStoreRig(t *testing.T) storeRig {
	t.Helper()
	return storeRig{t: t, st: store.MigratedStore(t), records: record.NewStore()}
}

func (r *storeRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *storeRig) write(what string, put func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.st.Pool(), put); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

type refusedRig struct {
	storeRig
	engine    *workflow.Engine
	admission *admit.Admission
	dispatch  map[string]*issueFixture
	seq       map[string]int64
	sql       refusedTasksStatements
}

func newRefusedRig(t *testing.T) *refusedRig {
	t.Helper()
	base := newStoreRig(t)
	log := slog.New(slog.DiscardHandler)
	engine := workflow.New(base.records, workflow.Config{Project: rollBack, Repositories: refusedRepositories{}, Steps: config.DesignGateRootIssues.Steps(), Clock: time.Now}, log)
	r := &refusedRig{storeRig: base, engine: engine, admission: admit.New(base.records, engine, 0, rollBack, log), dispatch: map[string]*issueFixture{}, seq: map[string]int64{}, sql: readRefusedTasksStatements(t)}
	r.exec(`create schema dispatch_fake;
		create table dispatch_fake.artifacts (id uuid primary key, issue_key text, project_key text, slug text not null);
		create table dispatch_fake.events (id bigserial primary key, issue_key text, artifact_id uuid, project_key text,
			payload jsonb not null default '{}', published_at timestamptz, next_attempt_at timestamptz)`)
	return r
}
func (r *refusedRig) issue(f issueFixture) {
	r.t.Helper()
	copied := f
	r.dispatch[f.key], r.seq[f.key] = &copied, 1
	if f.recorded {
		r.putRecord(f, r.treeOf(f.key))
	}
}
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
	issue := record.Issue{Key: f.key, Repo: refusedRepo, DefaultBranch: "main", GitHubRepo: refusedRepo, Project: strings.SplitN(f.key, "-", 2)[0], Tree: tree,
		Title: f.key, Phase: f.at, Hold: f.hold, Generation: f.generation, Status: f.status, DispatchStatus: f.status, Rank: "U", LastDispatchSeq: 1, HandedOver: f.label}
	if f.parent != "" {
		issue.Parent = &f.parent
	}
	r.write("record "+f.key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedAt(ctx, tx, r.records, issue, f.at)
		return err
	})
}
func (r *refusedRig) plan(f planFixture) {
	r.t.Helper()
	roles := plan.BuiltinRoles()
	for _, role := range f.roles {
		roles[role.Role] = plan.RoleDef{Name: role.Role, Type: role.Type}
	}
	task, block := "a", "The owner's task."
	if f.source != record.PlanSourceOwner {
		task, block = "default", "The project's default steps."
	}
	version := func(n, minute int) record.PlanVersion {
		v := record.PlanVersion{Issue: f.issue, Generation: f.generation, Version: n, Source: f.source, GivenAt: givenAt(minute)}
		if f.source == record.PlanSourceOwner {
			v.ArtifactID, v.GivenBy = "plan-"+f.issue, architectOf(r.t, f.givers[len(f.givers)-1])
		}
		return v
	}
	stepsOf := func(words string) []record.PlanStep {
		parsed, err := plan.ParseSteps(words)
		if err != nil {
			r.t.Fatal(err)
		}
		steps := make([]record.PlanStep, len(parsed))
		for i, word := range parsed {
			steps[i] = record.PlanStep{Issue: f.issue, Generation: f.generation, Task: task, Position: i + 1, Role: word.Role, Type: roles[word.Role].Type, AgentKey: word.Key}
		}
		return steps
	}
	var earlier []record.PlanStep
	if f.earlier != "" {
		earlier = record.NameAgents(nil, nil, nil, stepsOf(f.earlier))
	}
	steps := record.NameAgents(earlier, nil, nil, stepsOf(f.steps))
	t := record.PlanTask{Issue: f.issue, Generation: f.generation, Task: task, PlanVersion: f.version, BlockText: block, StepsByDefault: f.source == record.PlanSourceDefault, State: f.state, Place: f.place}
	if f.state == record.TaskStopped {
		t.StoppedReason = "its owner stopped it"
	}
	r.write("plan of "+f.issue, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.DeletePlan(ctx, tx, f.issue, f.generation); err != nil {
			return err
		}
		if earlier != nil {
			first := t
			first.PlanVersion = f.version - 1
			if err := r.records.PutPlan(ctx, tx, version(f.version-1, f.minute-1), []record.PlanTask{first}, earlier); err != nil {
				return err
			}
		}
		if err := r.records.PutPlan(ctx, tx, version(f.version, f.minute), []record.PlanTask{t}, steps); err != nil {
			return err
		}
		if len(f.roles) > 0 {
			if err := r.records.PutPlanRoles(ctx, tx, f.issue, f.generation, f.version, f.roles); err != nil {
				return err
			}
		}
		for i := len(f.givers) - 2; i >= 0; i-- {
			if _, err := r.records.AddPlanGiver(ctx, tx, f.issue, f.generation, f.version, architectOf(r.t, f.givers[i]), givenAt(f.minute+len(f.givers)-1-i)); err != nil {
				return err
			}
		}
		return nil
	})
}
func (r *refusedRig) group(key, word string) {
	r.t.Helper()
	r.write("draw "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutAssignments(ctx, tx, key, []record.Assignment{{Experiment: "how", Unit: "issue", Variant: word + "-arm", Mode: "random", DrawnAt: &givenBase, Plan: word}})
		return err
	})
}

// agent resolves the claim of key's plan agent name through the plan agents the record names.
func (r *refusedRig) agent(key, name string) claim.Token {
	r.t.Helper()
	var token claim.Token
	r.write("read agent of "+key, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("no stored plan of %s", key)
		}
		for _, steps := range stored.Steps {
			for _, step := range steps {
				if step.AgentKey == name || step.AgentKey == "" && step.Role == name {
					token = agentOf(r.t, key, step.AgentName())
					return nil
				}
			}
		}
		return fmt.Errorf("%s has no agent %s", key, name)
	})
	return token
}
func (r *refusedRig) openRetro(key string, agent claim.Token) {
	r.t.Helper()
	tree, started := r.treeOf(key), givenBase.Add(time.Hour)
	r.write("retro of "+key, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, key, 1, tree, started, true); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, key, 1, started.Add(time.Minute)); err != nil {
			return err
		}
		if err := r.records.OpenRetroAfterClose(ctx, tx, key, 1, tree, started.Add(2*time.Minute), started.Add(time.Minute+workflow.RetroAfterCloseBound), agent, 0); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		task, ok := stored.MergingTask()
		if !ok {
			return fmt.Errorf("%s has no merging task", key)
		}
		row, _ := stored.TaskOf(task)
		role := record.ReportRole(stored.Steps[task], record.TaskPlace{Kind: record.PlaceRetro})
		_, err = r.records.StartRun(ctx, tx, row.ID, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: agent, StartedAt: started.Add(time.Minute), Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: task, Kind: record.PlaceRetro, Role: string(role), Agent: string(agent), Generation: 1}
		}})
		return err
	})
}
func (r *refusedRig) reportRetro(key string, agent claim.Token) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.st.Pool(), "api", fmt.Sprintf("retro-after-close:%s:1", key), intake.RetroReport{Issue: key, Claim: agent, Generation: 1, PlanRating: record.PlanRating{Rating: 4, Reason: "The plan fit the work."}}, r.engine, r.admission)
	if err != nil || result.Refusal != nil || result.Duplicate {
		r.t.Fatalf("retro report of %s = %+v,%v", key, result, err)
	}
}

type listedLine struct {
	issue, task, state, place, at, status, step, reason string
	generation                                          int64
	own, givenAt                                        string
	givers                                              []string
	group                                               string
}

func (l listedLine) String() string {
	return fmt.Sprintf("%s %s %s %q %s %q step=%s %q gen=%d own=%s given_at=%s givers=%v group=%q", l.issue, l.task, l.state, l.place, l.at, l.status, l.step, l.reason, l.generation, l.own, l.givenAt, l.givers, l.group)
}
func project(statement string) string { return strings.ReplaceAll(statement, "<PROJECT>", rollBack) }
func deref[T any](v *T) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(*v)
}
func (r *refusedRig) listed() []listedLine {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), project(r.sql.list))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var lines []listedLine
	for rows.Next() {
		var l listedLine
		var step *int32
		var own *int64
		var given time.Time
		var by string
		var earlier []string
		if err := rows.Scan(&l.issue, &l.task, &l.state, &l.place, &l.at, &l.status, &step, &l.reason, &l.generation, &own, &given, &by, &earlier, &l.group); err != nil {
			r.t.Fatal(err)
		}
		l.step, l.own, l.givenAt = deref(step), deref(own), given.UTC().Format(time.RFC3339)
		l.givers = []string{}
		if by != "" {
			l.givers = append(l.givers, by)
		}
		l.givers = append(l.givers, earlier...)
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return lines
}
func (r *refusedRig) list() []string {
	r.t.Helper()
	var lines []string
	for _, line := range r.listed() {
		lines = append(lines, line.String())
	}
	slices.Sort(lines)
	return lines
}

type dispatchRead struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Label  bool   `json:"label"`
	Parent string `json:"parent"`
}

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
	reads := []dispatchRead{}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		f := r.dispatch[key]
		reads = append(reads, dispatchRead{key, f.status, f.label, f.parent})
	}
	encoded, err := json.Marshal(reads)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(encoded)
}

type intakePending struct {
	Unpublished   int    `json:"unpublished"`
	NumPending    int    `json:"num_pending"`
	NumAckPending int    `json:"num_ack_pending"`
	GiveUps       int    `json:"give_ups"`
	Store         string `json:"store"`
}
type act struct{ issue, act string }

func (r *refusedRig) acts(reads string) []act {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), strings.ReplaceAll(project(r.sql.acts), "<DISPATCH_READS>", reads))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var acts []act
	for rows.Next() {
		var seq int64
		var a act
		if err := rows.Scan(&seq, &a.issue, &a.act); err != nil {
			r.t.Fatal(err)
		}
		if seq != int64(len(acts)+1) {
			r.t.Fatalf("act %+v is at %d", a, seq)
		}
		acts = append(acts, a)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return acts
}
func checkLine(issue, generation, task, step, reason string, selected ...string) string {
	return fmt.Sprintf("%s gen=%s %s step=%s %q selected_by=%v", issue, generation, task, step, reason, selected)
}
func (r *refusedRig) check(reads string, pending intakePending) []string {
	r.t.Helper()
	encoded, err := json.Marshal(pending)
	if err != nil {
		r.t.Fatal(err)
	}
	statement := strings.ReplaceAll(strings.ReplaceAll(project(r.sql.check), "<DISPATCH_READS>", reads), "<INTAKE_PENDING>", string(encoded))
	rows, err := r.st.Pool().Query(r.t.Context(), statement)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var issue, task, reason *string
		var generation *int64
		var step *int32
		var selected []string
		if err := rows.Scan(&issue, &generation, &task, &step, &reason, &selected); err != nil {
			r.t.Fatal(err)
		}
		lines = append(lines, checkLine(deref(issue), deref(generation), deref(task), deref(step), deref(reason), selected...))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return lines
}
func (r *refusedRig) unpublished() int {
	r.t.Helper()
	var count int
	r.write("unpublished count", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local search_path to dispatch_fake"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, project(r.sql.unpublished)).Scan(&count)
	})
	return count
}
func (r *refusedRig) giveUps() int {
	r.t.Helper()
	open := 0
	r.write("give ups", func(ctx context.Context, tx pgx.Tx) error {
		state, err := r.records.OpenIntakeGiveUps(ctx, tx, rollBack, 0)
		for _, consumer := range state.Consumers {
			open += consumer.Open
		}
		return err
	})
	return open
}
func parked(status string) bool {
	return slices.Contains([]string{"triage", "backlog", "icebox", "done"}, status)
}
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
	fact := intake.DispatchIssue{Key: key, Seq: r.seq[key], Type: "issue.updated", Status: status, Title: key, Parent: f.parent, Rank: "U", HandedOver: f.label,
		PersonActor: "operator", ResolvedRepo: refusedRepo, RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse(refusedRepo), DefaultBranch: "main"}}
	if result, err := intake.ApplyFact(r.t.Context(), r.st.Pool(), "dispatch", fmt.Sprintf("%s-%d", key, r.seq[key]), fact, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("status write = %+v,%v", result.Refusal, err)
	}
	return true
}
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
			r.t.Fatalf("unknown act %q", a.act)
		}
	}
	return refused
}
func assertLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\ngot %v\nwant %v", what, got, want)
	}
}

type drainFake struct{ uncounted, failStore bool }
type drainJetStream struct {
	jetstream.JetStream
	fake *drainFake
}

func (j drainJetStream) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := j.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return drainStream{stream, j.fake}, nil
}

type drainStream struct {
	jetstream.Stream
	fake *drainFake
}

func (s drainStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	consumer, err := s.Stream.Consumer(ctx, name)
	if err != nil {
		return nil, err
	}
	return drainConsumer{consumer, s.fake}, nil
}
func (s drainStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.fake.failStore {
		return nil, errors.New("the stored-message get was not answered within its bound")
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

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

type refusedIntake struct {
	consumers *intake.Consumers
	js        jetstream.JetStream
	fake      *drainFake
	feed      *dispatchtest.Feed
	rig       *refusedRig
	nextEvent int64
}

func (r *refusedRig) newIntake(js jetstream.JetStream) *refusedIntake {
	r.t.Helper()
	ctx := r.t.Context()
	if err := js.DeleteStream(ctx, "ENVOY_NOTIFICATIONS"); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		r.t.Fatal(err)
	}
	testnats.CreateStream(r.t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	fake := &drainFake{}
	feed := &dispatchtest.Feed{}
	consumers, err := intake.OpenConsumers(ctx, drainJetStream{js, fake}, r.st.Pool(), intake.ConsumerSpec{
		Project: rollBack, Repositories: []ghrepo.Repository{ghrepo.MustParse(refusedRepo)}, AckWait: time.Hour,
		Logger: slog.New(slog.DiscardHandler), ReadDispatchEvent: feed.Read,
		// This drain fixture publishes issue events only. An unexpected project read must fail.
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(r.t, "the refused-task drain fixture"),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return &refusedIntake{consumers: consumers, js: js, fake: fake, feed: feed, rig: r}
}
func (in *refusedIntake) publish(t *testing.T, key, kind string) {
	t.Helper()
	in.nextEvent++
	id := in.nextEvent
	issue := in.rig.dispatch[key]
	if issue == nil {
		t.Fatalf("the Dispatch fixture holds no issue %s", key)
	}
	labels := []string{}
	if issue.label {
		labels = append(labels, dispatch.LegionLabel)
	}
	event, err := json.Marshal(map[string]any{
		"id": id, "issue_key": key, "project": rollBack, "seq": in.rig.seq[key] + 1, "type": kind,
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true,
		"created_at": givenBase.Format(time.RFC3339),
		"payload": map[string]any{"key": key, "status": issue.status, "title": key, "parent": issue.parent,
			"rank": "U", "labels": labels, "blocked_by": []string{}, "resolved_repo": refusedRepo, "claim": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The read-back source stores the event before its delivery, as Dispatch does.
	in.feed.Store(key, id, event)
	subject, eventID := "notifications.dispatch.issue."+key+"."+kind, fmt.Sprintf("dispatch-%d", id)
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": eventID, "topic": subject,
		"dedupe_key": eventID, "issued_at": givenBase.UnixMilli(), "payload_summary": kind + " on " + key,
		"payload": string(event), "trace_id": eventID + "-trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.js.Publish(t.Context(), subject, envelope); err != nil {
		t.Fatal(err)
	}
}
func (in *refusedIntake) counts(t *testing.T) (int, int) {
	t.Helper()
	stream, err := (drainJetStream{in.js, in.fake}).Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(t.Context(), dispatchConsumer)
	if err != nil {
		t.Fatal(err)
	}
	info := consumer.CachedInfo()
	return int(info.NumPending), int(info.NumAckPending)
}

// waitCounts waits, at the module's pace (testwait.Eventually), until the Dispatch consumer holds
// pending messages and ackPending unacknowledged ones.
func (in *refusedIntake) waitCounts(t *testing.T, pending, ackPending int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the Dispatch consumer's pending %d and ack-pending %d", pending, ackPending), func() bool {
		got, ack := in.counts(t)
		return got == pending && ack == ackPending
	})
}
func (in *refusedIntake) take(t *testing.T, ack bool) {
	t.Helper()
	stream, err := in.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(t.Context(), dispatchConsumer)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for message := range batch.Messages() {
		if ack {
			if err := message.DoubleAck(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
}
func (r *refusedRig) drainRead(in *refusedIntake) intakePending {
	r.t.Helper()
	pending := intakePending{Unpublished: r.unpublished(), GiveUps: r.giveUps(), Store: "none"}
	pending.NumPending, pending.NumAckPending = in.counts(r.t)
	if pending.NumPending == 0 && pending.NumAckPending == 0 {
		position, err := in.consumers.ReconcilePosition(r.t.Context())
		if err != nil {
			r.t.Fatal(err)
		}
		if !position.Idle {
			pending.Store = "message"
		}
	}
	return pending
}
