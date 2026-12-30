package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type hiddenStopMove string

const (
	stopAbove          hiddenStopMove = "a stop above"
	otherStopAbove     hiddenStopMove = "a stop of another issue above"
	hiddenStopTodo     hiddenStopMove = "a person's todo"
	hiddenStopPark     hiddenStopMove = "a person's park"
	controllerStopTodo hiddenStopMove = "the controller's todo"
	parentStopPark     hiddenStopMove = "the managing parent's park"
	parentStopTodo     hiddenStopMove = "the managing parent's todo"
)

// hiddenStopKinds are the issues the stops reach: a child, a child with an open child of its own, and
// the root of a tree beneath an issue of another project.
var hiddenStopKinds = []string{"child", "child with a child", "root"}

const longestHiddenStopLog = 2

// hiddenStopAgain stops the issue again after a person resumed it. A build that takes one stop
// without a source on each issue, and no later one, ends each shorter log as the named stop does.
var hiddenStopAgain = []hiddenStopMove{stopAbove, hiddenStopTodo, stopAbove}

// hiddenStopLogs are the logs of up to longest events that hold a stop from above and in which each
// other event changes the issue's status.
func hiddenStopLogs(longest int) (logs [][]hiddenStopMove) {
	moves := []hiddenStopMove{stopAbove, otherStopAbove, hiddenStopTodo, hiddenStopPark, controllerStopTodo, parentStopPark, parentStopTodo}
	var grow func(status string, log []hiddenStopMove)
	grow = func(status string, log []hiddenStopMove) {
		if slices.Contains(log, stopAbove) || slices.Contains(log, otherStopAbove) {
			logs = append(logs, log)
		}
		if len(log) == longest {
			return
		}
		for _, move := range moves {
			if next := move.status(status); move.notice() || next != status {
				grow(next, append(slices.Clone(log), move))
			}
		}
	}
	grow("in_progress", nil)
	return logs
}

func (m hiddenStopMove) notice() bool { return m == stopAbove || m == otherStopAbove }

func (m hiddenStopMove) status(before string) string {
	switch m {
	case stopAbove, otherStopAbove:
		return before
	case hiddenStopPark, parentStopPark:
		return "backlog"
	}
	return "todo"
}

func hiddenStopOrders(events []int) (orders [][]int) {
	if len(events) == 0 {
		return [][]int{nil}
	}
	for i, first := range events {
		for _, rest := range hiddenStopOrders(slices.Delete(slices.Clone(events), i, i+1)) {
			orders = append(orders, append([]int{first}, rest...))
		}
	}
	return orders
}

type hiddenStopRig struct {
	t        *testing.T
	w        *workflowRuntime
	board    *nativeRecoveryBoard
	snapshot *dispatch.WorkflowSnapshot
	issues   int
}

func newHiddenStopRig(t *testing.T) *hiddenStopRig {
	t.Helper()
	pool, records, logger := isolatedOutboxPool(t), record.NewStore(), quietLogger()
	putOutboxIssue(t, pool, records, record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: writeRoot, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "CAPTURE", writeRoot)
	})
	repository := ghrepo.MustParse("acme/widgets")
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(repository)
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: repository, DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", logger)
	snapshot := &dispatch.WorkflowSnapshot{}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: snapshot}
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: hiddenStopBoard{board}, dispatchProject: "CAPTURE", bootID: "hidden-stop-boot", log: logger, now: time.Now}
	queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: snapshot}, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = t.Context(), admit.Handlers(records, "CAPTURE", engine, admission)
	w.taskIssues, w.life = queue, t.Context()
	return &hiddenStopRig{t: t, w: w, board: board, snapshot: snapshot}
}

type hiddenStopBoard struct{ *nativeRecoveryBoard }

func (b hiddenStopBoard) EventsAfter(_ context.Context, issue string, after int64) ([]json.RawMessage, error) {
	log := b.log[issue]
	return log[min(after, int64(len(log))):], nil
}

func (b hiddenStopBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	log := b.log[issue]
	return dispatch.EventPage{Events: log[min(after, int64(len(log))):], Last: max(after, int64(len(log)))}, nil
}

// handOver records a new issue of kind at work and delivers log to it in order, the events at 2 and on.
// A late worker reads the issue as it is after all of them, another one as it is after the newest one
// delivered. The answer is what the daemon then records of the issue and of its child, with the source
// of a stop from above under one name.
func (r *hiddenStopRig) handOver(kind string, log []hiddenStopMove, order []int, late, hidden bool) string {
	r.t.Helper()
	r.issues++
	key := fmt.Sprintf("CAPTURE-%d", 100_000+10*r.issues)
	first := int64(100 * r.issues)
	parent := writeRoot
	seed := record.Issue{Key: key, Tree: writeRoot, Parent: &parent, Project: "CAPTURE", Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if kind == "root" {
		parent, seed.Tree = "OTHER-9", key
	}
	putOutboxIssue(r.t, r.w.pool, r.w.records, seed)
	below := seed
	below.Key, below.Title, below.Parent = key+"1", key+"1", &key
	if kind == "child with a child" {
		putOutboxIssue(r.t, r.w.pool, r.w.records, below)
	}

	person, session := dispatch.Actor{Kind: "user", ID: "a-person"}, dispatch.Actor{Kind: "session", ID: "a-session"}
	raws := []json.RawMessage{nativeStatusMove(key, 1, person, "in_progress", map[string]any{"parent": parent, "changed": []string{"title"}})}
	statuses := []string{"in_progress"}
	setters := []dispatch.WorkflowStatus{{Value: "in_progress", Changed: &dispatch.WorkflowPeopleSource{Sequence: 1, Actor: person}}}
	for i, move := range log {
		seq, status := int64(i+2), move.status(statuses[i])
		statuses = append(statuses, status)
		if move.notice() {
			payload := map[string]any{"cause": "backlog"}
			if !hidden {
				payload["by"], payload["by_seq"] = "OTHER-1", 20+seq
				if move == otherStopAbove {
					payload["by"] = "OTHER-2"
				}
			}
			setters, raws = append(setters, setters[i]), append(raws, issueEvent(key, seq, intake.StopReachedEventType, person, payload))
			continue
		}
		actor, role := person, ""
		switch move {
		case controllerStopTodo:
			actor, role = session, record.StopActorController
		case parentStopPark:
			actor, role = session, "managing_parent"
		case parentStopTodo:
			actor = session
		}
		fields := map[string]any{"parent": parent, "rank": "V"}
		setter := dispatch.WorkflowStatus{Value: status, Changed: &dispatch.WorkflowPeopleSource{Sequence: seq, Actor: actor}}
		if role != "" {
			fields["status_role"], setter.WriterRole = role, &role
		}
		setters, raws = append(setters, setter), append(raws, nativeStatusMove(key, seq, actor, status, fields))
	}
	events := map[int64]json.RawMessage{}
	for i := range raws {
		var event map[string]any
		if err := json.Unmarshal(raws[i], &event); err != nil {
			r.t.Fatal(err)
		}
		event["id"] = first + int64(i+1)
		raw, err := json.Marshal(event)
		if err != nil {
			r.t.Fatal(err)
		}
		raws[i], events[first+int64(i+1)] = raw, raw
	}
	r.board.log, r.board.events = map[string][]json.RawMessage{key: raws}, events

	var said []string
	shown := 1
	for _, seq := range order {
		if shown = max(shown, seq); late {
			shown = len(raws)
		}
		*r.snapshot = dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Open: true, Labeled: true, Status: statuses[shown-1], Revision: int64(shown),
			People: &dispatch.WorkflowPeople{Status: setters[shown-1]}}
		r.snapshot.People.Status.IssueRevision = int64(shown)
		if r.snapshot.Admission.Eligible = true; kind != "root" {
			r.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}
		}
		hint := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: first + int64(seq), Revision: int64(seq), Lifecycle: true}
		if log[seq-2].notice() {
			hint.Kind, hint.Lifecycle = intake.StopReachedEventType, false
		}
		if err := r.w.taskIssues.reconcile(r.t.Context(), hint); err != nil {
			said = append(said, fmt.Sprintf("the event at %d: %v", seq, err))
		}
	}
	keys := []string{key}
	if kind == "child with a child" {
		keys = append(keys, below.Key)
	}
	for _, member := range keys {
		got := readIssue(r.t, r.w.pool, member)
		said = append(said, fmt.Sprintf("%s: stopped by %q (%s) at %d, %s in Dispatch %s, %s, generation %d, re-admitted at %d, applied to %d", member,
			got.StoppedBy, backlogStopActor(r.t, r.w.pool, member), got.StopSeq, got.Status, got.DispatchStatus, got.Phase, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq))
	}
	return strings.NewReplacer(key, "the issue", record.HiddenAncestor, "an ancestor", "OTHER-1", "an ancestor", "OTHER-2", "an ancestor").Replace(strings.Join(said, "\n"))
}

// TestAStopNoticeWithoutASourceEndsWhereTheNamedOneDoes hands each log over twice in each order, with
// the stopped ancestor named in its notices and without. Both have to leave the same record.
// Control: let decodeStopReached name the notice's own issue in place of record.HiddenAncestor.
func TestAStopNoticeWithoutASourceEndsWhereTheNamedOneDoes(t *testing.T) {
	t.Parallel()
	for _, kind := range hiddenStopKinds {
		for logs := range slices.Chunk(append(hiddenStopLogs(longestHiddenStopLog), hiddenStopAgain), 6) {
			t.Run(fmt.Sprintf("%s, %q and on", kind, logs[0]), func(t *testing.T) {
				t.Parallel()
				rig := newHiddenStopRig(t)
				for _, log := range logs {
					events := make([]int, len(log))
					for i := range events {
						events[i] = i + 2
					}
					for _, order := range hiddenStopOrders(events) {
						for _, late := range []bool{false, true} {
							named, hidden := rig.handOver(kind, log, order, late, false), rig.handOver(kind, log, order, late, true)
							if hidden != named {
								t.Errorf("%s, %q, delivered %v, late %t: without a source\n%s\nwant the end of the named stop\n%s", kind, log, order, late, hidden, named)
							}
						}
					}
				}
			})
		}
	}
}

// TestAStopWithoutASourceWakesTheDescendantsOfItsIssue: two stops without a source can be of two
// issues, so a descendant that one of them holds is read again at the next one, as at a stop of
// another named issue.
func TestAStopWithoutASourceWakesTheDescendantsOfItsIssue(t *testing.T) {
	t.Parallel()
	const recipient, below = "LEGION-414", "LEGION-415"
	for _, tc := range []struct {
		name, holder string
		payload      map[string]any
		read         bool
	}{
		{name: "no source, and a stop with no source holds the descendant", holder: record.HiddenAncestor, payload: map[string]any{}, read: true},
		{name: "no source, and a named stop holds the descendant", holder: "OTHER-1", payload: map[string]any{}, read: true},
		{name: "another named source than the one that holds the descendant", holder: "OTHER-1", payload: map[string]any{"by": "OTHER-2", "by_seq": 21}, read: true},
		{name: "control: the named source that holds the descendant", holder: "OTHER-1", payload: map[string]any{"by": "OTHER-1", "by_seq": 21}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seed := record.Issue{Key: recipient, Tree: recipient, Project: "LEGION", Title: recipient, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, seed)
			seed.Key, seed.Title, seed.Parent = below, below, record.ParentOf(recipient)
			putOutboxIssue(t, pool, records, seed)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				_, err := records.MarkStopped(ctx, tx, []string{below}, tc.holder)
				return err
			})
			tc.payload["cause"] = "backlog"
			notice := issueEvent(recipient, 2, intake.StopReachedEventType, dispatch.Actor{Kind: "user", ID: "a-person"}, tc.payload)
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, &nativeStopBoard{events: map[int64]json.RawMessage{1002: notice}}, engine)
			if err := queue.applyStopReached(t.Context(), intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}); err != nil {
				t.Fatal(err)
			}
			if got := queuedRead(queue, below); got != tc.read {
				t.Errorf("the notice has %s read again %t, want %t", below, got, tc.read)
			}
		})
	}
}
