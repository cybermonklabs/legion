package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
