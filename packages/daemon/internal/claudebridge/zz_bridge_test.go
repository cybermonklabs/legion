package claudebridge

import "testing"

func zzHeard(ch <-chan InboxAnswer) string {
	select {
	case a := <-ch:
		if a.OK {
			return "taken"
		}
		if a.Code != "" {
			return a.Code
		}
		return "not taken"
	default:
		return "no answer"
	}
}

func zzEnd(b *bridge) {
	in := b.native.uuid
	identityStart(b, in)
	identityEcho(b, in)
	identityOwnResult(b, in)
}

// 1: the later copy (repeats A) is read before the delayed first line (inputUuid A).
func TestZZFirstLineReadAfterItsLaterCopy(t *testing.T) {
	for _, row := range []struct {
		name  string
		first bool
		ran   bool
	}{{"CONTROL the first line comes first", true, false}, {"the copy comes first and waits", false, false}, {"the copy comes first and has run", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			b := identityBridge()
			var running string
			if !row.ran {
				running, _ = identitySend(b, "running")
				identityStart(b, running)
			}
			before := len(b.toClaude.pending)
			if row.first {
				identityStable(b, "person", recordedInput)
				identityRepeat(b, recordedInput)
			} else {
				identityRepeat(b, recordedInput)
				if row.ran {
					zzEnd(b)
				}
				t.Logf("the first line is answered: %s", zzHeard(identityStable(b, "person", recordedInput)))
			}
			if !row.ran {
				identityEcho(b, running)
				identityOwnResult(b, running)
			}
			for range 3 {
				if b.native.uuid != "" {
					zzEnd(b)
				}
			}
			if got := len(b.toClaude.pending) - before; got != 1 {
				t.Fatalf("Claude Code got the message %d times, want once", got)
			}
		})
	}
}

// 2: a copy is echoed before Claude Code queues it, then a Stop cancels it before it starts.
func TestZZEarlyEchoOfACopyThenADrop(t *testing.T) {
	for _, queued := range []bool{true, false} {
		t.Run(map[bool]string{true: "CONTROL queued before the echo", false: "echoed before it is queued"}[queued], func(t *testing.T) {
			b := identityBridge()
			identityStable(b, "person", recordedInput)
			identityCancelled(b)
			later := identityRepeat(b, recordedInput)
			in := b.native.uuid
			if queued {
				identityRow(b, in, "queued")
				identityEcho(b, in)
			} else {
				identityEcho(b, in)
				identityRow(b, in, "queued")
			}
			said := zzHeard(later)
			identityCancelled(b)
			again := identityRepeat(b, recordedInput)
			t.Logf("the copy: %s, then after the drop %s; the next copy: %s, turn %q", said, zzHeard(later), zzHeard(again), b.turn)
			if b.native.uuid == "" {
				t.Fatal("Claude Code dropped every copy, and the next one does not go to it")
			}
		})
	}
}

// 3: echoed before it starts, started, an unnamed error result, and only then "completed".
func TestZZLateCompletionAfterAnUnnamedErrorResult(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "CONTROL completed before the result", true: "completed after the result"}[late], func(t *testing.T) {
			b := identityBridge()
			answer := identityStable(b, "person", recordedInput)
			identityRow(b, recordedInput, "queued")
			identityEcho(b, recordedInput)
			identityRow(b, recordedInput, "started")
			result := func() {
				b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
			}
			if late {
				result()
				identityRow(b, recordedInput, "completed")
			} else {
				identityRow(b, recordedInput, "completed")
				result()
			}
			if got := zzHeard(answer); got != "taken" {
				again := identityRepeat(b, recordedInput)
				t.Fatalf("the first line: %s; a later copy: %s; open past its step: %d", got, zzHeard(again), len(b.unsettled))
			}
		})
	}
}
