package githubevents

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// sha is the commit the status tests name, as GitHub writes it, in lower case.
const sha = "4198cda5fd0ae76e055089846f40f7be0d10dcf4"

var (
	run7 = Object{Repo: "acme/a", Kind: KindRun, ID: "7"}
	run8 = Object{Repo: "acme/a", Kind: KindRun, ID: "8"}
)

// cover publishes a workflow_run of run 8 of acme/a and waits for it, so the reader holds an event
// of runs from acme/a: the coverage a fresh answer about any run of acme/a needs.
func (r *rig) cover(t *testing.T) {
	t.Helper()
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 8, 1, "requested", base)))
	require.Equal(t, run8, r.next(t))
}

// A workflow_run on the CI lane moves its run's generation, each one past the last, and names the
// run to every change hook, in the repository's lower case, so a store drops every variant of the
// run it holds; a run no event named keeps generation 0.
func TestRunEventMovesGenerationAndDropsVariants(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	var mu sync.Mutex
	var heard []Object
	r.reader.OnChange(func(o Object) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, o)
	})
	require.Zero(t, r.reader.Begin(run7).Generation, "a run no event named")

	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("Acme/A", 7, 1, "requested", base)))
	require.Equal(t, run7, r.next(t))
	first := r.reader.Begin(run7).Generation
	require.NotZero(t, first)
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "in_progress", base)))
	require.Equal(t, run7, r.next(t))
	require.Greater(t, r.reader.Begin(run7).Generation, first)

	testwait.Until(t, "the second change hook to hear both changes", func() ([]Object, bool) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(heard), slices.Equal(heard, []Object{run7, run7})
	})
	require.Zero(t, r.reader.Begin(run8).Generation, "another run of the repository")
	require.Zero(t, r.reader.Begin(Object{Repo: "acme/b", Kind: KindRun, ID: "7"}).Generation, "the same run id in another repository")
}

// The CI lane's envelope, its marker, GitHub's lane's copy and that copy's marker of a workflow_run
// each move the same run, each past the last, and each is counted by its form.
func TestCopyAndMarkerFormsMoveTheSameObject(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	body := runBody("acme/a", 7, 2, "completed", base)
	marker := contracts.GithubCIMarker{BodyOmitted: "past the hub's max payload", BodyBytes: 2 << 20, Event: contracts.GithubWorkflowRun,
		Action: "completed", Delivery: nextDelivery(), Repository: "acme/a", ObjectID: "7", RunAttempt: "2", HeadSHA: sha}
	var last uint64
	for name, e := range map[string]event{
		"lane":        lane(t, contracts.GithubWorkflowRun, body),
		"lane marker": laneMarker(t, contracts.GithubWorkflowRun, body),
		"copy":        copyOf(t, contracts.GithubWorkflowRun, "completed", body),
		"copy marker": copyMarker(t, contracts.GithubWorkflowRun, "completed", marker),
	} {
		r.publish(t, e)
		require.Equal(t, run7, r.next(t), name)
		generation := r.reader.Begin(run7).Generation
		require.Greater(t, generation, last, name)
		last = generation
	}
	require.Equal(t, map[string]float64{
		`kind="workflow_run",form="lane"`:   1,
		`kind="workflow_run",form="copy"`:   1,
		`kind="workflow_run",form="marker"`: 2,
	}, r.samples(t, "broker_github_events_total"))
}

// GitHub's lane's copy of a status, and its marker, move the commit the status names.
func TestStatusCopyMovesCommit(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	commit := Object{Repo: "acme/a", Kind: KindCommit, ID: sha}
	r.publish(t, copyOf(t, "status", "success", statusBody("acme/a", sha, "success", base)))
	require.Equal(t, commit, r.next(t))
	first := r.reader.Begin(commit).Generation
	require.NotZero(t, first)
	r.publish(t, copyMarker(t, "status", "failure", contracts.GithubCIMarker{BodyOmitted: "past the hub's max payload", Event: "status",
		Delivery: nextDelivery(), Repository: "acme/a", ObjectID: "31337", HeadSHA: sha}))
	require.Equal(t, commit, r.next(t))
	require.Greater(t, r.reader.Begin(commit).Generation, first)
	require.Zero(t, r.reader.Begin(Object{Repo: "acme/a", Kind: KindRun, ID: sha}).Generation, "a run of the same id")
	require.Equal(t, map[string]float64{`kind="status",form="copy"`: 1, `kind="status",form="marker"`: 1}, r.samples(t, "broker_github_events_total"))
}

// An id the reader cannot key an object by moves nothing, since a key no route reads could never
// meet its event: a run id with a leading zero, a run id of 0, a commit that is no 40-character
// SHA, a body that names no repository, and an envelope that is no JSON are each counted
// undecodable. A SHA GitHub would write in lower case and a body writes in upper case moves the
// lower-case commit, the key a route's canonical SHA names. Each bad message is followed on its
// subscription by a good one, which arrives after it, so the test reads its effect, not its
// absence.
func TestNonCanonicalIDsMoveNothing(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	upper := Object{Repo: "acme/a", Kind: KindCommit, ID: sha}
	r.publish(t, copyOf(t, "status", "success", statusBody("acme/a", "4198CDA5FD0AE76E055089846F40F7BE0D10DCF4", "success", base)))
	require.Equal(t, upper, r.next(t), "an upper-case SHA moves the lower-case commit")

	noRepository := runBody("acme/a", 9, 1, "requested", base)
	delete(noRepository, "repository")
	shortSHA := statusBody("acme/a", sha[:39], "success", base)
	for name, bad := range map[string]event{
		"a run id with a leading zero": laneMarkerOf(t, contracts.GithubCIMarker{BodyOmitted: "past the hub's max payload", Event: contracts.GithubWorkflowRun,
			Action: "requested", Delivery: nextDelivery(), Repository: "acme/a", ObjectID: "007", RunAttempt: "1"}),
		"a run id of 0": lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 0, 1, "requested", base)),
		"a body with no repository": {subject: contracts.GithubCISubject("acme", "a", contracts.GithubWorkflowRun),
			item: lane(t, contracts.GithubWorkflowRun, noRepository).item},
		"an envelope that is no JSON": {subject: contracts.GithubCISubject("acme", "a", contracts.GithubWorkflowRun)},
	} {
		before := r.samples(t, "broker_github_events_total")[`kind="workflow_run",form="undecodable"`]
		if name == "an envelope that is no JSON" {
			require.NoError(t, r.admin.Publish(bad.subject, []byte("not json")))
		} else {
			r.publish(t, bad)
		}
		r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 8, 1, "requested", base)))
		require.Equal(t, run8, r.next(t), "%s moved an object before the good run that followed it", name)
		require.Equal(t, before+1, r.samples(t, "broker_github_events_total")[`kind="workflow_run",form="undecodable"`], name)
	}
	r.publish(t, copyOf(t, "status", "success", shortSHA))
	r.publish(t, copyOf(t, "status", "success", statusBody("acme/a", sha, "success", base)))
	require.Equal(t, upper, r.next(t), "a 39-character SHA moved an object")
	require.Equal(t, float64(1), r.samples(t, "broker_github_events_total")[`kind="status",form="undecodable"`])
	require.Zero(t, r.reader.Begin(Object{Repo: "acme/a", Kind: KindRun, ID: "007"}).Generation)
	require.Zero(t, r.reader.Begin(Object{Repo: "acme/a", Kind: KindRun, ID: "0"}).Generation)
	require.Zero(t, r.reader.Begin(Object{Repo: "acme/a", Kind: KindRun, ID: "9"}).Generation)
}

// A fill whose object an event moves between its Begin and its answer is never fresh. The control,
// the same fill with no event between, is fresh, so the check can answer true and the case's false
// comes from the generation alone.
func TestFillRacingEventIsNotFresh(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	control := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, control, control.At.Add(time.Minute)), "control: no event between Begin and the answer")

	racing := r.reader.Begin(run7)
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "completed", base)))
	require.Equal(t, run7, r.next(t))
	require.False(t, r.reader.Fresh(run7, racing, racing.At.Add(time.Minute)), "an event moved the run between Begin and the answer")
	require.Equal(t, racing.Epoch, r.reader.Begin(run7).Epoch, "the epoch did not move: the generation alone answers false")
}

// An answer is fresh only while an event of its kind from its repository reached the reader within
// CoverageWindow: none at all, one from another repository, and one of another kind from the same
// repository each leave it unfresh, and a workflow_run of another run of the repository covers it,
// until CoverageWindow after that event.
func TestFreshNeedsCoverage(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	unfresh := func(why string) {
		t.Helper()
		s := r.reader.Begin(run7)
		require.False(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), why)
	}
	unfresh("no event has reached the reader")
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/b", 9, 1, "requested", base)))
	require.Equal(t, Object{Repo: "acme/b", Kind: KindRun, ID: "9"}, r.next(t))
	unfresh("a workflow_run of another repository")
	r.publish(t, copyOf(t, "status", "success", statusBody("acme/a", sha, "success", base)))
	require.Equal(t, Object{Repo: "acme/a", Kind: KindCommit, ID: sha}, r.next(t))
	unfresh("a status of the repository, which covers its commits and not its runs")

	r.cover(t)
	s := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "a workflow_run of another run of acme/a covers run 7")
	r.clock.Set(base.Add(CoverageWindow - 2*time.Minute))
	s = r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, s, base.Add(CoverageWindow-time.Second)), "within CoverageWindow of the covering event")
	require.False(t, r.reader.Fresh(run7, s, base.Add(CoverageWindow)), "CoverageWindow after the covering event")
}

// A fresh answer ends at Limit from its Begin: fresh a second before, and not at Limit, nor at its
// Begin's own moment, nor before it.
func TestFreshEndsAtLimit(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	s := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, s, s.At.Add(5*time.Minute-time.Second)))
	require.False(t, r.reader.Fresh(run7, s, s.At.Add(5*time.Minute)))
	require.False(t, r.reader.Fresh(run7, s, s.At))
	require.False(t, r.reader.Fresh(run7, s, s.At.Add(-time.Second)))
}

// With a limit of 0 the reader observes only: no answer is fresh, however soon after its Begin.
// The control is the same steps on a reader whose limit is a minute, which answers fresh.
func TestObserveModeIsNeverFresh(t *testing.T) {
	t.Parallel()
	for limit, want := range map[time.Duration]bool{0: false, time.Minute: true} {
		r := startRig(t, limit)
		r.cover(t)
		s := r.reader.Begin(run7)
		for _, after := range []time.Duration{time.Nanosecond, time.Second, 30 * time.Second} {
			require.Equal(t, want, r.reader.Fresh(run7, s, s.At.Add(after)), "limit %s, %s after Begin", limit, after)
		}
	}
}

// The reader's first connect moves the epoch from 0 to 1, so an answer stamped before it, in epoch
// 0, is not fresh after it: events published before the reader connected never reached it. The
// control is the same stamp in the epoch of the connect, which is fresh.
func TestFirstConnectMovesTheEpoch(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	s := r.reader.Begin(run7)
	require.Equal(t, uint64(1), s.Epoch, "the first connect's step")
	require.True(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "control: a stamp in the epoch of the connect")
	early := s
	early.Epoch = 0
	require.False(t, r.reader.Fresh(run7, early, early.At.Add(time.Minute)), "a stamp taken before the first connect")
}

// The epoch moves on a disconnect and on the reconnect after it, two steps for a server restart,
// and on a slow consumer, one step: nats.go's one callback as a subscription enters that state.
// An answer stamped before either is not fresh after it.
func TestEpochMovesOnDisconnectReconnectAndSlowConsumer(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	before := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "control: connected, no epoch step yet")

	r.server.Stop(t)
	testwait.Until(t, "the disconnect's epoch step", func() (uint64, bool) {
		epoch := r.reader.Begin(run7).Epoch
		return epoch, epoch == before.Epoch+1
	})
	require.False(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "disconnected")
	r.server.Start(t)
	r.restarted(t)
	testwait.Until(t, "the reconnect's epoch step", func() (uint64, bool) {
		epoch := r.reader.Begin(run7).Epoch
		return epoch, epoch == before.Epoch+2
	})
	require.False(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "an answer stamped before the restart")
	require.Equal(t, before.Epoch+2, r.reader.Begin(run7).Epoch, "a restart is two steps")
	require.Equal(t, float64(before.Epoch+2), r.samples(t, "broker_github_reader_epoch")[""])

	r.stall(t)
	r.flood(t, pendingMessages)
	testwait.Until(t, "the slow consumer's epoch step", func() (uint64, bool) {
		epoch := r.reader.Begin(run7).Epoch
		return epoch, epoch == before.Epoch+3
	})
	require.Positive(t, r.samples(t, "broker_github_reader_dropped_total")[""])
}

// Fresh never waits on nats.go's connection lock, which a reconnect holds through its dial and its
// wait for the server's INFO, up to the 2 s connect timeout, so a request on the store's path never
// waits on a reconnect. With the gate between the reader and the hub shut, the reader's reconnect
// is held inside that wait, and Fresh answers within 50 ms that the answer stamped before the cut
// is not fresh. Two controls: the same stamp is fresh through the open gate, and IsConnected,
// called at the moment Fresh answered, waits on the lock past 500 ms, so the lock was held.
func TestFreshAnswersWithoutWaitingOnAHeldReconnect(t *testing.T) {
	t.Parallel()
	r := startRigOn(t, 5*time.Minute, true)
	r.cover(t)
	s := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "control: connected through the open gate")

	r.gate.shutNow()
	testwait.Receive(t, "the reader's reconnect, held by the shut gate", r.gate.held)
	began := time.Now()
	fresh := r.reader.Fresh(run7, s, s.At.Add(time.Minute))
	took := time.Since(began)
	began = time.Now()
	connected := r.reader.Conn().IsConnected()
	waited := time.Since(began)
	require.False(t, fresh, "an answer stamped before the cut, while the reader reconnects")
	require.Less(t, took, 50*time.Millisecond, "Fresh waited on the held reconnect")
	require.False(t, connected)
	require.Greater(t, waited, 500*time.Millisecond, "control: IsConnected at the same moment did not wait on the reconnect's lock, so the test held nothing")
}

// A message dropped after nats.go's one slow-consumer callback moves no epoch, and it still leaves
// no answer stamped before it fresh: the drop count moved. The control is the same stamp checked
// after the first drop and before the second, which is fresh.
func TestDropAfterTheSlowConsumerCallbackIsNotFresh(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	r.stall(t)
	before := r.reader.Begin(run7)
	r.flood(t, pendingMessages)
	s := testwait.Until(t, "the one drop and the slow consumer's epoch step", func() (Stamp, bool) {
		s := r.reader.Begin(run7)
		return s, s.Dropped == before.Dropped+1 && s.Epoch == before.Epoch+1
	})
	require.True(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "control: no drop since the stamp")

	r.flood(t, 1)
	testwait.Until(t, "a second drop", func() (uint64, bool) {
		dropped := r.reader.Begin(run7).Dropped
		return dropped, dropped > s.Dropped
	})
	require.Equal(t, s.Epoch, r.reader.Begin(run7).Epoch, "nats.go reports a slow consumer once, so the second drop moved no epoch")
	require.False(t, r.reader.Fresh(run7, s, s.At.Add(time.Minute)), "a message was dropped after the stamp")
}

// An object's state is kept until Limit and a minute after its last event, so no prune brings back
// the generation a stamp taken before that event holds. With Limit 10m: a stamp of a run no event
// named yet, an event of the run a second later, and the check 5m2s after the stamp, which a prune
// at Limit/2 would answer fresh, is not fresh. Past Limit and a minute after the event the state is
// pruned, and the stamp, now older than Limit, is not fresh either.
func TestPruneNeverRevivesAStamp(t *testing.T) {
	t.Parallel()
	r := startRig(t, 10*time.Minute)
	r.cover(t)
	s := r.reader.Begin(run7)
	require.Zero(t, s.Generation)
	r.clock.Set(base.Add(time.Second))
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "requested", base)))
	require.Equal(t, run7, r.next(t))

	require.False(t, r.reader.Fresh(run7, s, base.Add(time.Second+5*time.Minute+time.Second)))
	require.NotZero(t, r.reader.Begin(run7).Generation, "the run's state is kept within Limit and a minute of its event")
	require.False(t, r.reader.Fresh(run7, s, base.Add(time.Second+10*time.Minute+time.Minute+time.Second)))
	require.Zero(t, r.reader.Begin(run7).Generation, "the run's state is pruned past Limit and a minute after its event")
}

// A completed workflow_run marks its run's attempt completed, and a completed workflow_job its job,
// in any form: the CI lane's envelope, its marker, and GitHub's lane's copy. A run or a job not
// completed is not marked, nor the same ids in another repository or another attempt. A mark
// survives a server restart, an epoch step, and ends MarkLife after its event.
func TestCompletionMarks(t *testing.T) {
	t.Parallel()
	r := startRig(t, 5*time.Minute)
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 2, "completed", base)))
	require.Equal(t, run7, r.next(t))
	require.True(t, r.reader.RunAttemptCompleted("acme/a", 7, 2))
	require.False(t, r.reader.RunAttemptCompleted("acme/a", 7, 1), "another attempt")
	require.False(t, r.reader.RunAttemptCompleted("acme/b", 7, 2), "another repository")
	require.False(t, r.reader.RunAttemptCompleted("acme/a", 8, 2), "another run")
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 9, 1, "in_progress", base)))
	require.Equal(t, Object{Repo: "acme/a", Kind: KindRun, ID: "9"}, r.next(t))
	require.False(t, r.reader.RunAttemptCompleted("acme/a", 9, 1), "a run in progress")
	r.publish(t, laneMarker(t, contracts.GithubWorkflowRun, runBody("acme/a", 11, 3, "completed", base)))
	require.Equal(t, Object{Repo: "acme/a", Kind: KindRun, ID: "11"}, r.next(t))
	require.True(t, r.reader.RunAttemptCompleted("acme/a", 11, 3), "a marker's")

	r.publish(t, lane(t, contracts.GithubWorkflowJob, jobBody("acme/a", 100, 7, 2, "in_progress", base, time.Time{})))
	r.publish(t, lane(t, contracts.GithubWorkflowJob, jobBody("acme/a", 99, 7, 2, "completed", base, base)))
	r.publish(t, copyOf(t, contracts.GithubWorkflowJob, "completed", jobBody("acme/a", 102, 7, 2, "completed", base, base)))
	r.publish(t, laneMarker(t, contracts.GithubWorkflowJob, jobBody("acme/a", 103, 7, 2, "completed", base, base)))
	for _, job := range []int64{99, 102, 103} {
		testwait.Until(t, "the completed job's mark", func() (bool, bool) {
			done := r.reader.JobCompleted("acme/a", job)
			return done, done
		})
	}
	require.False(t, r.reader.JobCompleted("acme/a", 100), "a job in progress, published before a completed one on the same subscription")
	require.False(t, r.reader.JobCompleted("acme/b", 99), "another repository")

	r.server.Stop(t)
	r.server.Start(t)
	r.restarted(t)
	require.True(t, r.reader.RunAttemptCompleted("acme/a", 7, 2), "after a restart")
	require.True(t, r.reader.JobCompleted("acme/a", 99), "after a restart")

	r.clock.Set(base.Add(MarkLife - time.Second))
	require.True(t, r.reader.RunAttemptCompleted("acme/a", 7, 2))
	require.True(t, r.reader.JobCompleted("acme/a", 99))
	r.clock.Set(base.Add(MarkLife))
	require.False(t, r.reader.RunAttemptCompleted("acme/a", 7, 2), "MarkLife after its event")
	require.False(t, r.reader.JobCompleted("acme/a", 99), "MarkLife after its event")
}

// The lag of an event is its receipt on the reader's clock less the time its body names: a run's
// updated_at, a job's completed_at, or its started_at while it has none, and a status's updated_at.
// A marker names no time and adds no observation.
func TestLagObservedFromBodyTime(t *testing.T) {
	t.Parallel()
	r := startRig(t, 0)
	now := base.Add(time.Hour)
	r.clock.Set(now)
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "completed", now.Add(-3*time.Second))))
	require.Equal(t, run7, r.next(t))
	r.publish(t, laneMarker(t, contracts.GithubWorkflowRun, runBody("acme/a", 8, 1, "completed", now.Add(-time.Hour))))
	require.Equal(t, run8, r.next(t))
	r.publish(t, lane(t, contracts.GithubWorkflowJob, jobBody("acme/a", 99, 7, 1, "completed", now.Add(-time.Minute), now.Add(-10*time.Second))))
	r.publish(t, lane(t, contracts.GithubWorkflowJob, jobBody("acme/a", 100, 7, 1, "in_progress", now.Add(-20*time.Second), time.Time{})))
	testwait.Until(t, "both jobs counted", func() (map[string]float64, bool) {
		events := r.samples(t, "broker_github_events_total")
		return events, events[`kind="workflow_job",form="lane"`] == 2
	})
	r.publish(t, copyOf(t, "status", "success", statusBody("acme/a", sha, "success", now.Add(-time.Second))))
	require.Equal(t, Object{Repo: "acme/a", Kind: KindCommit, ID: sha}, r.next(t))

	require.Equal(t, map[string]float64{`kind="workflow_run"`: 1, `kind="workflow_job"`: 2, `kind="status"`: 1}, r.samples(t, "broker_github_event_lag_seconds_count"))
	require.Equal(t, map[string]float64{`kind="workflow_run"`: 3, `kind="workflow_job"`: 30, `kind="status"`: 1}, r.samples(t, "broker_github_event_lag_seconds_sum"))
}

// The hub admits the reader through the auth service as cipher/<account>, holding exactly the
// subscriptions its grant names (natsgrant.CipherEvents), none refused: so a message on GitHub's
// lane that is no CI event, a pull request's, is not received, while a workflow_run published after
// it is.
func TestReaderGetsOnlyItsGrantedSubjects(t *testing.T) {
	t.Parallel()
	r := startRig(t, 0)
	user, subscriptions := r.connection(t)
	require.Equal(t, "cipher/"+cipherAccount, user)
	require.ElementsMatch(t, natsgrant.CipherEvents(), subscriptions)

	pr := contracts.Envelope{EventID: "event-id", Source: "github", SourceEventID: nextDelivery(), Topic: "notifications.github.acme.a.pr.1",
		DedupeKey: "github.pr", IssuedAt: contracts.NowMillis(), PayloadSummary: "pr", Payload: `{"action":"opened"}`, TraceID: "trace-id"}
	r.publish(t, event{subject: pr.Topic, item: pr})
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "requested", base)))
	require.Equal(t, run7, r.next(t))
	require.Equal(t, map[string]float64{`kind="workflow_run",form="lane"`: 1}, r.samples(t, "broker_github_events_total"))
	require.NotContains(t, strings.ToLower(r.log.String()), "permissions violation", "the hub refused a subscription of the reader's")
}
