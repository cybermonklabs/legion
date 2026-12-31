//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

type statesEvent struct {
	at                                      time.Time
	id                                      int64
	issue, repo, check, head, state, reason string
	ciCase                                  string
	serial                                  int64
}

func (e statesEvent) String() string {
	reason := e.reason
	if e.ciCase != "" {
		reason += "/" + e.ciCase
	}
	return fmt.Sprintf("#%d %s at %.12s: %s (%s) at %s", e.id, e.check, e.head, e.state, reason, e.at.UTC().Format("15:04:05.000"))
}

type statesSettlement struct {
	at       time.Time
	subject  string
	number   int
	sha      string
	snapshot string
	failed   []string
	running  []string
	failing  []string
	runs     []statesSettledRun
}

// statesSettledRun is a check run a settlement's summary names (cistore.CheckRunRef).
type statesSettledRun struct {
	Name       string `json:"name"`
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
	AppID      int64  `json:"app_id"`
}

func (s statesSettlement) String() string {
	return fmt.Sprintf("%.12s at %s: snapshot %.12s, failed %q, running %q, failing %q, runs %+v",
		s.sha, s.at.UTC().Format("15:04:05.000"), s.snapshot, s.failed, s.running, s.failing, s.runs)
}

type statesBus struct {
	mu          sync.Mutex
	events      []statesEvent
	seen        map[int64]bool
	settlements []statesSettlement
	conn        *nats.Conn
	js          nats.JetStreamContext
}

func watchStatesBus(t *testing.T, natsURL string) *statesBus {
	t.Helper()
	b := &statesBus{seen: map[int64]bool{}}
	b.conn = testnats.Connect(t, natsURL)
	var err error
	if b.js, err = b.conn.JetStream(); err != nil {
		t.Fatalf("open JetStream on the run's broker: %v", err)
	}
	if _, err := b.conn.Subscribe("notifications.dispatch.issue.>", b.takeEvent); err != nil {
		t.Fatalf("subscribe to Dispatch's issue events: %v", err)
	}
	if _, err := b.conn.Subscribe("notifications.github.>", b.takeGitHub); err != nil {
		t.Fatalf("subscribe to the listener's GitHub envelopes: %v", err)
	}
	if err := b.conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
	return b
}

func (b *statesBus) takeEvent(message *nats.Msg) {
	at := time.Now()
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(message.Data, &envelope) != nil {
		return
	}
	payload := []byte(envelope.Payload)
	var quoted string
	if json.Unmarshal(envelope.Payload, &quoted) == nil {
		payload = []byte(quoted)
	}
	var event struct {
		ID      json.RawMessage `json:"id"`
		Type    string          `json:"type"`
		Payload struct {
			Issue  string  `json:"issue"`
			Repo   string  `json:"repo"`
			Head   string  `json:"head"`
			Check  *string `json:"check"`
			State  *string `json:"state"`
			Reason string  `json:"reason"`
			CICase string  `json:"ci_case"`
			Serial int64   `json:"serial"`
		} `json:"payload"`
	}
	if json.Unmarshal(payload, &event) != nil || event.Type != "check.state_changed" {
		return
	}
	id, err := strconv.ParseInt(strings.Trim(string(event.ID), `"`), 10, 64)
	if err != nil || event.Payload.Check == nil || event.Payload.State == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen[id] {
		return
	}
	b.seen[id] = true
	b.events = append(b.events, statesEvent{at: at, id: id, issue: event.Payload.Issue, repo: event.Payload.Repo,
		check: *event.Payload.Check, head: event.Payload.Head, state: *event.Payload.State, reason: event.Payload.Reason,
		ciCase: event.Payload.CICase, serial: event.Payload.Serial})
}

func (b *statesBus) takeGitHub(message *nats.Msg) {
	rest, ok := strings.CutSuffix(message.Subject, ".checks")
	if !ok {
		return
	}
	at := strings.LastIndex(rest, ".pr.")
	if at < 0 {
		return
	}
	number, err := strconv.Atoi(rest[at+len(".pr."):])
	if err != nil {
		return
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	var summary struct {
		SHA      string `json:"sha"`
		Snapshot string `json:"snapshot"`
		Failed   struct {
			Checks []string `json:"checks"`
		} `json:"failed"`
		Running struct {
			Checks []string `json:"checks"`
		} `json:"running"`
		FailingChecks []struct {
			Name string `json:"name"`
		} `json:"failing_checks"`
		CheckRuns []statesSettledRun `json:"check_runs"`
	}
	if json.Unmarshal(message.Data, &envelope) == nil {
		_ = json.Unmarshal([]byte(envelope.Payload), &summary)
	}
	settlement := statesSettlement{at: time.Now(), subject: message.Subject, number: number, sha: summary.SHA, snapshot: summary.Snapshot,
		failed: summary.Failed.Checks, running: summary.Running.Checks, runs: summary.CheckRuns}
	for _, failing := range summary.FailingChecks {
		settlement.failing = append(settlement.failing, failing.Name)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settlements = append(b.settlements, settlement)
}

func (b *statesBus) statesOf(issue, check, head string, from time.Time) []statesEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []statesEvent
	for _, event := range b.events {
		if event.issue == issue && event.check == check && event.head == head && !event.at.Before(from) {
			out = append(out, event)
		}
	}
	return out
}

func (b *statesBus) settlementsOf(number int, from time.Time) []statesSettlement {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []statesSettlement
	for _, settlement := range b.settlements {
		if settlement.number == number && !settlement.at.Before(from) {
			out = append(out, settlement)
		}
	}
	return out
}

const statesCIBucket = "envoy_ci_state"

func (b *statesBus) makeCIBucket(t *testing.T, lifetime time.Duration) nats.KeyValue {
	t.Helper()
	kv, err := b.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: statesCIBucket, TTL: lifetime, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("make the CI record's bucket %s: %v", statesCIBucket, err)
	}
	return kv
}

func recordHeld(kv nats.KeyValue, number int, head string) (bool, error) {
	owner, name, _ := strings.Cut(liveRepo, "/")
	_, err := kv.Get(fmt.Sprintf("%s.%s.pr%d.%s", owner, name, number, head))
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func (r *statesProof) publishedState(issue, check, head string) (state, reason, ciCase string, held bool) {
	r.t.Helper()
	err := r.dispatchDB.QueryRow(context.Background(), `
		select state, reason, ci_case from check_states where issue_key = $1 and check_block_id = $2 and head_sha = $3`,
		issue, check, head).Scan(&state, &reason, &ciCase)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", "", false
	case err != nil:
		r.t.Fatalf("read Dispatch's published state of %s at %s of %s: %v", check, head, issue, err)
	}
	return state, reason, ciCase, true
}

func eventLines(events []statesEvent) string {
	if len(events) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(events))
	for _, event := range events {
		lines = append(lines, event.String())
	}
	return strings.Join(lines, "; ")
}

func requestLines(requests []statesLoggedRequest) string {
	if len(requests) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(requests))
	for _, request := range requests {
		lines = append(lines, request.String())
	}
	return strings.Join(slices.Compact(lines), "; ")
}
