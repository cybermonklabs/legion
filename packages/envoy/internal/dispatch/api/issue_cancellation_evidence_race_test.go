package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestManagingParentCloseRechecksRevokedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reason  string
		retract bool
	}{
		{name: "revoked_without_reason", retract: true},
		{name: "revoked_with_reason", reason: cancellationReason, retract: true},
		{name: "unrelated_write_with_reason", reason: cancellationReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			statuses, rig, parent := newCancellationEvidenceRig(t)
			result := recordCancellationEvidencePass(t, statuses, rig).Result
			rig.passStands(t, "d1", model.PassStandsYes)
			// A real attempt and an unmerged pull request give the no-delivery read after the refused close a
			// non-empty subject. The pull request is closed, not open: an open one adds CLOSE_PULL_REQUEST_OPEN,
			// and the close below would then refuse before it pauses on the standing pass.
			subjectAttempt := seedRevokedPassSubject(t, statuses, rig)
			standing := rig.closeState(t, tourPerson("alice"))
			if len(standing.Blockers) != 0 {
				t.Fatalf("fixture child cannot be verified before the race: %+v", standing.Blockers)
			}
			state := readMarkedIssueState(t, rig.database, rig.issue)
			initial := childStatusSnapshotOf(t, statuses, parent)
			requestID := uuid.NewString()
			request := map[string]any{"request_id": requestID, "expected_revision": state.lastSeq}
			if tc.reason != "" {
				request["reason"] = tc.reason
			}
			arrived := make(chan struct{})
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			t.Cleanup(resume)
			var once sync.Once
			rig.served.resultsPrefetched = func() {
				once.Do(func() {
					close(arrived)
					<-release
				})
			}
			caller := statuses.provenSession(t, childStatusArchitect)
			reply := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				reply <- caller.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close", request)
			}()
			testwait.Receive(t, "verified close to read the standing pass before commit", arrived)
			if tc.retract {
				wantStatus(t, "retract the exact pass while close is paused",
					retractAsPerson(t, rig.handler, result.ID, "This result used the wrong build."), http.StatusCreated)
				if retraction, present := storedRetraction(t, rig.database, result.ID); !present || retraction.ResultID != result.ID {
					t.Fatalf("CAPACITY_NOTICE_INCOMPLETE the check's retraction did not commit: %+v", retraction)
				}
			} else {
				wantStatus(t, "retitle the child while close is paused", statuses.asPerson(t, http.MethodPatch,
					"/api/v1/issues/"+rig.issue, map[string]any{"title": "Child retitled during verified close"}), http.StatusOK)
				if _, present := storedRetraction(t, rig.database, result.ID); present {
					t.Fatalf("CAPACITY_NOTICE_INCOMPLETE the unrelated-write control unexpectedly revoked pass %s", result.ID)
				}
			}
			currentRevision := rig.revision(t)
			if currentRevision <= state.lastSeq {
				t.Fatalf("CAPACITY_NOTICE_INCOMPLETE the competing write left revision %d, want newer than %d", currentRevision, state.lastSeq)
			}
			afterCompetingWrite := childStatusSnapshotOf(t, statuses, rig.issue)
			resume()
			response := testwait.Receive(t, "verified close to answer after the competing write", reply)
			rig.served.resultsPrefetched = nil
			// From here every check reads the production close route's answer and stored rows.
			t.Log("CAPACITY_NOTICE_PRODUCT_PHASE revoked-pass-" + tc.name)
			requireChildStatusUnchanged(t, statuses, initial, parent)

			wantCloseRefused(t, response, apicode.CloseRevisionStale)
			requireChildStatusUnchanged(t, statuses, afterCompetingWrite, rig.issue)
			if events := rig.events(t, "issue.closed"); events != 0 {
				t.Fatalf("the refused close left %d close events", events)
			}
			requireNoRevokedPassDelivery(t, rig, tc.name, subjectAttempt)

			if tc.retract && tc.reason != "" {
				path := "/api/v2/issues/" + rig.issue + "/close"
				without := map[string]any{"request_id": uuid.NewString(), "expected_revision": currentRevision}
				wantCloseRefused(t, caller.send(t, http.MethodPost, path, without), apicode.CloseCheckPending, "d1")
				requireChildStatusUnchanged(t, statuses, afterCompetingWrite, rig.issue)

				freshID := uuid.NewString()
				fresh := map[string]any{"request_id": freshID, "expected_revision": currentRevision, "reason": tc.reason}
				accepted := caller.send(t, http.MethodPost, path, fresh)
				wantClosed(t, accepted, closeOutcomeClosed)
				row, found, err := readCloseRecord(t.Context(), rig.database.Pool, rig.issue, freshID)
				if err != nil || !found || row.Reason != tc.reason || row.Actor.ID != childStatusArchitect {
					t.Errorf("committed close record %+v, present=%t err=%v, want the fresh request, reason and managing parent", row, found, err)
				}
				mark := rig.closedMark(t)
				if status, events := rig.status(t), rig.events(t, "issue.closed"); status != "done" || events != 1 || mark == nil || mark.Disposition != "cancelled" {
					t.Errorf("status=%s close events=%d mark=%+v, want done with one cancellation", status, events, mark)
				}
				afterClose := childStatusSnapshotOf(t, statuses, rig.issue, parent)
				if retry := caller.send(t, http.MethodPost, path, fresh); !sameCloseRecord(retry, accepted) {
					t.Errorf("exact retry replied %d %s, want %d %s", retry.Code, retry.Body.String(), accepted.Code, accepted.Body.String())
				}
				requireChildStatusUnchanged(t, statuses, afterClose, rig.issue, parent)
			}
			requireOnlyOriginalPass(t, rig, result.ID, !tc.retract)
		})
	}
}

func newCancellationEvidenceRig(t *testing.T) (*legionStatusRig, closeRig, string) {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{closeRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == mergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig := childStatusRigOn(t, options)
	wantStatus(t, "set the repository of the fixture project", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+brokerTestProject+"/default-repository", map[string]any{"repo": closeRepo}), http.StatusOK)
	seedExec(t, rig.database, "the default branch of "+closeRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, closeRepo)
	publishGatedSteps(t, rig.handler, brokerTestProject, []string{model.GatedStepCriteria})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := createChildIssue(t, rig.handler, brokerTestProject, parent, "Document-only work.\n")
	managing := rig.provenSession(t, childStatusArchitect)
	wantStatus(t, "prove the managing parent's authority on the child", childStatusRoutes[1].write(t, rig, managing, child.Key, "todo", false), http.StatusOK)
	fixture := closeRig{routeTour: &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, project: brokerTestProject, issue: child.Key}
	fixture.approveVerification(t, closeDocumentCheck)
	return rig, fixture, parent
}

func recordCancellationEvidencePass(t *testing.T, statuses *legionStatusRig, rig closeRig) recordedResult {
	t.Helper()
	const session = "ses-cancellation-implementer"
	daemon := statuses.credential(t, legionDaemonToken)
	holders := []issueRoleHolderSetEntry{{Role: "implementer", Session: session}}
	wantStatus(t, "publish the implementer on the proved daemon's role-holder route",
		daemon.send(t, http.MethodPut, "/api/v2/issues/"+rig.issue+"/role-holder-session-set",
			map[string]any{"holders": holders}), http.StatusOK)
	worker := statuses.provenSession(t, session)
	pass := decodeBody[recordedResult](t, wantStatus(t, "record the pass as the proved implementer",
		worker.send(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
			resultBody("d1", "pass", mergeCommit, nil)), http.StatusCreated))
	if got := pass.Result; got.ID == "" || got.Role != "implementer" || got.Actor.Kind != "session" || got.Session != session || got.Actor.ID != session {
		t.Fatalf("the seeded pass must be attributed to the proved implementer %q: %+v", session, got)
	}
	return pass
}

func requireOnlyOriginalPass(t *testing.T, rig closeRig, id string, wantStanding bool) {
	t.Helper()
	var count int
	var standing bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*),
		coalesce(bool_or(cr.id = $2 and r.result_id is null), false)
		from check_results cr left join check_result_retractions r on r.result_id = cr.id
		where cr.check_issue_key = $1 and cr.verdict = 'pass'`, rig.issue, id).Scan(&count, &standing); err != nil {
		t.Fatalf("read the stored pass and its retraction: %v", err)
	}
	if count != 1 || standing != wantStanding {
		t.Errorf("%s has %d passes, original stands=%t, want one original pass and stands=%t", rig.issue, count, standing, wantStanding)
	}
}

// revokedPassPull is the closed, unmerged pull request the revoked-pass child holds.
const revokedPassPull = 4402

// seedRevokedPassSubject gives the child a plan task that does not merge, a real take of it, and a
// closed, unmerged pull request. None of them adds a close blocker.
func seedRevokedPassSubject(t *testing.T, statuses *legionStatusRig, rig closeRig) string {
	t.Helper()
	tour := &routeTour{handler: statuses.handler, database: statuses.database, served: statuses.served, brokerTokens: statuses.broker}
	subject := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: rig.issue}, daemon: outageByItsDaemon(t, tour, brokerTestProject, nil).As}
	subject.setPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	attempt := subject.take(t, "work", uuid.NewString())
	writeHeadOnBase(t, rig.database, closeRepo, revokedPassPull, headCommit, "closed", rig.issue, "main")
	bindTaskPull(t, rig.database, closeRepo, revokedPassPull, rig.issue, "work")
	return attempt
}

// requireNoRevokedPassDelivery reads the delivery surfaces of the no-credit check after the refused close.
func requireNoRevokedPassDelivery(t *testing.T, rig closeRig, label, attempt string) {
	t.Helper()
	credit := readCancellationCredit(t, rig.database, rig.issue)
	for _, subject := range []struct {
		claim string
		size  int
	}{
		{"revoked-pass-attempts", len(credit.attempts)},
		{"revoked-pass-close-pulls", len(credit.pulls)},
	} {
		t.Logf("CAPACITY_NOTICE_SUBJECT claim=%s size=%d issue=%s case=%s", subject.claim, subject.size, rig.issue, label)
		if subject.size == 0 {
			t.Errorf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=%s issue=%s case=%s", subject.claim, rig.issue, label)
		}
	}
	if !slices.ContainsFunc(credit.attempts, func(a workflowstore.TaskAttempt) bool { return a.ID == attempt }) {
		t.Errorf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=revoked-pass-attempts issue=%s case=%s: the read lost attempt %s: %+v",
			rig.issue, label, attempt, credit.attempts)
	}
	if !slices.ContainsFunc(credit.pulls, func(pull workflowstore.TaskPull) bool {
		return pull.Repository == closeRepo && pull.Number == revokedPassPull && pull.State == "closed"
	}) {
		t.Errorf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=revoked-pass-close-pulls issue=%s case=%s: the read lost %s#%d: %+v",
			rig.issue, label, closeRepo, revokedPassPull, credit.pulls)
	}
	for _, pull := range credit.pulls {
		if merge := pull.DeliveryMerge(); merge != "" {
			t.Errorf("CAPACITY_NOTICE_PRODUCT_FAIL revoked-pass-delivery issue=%s case=%s pull=%s#%d merge=%s", rig.issue, label, pull.Repository, pull.Number, merge)
		}
	}
	for _, a := range credit.attempts {
		if a.Delivered {
			t.Errorf("CAPACITY_NOTICE_PRODUCT_FAIL revoked-pass-delivery issue=%s case=%s attempt=%s delivered=true", rig.issue, label, a.ID)
		}
	}
}
