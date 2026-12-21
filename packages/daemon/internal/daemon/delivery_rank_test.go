package daemon

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// rankBaseBuildIdentity checks the Go build metadata of an explicitly pinned prebuilt.
// A matching revision with dirty or missing modification metadata is not an exact base.
func rankBaseBuildIdentity(settings []debug.BuildSetting, want string) error {
	var revision, modified string
	for _, setting := range settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if revision != want {
		return fmt.Errorf("revision %q, want --base-commit %s", revision, want)
	}
	if modified != "false" {
		return fmt.Errorf("vcs.modified %q, want false for --base-commit %s", modified, want)
	}
	return nil
}

func TestExplicitRankBaseRequiresCleanExactBuildMetadata(t *testing.T) {
	t.Parallel()
	const revision = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name     string
		metadata string
		valid    bool
	}{
		{"exact clean build", "build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=false\n", true},
		{"dirty build of the same commit", "build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=true\n", false},
		{"different clean revision", "build\tvcs.revision=other\nbuild\tvcs.modified=false\n", false},
		{"missing modification metadata", "build\tvcs.revision=" + revision + "\n", false},
		{"missing revision metadata", "build\tvcs.modified=false\n", false},
		{"missing all VCS metadata", "", false},
		{"unknown modification metadata", "build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=unknown\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := debug.ParseBuildInfo("go\tgo1.27.3\npath\texample.test/base\n" + tc.metadata)
			if err != nil {
				t.Fatalf("parse Go build metadata: %v", err)
			}
			if err := rankBaseBuildIdentity(info.Settings, revision); (err == nil) != tc.valid {
				t.Fatalf("base build identity = %v, want accepted %t for metadata %q", err, tc.valid, tc.metadata)
			}
		})
	}
}

// TestDeliveryRankReaderRetriesTheBootAsk starts the loop with no wake, as if the
// boot's wake had already passed. The next attempt waits out the real reader's backoff. The first
// read fails with no answer, which starts no new run, as a missing delivery-rank route also
// starts none. Permitted continuations do not depend on this reader.
func TestDeliveryRankReaderRetriesTheBootAsk(t *testing.T) {
	t.Parallel()
	w := rankReaderAtBoot(t)
	const project, key = "RANK", "RANK-1"
	first, second, release := make(chan time.Time, 1), make(chan time.Time, 1), make(chan struct{})
	calls := 0
	client := rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		calls++
		if calls <= 2 && (len(returned) != 0 || !slices.Equal(starting, []string{key}) || !slices.Equal(waiting, []string{key})) {
			t.Errorf("call %d asks for returned %v, starting %v and waiting %v, want only %s starting and waiting", calls, returned, starting, waiting, key)
		}
		switch calls {
		case 1:
			first <- time.Now()
			return dispatch.DeliveryRankAnswer{}, errors.New("test: Dispatch did not answer in time")
		case 2:
			second <- time.Now()
			select {
			case <-release:
			case <-ctx.Done():
				return dispatch.DeliveryRankAnswer{}, ctx.Err()
			}
		}
		return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, nil)}, nil
	}}
	w.dispatch = client
	startFixtureRankReader(t, w)
	began := testwait.Receive(t, "first rank request", first)
	again := testwait.Receive(t, "rank retry", second)
	if delay := again.Sub(began); delay < rankRetryBase/2 {
		t.Fatalf("wait before retry = %v, want at least %v", delay, rankRetryBase/2)
	}
	state, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, project)
	})
	if err != nil || state.Unread == nil || state.Unread.Reason != "Dispatch did not answer the read: test: Dispatch did not answer in time" {
		t.Fatalf("state while Dispatch holds retry = %+v, %v", state.Unread, err)
	}
	if got := slotHolders(t, w.pool); len(got) != 0 {
		t.Fatalf("the unread answer gave %s a slot: %v", key, got)
	}
	close(release)
	testwait.Eventually(t, "the accepted decision to give RANK-1 a slot", func() bool { return slices.Contains(slotHolders(t, w.pool), key) })
}

func TestDeliveryRankReaderSubscribesBeforeTakingAnAnswer(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "reread after subscribing"
		if fail {
			name = "unread after subscription failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := rankReaderAtBoot(t)
			const key, q = "RANK-1", "Q"
			firstAt := time.Now().UTC().Truncate(time.Microsecond)
			secondAt := firstAt.Add(time.Microsecond)
			var calls []string // Written only by the reader.
			reads := 0
			second := make(chan []string, 1)
			release := make(chan struct{})
			w.setRankProjects = func(_ context.Context, projects []string) error {
				calls = append(calls, "subscribe "+strings.Join(projects, ","))
				if fail {
					return errors.New("test subscription refusal")
				}
				return nil
			}
			w.dispatch = rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
				calls = append(calls, "fetch")
				reads++
				decision := fixtureRank(project, returned, starting, holding, waiting, nil)
				decision.ReadSet.Projects[q] = 1
				decision.ReadAt = firstAt
				if reads <= 2 && (project != w.dispatchProject || len(returned) != 0 || !slices.Equal(starting, []string{key})) {
					t.Errorf("read %d asks for %s, returned %v and starting %v, want RANK and only %s starting", reads, project, returned, starting, key)
				}
				if reads == 2 {
					decision.ReadAt = secondAt
					second <- slices.Clone(calls)
					select {
					case <-release:
					case <-ctx.Done():
						return dispatch.DeliveryRankAnswer{}, ctx.Err()
					}
				}
				return dispatch.DeliveryRankAnswer{Decision: decision}, nil
			}}
			startFixtureRankReader(t, w)
			var got []string
			testwait.Eventually(t, "the second fetch without taking the first answer", func() bool {
				if id, _ := w.admission.RankDecision(); id != 0 {
					t.Fatal("the reader took the first answer before the second fetch")
				}
				select {
				case got = <-second:
					return true
				default:
					return false
				}
			})
			if want := []string{"fetch", "subscribe Q", "fetch"}; !slices.Equal(got, want) {
				t.Fatalf("calls before second fetch = %v, want %v", got, want)
			}
			state, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
				return record.NewStore().RankState(ctx, tx, w.dispatchProject)
			})
			if err != nil || state.Decision != nil || state.Unread == nil {
				t.Fatalf("rank state while the second fetch is held = %+v, %v, want unread and no decision", state, err)
			}
			if got := slotHolders(t, w.pool); len(got) != 0 {
				t.Fatalf("first answer gave a slot: %v", got)
			}
			if fail {
				if want := "The Dispatch consumer cannot hear rank updates for [Q] yet."; state.Unread.Reason != want {
					t.Fatalf("unread reason = %q, want %q", state.Unread.Reason, want)
				}
				return
			}
			close(release)
			testwait.Eventually(t, "the second answer to be taken", func() bool {
				id, decision := w.admission.RankDecision()
				return id != 0 && decision.ReadAt.Equal(secondAt)
			})
		})
	}
}

func TestDeliveryRankStampsTheDecisionBeforeSendingTheRequest(t *testing.T) {
	t.Parallel()
	ask := intake.RankAsk{Project: "RANK", Starting: []string{"RANK-1"}, Holding: []string{"RANK-2"}, Waiting: []string{"RANK-1"}}
	dispatchRead := time.Now().Add(-time.Hour)
	var inRequest time.Time
	w := &workflowRuntime{dispatch: rankReaderDispatch{read: func(_ context.Context, _ string, _, _, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		inRequest = time.Now()
		if !slices.Equal(holding, ask.Holding) || !slices.Equal(waiting, ask.Waiting) {
			t.Errorf("holding = %v and waiting = %v, want %v and %v", holding, waiting, ask.Holding, ask.Waiting)
		}
		return dispatch.DeliveryRankAnswer{Decision: &dispatch.RankDecision{
			Project: ask.Project, HiddenInputs: true, ReadAt: dispatchRead, First: "RANK-1",
			Holders: []dispatch.RankHolder{{Issue: "RANK-2", BelowFirst: true}},
		}}, nil
	}}}
	before := time.Now()
	got := w.fetchDeliveryRank(t.Context(), ask)
	d := got.Answer
	if d == nil {
		t.Fatalf("rank read = %+v, want a decision", got)
	}
	if d.First != "RANK-1" || !slices.Equal(d.Holders, []record.RankHolder{{Issue: "RANK-2", BelowFirst: true}}) {
		t.Errorf("first %q, stored holders = %+v, want RANK-2 below RANK-1", d.First, d.Holders)
	}
	if d.RequestedAt.Before(before) || d.RequestedAt.After(inRequest) {
		t.Fatalf("request stamp = %s, want a time between %s and %s", d.RequestedAt, before, inRequest)
	}
	if !d.ReadAt.Equal(dispatchRead) || d.Expired(inRequest) || !d.Deadline().Equal(d.RequestedAt.Add(record.HiddenRankTTL)) {
		t.Fatalf("rank read at %s expires at %s, want Dispatch's read time %s and deadline from the request", d.ReadAt, d.Deadline(), dispatchRead)
	}
}

func rankReaderAtBoot(t *testing.T) *workflowRuntime {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const project, key = "RANK", "RANK-1"
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, log, workflowtest.Core)
	a := admit.New(records, engine, 1, project, log)
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: project, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1, HandedOver: true}); err != nil {
			return err
		}
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &workflowRuntime{pool: pool, admission: a, handlers: []intake.Handler{engine, a}, dispatchProject: project, bootID: "test", log: log}
}

type rankReaderDispatch struct {
	dispatch.Client
	read func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error)
}

func (rankReaderDispatch) ForceStartRequest(context.Context, string, string) (dispatch.ForceStartRequestState, error) {
	panic("unexpected dispatch.Client.ForceStartRequest in rankReaderDispatch")
}

func (rankReaderDispatch) PutForceStartState(context.Context, dispatch.ForceStartResult) error {
	panic("unexpected dispatch.Client.PutForceStartState in rankReaderDispatch")
}

func (d rankReaderDispatch) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return d.read(ctx, project, returned, starting, holding, waiting)
}
