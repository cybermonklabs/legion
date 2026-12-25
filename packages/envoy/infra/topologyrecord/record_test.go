package topologyrecord_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The deployment's render reads the topology Job's record byte by byte, so a run's two updates are
// held to their bytes: the data with its keys sorted, and the rest of the object as the API server
// answered it.
func TestTheTopologyJobsUpdatesKeepTheirBytes(t *testing.T) {
	t.Parallel()
	a := startAPI(t, storedConfigMap(t, map[string]string{"kept": "a key of <another> writer", "result": "passed", "refused": "[]",
		"owed": "[]", "failure": "earlier", "job-hold": "earlier"}))
	job := topologyrecord.Run{ConfigMap: a.inCluster(), ID: strings.Repeat("0a", 16)}
	ctx := testwait.Context(t)
	require.NoError(t, job.Start(ctx, digest, &topologyrecord.JobHold{Hold: "reserved", RunID: job.ID,
		Generations: map[string]int64{"legion/cipherd": 3, "envoy/envoy-broker": 7}}))
	changes := []reconcile.Change{
		{Stream: topology.ControlStream, Owed: "its byte limit waits", Owing: reconcile.OwedUnresolved},
		{Stream: topology.Stream, Field: "subjects", Owed: "the lane key", Owing: reconcile.OwedLane},
	}
	refusals := errors.Join(
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.Stream, Field: "subjects", Declared: `"notifications.envoy.notice.>"`, Deployed: "absent"}, Reason: "held"},
		&reconcile.MissingBucket{Stream: "KV_" + topology.InterestBucket, Bucket: topology.InterestBucket},
		errors.New("update stream ENVOY_MEASURE: the hub <went> away"),
	)
	superseded, err := job.End(ctx, topologyrecord.OutcomeOf(changes, refusals))
	require.NoError(t, err)
	require.False(t, superseded)
	require.Equal(t, []string{startBytes + objectBytes, endBytes + strings.Replace(objectBytes, `"resourceVersion":"7"`, `"resourceVersion":"8"`, 1)}, a.updates)
}

const (
	startBytes = `{"apiVersion":"v1","data":{"digest":"1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b",` +
		`"job-hold":"{\"hold\":\"reserved\",\"runId\":\"0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a\",\"generations\":{\"envoy/envoy-broker\":7,\"legion/cipherd\":3}}",` +
		`"kept":"a key of \u003canother\u003e writer","run-id":"0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"},`
	endBytes = `{"apiVersion":"v1","data":{"digest":"1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b",` +
		`"failure":"update stream ENVOY_MEASURE: the hub \u003cwent\u003e away",` +
		`"job-hold":"{\"hold\":\"reserved\",\"runId\":\"0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a\",\"generations\":{\"envoy/envoy-broker\":7,\"legion/cipherd\":3}}",` +
		`"kept":"a key of \u003canother\u003e writer",` +
		`"owed":"[{\"store\":\"ENVOY_CONTROL\",\"reason\":\"unresolved\"},{\"store\":\"ENVOY_NOTIFICATIONS\",\"field\":\"subjects\",\"reason\":\"lane key\"}]",` +
		`"refused":"[{\"store\":\"ENVOY_NOTIFICATIONS\",\"consumer\":\"\",\"field\":\"subjects\",\"hub\":\"absent\",\"row\":\"\\\"notifications.envoy.notice.\u003e\\\"\"},{\"missingBucket\":\"envoy_interests\"}]",` +
		`"result":"failed","run-id":"0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"},`
	objectBytes = `"immutable":false,"kind":"ConfigMap","metadata":{"name":"envoy-topology-report","namespace":"envoy","uid":"5f0c",` +
		`"resourceVersion":"7","creationTimestamp":"2026-12-01T00:00:00Z","labels":{"app":"envoy"},"annotations":{"note":"a \u003cb\u003e \u0026 c"},` +
		`"managedFields":[{"manager":"render","operation":"Update","apiVersion":"v1","time":"2026-12-01T00:00:00Z","fieldsType":"FieldsV1",` +
		`"fieldsV1":{"f:data":{".":{},"f:kept":{}}}}]}}`
)

func TestDenyInputUsesTheRunsConditionalEnd(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"wait", "wait:cipherd", "list", "none"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			a := startAPI(t, storedConfigMap(t, map[string]string{"lanes": "on", "session-max-age": "3h0m0s"}))
			ctx := testwait.Context(t)
			first := topologyrecord.NewRun(a.inCluster())
			require.NoError(t, first.Start(ctx, digest, nil))
			a.raceNextUpdate(func() {
				later := topologyrecord.NewRun(a.inCluster())
				if err := later.Start(ctx, digest, nil); err != nil {
					t.Errorf("later start: %v", err)
				}
				if _, err := later.End(ctx, topologyrecord.Outcome{DenyInput: input}); err != nil {
					t.Errorf("later end: %v", err)
				}
			})
			older := "list"
			if input == older {
				older = "wait"
			}
			superseded, err := first.End(ctx, topologyrecord.Outcome{DenyInput: older})
			require.NoError(t, err)
			require.True(t, superseded)
			require.Equal(t, input, a.data()["deny-input"])
			require.Equal(t, "on", a.data()["lanes"])
			require.Equal(t, "3h0m0s", a.data()["session-max-age"])
			job := topologyrecord.NewRun(a.inCluster())
			require.NoError(t, job.Start(ctx, digest, nil))
			require.NotContains(t, a.data(), "deny-input")
			superseded, err = job.End(ctx, topologyrecord.Outcome{DenyInput: "none"})
			require.NoError(t, err)
			require.False(t, superseded)
			require.Equal(t, "none", a.data()["deny-input"])
		})
	}
}

func TestStartReadingUsesTheHeldSettingsOfItsSuccessfulUpdate(t *testing.T) {
	t.Parallel()
	a := startAPI(t, storedConfigMap(t, map[string]string{"session-max-age": "2h0m0s"}))
	job := topologyrecord.NewRun(a.inCluster())
	ctx := testwait.Context(t)
	a.raceNextUpdate(func() {
		held, err := topologyrecord.StartHeld(ctx, a.operator(), &recordName, digest, standing)
		if err != nil {
			t.Errorf("held start: %v", err)
			return
		}
		if _, err := held.End(ctx, topologyrecord.Outcome{}, heldKeys); err != nil {
			t.Errorf("held end: %v", err)
		}
	})
	data, err := job.StartReading(ctx, digest, holdOf(job))
	require.NoError(t, err)
	require.Equal(t, "on", data["lanes"])
	require.Equal(t, "3h0m0s", data["session-max-age"])
	require.Equal(t, job.ID, a.data()["run-id"])
	require.Equal(t, "on", a.data()["lanes"])
	require.Equal(t, "3h0m0s", a.data()["session-max-age"])
}
