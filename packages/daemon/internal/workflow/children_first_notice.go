package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const ChildrenFirstNoticeKind = record.NoticeKind("children-first")

func ChildCycleReason(child, ancestor string) string {
	return fmt.Sprintf("%s is blocked_by %s, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off", child, ancestor)
}

func childCycleSentences(open []record.OpenChild) string {
	var sentences strings.Builder
	for _, child := range open {
		if child.Cycle != "" {
			sentences.WriteString(" " + ChildCycleReason(child.Key, child.Cycle) + ".")
		}
	}
	return sentences.String()
}

func ChildrenFirstNotice(wait record.ChildWait) record.Notice {
	reason := fmt.Sprintf("%[1]s starts no phase of its own while Dispatch shows an open child under it: %[2]s. "+
		"Each one must run until it leaves the workflow, closed, moved to icebox, or moved out from under %[1]s to an issue outside its tree or to no parent; %[1]s starts its own first phase when the last of them has. "+
		coreworkflow.StartChildWords+" %[3]s "+
		"A child already queued or started, a held one included, stays under %[1]s, because this wait ends when that child leaves the workflow. "+
		"Move out from under %[1]s, to no parent, only a child you manage that has neither been queued nor started and should not run now, and never under another issue of this tree: an open child holds every phase start of the issue it stands under.",
		wait.Parent, openChildNames(wait.Open), childrenLeave)
	return record.Notice{Kind: ChildrenFirstNoticeKind, Role: claim.RoleArchitect, Reason: reason + childCycleSentences(wait.Open)}
}
