// capacity_notice_park_and_close_pair_test.go holds the discriminating pair of
// v-engine-capacity-notice's first run sentence, and one refusal test for each side of the
// #13824/#14353 union, on the union tree itself.
//
// The pair: the managing architect's park of an ACTIVE child is accepted, and its park of an
// UNADMITTED child (waiting in todo) is refused. Both halves run against the same parent through
// the same route and credential, so a rig that refused or accepted everything is caught by the
// other half rather than read as a result.
//
// The refusals are what a careless merge loses. A union that grants both rights and refuses
// neither passes every test that only checks the grants, so each refusal here has a paired
// product mutation that must turn it red:
//
//	u2-park-active-dropped     drops `active` from managingPark      -> the unadmitted refusal must fail
//	u1-close-guard-dropped     drops `if !scope.provenParent`        -> the close guard must fail
//
// The close guard's caller is a PROVEN session that is not the child's managing parent's
// architect, so provesManagingCloseSession passes and only the provenParent read can refuse it.
// A caller without a proven session would be refused before that read and would leave u1 alive.
package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// capacityNoticeParkRoute is the one route this pair writes through: the v2 patch, which is the
// surface the check names. The other routes in childStatusRoutes are #14353's own coverage.
var capacityNoticeParkRoute = childStatusRoutes[1]

// capacityNoticeParkConfigurations are the three project shapes the park rule reaches. The third
// is the one #13824's reviewer found this fixture blind to: with the listed-project rule on and
// proven sessions off, `managingPark` is what exempts the write from `listedProtected`, so a
// mutation that touches only that exemption shows here and nowhere else. A refusal set that tests
// one configuration reports green for a rule it never exercised in the other.
var capacityNoticeParkConfigurations = []struct {
	name string
	rig  func(*testing.T) *legionStatusRig
}{
	{name: "listed, proven sessions on", rig: func(t *testing.T) *legionStatusRig {
		return provenSessionsRigOn(t, listedProject.serving)
	}},
	{name: "unlisted, proven sessions on", rig: func(t *testing.T) *legionStatusRig {
		return provenSessionsRigOn(t, unlistedProject.serving)
	}},
	{name: "listed, proven sessions off", rig: func(t *testing.T) *legionStatusRig {
		return newLegionStatusRigOn(t, listedProject.serving)
	}},
}

func TestCapacityNoticeManagingParkAcceptsAnActiveChild(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-active-park")
	for _, configuration := range capacityNoticeParkConfigurations {
		t.Run(configuration.name, func(t *testing.T) {
			capacityNoticeActivePark(t, configuration.rig(t), configuration.name)
		})
	}
}

func capacityNoticeActivePark(t *testing.T, rig *legionStatusRig, configuration string) {
	t.Helper()
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	active := rig.issue(t, nil, parent, "in_progress")

	t.Log("CAPACITY_NOTICE_ASSERT active-park-accepted")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE active-park-accepted")
	taken := capacityNoticeParkRoute.write(t, rig, architect, active, "backlog", false)
	if taken.Code != http.StatusOK {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL active-park parent=%s child=%s route=%s: the managing architect's park of an active child answered %d %s, want 200",
			parent, active, capacityNoticeParkRoute.name, taken.Code, taken.Body.String())
	}
	(ruleRig{database: rig.database}).requireIssue(t, active, "backlog", parent)
	t.Logf("CAPACITY_NOTICE_ACTIVE_PARK_ACCEPTED configuration=%q parent=%s principal=%s child=%s route=%s status=in_progress->backlog http=%d",
		configuration, parent, childStatusArchitect, active, capacityNoticeParkRoute.name, taken.Code)
}

func TestCapacityNoticeManagingParkRefusesAnUnadmittedChild(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-unadmitted-park")
	for _, configuration := range capacityNoticeParkConfigurations {
		t.Run(configuration.name, func(t *testing.T) {
			capacityNoticeUnadmittedPark(t, configuration.rig(t), configuration.name)
		})
	}
}

func capacityNoticeUnadmittedPark(t *testing.T, rig *legionStatusRig, configuration string) {
	t.Helper()
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	waiting := rig.issue(t, nil, parent, "todo")
	before := childStatusSnapshotOf(t, rig, waiting, parent)

	t.Log("CAPACITY_NOTICE_ASSERT unadmitted-park-refused")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE unadmitted-park-refused")
	refused := capacityNoticeParkRoute.write(t, rig, architect, waiting, "backlog", false)
	if refused.Code != http.StatusForbidden {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unadmitted-park parent=%s child=%s route=%s: the park of a child waiting in todo answered %d %s, want 403",
			parent, waiting, capacityNoticeParkRoute.name, refused.Code, refused.Body.String())
	}
	if code := decodeBody[refusalAnswer](t, refused).Code; code != "STATUS_WRITE_NOT_PERMITTED" {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unadmitted-park child=%s: the refusal names %s, want STATUS_WRITE_NOT_PERMITTED", waiting, code)
	}
	requireChildStatusUnchanged(t, rig, before, waiting, parent)
	t.Logf("CAPACITY_NOTICE_UNADMITTED_PARK_REFUSED configuration=%q parent=%s principal=%s child=%s route=%s code=STATUS_WRITE_NOT_PERMITTED status=todo http=%d",
		configuration, parent, childStatusArchitect, waiting, capacityNoticeParkRoute.name, refused.Code)

	// The positive counterpart, through the same route and credential: a rig that refused every
	// write would fail here instead of reporting the refusal above as the product's rule.
	active := rig.issue(t, nil, parent, "in_progress")
	taken := capacityNoticeParkRoute.write(t, rig, architect, active, "backlog", false)
	if taken.Code != http.StatusOK {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unadmitted-park-control child=%s: the same architect's park of an active child answered %d %s, want 200; the refusal above cannot be read as the park rule",
			active, taken.Code, taken.Body.String())
	}
}

func TestCapacityNoticeManagingParentCloseNeedsAProvenParent(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-close-guard")
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")

	// A proven session that holds no architect role over this child's parent. It passes
	// provesManagingCloseSession, so the only line left that can refuse it is the provenParent
	// read in authorizeManagingParentClose.
	const outsider = "ses-capacity-notice-outside-architect"
	other := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, other, architectOf(outsider))
	caller := rig.provenSession(t, outsider)

	t.Log("CAPACITY_NOTICE_ASSERT close-guard-refuses-an-unproven-parent")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE close-guard-refuses-an-unproven-parent")
	before := readMarkedIssueState(t, rig.database, child)
	answer := caller.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", map[string]any{
		"request_id":        uuid.NewString(),
		"expected_revision": before.lastSeq,
		"reason":            "The dependent still needs a delivery, but this child will not deliver it.",
	})
	if answer.Code != apicode.CloseCallerForbidden.Status() {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL close-guard child=%s principal=%s: a close on behalf of a parent the caller does not architect answered %d %s, want %d CLOSE_CALLER_FORBIDDEN",
			child, outsider, answer.Code, answer.Body.String(), apicode.CloseCallerForbidden.Status())
	}
	if code := decodeBody[errorBody](t, answer).Code; code != apicode.CloseCallerForbidden.Name() {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL close-guard child=%s: the refusal names %s, want %s", child, code, apicode.CloseCallerForbidden.Name())
	}
	after := readMarkedIssueState(t, rig.database, child)
	if after.status == "done" || after.lastSeq != before.lastSeq {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL close-guard child=%s: the refused close wrote status %s at %d, from %s at %d",
			child, after.status, after.lastSeq, before.status, before.lastSeq)
	}
	t.Logf("CAPACITY_NOTICE_CLOSE_GUARD_REFUSED child=%s parent=%s principal=%s code=%s status=%s revision=%d",
		child, parent, outsider, apicode.CloseCallerForbidden.Name(), after.status, after.lastSeq)
}

// TestCapacityNoticeUnionScopeGateDoesNotMoveTheCloseGuard measures the premise the union rests
// on, rather than arguing it: #14353's eligibility gate ($6, childStatusHolderEligibleSQL) selects
// the architect holders, and #13824's proven_parent is bool_or(c.depth = 1 and h.daemon_proven)
// beside it, so the gate cannot move the close guard's answer.
//
// A constructed holder shape is read twice, once under each value of the gate. provenParent must
// be the same both times and must equal the depth-1 holder's daemon_proven. The second shape is
// the control for the control: with an unproven holder the gate MUST change architectOn, or this
// test would pass on a gate that does nothing at all.
func TestCapacityNoticeUnionScopeGateDoesNotMoveTheCloseGuard(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-union-scope-gate")
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")

	read := func(t *testing.T, provenSessions bool) childStatusScope {
		t.Helper()
		var scope childStatusScope
		if err := rig.database.Pool.QueryRow(t.Context(), childStatusScopeSQL, child, parent, nil,
			childStatusArchitect, specWriterArchitectRole, provenSessions).
			Scan(&scope.managed, &scope.unprovenArchitectIssue, &scope.architectOn, &scope.provenParent); err != nil {
			t.Fatalf("read the status scope of %s with proven_sessions=%t: %v", child, provenSessions, err)
		}
		return scope
	}

	t.Log("CAPACITY_NOTICE_ASSERT union-scope-gate")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE union-scope-gate")
	for _, shape := range []struct {
		name         string
		daemonProven bool
		gateMustMove bool
	}{
		{name: "a proven depth-1 holder", daemonProven: true},
		{name: "an unproven depth-1 holder", daemonProven: false, gateMustMove: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			seedExec(t, rig.database, "set the constructed holder's daemon proof",
				`update issue_role_session_holders set daemon_proven = $2 where issue_key = $1 and session = $3 and role = $4`,
				parent, shape.daemonProven, childStatusArchitect, specWriterArchitectRole)
			off, on := read(t, false), read(t, true)
			t.Logf("CAPACITY_NOTICE_UNION_SCOPE_GATE shape=%q depth1_daemon_proven=%t gate_off={proven_parent=%t architect_on=%v} gate_on={proven_parent=%t architect_on=%v}",
				shape.name, shape.daemonProven, off.provenParent, off.architectOn, on.provenParent, on.architectOn)
			if off.provenParent != on.provenParent {
				t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL union-scope-gate shape=%q: proven_parent is %t with the gate off and %t with it on; #14353's gate moves #13824's close guard",
					shape.name, off.provenParent, on.provenParent)
			}
			if off.provenParent != shape.daemonProven {
				t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL union-scope-gate shape=%q: proven_parent reads %t for a depth-1 holder whose daemon_proven is %t",
					shape.name, off.provenParent, shape.daemonProven)
			}
			if shape.gateMustMove && len(off.architectOn) == len(on.architectOn) {
				t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL union-scope-gate shape=%q: architect_on is %v either way, so this run could not have seen the gate work and its invariance above proves nothing",
					shape.name, off.architectOn)
			}
		})
	}
}

// TestCapacityNoticeCloseRefusesAProvenGrandparent is the past-parent behaviour, built on the
// shape that needs no history: the child is reparented under a SECOND CHILD of its former parent,
// so that former parent is now a proven grandparent at depth 2 of the child's chain while the
// sibling is the current direct parent at depth 1.
//
// The scope's proven_parent is `bool_or(c.depth = 1 and h.daemon_proven)`, two conjuncts, each
// separately mutable: `h.daemon_proven` is proof, which u1-close-guard-dropped attacks, and
// `c.depth = 1` is adjacency, which this case covers. A mutation that relaxes the depth alone
// admits the grandparent and must trip the assertion below, and not u1's.
//
// The positive comes first so a later refusal is attributable: depth 2 is shown enumerated by
// reading the scope directly, and the new direct parent's close succeeds. Without those, a 403
// could be any rig that refuses everything.
func TestCapacityNoticeCloseRefusesAProvenGrandparent(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-grandparent-close")
	rig := provenSessionsRigOn(t, testServerOptions{})
	former := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, former, architectOf(childStatusArchitect))
	const siblingArchitect = "ses-capacity-notice-sibling-architect"
	sibling := rig.issue(t, nil, former, "in_progress")
	rig.publishRoles(t, sibling, architectOf(siblingArchitect))
	child := rig.issue(t, nil, former, "in_progress")
	requireTaken(t, "a person reparents the child under its former parent's other child",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": sibling}), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "in_progress", sibling)

	// Depth 2 is enumerated, or the refusal below would be a refusal of something unseen. The
	// former parent's architect holds a role in the child's chain (architect_on names it) while
	// proven_parent stays false, which is adjacency refusing and not proof.
	var scope childStatusScope
	if err := rig.database.Pool.QueryRow(t.Context(), childStatusScopeSQL, child, sibling, nil,
		childStatusArchitect, specWriterArchitectRole, true).
		Scan(&scope.managed, &scope.unprovenArchitectIssue, &scope.architectOn, &scope.provenParent); err != nil {
		t.Fatalf("read the child's status scope under its new parent: %v", err)
	}
	t.Logf("CAPACITY_NOTICE_GRANDPARENT_SCOPE child=%s parent=%s grandparent=%s architect_on=%v proven_parent=%t",
		child, sibling, former, scope.architectOn, scope.provenParent)
	if len(scope.architectOn) == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE the chain of %s enumerates no architect-held issue, so depth 2 is unreached and this case measures nothing", child)
	}

	t.Log("CAPACITY_NOTICE_ASSERT grandparent-close-refused")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE grandparent-close-refused")
	grandparent := rig.provenSession(t, childStatusArchitect)
	before := readMarkedIssueState(t, rig.database, child)
	refused := grandparent.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", map[string]any{
		"request_id":        uuid.NewString(),
		"expected_revision": before.lastSeq,
		"reason":            "The dependent still needs a delivery, but this child will not deliver it.",
	})
	if refused.Code != apicode.CloseCallerForbidden.Status() {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL grandparent-close child=%s grandparent=%s current_parent=%s: a close by the child's former parent, now its grandparent at depth 2, answered %d %s, want %d CLOSE_CALLER_FORBIDDEN",
			child, former, sibling, refused.Code, refused.Body.String(), apicode.CloseCallerForbidden.Status())
	}
	unchanged := readMarkedIssueState(t, rig.database, child)
	if unchanged.status == "done" || unchanged.lastSeq != before.lastSeq {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL grandparent-close child=%s: the refused close wrote status %s at %d, from %s at %d",
			child, unchanged.status, unchanged.lastSeq, before.status, before.lastSeq)
	}
	t.Logf("CAPACITY_NOTICE_GRANDPARENT_CLOSE_REFUSED child=%s grandparent=%s current_parent=%s code=%s status=%s revision=%d",
		child, former, sibling, apicode.CloseCallerForbidden.Name(), unchanged.status, unchanged.lastSeq)

	// The positive counterpart through the same route: the current direct parent at depth 1 closes
	// the same child. A rig that refused every close would fail here instead of reading the
	// refusal above as the adjacency rule.
	direct := rig.provenSession(t, siblingArchitect)
	taken := direct.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", map[string]any{
		"request_id":        uuid.NewString(),
		"expected_revision": unchanged.lastSeq,
		"reason":            "The dependent still needs a delivery, but this child will not deliver it.",
	})
	if taken.Code != http.StatusOK {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL grandparent-close-control child=%s direct_parent=%s: the current parent's own close answered %d %s, want 200; the refusal above cannot be read as the adjacency rule",
			child, sibling, taken.Code, taken.Body.String())
	}
}

// TestCapacityNoticeCloseRefusesAnUnprovenDirectParent covers the other conjunct of
// proven_parent: proof. The caller is the child's own direct parent's architect at depth 1, so
// adjacency holds, and only `h.daemon_proven` decides. With the holder unproven the close is
// refused; the same caller with the holder proven closes the same child, so the refusal is the
// proof rule and not a rig that refuses everything.
//
// The close-guard case above does not measure proof: its outsider holds no role anywhere in the
// child's chain, so the scope returns no holder row at all and refuses on membership. A mutation
// that drops only the proof conjunct leaves that case green; this case is the one it must turn red.
func TestCapacityNoticeCloseRefusesAnUnprovenDirectParent(t *testing.T) {
	t.Parallel()
	t.Log("CAPACITY_NOTICE_FIXTURE capacity-notice-unproven-parent-close")
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")
	prove := func(t *testing.T, proven bool) {
		t.Helper()
		seedExec(t, rig.database, "set the direct parent's architect holder's daemon proof",
			`update issue_role_session_holders set daemon_proven = $2 where issue_key = $1 and session = $3 and role = $4`,
			parent, proven, childStatusArchitect, specWriterArchitectRole)
	}
	architect := rig.provenSession(t, childStatusArchitect)
	closeBody := func(revision int) map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "expected_revision": revision,
			"reason": "The dependent still needs a delivery, but this child will not deliver it."}
	}

	t.Log("CAPACITY_NOTICE_ASSERT unproven-parent-close-refused")
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE unproven-parent-close-refused")
	prove(t, false)
	before := readMarkedIssueState(t, rig.database, child)
	refused := architect.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", closeBody(before.lastSeq))
	if refused.Code != apicode.CloseCallerForbidden.Status() {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unproven-parent-close child=%s parent=%s: the direct parent's architect, with its holder unproven, closed with %d %s, want %d CLOSE_CALLER_FORBIDDEN",
			child, parent, refused.Code, refused.Body.String(), apicode.CloseCallerForbidden.Status())
	}
	unchanged := readMarkedIssueState(t, rig.database, child)
	if unchanged.status == "done" || unchanged.lastSeq != before.lastSeq {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unproven-parent-close child=%s: the refused close wrote status %s at %d", child, unchanged.status, unchanged.lastSeq)
	}
	t.Logf("CAPACITY_NOTICE_UNPROVEN_PARENT_CLOSE_REFUSED child=%s parent=%s code=%s status=%s revision=%d",
		child, parent, apicode.CloseCallerForbidden.Name(), unchanged.status, unchanged.lastSeq)

	prove(t, true)
	taken := architect.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", closeBody(unchanged.lastSeq))
	if taken.Code != http.StatusOK {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL unproven-parent-close-control child=%s: the same architect with its holder proven answered %d %s, want 200; the refusal above cannot be read as the proof rule",
			child, taken.Code, taken.Body.String())
	}
}
