package intake

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// A read that finds a pull request open on an issue's branch carries the base the list answer
// names, as the webhook's opened would: the reads of the merge state follow the head on that base
// (daemon's followOnBase) before any of them has answered, and a record with no base would leave
// a head whose read fails unread.
func TestAnOpenedReadCarriesTheBaseTheListAnswerNames(t *testing.T) {
	t.Parallel()
	var pull githubrest.PullRequest
	pull.Number, pull.Head.SHA, pull.Base.Ref = 42, "head", "main"
	fact := OpenedOn("sjawhar/legion", "legion/LEGION-208", pull)
	if fact.Base != "main" {
		t.Fatalf("the opened read carries base %q, want main", fact.Base)
	}
	if fact.Draft == nil || *fact.Draft {
		t.Fatalf("ready read carries draft %v, want false", fact.Draft)
	}
	pull.Draft = true
	draft := OpenedOn("sjawhar/legion", "legion/LEGION-208", pull)
	if draft.Draft == nil || !*draft.Draft {
		t.Fatalf("draft read carries draft %v, want true", draft.Draft)
	}
}
