//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestAFailedMigrateStepLeavesTheEarlierBuildServingEveryRequest(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	binary := candidateWithLaneMigration(t, "blocked", `alter table projects add column twobuild_pending int;`)
	var old [2]*dispatchProcess
	dispatchSlots.reserve(t, len(old))
	var pids [len(old)]int
	var instances [len(old)]string
	for i := range old {
		old[i] = b.startPrevious(t, nil)
		pids[i] = old[i].Cmd.Process.Pid
		registered := testwait.Until(t, fmt.Sprintf("PID %d to join the registry", pids[i]), func() ([]string, bool) {
			instances := laneRegistry(t, b.database)
			return instances, len(instances) == i+1
		})
		for _, instance := range registered {
			if !slices.Contains(instances[:i], instance) {
				instances[i] = instance
				break
			}
		}
	}
	ctx := testwait.Context(t)
	if err := b.database.Migrate(ctx); err != nil {
		t.Fatalf("apply the candidate's migrations before the planted one: %v", err)
	}
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table projects in access share mode`); err != nil {
		t.Fatal(err)
	}

	reads := make([]*laneReadStream, 0, len(old))
	for _, p := range old {
		stream := startLaneReadStream(t, p, laneReadProjects, 20*time.Millisecond)
		stream.waitForAnswer(t)
		reads = append(reads, stream)
	}
	step := startLaneMigrate(t, binary, b.databaseURL(t), lanePage(t),
		"DISPATCH_TEST_HOOKS=1", migrateTestRetryBudgetSetting+"=6s")
	testwait.Eventually(t, "the planted migration waiting for ACCESS EXCLUSIVE on projects", func() bool {
		select {
		case <-step.Exited:
			t.Fatalf("migrate did not reach the planted lock:\n%s", step.Output)
		default:
		}
		return migrateRead[bool](t, b.database, `select exists (
			select from pg_locks where relation = 'public.projects'::regclass
			and database = (select oid from pg_database where datname = current_database())
			and mode = 'AccessExclusiveLock' and not granted
		)`)
	})
	finishLaneMigrate(t, step, 1)
	output := step.Output.String()
	if !strings.Contains(output, "twobuild_blocked.up.sql") ||
		(!strings.Contains(output, "lock timeout") && !strings.Contains(output, "lock_timeout")) {
		t.Fatalf("migrate did not fail on the planted migration's lock wait:\n%s", output)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for i, stream := range reads {
		stream.finish(t, 0)
		select {
		case <-old[i].Exited:
			t.Fatalf("earlier process %d exited: %s", pids[i], old[i].Output)
		default:
		}
		if err := syscall.Kill(pids[i], 0); err != nil {
			t.Errorf("original PID %d (registry instance %s) is not running: %v", pids[i], instances[i], err)
		}
		getJSON(t, old[i], laneReadProjects, nil)
	}
	registered := laneRegistry(t, b.database)
	if len(registered) != len(instances) {
		t.Errorf("registry after failed migrate = %v, want exactly %v", registered, instances)
	}
	for i, instance := range instances {
		if !slices.Contains(registered, instance) {
			t.Errorf("registry no longer names instance %s of PID %d: %v", instance, pids[i], registered)
		}
	}
}

func TestAnOlderBuildGivenTheStepSettingBootsAsItDidBefore(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	if hasLaneMigrate(t, build.path("envoy-dispatch")) {
		build = openRollbackFloorBuild(t)
	}
	for _, mode := range []string{"unset", "on"} {
		t.Run(mode, func(t *testing.T) {
			b := unmigratedPair(t, build)
			var env map[string]string
			if mode == "on" {
				env = map[string]string{"DISPATCH_MIGRATE_STEP": "on"}
			}
			old := b.startPrevious(t, env)
			old.createProject(t, "OLD", "The earlier build wrote this")
			if got := getJSON(t, old, laneReadProjects, nil); !strings.Contains(string(got), "The earlier build wrote this") {
				t.Fatalf("the earlier build did not read its project: %s", got)
			}
			if count := migrateRead[int](t, b.database, `select count(*) from schema_migrations`); count == 0 {
				t.Fatal("the earlier build did not migrate the empty database")
			}
		})
	}
}

const candidateTickApplication = "twobuild-candidate-tick"

//nolint:paralleltest // it starts the candidate while the earlier build's process runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestTheFirstCandidateIsReadyAndAnswersAnAskAnOlderBuildWroteAfterTheStep(t *testing.T) {
	b, old, issue := mixedDecisionPair(t)
	reads := startLaneReadStream(t, old, laneReadProjects, 25*time.Millisecond)
	reads.waitForAnswer(t)
	unlock := holdServingRegistry(t, b.database)
	ask := openEarlierAsk(t, old, issue)
	b.b = b.launchCurrent(t, releaseDSN(t, b.databaseURL(t), "application_name", candidateTickApplication), nil)
	testwait.Eventually(t, "the candidate's registration waiting on the held registry", func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from pg_stat_activity
			where datname = current_database() and split_part(application_name, '/', 1) = $1
			and query like '%pg_advisory_xact_lock($1)%' and `+lockwaittest.WaitingOn("advisory")+`)`, candidateTickApplication)
	})
	waitReadyz(t, b.b, "registry")
	if migrateRead[bool](t, b.database, `select node_kind is not null or node_address is not null
		from asks a where a.id = $1::uuid`, ask) {
		t.Fatalf("ask %s's row names a node while the candidate is still waiting to register", ask)
	}
	unlock()
	waitTwoBuildReady(t, b.b)
	b.b.call(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", `{"text":"Once both builds read it.","expected_edited_at":null}`, http.StatusOK)
	for name, p := range map[string]*dispatchProcess{"earlier build": old, "candidate": b.b} {
		var read struct {
			Ask model.Ask `json:"ask"`
		}
		if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/asks/"+ask, "", http.StatusOK), &read); err != nil {
			t.Fatal(err)
		}
		if answer := read.Ask.Answer; read.Ask.State != "answered" || answer == nil || answer.Text == nil || *answer.Text != "Once both builds read it." {
			t.Errorf("the %s reads the ask as %s with the answer %+v, want the candidate's answer", name, read.Ask.State, answer)
		}
	}
	reads.finish(t, 0)
}

func mixedDecisionPair(t *testing.T) (*twoBuilds, *dispatchProcess, string) {
	t.Helper()
	b := unmigratedPair(t, openRollbackFloorBuild(t))
	old := b.startPrevious(t, nil)
	b.migrateLane(t, b.executable)
	old.createProject(t, "TICK", "The earlier build writes asks")
	issue, _ := old.createIssueIn(t, "TICK", "The decisions step", "# Decisions\n")
	return b, old, issue
}

func openEarlierAsk(t *testing.T, old *dispatchProcess, issue string) string {
	t.Helper()
	body := old.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"When should this be stated?"}`, http.StatusCreated)
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
		t.Fatalf("earlier build's create ask: %v: %s", err, body)
	}
	return ask.ID
}

func laneRead(ctx context.Context, p *dispatchProcess, path string) (time.Duration, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*pgmigrate.LockTimeout+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(path), nil)
	if err != nil {
		return 0, err
	}
	req.Header = asUser(dispatchTestLogin)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Since(begin), err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
		return time.Since(begin), fmt.Errorf("status %d: %s (read error: %v)", res.StatusCode, body, err)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return time.Since(begin), err
}

type laneReadStats struct {
	failed int
	first  error
}

type laneReadStream struct {
	p              *dispatchProcess
	path           string
	answers        atomic.Int64
	longest        atomic.Int64
	stats          laneReadStats
	stopSubmitting func()
	done           <-chan struct{}
}

func startLaneReadStream(t *testing.T, p *dispatchProcess, path string, pace time.Duration) *laneReadStream {
	t.Helper()
	stream := &laneReadStream{p: p, path: path}
	ctx := testwait.Context(t)
	stop, done := make(chan struct{}), make(chan struct{})
	stream.stopSubmitting = sync.OnceFunc(func() { close(stop) })
	stream.done = done
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			elapsed, err := laneRead(ctx, p, path)
			if ns := elapsed.Nanoseconds(); ns > stream.longest.Load() {
				stream.longest.Store(ns)
			}
			if err != nil {
				stream.stats.failed++
				if stream.stats.first == nil {
					stream.stats.first = err
				}
			}
			stream.answers.Add(1)
			if pace > 0 {
				select {
				case <-stop:
					return
				case <-time.After(pace):
				}
			}
		}
	}()
	t.Cleanup(func() { stream.stopSubmitting(); <-stream.done })
	return stream
}

func (s *laneReadStream) waitForAnswer(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a response from "+s.p.url(s.path), func() bool { return s.answers.Load() > 0 })
}

func (s *laneReadStream) finish(t *testing.T, bound time.Duration) {
	t.Helper()
	s.stopSubmitting()
	<-s.done
	count := s.answers.Load()
	longest := time.Duration(s.longest.Load())
	t.Logf("%s: %d responses, %d failed, longest %s", s.p.url(s.path), count, s.stats.failed, longest)
	if count == 0 || s.stats.failed != 0 {
		t.Errorf("%s: %d requests, %d failed; first failure: %v", s.p.url(s.path), count, s.stats.failed, s.stats.first)
	}
	if bound > 0 && longest > bound {
		t.Errorf("%s: longest read %s exceeded %s", s.p.url(s.path), longest, bound)
	}
}
