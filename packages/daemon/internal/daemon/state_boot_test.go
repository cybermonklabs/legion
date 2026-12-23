package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// storedEnvelope is the envelope the listener stores for published, encoded.
func storedEnvelope(t *testing.T, published listenerPublish) []byte {
	t.Helper()
	minted := hex.EncodeToString(make([]byte, 16))
	encoded, err := json.Marshal(listenerEnvelope{EventID: minted, Source: "agent", SourceEventID: minted, Topic: published.Topic,
		DedupeKey: published.DedupeKey, IssuedAt: time.Now().UnixMilli(), PayloadSummary: published.Message, Payload: published.Payload, TraceID: minted})
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return encoded
}

// seedBootStore seeds by SQL the store cfg's daemon boots over: issue, which the project shipped,
// done with its own state done and no plan rows, as the workflow leaves a done issue
// (recordtest.SeedAt), and with earlier the state row of its last write, which the run earlierRun
// wrote and never published. It answers the sequence that row's commit gave it, 0 without it. The
// store is migrated first, so the boot applies no migration.
func seedBootStore(t *testing.T, cfg config.Config, issue string, earlier bool, earlierRun string) int64 {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch, issue_state)
		values ($1, $1, $2, 'shipped', 'done', 1, 'done', 'A', 1, 'acme/widgets', 'main', 'done')`, issue, cfg.Project); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	if !earlier {
		return 0
	}
	payload := fmt.Sprintf(`{"project":%q,"run":%q,"issue":%q,"changes":[{"field":"phase","old":"merging","new":"done"}]}`, cfg.Project, earlierRun, issue)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now(), '')`, string(record.OutboxKindStateChange), cfg.Project, payload); err != nil {
		t.Fatalf("seed the earlier run's state row: %v", err)
	}
	var seq int64
	if err := st.Pool().QueryRow(ctx, `select state_seq from outbox where issue = $1 and kind = $2`,
		cfg.Project, string(record.OutboxKindStateChange)).Scan(&seq); err != nil {
		t.Fatalf("read the earlier run's state row: %v", err)
	}
	if seq != 1 {
		t.Fatalf("the earlier run's row took sequence %d at its commit, want the project's first", seq)
	}
	return seq
}

// A booted daemon's first state event is its boot event (record.StateBoot), published on the
// project's state topic through the Envoy listener: one message of its own, carrying the settings
// and the schema version GET /legion/v1/state serves, the run id the boot logged, the sequence its
// commit took and the store id the state serves, and nothing of the state itself, its envelope as
// the listener stores it well under the 1 MiB a NATS server takes whole. The state serves that run
// id as `daemon.stateRun`, the run of every message this daemon run publishes, and not the run of
// a message an earlier run left. A state row an earlier run left unpublished holds a lower
// sequence, so the lane publishes it first, and the boot event follows it one sequence above.
func TestABootedDaemonPublishesItsBootEventFirst(t *testing.T) {
	t.Parallel()
	const earlierRun = "1c9e4b7a-6d2f-4a83-9b05-e8f7d3c2a160"
	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{name: "a project with no state event yet"},
		{name: "a state event an earlier run left unpublished", earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			listener := newNoticeListener()
			envoy := httptest.NewServer(listener)
			t.Cleanup(envoy.Close)
			cfg.EnvoyURL = envoy.URL
			token, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			topic := notify.StateTopic(token)

			issue := cfg.Project + "-1"
			earlierSeq := seedBootStore(t, cfg, issue, tc.earlier, earlierRun)

			var logs logtest.Buffer
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.workflowTokens = &workflowTokenRecorder{}
			d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
			messages := 1
			if tc.earlier {
				messages = 2
			}
			testwait.Eventually(t, "the boot event published on the state topic", func() bool {
				return len(listener.acceptedOn(topic)) >= messages
			})
			accepted := listener.acceptedOn(topic)
			var states []publishedState
			for _, published := range accepted[:messages] {
				states = append(states, decodeState(t, published.Topic, published.Message, published.DedupeKey, []byte(published.Payload)))
			}
			if tc.earlier {
				left := states[0]
				if left.message.Run != earlierRun || left.message.FirstSeq != earlierSeq || left.message.Seq != earlierSeq ||
					left.events[0].Kind != "change" || left.events[0].Issue != issue {
					t.Fatalf("the first message = %+v, want the earlier run's change of %s at sequence %d", left, issue, earlierSeq)
				}
			}
			boot := states[messages-1]
			lines := loggedLines(t, logs.String(), "legion daemon state events on")
			if len(lines) != 1 {
				t.Fatalf("the boot logged %d lines naming its run, want one", len(lines))
			}
			if run, _ := lines[0]["run"].(string); boot.message.Run != run || boot.message.Project != cfg.Project {
				t.Fatalf("the boot event names run %q of project %q, want the run the boot logged, %q, of %s", boot.message.Run, boot.message.Project, run, cfg.Project)
			}
			if boot.message.FirstSeq != earlierSeq+1 || boot.message.Seq != earlierSeq+1 || boot.events[0].Kind != "boot" {
				t.Fatalf("the boot's message carries %d-%d, first event %q, want the boot event alone at sequence %d, one above every row before this run",
					boot.message.FirstSeq, boot.message.Seq, boot.events[0].Kind, earlierSeq+1)
			}
			// Nothing of the state rides with it: the event carries its sequence, its kind, the
			// settings and the store's schema version, and no other key.
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(boot.message.Events[0], &keys); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(keys)); !reflect.DeepEqual(got, []string{"kind", "schemaVersion", "seq", "settings"}) {
				t.Fatalf("the boot event carries the keys %v, want seq, kind, settings and schemaVersion alone", got)
			}
			status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
			if status != http.StatusOK {
				t.Fatalf("GET the state = %d %s", status, body)
			}
			var state struct {
				Settings json.RawMessage `json:"settings"`
				Daemon   struct {
					SchemaVersion int64  `json:"schemaVersion"`
					StateSeq      *int64 `json:"stateSeq"`
					StateID       string `json:"stateId"`
					StateRun      string `json:"stateRun"`
				} `json:"daemon"`
			}
			if err := json.Unmarshal(body, &state); err != nil {
				t.Fatalf("decode the state: %v", err)
			}
			if got, want := decodedJSON(t, boot.events[0].Settings), decodedJSON(t, state.Settings); !reflect.DeepEqual(got, want) {
				t.Fatalf("the boot event's settings = %s, want the settings the state serves, %s", boot.events[0].Settings, state.Settings)
			}
			// The schema version is the one the store records after the boot's migrations, which
			// the state serves and the boot's line names.
			if logged, _ := lines[0]["schemaVersion"].(float64); state.Daemon.SchemaVersion < 1 || *boot.events[0].SchemaVersion != state.Daemon.SchemaVersion ||
				int64(logged) != state.Daemon.SchemaVersion {
				t.Fatalf("the boot event carries schema version %d and the boot logged %v, want the state's daemon.schemaVersion %d",
					*boot.events[0].SchemaVersion, lines[0]["schemaVersion"], state.Daemon.SchemaVersion)
			}
			if state.Daemon.StateSeq == nil || *state.Daemon.StateSeq < boot.message.Seq {
				t.Fatalf("the state serves daemon.stateSeq %v, want at least the boot event's %d, which committed before the API served", state.Daemon.StateSeq, boot.message.Seq)
			}
			// The state serves the run that published the boot, which a reader takes as its
			// starting point's run: a boot of that run at or below the state's stateSeq is one
			// the state already holds.
			if state.Daemon.StateRun != boot.message.Run {
				t.Fatalf("the state serves daemon.stateRun %q, want the run of the boot event this daemon published, %q", state.Daemon.StateRun, boot.message.Run)
			}
			// Every message counted in this store carries its one id, the earlier run's left row
			// among them, and the state serves the same id.
			for _, published := range states {
				if published.message.StateID != state.Daemon.StateID {
					t.Fatalf("a message of the store carries stateId %q, want the daemon.stateId %q the state serves", published.message.StateID, state.Daemon.StateID)
				}
			}
			envelope := storedEnvelope(t, accepted[messages-1])
			if len(envelope) >= 1<<20 {
				t.Fatalf("the boot event's envelope takes %d bytes as the listener stores it, want under 1 MiB", len(envelope))
			}
			t.Logf("the boot event's envelope, as the listener's publish route stores it, takes %d bytes", len(envelope))
		})
	}
}

// A daemon booted with no dispatch_url runs no workflow, so it runs no outbox that would send a
// state row and turns no state event on (run): through its whole run it writes no row of the state
// lane, publishes no boot event on the project's state topic, though its Envoy listener takes every
// publish, and GET /legion/v1/state serves no `daemon.stateRun`, the run a reader takes a starting
// point's messages from.
func TestADaemonWithNoDispatchURLWritesAndPublishesNoStateEvent(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	listener := newNoticeListener()
	envoy := httptest.NewServer(listener)
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	token, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}

	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s", status, body)
	}
	var state struct {
		Daemon map[string]json.RawMessage `json:"daemon"`
	}
	if err := json.Unmarshal(body, &state); err != nil || state.Daemon == nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if run, served := state.Daemon["stateRun"]; served {
		t.Fatalf("the state serves daemon.stateRun %s, want none: a daemon with no workflow publishes no state event", run)
	}
	d.stop()

	// Read once the run has returned, so every write and every publish of the run is counted.
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	var rows int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = any($1)`, stateKindNames()).Scan(&rows); err != nil {
		t.Fatalf("count the state rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("the daemon's run wrote %d state rows, want none: a daemon with no workflow writes no state event", rows)
	}
	if published := listener.acceptedOn(notify.StateTopic(token)); len(published) != 0 {
		t.Fatalf("the daemon published %+v on its state topic, want nothing: a daemon with no workflow publishes no boot event", published)
	}
}

// resetBootRig is a stateRig over a store that a boot's reset after an earlier release's boot moves
// (record.ResetGatesAfterEarlierRelease): LEGION-1's spec step, open on Dispatch's verdict for its
// latest version, which a person approved one version before, so version mode reads it closed;
// and an earlier release's daemon_boot row, which writes no marker.
type resetBootRig struct {
	*stateRig
	st    *store.Store
	issue record.Issue
}

// nextBootRun is the run of a boot after the one stateTestRun names.
const nextBootRun = "9c2e4b7a-61d3-4f08-8a95-3e7b0c1d2f64"

func newResetBootRig(t *testing.T) *resetBootRig {
	t.Helper()
	r := &resetBootRig{stateRig: newStateRig(t), issue: stateIssue()}
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	r.st = st
	approvedAt := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := seedIssueAt(ctx, tx, records, r.issue, r.issue.Phase); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: r.issue.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-legion-1-spec",
			LatestVersion: 2, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 3, At: approvedAt},
			Verdict: &record.GateVerdict{Version: 2, Current: true, Digest: "digest-2", Mark: record.EventMark{Seq: 4, At: approvedAt}}, ToldOpen: new(true)})
	})
	if _, err := r.pool.Exec(ctx, `insert into daemon_boot (project, started_at) values ('LEGION', now())`); err != nil {
		t.Fatalf("record an earlier release's boot, which writes no marker: %v", err)
	}
	return r
}

// boot runs the boot's record of run over records (recordBoot), as openWorkflow does, and then
// returns as a boot that fails right after its record does, stamping its row (stampRecordedBoot).
// It answers recordBoot's error.
func (r *resetBootRig) boot(run string, records record.Store) error {
	w := &workflowRuntime{pool: r.pool, records: projectRecords{Store: records, project: "LEGION"}, dispatchProject: "LEGION",
		gatedSteps: []record.DesignStep{record.DesignStepSpec}, log: quietLogger(),
		engine: workflow.New(record.NewStore(), workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)}
	err := w.recordBoot(context.Background(), r.st, run, api.Settings{})
	w.stampRecordedBoot()
	return err
}

// published drains the project's state lane and answers each message it published, as `run
// [kinds of its events]`, beside the messages themselves.
func (r *resetBootRig) published(t *testing.T) ([]string, []publishedState) {
	t.Helper()
	r.drain(t)
	states := statesPublished(t, r.publisher, 0)
	var got []string
	for _, state := range states {
		var kinds []string
		for _, event := range state.events {
			kinds = append(kinds, event.Kind)
		}
		got = append(got, fmt.Sprintf("%s %q", state.message.Run, kinds))
	}
	return got, states
}

// assertSpecClosedByTheReset fails the test unless event is LEGION-1's change of its spec step's
// design-gate answer from open to closed, and nothing else.
func (r *resetBootRig) assertSpecClosedByTheReset(t *testing.T, event stateEvent) {
	t.Helper()
	if len(event.Changes) != 1 {
		t.Fatalf("the reset's change names %+v, want the spec step's design-gate answer alone", event.Changes)
	}
	moved := event.Changes[0]
	if event.Issue != r.issue.Key || moved.Field != record.StateFieldDesignGate || moved.Step != string(record.DesignStepSpec) ||
		string(moved.Old) != `"open"` || string(moved.New) != `"closed"` {
		t.Errorf("the reset's change is %s's %s of %q from %s to %s, want %s's designGate of spec from \"open\" to \"closed\"",
			event.Issue, moved.Field, moved.Step, moved.Old, moved.New, r.issue.Key)
	}
}

// A boot after an earlier release's boot puts the project's design gates in version mode while the
// state events are still off, and each step whose answer that moved goes out right after the run's
// boot event, both queued in the boot's record (recordBoot), so they commit with the rows the
// reset moved (resetBootRig). The first boot fails right after its record, as a boot whose
// repository backfill fails or that is stopped there does, and the next boot finds its marker and
// resets nothing: the move still reaches the lane, in the failed run's message right after its
// boot event, and the next run's message is its boot event alone.
func TestTheDesignGateAnswersABootsResetMovedReachTheLaneThoughTheBootFailsAfterItsRecord(t *testing.T) {
	t.Parallel()
	r := newResetBootRig(t)
	for _, run := range []string{stateTestRun, nextBootRun} {
		if err := r.boot(run, r.records); err != nil {
			t.Fatalf("record the boot of run %s: %v", run, err)
		}
	}
	got, states := r.published(t)
	want := []string{fmt.Sprintf("%s %q", stateTestRun, []string{"boot", "change"}), fmt.Sprintf("%s %q", nextBootRun, []string{"boot"})}
	if !slices.Equal(got, want) {
		t.Fatalf("the two boots published the messages %q, want %q: the failed run's boot event and the reset's change, then the next run's boot event alone",
			got, want)
	}
	r.assertSpecClosedByTheReset(t, states[0].events[1])
}

// errBootEventRefused is refusedBootEvent's refusal.
var errBootEventRefused = errors.New("the boot event's row is refused")

// refusedBootEvent is a record store that refuses the boot event's row (record.OutboxKindStateBoot),
// as a database that refuses its insert does, and writes every other row through.
type refusedBootEvent struct{ record.Store }

func (s refusedBootEvent) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindStateBoot {
		return errBootEventRefused
	}
	return s.Store.Enqueue(ctx, tx, row)
}

// A boot whose boot event's queue is refused fails, and its whole record rolls back with it: the
// reset's rewrite of the gate rows, the gate seeds it queued, the boot's daemon_boot row and its
// marker, so no move is applied that the lane never hears of. The next boot then still finds the
// earlier release's boot as the project's newest, resets, and publishes the move right after its
// own boot event.
func TestABootWhoseBootEventIsRefusedRollsBackItsResetAndItsMarker(t *testing.T) {
	t.Parallel()
	r := newResetBootRig(t)
	ctx := context.Background()
	stored := func() string {
		t.Helper()
		var gates string
		var boots, markers, rows int
		if err := r.pool.QueryRow(ctx, `select
			(select coalesce(jsonb_agg(to_jsonb(g) order by g.step), '[]')::text from design_gates g where g.issue = $1),
			(select count(*) from daemon_boot), (select count(*) from design_gate_verdict_boots), (select count(*) from outbox)`,
			r.issue.Key).Scan(&gates, &boots, &markers, &rows); err != nil {
			t.Fatalf("read the store: %v", err)
		}
		return fmt.Sprintf("gates %s, %d daemon_boot rows, %d markers, %d outbox rows", gates, boots, markers, rows)
	}
	before := stored()
	if err := r.boot(stateTestRun, refusedBootEvent{r.records}); !errors.Is(err, errBootEventRefused) {
		t.Fatalf("the boot whose boot event is refused answered %v, want its refusal", err)
	}
	if after := stored(); after != before {
		t.Fatalf("the refused boot left the store at\n%s\nwant it as before the boot:\n%s", after, before)
	}
	if err := r.boot(nextBootRun, r.records); err != nil {
		t.Fatalf("record the boot of run %s: %v", nextBootRun, err)
	}
	got, states := r.published(t)
	if want := []string{fmt.Sprintf("%s %q", nextBootRun, []string{"boot", "change"})}; !slices.Equal(got, want) {
		t.Fatalf("the boots published the messages %q, want %q: the next run's boot event and the reset it ran again", got, want)
	}
	r.assertSpecClosedByTheReset(t, states[0].events[1])
}
