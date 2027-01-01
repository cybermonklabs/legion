package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestADirectLetterWhoseOriginNamesNoSessionHidesItsReplacement(t *testing.T) {
	t.Parallel()
	const replaced = "ses_hidden_replaced"
	item := listenerCopy("letter-no-session", "ses_letter_sender", "not quoted")
	item.Topic = contracts.LegacyAgentSubject(replaced)
	letter, _ := (endedOriginCopy{path: originCopyHandover, replaced: replaced,
		origin: "notifications.team.audience", addressed: "notifications.team.audience", item: item, refusal: errors.New("too large")}).deadLetter(time.Now())
	if strings.Contains(letter.Payload, replaced) || strings.Contains(letter.PayloadSummary, replaced) {
		t.Fatalf("letter revealed the replaced session: %+v", letter)
	}
	if !strings.Contains(letter.Payload, "a session") || !strings.Contains(letter.Payload, "may have received") {
		t.Fatalf("letter omitted the unnamed recipient's possible receipt: %s", letter.Payload)
	}
}

func TestALetterNamesALongSessionAlikeInBothSentences(t *testing.T) {
	t.Parallel()
	name, shown := strings.Repeat("s", 3000), strings.Repeat("s", 1024)
	item := listenerCopy("letter-long-session", "ses_letter_sender", "not quoted")
	item.Topic = contracts.LegacyAgentSubject(name)
	letter, _ := (endedOriginCopy{path: originCopyHandover, replaced: "ses_letter_successor",
		origin: item.Topic, addressed: item.Topic, item: item, refusal: errors.New("too large")}).deadLetter(time.Now())
	if !strings.Contains(letter.Payload, "a message to session "+shown+" that") || !strings.Contains(letter.Payload, "Session "+shown+", or a session") {
		t.Fatalf("the letter's two sentences do not name the same session: %s", letter.Payload)
	}
}

func TestADeadLetterThatReaches16KiBIsRefusedAndTheLongestSessionsIsNot(t *testing.T) {
	t.Parallel()
	const role = "letter-limit"
	for _, row := range []struct {
		name, sender string
		refused      bool
	}{
		{"the longest session id", strings.Repeat("s", native.NativeSessionIDMaxBytes), false},
		{"a sender that JSON writes in 18,000 bytes", strings.Repeat("&", 3000), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			item := listenerCopy(role, row.sender, "a message")
			item.DedupeKey = bus.PublishDedupePrefix + strings.Repeat("k", 3000)
			kept, _ := keptRoleDeadLetter(role, bus.StoredMessage{Sequence: 9, Time: now}, item, now, rolenotice.Drop{Reason: rolenotice.Expired})
			item.Topic = contracts.LegacyAgentSubject(strings.Repeat("s", 3000))
			direct, _ := (endedOriginCopy{path: originCopyHandover, replaced: "ses_letter_successor",
				origin: item.Topic, addressed: item.Topic, item: item, refusal: errors.New("too large")}).deadLetter(now)
			for path, letter := range map[string]contracts.Envelope{"a kept message": kept, "a hand-over": direct} {
				if refusal := deadLetterRefusal(row.sender, letter); (refusal != nil) != row.refused {
					t.Errorf("the letter of %s: refused %v, want refused %t", path, refusal, row.refused)
				}
			}
		})
	}
}
