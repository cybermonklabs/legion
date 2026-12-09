//go:build twobuild

package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// These complete application-log records were captured from the two-build message test at
// 50dd8299199091f54a5d714b1222d6d88d530593, beside v30.11.0
// (0fde2dcff6e4eb08a172d6fe7309151dabe011b1) and v30.21.0
// (76bff46e983f725617e1039568ef0175b458084e). Their source files are the extracted
// <stage>-<outcome>-<durable>.log records; stages 01/02 are migration boots, 03/04 initial
// current/previous, and 05/06 restarted current/previous. Migration output is no startup witness.
// The floor's held text reports NATS PushBound; the newer build's same text reports a duty hold.
func TestTwoBuildIntakeOutcomeFixtures(t *testing.T) {
	t.Parallel()
	const (
		floorHeld            = `time=2026-12-08T17:22:29.776Z level=INFO msg="dispatch delivery: NATS consumer held by another process; standing by" name=delivery-events`
		holdAwareHeld        = `time=2026-12-08T17:22:35.217Z level=INFO msg="dispatch delivery: NATS consumer held by another process; standing by" name=delivery-events`
		mainHeld             = `time=2026-12-08T17:23:47.179Z level=INFO msg="dispatch delivery: NATS consumer held by another process; standing by" name=delivery-events`
		mainBoundNoHold      = `time=2026-12-08T17:23:40.294Z level=INFO msg="dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go" name=delivery-events`
		mainBound            = `time=2026-12-08T17:22:27.075Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-events subject=notifications.github.> start_seq=1 generation=2`
		mainRestartBound     = `time=2026-12-08T17:24:04.298Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-events subject=notifications.github.> start_seq=47 generation=2`
		holdAwareBound       = `time=2026-12-08T17:23:43.212Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-events subject=notifications.github.> start_seq=22 generation=2`
		floorBound           = `time=2026-12-08T17:23:37.777Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-events subject=notifications.github.>`
		floorRestartHeld     = `time=2026-12-08T17:24:09.072Z level=INFO msg="dispatch delivery: NATS consumer held by another process; standing by" name=delivery-events`
		holdAwareRestartHeld = `time=2026-12-08T17:24:16.253Z level=INFO msg="dispatch delivery: NATS consumer held by another process; standing by" name=delivery-events`
		jobsBound            = `time=2026-12-08T17:22:27.075Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-jobs subject=notifications.github.*.*.job.> start_seq=1 generation=2`
		migrationBound       = `time=2026-12-08T17:22:26.091Z level=INFO msg="dispatch delivery: NATS consumer bound" name=legion-state-events subject=notifications.legion.*.state start_seq=2 generation=0`
		tookHold             = `time=2026-12-08T17:23:40.293Z level=INFO msg="dispatch delivery: took the intake's hold" name=delivery-events hold=delivery-intake-delivery-events`
		leasedPass           = `time=2026-12-08T17:22:29.776Z level=INFO msg="dispatch duty: leased pass ran" lease=delivery-consumer-delivery-events`
		migrationListening   = `time=2026-12-08T17:22:19.897Z level=INFO msg="dispatch: listening" addr=127.0.0.1:44505`
	)
	// Derived from held_durable_takeover.go:278,313-314, not the v1 capture. A real M/H capture
	// must replace or confirm this kept-bound record.
	const mainKeptBound = `time=2026-12-08T17:24:11.173Z level=INFO msg="dispatch delivery: NATS consumer bound" name=delivery-events subject=notifications.github.> kept=true ack_floor=42 delivered_stream=50 generation=2`
	rows := []struct {
		name   string
		output string
		want   intakeDecision
	}{
		{"v30.11.0 initial previous held", floorHeld + "\n", intakeDecisionHeld},
		{"v30.21.0 initial previous held", holdAwareHeld + "\n", intakeDecisionHeld},
		{"main restarted current held", mainHeld + "\n", intakeDecisionHeld},
		{"main restarted current beside legacy binding", mainBoundNoHold + "\n", intakeDecisionBoundNoHold},
		{"main initial current bound with start sequence", mainBound + "\n", intakeDecisionBound},
		{"main bound with kept durable (source-derived)", mainKeptBound + "\n", intakeDecisionBound},
		{"main restarted current bound with start sequence", mainRestartBound + "\n", intakeDecisionBound},
		{"v30.21.0 previous takeover bound", holdAwareBound + "\n", intakeDecisionBound},
		{"v30.11.0 previous takeover bound without start sequence or generation", floorBound + "\n", intakeDecisionBound},
		{"v30.11.0 restarted previous held", floorRestartHeld + "\n", intakeDecisionHeld},
		{"v30.21.0 restarted previous held", holdAwareRestartHeld + "\n", intakeDecisionHeld},
		{"previous migration listening is not a decision", migrationListening + "\n", intakeDecisionNone},
		{"current migration legion state binding is another durable", migrationBound + "\n", intakeDecisionNone},
		{"delivery jobs is another durable", jobsBound + "\n", intakeDecisionNone},
		{"took hold is not terminal", tookHold + "\n", intakeDecisionNone},
		{"leased pass is not a binding decision", leasedPass + "\n", intakeDecisionNone},
		{"unterminated bound", mainBound, intakeDecisionNone},
		{"unterminated held", floorHeld, intakeDecisionNone},
		{"unterminated no hold refusal", mainBoundNoHold, intakeDecisionNone},
		{"first terminal decision wins", tookHold + "\n" + mainHeld + "\n" + mainBound + "\n", intakeDecisionHeld},
		// Deliberately malformed or nonterminal inputs below are not captured outcomes.
		{"missing output", "", intakeDecisionNone},
		{"unrecognized decision", `time=2026-12-08T17:22:27.075Z level=INFO msg="unrecognized intake outcome" name=delivery-events` + "\n", intakeDecisionNone},
		{"durable token suffix", strings.Replace(mainBound, "name=delivery-events", "name=delivery-events-extra", 1) + "\n", intakeDecisionNone},
		{"another attribute is not name", strings.Replace(mainBound, "name=delivery-events", "other_name=delivery-events", 1) + "\n", intakeDecisionNone},
		{"durable named only inside a quoted value", strings.Replace(mainBound, "name=delivery-events", `detail="name=delivery-events"`, 1) + "\n", intakeDecisionNone},
		{"truncated name", mainBound[:strings.Index(mainBound, "name=")] + "name=delivery-event\n", intakeDecisionNone},
		{"truncated message", `time=2026-12-08T17:22:27.075Z level=INFO msg="dispatch delivery: NATS consumer bou` + "\n", intakeDecisionNone},
		{"lease busy", `time=2026-12-08T17:22:27.075Z level=INFO msg="dispatch duty: leased pass skipped" lease=delivery-consumer-delivery-events` + "\n", intakeDecisionNone},
		{"missing consumer", `time=2026-12-08T17:22:27.075Z level=INFO msg="dispatch delivery: the NATS consumer this intake had bound is gone; the next take-over creates it again at start_seq" name=delivery-events start_seq=1` + "\n", intakeDecisionNone},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			process := intakeFixtureProcess(row.output)
			cursor := 0
			if got := readIntakeDecision(process, &cursor); got != row.want {
				t.Fatalf("decision = %q, want %q; output:\n%s", got, row.want, row.output)
			}
			if !strings.Contains(row.output, "\n") && cursor != 0 {
				t.Errorf("an incomplete line advanced the cursor to %d", cursor)
			}
		})
	}

	t.Run("another process cannot complete the selected process's decision", func(t *testing.T) {
		other := intakeFixtureProcess(mainBound + "\n")
		selected := intakeFixtureProcess(tookHold + "\n")
		cursor := 0
		if got := readIntakeDecision(selected, &cursor); got != intakeDecisionNone {
			t.Fatalf("the selected process returned %q without a terminal decision", got)
		}
		cursor = 0
		if got := readIntakeDecision(other, &cursor); got != intakeDecisionBound {
			t.Fatalf("the other process's bound fixture returned %q", got)
		}
	})

	t.Run("cursor excludes old lines and retains an incomplete new line", func(t *testing.T) {
		process := intakeFixtureProcess(mainHeld + "\n")
		cursor := process.Output.Len()
		_, _ = io.WriteString(process.Output, mainBound)
		if got := readIntakeDecision(process, &cursor); got != intakeDecisionNone {
			t.Fatalf("an incomplete new line returned %q", got)
		}
		_, _ = io.WriteString(process.Output, "\n")
		if got := readIntakeDecision(process, &cursor); got != intakeDecisionBound {
			t.Fatalf("the completed new line returned %q, want bound", got)
		}
		if cursor != process.Output.Len() {
			t.Fatalf("cursor = %d, want the completed line's end %d", cursor, process.Output.Len())
		}
		if got := readIntakeDecision(process, &cursor); got != intakeDecisionNone {
			t.Fatalf("a consumed line returned %q again", got)
		}
	})

	t.Run("cursor inside a line excludes its later completion", func(t *testing.T) {
		split := strings.Index(mainBound, "name=")
		process := intakeFixtureProcess(mainBound[:split])
		cursor := process.Output.Len()
		_, _ = io.WriteString(process.Output, mainBound[split:]+"\n")
		if got := readIntakeDecision(process, &cursor); got != intakeDecisionNone {
			t.Fatalf("a line begun before the cursor returned %q", got)
		}
		_, _ = io.WriteString(process.Output, mainHeld+"\n")
		if got := readIntakeDecision(process, &cursor); got != intakeDecisionHeld {
			t.Fatalf("the fresh complete line returned %q, want held", got)
		}
	})

	t.Run("forbidden bound ends the wait at the next read", func(t *testing.T) {
		process := intakeFixtureProcess("")
		polls := 0
		decision := waitForIntakeDecision(t, process, 0, "in the forbidden-bound fixture", time.Minute, func() bool {
			polls++
			_, _ = io.WriteString(process.Output, mainBound+"\n")
			return false
		})
		if decision != intakeDecisionBound || polls != 1 {
			t.Fatalf("wait returned %q after %d binding checks, want bound on the first read after it was written", decision, polls)
		}
	})

	t.Run("changed consumer binding ends the wait without a terminal log", func(t *testing.T) {
		_, url := testnats.Start(t)
		conn := testnats.Connect(t, url)
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("JetStream context: %v", err)
		}
		if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
			t.Fatalf("create the fixture stream: %v", err)
		}
		subject := natsgo.NewInbox()
		if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Durable: bus.DispatchDeliveryDurable, FilterSubject: "notifications.github.>",
			DeliverSubject: subject, AckPolicy: natsgo.AckExplicitPolicy,
		}); err != nil {
			t.Fatalf("create the fixture consumer: %v", err)
		}
		binding := consumerBinding(t, js, bus.DispatchDeliveryDurable)
		process := intakeFixtureProcess("")
		polls, firstChanged := 0, 0
		decision := waitForIntakeDecision(t, process, 0, "in the changed-binding fixture", time.Minute, func() bool {
			polls++
			if polls == 2 {
				subscription, err := conn.SubscribeSync(subject)
				if err != nil {
					t.Fatalf("bind the fixture consumer's deliver subject: %v", err)
				}
				t.Cleanup(func() { _ = subscription.Unsubscribe() })
				if err := conn.Flush(); err != nil {
					t.Fatalf("flush the fixture subscription: %v", err)
				}
			}
			changed := consumerBinding(t, js, bus.DispatchDeliveryDurable) != binding
			if changed && firstChanged == 0 {
				firstChanged = polls
			}
			return changed
		})
		if decision != intakeDecisionBindingChanged || firstChanged < 2 || polls != firstChanged {
			t.Fatalf("wait returned %q after %d binding checks, want it to end at the first changed binding, check %d", decision, polls, firstChanged)
		}
	})

	t.Run("eligible partial rows prevent the handling snapshot", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := t.Context()
		if err := checkNoEligiblePartialPullRequests(ctx, database.Pool); err != nil {
			t.Fatalf("a clean migrated database has no eligible partial work: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into delivery_pull_requests (repo, number, title, url, author, merged_at, partial)
			values ('acme/deploy', 1001, 'A pull request', 'https://github.com/acme/deploy/pull/1001', 'octocat', now(), true)
		`); err != nil {
			t.Fatalf("insert eligible partial work: %v", err)
		}
		if err := checkNoEligiblePartialPullRequests(ctx, database.Pool); err == nil {
			t.Fatal("eligible partial work did not prevent the handling snapshot")
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := checkNoEligiblePartialPullRequests(canceled, database.Pool); !errors.Is(err, context.Canceled) {
			t.Fatalf("a failed query returned %v, want its context cancellation", err)
		}
	})
}

func intakeFixtureProcess(output string) *dispatchProcess {
	process := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}}
	_, _ = io.WriteString(process.Output, output)
	return process
}
