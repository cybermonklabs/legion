package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ChildrenFirstNoticeKind is the kind of the notice below, and the one kind that says a parent's
// own work waits for the work under it.
const ChildrenFirstNoticeKind = record.NoticeKind("children-first")

// ChildCycleReason is what the daemon says of a cycle the children-first judgement found
// (record.ChildWait's Cycle): an open child held by a Dispatch blocked_by link that names an
// issue above it on its own parent chain, so the child waits for an issue that is waiting for
// the child. It is one fixed sentence rather than one built per case, so that a person reading
// two notices reads one rule and a test can hold the daemon to it word for word.
//
// The daemon names it and acts no further. Taking the link off decides what the work depends on,
// which is a person's decision; dropping a Dispatch link of its own accord would lose a fact
// nobody asked it to lose.
func ChildCycleReason(child, ancestor string) string {
	return fmt.Sprintf("%s is blocked_by %s, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off", child, ancestor)
}

// childCycleSentences is ChildCycleReason's sentence for each of open whose own blocked_by link
// names an issue above it (record.OpenChild.Cycle), in order, each led by a space and ended by a
// full stop, as the children-first and the awaiting_children notices append them; "" for none.
func childCycleSentences(open []record.OpenChild) string {
	var sentences strings.Builder
	for _, child := range open {
		if child.Cycle != "" {
			sentences.WriteString(" " + ChildCycleReason(child.Key, child.Cycle) + ".")
		}
	}
	return sentences.String()
}

// ChildrenFirstNotice is sent once per issue and tree run. A new child in the same
// wait does not repeat it, but re-admission or a handover to a new tree can.
// The notice does not suggest moving a child to a different parent: that parent's
// own next phase could then be held by the same child.
func ChildrenFirstNotice(wait record.ChildWait) record.Notice {
	reason := fmt.Sprintf("%[1]s starts no phase of its own while Dispatch shows an open child under it: %[2]s. "+
		"%[1]s starts its own first phase when no child under it is open. %[3]s",
		wait.Parent, openChildNames(wait.Open), childrenLeave)
	return record.Notice{Kind: ChildrenFirstNoticeKind, Role: claim.RoleArchitect, Reason: reason + childCycleSentences(wait.Open)}
}
