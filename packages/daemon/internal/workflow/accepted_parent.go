package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A child must wait beneath an accepted ancestor: otherwise the ancestor could
// merge a head that does not include the child's work.
func ChildUnderAcceptedParentNotice(child, ancestor string) record.Notice {
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"%[1]s is beneath %[2]s, whose head the last step of its task passed and the daemon has already accepted, so %[1]s is recorded at admitted and nothing starts it while %[2]s stands in retro or merging.",
		child, ancestor)}
}
