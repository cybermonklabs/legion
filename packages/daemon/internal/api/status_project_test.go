package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// foreignProject is the Dispatch project of the issues these tests name that are not the daemon's:
// the daemon's is testDispatchProject.
const foreignProject = "OTHER"

// wantBothProjects holds a refusal's text to naming the issue's project and the daemon's, each as
// the refusal names it, "Dispatch project <project>", not by the issue key that holds the first.
func wantBothProjects(t *testing.T, text string) {
	t.Helper()
	if !strings.Contains(text, "Dispatch project "+foreignProject) || !strings.Contains(text, "Dispatch project "+testDispatchProject) {
		t.Errorf("the ISSUE_OF_ANOTHER_PROJECT answer says %q, want it to name the issue's Dispatch project %s and the daemon's Dispatch project %s", text, foreignProject, testDispatchProject)
	}
}

// controllerGrantMints are the two controller grants a set_status is made with: one a controller
// session minted, and one the operator's bearer minted.
var controllerGrantMints = []struct {
	name string
	mint func(t *testing.T, h *harness) string
}{
	{"a controller session's grant", func(t *testing.T, h *harness) string { return h.controllerSession() }},
	{"the operator's grant", func(t *testing.T, h *harness) string { return controllerGrant(t, h).GrantID }},
}

// A controller's set_status on an issue of another Dispatch project is refused 403
// ISSUE_OF_ANOTHER_PROJECT, naming that project and the daemon's, before anything is read or
// written: Dispatch holds no write of it, read from the fake after the refusal, and the record and
// the outbox hold nothing of it. A key that is no issue key is refused 400 INVALID_ISSUE before it
// reaches Dispatch, by the rule the Dispatch consumer reads an event's key with (intake's
// projectIssueKey).
func TestSetStatusOnAnotherProjectsIssueIsRefusedBeforeAnyDispatchWrite(t *testing.T) {
	const foreign = foreignProject + "-12"
	for _, grant := range controllerGrantMints {
		t.Run(grant.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			statuses.issues[foreign] = dispatch.Issue{Key: foreign, ResolvedRepo: "acme/widgets", Title: foreign, Status: "backlog", Labels: []string{"legion"}, HandedOver: true, LastSeq: 7}
			body := map[string]any{"grantId": grant.mint(t, h), "issue": foreign, "status": "todo", "expectedSequence": 7}
			statuses.reads = nil

			wantBothProjects(t, refused(t, h.request(http.MethodPost, "/legion/v1/issues/status", body, nil), http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"))
			if len(statuses.writes) != 0 {
				t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
			}
			if slices.Contains(statuses.reads, "issue:"+foreign) {
				t.Errorf("the refusal read %s from Dispatch (%v), want no read", foreign, statuses.reads)
			}
			if got := statuses.issues[foreign]; got.Status != "backlog" || got.LastSeq != 7 {
				t.Errorf("Dispatch shows %s %s at %d, want it backlog at 7 as before", foreign, got.Status, got.LastSeq)
			}
			if got := recordedChild(t, h, foreign); got != nil {
				t.Errorf("the record of %s = %#v, want none", foreign, got)
			}
			if rows := outboxRows(t, h, foreign); len(rows) != 0 {
				t.Errorf("the outbox rows of %s = %v, want none", foreign, rows)
			}
		})
	}
	for _, key := range []string{"LEGION-1/..", "LEGION", "legion-209"} {
		t.Run(key, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			body := map[string]any{"grantId": h.controllerSession(), "issue": key, "status": "todo", "expectedSequence": 7}
			statuses.reads = nil
			refused(t, h.request(http.MethodPost, "/legion/v1/issues/status", body, nil), http.StatusBadRequest, "INVALID_ISSUE")
			if len(statuses.reads) != 0 || len(statuses.writes) != 0 {
				t.Errorf("the refused request read %v and wrote %#v in Dispatch, want nothing", statuses.reads, statuses.writes)
			}
		})
	}
}

// An architect's release_children that names a child of another Dispatch project is refused 403
// ISSUE_OF_ANOTHER_PROJECT for the whole wave, naming that project and the daemon's, before the
// release reads any child: no child of the wave is read, adopted, recorded or written, wherever the
// foreign child stands in the wave and whether Dispatch shows it backlog or already todo, which a
// release records in the tree (enterTodoChild).
func TestReleaseChildrenRefusesAChildOfAnotherProjectBeforeAnyWrite(t *testing.T) {
	const own, foreign = "LEGION-301", foreignProject + "-31"
	for _, foreignStatus := range []string{"backlog", "todo"} {
		for _, wave := range [][]string{{own, foreign}, {foreign, own}} {
			t.Run(foreignStatus+" "+strings.Join(wave, ","), func(t *testing.T) {
				h, _, statuses := statusHarness(t)
				statuses.issues[own] = childOfStatusRoot(own, "backlog", 6)
				statuses.issues[foreign] = childOfStatusRoot(foreign, foreignStatus, 9)
				architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
				grant := architect.grant(t)
				statuses.reads = nil

				recorder := h.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": grant, "issues": wave}, nil)
				wantBothProjects(t, refused(t, recorder, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"))
				if len(statuses.reads) != 0 {
					t.Errorf("the refused release read %v from Dispatch, want no read of either child", statuses.reads)
				}
				if len(statuses.writes) != 0 {
					t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
				}
				for _, key := range wave {
					if got := recordedChild(t, h, key); got != nil {
						t.Errorf("the record of %s = %#v, want none", key, got)
					}
				}
			})
		}
	}
}

// An architect's rerun_child of a child of another Dispatch project is refused 403
// ISSUE_OF_ANOTHER_PROJECT, naming that project and the daemon's: the record can hold one,
// recorded in the tree from Dispatch's todo, and the rerun neither reads it from Dispatch nor
// writes it, and leaves its record as it was.
func TestRerunChildRefusesAChildOfAnotherProject(t *testing.T) {
	const foreign = foreignProject + "-40"
	h, _, statuses := statusHarness(t)
	root := statusRoot
	seeded := record.Issue{Key: foreign, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &root,
		Project: testDispatchProject, Title: foreign, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "C", LastDispatchSeq: 7}
	h.recordIssue(seeded)
	statuses.issues[foreign] = childOfStatusRoot(foreign, "backlog", 7)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
	before := recordedChild(t, h, foreign)
	if before == nil {
		t.Fatalf("%s is not recorded: this case proves nothing", foreign)
	}
	grant := architect.grant(t)
	statuses.reads = nil

	recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": grant, "issue": foreign}, nil)
	wantBothProjects(t, refused(t, recorder, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT"))
	if len(statuses.reads) != 0 || len(statuses.writes) != 0 {
		t.Errorf("the refused rerun read %v and wrote %#v in Dispatch, want nothing", statuses.reads, statuses.writes)
	}
	if got := recordedChild(t, h, foreign); got == nil || !reflect.DeepEqual(*got, *before) {
		t.Errorf("the record of %s = %#v, want it as seeded, %#v", foreign, got, before)
	}
}

// The control of the project refusal: a controller's set_status on an issue of the daemon's own
// project, at the sequence of a current reading, writes Dispatch at that sequence, and the record
// takes the write in the same request: the running child is parked at the write's own sequence
// before the route answers.
func TestSetStatusOnTheGrantsOwnProjectWritesDispatchAndTheRecord(t *testing.T) {
	h, _, statuses := statusHarness(t)
	recorder := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
		"grantId": h.controllerSession(), "issue": statusChild, "status": "backlog", "expectedSequence": 4,
	}, nil)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("set_status = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	if want := []statusWrite{{issue: statusChild, status: "backlog", seq: 4}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Errorf("Dispatch took the writes %#v, want %#v", statuses.writes, want)
	}
	if got := recordedChild(t, h, statusChild); got == nil || got.Phase != phase.Done || got.Status != "backlog" || got.LastDispatchSeq != 5 {
		t.Errorf("the child's record once set_status answered = %#v, want it parked (phase done, status backlog) at its write's sequence 5", got)
	}
}

// The controller's set_status takes the door every writer that is no person takes on a merged issue
// whose close waits (workflow's closeWaitDoor; Close.Faults.ControllerPark in the Lean model): its
// backlog or icebox lands in Dispatch, and the record keeps the child in verifying, with the
// daemon's testing written back over it, so only its checks or a person end the wait. The
// operator's grant names a person, whose same write parks the child: the control that the route's
// write reaches the record at all, and that the case can fail.
func TestTheControllersParkOfAMergedChildWhoseCloseWaitsIsSetBack(t *testing.T) {
	for _, status := range []string{"backlog", "icebox"} {
		for _, grant := range controllerGrantMints {
			t.Run(status+" by "+grant.name, func(t *testing.T) {
				h, _, statuses := statusHarness(t)
				root := statusRoot
				h.recordIssue(record.Issue{Key: statusChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &root,
					Project: testDispatchProject, Title: "the child", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing",
					Rank: "B", LastDispatchSeq: 4})
				statuses.issues[statusChild] = dispatch.Issue{Key: statusChild, ResolvedRepo: "acme/widgets", Title: "the child", Status: "testing", Parent: &root, Rank: "B", LastSeq: 4}
				recorder := h.request(http.MethodPost, "/legion/v1/issues/status", map[string]any{
					"grantId": grant.mint(t, h), "issue": statusChild, "status": status, "expectedSequence": 4,
				}, nil)
				if recorder.Code != http.StatusOK {
					t.Fatalf("set_status = %d %s, want 200", recorder.Code, recorder.Body)
				}
				var setBacks int
				if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status'
					and payload->>'kind' = $2 and payload->>'status' = 'testing'`, statusChild, string(record.ReassertStatusRow)).Scan(&setBacks); err != nil {
					t.Fatalf("count the set-backs of %s: %v", statusChild, err)
				}
				got := recordedChild(t, h, statusChild)
				if got == nil {
					t.Fatalf("%s is not recorded after set_status", statusChild)
				}
				if grant.name == "the operator's grant" {
					if got.Phase != phase.Done || got.Status != status || setBacks != 0 {
						t.Fatalf("the child after the operator's %s = phase %s, status %s, %d set-backs; want it parked as a person's move", status, got.Phase, got.Status, setBacks)
					}
					return
				}
				if got.Phase != phase.Verifying || got.Status != "testing" || setBacks != 1 {
					t.Fatalf("the child after the controller's %s = phase %s, status %s, %d set-backs; want it in verifying at testing with testing written back once",
						status, got.Phase, got.Status, setBacks)
				}
			})
		}
	}
}

// set_status answers its refusals in one order: a blank field, a missing or non-positive
// expectedSequence among them (400 MISSING_FIELD), then the grant's refusals, then a grant that is
// no controller's (CONTROLLER_REQUIRED), then an issue of another project
// (ISSUE_OF_ANOTHER_PROJECT), then the status (INVALID_STATUS). Each row sends a bad status beside
// the refusal it drives, so a check of the status made earlier answers instead. No row writes
// Dispatch.
func TestSetStatusAnswersItsRefusalsInOrder(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	h, _, statuses := newArchitectHarness(t, credential.New(func() time.Time { return now }), nil)
	const foreign = foreignProject + "-12"
	statuses.issues[foreign] = dispatch.Issue{Key: foreign, Status: "backlog", LastSeq: 7}
	seedTree(t, h, statusRoot, statusChild)

	// The controller session registers, its grant is revoked by a newer mint of the controller
	// capability, and it registers again under that one. A mint revokes every controller grant
	// minted before it, the operator's too, so the operator's grant that expires is minted after
	// the last mint, and the controller's current grant after the clock moved past that one's end.
	revoked := h.controllerSessionGrantID(h.registeredController(h.mintedSecret(), controllerSession).Secret)
	current := h.registeredController(h.mintedSecret(), controllerSession)
	expired := controllerGrant(t, h).GrantID
	now = now.Add(time.Minute)
	controller := h.controllerSessionGrantID(current.Secret)
	architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect).grant(t)

	for _, row := range []struct {
		name              string
		grant, issue      string
		sequence          any
		status            int
		code, saysExactly string
	}{
		{name: "no expectedSequence, and an unknown grant", grant: "no-such-grant", issue: foreign, status: http.StatusBadRequest, code: "MISSING_FIELD",
			saysExactly: "expectedSequence is required"},
		{name: "an unknown grant", grant: "no-such-grant", issue: foreign, sequence: 7, status: http.StatusForbidden, code: "GRANT_UNAVAILABLE"},
		{name: "an expired grant", grant: expired, issue: foreign, sequence: 7, status: http.StatusForbidden, code: "GRANT_EXPIRED"},
		{name: "a controller grant a newer controller mint revoked", grant: revoked, issue: foreign, sequence: 7, status: http.StatusForbidden, code: "GRANT_UNAVAILABLE"},
		{name: "an architect's grant on another project's issue", grant: architect, issue: foreign, sequence: 7, status: http.StatusForbidden, code: "CONTROLLER_REQUIRED"},
		{name: "a controller grant on another project's issue", grant: controller, issue: foreign, sequence: 7, status: http.StatusForbidden, code: "ISSUE_OF_ANOTHER_PROJECT"},
		{name: "a controller grant on its own project's issue", grant: controller, issue: statusChild, sequence: 4, status: http.StatusBadRequest, code: "INVALID_STATUS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"grantId": row.grant, "issue": row.issue, "status": "done"}
			if row.sequence != nil {
				body["expectedSequence"] = row.sequence
			}
			recorder := h.request(http.MethodPost, "/legion/v1/issues/status", body, nil)
			if row.saysExactly != "" {
				refusedSaying(t, recorder, row.status, row.code, row.saysExactly)
			} else {
				refused(t, recorder, row.status, row.code)
			}
			if len(statuses.writes) != 0 {
				t.Errorf("Dispatch took the writes %#v, want none", statuses.writes)
			}
		})
	}
}
