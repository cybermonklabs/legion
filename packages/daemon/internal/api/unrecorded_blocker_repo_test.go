package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A todo child on a served repository (acme/widgets) under a backlog parent on the unread
// zeta/tools is not recorded by its release: the daemon records a child only under a recorded
// parent, and the parent is neither recorded nor todo. The architect is told in exactly one notice,
// a child-release-stalled notice of stall unrecorded-blocker, whose blocker is the parent and its
// status backlog, and whose repo is the one that is unread: the child's own where that is unread
// (enterOnUnreadRepository), and otherwise the first unread repository on its unrecorded parent
// chain, counted up from its parent, which here is the parent's zeta/tools and not the child's own
// acme/widgets.
func TestAChildOnAServedRepositoryUnderAnUnreadParentIsToldWithTheParentsRepository(t *testing.T) {
	const parent, child = "LEGION-230", "LEGION-231"
	u := newUnreadRelease(t,
		on(parent, "zeta/tools", "backlog", unreadRoot, 1), on(child, "acme/widgets", "todo", parent, 2))
	u.release(t, child)
	want := []string{stalledFact(texts.StallUnrecordedBlocker, child, parent, "", parent, "backlog", "zeta/tools", 0)}
	if notices := u.notices(t); !slices.Equal(notices, want) {
		t.Fatalf("notices to %s's architect = %q, want %q: one unrecorded-blocker stall for %s, naming its parent %s in backlog and zeta/tools, the repository that is unread",
			unreadRoot, notices, want, child, parent)
	}
}
