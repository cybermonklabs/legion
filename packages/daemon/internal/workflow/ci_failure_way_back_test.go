package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// unstrippedKeys is each key of payload, a role message's JSON, beside its role and its body that
// block, a way back, takes off no queued role message (`- '<key>'`), in order.
func unstrippedKeys(t *testing.T, payload []byte, block string) []string {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil {
		t.Fatalf("decode the role message %s: %v", payload, err)
	}
	var left []string
	for key := range keys {
		if key != "role" && key != "body" && !strings.Contains(block, "- '"+key+"'") {
			left = append(left, key)
		}
	}
	slices.Sort(left)
	return left
}

// The implementer's message of a failed CI job (ciFailureMessage) is a role message that carries,
// beside its role and its body, the pull request, the head, the check and the job's case. The
// release before the fix beside steps decodes a role message strictly, so a rollback to it runs the
// way back of 20261210194455_fix_beside_steps (migrations.WayBack), which takes those keys off
// each queued role message; the store's TestTheFixBesideStepsWayBackLeavesRoleMessagesTheReleaseBeforeDecodes
// holds the strip to a message of that shape. This holds the message the workflow writes to the
// strip: each key of its payload beside its role and its body is one the way back takes off, so a
// key added to the message and left out of the way back fails here. The control, kept: the same
// way back with ci_case's strip taken out leaves exactly that key on the message.
func TestTheWayBackStripsEveryKeyOfTheCIFailureMessage(t *testing.T) {
	t.Parallel()
	block, err := migrations.WayBack(migrations.FixBesideSteps)
	if err != nil {
		t.Fatalf("read the way back of the fix beside steps: %v", err)
	}
	message := ciFailureMessage("legion.sjawhar-legion.LEGION-208.implementer", 42, record.HeldCheckState{Check: "k3",
		Head: "1111111111111111111111111111111111111111", State: "no", Reason: "fail", CICase: "failure"})
	payload, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("encode the message: %v", err)
	}
	for _, key := range []string{"pull_request", "head", "check", "ci_case"} {
		if !strings.Contains(string(payload), `"`+key+`":`) {
			t.Fatalf("the message %s carries no %s, so a way back that left it on would pass", payload, key)
		}
	}
	if left := unstrippedKeys(t, payload, block); len(left) != 0 {
		t.Fatalf("the way back leaves %v on the message %s, which the release before refuses:\n%s", left, payload, block)
	}

	t.Run("control: a way back without ci_case's strip leaves that key", func(t *testing.T) {
		without := strings.ReplaceAll(block, "- 'ci_case'", "")
		if without == block {
			t.Fatalf("the way back holds no strip of ci_case to take out:\n%s", block)
		}
		if left := unstrippedKeys(t, payload, without); !slices.Equal(left, []string{"ci_case"}) {
			t.Fatalf("the keys left by the way back without ci_case's strip = %v, want [ci_case]", left)
		}
	})
}
