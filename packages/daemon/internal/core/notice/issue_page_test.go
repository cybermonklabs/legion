package notice_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

// These rows use the keep, lag and grain of Cores/Notice/Cases.lean. They check the issue-page
// write, the single alert, and whether the core still holds the notice. The control rows also
// check delivery to a running recipient and that a held notice does not move before its bound.

// These rows expect the issue-page route rather than a publish to the controller or an outage write.
var issuePageRows = []row{
	caseRowHeld("a raise to a suspended role with the controller running goes onto the issue page",
		[]notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRowHeld("a raise to a role with no holder and no controller goes onto the issue page",
		[]notice.Event{role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRowHeld("a raise to a suspended role with no controller goes onto the issue page and the core holds nothing",
		[]notice.Event{role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRowHeld("held at 1, the bound at 15 moves it onto the issue page and the core holds nothing",
		then(answered, tick(15)), onIssuePage("1"), nil),
	caseRowHeld("a refusal of the mode at 1 moves it onto the issue page",
		then(delivered, result("1", 1, refused(notice.RefusedMode), 1)), onIssuePage("1"), nil),
	caseRowHeld("a notice addressed to the controller with no controller goes onto the issue page",
		[]notice.Event{raise("1", ctl, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRowHeld("a notice addressed to the controller, held at 1, goes onto the issue page at its bound at 15",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(15)}, onIssuePage("1"), nil),
	caseRowHeld("the answer that comes after the bound moves it onto the issue page",
		then(delivered, tick(15), result("1", 1, kept, 16)), onIssuePage("1"), nil),
	caseRowHeld("the answer that comes after its recipient stopped taking it moves it onto the issue page",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1), result("1", 1, kept, 2)),
		onIssuePage("1"), nil),
	caseRow("a later notice to the same recipient goes onto the issue page at its own bound",
		then(delivered, raise("2", r1, notice.Plain, 1), result("1", 1, kept, 1), result("2", 1, kept, 2), tick(15), tick(16)),
		onIssuePage("2")),
	{name: "a keep and a lag of 0: the answer moves it onto the issue page", limits: notice.Limits{Grain: 1},
		events: then(delivered, result("1", 1, kept, 0)), want: lastOnly(then(delivered, result("1", 1, kept, 0)), onIssuePage("1")),
		checkHeld: true},
	caseRowHeld("a refused message at the controller moves it onto the issue page",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)}, onIssuePage("1"), nil),
	caseRowHeld("a failed publish at the bound moves it onto the issue page instead of going again",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 2), result("1", 3, failed, 15)), onIssuePage("1"), nil),
	caseRowHeld("a recipient suspended while the notice waits sends it onto the issue page",
		then(answered, notice.HolderEvent(r1, held(notice.Suspended), 2)), onIssuePage("1"), nil),
	caseRowHeld("a controller that stops while a notice addressed to it waits sends it onto the issue page",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), notice.HolderEvent(ctl, held(notice.HolderNone), 2)},
		onIssuePage("1"), nil),
}

var issuePageControls = []row{
	caseRowHeld("control: a running recipient takes the delivery", delivered, effects(deliver("1", "1", 1)), []string{"1"}),
	caseRowHeld("control: an upgrade notice its recipient cannot take is written on the issue",
		[]notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 0)}, onIssuePage("1"), nil),
	caseRow("control: a notice addressed to a running controller is published to it",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRowHeld("control: held at 1, nothing moves before the bound", then(answered, tick(14)), nil, []string{"1"}),
}

func runIssuePageRows(t *testing.T, rows []row) {
	t.Helper()
	for _, r := range rows {
		t.Run(r.name, r.check)
	}
}

func TestIssuePageRedFirst(t *testing.T) { runIssuePageRows(t, issuePageRows) }

func TestIssuePageControls(t *testing.T) { runIssuePageRows(t, issuePageControls) }
