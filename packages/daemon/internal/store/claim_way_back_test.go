package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// planStepAgentMigrationFile is the migration whose header carries the way back of the release that
// names each step's agent: the file of planStepAgentVersion.
var planStepAgentMigrationFile = strconv.Itoa(planStepAgentVersion) + "_plan_step_agent.up.sql"

// headerWayBackOf is the transaction the header of the embedded migration file carries between its
// psql heredoc and the heredoc's terminator, with the comment marker and the opener's indent taken
// off each line: what an operator runs at the rollback. It fails the test where the header holds
// no such block, so the test never runs an empty way back and calls it clean.
func headerWayBackOf(t *testing.T, file string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	header := ""
	for _, migration := range all {
		if migration.Name == file {
			header = migration.SQL
		}
	}
	if header == "" {
		t.Fatalf("the embedded migrations hold no %s", file)
	}
	const opener, terminator = "psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 <<'SQL'", "SQL"
	var lines []string
	indent, open := "", false
	for _, line := range strings.Split(header, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		if !open {
			if strings.TrimSpace(comment) == opener {
				indent, open = comment[:len(comment)-len(strings.TrimLeft(comment, " "))], true
			}
			continue
		}
		text := strings.TrimPrefix(comment, indent)
		if text == terminator {
			return strings.Join(lines, "\n") + "\n"
		}
		lines = append(lines, text)
	}
	t.Fatalf("the header of %s carries no way back between %q and %q", file, opener, terminator)
	return ""
}

// addedFields are the fields this release added to the outbox payloads the release before decodes:
// the claim a row acts on (record.SuperviseRequest.Claim and its kin), the pod whose refusal queued
// a start (record.SuperviseRequest.RefusedPod), the session a start leaves
// (record.SuperviseRequest.LeaveSession) and the mark of a merge-forward review whose reviewer's
// agent works the step of the worker it would tell (record.MergeForwardMessage.OneAgent).
var addedFields = []string{"Claim", "RefusedPod", "LeaveSession", "OneAgent"}

// decodeAsTheReleaseBefore decodes payload as the release before this one decodes a row of its
// kind: strictly (record.DecodeOutboxPayload's DisallowUnknownFields), into the payload's type as
// it stood then, which is shape's type without the fields this release added to it (addedFields).
func decodeAsTheReleaseBefore(payload []byte, shape any) error {
	return decodeWithout(payload, shape, addedFields)
}

// decodeWithout decodes payload strictly (record.DecodeOutboxPayload's DisallowUnknownFields) into
// shape's type without the fields added: the type as a release before the one that added them
// decodes it.
func decodeWithout(payload []byte, shape any, added []string) error {
	of := reflect.TypeOf(shape)
	var fields []reflect.StructField
	for i := range of.NumField() {
		if field := of.Field(i); !slices.Contains(added, field.Name) {
			fields = append(fields, field)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decoder.Decode(reflect.New(reflect.StructOf(fields)).Interface())
}

// payloadAfterTheWayBack queues a row of kind with payload, runs the way back the migration's
// header gives on st (headerWayBackOf) and returns the row's payload as the way back left it.
func payloadAfterTheWayBack(t *testing.T, st *Store, kind, payload string) []byte {
	t.Helper()
	ctx := context.Background()
	var id int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, kind, payload).Scan(&id); err != nil {
		t.Fatalf("queue the %s row: %v", kind, err)
	}

	if _, err := st.Pool().Exec(ctx, headerWayBackOf(t, planStepAgentMigrationFile), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back as one transaction: %v", err)
	}

	var after []byte
	if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&after); err != nil {
		t.Fatalf("read the %s row after the way back: %v", kind, err)
	}
	return after
}

// keptAllBut fails the test unless payload, what the way back left of a row queued with queued,
// holds every key of queued but key, each with the value it was queued with. what names the row in
// the failure.
func keptAllBut(t *testing.T, what, queued string, payload []byte, key string) {
	t.Helper()
	var before, after map[string]any
	if err := json.Unmarshal([]byte(queued), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &after); err != nil {
		t.Fatal(err)
	}
	delete(before, key)
	if !maps.EqualFunc(before, after, func(a, b any) bool { return reflect.DeepEqual(a, b) }) {
		t.Fatalf("%s after the way back = %v, want %v: %s taken off and every other key kept", what, after, before, key)
	}
}

// A row this release queues can name the claim it acts on: a supervise request, a release's
// workspace save, an update round's ask, a hook's prompt, a merge forward's message, the message
// that tells a worker the admission pass stopped that its phase ended, and a provider-errors
// controller notice. The release before knows no such key
// and decodes a payload strictly, so such a row left in place at a rollback fails its decode at
// every attempt. The way back the migration's header
// gives takes the key off each queued row of those kinds and leaves every other key as it was, and
// the release before then decodes the row; this release still decodes it after the roll forward,
// with no claim named.
func TestTheWayBackTakesTheClaimOffEachRowTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const keyed = `"claim":"legion-legion-legion-208-implementer"`
	rows := []struct {
		kind, payload string
		shape         any
	}{
		{kind: "supervise", shape: record.SuperviseRequest{},
			payload: `{"op":"start","tree":"LEGION-208","role":"tester",` + keyed + `,"generation":1,"phase":"testing","entry":2,"task":"Test it."}`},
		{kind: "issue_bundle", shape: record.IssueWorkspaceCheck{},
			payload: `{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"tester",` + keyed + `}`},
		{kind: "update_ask", shape: record.UpdateAsk{},
			payload: `{"role":"tester",` + keyed + `,"round":"pod:9d3f0c7a","pod":"9d3f0c7a","text":"Push your work."}`},
		{kind: "hook_prompt", shape: record.HookPrompt{},
			payload: `{"hook":"back-to-implementing","role":"implementer",` + keyed + `,"from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the thread."}`},
		{kind: "merge_forward", shape: record.MergeForwardMessage{},
			payload: `{"role":"implementer",` + keyed + `,"step":"ask","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"required-check-not-green"}`},
		{kind: "phase_ended", shape: record.PhaseEnded{},
			payload: `{"role":"implementer",` + keyed + `,"from":"implementing","to":"awaiting_children","reason":"LEGION-209 is open"}`},
		{kind: "controller_notice", shape: record.ControllerNotice{},
			payload: `{"kind":"provider-errors","role":"tester",` + keyed + `,"reason":"6 turns in a row ended in a provider error"}`},
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		if err := decodeAsTheReleaseBefore([]byte(row.payload), row.shape); err == nil || !strings.Contains(err.Error(), `unknown field "claim"`) {
			t.Fatalf("the release before decoding a %s row that names its claim = %v, want the strict decode's refusal of the key", row.kind, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, row.kind, row.payload).Scan(&ids[i]); err != nil {
			t.Fatalf("queue the %s row: %v", row.kind, err)
		}
	}

	if _, err := st.Pool().Exec(ctx, headerWayBackOf(t, planStepAgentMigrationFile), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back as one transaction: %v", err)
	}

	for i, row := range rows {
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[i]).Scan(&payload); err != nil {
			t.Fatalf("read the %s row after the way back: %v", row.kind, err)
		}
		if err := decodeAsTheReleaseBefore(payload, row.shape); err != nil {
			t.Fatalf("the release before decoding the %s row after the way back = %v, want it decoded: %s", row.kind, err, payload)
		}
		keptAllBut(t, "the "+row.kind+" row", row.payload, payload, "claim")
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: ids[i], Kind: record.OutboxKind(row.kind), Payload: payload})
		if err != nil {
			t.Fatalf("this release decoding the %s row after the way back: %v", row.kind, err)
		}
		if named := reflect.ValueOf(decoded).FieldByName("Claim").String(); named != "" {
			t.Fatalf("this release reads the %s row after the way back as naming %q, want no claim", row.kind, named)
		}
	}
}

// A start a refused launch queues names the pod whose refusal queued it
// (record.SuperviseRequest.RefusedPod), and a start of a step whose agent took a name a key held
// names the session to leave (record.SuperviseRequest.LeaveSession): keys the release before does
// not know and decodes strictly, so such a start left queued at a rollback would fail its decode at
// every attempt. The way back the migration's header gives takes each key off each queued supervise
// row, as it takes `claim`, and keeps every other key: the release before then decodes the row, and
// this release still decodes it after the roll forward, naming neither.
func TestTheWayBackTakesTheRefusedPodAndTheSessionToLeaveOffAQueuedStart(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"refusedPod", "leaveSession"} {
		t.Run(key, func(t *testing.T) {
			ctx := context.Background()
			st := emptyStore(t)
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			queued := `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"` + key + `":"7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11"}`
			if err := decodeAsTheReleaseBefore([]byte(queued), record.SuperviseRequest{}); err == nil || !strings.Contains(err.Error(), `unknown field "`+key+`"`) {
				t.Fatalf("the release before decoding a start that names %s = %v, want the strict decode's refusal of the key", key, err)
			}

			payload := payloadAfterTheWayBack(t, st, "supervise", queued)
			if err := decodeAsTheReleaseBefore(payload, record.SuperviseRequest{}); err != nil {
				t.Fatalf("the release before decoding the start after the way back = %v, want it decoded: %s", err, payload)
			}
			keptAllBut(t, "the start", queued, payload, key)
			decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Payload: payload})
			if err != nil {
				t.Fatalf("this release decoding the start after the way back: %v", err)
			}
			if start, ok := decoded.(record.SuperviseRequest); !ok || start.RefusedPod != "" || start.LeaveSession != "" {
				t.Fatalf("this release reads the start after the way back as %+v, want a start naming neither key", decoded)
			}
		})
	}
}

// A merge-forward review whose reviewer's agent works the step of the worker the review would tell
// is marked so (record.MergeForwardMessage.OneAgent), and tells the architect alone: a key the
// release before does not know and decodes strictly, so such a review left queued at a rollback
// would fail its decode at every attempt. The way back the migration's header gives takes the key
// off each queued merge-forward row, as it takes `claim`, and keeps every other key: the release
// before then decodes the review, and this release still decodes it after the roll forward, as a
// review that tells the worker of its phase beside the architect.
func TestTheWayBackTakesTheOneAgentMarkOffAQueuedReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	queued := `{"role":"reviewer","step":"review","head":"c0de","landed":"d00d","base":"main","phase":"testing","pullRequest":42,"oneAgent":true}`
	if err := decodeAsTheReleaseBefore([]byte(queued), record.MergeForwardMessage{}); err == nil || !strings.Contains(err.Error(), `unknown field "oneAgent"`) {
		t.Fatalf("the release before decoding a review that names oneAgent = %v, want the strict decode's refusal of the key", err)
	}

	payload := payloadAfterTheWayBack(t, st, "merge_forward", queued)
	if err := decodeAsTheReleaseBefore(payload, record.MergeForwardMessage{}); err != nil {
		t.Fatalf("the release before decoding the review after the way back = %v, want it decoded: %s", err, payload)
	}
	keptAllBut(t, "the review", queued, payload, "oneAgent")
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindMergeForward, Payload: payload})
	if err != nil {
		t.Fatalf("this release decoding the review after the way back: %v", err)
	}
	if review, ok := decoded.(record.MergeForwardMessage); !ok || review.OneAgent || review.Tells() != claim.RoleTester {
		t.Fatalf("this release reads the review after the way back as %+v, want a review that tells the tester beside the architect", decoded)
	}
}

// A retro after a close is its agent's: the claim of the retro's place on the run's walk
// (workflow's retroAgent), the agent of the task's last implementation step, which can be a key's
// agent whose token ends in another name than the implementer's. The release before runs the
// retro after a close too, and a start of the retro still queued reaches only the implementer's
// own token of its issue there, which it compares with run_retros.agent, so a retro left open with
// a key's agent and its start still queued would never start under it and would end at its bound
// with no rating. The way back the migration's header gives names each such retro by the
// implementer's own token of its issue: key a's agent named planner, a role of the deployment
// whose name holds a dash, and one whose name only ends in the implementer's, each with the close's
// start of the retro queued (a supervise start that carries the run as `retroRun`). A retro
// already the implementer's own, and an ended retro of a key's agent, keep their agent. So does an
// open retro whose start ran, which the outbox deleted once it delivered it: the key's claim holds
// the retro's task, the release before starts no other, and it takes that claim's report only
// while run_retros.agent names the claim. A queued start of the issue that carries no run, as a
// production check's look does, and a queued start of the retro of another run, leave that agent
// too.
func TestTheWayBackGivesEachOpenRetroAfterACloseToTheImplementersOwnToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const look = `{"op":"start","tree":"%[1]s","role":"tester","generation":1,"checkLook":1,"checkOpenedAt":"2026-11-28T10:00:00Z","task":"Production check."}`
	retros := []struct {
		issue, agent string
		ended        bool
		// queued is the start of the issue the outbox still holds, "" for none: the close's start
		// of the retro of run 1, the run every retro here is of, or another start.
		queued string
		want   string
	}{
		{"LEGION-208", "legion-legion-legion-208-planner", false, retroStartOf(t, "LEGION-208", "legion-legion-legion-208-planner", 1), "legion-legion-legion-208-implementer"},
		{"LEGION-209", "legion-legion-legion-209-security-reviewer", false, retroStartOf(t, "LEGION-209", "legion-legion-legion-209-security-reviewer", 1), "legion-legion-legion-209-implementer"},
		{"LEGION-210", "legion-legion-legion-210-fast-implementer", false, retroStartOf(t, "LEGION-210", "legion-legion-legion-210-fast-implementer", 1), "legion-legion-legion-210-implementer"},
		{"LEGION-211", "legion-legion-legion-211-implementer", false, retroStartOf(t, "LEGION-211", "legion-legion-legion-211-implementer", 1), "legion-legion-legion-211-implementer"},
		{"LEGION-212", "legion-legion-legion-212-planner", true, "", "legion-legion-legion-212-planner"},
		{"LEGION-213", "legion-legion-legion-213-planner", false, "", "legion-legion-legion-213-planner"},
		{"LEGION-214", "legion-legion-legion-214-planner", false, fmt.Sprintf(look, "LEGION-214"), "legion-legion-legion-214-planner"},
		{"LEGION-215", "legion-legion-legion-215-planner", false, retroStartOf(t, "LEGION-215", "legion-legion-legion-215-planner", 2), "legion-legion-legion-215-planner"},
	}
	for _, retro := range retros {
		if _, err := st.Pool().Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent,
			ended_at, outcome, ended_by)
			values ($1, 1, $1, now(), now(), now(), now() + interval '1 day', $2,
				case when $3 then now() end, case when $3 then 'stopped' else '' end, case when $3 then 'bound' else '' end)`,
			retro.issue, retro.agent, retro.ended); err != nil {
			t.Fatalf("seed the retro after the close of %s by %s: %v", retro.issue, retro.agent, err)
		}
		if retro.queued == "" {
			continue
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('supervise', $1, $2, 0, now(), '', '')`, retro.issue, retro.queued); err != nil {
			t.Fatalf("queue the start %s of %s: %v", retro.queued, retro.issue, err)
		}
	}

	if _, err := st.Pool().Exec(ctx, headerWayBackOf(t, planStepAgentMigrationFile), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back as one transaction: %v", err)
	}

	for _, retro := range retros {
		var agent string
		if err := st.Pool().QueryRow(ctx, `select agent from run_retros where issue = $1 and generation = 1`, retro.issue).Scan(&agent); err != nil {
			t.Fatalf("read the agent of %s's retro after the way back: %v", retro.issue, err)
		}
		if agent != retro.want {
			t.Fatalf("the retro after the close of %s (ended %t, start queued %q) held by %s is %s's after the way back, want %s's",
				retro.issue, retro.ended, retro.queued, retro.agent, agent, retro.want)
		}
	}
}

// retroStartOf is the payload of the close's start of the retro of run on issue, by agent, as the
// workflow's openRetroAfterClose queues it: a start of the retro's role, the implementer, that names
// the agent's claim and carries the run (record.SuperviseRequest.RetroRun). It is encoded by the
// record's own row (record.NewOutboxRow), so the way back reads the keys the daemon writes.
func retroStartOf(t *testing.T, issue, agent string, run uint64) string {
	t.Helper()
	row, err := record.NewOutboxRow(issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Claim: claim.Token(agent),
		Generation: 1, RetroRun: run, Task: "Continue closed. Issue: " + issue + ". Phase: retro."}, time.Now())
	if err != nil {
		t.Fatalf("the start of the retro of run %d on %s by %s: %v", run, issue, agent, err)
	}
	return string(row.Payload)
}
