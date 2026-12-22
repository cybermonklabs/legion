package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// minuteLine is one per-minute line as the daemon wrote it (FactMinuteLine).
type minuteLine struct {
	Minute                        string                    `json:"minute"`
	Revision                      string                    `json:"revision"`
	Peak                          *int                      `json:"peak"`
	ComposedPeak                  *int                      `json:"composedPeak"`
	ExclusiveWaits                *int                      `json:"exclusiveWaits"`
	ExclusiveWaitMaxSeconds       *float64                  `json:"exclusiveWaitMaxSeconds"`
	ExclusiveWaitingOldestSeconds *float64                  `json:"exclusiveWaitingOldestSeconds"`
	ExclusiveByType               map[string]int            `json:"exclusiveByType"`
	Consumers                     map[string]minuteConsumer `json:"consumers"`
}

type minuteConsumer struct {
	PrefixLagSeconds *float64 `json:"prefixLagSeconds"`
	Applied          *int     `json:"applied"`
}

// minuteLines is every per-minute line the rig's daemon wrote, in order, each checked to carry
// every field of the spec's line.
func (r *treesRig) minuteLines() []minuteLine {
	r.t.Helper()
	var lines []minuteLine
	for line := range strings.Lines(r.logs.String()) {
		var probe struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &probe) != nil || probe.Msg != FactMinuteLine {
			continue
		}
		var parsed minuteLine
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			r.t.Fatalf("a minute line that does not parse: %v: %s", err, line)
		}
		if _, err := time.Parse(time.RFC3339, parsed.Minute); err != nil || parsed.Peak == nil || parsed.ComposedPeak == nil ||
			parsed.ExclusiveWaits == nil || parsed.ExclusiveWaitMaxSeconds == nil || parsed.ExclusiveWaitingOldestSeconds == nil ||
			parsed.ExclusiveByType == nil || len(parsed.Consumers) != 3 {
			r.t.Fatalf("a minute line lacks a field of the spec's line: %s", line)
		}
		for name, consumer := range parsed.Consumers {
			if consumer.PrefixLagSeconds == nil || consumer.Applied == nil {
				r.t.Fatalf("the minute line's group of %s lacks prefixLagSeconds or applied: %s", name, line)
			}
		}
		lines = append(lines, parsed)
	}
	return lines
}

// nextMinuteLine moves clock on by step and waits for the minute line it makes, the one after the
// n lines already written.
func (r *treesRig) nextMinuteLine(clock *waveClock, step time.Duration) minuteLine {
	r.t.Helper()
	before := len(r.minuteLines())
	clock.advance(step)
	var lines []minuteLine
	testwait.Until(r.t, "no minute line after the clock moved", func() (int, bool) {
		lines = r.minuteLines()
		return len(lines), len(lines) > before
	})
	return lines[len(lines)-1]
}

// consumerName is the durable of kind, dispatch, github or wake, of the rig's project.
func (r *treesRig) consumerName(kind string) string {
	return "legion-go-" + r.cfg.Project + "-" + kind
}

// applied is each consumer's applied count of line, by kind.
func (r *treesRig) appliedOf(line minuteLine) map[string]int {
	got := map[string]int{}
	for _, kind := range []string{"dispatch", "github", "wake"} {
		got[kind] = *line.Consumers[r.consumerName(kind)].Applied
	}
	return got
}

// publishWake publishes a listener's wake report of report, as the listener publishes it.
func (r *treesRig) publishWake(eventID, msgID string, report map[string]any) string {
	r.t.Helper()
	payload, err := json.Marshal(report)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publish("notifications.legion.wake", "envoy", eventID, msgID, string(payload))
}

// publishRaw puts data on subject as it is, a message no decoder reads.
func (r *treesRig) publishRaw(subject, msgID string, data []byte) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), treesWait)
	defer cancel()
	if _, err := r.js.Publish(ctx, subject, data, jetstream.WithMsgID(msgID)); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
}

// awaitAcknowledged waits until each of the rig's three consumers has nothing waiting and nothing
// awaiting its acknowledgement: every message it was given is handled.
func (r *treesRig) awaitAcknowledged() {
	r.t.Helper()
	testwait.Until(r.t, "a consumer did not handle every message", func() (string, bool) {
		for _, kind := range []string{"dispatch", "github", "wake"} {
			consumer, err := r.js.Consumer(context.Background(), "ENVOY_NOTIFICATIONS", r.consumerName(kind))
			if err != nil {
				return err.Error(), false
			}
			info, err := consumer.Info(context.Background())
			if err != nil {
				return err.Error(), false
			}
			if info.NumPending != 0 || info.NumAckPending != 0 {
				return fmt.Sprintf("%s: %d pending, %d awaiting acknowledgement", kind, info.NumPending, info.NumAckPending), false
			}
		}
		return "", true
	})
}

// loggedWith counts the daemon's lines of msg whose field key holds value.
func (r *treesRig) loggedWith(msg, key, value string) int {
	n := 0
	for _, entry := range logEntries(r.logs, msg) {
		if fmt.Sprint(entry[key]) == value {
			n++
		}
	}
	return n
}

// The minute line counts, for each consumer, only messages whose fact transaction committed with a
// new processed_events mark that it kept. In one minute each of the Dispatch, GitHub and wake
// consumers gets a message whose fact commits; the same message again under its own Nats-Msg-Id,
// answered as already applied; a message that decodes to no fact; and one that does not decode,
// given up. The GitHub consumer also gets a review of a pull request the daemon has not recorded,
// acknowledged with no transaction; the Dispatch consumer an event Dispatch does not store, dropped
// with no mark; and the wake consumer a followed-topic wake that names a session the daemon never
// held, whose fact applies as Unspent and whose mark its transaction removes. Each consumer's group
// reads applied 1, and a minute with no message reads 0. Then a fact held across a minute boundary
// after its take and failed there, so its transaction rolls back, reads 0 in the minute it began
// and in the minute it rolled back, and 1 in the minute its redelivery commits.
//
// The negative controls each count elsewhere: at progress.handle in consumeConsumer (the groups
// read more than 1), in consumeMessage's case of outcomeApplied and outcomeNotStored (the Dispatch
// group reads 2), when the fact's mark is written, before its handlers (the rolled-back fact counts
// in the minute it began), and at every applied outcome whatever its mark (the wake group reads 2).
func TestTheMinuteLineCountsAppliedFactsOnly(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	clock := newWaveClock()
	// The take of b's held fact is held across a minute boundary and then fails, once.
	held := newTreesTakeHold(func(_ context.Context, scope treelock.Scope, roots []string) bool {
		return scope.Kind == treelock.KindTrees && len(roots) == 1 && roots[0] == b.key
	})
	var failOnce sync.Once
	useTakeHolds(t, func(_ context.Context, scope treelock.Scope, roots []string) error {
		if !held.isHeld() || scope.Kind != treelock.KindTrees || len(roots) != 1 || roots[0] != b.key {
			return nil
		}
		var failed error
		failOnce.Do(func() { failed = errors.New("the test fails the held fact's first attempt") })
		return failed
	}, held)
	r.boot(func(o *overrides) { o.clock = clock })

	// The Dispatch consumer.
	issue := r.publishIssue(a, "in_progress")
	r.awaitApplied("dispatch", issue)
	stored := r.storedEvent(issue)
	r.publish("notifications.dispatch.issue."+a.key+".issue.updated", "dispatch", issue, issue+"-again", stored)
	r.publish("notifications.dispatch.issue.OTHER-1.issue.updated", "dispatch", "dispatch-other", "", `{"issue_key":"OTHER-1","project":"OTHER","type":"issue.updated","seq":1,"payload":{"key":"OTHER-1"}}`)
	r.publishRaw("notifications.dispatch.issue."+a.key+".issue.updated", "dispatch-undecodable", []byte("not an envelope"))
	r.publish("notifications.dispatch.issue."+a.key+".issue.updated", "dispatch", "dispatch-999999", "", stored)
	// The GitHub consumer.
	checks := r.publishChecks(a, 1)
	r.awaitApplied("github", checks)
	r.publishChecksAs(a, 1, checks+"-again")
	r.publishRaw(fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), a.number), "github-undecodable", []byte("not an envelope"))
	r.publish(fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), a.number), "github", "checks-other-repo", "",
		`{"kind":"checks","repo":"acme/other","number":"`+strconv.Itoa(a.number)+`","sha":"`+a.head+`"}`)
	review, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": liveRepo, "number": "999", "title": "unrecorded",
		"parent_kind": "pr", "author": "someone", "url": "https://github.com/" + liveRepo + "/pull/999", "state": "commented", "review_id": "999",
		"submitted_at": time.Now().UTC().Format(time.RFC3339), "commit_id": a.head, "head_sha": a.head, "body": "a comment"})
	if err != nil {
		t.Fatal(err)
	}
	// A kept fact writes its event mark now and will not count a second time when replayed.
	r.publish(fmt.Sprintf("notifications.github.%s.pr.999.review", strings.ReplaceAll(liveRepo, "/", ".")), "github", "review-unrecorded", "", string(review))
	// The wake consumer.
	ready := r.publishWake("wake-ready", "", map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()})
	r.awaitApplied("envoy", ready)
	r.publishWake("wake-ready", "wake-ready-again", map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()})
	r.publishWake("wake-other-project", "", map[string]any{"kind": "role_message", "role": "OTHER.not-ours", "at": time.Now().UnixMilli()})
	r.publishRaw("notifications.legion.wake", "wake-undecodable", []byte("not an envelope"))
	r.publishWake("wake-followed-nobody", "", map[string]any{"kind": "followed_topic", "session": "ses_never_held", "topic": "notifications.topic.x",
		"at": time.Now().UnixMilli()})
	r.awaitAcknowledged()

	duplicates := 0
	for _, entry := range logEntries(r.logs, "an intake fact was delivered again and dropped as already applied") {
		if id := fmt.Sprint(entry["event_id"]); id == issue || id == checks || id == ready {
			duplicates++
		}
	}
	if duplicates != 3 {
		t.Fatalf("the daemon dropped %d of the three messages sent again as already applied, want each", duplicates)
	}
	var givenUp int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from intake_failures where project = $1 and given_up_at is not null`,
		r.cfg.Project).Scan(&givenUp); err != nil {
		t.Fatal(err)
	}
	if givenUp != 3 {
		t.Fatalf("%d messages were given up, want the three that do not decode", givenUp)
	}
	if n := r.loggedWith(intake.DispatchEventNotStoredLine, "event_id", "dispatch-999999"); n != 1 {
		t.Fatalf("the event Dispatch does not store was dropped %d times, want once", n)
	}
	if r.applied("envoy", "wake-followed-nobody") {
		t.Fatal("the followed-topic wake of a session never held kept its mark")
	}
	if got := keptOf(t, r.pool, 999); got != 1 || !r.applied("github", "review-unrecorded") {
		t.Fatalf("the unrecorded review kept %d rows and mark=%t, want one row and its mark", got, r.applied("github", "review-unrecorded"))
	}

	first := r.nextMinuteLine(clock, time.Minute)
	if got := r.appliedOf(first); got["dispatch"] != 1 || got["github"] != 2 || got["wake"] != 1 {
		t.Fatalf("the minute counts applied %v, want one Dispatch fact, one wake, and two GitHub facts (one kept)", got)
	}
	if got := r.appliedOf(r.nextMinuteLine(clock, time.Minute)); got["dispatch"] != 0 || got["github"] != 0 || got["wake"] != 0 {
		t.Fatalf("a minute with no message counts applied %v, want 0 for each consumer", got)
	}

	// A fact held across a minute boundary and then rolled back counts 0 in both minutes, and 1 in
	// the minute its redelivery commits.
	rolled := r.publishIssue(b, "in_progress")
	held.await(t, "the Dispatch fact of "+b.key)
	if got := r.appliedOf(r.nextMinuteLine(clock, time.Minute)); got["dispatch"] != 0 {
		t.Fatalf("the minute the held fact began counts dispatch applied %d, want 0", got["dispatch"])
	}
	held.let()
	testwait.Eventually(r.t, "the held fact's first attempt did not fail", func() bool {
		return len(logEntries(r.logs, "retryable intake processing failure")) > 0
	})
	if got := r.appliedOf(r.nextMinuteLine(clock, time.Minute)); got["dispatch"] != 0 {
		t.Fatalf("the minute the held fact rolled back counts dispatch applied %d, want 0", got["dispatch"])
	}
	r.awaitApplied("dispatch", rolled)
	if got := r.appliedOf(r.nextMinuteLine(clock, time.Minute)); got["dispatch"] != 1 {
		t.Fatalf("the minute the redelivery committed counts dispatch applied %d, want 1", got["dispatch"])
	}
}

// A message whose first attempt fails is negatively acknowledged and has not finished, so its age
// goes on from its first delivery across its attempts. The first attempt is held at its take while
// the clock moves 90 s, then fails; the redelivery is held at its take while the clock moves 60 s
// more, and the minute line then shows the consumer's prefixLagSeconds at 150 or more, the age
// from the first delivery. Once the second attempt applies it, the next line shows 0. The negative
// control drops the message from the record of unfinished messages at its negative
// acknowledgement: the redelivery is then stamped anew, the line shows 60, and the test fails.
func TestANakedMessageKeepsItsAgeInTheMinuteLine(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 1, phase.Implementing)
	a := r.roots[0]
	clock := newWaveClock()
	// The first attempt of a's fact is held at its take until the test lets it fail; the second
	// is held there until the line after the redelivery is read.
	first := newTreesHold()
	t.Cleanup(first.let)
	var attempts int
	var mu sync.Mutex
	second := newTreesTakeHold(func(_ context.Context, scope treelock.Scope, roots []string) bool {
		mu.Lock()
		defer mu.Unlock()
		// The hold is asked before the failing hook counts the attempt, so at the second attempt
		// one attempt has been counted.
		return scope.Kind == treelock.KindTrees && len(roots) == 1 && roots[0] == a.key && attempts >= 1
	})
	useTakeHolds(t, func(_ context.Context, scope treelock.Scope, roots []string) error {
		if scope.Kind != treelock.KindTrees || len(roots) != 1 || roots[0] != a.key {
			return nil
		}
		mu.Lock()
		attempts++
		firstAttempt := attempts == 1
		mu.Unlock()
		if firstAttempt {
			first.hold()
			return errors.New("the test fails the message's first attempt")
		}
		return nil
	}, second)
	r.boot(func(o *overrides) { o.clock = clock })

	issue := r.publishIssue(a, "in_progress")
	first.await(t, "the message's first attempt")
	if lag := *r.nextMinuteLine(clock, 90*time.Second).Consumers[r.consumerName("dispatch")].PrefixLagSeconds; lag < 90 {
		t.Fatalf("the minute line during the first attempt shows the Dispatch consumer's prefixLagSeconds %v, want 90 or more", lag)
	}
	first.let()
	second.await(t, "the message's second attempt")
	if lag := *r.nextMinuteLine(clock, time.Minute).Consumers[r.consumerName("dispatch")].PrefixLagSeconds; lag < 150 {
		t.Fatalf("the minute line during the redelivery shows the Dispatch consumer's prefixLagSeconds %v, want 150 or more: the age restarted at the redelivery", lag)
	}
	second.let()
	r.awaitApplied("dispatch", issue)
	r.awaitAcknowledged()
	if lag := *r.nextMinuteLine(clock, time.Minute).Consumers[r.consumerName("dispatch")].PrefixLagSeconds; lag != 0 {
		t.Fatalf("the minute line after the message applied shows prefixLagSeconds %v, want 0", lag)
	}
}
