package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFlowMembershipThroughRunPaths(t *testing.T) {
	t.Parallel()
	url := workflowNATS(t)
	clock := newWaveClock()
	fixture := loadFlowEnvelopes(t)
	p := newFlowLive(t, url, "FP", "", clock)
	for _, number := range []int{11, 12, 13, 14} {
		p.move(number, "todo", 2)
	}
	for _, number := range []int{11, 12, 13, 14} {
		p.waitSlot(fmt.Sprintf("FP-%d", number))
	}
	r11, r12, r13, r14 := p.runID("FP-11"), p.runID("FP-12"), p.runID("FP-13"), p.runID("FP-14")
	p.wantInFlight("admission", r11, r12, r13, r14)

	q := newFlowLive(t, url, "FQ", p.cfg.PostgresDSN, clock)
	q.move(1, "todo", 2)
	q.waitSlot("FQ-1")
	q.wantInFlight("other project's admission", q.runID("FQ-1"))
	p.wantInFlight("other project's admission", r11, r12, r13, r14)

	p.publishPull(fixture, "pr-11-opened", true)
	p.publishPull(fixture, "pr-12-opened", true)

	p.d.stop()
	rebindHeldPorts(t, &p.cfg)
	p.boot()
	p.wantInFlight("reboot", r11, r12, r13, r14)

	p.publishPull(fixture, "pr-12-closed", true)
	p.publishPull(fixture, "pr-112-opened", true)
	p.wantInFlight("unmerged close and replacement", r11, r12, r13, r14)

	p.move(13, "backlog", 20)
	testwait.Eventually(t, "the person's backlog applies", func() bool {
		return p.stateOf("FP-13").Status == "backlog"
	})
	p.wantInFlight("backlog", r11, r12, r14)
	p.publishPull(fixture, "pr-42-opened", false)
	p.publishPull(fixture, "pr-42-closed", false)
	p.wantInFlight("unrelated pull request", r11, r12, r14)
	p.publishPull(fixture, "pr-14-closed", false)
	p.wantInFlight("fork merge", r11, r12, r14)
}

type flowLive struct {
	liveProof
	clock *waveClock
}

type flowEnvelope struct {
	Topic     string `json:"topic"`
	DedupeKey string `json:"dedupe_key"`
}

func loadFlowEnvelopes(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("testdata/flow-membership.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name     string          `json:"name"`
		Envelope json.RawMessage `json:"envelope"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	fixture := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		if _, duplicate := fixture[row.Name]; duplicate {
			t.Fatalf("duplicate GitHub envelope %q", row.Name)
		}
		fixture[row.Name] = row.Envelope
	}
	return fixture
}

func (r *flowLive) publishPull(fixture map[string]json.RawMessage, name string, applied bool) {
	r.t.Helper()
	ctx := r.t.Context()
	var envelope flowEnvelope
	if err := json.Unmarshal(fixture[name], &envelope); err != nil {
		r.t.Fatalf("read GitHub envelope %s: %v", name, err)
	}
	ack, err := r.js.Publish(ctx, envelope.Topic, fixture[name])
	if err != nil {
		r.t.Fatalf("publish GitHub envelope %s: %v", name, err)
	}
	consumer, err := r.js.Consumer(ctx, ack.Stream, "legion-go-"+r.cfg.Project+"-github")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, "GitHub consumer acknowledges "+name, func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})
	var got bool
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from processed_events where source='github' and event_id=$1)`,
		envelope.DedupeKey).Scan(&got); err != nil || got != applied {
		r.t.Fatalf("%s applies a workflow fact: got %v (%v), want %v", name, got, err, applied)
	}
}

func newFlowLive(t *testing.T, natsURL, project, dsn string, clock *waveClock) *flowLive {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {}}
	if dsn != "" {
		cfg.PostgresDSN = dsn
	}
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: clock}
	if project == "FQ" {
		r.board.numbered = liveEventIDs + 1000
	}
	r.boot()
	return r
}

func (r *flowLive) boot() {
	r.t.Helper()
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	o.clock = r.clock
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

func (r *flowLive) move(n int, status string, seq int64) {
	r.t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	r.board.place(key, status, "", true)
	r.board.sequence(key, "U", seq)
	at := r.clock.Now().UTC().Format(time.RFC3339Nano)
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at,
		"payload": map[string]any{
			"key": key, "title": key, "number": n, "project": r.cfg.Project, "ancestors": []string{},
			"status": status, "changed": []string{"status", "labels"}, "rank": "U", "labels": liveDispatchLabels(true),
			"claim": nil, "blocked_by": []string{}, "last_seq": seq, "resolved_repo": liveRepo,
			"created_at": at, "updated_at": at, "resolved_priority": nil, "priority_from": nil,
		},
	})
}

func (r *flowLive) state() api.State {
	r.t.Helper()
	return r.d.state()
}

func (r *flowLive) stateOf(key string) api.Issue {
	r.t.Helper()
	return r.state().Issues[key]
}

func (r *flowLive) waitSlot(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, key+" holds an admission slot", func() bool {
		return holdsSlot(r.state(), key)
	})
}

func (r *flowLive) runID(key string) int64 {
	r.t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`, r.cfg.Project, key).Scan(&id); err != nil {
		r.t.Fatalf("open run identity of %s: got no row (%v), want a durable identity", key, err)
	}
	return id
}

func (r *flowLive) wantInFlight(step string, want ...int64) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select id from flow_runs where project=$1 and ended_at is null order by id`, r.cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: in-flight run identities: got %v, want %v", step, got, want)
	}
}
