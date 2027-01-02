package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var defaultChangeKeys = []string{"LEGION-610", "LEGION-611"}

var (
	defaultChangeStart = time.Date(2026, 11, 12, 11, 0, 0, 0, time.UTC)
	defaultChangeStep  = time.Minute
)

type defaultChangeRig struct {
	t       *testing.T
	pool    *store.Pool
	records record.Store
	engine  *workflow.Engine
	read    []time.Time
}

func newDefaultChangeRig(t *testing.T) *defaultChangeRig {
	t.Helper()
	r := &defaultChangeRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore()}
	at := defaultChangeStart
	clock := func() time.Time {
		at = at.Add(defaultChangeStep)
		r.read = append(r.read, at)
		return at
	}
	r.engine = workflow.New(r.records, workflow.Config{Project: correctionProject, Repositories: testRepositories,
		Steps: config.DesignGateOff.Steps(), Clock: clock}, quietLogger(), workflowtest.Core)
	for index, key := range defaultChangeKeys {
		r.recordRoot(key, index)
	}
	return r
}

func (r *defaultChangeRig) recordRoot(key string, index int) {
	r.t.Helper()
	ctx := context.Background()
	root := record.Issue{Key: key, Tree: key, Project: correctionProject, Title: "a root on the project's default",
		Phase: phase.Implementing, Generation: correctionGeneration, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, root, phase.Implementing); err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: defaultChangeStart}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, correctionProject, key)
	}); err != nil {
		r.t.Fatalf("record %s: %v", key, err)
	}
}

func (r *defaultChangeRig) followed(resolved, branch string) {
	r.t.Helper()
	read := &ghbranch.Repository{Name: ghrepo.MustParse(resolved), DefaultBranch: branch}
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		for _, key := range defaultChangeKeys {
			stored, err := r.records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			fact := intake.ListedIssue(dispatch.IssueSummary{Key: key, Title: "a root on the project's default", Status: "in_progress",
				Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: resolved})
			fact.RepositoryRead = read
			if err := r.engine.ApplyRepositoryChange(ctx, tx, *stored, fact); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("the follow onto %s: %v", resolved, err)
	}
}

func (r *defaultChangeRig) issue(key string) record.Issue {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	if issue == nil {
		r.t.Fatalf("%s is not recorded", key)
	}
	return *issue
}

func TestRepositoryCorrectionFollowsAChangeOfTheProjectsDefaultRepositoryForEveryIssueThatInheritsIt(t *testing.T) {
	t.Parallel()
	r := newDefaultChangeRig(t)

	r.followed("acme/tools", "release/v7.1")

	moments := map[string]time.Time{}
	for _, key := range defaultChangeKeys {
		issue := r.issue(key)
		if issue.Repo != "acme/tools" || issue.DefaultBranch != "release/v7.1" || issue.GitHubRepo != "acme/tools" {
			t.Fatalf("%s is on %s at %s, spelled %s; want acme/tools at release/v7.1", key, issue.Repo, issue.DefaultBranch, issue.GitHubRepo)
		}
		if issue.RepoCorrection == nil || issue.RepoCorrection.Before != "acme/widgets" {
			t.Fatalf("the correction of %s = %+v, want acme/widgets left", key, issue.RepoCorrection)
		}
		if issue.Generation != correctionGeneration || issue.Phase != phase.Implementing {
			t.Fatalf("%s is at generation %d in %s, want generation %d in %s: a correction takes no new generation and moves no phase",
				key, issue.Generation, issue.Phase, correctionGeneration, phase.Implementing)
		}
		moments[key] = issue.RepoCorrection.At
	}
	first, second := moments[defaultChangeKeys[0]], moments[defaultChangeKeys[1]]
	if first.Equal(second) {
		t.Fatalf("both issues were corrected at %v, want a moment each: the pass reads the clock at each correction", first)
	}
	for key, at := range moments {
		found := false
		for _, read := range r.read {
			found = found || read.Equal(at)
		}
		if !found {
			t.Fatalf("%s was corrected at %v, which the engine's clock never answered (%v)", key, at, r.read)
		}
	}

	r.followed("acme/tools", "release/v7.1")
	for _, key := range defaultChangeKeys {
		issue := r.issue(key)
		if c := issue.RepoCorrection; c == nil || !c.At.Equal(moments[key]) || c.Before != "acme/widgets" {
			t.Fatalf("the correction of %s = %+v after a second reading of the same default, want acme/widgets left at its first moment %v",
				key, c, moments[key])
		}
	}
}

const (
	defaultChangeSecondIssue = "LEGION-485"
	defaultChangeSecondPod   = "b86d2f41-79c3-4e05-8a17-2f6b9d3c0e74"
	defaultChangeSecondRound = "pod:" + defaultChangeSecondPod
)

type heldRoundPost struct {
	token   claim.Token
	reached chan struct{}
	letGo   chan struct{}
	held    sync.Once
	free    sync.Once
}

func (h *heldRoundPost) before(token claim.Token, ev supervise.Event) {
	if _, opens := ev.(supervise.PodUpdateOpen); !opens || token != h.token {
		return
	}
	h.held.Do(func() { close(h.reached) })
	<-h.letGo
}

func (h *heldRoundPost) let() {
	h.free.Do(func() { close(h.letGo) })
}
