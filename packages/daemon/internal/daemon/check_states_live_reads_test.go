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

// What a case of the check states proof reads: the run's broker, where Dispatch's outbox publishes
// each event of an issue and the listener each CI settlement; the CI record in the broker's bucket;
// the states Dispatch stores; and what the daemon holds of any state, in its store and in its
// engine's log. This release's Dispatch appends no check.state_changed event, so a state it stores
// reaches no broker and no daemon.

// statesEvent is one check.state_changed event the bus carried: when the driver read it, its id in
// the issue's Dispatch event log, and its payload's issue, check, head, state, reason and CI case.
// The run expects none; a case prints each it reads.
type statesEvent struct {
	at                                      time.Time
	id                                      int64
	issue, repo, check, head, state, reason string
	ciCase                                  string
}

func (e statesEvent) String() string {
	reason := e.reason
	if e.ciCase != "" {
		reason += "/" + e.ciCase
	}
	return fmt.Sprintf("#%d %s at %.12s: %s (%s) at %s", e.id, e.check, e.head, e.state, reason, e.at.UTC().Format("15:04:05.000"))
}

// statesSettlement is one settlement of a pull request's checks the listener published
// (notifications.github.<owner>.<name>.pr.<n>.checks): when the driver read it, and the pull
// request.
type statesSettlement struct {
	at      time.Time
	subject string
	number  int
}

// statesBus is what the driver read off the run's broker, from before Dispatch starts: the type of
// every event of each issue, every check.state_changed event, once each, and every CI settlement.
type statesBus struct {
	mu          sync.Mutex
	types       map[string][]string
	events      []statesEvent
	seen        map[int64]bool
	settlements []statesSettlement
	conn        *nats.Conn
	js          nats.JetStreamContext
}

// watchStatesBus subscribes to the subjects Dispatch publishes each issue's events on
// (`notifications.dispatch.issue.<key>.…` and `notifications.dispatch.issue.<project>.<key>.…`) and
// to the GitHub subjects the listener publishes on, and keeps what each carries.
func watchStatesBus(t *testing.T, natsURL string) *statesBus {
	t.Helper()
	b := &statesBus{types: map[string][]string{}, seen: map[int64]bool{}}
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

// statesSubjectIssue is the issue key and the event type of a subject Dispatch publishes an issue's
// event on: the key is the first word of the subject after its prefix that holds a hyphen, which no
// project key does, and the type is the words after it.
func statesSubjectIssue(subject string) (key, kind string) {
	words := strings.Split(strings.TrimPrefix(subject, "notifications.dispatch.issue."), ".")
	for at, word := range words {
		if strings.Contains(word, "-") {
			return word, strings.Join(words[at+1:], ".")
		}
	}
	return "", ""
}

// takeEvent keeps the type of each event of an issue, and one envelope of an issue event that is a
// check.state_changed, once.
func (b *statesBus) takeEvent(message *nats.Msg) {
	at := time.Now()
	if key, kind := statesSubjectIssue(message.Subject); key != "" {
		b.mu.Lock()
		if !slices.Contains(b.types[key], kind) {
			b.types[key] = append(b.types[key], kind)
		}
		b.mu.Unlock()
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(message.Data, &envelope) != nil {
		return
	}
	// The outbox carries the event as the envelope's payload, a string of its JSON.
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
		} `json:"payload"`
	}
	if json.Unmarshal(payload, &event) != nil || event.Type != "check.state_changed" {
		return
	}
	id, err := strconv.ParseInt(strings.Trim(string(event.ID), `"`), 10, 64)
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen[id] {
		return
	}
	b.seen[id] = true
	held := statesEvent{at: at, id: id, issue: event.Payload.Issue, repo: event.Payload.Repo, head: event.Payload.Head,
		reason: event.Payload.Reason, ciCase: event.Payload.CICase}
	if event.Payload.Check != nil {
		held.check = *event.Payload.Check
	}
	if event.Payload.State != nil {
		held.state = *event.Payload.State
	}
	b.events = append(b.events, held)
}

// takeGitHub keeps one settlement of a pull request's checks.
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
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settlements = append(b.settlements, statesSettlement{at: time.Now(), subject: message.Subject, number: number})
}

// stateEventsOf is each check.state_changed event of issue the bus carried, of any check and head,
// in the order the driver read them.
func (b *statesBus) stateEventsOf(issue string) []statesEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []statesEvent
	for _, event := range b.events {
		if event.issue == issue {
			out = append(out, event)
		}
	}
	return out
}

// typesOf is the type of each event of issue the bus carried, once each, in the order it first
// carried them.
func (b *statesBus) typesOf(issue string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.types[issue])
}

// settlementsOf is each settlement of pull request number the bus carried at or after from.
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

// statesCIBucket is the CI record's bucket, as cistore names it (bus.CIStateBucket).
const statesCIBucket = "envoy_ci_state"

// makeCIBucket makes the CI record's bucket on the run's broker before the listener starts, with
// lifetime as its age limit, as the listener would make it (cistore.Open: one copy, file storage)
// but for that limit: the listener opens a bucket it finds as it is (bus.EnsureKeyValue), and Dispatch
// reads the limit off the bucket it binds (the CI record watch, the CI reconcile pass), so every
// record of the run leaves the bucket lifetime after its last write, as a deployment's records
// leave it seven days after theirs.
func (b *statesBus) makeCIBucket(t *testing.T, lifetime time.Duration) nats.KeyValue {
	t.Helper()
	kv, err := b.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: statesCIBucket, TTL: lifetime, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("make the CI record's bucket %s: %v", statesCIBucket, err)
	}
	return kv
}

// recordHeld is whether the CI record's bucket holds the record of pull request number at head,
// under the key the listener writes it at (cistore.Key).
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

// statesStoredState is the state Dispatch's check_states holds of a check at a head when the driver
// read it: when, the state, its reason and CI case, and the event its row names (event_seq, 0 for
// none).
type statesStoredState struct {
	at                    time.Time
	state, reason, ciCase string
	eventSeq              int64
}

func (s statesStoredState) String() string {
	reason := s.reason
	if s.ciCase != "" {
		reason += "/" + s.ciCase
	}
	return fmt.Sprintf("%s (%s, event_seq %d) read at %s", s.state, reason, s.eventSeq, s.at.UTC().Format("15:04:05.000"))
}

// isYes judges a stored state.
func isYes(state statesStoredState) bool { return state.state == "yes" }

// storedState is the state Dispatch's check_states holds of check at head of issue, and false where
// it holds none.
func (r *statesProof) storedState(issue, check, head string) (statesStoredState, bool) {
	r.t.Helper()
	stored := statesStoredState{at: time.Now()}
	err := r.dispatchDB.QueryRow(context.Background(), `
		select state, reason, ci_case, event_seq from check_states where issue_key = $1 and check_block_id = $2 and head_sha = $3`,
		issue, check, head).Scan(&stored.state, &stored.reason, &stored.ciCase, &stored.eventSeq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return statesStoredState{}, false
	case err != nil:
		r.t.Fatalf("read Dispatch's stored state of %s at %s of %s: %v", check, head, issue, err)
	}
	return stored, true
}

// awaitStored waits up to statesWait for Dispatch's check_states to hold a state of check at head of
// issue that want holds, and ends the row at assertion, naming the state it read last, where none
// comes; after names what the wait follows.
func (r *statesProof) awaitStored(issue *statesIssue, check, head, after, assertion string, want func(statesStoredState) bool) statesStoredState {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		stored, held := r.storedState(issue.key, check, head)
		if held && want(stored) {
			return stored
		}
		if time.Now().After(deadline) {
			last := "none"
			if held {
				last = stored.String()
			}
			r.fail(assertion, "Dispatch stored no state of %s at %.12s of %s that the row waits for within %s of %s; it holds %s",
				check, head, issue.key, statesWait, after, last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// neverYes reads Dispatch's stored state of check at head of issue for hold, and ends the row at
// assertion once it reads yes.
func (r *statesProof) neverYes(issue *statesIssue, check, head string, hold time.Duration, assertion, why string) {
	r.t.Helper()
	for deadline := time.Now().Add(hold); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if stored, held := r.storedState(issue.key, check, head); held && isYes(stored) {
			r.fail(assertion, "Dispatch stored %s of %s at %.12s as %s: %s", check, issue.key, head, stored, why)
		}
	}
}

// daemonRows is how many rows the daemon's store holds of issue, at any repository and head, in its
// tables of check states (check_states, check_state_sets) and of their serials
// (check_state_serials), read by plain SQL, so no key the reader would spell can hide a row.
func (r *statesProof) daemonRows(issue string) (states, sets, serials int) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(context.Background(), `
		select (select count(*) from check_states where issue = $1), (select count(*) from check_state_sets where issue = $1),
		(select count(*) from check_state_serials where issue = $1)`, issue).Scan(&states, &sets, &serials); err != nil {
		r.t.Fatalf("read the daemon's check states of %s: %v", issue, err)
	}
	return states, sets, serials
}

// statesHeldLine is the engine's line for each state event that changed what the daemon holds
// (workflow's checkState).
const statesHeldLine = "workflow: a check state is held"

// heldLines is each line the daemon's engine logged of a state of issue it holds.
func (r *statesProof) heldLines(issue string) []loggedRecord {
	r.daemonLog.mu.Lock()
	defer r.daemonLog.mu.Unlock()
	var out []loggedRecord
	for _, line := range r.daemonLog.records {
		if line.Message == statesHeldLine && line.Attrs["issue"] == issue {
			out = append(out, line)
		}
	}
	return out
}

// eventLines is events, one per line, for a failure's text.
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

// requestLines is requests, one per line, for a failure's text.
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
