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
		origin: "notifications.team.audience", item: item, refusal: errors.New("too large")}).deadLetter(time.Now())
	if strings.Contains(letter.Payload, replaced) || strings.Contains(letter.PayloadSummary, replaced) {
		t.Fatalf("letter revealed the replaced session: %+v", letter)
	}
	if !strings.Contains(letter.Payload, "a session") || !strings.Contains(letter.Payload, "may have received") {
		t.Fatalf("letter omitted the unnamed recipient's possible receipt: %s", letter.Payload)
	}
}
