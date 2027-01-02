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
)

const (
	runIDKey   = "run-id"
	digestKey  = "digest"
	resultKey  = "result"
	refusedKey = "refused"
	owedKey    = "owed"
	failureKey = "failure"
	createdKey = "created"
	// lanesKey is the log's captures under laneRoot, as the run read them at its end.
	lanesKey = "lanes"
	// jobHoldKey is a key of releases before the held rows stood in owedKey. A run removes it.
	jobHoldKey = "job-hold"
)

const laneRoot = "notifications.envoy."

const (
	resultPassed  = "passed"
	resultRefused = "refused"
	resultFailed  = "failed"
)

const (
	owedLaneKey    = "lane key"
	owedUnresolved = "unresolved"
	owedSmaller    = "smaller value"
	owedFirstLimit = "first limit"
	owedFirstAge   = "first age"
	owedNewer      = "newer release"
	// owedHold is a reserved row that the hold leaves as the hub holds it.
	owedHold = "topology hold"
)

func owedReason(owing reconcile.Owing) string {
	switch owing {
	case reconcile.OwedUnresolved:
		return owedUnresolved
	case reconcile.OwedLane:
		return owedLaneKey
	case reconcile.OwedSmaller:
		return owedSmaller
	case reconcile.OwedFirstLimit:
		return owedFirstLimit
	case reconcile.OwedFirstAge:
		return owedFirstAge
	case reconcile.OwedNewerRelease:
		return owedNewer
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
	// Subject is the lane that the stream lacks.
	Subject string `json:"subject,omitempty"`
	Reason  string `json:"reason"`
}

type outcome struct {
	refused []refusedEntry
	missing []*reconcile.MissingStore
	owed    []owedEntry
	failure []error
	// made is each stream that the run made.
	made []string
	// unmade is each stream that the run left the hub without: for want of room, or as missing.
	unmade []string
	// lanes is nil where the run did not read the log.
	lanes []string
}

func outcomeOf(changes []reconcile.Change, err error) outcome {
	o := outcome{owed: []owedEntry{}}
	owe := func(entry owedEntry) {
		if !slices.Contains(o.owed, entry) {
			o.owed = append(o.owed, entry)
		}
	}
	for _, change := range changes {
		if change.Held {
			owe(owedEntry{Store: change.Stream, Reason: owedHold})
		}
		if change.Owed == "" {
			if change.Field == "" && change.Consumer == "" && !change.Held {
				o.made = append(o.made, change.Stream)
			}
			continue
		}
		reason := owedReason(change.Owing)
		if reason == "" {
			o.failure = append(o.failure, fmt.Errorf("%s holds an owed kind (%d) the record names no reason of", change, change.Owing))
			continue
		}
		owe(owedEntry{Store: change.Stream, Consumer: change.Consumer, Field: change.Field, Subject: lackedSubject(change), Reason: reason})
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
		var missing *reconcile.MissingStore
		switch {
		case errors.As(err, &refusal):
			hub, row := refusal.Deployed, refusal.Declared
			if refusal.Field == "" {
				hub, row = "absent", "declared"
			}
			o.refused = append(o.refused, refusedEntry{Store: refusal.Stream, Consumer: refusal.Consumer, Field: refusal.Field, Hub: hub, Row: row})
		case errors.As(err, &room):
			fields := make([]string, 0, len(room.Changes))
			for _, change := range room.Changes {
				fields = append(fields, change.Field+" "+change.To)
			}
			row := strings.Join(fields, ", ")
			if room.Create {
				row = "declared"
				o.unmade = append(o.unmade, room.Stream)
			}
			o.refused = append(o.refused, refusedEntry{Store: room.Stream, Field: "room", Hub: room.Err.Error(), Row: row})
		case errors.As(err, &missing):
			o.missing = append(o.missing, missing)
			o.unmade = append(o.unmade, missing.Stream)
		default:
			o.failure = append(o.failure, err)
		}
	}
	if err != nil {
		walk(err)
	}
	return o
}

func lackedSubject(change reconcile.Change) string {
	if change.Field != "subjects" || change.Owing != reconcile.OwedLane {
		return ""
	}
	return strings.Trim(change.To, `"`)
}

func (o outcome) result() string {
	switch {
	case len(o.failure) > 0:
		return resultFailed
	case len(o.refused) > 0 || len(o.missing) > 0:
		return resultRefused
	}
	return resultPassed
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

func startData(data map[string]string, runID, digest string, made created) map[string]string {
	data = maps.Clone(data)
	if data == nil {
		data = map[string]string{}
	}
	data[runIDKey], data[digestKey] = runID, digest
	for _, key := range []string{resultKey, refusedKey, owedKey, failureKey, jobHoldKey, createdKey, lanesKey} {
		delete(data, key)
	}
	if made.Word != "" {
		data[createdKey] = compactJSON(made)
	}
	return data
}

func endData(data map[string]string, o outcome) map[string]string {
	data = maps.Clone(data)
	data[resultKey] = o.result()
	refused := make([]any, 0, len(o.refused)+len(o.missing))
	for _, entry := range o.refused {
		refused = append(refused, entry)
	}
	for _, missing := range o.missing {
		if missing.Bucket == "" {
			refused = append(refused, refusedEntry{Store: missing.Stream, Hub: "absent", Row: "declared"})
			continue
		}
		refused = append(refused, missingEntry{MissingBucket: missing.Bucket})
	}
	delete(data, refusedKey)
	if len(refused) > 0 {
		data[refusedKey] = compactJSON(refused)
	}
	data[owedKey] = compactJSON(o.owed)
	delete(data, lanesKey)
	if o.lanes != nil {
		data[lanesKey] = compactJSON(o.lanes)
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

func listingDigest(set string) (string, error) {
	listed, err := setListing(set, false)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(listed)
	return hex.EncodeToString(sum[:]), nil
}

type runRecord struct {
	maps  configMaps
	runID string
	// created is the zero value where the run has no word.
	created created
}

func (r *runRecord) start(ctx context.Context, digest string, word createWord) error {
	object, err := r.maps.read(ctx)
	if err != nil {
		return err
	}
	if word.text != "" {
		if r.created, err = createdBy(object.data, word); err != nil {
			return err
		}
	}
	object.data = startData(object.data, r.runID, digest, r.created)
	return r.maps.write(ctx, object)
}

// note adds name to what the run's word has made.
func (r *runRecord) note(ctx context.Context, name string) error {
	object, err := r.maps.read(ctx)
	if err != nil {
		return err
	}
	if object.data[runIDKey] != r.runID {
		return errors.New("another run's id stands in it")
	}
	noted := r.created
	noted.Made = append(slices.Clone(noted.Made), name)
	object.data = maps.Clone(object.data)
	object.data[createdKey] = compactJSON(noted)
	if err := r.maps.write(ctx, object); err != nil {
		return err
	}
	r.created = noted
	return nil
}

// end writes the run's result, and what its word has made.
func (r *runRecord) end(ctx context.Context, o outcome) (bool, error) {
	object, err := r.maps.read(ctx)
	if err != nil {
		return false, err
	}
	if object.data[runIDKey] != r.runID {
		return false, nil
	}
	object.data = endData(object.data, o)
	if r.created.Word != "" {
		object.data[createdKey] = compactJSON(r.created)
	}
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
