package documentkit

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func requireBoundRefusal(t *testing.T, what string, err error, words ...string) {
	t.Helper()
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code != apicode.InvalidArtifact {
		t.Fatalf("%s: %v, want a refusal %s", what, err, apicode.InvalidArtifact.Name())
	}
	for _, word := range words {
		if !strings.Contains(refusal.Message, word) {
			t.Errorf("%s: %q, want it to say %q", what, refusal.Message, word)
		}
	}
}

func TestANewArtifactKeyHasAtMost512Bytes(t *testing.T) {
	t.Parallel()
	issue := "CORE-1"
	for _, target := range []core.ArtifactTarget{
		{IssueKey: &issue, Project: "CORE"},
		{Project: "CORE"},
		{Session: "session-0123456789abcdef"},
	} {
		slug := strings.Repeat("a", 512-len(target.RefPrefix()+"/"))
		if err := NewArtifactKeyRefusal(target, slug); err != nil {
			t.Errorf("a key of 512 bytes under %s: %v, want none", target.RefPrefix(), err)
		}
		requireBoundRefusal(t, "a key of 513 bytes under "+target.RefPrefix(), NewArtifactKeyRefusal(target, slug+"a"), "is 513 bytes", "past the 512 bytes")
	}
}

func TestANewArtifactNameHasAtMost2692Bytes(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("a", 2692)
	if err := NewArtifactNameRefusal(name); err != nil {
		t.Errorf("a name of 2692 bytes: %v, want none", err)
	}
	requireBoundRefusal(t, "a name of 2693 bytes", NewArtifactNameRefusal(name+"a"), "is 2693 bytes", "past the 2692 bytes")
}
