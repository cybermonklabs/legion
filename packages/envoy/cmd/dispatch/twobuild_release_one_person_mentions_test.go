//go:build twobuild_release_one

// The row of the people named on a moved post (c-rollout step 19c): each build records who a post
// names in item_person_mentions, the base by its message's id and release 1 by its comment's, and
// a moved post's rows reach its comment, by the copy for what the base wrote before release 1's
// migrations and by the mirror for what it writes after them.

package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// releaseOneNamedPerson is the full member each post of the row names.
const releaseOneNamedPerson = "pia@example.com"

// releaseOneNamedOn is every row of item_person_mentions whose column is post, each as
// "<login> <writer>".
func releaseOneNamedOn(t *testing.T, database *store.Store, column, post string) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the people named by the "+column+" "+post,
		`select login || ' ' || writer::text from item_person_mentions where `+column+` = $1::uuid order by login`, post)
}

// TestAMovedPostsPersonMentionsAreCarriedToItsComment: the base writes an issue message that names
// a person, which it records on the message's id; this tree's migrate step runs beside it, and the
// copy names the person on the comment of the same id, with the same writer. The base then writes
// another such message, which the mirror names on its comment in the base's transaction. A post
// release 1 writes names the person on its comment alone.
//
// Production change that fails it: a migration or a copy that leaves the message_id rows where
// they are (person_mentions_carry_dropped.patch drops the copy's step and the mirror's trigger):
// neither post the base wrote names the person on its comment, so release 1, which reads the
// comment_id rows, loses who the moved post names once the message side goes.
func TestAMovedPostsPersonMentionsAreCarriedToItsComment(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	releaseOneExec(t, roll.database, "write the person the posts name",
		`insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, releaseOneNamedPerson)
	naming := func(what string) string {
		return what + ", for [@Pia](dispatch://person/" + releaseOneNamedPerson + ")."
	}
	base := roll.startBase(t)
	issue := roll.makeIssue(t, base, "RPN")
	before := releaseOneIssueMessage(t, base, issue, naming("A base message before the migrations"), "", nil)
	want := releaseOneNamedOn(t, roll.database, "message_id", before)
	if len(want) != 1 {
		t.Fatalf("the base names %v on its message %s, want %s alone", want, before, releaseOneNamedPerson)
	}

	head := roll.startHead(t)
	if got := releaseOneNamedOn(t, roll.database, "comment_id", before); !slices.Equal(got, want) {
		t.Errorf("after the migrate step's copy the comment of %s names %v, want its message's %v", before, got, want)
	}

	after := releaseOneIssueMessage(t, base, issue, naming("A base message after the migrations"), "", nil)
	if written := releaseOneNamedOn(t, roll.database, "message_id", after); len(written) != 1 {
		t.Errorf("the base names %v on its message %s after the migrations, want %s alone", written, after, releaseOneNamedPerson)
	} else if got := releaseOneNamedOn(t, roll.database, "comment_id", after); !slices.Equal(got, written) {
		t.Errorf("the comment of the base's message %s written after the migrations names %v, want its message's %v", after, got, written)
	}

	posted := releaseOneIssueMessage(t, head, issue, naming("A release-1 post"), "", nil)
	if got := releaseOneNamedOn(t, roll.database, "comment_id", posted); len(got) != 1 {
		t.Errorf("release 1 names %v on its post %s by the comment's id, want %s alone", got, posted, releaseOneNamedPerson)
	}
	if got := releaseOneNamedOn(t, roll.database, "message_id", posted); len(got) != 0 {
		t.Errorf("release 1's post %s names %v by a message's id, want none: it records the comment kind", posted, got)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
