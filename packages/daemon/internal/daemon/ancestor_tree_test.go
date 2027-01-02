package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type chainDispatch struct {
	outboxDispatch
	listed      []dispatch.IssueSummary
	issues      map[string]dispatch.Issue
	failing     string
	gone        string
	reads       map[string]int
	parkedReads map[string]int
}

func (d *chainDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return d.listed, nil
}

func (d *chainDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	if d.reads == nil {
		d.reads = map[string]int{}
	}
	d.reads[key]++
	issue, ok := d.issues[key]
	if key == d.gone {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Message: "Dispatch no longer serves " + key}
	}
	if !ok || key == d.failing {
		return dispatch.Issue{}, errors.New("Dispatch is restarting")
	}
	return issue, nil
}

func (d *chainDispatch) ParkedLabelled(_ context.Context, project string) ([]dispatch.IssueSummary, error) {
	if d.parkedReads == nil {
		d.parkedReads = map[string]int{}
	}
	d.parkedReads[project]++
	if strings.HasPrefix(d.failing, project+"-") {
		return nil, errors.New("Dispatch is restarting")
	}
	var parked []dispatch.IssueSummary
	for _, key := range slices.Sorted(maps.Keys(d.issues)) {
		issue := d.issues[key]
		if !strings.HasPrefix(issue.Key, project+"-") || !issue.HandedOver || !dispatch.Parked(issue.Status) {
			continue
		}
		parked = append(parked, dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Parent: issue.Parent, Rank: issue.Rank,
			HandedOver: issue.HandedOver, Labels: issue.Labels, PrimaryArtifactID: issue.PrimaryArtifactID, LastSeq: issue.LastSeq,
			ResolvedRepo: issue.ResolvedRepo, BlockedBy: issue.BlockedBy})
	}
	return parked, nil
}

func shownUnder(key, status, parent string, handed bool) dispatch.Issue {
	issue := dispatch.Issue{Key: key, Project: string(claim.ProjectOfKey(key)), Status: status, Title: key, Rank: "B", HandedOver: handed, ResolvedRepo: "acme/widgets", LastSeq: 1}
	if parent != "" {
		issue.Parent = &parent
	}
	return issue
}

func recordedOn(key, tree, status string) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: phase.Planning, Generation: 1, Status: status, Rank: "A",
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func parkedIn(key, tree string) record.Issue {
	issue := recordedOn(key, tree, "backlog")
	issue.Phase, issue.Parent, issue.HandedOver = phase.Done, &tree, false
	return issue
}

func TestPrepareReadsTheDispatchChainAboveAParent(t *testing.T) {
	t.Parallel()
	const tree, parent, child, other = "LEGION-168", "LEGION-169", "LEGION-214", "LEGION-170"
	labelled := intake.DispatchIssue{Key: child, Seq: 1, Type: "issue.updated", Status: "todo", Title: child, Parent: parent, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
	unlabelled := labelled
	unlabelled.HandedOver = false
	top := shownUnder(tree, "in_progress", "", true)
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name       string
		recorded   []record.Issue
		shown      []dispatch.Issue
		unlabelled bool
		failing    string
		want       []string
		fails      bool
	}{
		{name: "an unrecorded child under an unrecorded parent of a recorded tree", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", tree, false), top}, want: []string{parent, tree}},
		{name: "a recorded root under an unrecorded parent of a recorded tree", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), recordedOn(child, child, "todo")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", tree, false), top}, want: []string{parent, tree}},
		{name: "a tree two unrecorded ancestors up", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", other, false), shownUnder(other, "backlog", tree, false), top}, want: []string{parent, other, tree}},
		{name: "a chain through a recorded member of a tree to its root", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), parkedIn(other, tree)},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", other, false), shownUnder(other, "backlog", tree, false), top}, want: []string{parent, other, tree}},
		{name: "a recorded member of a tree moved out from under it", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), parkedIn(other, tree)},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", other, false), shownUnder(other, "backlog", "", false)}, want: []string{parent, other}},
		{name: "a recorded parent", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), recordedOn(parent, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "in_progress", tree, true), top}, want: []string{parent, tree}},
		{name: "a child already in its tree", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), recordedOn(child, tree, "todo")},
			shown: []dispatch.Issue{shownUnder(parent, "backlog", tree, false), top}},
		{name: "an unlabelled unrecorded todo", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")}, unlabelled: true,
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, false), shownUnder(parent, "backlog", tree, false), top}, want: []string{parent, tree}},
		{name: "an unlabelled todo recorded as a root", recorded: []record.Issue{recordedOn(tree, tree, "in_progress"), recordedOn(child, child, "todo")}, unlabelled: true,
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, false), shownUnder(parent, "backlog", tree, false), top}},
		{name: "a chain that ends with nothing recorded",
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", "", false)}, want: []string{parent}},
		{name: "a chain that loops", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", other, false), shownUnder(other, "backlog", parent, false)}, want: []string{parent, other}, fails: true},
		{name: "a chain back to the issue", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", child, false)}, want: []string{parent}, fails: true},
		{name: "a failed read of the chain", recorded: []record.Issue{recordedOn(tree, tree, "in_progress")},
			shown: []dispatch.Issue{shownUnder(child, "todo", parent, true), shownUnder(parent, "backlog", tree, false), top}, failing: parent, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), "delete from issues"); err != nil {
				t.Fatalf("clear the recorded issues: %v", err)
			}
			records := record.NewStore()
			for _, issue := range tc.recorded {
				putOutboxIssue(t, pool, records, issue)
			}
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			client := &chainDispatch{issues: map[string]dispatch.Issue{}, failing: tc.failing}
			for _, issue := range tc.shown {
				client.issues[issue.Key] = issue
			}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}
			event := labelled
			if tc.unlabelled {
				event = unlabelled
			}

			got, err := w.prepareRepository(context.Background(), event)
			if tc.fails {
				if err != nil || got.AncestryComplete || len(got.AncestryReads) == 0 ||
					got.AncestryReads[0].Key != child || got.AncestryReads[0].Parent.Value != parent {
					t.Fatalf("prepareRepository = %#v, %v; want the directly observed parent without a certified chain", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got.Ancestry, tc.want) {
				t.Fatalf("prepareRepository = %#v, %v; want Ancestry %q", got, err, tc.want)
			}
			if len(got.AncestryReads) != 0 && !got.AncestryComplete {
				t.Fatalf("prepareRepository = %#v; want a complete read of the prepared chain", got)
			}
		})
	}
}

func TestBootReconcileHoldsATodoUnderAnUnreleasedChildOfALiveTree(t *testing.T) {
	t.Parallel()
	const tree, parent, child = "CAPTURE-168", "CAPTURE-169", "CAPTURE-214"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the boot reconcile's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the boot reconcile's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	records := record.NewStore()
	running := record.Issue{Key: tree, Tree: tree, Project: "CAPTURE", Title: tree, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "A",
		HandedOver: true, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, running, running.Phase); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: tree, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "CAPTURE", tree)
	}); err != nil {
		t.Fatalf("seed the running tree: %v", err)
	}
	under := func(key string) *string { return &key }
	client := &chainDispatch{
		listed: []dispatch.IssueSummary{
			{Key: parent, ResolvedRepo: "sjawhar/legion", Title: parent, Status: "backlog", Parent: under(tree), Rank: "B"},
			{Key: tree, ResolvedRepo: "sjawhar/legion", Title: tree, Status: "in_progress", Rank: "A", HandedOver: true},
			{Key: child, ResolvedRepo: "sjawhar/legion", Title: child, Status: "todo", Parent: under(parent), Rank: "C", HandedOver: true},
		},
		issues: map[string]dispatch.Issue{
			parent: {Key: parent, ResolvedRepo: "sjawhar/legion", Title: parent, Status: "backlog", Parent: under(tree), Rank: "B"},
			child:  {Key: child, ResolvedRepo: "sjawhar/legion", Title: child, Status: "todo", Parent: under(parent), Rank: "C", HandedOver: true},
		},
	}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission}, repositories: newRepositories("CAPTURE", ghrepo.Renames{}),
		dispatch: client, dispatchProject: "CAPTURE", bootID: "ancestor-boot", log: log, consumers: consumers,
	}
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(client.reads) != 0 {
		t.Fatalf("the boot read %v from Dispatch, want nothing: its listing shows every ancestor it walks", client.reads)
	}

	var waiting []string
	var slotted []string
	var got *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, "CAPTURE", issues, nil)
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, issue := range line {
			waiting = append(waiting, issue.Issue.Key)
		}
		for _, slot := range slots {
			slotted = append(slotted, slot.Issue)
		}
		got, err = records.Issue(ctx, tx, child)
		return err
	}); err != nil {
		t.Fatalf("read the records: %v", err)
	}
	if got == nil || got.Tree != child || got.Status != "todo" {
		t.Fatalf("%s = %#v, want it recorded todo as a root of its own", child, got)
	}
	if len(waiting) != 0 || len(slotted) != 1 || slotted[0] != tree {
		t.Fatalf("waiting %q, slots %q; want nothing waiting and only %s slotted", waiting, slotted, tree)
	}
	var starts int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1 and payload->>'tree' = $2`,
		string(claim.RoleArchitect), child).Scan(&starts); err != nil {
		t.Fatalf("count architect starts: %v", err)
	}
	if starts != 0 {
		t.Fatalf("%s has %d architect starts queued, want none while %s runs", child, starts, tree)
	}
}

func TestATodoHeldUnderAnUnreleasedChildQueuesOnceItsParentLeavesTheLiveTree(t *testing.T) {
	t.Parallel()
	const tree, parent, child = "LEGION-168", "LEGION-169", "LEGION-214"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, recordedOn(tree, tree, "in_progress"))
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: tree, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", tree)
	}); err != nil {
		t.Fatalf("seed the running tree: %v", err)
	}
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	client := &chainDispatch{issues: map[string]dispatch.Issue{
		tree:   shownUnder(tree, "in_progress", "", true),
		parent: shownUnder(parent, "backlog", tree, false),
		child:  observedUnder(child, "todo", parent, 2, true),
	}}
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", log)
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: log}
	deliver := func(event intake.DispatchIssue) {
		t.Helper()
		prepared, err := w.prepareRepository(ctx, event)
		if err != nil {
			t.Fatalf("prepare the event of %s: %v", event.Key, err)
		}
		applyFact(t, pool, "dispatch", fmt.Sprintf("%s-%d", event.Key, event.Seq), prepared, engine, admission)
	}
	slotOf := func(key string) bool {
		t.Helper()
		var slotted bool
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			slots, err := records.Slots(ctx, tx)
			slotted = slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
			return err
		}); err != nil {
			t.Fatalf("read the slots: %v", err)
		}
		return slotted
	}

	deliver(intake.DispatchIssue{Key: child, Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: parent, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
	if slotOf(child) {
		t.Fatalf("%s took a slot while its parent %s is an unreleased child of %s", child, parent, tree)
	}

	client.issues[parent] = shownUnder(parent, "backlog", "", false)
	deliver(intake.DispatchIssue{Key: parent, Seq: 3, Type: "issue.updated", Status: "backlog", Title: parent, Rank: "B", ResolvedRepo: "acme/widgets"})
	if !slotOf(child) {
		t.Fatalf("%s holds no slot with one free after its parent %s left the tree of %s: it is held under a tree it is no longer under", child, parent, tree)
	}
}

type ancestryLine struct {
	t       *testing.T
	pool    *store.Pool
	records *record.Postgres
	client  *chainDispatch
	w       *workflowRuntime
	engine  *workflow.Engine
	admit   *admit.Admission
}

func newAncestryLine(t *testing.T, tree string, recorded ...record.Issue) *ancestryLine {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, recordedOn(tree, tree, "in_progress"))
	for _, issue := range recorded {
		putOutboxIssue(t, pool, records, issue)
	}
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: tree, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", tree)
	}); err != nil {
		t.Fatalf("seed the running tree: %v", err)
	}
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	client := &chainDispatch{issues: map[string]dispatch.Issue{tree: shownUnder(tree, "in_progress", "", true)}}
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	return &ancestryLine{t: t, pool: pool, records: records, client: client, engine: engine, admit: admit.New(records, engine, 2, "LEGION", log),
		w: &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: log}}
}

func (l *ancestryLine) deliver(event intake.DispatchIssue) intake.DispatchIssue {
	l.t.Helper()
	prepared := l.applyEvent(event)
	drainFixtureRank(l.t, l.pool, l.admit, l.client, l.engine, l.admit)
	return prepared
}

func (l *ancestryLine) applyEvent(event intake.DispatchIssue) intake.DispatchIssue {
	l.t.Helper()
	prepared, err := l.w.prepareRepository(context.Background(), event)
	if err != nil {
		l.t.Fatalf("prepare the event of %s: %v", event.Key, err)
	}
	if _, err := intake.ApplyFact(context.Background(), l.pool, "dispatch", fmt.Sprintf("%s-%d", event.Key, event.Seq), prepared, l.engine, l.admit); err != nil {
		l.t.Fatalf("apply the event of %s: %v", event.Key, err)
	}
	return prepared
}

func observedUnder(key, status, parent string, seq int64, handed bool) dispatch.Issue {
	issue := shownUnder(key, status, parent, handed)
	issue.LastSeq = seq
	return issue
}

func (l *ancestryLine) queue(key, parent string) intake.DispatchIssue {
	l.t.Helper()
	l.client.issues[key] = observedUnder(key, "todo", parent, 2, true)
	return l.deliver(intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated", Status: "todo", Title: key, Parent: parent, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
}

func (l *ancestryLine) slotted(key string) (bool, *record.Issue) {
	l.t.Helper()
	var slotted bool
	var issue *record.Issue
	if err := store.Transact(context.Background(), l.pool, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := l.records.Slots(context.Background(), tx)
		if err != nil {
			return err
		}
		slotted = slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
		issue, err = l.records.Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		l.t.Fatalf("read the slots and %s: %v", key, err)
	}
	return slotted, issue
}

func (l *ancestryLine) waiting(key string) bool {
	l.t.Helper()
	var waiting bool
	if err := store.Transact(context.Background(), l.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := l.records.Issues(context.Background(), tx)
		if err != nil {
			return err
		}
		slots, err := l.records.Slots(context.Background(), tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(context.Background(), tx, l.records, "LEGION", issues, nil)
		line, _ := record.Waiting(issues, slots, facts)
		waiting = slices.ContainsFunc(line, func(entry record.LineEntry) bool { return entry.Issue.Key == key })
		return err
	}); err != nil {
		l.t.Fatalf("read the waiting line: %v", err)
	}
	return waiting
}

func TestAnAncestryHeldRootQueuesOnceARecordedAncestorLeavesTheLiveTree(t *testing.T) {
	t.Parallel()
	const tree, member, parent, child = "LEGION-168", "LEGION-170", "LEGION-169", "LEGION-214"
	line := newAncestryLine(t, tree, parkedIn(member, tree))
	line.client.issues[member] = shownUnder(member, "backlog", tree, false)
	line.client.issues[parent] = shownUnder(parent, "backlog", member, false)

	line.queue(child, parent)
	if slotted, issue := line.slotted(child); slotted || issue == nil || !slices.Equal(issue.Ancestry, []string{parent, member, tree}) {
		t.Fatalf("%s slotted %v, recorded %#v; want it held under %s, the root its chain reaches through %s", child, slotted, issue, tree, member)
	}

	line.client.issues[member] = shownUnder(member, "backlog", "", false)
	line.deliver(intake.DispatchIssue{Key: member, Seq: 3, Type: "issue.updated", Status: "backlog", Title: member, Rank: "A", ResolvedRepo: "acme/widgets"})
	if slotted, issue := line.slotted(child); !slotted || slices.Contains(issue.Ancestry, tree) {
		t.Fatalf("%s slotted %v, recorded %#v once %s left the tree of %s; want it in the free slot under no tree", child, slotted, issue, member, tree)
	}
}

func TestARereadSkipsARootWhoseChainItCannotRead(t *testing.T) {
	t.Parallel()
	const tree, shared, stuckParent, stuck, movedParent, moved = "LEGION-168", "LEGION-172", "LEGION-169", "LEGION-214", "LEGION-171", "LEGION-215"
	line := newAncestryLine(t, tree)
	line.client.issues[shared] = shownUnder(shared, "backlog", tree, false)
	line.client.issues[stuckParent] = shownUnder(stuckParent, "backlog", shared, false)
	line.client.issues[movedParent] = shownUnder(movedParent, "backlog", shared, false)
	line.queue(stuck, stuckParent)
	line.queue(moved, movedParent)
	for _, key := range []string{stuck, moved} {
		if slotted, issue := line.slotted(key); slotted || issue == nil || !slices.Contains(issue.Ancestry, tree) {
			t.Fatalf("%s slotted %v, recorded %#v; want it held under %s", key, slotted, issue, tree)
		}
	}

	line.client.failing = stuckParent
	line.client.issues[shared] = observedUnder(shared, "backlog", "", 3, false)
	line.applyEvent(intake.DispatchIssue{Key: shared, Seq: 3, Type: "issue.updated", Status: "backlog", Title: shared, Rank: "B", ResolvedRepo: "acme/widgets"})
	answerFixtureRank(t, line.pool, line.admit, line.client, line.engine, line.admit)
	if slotted, issue := line.slotted(moved); !slotted || slices.Contains(issue.Ancestry, tree) {
		t.Fatalf("%s slotted %v, recorded %#v once %s left the tree of %s; want it in the free slot", moved, slotted, issue, shared, tree)
	}
	if slotted, issue := line.slotted(stuck); slotted || !slices.Contains(issue.Ancestry, tree) {
		t.Fatalf("%s slotted %v, recorded %#v; want it still held under %s, its chain unread", stuck, slotted, issue, tree)
	}
}

// TestAMemberEventMovesTheMemberOutOfItsTreeOnlyWhereDispatchsCurrentChainStillPutsItOutside drives
// a running member's event through the regular consumer's prepare and apply while its root is live.
// The event puts the member under an issue of another tree, with that tree's root as the last of its
// ancestors. Where Dispatch's current rows still show that chain, the member leaves and runs as a
// tree of its own at generation 2: that row is the control that this route moves a member at all.
// Where Dispatch shows the new parent back under the member's root since the event, the event's
// ancestors are stale, and the member stays in its tree at generation 1. So it does where Dispatch no
// longer serves an issue on the chain, and where Dispatch's current row of the member, at a later
// sequence than the event with the same parent, has no legion label or is done; a labelled row in
// progress at that sequence is the control that lets it leave. Where a read of the chain fails, the
// prepare fails and the event moves nothing until it is read again.
func TestAMemberEventMovesTheMemberOutOfItsTreeOnlyWhereDispatchsCurrentChainStillPutsItOutside(t *testing.T) {
	t.Parallel()
	const tree, member, elsewhere, elsewhereChild = "LEGION-720", "LEGION-721", "LEGION-730", "LEGION-731"
	for _, tc := range []struct {
		name          string
		under         string
		gone, failing string
		leaves        bool
		current       func(*dispatch.Issue)
	}{
		{name: "an ancestor Dispatch still shows in the other tree", under: elsewhere, leaves: true},
		{name: "an ancestor Dispatch shows back under the member's root since the event", under: tree},
		{name: "an ancestor Dispatch no longer serves", under: elsewhere, gone: elsewhere},
		{name: "an ancestor whose read fails", under: elsewhere, failing: elsewhereChild},
		{name: "an ancestor Dispatch still shows in the other tree, the member's current row at a later sequence labelled in progress", under: elsewhere, leaves: true,
			current: func(row *dispatch.Issue) { row.LastSeq = 3 }},
		{name: "an ancestor Dispatch still shows in the other tree, the member's current row at a later sequence without the legion label", under: elsewhere,
			current: func(row *dispatch.Issue) { row.LastSeq, row.HandedOver = 3, false }},
		{name: "an ancestor Dispatch still shows in the other tree, the member's current row at a later sequence done", under: elsewhere,
			current: func(row *dispatch.Issue) { row.LastSeq, row.Status = 3, record.DoneStatus }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			running := recordedOn(member, tree, "in_progress")
			running.Parent, running.Phase, running.DispatchStatus, running.LastDispatchSeq = new(tree), phase.Implementing, "in_progress", 1
			otherChild := recordedOn(elsewhereChild, elsewhere, "in_progress")
			otherChild.Parent = new(elsewhere)
			line := newAncestryLine(t, tree, running, recordedOn(elsewhere, elsewhere, "in_progress"), otherChild)
			line.w.engine = line.engine
			line.client.issues[member] = observedUnder(member, "in_progress", elsewhereChild, 2, true)
			if tc.current != nil {
				row := line.client.issues[member]
				tc.current(&row)
				line.client.issues[member] = row
			}
			line.client.issues[elsewhereChild] = shownUnder(elsewhereChild, "in_progress", tc.under, true)
			line.client.issues[elsewhere] = shownUnder(elsewhere, "in_progress", "", true)
			line.client.gone, line.client.failing = tc.gone, tc.failing

			event := intake.DispatchIssue{Key: member, Seq: 2, Type: "issue.updated", Status: "in_progress", Title: member, Parent: elsewhereChild,
				ParentKnown: true, Ancestors: []string{elsewhereChild, elsewhere}, AncestorsKnown: true, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
			if tc.failing != "" {
				if _, err := line.w.prepareRepository(context.Background(), event); err == nil {
					t.Fatalf("prepare the event of %s while the read of %s fails = no error; want the read's error", member, tc.failing)
				}
			} else {
				line.deliver(event)
			}

			moved := readIssue(t, line.pool, member)
			if tc.leaves && (moved.Tree != member || moved.Generation != 2) {
				t.Fatalf("%s after its event under %s, which Dispatch still shows under %s = tree %s, generation %d; want its own tree at generation 2",
					member, elsewhereChild, tc.under, moved.Tree, moved.Generation)
			}
			if !tc.leaves && (moved.Tree != tree || moved.Generation != 1) {
				t.Fatalf("%s after its event under %s, where %s = tree %s, generation %d; want it kept in %s at generation 1",
					member, elsewhereChild, tc.name, moved.Tree, moved.Generation, tree)
			}
		})
	}
}

func TestAMemberLeaveWaitsForANewerReadOfAnUnchangedAncestor(t *testing.T) {
	t.Parallel()
	const tree, member, parent = "LEGION-720", "LEGION-721", "LEGION-730"
	running := recordedOn(member, tree, "in_progress")
	running.Parent, running.Phase, running.DispatchStatus, running.LastDispatchSeq = new(tree), phase.Implementing, "in_progress", 1
	line := newAncestryLine(t, tree, running, recordedOn(parent, parent, "backlog"))
	line.w.engine = line.engine
	line.client.issues[member] = observedUnder(member, "in_progress", parent, 2, true)
	line.client.issues[parent] = observedUnder(parent, "backlog", "", 3, false)
	event := intake.DispatchIssue{Key: member, Seq: 2, Type: "issue.updated", Status: "in_progress", Title: member,
		Parent: parent, ParentKnown: true, Ancestors: []string{parent}, AncestorsKnown: true, HandedOver: true, ResolvedRepo: "acme/widgets"}
	ctx := t.Context()
	prepared, err := line.w.withCurrentAncestors(ctx, running, event)
	if err != nil {
		t.Fatal(err)
	}
	if !prepared.AncestryComplete || len(prepared.AncestryReads) != 2 || prepared.AncestryReads[1].Key != parent ||
		prepared.AncestryReads[1].Seq != 3 {
		t.Fatalf("the prepared leave did not read its new parent's revision 3: %+v", prepared.AncestryReads)
	}
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutDispatchIssues(ctx, tx, []record.DispatchReading{
			{Key: parent, Project: running.Project, Seq: 4, Parent: record.Carry("")},
		})
	})
	handlers := admit.Handlers(line.records, running.Project, line.engine, line.admit)
	apply := func(fact intake.DispatchIssue) (intake.Result, error) {
		return intake.ApplyFact(ctx, line.pool, "tree-leave", "member-leaves", intake.TreeLeave{Issue: fact}, handlers...)
	}
	if got, err := apply(prepared); err == nil || got.Duplicate {
		t.Fatalf("an outdated ancestor read spent the tree leave: %+v, %v", got, err)
	}
	if got := readIssue(t, line.pool, member); got == nil || got.Tree != tree || got.Generation != 1 {
		t.Fatalf("the uncertified move wrote the member: %+v", got)
	}
	line.client.issues[parent] = observedUnder(parent, "backlog", "", 4, false)
	prepared, err = line.w.withCurrentAncestors(ctx, running, event)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := apply(prepared); err != nil || got.Duplicate {
		t.Fatalf("the same event could not be applied with the current chain: %+v, %v", got, err)
	}
	if got := readIssue(t, line.pool, member); got == nil || got.Tree != member || got.Generation != 2 ||
		intake.ParentKey(got.Parent) != parent {
		t.Fatalf("the retried event did not move the member out of %s: %+v", tree, got)
	}
}

func TestARootHeldPastAParkedRootOnItsChainTakesNoSlot(t *testing.T) {
	t.Parallel()
	const tree, parked, parent, child = "LEGION-168", "LEGION-180", "LEGION-169", "LEGION-214"
	for _, tc := range []struct {
		name, under string
		want        []string
	}{
		{name: "an unrecorded parent under the parked root", under: parent, want: []string{parent, parked, tree}},
		{name: "the parked root as its parent", under: parked, want: []string{parked, tree}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := recordedOn(parked, parked, "backlog")
			root.Phase, root.Parent = phase.Done, record.ParentOf(tree)
			line := newAncestryLine(t, tree, root)
			line.client.issues[parked] = shownUnder(parked, "backlog", tree, false)
			line.client.issues[parent] = shownUnder(parent, "backlog", parked, false)

			line.queue(child, tc.under)
			if slotted, issue := line.slotted(child); slotted || issue == nil || issue.Status != "todo" || !slices.Equal(issue.Ancestry, tc.want) || line.waiting(child) {
				t.Fatalf("%s slotted %v, waiting %v, recorded %#v; want it held out of the line with chain %v, under %s past %s", child, slotted, line.waiting(child), issue, tc.want, tree, parked)
			}
		})
	}
}

func TestARereadReadsOnlyTheRootsWhoseChainHoldsTheEventsIssue(t *testing.T) {
	t.Parallel()
	const tree, movedParent, moved, keptParent, kept, unrelated = "LEGION-168", "LEGION-171", "LEGION-215", "LEGION-169", "LEGION-214", "LEGION-300"
	ctx := context.Background()
	line := newAncestryLine(t, tree)
	line.client.issues[movedParent] = shownUnder(movedParent, "backlog", tree, false)
	line.client.issues[keptParent] = shownUnder(keptParent, "backlog", tree, false)
	line.queue(moved, movedParent)
	line.queue(kept, keptParent)

	line.client.reads = nil
	prepared, err := line.w.prepareRepository(ctx, intake.DispatchIssue{Key: unrelated, Seq: 4, Type: "issue.updated", Status: "backlog", Title: unrelated, Parent: tree, Rank: "C", ResolvedRepo: "acme/widgets"})
	if err != nil || prepared.Reread != nil || len(line.client.reads) != 0 {
		t.Fatalf("an unrelated issue's event prepared as %#v, %v, reading %v from Dispatch; want no Reread and no read", prepared, err, line.client.reads)
	}

	line.client.issues[movedParent] = shownUnder(movedParent, "todo", "", true)
	line.client.reads = nil
	observed, err := line.w.prepareObserved(ctx, intake.ObservedIssue(line.client.issues[movedParent]))
	if err != nil || observed.Reread != nil || line.client.reads[movedParent] != 0 {
		t.Fatalf("release_children's view of %s prepared as %#v, %v, reading %v from Dispatch; want no chain read again", movedParent, observed, err, line.client.reads)
	}

	line.client.reads = nil
	prepared, err = line.w.prepareRepository(ctx, intake.DispatchIssue{Key: movedParent, Seq: 3, Type: "issue.updated", Status: "todo", Title: movedParent, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
	if err != nil || len(prepared.Reread) != 1 || !slices.Equal(prepared.Reread[moved].Chain, []string{movedParent}) {
		t.Fatalf("%s's event prepared as %#v, %v; want only %s read again, under %s alone", movedParent, prepared, err, moved, movedParent)
	}
	if line.client.reads[keptParent] != 0 {
		t.Fatalf("%s's event read %v from Dispatch; want nothing of %s, whose chain does not hold it", movedParent, line.client.reads, kept)
	}
}

func TestAStaleEventOfAMovedAncestorBringsBackNoAncestryHold(t *testing.T) {
	t.Parallel()
	const tree, other, member, parent, child = "LEGION-168", "LEGION-190", "LEGION-170", "LEGION-169", "LEGION-214"
	line := newAncestryLine(t, tree, parkedIn(member, tree), recordedOn(other, other, "in_progress"))
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), line.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := line.records.PutSlot(context.Background(), tx, record.Slot{Issue: other, Index: 1, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", other)
	}); err != nil {
		t.Fatalf("fill the second slot: %v", err)
	}
	line.client.issues[member] = shownUnder(member, "backlog", tree, false)
	line.client.issues[parent] = shownUnder(parent, "backlog", member, false)
	line.queue(child, parent)
	if _, issue := line.slotted(child); issue == nil || !slices.Contains(issue.Ancestry, tree) || line.waiting(child) {
		t.Fatalf("%s recorded %#v; want it held under %s", child, issue, tree)
	}

	line.client.issues[member] = observedUnder(member, "backlog", "", 5, false)
	line.deliver(intake.DispatchIssue{Key: member, Seq: 5, Type: "issue.updated", Status: "backlog", Title: member, Rank: "A", ResolvedRepo: "acme/widgets"})
	if _, issue := line.slotted(child); slices.Contains(issue.Ancestry, tree) || !line.waiting(child) {
		t.Fatalf("%s recorded %#v once %s left the tree of %s; want it waiting under no live root", child, issue, member, tree)
	}

	line.deliver(intake.DispatchIssue{Key: member, Seq: 4, Type: "issue.updated", Status: "backlog", Title: member, Parent: tree, Rank: "A", ResolvedRepo: "acme/widgets"})
	if _, issue := line.slotted(child); slices.Contains(issue.Ancestry, tree) || !line.waiting(child) {
		t.Fatalf("%s recorded %#v after %s's stale event at sequence 4; want it still waiting under no live root", child, issue, member)
	}
}

func TestAnAncestorsEventRereadsAQueuedRootsCurrentDispatchParent(t *testing.T) {
	t.Parallel()
	const tree, oldParent, newParent, intermediate, child = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-171", "LEGION-214"
	line := newAncestryLine(t, tree)
	line.client.issues[oldParent] = shownUnder(oldParent, "backlog", tree, false)
	line.client.issues[newParent] = shownUnder(newParent, "backlog", "", false)
	line.client.issues[intermediate] = shownUnder(intermediate, "backlog", tree, false)
	line.queue(child, oldParent)
	if slotted, issue := line.slotted(child); slotted || issue == nil || !slices.Equal(issue.Ancestry, []string{oldParent, tree}) {
		t.Fatalf("queued issue %s: slot=%v issue=%+v; want it held under %s", child, slotted, issue, tree)
	}
	var pendingAt time.Time
	if err := line.pool.QueryRow(t.Context(), `insert into child_release_retries
		(issue, dispatch_seq, attempts, next_at) values ($1, 2, 2, now()) returning next_at`, child).Scan(&pendingAt); err != nil {
		t.Fatalf("retain the pending retry the old daemon left for %s: %v", child, err)
	}

	oldRead := intake.DispatchIssue{Key: oldParent, Seq: 3, Type: "issue.updated", Status: "backlog", Title: oldParent,
		Parent: tree, Rank: "B", ResolvedRepo: "acme/widgets",
		Reread: map[string]intake.AncestryRead{child: {
			Seq: 1, Parent: newParent, Chain: []string{newParent},
			Parents: []record.DispatchReading{
				{Key: child, Project: "LEGION", Seq: 1, Parent: record.Carry(newParent)},
				{Key: newParent, Project: "LEGION", Seq: 1, Parent: record.Carry("")},
			},
		}}}
	if _, err := intake.ApplyFact(t.Context(), line.pool, "dispatch", "older-root-read", oldRead, line.engine, line.admit); err != nil {
		t.Fatalf("apply the old ancestry read: %v", err)
	}
	if slotted, issue := line.slotted(child); slotted || issue == nil || !slices.Equal(issue.Ancestry, []string{oldParent, tree}) {
		t.Fatalf("an older read changed the queued issue %s: slot=%v issue=%+v", child, slotted, issue)
	}

	line.client.issues[child] = observedUnder(child, "todo", newParent, 3, true)
	line.client.issues[oldParent] = observedUnder(oldParent, "backlog", intermediate, 4, false)
	event := intake.DispatchIssue{Key: oldParent, Seq: 4, Type: "issue.updated", Status: "backlog",
		Title: oldParent, Parent: intermediate, Rank: "B", ResolvedRepo: "acme/widgets"}
	line.deliver(event)
	line.deliver(event)

	slotted, issue := line.slotted(child)
	if issue == nil || intake.ParentKey(issue.Parent) != newParent ||
		slotted && len(issue.Ancestry) != 0 || !slotted && (!slices.Equal(issue.Ancestry, []string{newParent}) || !line.waiting(child)) {
		t.Fatalf("after the old ancestor's event and replay, %s has slot=%v issue=%+v; want current parent %s and admission without the former hold under %s",
			child, slotted, issue, newParent, tree)
	}
	var revision int64
	var attempts int
	var nextAt time.Time
	var exhausted bool
	if err := line.pool.QueryRow(t.Context(), `select dispatch_seq, attempts, next_at, exhausted from child_release_retries where issue = $1`,
		child).Scan(&revision, &attempts, &nextAt, &exhausted); err != nil || revision != 2 || attempts != 2 || !nextAt.Equal(pendingAt) || exhausted {
		t.Fatalf("the old daemon's retry for %s has sequence=%d attempts=%d next=%v exhausted=%v, error=%v; want the original pending retry",
			child, revision, attempts, nextAt, exhausted, err)
	}
}

func TestAPublishedAncestorMoveFencesAQueuedRootBeforeTheMirrorFolds(t *testing.T) {
	t.Parallel()
	const tree, parent, cue, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-214"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 2
	queued.Parent, queued.Ancestry = record.ParentOf(parent), []string{parent, cue, tree}
	line := newAncestryLine(t, tree, parkedIn(parent, tree), queued)
	w := line.w
	w.dispatchProject, w.engine, w.admission = queued.Project, line.engine, line.admit
	w.handlers = admit.Handlers(line.records, queued.Project, line.engine, line.admit)
	line.client.issues[root] = observedUnder(root, "todo", parent, 2, true)
	line.client.issues[parent] = observedUnder(parent, "backlog", tree, 4, false)
	ctx := t.Context()
	captured, err := w.prepareRepository(ctx, intake.DispatchIssue{Key: cue, Seq: 3, Type: "issue.updated", Status: "backlog", Title: cue,
		Rank: "B", ResolvedRepo: "acme/widgets"})
	if err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutDispatchIssues(ctx, tx, []record.DispatchReading{
			{Key: parent, Project: queued.Project, Seq: 4, Parent: record.Carry(tree)},
		}); err != nil {
			return err
		}
		generation, err := records.BeginDispatchRecovery(ctx, tx, queued.Project, "new parent")
		if err != nil {
			return err
		}
		if err := records.StageDispatchRecovery(ctx, tx, generation, []record.DispatchReading{
			{Key: parent, Project: queued.Project, Seq: 5, Status: record.Carry("backlog"), Parent: record.Carry("")},
		}); err != nil {
			return err
		}
		if err := records.PublishDispatchRecovery(ctx, tx, generation); err != nil {
			return err
		}
		rows, err := records.DispatchIssuesOf(ctx, tx, []string{parent})
		if err != nil || len(rows) != 1 || rows[0].Parent != "" {
			t.Fatalf("published recovery for %s = %+v, %v; want no parent before folding", parent, rows, err)
		}
		return nil
	})
	for range 2 {
		if _, err := intake.ApplyFact(ctx, line.pool, "dispatch", "former-ancestor-before-fold", captured, w.handlers...); err != nil {
			t.Fatal(err)
		}
	}
	if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 || startIntentsFor(t, line, root) != 0 {
		t.Fatalf("a stale chain under %s took a slot or started %s: slot=%v, issue=%+v", tree, root, slotted, got)
	}
	if owed, paid, _ := w.admission.OwedPasses(); owed <= paid {
		t.Fatalf("a published newer edge leaves %d passes owed and %d paid, want a reread still owed", owed, paid)
	}

	line.client.issues[parent] = observedUnder(parent, "backlog", "", 5, false)
	applyOwed(t, w, "published-parent-read")
	answerFixtureRank(t, line.pool, w.admission, line.client, w.handlers...)
	if slotted, got := line.slotted(root); !slotted || got == nil || got.Tree != root || got.Generation != 1 ||
		intake.ParentKey(got.Parent) != parent || got.LastDispatchSeq != 2 || startIntentsFor(t, line, root) != 1 {
		t.Fatalf("after rereading the newer edge %s has slot=%v issue=%+v, want one independent start with parent %s", root, slotted, got, parent)
	}
}

func TestAQueuedRootsNewDirectParentAndTodoSurviveAnOlderAncestorRead(t *testing.T) {
	t.Parallel()
	const tree, parent, root = "LEGION-168", "LEGION-169", "LEGION-214"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.Rank, queued.LastDispatchSeq = phase.Admitted, "todo", "B", 2
	line := newAncestryLine(t, tree, parkedIn(parent, tree), queued)
	w := line.w
	w.dispatchProject, w.engine, w.admission = queued.Project, line.engine, line.admit
	w.handlers = admit.Handlers(line.records, queued.Project, line.engine, line.admit)
	ctx := t.Context()
	line.client.issues[parent] = observedUnder(parent, "backlog", "", 4, false)
	line.client.issues[root] = observedUnder(root, "todo", parent, 6, true)
	captured, err := w.prepareRepository(ctx, intake.DispatchIssue{Key: root, Seq: 6, Type: "issue.updated", Status: "todo", Title: "Returned to todo",
		Parent: parent, Rank: "B", HandedOver: true, StatusChanged: true, ResolvedRepo: "acme/widgets"})
	if err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutDispatchIssues(ctx, tx, []record.DispatchReading{
			{Key: parent, Project: queued.Project, Seq: 5, Parent: record.Carry(tree)},
		})
	})
	if _, err := intake.ApplyFact(ctx, line.pool, "dispatch", "queued-root-moved-and-returned", captured, w.handlers...); err != nil {
		t.Fatal(err)
	}
	if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 ||
		intake.ParentKey(got.Parent) != parent || got.LastDispatchSeq != 6 || got.TodoMoveSeq != 6 || startIntentsFor(t, line, root) != 0 {
		t.Fatalf("the stale chain left %s with slot=%v issue=%+v, want the new direct parent and todo without a start", root, slotted, got)
	}
	if owed, paid, _ := w.admission.OwedPasses(); owed <= paid {
		t.Fatalf("a stale chain leaves %d passes owed and %d paid, want a reread still owed", owed, paid)
	}

	w.admission = admit.New(line.records, w.engine, 2, queued.Project, quietLogger())
	w.handlers = admit.Handlers(line.records, queued.Project, w.engine, w.admission)
	applyOwed(t, w, "stale-parent-read-after-restart")
	if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 || startIntentsFor(t, line, root) != 0 {
		t.Fatalf("after restart an uncertified chain left %s with slot=%v issue=%+v, want no adoption or start", root, slotted, got)
	}
	line.client.issues[parent] = observedUnder(parent, "backlog", tree, 5, false)
	applyOwed(t, w, "current-parent-read-after-restart")
	if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != tree || got.Generation != 2 ||
		intake.ParentKey(got.Parent) != parent || got.LastDispatchSeq != 6 || startIntentsFor(t, line, root) != 1 {
		t.Fatalf("without another event %s has slot=%v issue=%+v, want one adoption and child start in %s", root, slotted, got, tree)
	}
}

func TestAQueuedLeaverKeepsReadingItsParentDuringDispatchTesting(t *testing.T) {
	t.Parallel()
	const tree, root, former, current = "LEGION-168", "LEGION-214", "LEGION-169", "LEGION-170"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Testing, "testing", 6
	queued.Parent = record.ParentOf(former)
	line := newAncestryLine(t, tree, queued)
	w := line.w
	w.admission, w.engine, w.dispatchProject = line.admit, line.engine, queued.Project
	w.handlers = admit.Handlers(line.records, queued.Project, w.engine, w.admission)
	line.client.issues[root] = observedUnder(root, "testing", current, 7, true)
	line.client.issues[current] = observedUnder(current, "backlog", "", 7, false)
	applyOwed(t, w, "refresh the parent of work that left its tree during testing")
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != root || got.Generation != queued.Generation ||
		got.DispatchStatus != "testing" || intake.ParentKey(got.Parent) != current || got.LastDispatchSeq != 6 {
		t.Fatalf("the owed pass did not keep the work and its current Dispatch parent: %+v", got)
	}
}

func TestAReservedTodoDoesNotWriteUntilItsParentageRecertifies(t *testing.T) {
	t.Parallel()
	const tree, parent, root = "LEGION-168", "LEGION-169", "LEGION-214"
	queued := recordedOn(root, root, "todo")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "todo", 6
	queued.Parent = record.ParentOf(parent)
	line := newAncestryLine(t, tree, queued)
	w := line.w
	w.dispatchProject, w.engine = queued.Project, line.engine
	line.client.issues[root] = observedUnder(root, "todo", parent, 6, true)
	line.client.issues[parent] = observedUnder(parent, "backlog", "", 5, false)
	var reservation record.SlotReservation
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var err error
		reservation, err = records.ReserveAdmissionSlot(ctx, tx, queued, record.Slot{Issue: root, Index: 1, AdmittedAt: time.Now()}, 7, true)
		if err != nil {
			return err
		}
		return records.PutDispatchIssues(ctx, tx, []record.DispatchReading{
			{Key: parent, Project: queued.Project, Seq: 5, Parent: record.Carry("")},
		})
	})
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		writes.Add(1)
		var body struct {
			Status      string `json:"status"`
			ExpectedSeq int64  `json:"expected_sequence"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil || request.Method != http.MethodPatch ||
			request.URL.Path != "/api/v2/issues/"+root || body.Status != "in_progress" || body.ExpectedSeq != 7 {
			t.Errorf("reservation sent %s %s with %+v (%v), want the fenced Todo write of %s", request.Method, request.URL.Path, body, err, root)
			response.WriteHeader(http.StatusBadRequest)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		response.Header().Set(dispatch.IdempotencyKeyHeader, request.Header.Get(dispatch.IdempotencyKeyHeader))
		fmt.Fprintf(response, `{"key":%q,"status":"in_progress","last_seq":8,"admission_checked":true,"labels":["legion"]}`, root)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	if revision, err := w.taskGrantRevision(t.Context(), client, reservation); err == nil || revision != 0 || writes.Load() != 0 {
		t.Fatalf("a parent read older than the reservation allowed its status write: revision=%d, writes=%d, err=%v", revision, writes.Load(), err)
	}
	line.client.issues[root] = observedUnder(root, "todo", parent, 7, true)
	line.client.issues[parent] = observedUnder(parent, "backlog", tree, 4, false)
	if revision, err := w.taskGrantRevision(t.Context(), client, reservation); err == nil || revision != 0 || writes.Load() != 0 {
		t.Fatalf("older ancestry allowed the reserved status write: revision=%d, writes=%d, err=%v", revision, writes.Load(), err)
	}
	line.client.issues[parent] = observedUnder(parent, "backlog", tree, 6, false)
	line.admit.UseTaskGrantFence(func(ctx context.Context, r record.SlotReservation) (int64, error) {
		return w.taskGrantRevision(ctx, client, r)
	})
	checked, _, err := line.admit.ReadTaskGrantChecks(t.Context(), []record.SlotReservation{reservation})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TransactAdmission(checked, line.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := line.admit.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	kept, err := store.ReadOnly(checked, line.pool, "read the reservation after the refusal", line.records.SlotReservations)
	if err != nil || len(kept) != 0 || writes.Load() != 0 {
		t.Fatalf("the live ancestor left reservations %+v and %d status writes: %v", kept, writes.Load(), err)
	}
	line.client.issues[parent] = observedUnder(parent, "backlog", "", 7, false)
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var err error
		reservation, err = records.ReserveAdmissionSlot(ctx, tx, queued, record.Slot{Issue: root, Index: 1, AdmittedAt: time.Now()}, 7, true)
		return err
	})
	if revision, err := w.taskGrantRevision(t.Context(), client, reservation); err != nil || revision != 8 || writes.Load() != 1 {
		t.Fatalf("fresh ancestry did not allow a new reservation: revision=%d, writes=%d, err=%v", revision, writes.Load(), err)
	}
}

func TestAFirstArchitectWaitsForParentageAsNewAsItsAdmission(t *testing.T) {
	t.Parallel()
	const tree, root = "LEGION-168", "LEGION-214"
	queued := recordedOn(root, root, "in_progress")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "in_progress", 6
	line := newAncestryLine(t, tree, queued)
	seedCatchUp(t, line.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 1, AdmittedAt: time.Now()})
	})
	w := line.w
	w.dispatchProject = queued.Project
	w.taskIssues = &taskIssueQueue{client: linkedRootSnapshot{answer: dispatch.WorkflowSnapshot{
		Issue: root, Project: queued.Project, Open: true, Labeled: true, Status: "in_progress", Revision: 7,
	}}}
	current := supervise.Claim{Token: mustClaimToken(t, root, claim.RoleArchitect), Issue: root, Tree: root, Role: claim.RoleArchitect}
	line.client.issues[root] = observedUnder(root, "in_progress", "", 6, true)
	if err := w.checkArchitectProcessStart(t.Context(), current); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("the architect was allowed to start with older parentage: %v", err)
	}
	line.client.issues[root] = observedUnder(root, "in_progress", "", 7, true)
	if err := w.checkArchitectProcessStart(t.Context(), current); err != nil {
		t.Fatalf("the matching current parent and admission do not allow the architect to start: %v", err)
	}
}

func TestAFirstArchitectOnOlderDispatchNeedsCurrentParentage(t *testing.T) {
	t.Parallel()
	const tree, root, other = "LEGION-168", "LEGION-214", "LEGION-170"
	queued := recordedOn(root, tree, "in_progress")
	queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "in_progress", 6
	queued.Parent = record.ParentOf(tree)
	line := newAncestryLine(t, tree, queued)
	line.client.issues[other] = observedUnder(other, "in_progress", "", 8, true)
	w := line.w
	w.dispatchProject = queued.Project
	current := supervise.Claim{Token: mustClaimToken(t, root, claim.RoleArchitect), Issue: root, Tree: tree, Role: claim.RoleArchitect}
	noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}
	for _, tc := range []struct {
		name, parent, status, unreadable string
		workflowErr                      error
		starts                           bool
	}{
		{name: "unchanged owner", parent: tree, status: "in_progress", workflowErr: noRoute, starts: true},
		{name: "moved to another owner", parent: other, status: "in_progress", workflowErr: noRoute},
		{name: "held by Dispatch", parent: tree, status: "backlog", workflowErr: noRoute},
		{name: "ancestor read failed", parent: tree, status: "in_progress", unreadable: tree, workflowErr: noRoute},
		{name: "workflow read failed", parent: tree, status: "in_progress", workflowErr: errors.New("Dispatch is restarting")},
		{name: "isolated without a reader", starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line.client.issues[root] = observedUnder(root, tc.status, tc.parent, 8, true)
			line.client.failing = tc.unreadable
			w.taskIssues = &taskIssueQueue{}
			if tc.workflowErr != nil {
				w.taskIssues.client = linkedRootSnapshot{err: tc.workflowErr}
			} else {
				w.dispatch = nil
			}
			err := w.checkArchitectProcessStart(t.Context(), current)
			if tc.starts {
				if err != nil {
					t.Fatalf("the first architect waited despite valid placement: %v", err)
				}
			} else if !errors.Is(err, supervise.ErrLaunchWaits) {
				t.Fatalf("the first architect was allowed to start without current Dispatch authority: %v", err)
			}
		})
	}
}

type architectAdmissionBoard struct {
	*chainDispatch
	dispatch.TaskIssueClient
	mu        sync.Mutex
	snapshots []int64
	parentage []int64
	current   dispatch.Issue
	next      dispatch.Issue
}

func (b *architectAdmissionBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row := b.current
	b.snapshots = append(b.snapshots, row.LastSeq)
	if len(b.snapshots) == 2 {
		b.current = b.next
	}
	return dispatch.WorkflowSnapshot{
		Issue: row.Key, Project: row.Project, Open: true, Labeled: row.HandedOver, Status: row.Status, Revision: row.LastSeq,
	}, nil
}

func (b *architectAdmissionBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if key != b.current.Key {
		return b.chainDispatch.IssueRow(ctx, key)
	}
	b.parentage = append(b.parentage, b.current.LastSeq)
	return b.current, nil
}

func TestAFirstArchitectStartsOnlyWithOneCurrentDispatchRevision(t *testing.T) {
	t.Parallel()
	const tree, root = "LEGION-168", "LEGION-214"
	for _, tc := range []struct {
		name, status string
		labeled      bool
	}{
		{name: "Backlog", status: "backlog", labeled: true},
		{name: "label removal", status: "in_progress"},
		{name: "unrelated edit", status: "in_progress", labeled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			queued := recordedOn(root, root, "in_progress")
			queued.Phase, queued.DispatchStatus, queued.LastDispatchSeq = phase.Admitted, "in_progress", 6
			line := newAncestryLine(t, tree, queued)
			holdSlot(t, line.pool, root)
			claims := outboxTreeStore(t, line.pool, root)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			onTheClaimsStore(sup, claims, false)
			board := &architectAdmissionBoard{
				chainDispatch: line.client,
				current:       observedUnder(root, "in_progress", "", 7, true),
				next:          observedUnder(root, tc.status, "", 8, tc.labeled),
			}
			w := line.w
			w.dispatch, w.dispatchProject = board, queued.Project
			w.taskIssues = &taskIssueQueue{client: board}
			sup.deps.CheckProcessStart = w.checkArchitectProcessStart
			runner := &outbox{
				dispatchProject: queued.Project, pool: line.pool, records: line.records, supervisor: sup, trees: claims,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), dispatch: board, now: time.Now, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root}, nil
				}},
			}
			row := mustOutboxRow(t, root, record.SuperviseRequest{
				Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: queued.Generation,
			}, time.Now())
			firstErr := runner.execute(ctx, row)
			board.mu.Lock()
			snapshots, parentage := slices.Clone(board.snapshots), slices.Clone(board.parentage)
			board.mu.Unlock()
			if !slices.Equal(snapshots, []int64{7, 7}) || !slices.Equal(parentage, []int64{8}) {
				t.Fatalf("did not reach the final launch with split Dispatch revisions: workflow=%v, parentage=%v, err=%v", snapshots, parentage, firstErr)
			}
			if got := len(rt.CallsOf("Spawn")); got != 0 {
				t.Fatalf("started %d architects using workflow revision 7 and parentage revision 8", got)
			}
			token := mustClaimToken(t, root, claim.RoleArchitect)
			machine, found := sup.Machine(token)
			if !found || machine.Claim().Locator != nil {
				t.Fatalf("refused first start did not leave an unlaunched claim: found=%t", found)
			}
			if tc.status != "in_progress" || !tc.labeled {
				return
			}
			if !machine.RetryWaitingLaunch() {
				t.Fatal("the first launch is not waiting for a current Dispatch read")
			}
			testwait.Eventually(t, "the matching Dispatch revision to start the architect", func() bool {
				return machine.Claim().Locator != nil
			})
			if got := len(rt.CallsOf("Spawn")); got != 1 {
				t.Fatalf("matching Dispatch revision 8 started %d architects, want one", got)
			}
		})
	}
}

func startIntentsFor(t *testing.T, line *ancestryLine, issue string) int {
	t.Helper()
	var starts int
	if err := line.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, issue, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	return starts
}

func admissionFixtureParents(t *testing.T, ctx context.Context, pool *store.Pool, keys []string) context.Context {
	t.Helper()
	rows, err := store.ReadOnly(ctx, pool, "read the admission fixture's issue rows", record.NewStore().Issues)
	if err != nil {
		t.Fatal(err)
	}
	dispatchRows := make(map[string]dispatch.Issue, len(rows))
	roots := make([]record.Issue, 0, len(keys))
	for _, row := range rows {
		status := row.DispatchStatus
		if status == "" {
			status = row.Status
		}
		dispatchRows[row.Key] = observedUnder(row.Key, status, intake.ParentKey(row.Parent), max(row.LastDispatchSeq, 1), row.HandedOver)
		if slices.Contains(keys, row.Key) {
			roots = append(roots, row)
		}
	}
	w := workflowRuntime{dispatch: &chainDispatch{issues: dispatchRows}, log: quietLogger()}
	return admit.WithQueuedRootReads(ctx, w.readQueuedRootParents(ctx, make(ancestry), roots))
}

func TestAQueuedRootsNewestParentReadSurvivesBothApplyOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		order           [2]int
		returnsToParent bool
		lifecycleFirst  bool
	}{
		{name: "newer then older", order: [2]int{1, 0}},
		{name: "older then newer", order: [2]int{0, 1}, lifecycleFirst: true},
		{name: "newer unchanged then older", order: [2]int{1, 0}, returnsToParent: true, lifecycleFirst: true},
		{name: "older then newer unchanged", order: [2]int{0, 1}, returnsToParent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const tree, original, former, current, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-171", "LEGION-214"
			line := newAncestryLine(t, tree)
			for _, parent := range []string{original, former, current} {
				line.client.issues[parent] = shownUnder(parent, "backlog", tree, false)
			}
			line.queue(root, original)
			ctx := t.Context()
			applyLifecycle := func() {
				t.Helper()
				line.applyEvent(intake.DispatchIssue{Key: root, Seq: 3, Type: "issue.updated", Status: "todo",
					Title: "Returned to todo", Parent: original, Rank: "B", HandedOver: true,
					StatusChanged: true, ResolvedRepo: "acme/widgets"})
			}
			if tc.lifecycleFirst {
				applyLifecycle()
			}
			prepare := func(parent string, revision int64) intake.DispatchIssue {
				t.Helper()
				line.client.issues[root] = observedUnder(root, "todo", parent, revision, true)
				event := intake.DispatchIssue{Key: original, Seq: revision, Type: "issue.updated", Status: "backlog", Title: original,
					Parent: tree, Rank: "B", ResolvedRepo: "acme/widgets"}
				fact, err := line.w.prepareRepository(ctx, event)
				if err != nil {
					t.Fatalf("prepare revision %d: %v", revision, err)
				}
				return fact
			}
			want := current
			if tc.returnsToParent {
				want = original
			}
			facts := [2]intake.DispatchIssue{prepare(former, 4), prepare(want, 5)}
			for _, i := range tc.order {
				if result, err := intake.ApplyFact(ctx, line.pool, "dispatch", fmt.Sprintf("queued-root-parent-%d", i),
					facts[i], line.engine, line.admit); err != nil || result.Refusal != nil {
					t.Fatalf("apply revision %d: %+v, %v", facts[i].Seq, result, err)
				}
			}
			var lifeSeq int64 = 2
			if tc.lifecycleFirst {
				lifeSeq = 3
			}
			if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root ||
				intake.ParentKey(got.Parent) != want || !slices.Equal(got.Ancestry, []string{want, tree}) || got.LastDispatchSeq != lifeSeq {
				t.Fatalf("after both reads %s has slot=%v issue=%+v, want parent %s and lifecycle sequence %d", root, slotted, got, want, lifeSeq)
			}
			if tc.lifecycleFirst {
				if got := readIssue(t, line.pool, root); got == nil || got.LastDispatchSeq != 3 || got.TodoMoveSeq != 3 {
					t.Fatalf("after the todo move %s = %+v, want the move recorded at sequence 3", root, got)
				}
			}

			snapshot := intake.DispatchIssue{Key: root, Seq: 4, Listed: true, Status: "todo", Title: "Snapshot title",
				Parent: former, Ancestry: []string{former, tree}, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}
			if err := store.Transact(ctx, line.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := line.admit.Reconcile(ctx, tx, []intake.DispatchIssue{snapshot}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
				return err
			}); err != nil {
				t.Fatalf("reconcile the older full snapshot: %v", err)
			}
			if !tc.lifecycleFirst {
				applyLifecycle()
			}
			if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root || got.Generation != 1 ||
				got.LastDispatchSeq != 4 || got.TodoMoveSeq != 3 || got.Title != "Snapshot title" ||
				intake.ParentKey(got.Parent) != want || !slices.Equal(got.Ancestry, []string{want, tree}) {
				t.Fatalf("after the older full snapshot %s has slot=%v issue=%+v, want its title and sequence but parent %s", root, slotted, got, want)
			}
		})
	}
}

func TestAQueuedRootsChainDoesNotRegressAtTheSameRootRevision(t *testing.T) {
	t.Parallel()
	for _, newestFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(newestFirst), func(t *testing.T) {
			t.Parallel()
			const tree, parent, former, current, root = "LEGION-168", "LEGION-169", "LEGION-170", "LEGION-171", "LEGION-214"
			line := newAncestryLine(t, tree)
			line.client.issues[parent] = observedUnder(parent, "backlog", tree, 1, false)
			line.client.issues[former] = observedUnder(former, "backlog", tree, 1, false)
			line.client.issues[current] = observedUnder(current, "backlog", tree, 1, false)
			line.queue(root, parent)
			ctx := t.Context()
			prepare := func(ancestor string, seq int64) intake.DispatchIssue {
				t.Helper()
				line.client.issues[parent] = observedUnder(parent, "backlog", ancestor, seq, false)
				fact, err := line.w.prepareRepository(ctx, intake.DispatchIssue{Key: parent, Seq: seq, Type: "issue.updated",
					Status: "backlog", Title: parent, Parent: ancestor, Rank: "B", ResolvedRepo: "acme/widgets"})
				if err != nil {
					t.Fatalf("prepare the event of the parent at %d: %v", seq, err)
				}
				return fact
			}
			older := prepare(former, 4)
			listing, err := line.w.prepareListed(ctx, map[string]*record.Issue{root: readIssue(t, line.pool, root)},
				make(ancestry), intake.DispatchIssue{Key: root, Seq: 2, Listed: true,
					Status: "todo", Title: "Listed root", Parent: parent, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"}, false)
			if err != nil {
				t.Fatalf("prepare the listing against the older chain: %v", err)
			}
			pair := []intake.DispatchIssue{older, prepare(current, 5)}
			if newestFirst {
				slices.Reverse(pair)
			}
			for _, fact := range pair {
				if _, err := intake.ApplyFact(ctx, line.pool, "dispatch", fmt.Sprintf("ancestor-%d", fact.Seq),
					fact, line.engine, line.admit); err != nil {
					t.Fatalf("apply the event of the parent at %d: %v", fact.Seq, err)
				}
			}
			if err := store.Transact(ctx, line.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := line.admit.Reconcile(ctx, tx, []intake.DispatchIssue{listing}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
				return err
			}); err != nil {
				t.Fatalf("reconcile the listing prepared before the newer ancestor: %v", err)
			}
			if slotted, got := line.slotted(root); slotted || got == nil || got.Tree != root ||
				intake.ParentKey(got.Parent) != parent || !slices.Equal(got.Ancestry, []string{parent, current, tree}) || got.LastDispatchSeq != 2 {
				t.Fatalf("%s after both ancestor reads has slot=%v issue=%+v, want the newest chain through %s and no lifecycle advance",
					root, slotted, got, current)
			}
		})
	}
}

func TestAChainEndsBeforeItsFirstAncestorOfAnotherProject(t *testing.T) {
	t.Parallel()
	const tree = "LEGION-1"
	for _, tc := range []struct{ name, key, parent string }{
		{name: "a parent of another project", key: "LEGION-10", parent: "OTHR-5"},
		{name: "a parent of another project under a live tree of the issue's own project", key: "LEGION-12", parent: "OTHR-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := newAncestryLine(t, tree)
			line.client.issues["OTHR-5"] = shownUnder("OTHR-5", "in_progress", "", true)
			line.client.issues["OTHR-6"] = shownUnder("OTHR-6", "in_progress", tree, true)

			if prepared := line.queue(tc.key, tc.parent); len(prepared.Ancestry) != 0 {
				t.Fatalf("%s under %s prepared with ancestry %v, want none: its chain ends before %s, an issue of another project", tc.key, tc.parent, prepared.Ancestry, tc.parent)
			}
			slotted, issue := line.slotted(tc.key)
			if issue == nil || len(issue.Ancestry) != 0 {
				t.Fatalf("%s recorded as %#v, want a record with no ancestry", tc.key, issue)
			}
			if waiting := line.waiting(tc.key); !slotted && !waiting {
				t.Fatalf("%s neither holds a slot nor waits in the line, recorded %#v; want it at the top of a tree of its own, held under no other tree", tc.key, issue)
			}
		})
	}
}

func TestARootMovedUnderAParentOfAnotherProjectKeepsWhatAMoveToNoParentKeeps(t *testing.T) {
	t.Parallel()
	const tree, full, queued, member, foreign = "LEGION-1", "LEGION-2", "LEGION-13", "LEGION-14", "OTHR-5"
	type kept struct {
		Tree             string
		Phase            phase.Phase
		Generation       uint64
		Ancestry         []string
		Waiting, Slotted bool
	}
	moved := func(to string) map[string]kept {
		t.Helper()
		running := recordedOn(member, tree, "in_progress")
		running.Phase, running.Parent, running.HandedOver = phase.Implementing, record.ParentOf(tree), false
		line := newAncestryLine(t, tree, running, recordedOn(full, full, "in_progress"))
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), line.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := line.records.PutSlot(ctx, tx, record.Slot{Issue: full, Index: 1, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "LEGION", full)
		}); err != nil {
			t.Fatalf("fill the second slot: %v", err)
		}
		line.client.issues[foreign] = shownUnder(foreign, "in_progress", "", true)
		line.client.issues[member] = shownUnder(member, "in_progress", tree, false)
		line.queue(queued, "")
		if !line.waiting(queued) {
			t.Fatalf("%s does not wait in the line before the move, want it queued behind the two slots held", queued)
		}

		line.client.issues[queued] = shownUnder(queued, "todo", to, true)
		line.deliver(intake.DispatchIssue{Key: queued, Seq: 3, Type: "issue.updated", Status: "todo", Title: queued, Parent: to, Rank: "B", HandedOver: true, ResolvedRepo: "acme/widgets"})
		line.client.issues[member] = shownUnder(member, "in_progress", to, false)
		line.deliver(intake.DispatchIssue{Key: member, Seq: 3, Type: "issue.updated", Status: "in_progress", Title: member, Parent: to, Rank: "A", ResolvedRepo: "acme/widgets"})

		keeps := make(map[string]kept, 2)
		for _, key := range []string{queued, member} {
			slotted, issue := line.slotted(key)
			if issue == nil {
				t.Fatalf("%s has no record after its move to %q", key, to)
			}
			ancestry := issue.Ancestry
			if len(ancestry) == 0 {
				ancestry = nil
			}
			keeps[key] = kept{Tree: issue.Tree, Phase: issue.Phase, Generation: issue.Generation, Ancestry: ancestry, Waiting: line.waiting(key), Slotted: slotted}
		}
		return keeps
	}

	toNone, toForeign := moved(""), moved(foreign)
	for _, key := range []string{queued, member} {
		if !reflect.DeepEqual(toForeign[key], toNone[key]) {
			t.Errorf("%s moved under %s keeps %+v, want what a move to no parent keeps: %+v", key, foreign, toForeign[key], toNone[key])
		}
	}
}
