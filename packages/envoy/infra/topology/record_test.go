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

// The hold and the repair of a missing store say what the reconciler may do, each alone. A create word is
// restore for what it does not name. ENVOY_TOPOLOGY_STAND_UP changes nothing. A malformed value of any
// variable apply reads is refused.
func TestThePodInputSaysWhatApplyMayDo(t *testing.T) {
	t.Parallel()
	const hold, repair, report = "ENVOY_TOPOLOGY_HOLD", "ENVOY_COPIED_BUCKET_REPAIR", "ENVOY_TOPOLOGY_REPORT"
	const standUp = "ENVOY_TOPOLOGY_STAND_UP"
	for _, row := range []struct {
		env                   map[string]string
		held, makes, restores bool
	}{
		{map[string]string{}, true, false, false},
		{map[string]string{hold: "reserved"}, true, false, false},
		{map[string]string{hold: "off"}, false, false, false},
		{map[string]string{repair: "restore"}, true, false, true},
		{map[string]string{repair: "create"}, true, true, false},
		{map[string]string{repair: "create:envoy_interests", report: "envoy/envoy-topology-report"}, true, false, true},
		{map[string]string{repair: "create:all", report: "envoy/envoy-topology-report"}, true, false, true},
		{map[string]string{hold: "off", repair: "restore"}, false, false, true},
		{map[string]string{hold: "off", repair: "create"}, false, true, false},
		{map[string]string{standUp: "1"}, true, false, false},
	} {
		got, err := command.OptionsOf(row.env)
		require.NoError(t, err, "%v", row.env)
		require.Equal(t, []bool{row.held, row.makes, row.restores}, []bool{got.Hold, got.MakeMissing, got.Restoring}, "%v", row.env)
	}
	for _, malformed := range []map[string]string{
		{hold: "on"},
		{repair: "recreate"},
		{repair: "create:envoy_interests"},
		{report: "envoy-topology-report"},
		{standUp: "0"},
		{standUp: ""},
		{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "aaaa"},
		{"ENVOY_TOPOLOGY_AUTH_CONF": "envoy-nats-config"},
	} {
		_, err := command.OptionsOf(malformed)
		require.Error(t, err, "%v", malformed)
	}
}

var (
	runIDForm   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	digestForm  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	owedReasons = []string{"topology job", "lane key", "unresolved", "smaller value", "waiting for the auth service",
		"waiting for the accounts", "first limit", "first age", "newer release", "topology hold"}
)

type readRecord struct {
	runID, digest, result string
	refused               []map[string]string
	hasRefused            bool
	owed                  []map[string]string
	created               *createdStores
}

type createdStores struct {
	Word string   `json:"word"`
	Made []string `json:"made"`
	Done bool     `json:"done"`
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
	if _, owes := data["owed"]; owes != held {
		return r, fmt.Errorf("owed present %t with the result %q", owes, r.result)
	}
	if text, ok := data["created"]; ok {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		r.created = &createdStores{}
		if err := decoder.Decode(r.created); err != nil || !strings.HasPrefix(r.created.Word, "create:") || r.created.Made == nil {
			return r, fmt.Errorf("created %s is no word and list of names (%v)", text, err)
		}
	}
	if text, ok := data["job-hold"]; ok {
		return r, fmt.Errorf("the key job-hold of earlier releases stands: %s", text)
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
// missingBucket, a missing reserved stream as a store the hub lacks), the owed entries with their
// reasons, a row that the hold left among them, and a failure only with failed. A record that owes and
// refuses nothing reads as liftable. The controls: a digest with a sha256: prefix reads as no record of the agreed form,
// and a refused key, even an empty one, holds the lift.
func TestTheRecordHoldsTheAgreedForm(t *testing.T) {
	t.Parallel()
	pin := sha256.Sum256([]byte("the pin's topology-stores.json"))
	digest := hex.EncodeToString(pin[:])
	runID := command.NewRunID()
	owed := []reconcile.Change{
		{Stream: topology.ControlStream, Owed: "its byte limit waits", Owing: reconcile.OwedUnresolved},
		{Stream: topology.MeasureStream, Field: "max_bytes", From: "2097152", To: "1048576", Owed: "never lowered", Owing: reconcile.OwedSmaller},
		{Stream: topology.Stream, Held: true},
		{Stream: topology.Stream, Field: "subjects", From: "absent", To: `"notifications.envoy.notice.>"`, Owed: "the lane key", Owing: reconcile.OwedLane},
		{Stream: topology.MeasureStream},
	}
	refusals := errors.Join(
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.MeasureStream, Field: "max_bytes", Declared: "1048576", Deployed: "-1"}, Reason: "fuller than 70%"},
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.Stream, Consumer: topology.ClickHouseNotificationsDurable}, Reason: "held"},
		&reconcile.RoomRefusal{Stream: topology.CIEventsStream, Changes: []reconcile.Change{{Stream: topology.CIEventsStream, Field: "max_bytes", From: "1", To: "2"}},
			Err: &reconcile.APIError{Code: 500, ErrCode: 10047, Description: "insufficient storage resources available"}},
		&reconcile.RoomRefusal{Stream: topology.ControlStream, Create: true,
			Err: &reconcile.APIError{Code: 400, ErrCode: 10005, Description: "no suitable peers for placement, insufficient storage"}},
		&reconcile.MissingStore{Stream: "KV_" + topology.InterestBucket, Bucket: topology.InterestBucket},
		&reconcile.MissingStore{Stream: topology.MailboxStream},
	)

	refused, err := readAgreedRecord(command.WrittenRecord(runID, digest, owed, refusals))
	require.NoError(t, err)
	require.Equal(t, runID, refused.runID)
	require.Equal(t, "refused", refused.result)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_MEASURE", "consumer": "", "field": "max_bytes", "hub": "-1", "row": "1048576"},
		{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "field": "", "hub": "absent", "row": "declared"},
		{"store": "ENVOY_CI_EVENTS", "consumer": "", "field": "room", "hub": "insufficient storage resources available (status 500, error code 10047)", "row": "max_bytes 2"},
		{"store": "ENVOY_CONTROL", "consumer": "", "field": "room", "hub": "no suitable peers for placement, insufficient storage (status 400, error code 10005)", "row": "declared"},
		{"missingBucket": "envoy_interests"},
		{"store": "ENVOY_MAILBOXES", "consumer": "", "field": "", "hub": "absent", "row": "declared"},
	}, refused.refused)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_CONTROL", "reason": "unresolved"},
		{"store": "ENVOY_MEASURE", "field": "max_bytes", "reason": "smaller value"},
		{"store": "ENVOY_NOTIFICATIONS", "reason": "topology hold"},
		{"store": "ENVOY_NOTIFICATIONS", "field": "subjects", "reason": "lane key"},
	}, refused.owed)
	require.False(t, liftable(refused, digest))

	missing, err := readAgreedRecord(command.WrittenRecord(runID, digest, nil,
		&reconcile.MissingStore{Stream: "KV_" + topology.InterestBucket, Bucket: topology.InterestBucket}))
	require.NoError(t, err)
	require.Equal(t, "refused", missing.result)
	require.Equal(t, []map[string]string{{"missingBucket": "envoy_interests"}}, missing.refused)
	require.False(t, liftable(missing, digest))

	written := command.WrittenRecord(runID, digest, nil, errors.Join(errors.New("update stream ENVOY_MEASURE: the hub went away")))
	failed, err := readAgreedRecord(written)
	require.NoError(t, err)
	require.Equal(t, "failed", failed.result)
	require.Equal(t, "update stream ENVOY_MEASURE: the hub went away", written["failure"])

	passedData := command.WrittenRecord(runID, digest, owed[:1], nil)
	passed, err := readAgreedRecord(passedData)
	require.NoError(t, err)
	require.Equal(t, "passed", passed.result)
	require.Len(t, passed.owed, 1)
	require.True(t, liftable(passed, digest), "a record that owes an entry and refuses nothing holds the lift")
	require.False(t, liftable(passed, hex.EncodeToString(make([]byte, 32))), "a record of another table lifts")

	withheld, err := readAgreedRecord(command.WrittenRecord(runID, digest, []reconcile.Change{
		{Stream: topology.Stream, Owed: "it waits", Owing: reconcile.OwedWithheld},
		{Stream: topology.Stream, Consumer: topology.ClickHouseNotificationsDurable, Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
	}, nil))
	require.NoError(t, err)
	require.Equal(t, "passed", withheld.result)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_NOTIFICATIONS", "reason": "waiting for the auth service"},
		{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
	}, withheld.owed)
	require.True(t, liftable(withheld, digest), "a record whose one gap is a withheld row holds the lift")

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
