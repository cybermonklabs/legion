package classify

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func cifcMalformed(head string) []string {
	return []string{
		strings.Repeat(head[:1], 104-len(head)), head[:len(head)-1], head + head[:1], strings.ToUpper(head), "",
	}
}

// An approval of the whole head stands at either width; an approval of the head in part, in another
// width or in upper case does not, and is set aside.
func TestCommitIDFormsApprovalStandsOnlyAtTheWholeHead(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head := strings.Repeat("a", width)
			pr := record.PullRequest{HeadSHA: head}
			if !ApprovalStands(pr, head) || ApprovalSetAside(pr, head) {
				t.Errorf("an approval of the %d-digit head stands %t and is set aside %t; want it to stand", width, ApprovalStands(pr, head), ApprovalSetAside(pr, head))
			}
			for _, reviewed := range cifcMalformed(head) {
				if ApprovalStands(pr, reviewed) || ApprovalSetAside(pr, reviewed) != (reviewed != "") {
					t.Errorf("an approval of %q at the head %s stands %t and is set aside %t; want it set aside", reviewed, head,
						ApprovalStands(pr, reviewed), ApprovalSetAside(pr, reviewed))
				}
			}
		})
	}
}

// A branch deletion is a push to the all-zero commit of either width; it is no code on its way, so an
// approval of the head stands. A push to any other commit after the head is code on its way.
func TestCommitIDFormsADeletionPushOfEitherWidthIsNoCodeOnItsWay(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head := strings.Repeat("a", width)
			deleted := record.PullRequest{HeadSHA: head, Pushes: []record.ClassifiedPush{{Before: head, SHA: strings.Repeat("0", width)}}}
			if CodeOnItsWay(deleted) || !ApprovalStands(deleted, head) {
				t.Errorf("a %d-digit head with a deletion push: code on its way %t, approval stands %t; want no code and the approval standing",
					width, CodeOnItsWay(deleted), ApprovalStands(deleted, head))
			}
			for _, next := range []string{strings.Repeat("b", width), strings.Repeat("0", width-1), strings.Repeat("0", width+1), strings.Repeat("0", width-1) + "1"} {
				pushed := record.PullRequest{HeadSHA: head, Pushes: []record.ClassifiedPush{{Before: head, SHA: next}}}
				if !CodeOnItsWay(pushed) || ApprovalStands(pushed, head) {
					t.Errorf("a %d-digit head with a push to %q: code on its way %t, approval stands %t; want code on its way",
						width, next, CodeOnItsWay(pushed), ApprovalStands(pushed, head))
				}
			}
		})
	}
}
