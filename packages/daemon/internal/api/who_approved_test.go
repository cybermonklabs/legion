package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// loggedFields is each key=value of one line of slog's text handler, a quoted value unquoted.
func loggedFields(line string) map[string]string {
	fields := map[string]string{}
	for line = strings.TrimLeft(line, " "); line != ""; line = strings.TrimLeft(line, " ") {
		key, rest, ok := strings.Cut(line, "=")
		if !ok {
			break
		}
		value := ""
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			value, _ = strconv.Unquote(quoted)
			line = rest[len(quoted):]
		} else {
			value, line, _ = strings.Cut(rest, " ")
		}
		fields[key] = value
	}
	return fields
}

// notAPersonsLines is the fields of each line of logged, the text of slog's text handler, that
// names an approval Dispatch does not record as a person's (intake.NotAPersonsApprovalLine).
func notAPersonsLines(logged string) []map[string]string {
	var lines []map[string]string
	for _, line := range strings.Split(logged, "\n") {
		if fields := loggedFields(line); fields["msg"] == intake.NotAPersonsApprovalLine {
			lines = append(lines, fields)
		}
	}
	return lines
}

// assertNotAPersonsLines reports a failure of the test unless logged holds exactly one
// NotAPersonsApprovalLine for each of want, a line holding each field of it with its value, and no
// other such line. It lets the test go on, so the row's other outcomes are reported beside it.
func assertNotAPersonsLines(t *testing.T, logged string, want []map[string]string) {
	t.Helper()
	got := notAPersonsLines(logged)
	if len(got) != len(want) {
		t.Errorf("lines %q = %d: %v; want %d, one naming each of %v", intake.NotAPersonsApprovalLine, len(got), got, len(want), want)
		return
	}
	for _, fields := range want {
		naming := 0
		for _, line := range got {
			holds := true
			for key, value := range fields {
				if found, ok := line[key]; !ok || found != value {
					holds = false
				}
			}
			if holds {
				naming++
			}
		}
		if naming != 1 {
			t.Errorf("lines %q naming %v = %d of %v, want one", intake.NotAPersonsApprovalLine, fields, naming, got)
		}
	}
}

// register_gate takes the root's approval from its one read of the root's document
// (documentOfIssue's, which intake.ReadApproval, olderReview and registrationBasis take) by the one
// rule of who approved: a session's approval, or a person's plan review, reads as no approval, so
// the registration records no approval and no reviewer and the step stays closed, and the daemon
// logs the approval it passed over, with the actor and the kind that read showed, once, with read
// approval, before any refusal: a call that names a version above Dispatch's latest is refused
// VERSION_NOT_IN_DISPATCH with that one line. A registration on a basis that a person's standing
// approval of the ancestor satisfies goes on to read the root's reviews, whose newest review is the
// same session's approval: that read logs it too, with read reviews, since the two reads share no
// review id, so two lines name it, one for each read. A registration with no basis whose approval
// read shows an open request behind the person's review of an older version reads the root's
// reviews too (olderReview): where the newest review is that person's plan review, that read logs
// it, with read reviews, and the registration carries no older approval. A person's approval of
// the root's document opens the step and logs no such line.
func TestRegisterGateTakesOnlyAPersonsApprovalFromTheRead(t *testing.T) {
	t.Parallel()
	outsider := dispatch.Actor{Kind: "session", ID: "ses-outsider"}
	// approvedBy is the root's document at its latest version 4 approved by by, of kind, as both
	// the approval read and the newest review of the reviews read show it.
	approvedBy := func(by dispatch.Actor, kind string) func(*statusRecorder) {
		return func(world *statusRecorder) {
			world.approvals[rSpec] = dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), By: by, Seq: 9, At: basisApprovedAt,
				Kind: new(kind), CarryKnown: true}
			world.reviews[rSpec] = []dispatch.Review{{Version: 4, State: "approved", Actor: by, At: basisApprovedAt, Kind: new(kind), CarryKnown: true}}
		}
	}
	// lineOf is the line that names the root's version 4 approved by by, of kind, as the read
	// named read showed it.
	lineOf := func(read string, by dispatch.Actor, kind string) map[string]string {
		return map[string]string{"issue": basisR, "artifact": rSpec, "version": "4", "actor": by.Name(), "review_kind": kind, "read": read}
	}
	noBasis := func(grant string) map[string]any {
		return map[string]any{"grantId": grant, "issue": basisR, "artifactId": rSpec, "version": 4}
	}
	above := func(grant string) map[string]any {
		body := noBasis(grant)
		body["version"] = 5
		return body
	}
	type outcome int
	const (
		staysClosed outcome = iota
		opensOnThePerson
		opensOnTheBasis
		isRefused
	)
	for index, tc := range []struct {
		name   string
		change func(*statusRecorder)
		body   func(grant string) map[string]any
		then   outcome
		lines  []map[string]string
	}{
		{name: "a session's approval of the root's document", change: approvedBy(outsider, "person"), body: noBasis, then: staysClosed,
			lines: []map[string]string{lineOf("approval", outsider, "person")}},
		{name: "a person's plan review of the root's document", change: approvedBy(basisAlice, "plan_review"), body: noBasis, then: staysClosed,
			lines: []map[string]string{lineOf("approval", basisAlice, "plan_review")}},
		{name: "a session's approval, the call naming a version above Dispatch's latest", change: approvedBy(outsider, "person"), body: above, then: isRefused,
			lines: []map[string]string{lineOf("approval", outsider, "person")}},
		{name: "a session's approval, the call naming a basis a person's approval of the ancestor satisfies", change: approvedBy(outsider, "person"),
			body: basisBody, then: opensOnTheBasis, lines: []map[string]string{lineOf("approval", outsider, "person"), lineOf("reviews", outsider, "person")}},
		{name: "a person's plan review of an older version behind an open request, the call naming no basis", change: func(world *statusRecorder) {
			world.approvals[rSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 9, At: basisApprovedAt,
				AskID: "ask-r4", WaitingOn: "human"}
			world.reviews[rSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: basisAlice, At: basisApprovedAt, Kind: new("plan_review"), CarryKnown: true}}
		}, body: noBasis, then: staysClosed, lines: []map[string]string{{"issue": basisR, "artifact": rSpec, "version": "3", "actor": basisAlice.Name(),
			"review_kind": "plan_review", "read": "reviews"}}},
		// The control: the read's approval is a person's.
		{name: "a person's approval of the root's document", change: approvedBy(basisAlice, "person"), body: noBasis, then: opensOnThePerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := basisWorld(int64(600 + index))
			tc.change(&world)
			h, facts, architect := basisEngineHarness(t, &world, nil)
			logged := h.serverLog.Len()

			recorder := h.request(http.MethodPost, "/legion/v1/gates/register", tc.body(architect.grant(t)), nil)

			assertNotAPersonsLines(t, h.serverLog.String()[logged:], tc.lines)
			if tc.then == isRefused {
				refused(t, recorder, http.StatusConflict, "VERSION_NOT_IN_DISPATCH")
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("the refused registration applied %#v, want nothing recorded", got)
				}
				return
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("register_gate = %d: %s", recorder.Code, recorder.Body)
			}
			got := facts.recorded()
			if len(got) != 1 {
				t.Fatalf("registration facts = %#v, want one", got)
			}
			fact, ok := got[0].(intake.GateRegistered)
			if !ok {
				t.Fatalf("registration fact = %#v, want a register_gate fact", got[0])
			}
			carries := fmt.Sprintf("the approved version %d at %+v by %q", fact.ApprovedVersion, fact.ApprovedMark, fact.ReviewedBy.Name())
			switch {
			case tc.then == opensOnThePerson && (fact.ApprovedVersion != 4 || fact.ReviewedBy != basisAlice):
				t.Fatalf("the registration carries %s; want the person's approval of version 4 by user:alice", carries)
			case tc.then != opensOnThePerson && (fact.ApprovedVersion != 0 || fact.ApprovedMark != (record.EventMark{}) || fact.ReviewedBy != (dispatch.Actor{})):
				t.Fatalf("the registration carries %s; want no approval and no reviewer, since the read's approval is no person's", carries)
			}
			gate := specGateOf(t, h)
			if gate == nil {
				t.Fatalf("R's spec step is not recorded after the registration")
			}
			approved := "none"
			if gate.ApprovedVersion != nil {
				approved = strconv.Itoa(*gate.ApprovedVersion)
			}
			shown := fmt.Sprintf("{open %t, latest version %d, approved version %s, on a basis %t}", record.GateOpen(*gate), gate.LatestVersion, approved, gate.Basis != nil)
			switch tc.then {
			case staysClosed:
				if record.GateOpen(*gate) || gate.ApprovedVersion != nil || gate.Basis != nil {
					t.Fatalf("R's spec step = %s, want it closed at version 4 with no approval and no basis", shown)
				}
			case opensOnThePerson:
				if !record.GateOpen(*gate) || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 4 || gate.Basis != nil {
					t.Fatalf("R's spec step = %s, want it open on the person's approval of version 4", shown)
				}
			case opensOnTheBasis:
				if fact.Basis == nil || fact.Basis.Approver != "user:alice" || !record.GateOpen(*gate) || !gate.OnBasis() {
					t.Fatalf("R's spec step = %s on the basis %#v, want it open on the person's approval of P's version 3", shown, fact.Basis)
				}
			}
		})
	}
}
