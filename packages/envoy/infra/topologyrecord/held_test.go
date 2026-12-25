package topologyrecord_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	digest   = strings.Repeat("1b", 32)
	heldKeys = topologyrecord.HeldKeys{Lanes: true, SessionMaxAge: 3 * time.Hour}
	refusal  = topologyrecord.Outcome{Refused: []topologyrecord.Refused{{Store: "ENVOY_MEASURE", Field: "max_bytes", Hub: "2", Row: "1"}}}
	failure  = topologyrecord.Outcome{Failures: []error{errors.New("the hub went away")}}
)

func holdOf(job topologyrecord.Run) *topologyrecord.JobHold {
	return &topologyrecord.JobHold{Hold: "off", RunID: job.ID, Generations: map[string]int64{"envoy/envoy-broker": 7}}
}

func standing(context.Context) (bool, error) { return true, nil }

func startHeld(t *testing.T, a *api) *topologyrecord.Held {
	t.Helper()
	return startHeldIn(t, a, standing)
}

func endHeld(t *testing.T, held *topologyrecord.Held, o topologyrecord.Outcome, keys topologyrecord.HeldKeys) {
	t.Helper()
	superseded, err := held.End(testwait.Context(t), o, keys)
	require.NoError(t, err)
	require.False(t, superseded)
}

func runJob(t *testing.T, a *api, o topologyrecord.Outcome) topologyrecord.Run {
	t.Helper()
	job := topologyrecord.NewRun(a.inCluster())
	require.NoError(t, job.Start(testwait.Context(t), digest, holdOf(job)))
	superseded, err := job.End(testwait.Context(t), o)
	require.NoError(t, err)
	require.False(t, superseded)
	return job
}

// A held run that ends passed or refused records that it was given the lanes and the session age it
// applied. Its start leaves both as the last held run recorded them, and so does an end that
// failed, whose applied age is not known. An end with no lanes, or that applied no age, leaves that
// key alone.
func TestAHeldRunRecordsItsKeysWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		before     map[string]string
		outcome    topologyrecord.Outcome
		keys       topologyrecord.HeldKeys
		lanes, age string
	}{
		{name: "passed, on a new record", outcome: topologyrecord.Outcome{}, keys: heldKeys, lanes: "on", age: "3h0m0s"},
		{name: "refused", before: map[string]string{"session-max-age": "2h0m0s"}, outcome: refusal, keys: heldKeys, lanes: "on", age: "3h0m0s"},
		{name: "refused, with no age applied", before: map[string]string{"session-max-age": "2h0m0s"}, outcome: refusal, keys: topologyrecord.HeldKeys{Lanes: true}, lanes: "on", age: "2h0m0s"},
		{name: "failed", before: map[string]string{"session-max-age": "2h0m0s"}, outcome: failure, keys: heldKeys, lanes: "", age: "2h0m0s"},
		{name: "passed without the lanes", before: map[string]string{"lanes": "on", "session-max-age": "2h0m0s"}, keys: topologyrecord.HeldKeys{SessionMaxAge: 90 * time.Minute}, lanes: "on", age: "1h30m0s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := startAPI(t, storedConfigMap(t, row.before))
			held := startHeld(t, a)
			require.Equal(t, row.before["lanes"], a.data()["lanes"], "the start changed the lanes")
			require.Equal(t, row.before["session-max-age"], a.data()["session-max-age"], "the start changed the age")
			endHeld(t, held, row.outcome, row.keys)
			require.Equal(t, row.outcome.Result(), a.data()["result"])
			require.Equal(t, row.lanes, a.data()["lanes"])
			require.Equal(t, row.age, a.data()["session-max-age"])
		})
	}
}

func TestATopologyRunAfterAHeldRunKeepsTheHeldKeys(t *testing.T) {
	t.Parallel()
	a := startAPI(t, storedConfigMap(t, nil))
	endHeld(t, startHeld(t, a), topologyrecord.Outcome{}, heldKeys)
	job := runJob(t, a, refusal)
	require.Equal(t, map[string]string{
		"run-id": job.ID, "digest": digest, "result": "refused",
		"refused":  `[{"store":"ENVOY_MEASURE","consumer":"","field":"max_bytes","hub":"2","row":"1"}]`,
		"job-hold": `{"hold":"off","runId":"` + job.ID + `","generations":{"envoy/envoy-broker":7}}`,
		"lanes":    "on", "session-max-age": "3h0m0s",
	}, a.data())
}

// The held run replaces the shared fields, the Job's result among them, and keeps job-hold, which
// the Job alone writes, with every key of another writer.
func TestAHeldRunAfterATopologyRunKeepsItsKeys(t *testing.T) {
	t.Parallel()
	a := startAPI(t, storedConfigMap(t, map[string]string{"kept": "a key of another writer"}))
	job := runJob(t, a, failure)
	jobHold := `{"hold":"off","runId":"` + job.ID + `","generations":{"envoy/envoy-broker":7}}`

	held := startHeld(t, a)
	started := a.data()
	require.NotEqual(t, job.ID, started["run-id"])
	require.Equal(t, map[string]string{"run-id": started["run-id"], "digest": digest, "job-hold": jobHold, "kept": "a key of another writer"}, started)

	endHeld(t, held, topologyrecord.Outcome{Owed: []topologyrecord.Owed{{Store: "ENVOY_CONTROL", Reason: topologyrecord.ReasonUnresolved}}}, heldKeys)
	ended := maps.Clone(started)
	maps.Copy(ended, map[string]string{"result": "passed", "owed": `[{"store":"ENVOY_CONTROL","reason":"unresolved"}]`, "lanes": "on", "session-max-age": "3h0m0s"})
	require.Equal(t, ended, a.data())
}

// Each update names the resource version its writer read, so a write another writer's overtook is
// refused, not landed over that writer's keys, and either run reads the record and writes again.
// Each case lands one writer's update between the other's read and update.
func TestTwoRacingWritersLoseNoKey(t *testing.T) {
	t.Parallel()
	type race struct {
		*api
		ctx context.Context
		job topologyrecord.Run
	}
	begin := func(t *testing.T) race {
		t.Helper()
		t.Parallel()
		a := startAPI(t, storedConfigMap(t, map[string]string{"kept": "a key of another writer"}))
		return race{api: a, ctx: testwait.Context(t), job: topologyrecord.NewRun(a.inCluster())}
	}
	requireAll := func(t *testing.T, r race) {
		t.Helper()
		data := r.data()
		require.Equal(t, "on", data["lanes"], "the held run's lanes are lost")
		require.Equal(t, "3h0m0s", data["session-max-age"], "the held run's age is lost")
		require.Equal(t, `{"hold":"off","runId":"`+r.job.ID+`","generations":{"envoy/envoy-broker":7}}`, data["job-hold"], "the Job's job-hold is lost")
		require.Equal(t, "a key of another writer", data["kept"], "another writer's key is lost")
	}

	t.Run("the Job starts inside the held run's end", func(t *testing.T) {
		r := begin(t)
		held := startHeld(t, r.api)
		r.raceNextUpdate(func() {
			if err := r.job.Start(r.ctx, digest, holdOf(r.job)); err != nil {
				t.Errorf("the Job's start: %v", err)
			}
		})
		superseded, err := held.End(r.ctx, refusal, heldKeys)
		require.NoError(t, err)
		require.True(t, superseded)
		requireAll(t, r)
		require.Equal(t, r.job.ID, r.data()["run-id"])
		require.NotContains(t, r.data(), "result", "the held run wrote its result under the Job's id")
		superseded, err = r.job.End(r.ctx, topologyrecord.Outcome{})
		require.NoError(t, err)
		require.False(t, superseded)
		requireAll(t, r)
		require.Equal(t, "passed", r.data()["result"])
	})

	t.Run("the Job ends inside the held run's start", func(t *testing.T) {
		r := begin(t)
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		r.raceNextUpdate(func() {
			if superseded, err := r.job.End(r.ctx, failure); err != nil || superseded {
				t.Errorf("the Job's end: superseded %t, %v", superseded, err)
			}
		})
		held := startHeld(t, r.api)
		require.NotEqual(t, r.job.ID, r.data()["run-id"])
		require.NotContains(t, r.data(), "failure", "the Job's failure stands in the held run's record")
		endHeld(t, held, topologyrecord.Outcome{}, heldKeys)
		requireAll(t, r)
	})

	t.Run("the held run ends inside the Job's start", func(t *testing.T) {
		r := begin(t)
		held := startHeld(t, r.api)
		r.raceNextUpdate(func() {
			if superseded, err := held.End(r.ctx, topologyrecord.Outcome{}, heldKeys); err != nil || superseded {
				t.Errorf("the held run's end: superseded %t, %v", superseded, err)
			}
		})
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		requireAll(t, r)
		require.Equal(t, r.job.ID, r.data()["run-id"])
		require.Equal(t, digest, r.data()["digest"])
		require.NotContains(t, r.data(), "result", "the held run's result stands under the Job's id")
	})

	t.Run("the held run starts inside the Job's end", func(t *testing.T) {
		r := begin(t)
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		var held *topologyrecord.Held
		operator := r.operator()
		r.raceNextUpdate(func() {
			var err error
			if held, err = topologyrecord.StartHeld(r.ctx, operator, &recordName, digest, standing); err != nil {
				t.Errorf("the held run's start: %v", err)
			}
		})
		superseded, err := r.job.End(r.ctx, failure)
		require.NoError(t, err)
		require.True(t, superseded)
		require.NotContains(t, r.data(), "failure")
		endHeld(t, held, topologyrecord.Outcome{}, heldKeys)
		requireAll(t, r)
	})

	t.Run("the held run ends inside the Job's end", func(t *testing.T) {
		r := begin(t)
		held := startHeld(t, r.api)
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		r.raceNextUpdate(func() {
			if superseded, err := held.End(r.ctx, topologyrecord.Outcome{}, heldKeys); err != nil || !superseded {
				t.Errorf("the held run's end: superseded %t, %v", superseded, err)
			}
		})
		superseded, err := r.job.End(r.ctx, refusal)
		require.NoError(t, err)
		require.False(t, superseded)
		requireAll(t, r)
		require.Equal(t, r.job.ID, r.data()["run-id"])
		require.Equal(t, "refused", r.data()["result"])
	})

	t.Run("the Job ends inside the held run's end", func(t *testing.T) {
		r := begin(t)
		held := startHeld(t, r.api)
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		r.raceNextUpdate(func() {
			if superseded, err := r.job.End(r.ctx, refusal); err != nil || superseded {
				t.Errorf("the Job's end: superseded %t, %v", superseded, err)
			}
		})
		superseded, err := held.End(r.ctx, topologyrecord.Outcome{}, heldKeys)
		require.NoError(t, err)
		require.True(t, superseded)
		requireAll(t, r)
		require.Equal(t, r.job.ID, r.data()["run-id"])
		require.Equal(t, "refused", r.data()["result"])
	})

	t.Run("another writer's key lands inside the held run's end", func(t *testing.T) {
		r := begin(t)
		require.NoError(t, r.job.Start(r.ctx, digest, holdOf(r.job)))
		held := startHeld(t, r.api)
		configMap := r.inCluster()
		r.raceNextUpdate(func() {
			object, err := configMap.Read(r.ctx)
			if err == nil {
				object.Data["late"] = "another's"
				err = configMap.Write(r.ctx, object)
			}
			if err != nil {
				t.Errorf("the other writer: %v", err)
			}
		})
		endHeld(t, held, topologyrecord.Outcome{}, heldKeys)
		requireAll(t, r)
		require.Equal(t, "another's", r.data()["late"])
		require.Equal(t, "passed", r.data()["result"])
	})

	t.Run("a held run whose every update is overtaken fails", func(t *testing.T) {
		r := begin(t)
		held := startHeld(t, r.api)
		var overtake func()
		overtake = func() {
			r.mu.Lock()
			r.land(r.stored)
			r.mu.Unlock()
			r.raceNextUpdate(overtake)
		}
		r.raceNextUpdate(overtake)
		_, err := held.End(r.ctx, topologyrecord.Outcome{}, heldKeys)
		require.ErrorIs(t, err, topologyrecord.ErrConflict)
		require.NotContains(t, r.data(), "result")
	})
}

// A held run records its end once its command is stopped, whose context has then ended.
func TestAHeldRunRecordsItsEndAfterItsCommandIsStopped(t *testing.T) {
	t.Parallel()
	a := startAPI(t, storedConfigMap(t, nil))
	held := startHeld(t, a)
	stopped, stop := context.WithCancel(testwait.Context(t))
	stop()
	superseded, err := held.End(stopped, failure, heldKeys)
	require.NoError(t, err)
	require.False(t, superseded)
	require.Equal(t, "failed", a.data()["result"])
	require.Equal(t, "the hub went away", a.data()["failure"])
}

// With no target a held run needs no client and no read of its hold, writes nothing and fails
// nothing. A target it cannot read as a ConfigMap's name is refused, and so is a run with a target
// and no client, or no read of its hold, before it writes anything.
func TestTheTargetOfARecord(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	target, err := topologyrecord.ParseTarget("")
	require.NoError(t, err)
	require.Nil(t, target)
	held, err := topologyrecord.StartHeld(ctx, nil, target, digest, nil)
	require.NoError(t, err)
	endHeld(t, held, failure, heldKeys)

	target, err = topologyrecord.ParseTarget("envoy/envoy-topology-report")
	require.NoError(t, err)
	require.Equal(t, &recordName, target)
	_, err = topologyrecord.StartHeld(ctx, nil, target, digest, standing)
	require.ErrorContains(t, err, "envoy/envoy-topology-report")
	a := startAPI(t, storedConfigMap(t, nil))
	_, err = topologyrecord.StartHeld(ctx, a.operator(), target, digest, nil)
	require.ErrorContains(t, err, "envoy/envoy-topology-report")
	require.Empty(t, a.updates)

	for _, malformed := range []string{
		"envoy-topology-report", "/envoy-topology-report", "envoy/", "envoy/a/b", "Envoy/envoy-topology-report", "envoy/Report",
		"envoy.hub/envoy-topology-report", " envoy/envoy-topology-report", "envoy/envoy-topology-report\n", "envoy/../secrets/x",
		strings.Repeat("a", 64) + "/envoy-topology-report", "envoy/" + strings.Repeat("a", 254),
	} {
		target, err := topologyrecord.ParseTarget(malformed)
		require.ErrorContains(t, err, "ENVOY_TOPOLOGY_REPORT", "%q", malformed)
		require.NotContains(t, err.Error(), strings.TrimSpace(malformed), "the refusal repeats the value")
		require.Nil(t, target)
	}
}
