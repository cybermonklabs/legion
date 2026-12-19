package projectaccess

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders: each holds the probe in its box field, and its
// twins have the same shape with the probe as a string there (redacttest.PrintTest). Dispatch's
// refusal code is dispatchread's holder (dispatchread.RefusalCode).
func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	type personAnswerTwin = struct {
		MemberKind   string    `json:"member_kind"`
		Held         *bool     `json:"held"`
		AsOf         time.Time `json:"as_of"`
		NotHeldUntil time.Time `json:"not_held_until"`
	}
	type cachedPersonTwin = struct {
		kind  string
		held  *bool
		asOf  time.Time
		until time.Time
		at    time.Time
	}
	type cachedPersonExported = struct {
		Kind  string
		Held  *bool
		AsOf  time.Time
		Until time.Time
		At    time.Time
	}
	person := cachedPerson{kind: redact.NewRemoteText(redacttest.Words)}
	for _, h := range []redacttest.Holder{
		{
			Name: "projectaccess.Client.readPerson.answer",
			Kind: "fields",
			Boxed: struct {
				MemberKind   redact.RemoteText `json:"member_kind"`
				Held         *bool             `json:"held"`
				AsOf         time.Time         `json:"as_of"`
				NotHeldUntil time.Time         `json:"not_held_until"`
			}{MemberKind: redact.NewRemoteText(redacttest.Words)},
			Same:     personAnswerTwin{MemberKind: redacttest.Words},
			Exported: personAnswerTwin{MemberKind: redacttest.Words},
		},
		{
			Name:     "projectaccess.cachedPerson",
			Kind:     "struct",
			Boxed:    person,
			Same:     cachedPersonTwin{kind: redacttest.Words},
			Exported: cachedPersonExported{Kind: redacttest.Words},
		},
		// These hold a person's answer only in a map, behind a pointer or beside a channel below
		// their top level, so each row prints one through a pointer and uses the pointer kind's own
		// twins.
		{Name: "projectaccess.personFlight", Kind: "pointer", Boxed: &personFlight{answer: person}},
		{Name: "projectaccess.keeping", Kind: "pointer", Boxed: &keeping{unkeptHeld: map[string]cachedPerson{"person-1": person}}},
		{Name: "projectaccess.Client", Kind: "pointer", Boxed: &Client{Commit: "0123456789abcdef0123456789abcdef01234567"}},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
