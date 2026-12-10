//go:build natslive

package main

import (
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file sorts before every existing listener test file. These two top-level
// tests stay serial: the frame pair finishes before either join starts.
func init() {
	controlMutantTimeout = "8m"
	controlMutantRun = "^(TestA000DisposableScopeFrames|TestA001DisposableScopeJoins)$"
}

type controlScopeJoin struct {
	withholdCancel bool
	bare           bool
	entered        chan struct{}
}

func TestA000DisposableScopeFrames(t *testing.T) {
	// Not parallel: both frame verdicts must finish before the join pair can hang.
	for _, old := range []bool{true, false} {
		name, session := "give-up", "ses_control_framehold_giveup"
		if old {
			name, session = "old-bound", "ses_control_framehold_old"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newScopeRig(t)
			rig.relays.receiptWait = 30 * time.Second
			client, _ := registerScopeSession(t, rig, session)
			sent := storeScopeEvent(t, rig, contracts.LegacyAgentSubject(session), "")
			var frames []scopeFrame
			if old {
				fmt.Fprintf(os.Stderr, "CONTROL scope-frame-read instance=%s within=15s stored-event=%s at=%s\n", t.Name(), sent.EventID, time.Now().UTC().Format(time.RFC3339Nano))
				frames = takeScopeFrames(t, client, 1, 15*time.Second)
			} else {
				fmt.Fprintf(os.Stderr, "CONTROL scope-frame-read instance=%s within=%s stored-event=%s at=%s\n", t.Name(), testwait.UntilGiveUp(t), sent.EventID, time.Now().UTC().Format(time.RFC3339Nano))
				frames = takeScopeFrames(t, client, 1, testwait.UntilGiveUp(t))
			}
			if frames[0].item.EventID != sent.EventID {
				t.Fatalf("the socket received event %s, want the real stored event %s", frames[0].item.EventID, sent.EventID)
			}
			fmt.Fprintf(os.Stderr, "CONTROL scope-frame-matched instance=%s stored-event=%s at=%s\n", t.Name(), sent.EventID, time.Now().UTC().Format(time.RFC3339Nano))
		})
	}
}

func TestA001DisposableScopeJoins(t *testing.T) {
	// Not parallel: this is the last top-level control; its bare cleanup ends at Go's alarm.
	bareEntered := make(chan struct{})
	bothReady := make(chan struct{}, 2)
	for _, bare := range []bool{true, false} {
		name := "repaired"
		if bare {
			name = "bare"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, join := newScopeRigSocketReader(t, false)
			join.withholdCancel, join.bare, join.entered = true, bare, bareEntered
			fmt.Fprintf(os.Stderr, "CONTROL scope-join-rig-ready instance=%s at=%s\n", t.Name(), time.Now().UTC().Format(time.RFC3339Nano))
			bothReady <- struct{}{}
			if bare {
				for range 2 {
					testwait.Receive(t, "both join rigs to finish setup before either tested join", bothReady)
				}
				return
			}
			testwait.Receive(t, "join/bare to enter its old bare cleanup receive", bareEntered)
			deadline, bounded := t.Deadline()
			if !bounded || time.Until(deadline) <= 90*time.Second {
				t.Fatalf("CONTROL UNKNOWN: join/repaired deadline=%v bounded=%t leaves %s, require more than 90s", deadline, bounded, time.Until(deadline))
			}
			fmt.Fprintf(os.Stderr, "CONTROL scope-repaired-body-ready instance=%s timeout=%s deadline=%s left=%s at=%s\n", t.Name(), flag.Lookup("test.timeout").Value.String(), deadline.UTC().Format(time.RFC3339Nano), time.Until(deadline), time.Now().UTC().Format(time.RFC3339Nano))
		})
	}
}
