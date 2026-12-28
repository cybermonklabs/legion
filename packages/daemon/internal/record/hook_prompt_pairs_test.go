package record

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAHookPromptOfAMoveOfAnyOrderIsWritten(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for _, prompt := range []HookPrompt{
		{Hook: "work-back", Role: claim.RoleTester, From: phase.Testing, To: phase.Reviewing, Count: 1,
			Counts: map[string]int{"testing-reviewing": 1}, PullRequest: "sjawhar/legion#42", Prompt: "Say what is in your way."},
		{Hook: "work-back", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1,
			Counts: map[string]int{"reviewing-implementing": 1}, Prompt: "Say what is in your way."},
	} {
		row, err := NewOutboxRow("LEGION-208", prompt, now)
		if err != nil {
			t.Fatalf("NewOutboxRow(%s to %s): %v", prompt.From, prompt.To, err)
		}
		decoded, err := DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("DecodeOutboxPayload(%s to %s): %v", prompt.From, prompt.To, err)
		}
		if !reflect.DeepEqual(decoded, prompt) {
			t.Fatalf("the row of a hook prompt of %s to %s decodes to %#v, want %#v", prompt.From, prompt.To, decoded, prompt)
		}
		pair := phase.Pair(prompt.From, prompt.To)
		if message := decoded.(HookPrompt).Message("LEGION-208"); !strings.Contains(message, "Counts by move: "+pair+"=1.") {
			t.Fatalf("the message of a hook prompt of %s lists no count of it:\n%s", pair, message)
		}
	}
}
