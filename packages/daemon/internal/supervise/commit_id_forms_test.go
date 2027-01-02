package supervise

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

func cifsMalformed() []string {
	return []string{
		strings.Repeat("e", 39), strings.Repeat("e", 41), strings.Repeat("e", 63), strings.Repeat("e", 65),
		strings.Repeat("E", 40), strings.Repeat("E", 64), strings.Repeat("g", 64), strings.Repeat("e", 64) + "\n",
	}
}

func cifsRecorded(head string) string {
	return "\n\n" + reviewround.LaunchHeadLabel + ": " + head + "."
}

// A task to a tester launched at a recorded review head names that head whole, before the round's
// sentence, at either width; the round's last reviewed commit is split off whole at either width.
func TestCommitIDFormsDeliveryNamesTheWholeReviewLaunchHead(t *testing.T) {
	t.Parallel()
	const body = "Continue. Phase: testing."
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			launched, reviewed := strings.Repeat("a", width), strings.Repeat("b", width)
			tester := Claim{Role: claim.RoleTester, Issue: "LEGION-208", Session: "ses-test", ReviewLaunchHead: launched}
			task := body + reviewround.RoundSentence(reviewed)
			got, _ := Delivery{ID: "outbox:1", Task: task}.message(tester, false)
			if want := body + cifsRecorded(launched) + reviewround.RoundSentence(reviewed); got != want {
				t.Errorf("the tester is sent %q, want %q", got, want)
			}
			got, _ = Delivery{ID: relaunchTaskID(), Task: "the record"}.message(tester, false)
			if want := "the record" + cifsRecorded(launched); got != want {
				t.Errorf("the tester's relaunch record is sent %q, want %q", got, want)
			}
			// An all-zero head is a whole id of its width: it is named as any other head is.
			zero := Claim{Role: claim.RoleTester, Issue: "LEGION-208", ReviewLaunchHead: strings.Repeat("0", width)}
			if got, _ := (Delivery{ID: "outbox:2", Task: body}).message(zero, false); got != body+cifsRecorded(strings.Repeat("0", width)) {
				t.Errorf("the tester at the all-zero %d-digit head is sent %q", width, got)
			}
		})
	}
}

func TestCommitIDFormsDeliveryNamesNoMalformedReviewLaunchHead(t *testing.T) {
	t.Parallel()
	const body = "Continue. Phase: testing."
	for _, bad := range cifsMalformed() {
		tester := Claim{Role: claim.RoleTester, Issue: "LEGION-208", ReviewLaunchHead: bad}
		if got, _ := (Delivery{ID: "outbox:1", Task: body}).message(tester, false); got != body {
			t.Errorf("the tester launched at %q is sent %q, want the task alone", bad, got)
		}
		reviewer := Claim{Role: claim.RoleReviewer, Issue: "LEGION-208", ReviewLaunchHead: bad}
		if got := reviewer.ReviewContract(false); got != reviewround.Contract("", false) {
			t.Errorf("the reviewer launched at %q is sent the contract %q, want the contract for no recorded head", bad, got)
		}
	}
	// A malformed last reviewed commit is not split off: the head follows the whole task.
	launched := strings.Repeat("a", 64)
	tester := Claim{Role: claim.RoleTester, Issue: "LEGION-208", ReviewLaunchHead: launched}
	for _, bad := range cifsMalformed() {
		task := body + reviewround.RoundSentence(bad)
		if got, _ := (Delivery{ID: "outbox:2", Task: task}).message(tester, false); got != task+cifsRecorded(launched) {
			t.Errorf("a round naming %q is sent %q, want the whole task, then the head", bad, got)
		}
	}
}

func TestCommitIDFormsReviewContractNamesTheWholeHead(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		head := strings.Repeat("c", width)
		reviewer := Claim{Role: claim.RoleReviewer, Issue: "LEGION-208", ReviewLaunchHead: head}
		got := reviewer.ReviewContract(false)
		if want := reviewround.Contract(head, false) + cifsRecorded(head); got != want || !strings.Contains(got, "its `head` `"+head+"`. ") {
			t.Errorf("the %d-digit reviewer contract = %q, want %q", width, got, want)
		}
	}
}
