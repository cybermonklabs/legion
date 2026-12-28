package topology

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redirects"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	runIDKey   = "run-id"
	digestKey  = "digest"
	resultKey  = "result"
	refusedKey = "refused"
	owedKey    = "owed"
	failureKey = "failure"
	jobHoldKey = "job-hold"
)

const (
	resultPassed  = "passed"
	resultRefused = "refused"
	resultFailed  = "failed"
)

const (
	owedTopologyJob = "topology job"
	owedLaneKey     = "lane key"
	owedUnresolved  = "unresolved"
	owedHeldUpdate  = "held update"
	owedWaiting     = "waiting for the auth service"
)

func owedReason(owing reconcile.Owing) string {
	switch owing {
	case reconcile.OwedUnresolved:
		return owedUnresolved
	case reconcile.OwedLane:
		return owedLaneKey
	case reconcile.OwedHeldUpdate:
		return owedHeldUpdate
	case reconcile.OwedWithheld, reconcile.OwedAwaited:
		return owedWaiting
	case reconcile.OwedStoreUnmade:
		return owedTopologyJob
	}
	return ""
}

var errConflict = errors.New("the ConfigMap changed since the run read it")

type recordObject struct {
	data    map[string]string
	version string
	fields  map[string]json.RawMessage
}

type configMaps interface {
	read(ctx context.Context) (recordObject, error)
	write(ctx context.Context, object recordObject) error
}

type refusedEntry struct {
	Store    string `json:"store"`
	Consumer string `json:"consumer"`
	Field    string `json:"field"`
	Hub      string `json:"hub"`
	Row      string `json:"row"`
}

type missingEntry struct {
	MissingBucket string `json:"missingBucket"`
}

type owedEntry struct {
	Store    string `json:"store"`
	Consumer string `json:"consumer,omitempty"`
	Field    string `json:"field,omitempty"`
	Reason   string `json:"reason"`
}

type jobHold struct {
	Hold        string           `json:"hold"`
	RunID       string           `json:"runId"`
	Generations map[string]int64 `json:"generations"`
}

type outcome struct {
	refused []refusedEntry
	// awaited are the owed differences of a row a later run can apply unaided. The record lists them
	// as refused too, so that the hold is not lifted before that run, and they fail no run.
	awaited []refusedEntry
	// barred are the refused enables, which fail a run under the hold too.
	barred  []refusedEntry
	missing []*reconcile.MissingBucket
	owed    []owedEntry
	failure []error
}

func refusedEntryOf(difference reconcile.Difference) refusedEntry {
	hub, row := difference.Deployed, difference.Declared
	if difference.Field == "" {
		hub, row = "absent", "declared"
	}
	return refusedEntry{Store: difference.Stream, Consumer: difference.Consumer, Field: difference.Field, Hub: hub, Row: row}
}

func outcomeOf(changes []reconcile.Change, err error) outcome {
	var o outcome
	for _, change := range changes {
		if change.Owed == "" {
			continue
		}
		reason := owedReason(change.Owing)
		if reason == "" {
			o.failure = append(o.failure, fmt.Errorf("%s holds an owed kind (%d) the record names no reason of", change, change.Owing))
			continue
		}
		o.owed = append(o.owed, owedEntry{Store: change.Stream, Consumer: change.Consumer, Field: change.Field, Reason: reason})
		if change.Owing == reconcile.OwedAwaited {
			o.awaited = append(o.awaited, refusedEntryOf(reconcile.Difference{Stream: change.Stream, Consumer: change.Consumer,
				Field: change.Field, Declared: change.To, Deployed: change.From}))
		}
	}
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, each := range joined.Unwrap() {
				walk(each)
			}
			return
		}
		var refusal *reconcile.Refusal
		var room *reconcile.RoomRefusal
		var missing *reconcile.MissingBucket
		switch {
		case errors.As(err, &refusal):
			if refusal.Enable {
				o.barred = append(o.barred, refusedEntryOf(refusal.Difference))
			} else {
				o.refused = append(o.refused, refusedEntryOf(refusal.Difference))
			}
		case errors.As(err, &room):
			fields := make([]string, 0, len(room.Changes))
			for _, change := range room.Changes {
				fields = append(fields, change.Field+" "+change.To)
			}
			row := strings.Join(fields, ", ")
			if room.Create {
				row = "declared"
			}
			o.refused = append(o.refused, refusedEntry{Store: room.Stream, Field: "room", Hub: room.Err.Error(), Row: row})
		case errors.As(err, &missing):
			o.missing = append(o.missing, missing)
		default:
			o.failure = append(o.failure, err)
		}
	}
	if err != nil {
		walk(err)
	}
	return o
}

func (o outcome) differences() []refusedEntry { return slices.Concat(o.refused, o.awaited, o.barred) }

func (o outcome) result() string {
	switch {
	case len(o.failure) > 0:
		return resultFailed
	case len(o.differences()) > 0 || len(o.missing) > 0:
		return resultRefused
	}
	return resultPassed
}

// fails is whether the run exits 1: the hold excuses the differences it refuses, and nothing else.
func (o outcome) fails(hold bool) bool {
	return len(o.failure)+len(o.missing)+len(o.barred) > 0 || len(o.refused) > 0 && !hold
}

func compactJSON(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(fmt.Sprintf("encode the record's %T: %v", value, err))
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}

func startData(data map[string]string, runID, digest string, hold *jobHold) map[string]string {
	data = maps.Clone(data)
	if data == nil {
		data = map[string]string{}
	}
	data[runIDKey], data[digestKey] = runID, digest
	for _, key := range []string{resultKey, refusedKey, owedKey, failureKey} {
		delete(data, key)
	}
	if hold != nil {
		data[jobHoldKey] = compactJSON(hold)
	}
	return data
}

func endData(data map[string]string, o outcome) map[string]string {
	data = maps.Clone(data)
	data[resultKey] = o.result()
	differences := o.differences()
	refused := make([]any, 0, len(differences)+len(o.missing))
	for _, entry := range differences {
		refused = append(refused, entry)
	}
	for _, missing := range o.missing {
		refused = append(refused, missingEntry{MissingBucket: missing.Bucket})
	}
	delete(data, refusedKey)
	if len(refused) > 0 {
		data[refusedKey] = compactJSON(refused)
	}
	delete(data, owedKey)
	if len(o.owed) > 0 {
		data[owedKey] = compactJSON(o.owed)
	}
	delete(data, failureKey)
	if len(o.failure) > 0 {
		texts := make([]string, 0, len(o.failure))
		for _, err := range o.failure {
			texts = append(texts, err.Error())
		}
		data[failureKey] = strings.Join(texts, "; ")
	}
	return data
}

func newRunID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(fmt.Sprintf("read 16 random bytes for the run id: %v", err))
	}
	return hex.EncodeToString(id[:])
}

func listingDigest() (string, error) {
	listed, err := listingJSON(topology.Declared())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(listed)
	return hex.EncodeToString(sum[:]), nil
}

type runRecord struct {
	maps  configMaps
	runID string
}

func (r runRecord) start(ctx context.Context, digest string, hold *jobHold) error {
	object, err := r.maps.read(ctx)
	if err != nil {
		return err
	}
	object.data = startData(object.data, r.runID, digest, hold)
	return r.maps.write(ctx, object)
}

func (r runRecord) end(ctx context.Context, o outcome) (bool, error) {
	object, err := r.maps.read(ctx)
	if err != nil {
		return false, err
	}
	if object.data[runIDKey] != r.runID {
		return false, nil
	}
	object.data = endData(object.data, o)
	err = r.maps.write(ctx, object)
	if !errors.Is(err, errConflict) {
		return err == nil, err
	}
	again, readErr := r.maps.read(ctx)
	if readErr != nil {
		return false, readErr
	}
	if again.data[runIDKey] != r.runID {
		return false, nil
	}
	return false, fmt.Errorf("the record changed under this run's own id, so the run wrote no result: %w", err)
}

const (
	clusterTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	clusterCAFile    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	clusterCallWait  = 10 * time.Second
	clusterBodyLimit = 1 << 20
)

type clusterConfigMap struct {
	name              configMapName
	getenv            func(string) string
	tokenFile, caFile string
}

func inClusterConfigMap(name configMapName) configMaps {
	return &clusterConfigMap{name: name, getenv: os.Getenv, tokenFile: clusterTokenFile, caFile: clusterCAFile}
}

func (c *clusterConfigMap) call(ctx context.Context, method string, body []byte) (int, []byte, error) {
	host, port := c.getenv("KUBERNETES_SERVICE_HOST"), c.getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return 0, nil, errors.New("the cluster's API address is not set (KUBERNETES_SERVICE_HOST, KUBERNETES_SERVICE_PORT)")
	}
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return 0, nil, fmt.Errorf("read the pod's ServiceAccount token: %w", err)
	}
	authority, err := os.ReadFile(c.caFile)
	if err != nil {
		return 0, nil, fmt.Errorf("read the cluster's CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(authority) {
		return 0, nil, fmt.Errorf("the cluster's CA file %s holds no PEM certificate", c.caFile)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	client := redirects.Refused(&http.Client{Transport: transport})
	defer client.CloseIdleConnections()
	bounded, cancel := context.WithTimeout(ctx, clusterCallWait)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	url := "https://" + net.JoinHostPort(host, port) + "/api/v1/namespaces/" + c.name.namespace + "/configmaps/" + c.name.name
	request, err := http.NewRequestWithContext(bounded, method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, clusterBodyLimit))
	return response.StatusCode, answer, err
}

func (c *clusterConfigMap) read(ctx context.Context) (recordObject, error) {
	status, answer, err := c.call(ctx, http.MethodGet, nil)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("status %d: %s", status, cut(answer))
	}
	if err != nil {
		return recordObject{}, fmt.Errorf("read the ConfigMap %s: %w", c.name, err)
	}
	var object recordObject
	var metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	}
	if err := json.Unmarshal(answer, &object.fields); err != nil {
		return recordObject{}, fmt.Errorf("decode the ConfigMap %s: %w", c.name, err)
	}
	if err := json.Unmarshal(object.fields["metadata"], &metadata); err != nil || metadata.ResourceVersion == "" {
		return recordObject{}, fmt.Errorf("the ConfigMap %s holds no resource version", c.name)
	}
	if data := object.fields["data"]; data != nil {
		if err := json.Unmarshal(data, &object.data); err != nil {
			return recordObject{}, fmt.Errorf("decode the data of the ConfigMap %s: %w", c.name, err)
		}
	}
	object.version = metadata.ResourceVersion
	return object, nil
}

func (c *clusterConfigMap) write(ctx context.Context, object recordObject) error {
	fields := maps.Clone(object.fields)
	data, err := json.Marshal(object.data)
	if err != nil {
		return err
	}
	fields["data"] = data
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	status, answer, err := c.call(ctx, http.MethodPut, body)
	switch {
	case err != nil:
		return fmt.Errorf("update the ConfigMap %s: %w", c.name, err)
	case status == http.StatusConflict:
		return errConflict
	case status != http.StatusOK:
		return fmt.Errorf("update the ConfigMap %s: status %d: %s", c.name, status, cut(answer))
	}
	return nil
}

func cut(answer []byte) string {
	const shown = 512
	if len(answer) > shown {
		return string(answer[:shown]) + "…"
	}
	return string(answer)
}
