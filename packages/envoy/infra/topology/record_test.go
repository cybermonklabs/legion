package topology_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The grant a run expects is the first rule of the table that matches its pod input: the stand-up
// value with the cut state it passes, then a cut state unset with no switch value (a stack with no
// callout), a cut state set with no switch value, all three absent, and the switch value on, off
// or mixed. A run that expects no grant exits without acting. A malformed value of any variable
// apply reads, and of the generations where the record's variable is set, is refused.
func TestTheRunExpectsTheGrantItsPodInputNames(t *testing.T) {
	t.Parallel()
	const switchEnv, standUp, cut = "ENVOY_TOPOLOGY_AUTH_SWITCH", "ENVOY_TOPOLOGY_STAND_UP", "ENVOY_TOPOLOGY_CUT_STATE"
	for _, row := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"1: stand-up with the cut state set", map[string]string{standUp: "1", cut: "set", switchEnv: "mixed"}, "post-cut"},
		{"1: stand-up with the cut state unset", map[string]string{standUp: "1", cut: "unset", switchEnv: "on"}, "pre-cut"},
		{"1: stand-up with no cut state", map[string]string{standUp: "1"}, ""},
		{"2: a stack with no callout", map[string]string{cut: "unset"}, "pre-cut"},
		{"2: a stack with no callout and an empty switch", map[string]string{cut: "unset", switchEnv: ""}, "pre-cut"},
		{"3: the cut state set with no switch value", map[string]string{cut: "set"}, ""},
		{"4: a render that predates the pod input", map[string]string{}, ""},
		{"5: the switch on", map[string]string{cut: "set", switchEnv: "on"}, "post-cut"},
		{"5: the switch on before the cut state is committed", map[string]string{cut: "unset", switchEnv: "on"}, "post-cut"},
		{"6: the switch off", map[string]string{cut: "set", switchEnv: "off"}, "pre-cut"},
		{"7: the switch mixed", map[string]string{cut: "set", switchEnv: "mixed"}, ""},
		{"generations read only with the record", map[string]string{cut: "unset", "ENVOY_TOPOLOGY_AUTH_GENERATIONS": "not a list"}, "pre-cut"},
		{"a record with its generations", map[string]string{cut: "unset", "ENVOY_TOPOLOGY_REPORT": "envoy/envoy-topology-report",
			"ENVOY_TOPOLOGY_AUTH_GENERATIONS": "envoy/envoy-broker=7,legion/cipherd=3"}, "pre-cut"},
	} {
		got, err := command.ExpectedGrantOf(row.env)
		require.NoError(t, err, row.name)
		require.Equal(t, row.want, got, row.name)
	}
	for _, malformed := range []map[string]string{
		{switchEnv: "yes"},
		{standUp: "true"},
		{cut: ""},
		{cut: "cut"},
		{"ENVOY_TOPOLOGY_HOLD": "on"},
		{"ENVOY_COPIED_BUCKET_REPAIR": "recreate"},
		{"ENVOY_TOPOLOGY_REPORT": "envoy-topology-report"},
		{"ENVOY_TOPOLOGY_REPORT": "envoy/envoy-topology-report", "ENVOY_TOPOLOGY_AUTH_GENERATIONS": "envoy/envoy-broker=1,envoy/envoy-broker=2"},
		{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.mailbox.>,notifications.envoy.control.>"},
		{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.control.>,notifications.envoy.control.>"},
		{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.control.>, notifications.envoy.mailbox.>"},
		{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.control.>,"},
		{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "aaaa"},
		{"ENVOY_TOPOLOGY_AUTH_CONF": "envoy-nats-config"},
	} {
		_, err := command.ExpectedGrantOf(malformed)
		require.Error(t, err, "%v", malformed)
	}
}

func TestThePodInputTakesOwnReleaseOnlyWithItsSetupAndRender(t *testing.T) {
	t.Parallel()
	const (
		setup     = "ENVOY_TOPOLOGY_SETUP"
		denied    = "ENVOY_TOPOLOGY_DENIED_FAMILIES"
		file      = "ENVOY_TOPOLOGY_AUTH_CONF_FILE"
		configMap = "ENVOY_TOPOLOGY_AUTH_CONF"
		list      = "notifications.envoy.control.>,notifications.envoy.mailbox.>"
		render    = "/srv/hub/rendered.conf"
		held      = "envoy/envoy-nats-config"
	)
	for _, row := range []struct {
		name    string
		env     map[string]string
		refused string
	}{
		{"own-release on Compose", map[string]string{setup: "compose", denied: "own-release", file: render}, ""},
		{"own-release on AWS", map[string]string{setup: "aws", denied: "own-release", file: render}, ""},
		{"a clustered list with an empty setup and file", map[string]string{setup: "", denied: list, file: "", configMap: held}, ""},
		{"own-release with no setup", map[string]string{denied: "own-release", file: render}, setup},
		{"own-release with an empty setup", map[string]string{setup: "", denied: "own-release", file: render}, setup},
		{"own-release on another setup", map[string]string{setup: "gcp", denied: "own-release", file: render}, setup},
		{"own-release on a setup in capitals", map[string]string{setup: "AWS", denied: "own-release", file: render}, setup},
		{"another setup with a clustered list", map[string]string{setup: "gcp", denied: list, configMap: held}, setup},
		{"a setup with no denied families", map[string]string{setup: "compose", file: render}, denied},
		{"a setup with no denied family", map[string]string{setup: "compose", denied: "", file: render}, denied},
		{"a setup with a list", map[string]string{setup: "aws", denied: list, configMap: held}, denied},
		{"a setup with wait", map[string]string{setup: "aws", denied: "wait", configMap: held}, denied},
		{"a setup with own-release inside a list", map[string]string{setup: "compose", denied: "notifications.envoy.control.>,own-release", file: render}, denied},
		{"own-release with no file", map[string]string{setup: "compose", denied: "own-release"}, file},
		{"own-release with an empty file", map[string]string{setup: "compose", denied: "own-release", file: ""}, file},
		{"own-release with the ConfigMap in place of the file", map[string]string{setup: "aws", denied: "own-release", configMap: held}, file},
		{"own-release with both the file and the ConfigMap", map[string]string{setup: "aws", denied: "own-release", file: render, configMap: held}, file},
		{"a list with the file", map[string]string{denied: list, file: render}, file},
		{"a list with both the file and the ConfigMap", map[string]string{denied: list, file: render, configMap: held}, file},
		{"wait with the file", map[string]string{denied: "wait", file: render}, file},
		{"the file alone", map[string]string{file: render}, file},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := command.ExpectedGrantOf(row.env)
			if row.refused == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, row.refused)
		})
	}
}

var (
	runIDForm   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	digestForm  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	owedReasons = []string{"topology job", "lane key", "containment cut", "unresolved", "held update", "waiting for the auth service", "deny read"}
)

type readRecord struct {
	runID, digest, result string
	refused               []map[string]string
	hasRefused            bool
	owed                  []map[string]string
	jobHold               *heldJob
}

type heldJob struct {
	Hold        string           `json:"hold"`
	RunID       string           `json:"runId"`
	Generations map[string]int64 `json:"generations"`
}

func stringFields(raw json.RawMessage) (map[string]string, error) {
	var fields map[string]string
	err := json.Unmarshal(raw, &fields)
	return fields, err
}

func sameKeys(fields map[string]string, keys ...string) bool {
	return slices.Equal(slices.Sorted(maps.Keys(fields)), slices.Sorted(slices.Values(keys)))
}

// The form is the one the record's writers and the render agreed.
func readAgreedRecord(data map[string]string) (readRecord, error) {
	r := readRecord{runID: data["run-id"], digest: data["digest"], result: data["result"]}
	if !runIDForm.MatchString(r.runID) {
		return r, fmt.Errorf("run-id %q is no 32 lowercase hex characters", r.runID)
	}
	if !digestForm.MatchString(r.digest) {
		return r, fmt.Errorf("digest %q is no bare lowercase hex SHA-256", r.digest)
	}
	_, held := data["result"]
	if held && !slices.Contains([]string{"passed", "refused", "failed"}, r.result) {
		return r, fmt.Errorf("result %q is none of passed, refused and failed", r.result)
	}
	if _, failed := data["failure"]; failed != (r.result == "failed") {
		return r, fmt.Errorf("failure present %t with the result %q", failed, r.result)
	}
	var raw []json.RawMessage
	if text, ok := data["refused"]; ok {
		r.hasRefused = true
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			return r, fmt.Errorf("refused: %w", err)
		}
		for _, entry := range raw {
			fields, err := stringFields(entry)
			if err != nil || !sameKeys(fields, "store", "consumer", "field", "hub", "row") && !sameKeys(fields, "missingBucket") {
				return r, fmt.Errorf("refused holds %s, no entry of the agreed forms (%v)", entry, err)
			}
			r.refused = append(r.refused, fields)
		}
	}
	if text, ok := data["owed"]; ok {
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			return r, fmt.Errorf("owed: %w", err)
		}
		r.owed = nil
		for _, entry := range raw {
			fields, err := stringFields(entry)
			if err != nil || fields["store"] == "" || !slices.Contains(owedReasons, fields["reason"]) {
				return r, fmt.Errorf("owed holds %s, no entry of the agreed form (%v)", entry, err)
			}
			for key := range fields {
				if !slices.Contains([]string{"store", "consumer", "field", "reason"}, key) {
					return r, fmt.Errorf("owed holds %s, with the key %s", entry, key)
				}
			}
			r.owed = append(r.owed, fields)
		}
	}
	if text, ok := data["job-hold"]; ok {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		r.jobHold = &heldJob{}
		if err := decoder.Decode(r.jobHold); err != nil || !slices.Contains([]string{"reserved", "off"}, r.jobHold.Hold) ||
			!runIDForm.MatchString(r.jobHold.RunID) || len(r.jobHold.Generations) == 0 {
			return r, fmt.Errorf("job-hold %s is no hold, run id and generations (%v)", text, err)
		}
	}
	return r, nil
}

// liftable mirrors the render's lift rule, which ignores what the record owes.
func liftable(r readRecord, pin string) bool {
	return r.digest == pin && r.result == "passed" && !r.hasRefused
}

// The record a run writes holds each key in the form its writers and the render agreed:
// a run id of 32 lowercase hex characters, the bare hex SHA-256 digest, a result of passed, refused
// or failed, the refused differences (a want of room as the field room, a missing copied bucket as
// missingBucket), the owed entries with their reasons, a failure only with failed, and job-hold
// with the hold, the run id and the generations. A record that owes and refuses nothing reads as
// liftable. The controls: a digest with a sha256: prefix reads as no record of the agreed form,
// and a refused key, even an empty one, holds the lift.
func TestTheRecordHoldsTheAgreedForm(t *testing.T) {
	t.Parallel()
	pin := sha256.Sum256([]byte("the pin's topology-stores.json"))
	digest := hex.EncodeToString(pin[:])
	runID := command.NewRunID()
	owed := []reconcile.Change{
		{Stream: topology.ControlStream, Owed: "its byte limit waits", Owing: reconcile.OwedUnresolved},
		{Stream: topology.Stream, Field: "allow_batched", From: "absent", To: "true", Owed: "the held update", Owing: reconcile.OwedHeldUpdate},
		{Stream: topology.Stream, Field: "subjects", From: "absent", To: `"notifications.envoy.notice.>"`, Owed: "the lane key", Owing: reconcile.OwedLane},
		{Stream: topology.MeasureStream},
	}
	refusals := errors.Join(
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.MeasureStream, Field: "max_bytes", Declared: "1048576", Deployed: "2097152"}, Reason: "lower"},
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.Stream, Consumer: topology.ClickHouseNotificationsDurable}, Reason: "held"},
		&reconcile.RoomRefusal{Stream: topology.CIEventsStream, Changes: []reconcile.Change{{Stream: topology.CIEventsStream, Field: "max_bytes", From: "1", To: "2"}},
			Err: &reconcile.APIError{Code: 500, ErrCode: 10047, Description: "insufficient storage resources available"}},
		&reconcile.RoomRefusal{Stream: topology.ControlStream, Create: true,
			Err: &reconcile.APIError{Code: 400, ErrCode: 10005, Description: "no suitable peers for placement, insufficient storage"}},
		&reconcile.MissingBucket{Stream: "KV_" + topology.InterestBucket, Bucket: topology.InterestBucket},
	)
	generations := map[string]int64{"envoy/envoy-broker": 7, "legion/cipherd": 3}

	refused, err := readAgreedRecord(command.WrittenRecord(runID, digest, "reserved", generations, owed, refusals))
	require.NoError(t, err)
	require.Equal(t, runID, refused.runID)
	require.Equal(t, "refused", refused.result)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_MEASURE", "consumer": "", "field": "max_bytes", "hub": "2097152", "row": "1048576"},
		{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "field": "", "hub": "absent", "row": "declared"},
		{"store": "ENVOY_CI_EVENTS", "consumer": "", "field": "room", "hub": "insufficient storage resources available (status 500, error code 10047)", "row": "max_bytes 2"},
		{"store": "ENVOY_CONTROL", "consumer": "", "field": "room", "hub": "no suitable peers for placement, insufficient storage (status 400, error code 10005)", "row": "declared"},
		{"missingBucket": "envoy_interests"},
	}, refused.refused)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_CONTROL", "reason": "unresolved"},
		{"store": "ENVOY_NOTIFICATIONS", "field": "allow_batched", "reason": "held update"},
		{"store": "ENVOY_NOTIFICATIONS", "field": "subjects", "reason": "lane key"},
	}, refused.owed)
	require.Equal(t, &heldJob{Hold: "reserved", RunID: runID, Generations: generations}, refused.jobHold)
	require.False(t, liftable(refused, digest))

	written := command.WrittenRecord(runID, digest, "off", nil, nil, errors.Join(errors.New("update stream ENVOY_MEASURE: the hub went away")))
	failed, err := readAgreedRecord(written)
	require.NoError(t, err)
	require.Equal(t, "failed", failed.result)
	require.Equal(t, "update stream ENVOY_MEASURE: the hub went away", written["failure"])
	require.Nil(t, failed.jobHold)

	passedData := command.WrittenRecord(runID, digest, "off", generations, owed[:1], nil)
	passed, err := readAgreedRecord(passedData)
	require.NoError(t, err)
	require.Equal(t, "passed", passed.result)
	require.Len(t, passed.owed, 1)
	require.True(t, liftable(passed, digest), "a record that owes an entry and refuses nothing holds the lift")
	require.False(t, liftable(passed, hex.EncodeToString(make([]byte, 32))), "a record of another table lifts")

	unmade := []reconcile.Change{
		{Stream: topology.Stream, Owed: "the deny read refuses it", Owing: reconcile.OwedAdmissionRefused},
		{Stream: topology.Stream, Consumer: topology.ClickHouseNotificationsDurable, Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
	}
	absent := &reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.Stream}, Reason: "the row is reserved"}
	denied, err := readAgreedRecord(command.WrittenRecord(runID, digest, "reserved", nil, unmade, absent))
	require.NoError(t, err)
	require.Equal(t, "refused", denied.result)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_NOTIFICATIONS", "reason": "deny read"},
		{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
	}, denied.owed)
	require.False(t, liftable(denied, digest), "a record whose deny read refused a stream holds no lift")
	unmade[0].Owing = reconcile.OwedAdmissionWaits
	waiting, err := readAgreedRecord(command.WrittenRecord(runID, digest, "reserved", nil, unmade, absent))
	require.NoError(t, err)
	require.Equal(t, "refused", waiting.result)
	require.Equal(t, []map[string]string{{"store": "ENVOY_NOTIFICATIONS", "consumer": "", "field": "", "hub": "absent", "row": "declared"}}, waiting.refused)
	require.Equal(t, "waiting for the auth service", waiting.owed[0]["reason"])
	require.False(t, liftable(waiting, digest), "a record that leaves a reserved stream unmade for the auth service holds the lift")

	t.Run("control: a digest with its algorithm's prefix", func(t *testing.T) {
		prefixed := maps.Clone(passedData)
		prefixed["digest"] = "sha256:" + digest
		_, err := readAgreedRecord(prefixed)
		require.Error(t, err)
	})
	t.Run("control: a refused key holds the lift", func(t *testing.T) {
		withRefused := maps.Clone(passedData)
		withRefused["refused"] = "[]"
		read, err := readAgreedRecord(withRefused)
		require.NoError(t, err)
		require.False(t, liftable(read, digest))
	})
}

// The record's ConfigMap is read and updated through the cluster's API by name, with the pod's
// token and the cluster's CA: an update carries the object as read, its resource version and its
// other keys and labels with it, so it lands only on the version the run read, and one that the
// server answers 409 is a conflict. The control is a second client whose read predates the first
// client's write.
func TestTheRecordIsReadAndUpdatedThroughTheClustersAPI(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	version := 7
	data := map[string]string{"run-id": "earlier", "other": "kept"}
	var labels []map[string]string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/envoy/configmaps/envoy-topology-report" || r.Header.Get("Authorization") != "Bearer the-pod-token" {
			http.Error(w, `{"kind":"Status","code":403}`, http.StatusForbidden)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var body struct {
				Metadata struct {
					ResourceVersion string            `json:"resourceVersion"`
					Labels          map[string]string `json:"labels"`
				} `json:"metadata"`
				Data map[string]string `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body.Metadata.ResourceVersion != strconv.Itoa(version) {
				http.Error(w, `{"kind":"Status","code":409,"reason":"Conflict"}`, http.StatusConflict)
				return
			}
			data, labels = body.Data, append(labels, body.Metadata.Labels)
			version++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "data": data,
			"metadata": map[string]any{"name": "envoy-topology-report", "namespace": "envoy", "resourceVersion": strconv.Itoa(version), "labels": map[string]string{"app": "envoy"}},
		})
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	tokenFile := writeFile(t, dir, "token", "the-pod-token")
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	ctx := testwait.Context(t)

	first := command.NewClusterRecord("envoy", "envoy-topology-report", host, port, tokenFile, caFile)
	stale := command.NewClusterRecord("envoy", "envoy-topology-report", host, port, tokenFile, caFile)
	got, err := first.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"run-id": "earlier", "other": "kept"}, got)
	_, err = stale.Read(ctx)
	require.NoError(t, err)
	got["run-id"] = "this-run"
	require.NoError(t, first.Write(ctx, got))
	mu.Lock()
	require.Equal(t, map[string]string{"run-id": "this-run", "other": "kept"}, data)
	require.Equal(t, []map[string]string{{"app": "envoy"}}, labels)
	mu.Unlock()
	require.ErrorIs(t, stale.Write(ctx, map[string]string{"run-id": "stale"}), command.ErrConflict)

	wrong := command.NewClusterRecord("envoy", "envoy-topology-report", host, port, writeFile(t, dir, "wrong", "another-token"), caFile)
	_, err = wrong.Read(ctx)
	require.ErrorContains(t, err, "status 403")
}
