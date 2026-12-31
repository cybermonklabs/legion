package workflow

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
		"Each child must leave the workflow or be moved outside this tree or to no parent in Dispatch by an authorized person or the project controller. "+
		"%[1]s starts its own first phase when no open child remains under it. "+
		coreworkflow.StartChildWords+" %[3]s "+
		"A child already queued or started, a held one included, stays under %[1]s, because this wait ends when that child leaves the workflow. "+
		"If a child you manage has not been queued or started and should not run now, leave it in place. "+
		"Ask an authorized person or the project controller to remove its parent in Dispatch. "+
		"Do not move the child yourself or put it under another issue in this tree. An open child holds every phase start of the issue it stands under.",
		wait.Parent, openChildNames(wait.Open), childrenLeave)
	return record.Notice{Kind: ChildrenFirstNoticeKind, Role: claim.RoleArchitect, Reason: reason + childCycleSentences(wait.Open)}
}
