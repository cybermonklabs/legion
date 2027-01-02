package daemon

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const handOverCorrectionRoot, handOverCorrectionChild = "LEGION-307", "LEGION-308"

var handOverCorrectionMoment = time.Date(2026, 11, 12, 10, 15, 0, 0, time.UTC)

var handOverCorrectionRepositories = servedRepositories{"acme/widgets": "main", "acme/tools": "release/v7.1"}

type handOverCorrectionRig struct {
	t         *testing.T
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
}

func newHandOverCorrectionRig(t *testing.T) *handOverCorrectionRig {
	t.Helper()
	r := &handOverCorrectionRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore()}
	r.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: handOverCorrectionRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		Clock: func() time.Time { return handOverCorrectionMoment }}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, r.engine, 1, "LEGION", quietLogger())
	r.seed()
	return r
}

func (r *handOverCorrectionRig) seed() {
	r.t.Helper()
	ctx := context.Background()
	until := handOverCorrectionMoment
	parent := handOverCorrectionRoot
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, r.records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: handOverCorrectionRoot, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: handOverCorrectionRoot, Project: "LEGION", Title: handOverCorrectionRoot,
				Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", HandedOver: true, LingerUntil: &until}),
			seed(record.Issue{Key: handOverCorrectionChild, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: handOverCorrectionRoot, Project: "LEGION", Title: handOverCorrectionChild, Parent: &parent,
				Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 4}),
			r.records.PutHandover(ctx, tx, record.Handover{Issue: handOverCorrectionChild, Tree: handOverCorrectionRoot, Generation: 1}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("seed the hand-over: %v", err)
	}
}

func (r *handOverCorrectionRig) complete(shown dispatch.Issue, events []json.RawMessage) *outboxDispatch {
	r.t.Helper()
	client := &outboxDispatch{issue: shown, events: events}
	row := leasedOutboxRow(r.t, r.pool, r.records, mustOutboxRow(r.t, handOverCorrectionChild,
		record.HandOverStatusWrite("todo", "in_progress", handOverCorrectionRoot, 1), handOverCorrectionMoment))
	logs, log := watchedLog()
	executed := false
	runner := &outbox{pool: r.pool, records: r.records, dispatch: client, handlers: []intake.Handler{r.engine, r.admission}, log: log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.beforeExecute = func(_ record.OutboxRow) {
		if len(client.handOvers) != 0 {
			r.t.Fatal("the hand-over wrote to Dispatch during validation")
		}
		executed = true
	}
	runner.prepareHandover = func(_ context.Context, handover intake.Handover, _ bool) (intake.Handover, error) {
		if branch, ok := handOverCorrectionRepositories[handover.ResolvedRepo]; ok {
			handover.RepositoryRead = &ghbranch.Repository{Name: ghrepo.MustParse(handover.ResolvedRepo), DefaultBranch: branch}
		}
		return handover, nil
	}
	if err := runner.execute(context.Background(), row); err != nil {
		r.t.Fatalf("complete the hand-over: %v", err)
	}
	if len(client.handOvers) != 0 && (!executed || strings.Contains(logs.String(), "outbox row dropped by its validator")) {
		r.t.Fatalf("the successful hand-over did not finish in the executor: executed=%t, log=%s", executed, logs.String())
	}
	return client
}

func handOverCorrectionLog() []json.RawMessage {
	return append(createdAtTodoLog(handOverCorrectionChild, handOverCorrectionRoot, 1),
		issueEvent(handOverCorrectionChild, 4, "issue.updated", dispatch.Actor{Kind: "user", ID: "a-person"},
			map[string]any{"key": handOverCorrectionChild, "status": "todo", "labels": []string{"legion"}, "changed": []string{"labels"}}))
}

func (r *handOverCorrectionRig) written(seq int64, resolved string) {
	r.t.Helper()
	if _, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", "handover-event", intake.DispatchIssue{
		Key: handOverCorrectionChild, ResolvedRepo: resolved, Seq: seq, Type: "issue.updated", Status: "todo", Title: handOverCorrectionChild,
		Parent: handOverCorrectionRoot, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true, StatusMoveSeq: seq,
	}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the hand-over's event: %v", err)
	}
}

func (r *handOverCorrectionRig) child() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, handOverCorrectionChild)
	if got == nil {
		r.t.Fatalf("%s is not recorded", handOverCorrectionChild)
	}
	return *got
}

func (r *handOverCorrectionRig) messages() []string {
	r.t.Helper()
	return dispatchMessages(r.t, r.pool)
}

func (r *handOverCorrectionRig) readmitted(got record.Issue) {
	r.t.Helper()
	if got.Tree != handOverCorrectionChild || got.Generation != 2 {
		r.t.Fatalf("the handed-over child = %#v, want it re-admitted as a tree of its own at generation 2", got)
	}
}

func TestRepositoryCorrectionFollowsAHandOverTheOutboxCompletes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		shown     dispatch.Issue
		events    []json.RawMessage
		handOvers int
	}{
		{name: "Dispatch already shows the todo and the label", handOvers: 0, events: handOverCorrectionLog(),
			shown: dispatch.Issue{Key: handOverCorrectionChild, Status: "todo", HandedOver: true, Labels: []string{"legion"},
				ResolvedRepo: "acme/tools", LastSeq: 4}},
		{name: "the hand-over's own PATCH", handOvers: 1, events: createdAtTodoLog(handOverCorrectionChild, handOverCorrectionRoot, 1),
			shown: dispatch.Issue{Key: handOverCorrectionChild, Status: "in_progress", ResolvedRepo: "acme/tools"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHandOverCorrectionRig(t)

			client := r.complete(tc.shown, tc.events)

			if len(client.handOvers) != tc.handOvers {
				t.Fatalf("hand-over PATCHes %v, want %d", client.handOvers, tc.handOvers)
			}
			if tc.handOvers > 0 {
				r.written(5, "acme/tools")
			}
			got := r.child()
			r.readmitted(got)
			if got.Repo != "acme/tools" || got.DefaultBranch != "release/v7.1" || got.GitHubRepo != "acme/tools" {
				t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want acme/tools at release/v7.1, spelled acme/tools",
					got.Repo, got.DefaultBranch, got.GitHubRepo)
			}
			if c := got.RepoCorrection; c == nil || c.Before != "acme/widgets" || !c.At.Equal(handOverCorrectionMoment) {
				t.Fatalf("the correction = %+v, want acme/widgets at %v", c, handOverCorrectionMoment)
			}
			if messages := r.messages(); len(messages) != 0 {
				t.Fatalf("the issue was told %q, want nothing: its record followed Dispatch onto a repository Legion serves", messages)
			}
		})
	}
}

func TestRepositoryCorrectionIsNotWrittenWhenAHandOversDispatchReadAnswersNoRepository(t *testing.T) {
	t.Parallel()
	r := newHandOverCorrectionRig(t)

	r.complete(dispatch.Issue{Key: handOverCorrectionChild, Status: "todo", HandedOver: true, Labels: []string{"legion"}, LastSeq: 4},
		handOverCorrectionLog())

	got := r.child()
	r.readmitted(got)
	if got.Repo != "acme/widgets" || got.DefaultBranch != "main" || got.GitHubRepo != "acme/widgets" {
		t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want the record's own acme/widgets at main",
			got.Repo, got.DefaultBranch, got.GitHubRepo)
	}
	if got.RepoCorrection != nil {
		t.Fatalf("the correction = %+v, want none written: the read answered no repository to follow", got.RepoCorrection)
	}
	if got.RepoChange != nil {
		t.Fatalf("the waiting change = %+v, want none", got.RepoChange)
	}
	if messages := r.messages(); len(messages) != 0 {
		t.Fatalf("the issue was told %q, want nothing", messages)
	}
}
