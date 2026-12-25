package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const ChildrenFirstNoticeKind = record.NoticeKind("children-first")

func ChildrenFirstNotice(wait record.ChildWait) record.Notice {
	reason := fmt.Sprintf("%[1]s starts no phase of its own while Dispatch shows an open child under it: %[2]s. "+
		"Each one must be released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %[1]s to an issue outside its tree or to no parent; %[1]s starts its own first phase when the last of them has. "+
		"%[3]s "+
		"A released child, a held one included, stays under %[1]s, because this wait ends when that child leaves the workflow. "+
		"Move out from under %[1]s, to no parent, only a child you have not released and that should not run now, and never under another issue of this tree: an open child holds every phase start of the issue it stands under.",
		wait.Parent, openChildNames(wait.Open), childrenLeave)
	return record.Notice{Kind: ChildrenFirstNoticeKind, Role: claim.RoleArchitect, Reason: reason}
}
