package record

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// One key name has a different type in different message kinds: a hook prompt's pullRequest is the
// text owner/repo#n, a merge forward's is a number. A raise reads only its own kind's keys, so a
// hook prompt on an issue with a pull request is raised, and a merge forward keeps its number.
func TestARaiseReadsOnlyTheKeysOfItsKind(t *testing.T) {
	t.Parallel()
	hook, err := json.Marshal(HookPrompt{Hook: "review", Role: claim.RoleReviewer, PullRequest: "acme/widgets#86", Prompt: "Read the round."})
	if err != nil {
		t.Fatal(err)
	}
	got, err := raises.IdentityOf(string(OutboxKindHookPrompt), hook)
	if err != nil {
		t.Fatalf("the identity of a hook prompt whose pull request is %q: %v", "acme/widgets#86", err)
	}
	if got.Role != string(claim.RoleReviewer) || got.Refs.PullRequest != 0 {
		t.Fatalf("the hook prompt's identity is %+v, want role reviewer and no merge-forward number", got)
	}

	forward := []byte(`{"step":"ask","role":"implementer","repo":"acme/widgets","pullRequest":86,"head":"1111111111111111111111111111111111111111","base":"main"}`)
	got, err = raises.IdentityOf(string(OutboxKindMergeForward), forward)
	if err != nil {
		t.Fatalf("the identity of a merge forward: %v", err)
	}
	if got.SubKind != "ask" || got.Refs.PullRequest != 86 || got.Refs.Repo != "acme/widgets" || got.Refs.Head != "1111111111111111111111111111111111111111" {
		t.Fatalf("the merge forward's identity is %+v, want step ask of acme/widgets#86 at its head", got)
	}

	// Control: a merge forward's own key keeps its type, so a text number there is refused.
	if _, err := raises.IdentityOf(string(OutboxKindMergeForward), []byte(`{"step":"ask","pullRequest":"acme/widgets#86"}`)); err == nil {
		t.Fatal("a merge forward whose pullRequest is text was read without an error; want its number refused")
	}
}
