// Package topologyrecord is the record of the last run that applied the topology table, kept in the
// ConfigMap that ENVOY_TOPOLOGY_REPORT names (docs/topology.md states its keys). It has two
// writers, the topology Job (Run) and a held run (Held). Each replaces the keys the two share and
// keeps every other key, and each update names the resource version its writer read, so the API
// server refuses one that another write overtook, and no write lands over a key its writer has not
// read.
package topologyrecord

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"k8s.io/client-go/util/retry"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// JobHoldKey is the record's key that only the topology Job writes.
const JobHoldKey = "job-hold"

const (
	runIDKey         = "run-id"
	digestKey        = "digest"
	resultKey        = "result"
	refusedKey       = "refused"
	owedKey          = "owed"
	failureKey       = "failure"
	denyInputKey     = "deny-input"
	lanesKey         = "lanes"
	sessionMaxAgeKey = "session-max-age"
)

const (
	resultPassed  = "passed"
	resultRefused = "refused"
	resultFailed  = "failed"
)

// The reasons the record owes an entry for.
const (
	ReasonTopologyJob = "topology job"
	ReasonLaneKey     = "lane key"
	ReasonUnresolved  = "unresolved"
	ReasonHeldUpdate  = "held update"
	ReasonWaiting     = "waiting for the auth service"
	ReasonDenyRead    = "deny read"
)

func owedReason(owing reconcile.Owing) string {
	switch owing {
	case reconcile.OwedUnresolved:
		return ReasonUnresolved
	case reconcile.OwedLane:
		return ReasonLaneKey
	case reconcile.OwedHeldUpdate:
		return ReasonHeldUpdate
	case reconcile.OwedAdmissionWaits:
		return ReasonWaiting
	case reconcile.OwedAdmissionRefused:
		return ReasonDenyRead
	case reconcile.OwedStoreUnmade:
		return ReasonTopologyJob
	}
	return ""
}

// Refused is a difference a run refused, with the hub's value and the row's.
type Refused struct {
	Store    string `json:"store"`
	Consumer string `json:"consumer"`
	Field    string `json:"field"`
	Hub      string `json:"hub"`
	Row      string `json:"row"`
}

type missingEntry struct {
	MissingBucket string `json:"missingBucket"`
}

// Owed is a store, a consumer or a field a run left owed.
type Owed struct {
	Store    string `json:"store"`
	Consumer string `json:"consumer,omitempty"`
	Field    string `json:"field,omitempty"`
	// Reason is one of the Reason constants.
	Reason string `json:"reason"`
}

// JobHold is what the topology Job states under JobHoldKey.
type JobHold struct {
	Hold        string           `json:"hold"`
	RunID       string           `json:"runId"`
	Generations map[string]int64 `json:"generations"`
}

// Outcome is how a run ended.
type Outcome struct {
	Refused []Refused
	// MissingBuckets are the copied buckets the run found missing.
	MissingBuckets []string
	Owed           []Owed
	// Failures are the errors other than a refusal that ended the run.
	Failures []error
	// Denied says the deny read refused a capture.
	Denied bool
	// DenyInput is wait, wait:cipherd, list or none for a run that reports its deny input.
	DenyInput string
}

// OutcomeOf reads an Outcome from what reconcile.Apply answered.
func OutcomeOf(changes []reconcile.Change, err error) Outcome {
	var o Outcome
	for _, change := range changes {
		if change.Owed == "" {
			continue
		}
		reason := owedReason(change.Owing)
		if reason == "" {
			o.Failures = append(o.Failures, fmt.Errorf("%s holds an owed kind (%d) the record names no reason of", change, change.Owing))
			continue
		}
		o.Denied = o.Denied || change.Owing == reconcile.OwedAdmissionRefused
		o.Owed = append(o.Owed, Owed{Store: change.Stream, Consumer: change.Consumer, Field: change.Field, Reason: reason})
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
			hub, row := refusal.Deployed, refusal.Declared
			if refusal.Field == "" {
				hub, row = "absent", "declared"
			}
			o.Refused = append(o.Refused, Refused{Store: refusal.Stream, Consumer: refusal.Consumer, Field: refusal.Field, Hub: hub, Row: row})
		case errors.As(err, &room):
			fields := make([]string, 0, len(room.Changes))
			for _, change := range room.Changes {
				fields = append(fields, change.Field+" "+change.To)
			}
			row := strings.Join(fields, ", ")
			if room.Create {
				row = "declared"
			}
			o.Refused = append(o.Refused, Refused{Store: room.Stream, Field: "room", Hub: room.Err.Error(), Row: row})
		case errors.As(err, &missing):
			o.MissingBuckets = append(o.MissingBuckets, missing.Bucket)
		default:
			o.Failures = append(o.Failures, err)
		}
	}
	if err != nil {
		walk(err)
	}
	return o
}

// Result is the record's result: passed, refused or failed.
func (o Outcome) Result() string {
	switch {
	case len(o.Failures) > 0:
		return resultFailed
	case len(o.Refused) > 0 || len(o.MissingBuckets) > 0 || o.Denied:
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

func startData(data map[string]string, runID, digest string, hold *JobHold) map[string]string {
	data = maps.Clone(data)
	if data == nil {
		data = map[string]string{}
	}
	data[runIDKey], data[digestKey] = runID, digest
	for _, key := range []string{resultKey, refusedKey, owedKey, failureKey, denyInputKey} {
		delete(data, key)
	}
	if hold != nil {
		data[JobHoldKey] = compactJSON(hold)
	}
	return data
}

func endData(data map[string]string, o Outcome) map[string]string {
	data = maps.Clone(data)
	data[resultKey] = o.Result()
	delete(data, denyInputKey)
	if o.DenyInput != "" {
		data[denyInputKey] = o.DenyInput
	}
	refused := make([]any, 0, len(o.Refused)+len(o.MissingBuckets))
	for _, entry := range o.Refused {
		refused = append(refused, entry)
	}
	for _, bucket := range o.MissingBuckets {
		refused = append(refused, missingEntry{MissingBucket: bucket})
	}
	delete(data, refusedKey)
	if len(refused) > 0 {
		data[refusedKey] = compactJSON(refused)
	}
	delete(data, owedKey)
	if len(o.Owed) > 0 {
		data[owedKey] = compactJSON(o.Owed)
	}
	delete(data, failureKey)
	if len(o.Failures) > 0 {
		texts := make([]string, 0, len(o.Failures))
		for _, err := range o.Failures {
			texts = append(texts, err.Error())
		}
		data[failureKey] = strings.Join(texts, "; ")
	}
	return data
}

// Run is one run of the topology Job in the record.
type Run struct {
	ConfigMap ConfigMap
	// ID is the run id, 32 lowercase hex characters.
	ID string
}

// NewRun is a run of a fresh, random id recorded in configMap.
func NewRun(configMap ConfigMap) Run {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(fmt.Sprintf("read 16 random bytes for the run id: %v", err))
	}
	return Run{ConfigMap: configMap, ID: hex.EncodeToString(id[:])}
}

// Start writes the run's id and digest, the SHA-256 of the listing its binary prints, and removes
// the last run's result, refused, owed, failure and deny-input. It states hold where it is not nil,
// and keeps every other key. Where another write overtook it, it reads and writes again.
func (r Run) Start(ctx context.Context, digest string, hold *JobHold) error {
	_, err := r.StartReading(ctx, digest, hold)
	return err
}

// StartReading starts the run as Start does and returns the data from the read whose update
// succeeded, including the held settings that update preserved.
func (r Run) StartReading(ctx context.Context, digest string, hold *JobHold) (map[string]string, error) {
	var data map[string]string
	err := onConflict(func() error {
		object, err := r.ConfigMap.Read(ctx)
		if err != nil {
			return err
		}
		data = object.Data
		object.Data = startData(data, r.ID, digest, hold)
		return r.ConfigMap.Write(ctx, object)
	})
	return data, err
}

// End writes o on the version it read with the run's own id, and reads and writes again where
// another write overtook it. It writes nothing and reports superseded where another run's id
// stands, since that later run owns the record.
func (r Run) End(ctx context.Context, o Outcome) (superseded bool, err error) {
	err = onConflict(func() error {
		object, err := r.ConfigMap.Read(ctx)
		if err != nil {
			return err
		}
		superseded = object.Data[runIDKey] != r.ID
		if superseded {
			return nil
		}
		object.Data = endData(object.Data, o)
		return r.ConfigMap.Write(ctx, object)
	})
	return superseded, err
}

func onConflict(write func() error) error {
	return retry.OnError(retry.DefaultRetry, func(err error) bool { return errors.Is(err, ErrConflict) }, write)
}
