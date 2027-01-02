package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/apifixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testgolden"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const stateEventsGoldenName = "state-events.json"

type stateEventsGolden struct {
	Steps []stateEventsStep `json:"steps"`
}

type stateEventsStep struct {
	Name     string             `json:"name"`
	Messages []listenerEnvelope `json:"messages"`
	State    json.RawMessage    `json:"state"`
}

var stateGoldenStart = time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC)

const stateGoldenSchemaVersion = 20261126163320

const stateGoldenStateID = "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"

const stateGoldenSettingsFile = `project: LEGION
state_dir: /var/lib/legion
admission_cap: 1
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
dispatch_token_broker: true
envoy_url: http://envoy-listener.internal.example:9020
nats_urls: [nats://nats.internal.example:4222]
projects:
  LEGION: {}
github_apps:
  implement:
    app_id: "1001"
    token_command: /usr/local/bin/app-token implement
  review:
    app_id: "1002"
    token_command: /usr/local/bin/app-token review
`

type stateGoldenRig struct {
	*stateRig
	scoped    projectRecords
	claims    *store.Store
	workflow  *workflowRuntime
	cfg       config.Config
	now       time.Time
	windows   []stateGoldenWindow
	moved     map[time.Time]time.Time
	published int
	seq       int64
}

type stateGoldenWindow struct {
	live, fixed time.Time
}

func newStateGoldenRig(t *testing.T) *stateGoldenRig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(stateGoldenSettingsFile), 0o600); err != nil {
		t.Fatalf("write legion.yaml: %v", err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load legion.yaml: %v", err)
	}
	r := &stateGoldenRig{stateRig: newStateRig(t), cfg: cfg, now: stateGoldenStart}
	r.scoped = projectRecords{Store: r.records, project: cfg.Project}
	r.claims = r.serveState(t, source{runtime: cfg.Runtime.Name, admissionCap: cfg.AdmissionCap, startedAt: stateGoldenStart,
		gatedSteps: cfg.Gates.Steps(), experiments: cfg.ExperimentsDeclared(), settings: api.SettingsOf(cfg), stateRun: stateTestRun})
	r.pool, r.runner.pool = r.claims.Pool(), r.claims.Pool()
	r.workflow = &workflowRuntime{pool: r.pool, records: r.scoped, recordStore: r.records,
		projectID: "legion", dispatchProject: cfg.Project, now: func() time.Time { return r.now }, log: quietLogger()}
	r.workflow.selectedClaims = installSelectedClaimPublication(r.claims, r.workflow.dispatchProject, r.workflow.projectID, r.workflow.clockNow, r.workflow)
	publishRecordStates(r.workflow, stateTestRun)
	return r
}

func (r *stateGoldenRig) begin(t *testing.T, at time.Time) {
	t.Helper()
	var live time.Time
	if err := r.pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&live); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	r.now = at
	r.windows = append(r.windows, stateGoldenWindow{live: live, fixed: at})
}

func (r *stateGoldenRig) stamped(t *testing.T, live time.Time) time.Time {
	t.Helper()
	for i := len(r.windows) - 1; i >= 0; i-- {
		if !live.Before(r.windows[i].live) {
			return r.windows[i].fixed
		}
	}
	t.Fatalf("the database stamped %s, before the seed began at %s", live, r.windows[0].live)
	return time.Time{}
}

func (r *stateGoldenRig) fixedKey(t *testing.T, key string) string {
	t.Helper()
	id, createdAt, _, ok := record.ParseOutboxKey(key)
	if !ok || createdAt.IsZero() {
		t.Fatalf("a state message went out under %q, which names no row and its created_at", key)
	}
	return record.OutboxPublishKey(id, r.stamped(t, createdAt))
}

func (r *stateGoldenRig) onFixedClock(t *testing.T, at *time.Time) *time.Time {
	t.Helper()
	if at == nil {
		return nil
	}
	for _, window := range r.windows {
		if at.Equal(window.fixed) {
			return at
		}
	}
	fixed := r.stamped(t, *at)
	return &fixed
}

// taskMoved gives the fixed time of a task's last move. A seeded run's start is the wall clock a
// few minutes before its step (recordtest's SeedAt), not a time the database stamped in a window, so
// each live time takes the fixed time of the step whose state first shows it, and keeps it after.
func (r *stateGoldenRig) taskMoved(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	if r.moved == nil {
		r.moved = make(map[time.Time]time.Time)
	}
	fixed, seen := r.moved[at.UTC()]
	if !seen {
		fixed = r.now
		r.moved[at.UTC()] = fixed
	}
	return &fixed
}

func (r *stateGoldenRig) pass(t *testing.T, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := write(ctx, tx); err != nil {
			return err
		}
		slots, err := r.scoped.Slots(ctx, tx)
		if err != nil {
			return err
		}
		judged, err := blockers.JudgeAdmission(ctx, tx, r.scoped, r.cfg.Project, r.cfg.Gates.Steps(), slots, r.cfg.AdmissionCap, r.now)
		if err != nil {
			return err
		}
		_, err = r.scoped.QueueAdmissionBlock(ctx, tx, r.cfg.Project, judged.Block)
		return err
	}); err != nil {
		t.Fatalf("commit the pass: %v", err)
	}
}

func (r *stateGoldenRig) architect(t *testing.T, issue string, state supervise.ClaimState, session string) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the token of %s's architect: %v", issue, err)
	}
	return supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect, Generation: 1,
		State: state, Session: session}
}

func stateGoldenID(of string, firstSeq int64) string {
	sum := sha256.Sum256([]byte(of + ":" + strconv.FormatInt(firstSeq, 10)))
	return hex.EncodeToString(sum[:16])
}

func (r *stateGoldenRig) record(t *testing.T, name string) stateEventsStep {
	t.Helper()
	r.drain(t)
	published := r.publisher.publishes()[r.published:]
	r.published += len(published)
	if len(published) == 0 {
		t.Fatalf("step %q published no state message", name)
	}
	var storeID string
	if err := r.pool.QueryRow(context.Background(), `select store_id::text from state_publication where project = $1`, r.cfg.Project).Scan(&storeID); err != nil {
		t.Fatalf("read the store id of %s: %v", r.cfg.Project, err)
	}
	step := stateEventsStep{Name: name, Messages: make([]listenerEnvelope, 0, len(published))}
	var commits []string
	for _, publish := range published {
		message, ok := publish.payload.(stateevent.Message)
		if !ok {
			t.Fatalf("step %q published a %T, want a state message", name, publish.payload)
		}
		if message.FirstSeq != r.seq+1 {
			t.Fatalf("step %q published %d-%d after sequence %d: the sequence runs on with no gap", name, message.FirstSeq, message.Seq, r.seq)
		}
		if message.StateID != storeID {
			t.Fatalf("step %q published %d-%d under stateId %q, want the store's one id %q", name, message.FirstSeq, message.Seq, message.StateID, storeID)
		}
		r.seq = message.Seq
		if len(commits) == 0 || commits[len(commits)-1] != message.At {
			commits = append(commits, message.At)
		}
		at := r.now.Add(time.Duration(len(commits)) * time.Millisecond)
		message.At, message.StateID = at.Format(stateAtLayout), stateGoldenStateID
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatalf("encode the state message as the listener's publisher does: %v", err)
		}
		decodeState(t, publish.topic, publish.message, publish.key, encoded)
		step.Messages = append(step.Messages, listenerEnvelope{
			EventID: stateGoldenID("event", message.FirstSeq), Source: "agent", SourceEventID: stateGoldenID("source event", message.FirstSeq),
			Topic: publish.topic, DedupeKey: r.fixedKey(t, publish.key), IssuedAt: at.UnixMilli(), PayloadSummary: publish.message,
			Payload: string(encoded), TraceID: stateGoldenID("trace", message.FirstSeq),
		})
	}
	read := r.now.Add(time.Duration(len(commits)+1) * time.Millisecond)

	body := r.getState(t)
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	if again, err := json.Marshal(state); err != nil || !reflect.DeepEqual(withoutNullMembers(t, again), withoutNullMembers(t, body)) {
		t.Fatalf("the state does not encode again as served (%v):\n got: %s\nwant: %s", err, again, body)
	}
	if state.Daemon.StateSeq == nil || *state.Daemon.StateSeq != r.seq {
		t.Fatalf("after step %q the state serves daemon.stateSeq %v, want %d, the last sequence the step published", name, state.Daemon.StateSeq, r.seq)
	}
	if state.Daemon.StateID != storeID {
		t.Fatalf("after step %q the state serves daemon.stateId %q, want the store's id %q, which every message carries", name, state.Daemon.StateID, storeID)
	}
	for _, publish := range published {
		if run := publish.payload.(stateevent.Message).Run; state.Daemon.StateRun != run {
			t.Fatalf("after step %q the state serves daemon.stateRun %q, want %q, the run of the messages the step published", name, state.Daemon.StateRun, run)
		}
	}
	state.Daemon.SchemaVersion, state.Daemon.StateID = stateGoldenSchemaVersion, stateGoldenStateID
	state.Contract = nil
	for key, issue := range state.Issues {
		if issue.Slot != nil {
			issue.Slot.Since = r.onFixedClock(t, issue.Slot.Since)
		}
		if issue.TreeMovedAt != nil {
			moved := r.stamped(t, *issue.TreeMovedAt)
			quiet := max(0, read.Sub(moved)).Hours()
			issue.TreeMovedAt, issue.QuietHours = &moved, &quiet
		}
		for i := range issue.Tasks {
			issue.Tasks[i].LastMovedAt = r.taskMoved(issue.Tasks[i].LastMovedAt)
		}
		state.Issues[key] = issue
	}
	if slots := state.Admission.Slots; slots != nil {
		if line := record.SlotsLine(*slots); slots.Line != line {
			t.Fatalf("after step %q the state serves the slots line %q, want %q, the sentence of the reading it serves", name, slots.Line, line)
		}
		for _, count := range []*record.StateCount{&slots.Working, &slots.Stopped, &slots.Person, &slots.Issue, &slots.Idle,
			&slots.WaitOnlyForSlot, &slots.StartedWithoutSlot} {
			count.Oldest = r.onFixedClock(t, count.Oldest)
		}
		slots.Line = record.SlotsLine(*slots)
	}
	var err error
	if step.State, err = json.Marshal(state); err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return step
}

func withoutNullMembers(t *testing.T, encoded []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return dropNullMembers(value)
}

func dropNullMembers(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, member := range value {
			if member == nil {
				delete(value, key)
				continue
			}
			value[key] = dropNullMembers(member)
		}
	case []any:
		for i, element := range value {
			value[i] = dropNullMembers(element)
		}
	}
	return value
}

func TestStateEventsGolden(t *testing.T) {
	t.Parallel()
	r := newStateGoldenRig(t)
	ctx := context.Background()
	issue := func(key string, at phase.Phase, status, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Title: key, Tree: key, Phase: at, Generation: 1, Status: status, Rank: rank, HandedOver: true}
	}
	root, shipped := issue("LEGION-1", phase.Admitted, "in_progress", "A"), issue("LEGION-3", phase.Done, "done", "C")
	architect := r.architect(t, root.Key, supervise.StateLaunching, "")

	r.begin(t, stateGoldenStart.Add(-time.Minute))
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, seeded := range []record.Issue{issue("LEGION-2", phase.Admitted, "todo", "B"), shipped} {
			if _, err := seedIssueAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
		}
		for _, mirrored := range []record.DispatchReading{
			{Key: "LEGION-2", Project: "LEGION", Seq: 1, Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{"LEGION-8"})},
			{Key: "LEGION-3", Project: "LEGION", Seq: 1, Status: record.Carry("done"), Parent: record.Carry(""), Blockers: record.Carry([]string{})},
			{Key: "LEGION-8", Project: "LEGION", Seq: 1, Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry([]string{})},
			{Key: "LEGION-9", Project: "LEGION", Seq: 1, Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry([]string{})},
		} {
			if err := records.PutDispatchIssue(ctx, tx, mirrored); err != nil {
				return err
			}
		}
		return records.PutRankState(ctx, tx, "LEGION", record.RankState{Unread: &record.RankUnread{
			Reason: "Dispatch has not answered the delivery rank read.", Since: r.now,
		}})
	})

	steps := []struct {
		name  string
		write func(t *testing.T)
	}{
		{"the daemon boots", func(t *testing.T) {
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.workflow.queueStateBoot(ctx, tx, stateTestRun, api.SettingsOf(r.cfg), stateGoldenSchemaVersion, nil)
			}); err != nil {
				t.Fatalf("queue the boot event: %v", err)
			}
			if _, err := r.claims.RecordBoot(ctx, r.cfg.Project, r.now); err != nil {
				t.Fatalf("record the boot: %v", err)
			}
		}},
		{"a root is admitted", func(t *testing.T) {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.scoped.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: root.Key, Project: "LEGION", Seq: 1,
					Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{})}); err != nil {
					return err
				}
				if err := recordtest.WriteIssue(ctx, tx, r.scoped, root); err != nil {
					return err
				}
				if err := r.scoped.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: r.now}); err != nil {
					return err
				}
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				_, err := r.scoped.OpenTreeLifecycle(ctx, tx, "legion", root.Key, treelifecycle.AuthorityWorkflow)
				return err
			})
		}},
		{"the root's architect claim is launching", func(t *testing.T) {
			admitted, err := r.claims.AdmitClaim(ctx, architect)
			if err != nil {
				t.Fatalf("admit the architect's claim: %v", err)
			}
			architect = admitted
		}},
		{"the root's architect claim is working", func(t *testing.T) {
			architect.State, architect.Session, architect.LastTurnStart = supervise.StateWorking, "ses_legion_1_architect", r.now
			if _, err := r.claims.PutClaim(ctx, architect); err != nil {
				t.Fatalf("write the architect's claim: %v", err)
			}
		}},
		{"the root's architect claim is idle", func(t *testing.T) {
			architect.State, architect.LastTurnEnd = supervise.StateIdle, r.now
			if _, err := r.claims.PutClaim(ctx, architect); err != nil {
				t.Fatalf("write the architect's claim: %v", err)
			}
		}},
		{"the root waits on a person", func(t *testing.T) {
			root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 2, At: r.now}}
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, r.scoped, root, phase.AwaitingPerson)
				return err
			})
		}},
		{"the person answers the root", func(t *testing.T) {
			answered := r.now
			root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "ask-1"
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, r.scoped, root, phase.AwaitingPerson)
				return err
			})
		}},
		{"the root's slot is released for a wait and granted again in one transaction", func(t *testing.T) {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.scoped.ReleaseSlotForWait(ctx, tx, root.Key, r.now); err != nil {
					return err
				}
				if err := r.scoped.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: r.now}); err != nil {
					return err
				}
				return r.scoped.ClearReleasedForWait(ctx, tx, root.Key)
			})
		}},
		{"the shipped root's tree is cleared", func(t *testing.T) {
			shipped.Tree = ""
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, r.scoped, shipped, phase.Done)
				return err
			})
		}},
		{"a claim is launching on an issue the daemon does not record", func(t *testing.T) {
			if _, err := r.claims.PutClaim(ctx, r.architect(t, "LEGION-7", supervise.StateLaunching, "")); err != nil {
				t.Fatalf("write the claim of LEGION-7: %v", err)
			}
		}},
		{"a blocker link moves what the waiting root is blocked by", func(t *testing.T) {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				return r.scoped.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: "LEGION-2", Project: "LEGION", Seq: 2,
					Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{"LEGION-8", "LEGION-9"})})
			})
		}},
		{"the root's architect registers its spec", func(t *testing.T) {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				return r.scoped.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec,
					ArtifactID: "artifact-legion-1-spec", LatestVersion: 1})
			})
		}},
		{"a person approves the root's spec", func(t *testing.T) {
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				return r.scoped.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec,
					ArtifactID: "artifact-legion-1-spec", LatestVersion: 1, ApprovedVersion: new(1),
					ApprovedMark: record.EventMark{Seq: 3, At: r.now}})
			})
		}},
		{"the root starts a step of a role its plan defines", func(t *testing.T) {
			root.Awaiting = nil
			r.pass(t, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: "artifact-legion-1-plan",
					Source: record.PlanSourceOwner, GivenBy: architect.Token, GivenAt: r.now}
				task := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: version.Version,
					BlockText: "Check the widget.", State: record.TaskWaiting}
				step := record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task.Task, Position: 1, Role: string(stepChecker), Type: "testing"}
				if err := r.scoped.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, []record.PlanStep{step})); err != nil {
					return err
				}
				if err := r.scoped.PutPlanRoles(ctx, tx, root.Key, root.Generation, version.Version, []record.PlanRole{{Issue: root.Key,
					Generation: root.Generation, PlanVersion: version.Version, Role: step.Role, Type: step.Type, Prompt: "# Checker"}}); err != nil {
					return err
				}
				_, err := seedIssueAt(ctx, tx, r.scoped, root, phase.Step)
				return err
			})
		}},
	}
	var golden stateEventsGolden
	for i, step := range steps {
		r.begin(t, stateGoldenStart.Add(time.Duration(i)*time.Minute))
		step.write(t)
		golden.Steps = append(golden.Steps, r.record(t, step.name))
	}

	path := apifixture.Path(stateEventsGoldenName)
	encoded := testgolden.Encode(t, path, golden)
	testgolden.Capture(t, filepath.Join("daemon-api", stateEventsGoldenName), encoded)
	testgolden.CheckText(t, path, encoded, *updateStateFixtures, "go test ./internal/daemon/ -run '^TestStateEventsGolden$' -update")
}
