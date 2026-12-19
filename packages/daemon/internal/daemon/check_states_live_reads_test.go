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

	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// What a case of the check states proof reads: the run's broker, where Dispatch's outbox publishes
// each check.state_changed event and the listener each CI settlement; the CI record in the broker's
// bucket; Dispatch's own published states; and what the daemon took of each event, in its store
// and in its engine's log.
// It expects a Dispatch build that appends check.state_changed (F0 withholds it): an F0 build fails it.

// statesEvent is one check.state_changed event the bus carried: when the driver read it, its id in
// the issue's Dispatch event log, and its payload's issue, check, head, state, reason and CI case.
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

// statesSettlement is one settlement of a pull request's checks the listener published
// (notifications.github.<owner>.<name>.pr.<n>.checks): when the driver read it, and the pull
// request.
type statesSettlement struct {
	at      time.Time
	subject string
	number  int
}

// statesBus is what the driver read off the run's broker, from before the first case on: every
// check.state_changed event of every issue, once each, and every CI settlement.
type statesBus struct {
	mu          sync.Mutex
	events      []statesEvent
	seen        map[int64]bool
	settlements []statesSettlement
	conn        *nats.Conn
	js          nats.JetStreamContext
}

// watchStatesBus subscribes to the subjects Dispatch publishes each issue's events on
// (`notifications.dispatch.issue.<key>.…`, which holds the subject the daemon's durable consumes)
// and to the GitHub subjects the listener publishes on, and keeps what each carries.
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

// takeEvent keeps one envelope of an issue event that is a check.state_changed, once.
func (b *statesBus) takeEvent(message *nats.Msg) {
	at := time.Now()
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

// statesOf is each event of check at head of issue the bus carried at or after from, in the order
// the driver read them.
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

// statesCIEventsStream is the CI lane's stream, as the topology table names it
// (topology.CIEventsStream in packages/envoy).
const statesCIEventsStream = "ENVOY_CI_EVENTS"

// makeCIEventsStream makes the CI lane's stream on the run's broker at natsURL before the listener
// starts, at one copy, on the lane's subjects, with the topology row's age, duplicate window and
// discard policy. The listener runs with ENVOY_CI_LANE on, so each check_run delivery a case posts
// is folded into the CI record and then published on the lane. Its start creates the stream from
// its row when the hub lacks it, and the row's three copies are refused on the run's one server,
// which would end the start; a stream the hub holds it keeps as it is, logging how it differs from
// the row, and creates the row's durables on it, each at the stream's one copy.
//
// The live proof makes the notification stream on notifications.> (newLiveProofWith), which
// overlaps the lane's subjects, and JetStream refuses two streams whose subjects overlap. So the
// notification stream is first provisioned as a listener ensures it (testnatsstream.Provision),
// which puts its own subjects, none of the CI lane's, in place of the overlapping one, as Dispatch's
// start does again later (startScratchDispatchOn).
func (b *statesBus) makeCIEventsStream(t *testing.T, natsURL string) {
	t.Helper()
	if _, err := testnatsstream.Provision([]string{natsURL}, testnatsstream.Settings{}); err != nil {
		t.Fatalf("provision the notification stream before the CI lane's: %v", err)
	}
	if _, err := b.js.AddStream(&nats.StreamConfig{
		Name: statesCIEventsStream, Subjects: []string{"notifications.ci.>"}, Storage: nats.FileStorage, Replicas: 1,
		MaxAge: 72 * time.Hour, Duplicates: 2 * time.Minute, Discard: nats.DiscardOld, MaxBytes: 1 << 30,
	}); err != nil {
		t.Fatalf("make the CI lane's stream %s: %v", statesCIEventsStream, err)
	}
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

// publishedState is the state Dispatch's check_states holds as the newest it published of check at
// head of issue: state, reason and CI case, and false where it holds none.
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

// daemonHolds is the state the daemon's store holds of check at head of issue in repo, read through
// the daemon's own store (record.Store.HeadStates), and false where it holds none.
func (r *statesProof) daemonHolds(issue, repo, head, check string) (record.HeldCheckState, bool) {
	r.t.Helper()
	var held record.HeadStates
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.HeadStates(ctx, tx, issue, repo, head)
		return err
	}); err != nil {
		r.t.Fatalf("read the daemon's states of %s at %s: %v", issue, head, err)
	}
	state, ok := held.States[check]
	return state, ok
}

// statesHeldLine is the engine's line for each state event that changed what the daemon holds
// (workflow's checkState).
const statesHeldLine = "workflow: a check state is held"

// engineHeld is each line the daemon's engine logged of check at head of issue in state, holding it.
func (r *statesProof) engineHeld(issue, check, head, state string) []loggedRecord {
	r.daemonLog.mu.Lock()
	defer r.daemonLog.mu.Unlock()
	var out []loggedRecord
	for _, line := range r.daemonLog.records {
		if line.Message == statesHeldLine && line.Attrs["issue"] == issue && line.Attrs["check"] == check &&
			line.Attrs["head"] == head && line.Attrs["state"] == state {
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
