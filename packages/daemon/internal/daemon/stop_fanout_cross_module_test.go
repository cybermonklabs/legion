package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// The stop fan-out crosses both modules here. Dispatch, built from packages/envoy and run as the
// scratch server, takes a person's backlog move of a root in project XROOT and queues its
// issue.stopped notices. Every notice it queued on an issue of the receiving project is read back
// through the daemon's own Dispatch client (EventsAfter), decoded by intake.DecodeDispatchEvent and
// applied to that project's engine, whose stopReached applies it. What is asserted is the receiving
// daemon's record of the grandchild, not a count of notices: a notice that reaches an issue whose
// daemon walks nothing beneath it stops nothing.
//
// What this does not cover is the broker and the consumer between Dispatch and the decoder.

const stopRootProject = "XROOT"

// stopFanoutBoard is one scratch Dispatch with the two projects of the shape.
type stopFanoutBoard struct {
	t      *testing.T
	d      *scratchDispatch
	client *dispatch.HTTPClient
}

func newStopFanoutBoard(t *testing.T) *stopFanoutBoard {
	t.Helper()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	for _, project := range []string{stopRootProject, testpg.Project} {
		dispatchCall(t, d.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": project}, nil)
	}
	return &stopFanoutBoard{t: t, d: d, client: dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, nil))}
}

// issue makes an issue as a person, in project, beneath parent, at status.
func (b *stopFanoutBoard) issue(project, parent, status string, labels ...string) string {
	b.t.Helper()
	body := map[string]any{"project": project, "title": fmt.Sprintf("%s beneath %q", project, parent), "force": true}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	var made scratchIssue
	dispatchCall(b.t, b.d.base, http.MethodPost, "/api/v1/issues", body, &made)
	if status != "" && status != "triage" {
		b.move(made.Key, status)
	}
	return made.Key
}

func (b *stopFanoutBoard) move(key, status string) {
	b.t.Helper()
	dispatchCall(b.t, b.d.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, nil)
}

// notices reads, through the daemon's own Dispatch client, every issue.stopped event Dispatch holds
// on each of keys, in the order of keys and then of each issue's log.
func (b *stopFanoutBoard) notices(keys ...string) []stopFanoutNotice {
	b.t.Helper()
	var got []stopFanoutNotice
	for _, key := range keys {
		events, err := b.client.EventsAfter(b.t.Context(), key, 0)
		if err != nil {
			b.t.Fatalf("read the events of %s through the daemon's client: %v", key, err)
		}
		for _, raw := range events {
			var head struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &head); err != nil {
				b.t.Fatalf("read the type of an event of %s: %v", key, err)
			}
			if head.Type == "issue.stopped" {
				got = append(got, stopFanoutNotice{key: key, raw: raw})
			}
		}
	}
	return got
}

type stopFanoutNotice struct {
	key string
	raw json.RawMessage
}

func noticeKeys(notices []stopFanoutNotice) []string {
	keys := make([]string, 0, len(notices))
	for _, n := range notices {
		keys = append(keys, n.key)
	}
	return keys
}

// stopFanoutDaemon is the receiving project's daemon: its own store and its engine.
type stopFanoutDaemon struct {
	t      *testing.T
	pool   *store.Pool
	engine *workflow.Engine
	fed    int
}

func newStopFanoutDaemon(t *testing.T) *stopFanoutDaemon {
	t.Helper()
	pool := isolatedOutboxPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testpg.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	return &stopFanoutDaemon{t: t, pool: pool, engine: engine}
}

// running records key as a running issue of this project: in its tree, at implementing, in
// progress, with a working implementer.
func (r *stopFanoutDaemon) running(key, tree, parent string) {
	r.t.Helper()
	r.seed(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
		Parent: record.ParentOf(parent), Project: testpg.Project, Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	project, err := claim.ProjectToken(testpg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, $5, 1, 'ses', '/sessions/ses.jsonl', 'working', 0, 0, 0, 0)`,
		string(token), project, tree, key, string(claim.RoleImplementer)); err != nil {
		r.t.Fatalf("seed the working implementer of %s: %v", key, err)
	}
}

// outOfWorkflow records key at status, out of the workflow.
func (r *stopFanoutDaemon) outOfWorkflow(key, parent, status string) {
	r.t.Helper()
	r.seed(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Parent: record.ParentOf(parent), Project: testpg.Project, Title: key, Phase: phase.Done, Generation: 1,
		Status: status, Rank: "U", LastDispatchSeq: 1}, phase.Done)
}

func (r *stopFanoutDaemon) seed(issue record.Issue, at phase.Phase) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, record.NewStore(), issue, at)
		return err
	}); err != nil {
		r.t.Fatalf("seed %s: %v", issue.Key, err)
	}
}

// feed decodes each notice as the daemon's consumer does and applies it to the engine.
func (r *stopFanoutDaemon) feed(notices []stopFanoutNotice) {
	r.t.Helper()
	for _, n := range notices {
		fact, _, err := intake.DecodeDispatchEvent(testpg.Project, n.key, n.raw)
		if err != nil {
			r.t.Fatalf("decode the notice on %s: %v\n%s", n.key, err, n.raw)
		}
		if _, ok := fact.(intake.StopReached); !ok {
			r.t.Fatalf("the notice on %s decoded as %#v, want intake.StopReached", n.key, fact)
		}
		r.fed++
		result, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassSupervise), r.pool, "dispatch",
			fmt.Sprintf("stop-%d-%s", r.fed, n.key), fact, r.engine)
		if err != nil || result.Refusal != nil {
			r.t.Fatalf("apply the notice on %s: refusal %+v, %v", n.key, result.Refusal, err)
		}
	}
}

func (r *stopFanoutDaemon) issue(key string) *record.Issue {
	r.t.Helper()
	issue, err := store.ReadOnly(r.t.Context(), r.pool, "read "+key, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, key)
	})
	if err != nil || issue == nil {
		r.t.Fatalf("read %s from the receiving daemon: %v (recorded %t)", key, err, issue != nil)
	}
	return issue
}

// sessionEnds lists, per role, the supervise requests that end key's work: every op but a start.
func (r *stopFanoutDaemon) sessionEnds(key string) map[string][]string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), "select payload from outbox where issue = $1 and kind = 'supervise' order by id", key)
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	defer rows.Close()
	ends := map[string][]string{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatalf("scan a supervise row of %s: %v", key, err)
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			r.t.Fatalf("decode a supervise row of %s: %v", key, err)
		}
		if request.Op != "start" {
			ends[string(request.Role)] = append(ends[string(request.Role)], string(request.Op))
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return ends
}

// TestADispatchStopReachesARunningGrandchildBeneathAChildItsDaemonDoesNotWalk is F1 of the review of
// 783c2d3b, across both modules: P1 root R, its P2 child C, and a running P2 grandchild G. When C's
// daemon will not walk beneath C, G is stopped only by a notice of its own. Two ways C gets there:
// C in icebox, recorded out of the workflow; and C in progress but never recorded by P2's daemon (it
// carries no legion label). The recipient coverage of 783c2d3b sends C a notice and counts G covered,
// so G keeps running.
func TestADispatchStopReachesARunningGrandchildBeneathAChildItsDaemonDoesNotWalk(t *testing.T) {
	t.Parallel()
	board := newStopFanoutBoard(t)
	for _, tc := range []struct {
		name     string
		status   string
		labels   []string
		recorded bool
	}{
		{name: "icebox_child_recorded_out_of_the_workflow", status: "icebox", labels: []string{"legion"}, recorded: true},
		{name: "in_progress_child_its_daemon_never_recorded", status: "in_progress", recorded: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := board.issue(stopRootProject, "", "in_progress", "legion")
			child := board.issue(testpg.Project, root, "in_progress", tc.labels...)
			// A move into icebox is itself a stop of every open descendant (the fan-out notifies them
			// for every cause), so C moves before G exists: G is a run started beneath the icebox C,
			// which only R's later stop reaches.
			if tc.status != "in_progress" {
				board.move(child, tc.status)
			}
			grandchild := board.issue(testpg.Project, child, "in_progress", "legion")
			p2 := newStopFanoutDaemon(t)
			if tc.recorded {
				p2.outOfWorkflow(child, root, tc.status)
			}
			p2.running(grandchild, grandchild, child)
			if g := p2.issue(grandchild); !record.InWorkflow(*g) || g.StoppedBy != "" {
				t.Fatalf("premise: %s stands %s/%s stopped by %q, want it running", grandchild, g.Phase, g.Status, g.StoppedBy)
			}
			if before := board.notices(child, grandchild); len(before) != 0 {
				t.Fatalf("premise: %v already hold stop notices before the stop", noticeKeys(before))
			}

			board.move(root, "backlog")
			notices := board.notices(child, grandchild)
			t.Logf("MEASURED (%s): Dispatch queued stop notices on %v for the backlog of %s", tc.name, noticeKeys(notices), root)
			// An instrument that read nothing would leave G running and look like the defect; the
			// child's own notice is the positive that Dispatch's log was read at all.
			if !slices.Contains(noticeKeys(notices), child) {
				t.Fatalf("Dispatch queued no stop notice on %s, the open child: the read saw nothing (%v)", child, noticeKeys(notices))
			}
			p2.feed(notices)

			g := p2.issue(grandchild)
			t.Logf("MEASURED (%s): after the notices, %s stands %s/%s in the workflow %t, stopped by %q; session ends %v",
				tc.name, grandchild, g.Phase, g.Status, record.InWorkflow(*g), g.StoppedBy, p2.sessionEnds(grandchild))
			if record.InWorkflow(*g) || g.StoppedBy != root {
				t.Errorf("%s: %s beneath %s stands %s/%s stopped by %q, want it out of the workflow, stopped by %s",
					tc.name, grandchild, child, g.Phase, g.Status, g.StoppedBy, root)
			}
		})
	}
}

// TestADispatchStopOfAChildItsDaemonWalksAndOfItsGrandchildStopsTheGrandchild measures what the
// receiving daemon does with two notices for one tree: P1 root R, a recorded and running P2 child
// C, and a running P2 grandchild G. With no recipient coverage both C and G get a notice; C's
// daemon walk reaches G too. Each order of the two notices is applied to its own daemon, for G
// running as its own tree and as a member of C's. The test asserts that G is stopped; it only
// reports how many requests end G's work, as measured on this base. What E6's fence changes in that
// count is not measured here.
func TestADispatchStopOfAChildItsDaemonWalksAndOfItsGrandchildStopsTheGrandchild(t *testing.T) {
	t.Parallel()
	board := newStopFanoutBoard(t)
	root := board.issue(stopRootProject, "", "in_progress", "legion")
	child := board.issue(testpg.Project, root, "in_progress", "legion")
	grandchild := board.issue(testpg.Project, child, "in_progress", "legion")
	board.move(root, "backlog")
	notices := board.notices(child, grandchild)
	t.Logf("MEASURED: Dispatch queued stop notices on %v for the backlog of %s", noticeKeys(notices), root)
	// Two notices, one on each, or there is no second order to apply: the measurement below is of
	// two stops reaching the grandchild, and with one notice it would measure one.
	if got := noticeKeys(notices); !slices.Equal(got, []string{child, grandchild}) {
		t.Fatalf("Dispatch queued stop notices on %v, want exactly one on %s and one on %s", got, child, grandchild)
	}
	reversed := slices.Clone(notices)
	slices.Reverse(reversed)
	for _, tc := range []struct {
		name    string
		tree    string
		notices []stopFanoutNotice
	}{
		{name: "own_tree_queued_order", tree: grandchild, notices: notices},
		{name: "own_tree_reversed", tree: grandchild, notices: reversed},
		{name: "member_of_the_childs_tree_queued_order", tree: child, notices: notices},
		{name: "member_of_the_childs_tree_reversed", tree: child, notices: reversed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p2 := newStopFanoutDaemon(t)
			p2.running(child, child, root)
			p2.running(grandchild, tc.tree, child)
			p2.feed(tc.notices)
			for _, key := range []string{child, grandchild} {
				if got := p2.issue(key); record.InWorkflow(*got) || got.StoppedBy == "" {
					t.Errorf("%s: %s stands %s/%s stopped by %q, want it stopped", tc.name, key, got.Phase, got.Status, got.StoppedBy)
				}
			}
			g := p2.issue(grandchild)
			ends := p2.sessionEnds(grandchild)
			t.Logf("MEASURED (%s): notices applied in the order %v; %s stands %s/%s, stopped by %q; requests that end its work, per role: %v",
				tc.name, noticeKeys(tc.notices), grandchild, g.Phase, g.Status, g.StoppedBy, ends)
			if len(ends) == 0 {
				t.Errorf("%s: no request ends the work of %s", tc.name, grandchild)
			}
		})
	}
}
