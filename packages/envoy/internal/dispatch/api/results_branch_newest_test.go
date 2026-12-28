package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const branchNewestChecks = ":::check{#c9 when=\"after_merge\"}\n" +
	"Production runs the image of the merged commit.\n" +
	":::\n\n" +
	":::check{#d9 when=\"default_branch\"}\n" +
	"The trunk builds at the merged commit.\n" +
	":::\n"

const (
	branchNewestC = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d"
	branchNewestH = "1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	branchNewestX = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
	branchNewestY = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
	branchNewestZ = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"
	branchNewestW = "7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
)

type branchNewestStands = afterMergeStands

type branchNewestRig struct {
	rig   *afterMergeRig
	issue string
}

func newBranchNewestRig(t *testing.T) branchNewestRig {
	t.Helper()
	return newBranchNewestRigAt(t, branchNewestC)
}

func newBranchNewestRigAt(t *testing.T, commit string) branchNewestRig {
	t.Helper()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A check of the deploy", branchNewestChecks)
	rig.github.carry("main", commit, branchNewestX, branchNewestY, branchNewestZ)
	rig.github.hold(commit, branchNewestX, branchNewestY, branchNewestZ)
	rig.github.fail(branchNewestW)
	rig.github.setPull(31, afterMergePull(issue, 31, branchNewestH, "legion/"+issue, "main", commit, "2026-11-20T12:00:00Z"), 0)
	writeHeadOnBase(t, rig.database, "acme/widgets", 31, branchNewestH, "merged", issue, "main")
	return branchNewestRig{rig: rig, issue: issue}
}

func (r branchNewestRig) record(t *testing.T, check, role, verdict, commit string) string {
	t.Helper()
	return r.rig.record(t, r.issue, check, role, verdict, commit)
}

func (r branchNewestRig) stands(t *testing.T, check string) branchNewestStands {
	t.Helper()
	read, held := r.rig.read(t, r.issue)[check]
	if !held {
		t.Fatalf("the read of %s holds no check %s", r.issue, check)
	}
	return read.PassStands
}

func supersessionBody(earlier, reason string) map[string]any {
	return map[string]any{
		"supersedes": earlier, "reason": reason,
		"earlier_context": map[string]string{"branch": "main", "environment": "Original gateway"},
		"later_context":   map[string]string{"branch": "main", "environment": "Repaired gateway"},
	}
}

func annotateTestResult(t *testing.T, handler http.Handler, later, earlier string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/results/"+later+"/supersession",
		supersessionBody(earlier, "The second measurement repeats the check after a change to its environment."), "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("annotate the result: %d %s", response.Code, response.Body.String())
	}
}

func recordBranchResultAsPerson(t *testing.T, handler http.Handler, issue, person string, body map[string]any) displaymodel.CheckResult {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, person)
	if response.Code != http.StatusCreated {
		t.Fatalf("record result as %s: %d %s", person, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](t, response).Result
}

func TestTheNewestResultDecidesACheckComparedWithABranch(t *testing.T) {
	t.Parallel()
	t.Run("a pass then two fails", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		rig.record(t, "c9", "tester", "fail", branchNewestC)
		newer := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("the later fail alone leaves the pair unresolved: %+v", got)
		}
		annotateTestResult(t, rig.rig.handler, newer, pass)
		if got := rig.stands(t, "c9"); got.Answer != "no" || got.Reason != "fail" ||
			!slices.Equal(got.Results, []string{newer}) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want no for the newest failure %s at %s", got, newer, branchNewestC)
		}
	})
	t.Run("the same lane cannot clear its failure by recording a later pass", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		const lane = "ses-same-lane"
		fail := recordResultAsSession(t, rig.rig.handler, rig.issue, lane,
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "Run against the original gateway."}))
		if got := rig.stands(t, "c9"); got.Answer != "no" || got.Reason != "fail" {
			t.Fatalf("before the second POST, pass_stands=%s reason=%s, want no/fail", got.Answer, got.Reason)
		}
		pass := recordResultAsSession(t, rig.rig.handler, rig.issue, lane,
			resultBody("c9", "pass", branchNewestC, map[string]any{"run": "A different run at the same commit."}))
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
			len(got.Results) != 2 || !slices.Contains(got.Results, pass.ID) || !slices.Contains(got.Results, fail.ID) ||
			got.Commit != branchNewestC {
			t.Fatalf("after the second POST, pass_stands=%s reason=%s results=%v, want unknown/pass_and_fail naming %s and %s at %s",
				got.Answer, got.Reason, got.Results, fail.ID, pass.ID, branchNewestC)
		}
	})
	t.Run("same recorded time", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		_, err := rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set recorded_at = (select recorded_at from check_results where id = $1)
			where id = $2`, fail, pass)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{fail, pass}
		slices.Sort(want)
		got := rig.stands(t, "c9")
		slices.Sort(got.Results)
		if got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
			!slices.Equal(got.Results, want) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want unknown and both tied results %v", got, want)
		}
		annotation := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession",
			supersessionBody(fail, "Same-time records cannot supersede each other."), "alice")
		if annotation.Code != http.StatusBadRequest {
			t.Fatalf("annotate a tied result: status=%d body=%s", annotation.Code, annotation.Body.String())
		}
	})
	t.Run("superseded failure stays readable", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		other := rig.record(t, "d9", "tester", "pass", branchNewestC)
		fail := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-failed-run",
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "observed": "Gateway returned 403.", "run_branch": "main"}))
		pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "pass", branchNewestC, map[string]any{"observed": "Gateway returned 429 with Retry-After.", "run_branch": "main"}))
		before := settledResultsCut(t, rig.rig.database, rig.rig.served)
		invalidID := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/not-a-result/supersession",
			supersessionBody(fail.ID, "A valid explanation for a missing result."), "alice")
		if invalidID.Code != http.StatusNotFound {
			t.Errorf("supersede a malformed result ID: status=%d body=%s, want 404", invalidID.Code, invalidID.Body.String())
		}
		const reason = "The gateway was fixed before the isolated replay."
		path := "/api/v2/results/" + pass.ID + "/supersession"
		annotate := func(earlier, why string) int {
			t.Helper()
			response := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, supersessionBody(earlier, why), "alice")
			t.Logf("annotate as independent person: %d %s", response.Code, response.Body.String())
			return response.Code
		}
		for _, session := range []string{"ses-recovery-run", "ses-asserted-independent-reviewer"} {
			body := supersessionBody(fail.ID, reason)
			body["actor"] = map[string]any{"kind": "session", "id": session, "proven": true}
			if rejected := bearerRequest(t, rig.rig.handler, http.MethodPut, path, body); rejected.Code != http.StatusForbidden {
				t.Fatalf("an unbound bearer acting as %s annotates the recovery: %d %s, want 403", session, rejected.Code, rejected.Body.String())
			}
		}
		for _, why := range []string{" ", "x"} {
			if got := annotate(fail.ID, why); got != http.StatusBadRequest {
				t.Fatalf("inadequate supersession reason %q: status=%d, want 400", why, got)
			}
		}
		if got := annotate(other, reason); got != http.StatusBadRequest {
			t.Fatalf("another check is accepted as a predecessor: status=%d, want 400", got)
		}
		crossBranch := supersessionBody(fail.ID, reason)
		crossBranch["earlier_context"] = map[string]string{"branch": "release", "environment": "Original gateway"}
		if rejected := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, crossBranch, "alice"); rejected.Code != http.StatusBadRequest {
			t.Fatalf("a run on a different branch is accepted: %d %s, want 400", rejected.Code, rejected.Body.String())
		}
		_, err := rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'production', check_program = 'gateway' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := annotate(fail.ID, reason); got != http.StatusBadRequest {
			t.Fatalf("a different measured subject is accepted as a predecessor: status=%d, want 400", got)
		}
		_, err = rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'code', check_program = '' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("before independent supersession the gateway measurements disagree: %+v", got)
		}
		for range 2 {
			if got := annotate(fail.ID, reason); got != http.StatusOK {
				t.Fatalf("record or retry the supersession: status=%d, want 200", got)
			}
		}
		if got := annotate(fail.ID, "A different reason."); got != http.StatusConflict {
			t.Fatalf("replace the recorded reason: status=%d, want 409", got)
		}
		var events int
		err = rig.rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where issue_key = $1 and type = 'result.superseded'
				and payload->>'result_id' = $2 and payload->>'supersedes' = $3`,
			rig.issue, pass.ID, fail.ID).Scan(&events)
		if err != nil || events != 1 {
			t.Fatalf("supersession wake events = %d, err=%v, want one after the original write and retry", events, err)
		}
		check := checkOf(t, readResults(t, rig.rig.handler, rig.issue), "c9")
		if len(check.Results) != 2 || check.Results[0].ID != pass.ID || check.Results[1].ID != fail.ID {
			t.Fatalf("results = %+v, want both measurements in recorded order", check.Results)
		}
		recovery, original := check.Results[0], check.Results[1]
		if recovery.Retracted != nil || original.Retracted != nil || original.Verdict != "fail" ||
			recovery.Verdict != "pass" || original.Supersession != nil || recovery.Supersession == nil ||
			recovery.Supersession.Supersedes != fail.ID || recovery.Supersession.Reason != reason ||
			recovery.Supersession.Actor.ID != "alice" ||
			recovery.Supersession.EarlierContext.Branch != "main" || recovery.Supersession.LaterContext.Branch != "main" ||
			recovery.Supersession.EarlierContext.Environment != "Original gateway" ||
			recovery.Supersession.LaterContext.Environment != "Repaired gateway" {
			t.Fatalf("the recorded measurements are %+v, want two intact measurements and the reason on the recovery", check.Results)
		}
		if got := rig.stands(t, "c9"); got.Answer != "yes" || !slices.Equal(got.Results, []string{pass.ID}) {
			t.Fatalf("c9 answers %+v after supersession, want the recovery alone", got)
		}
		url := withAsOf(t, "/api/v1/issues/"+rig.issue+"/results", before)
		history := dispatchRequest(t, rig.rig.handler, http.MethodGet, url, nil, "alice")
		if history.Code != http.StatusOK {
			t.Fatalf("read results at the earlier cut: status=%d body=%s", history.Code, history.Body.String())
		}
		asOf := checkOf(t, decodeBody[issueResults](t, history), "c9")
		if len(asOf.Results) != 2 || asOf.Results[0].ID != pass.ID || asOf.Results[1].ID != fail.ID ||
			asOf.Results[0].Supersession != nil || asOf.Results[1].Retracted != nil {
			t.Fatalf("at the earlier cut both original results should appear without the later annotation: %+v", asOf.Results)
		}
	})
	t.Run("retraction still removes a result from consideration", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
			resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		annotateTestResult(t, rig.rig.handler, pass, fail)
		response := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+pass+"/state",
			map[string]any{"state": "retracted", "reason": "The replay used the wrong input."}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("retract the later pass: status=%d body=%s", response.Code, response.Body.String())
		}
		check := checkOf(t, readResults(t, rig.rig.handler, rig.issue), "c9")
		if len(check.Results) != 2 || check.Results[0].ID != pass || check.Results[0].Retracted == nil ||
			check.PassStands.Answer != "no" || !slices.Equal(check.PassStands.Results, []string{fail}) {
			t.Fatalf("the retracted pass should remain readable and the original fail should count: %+v", check)
		}
	})
	t.Run("three commits", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.record(t, "c9", "tester", "pass", branchNewestX)
		rig.record(t, "c9", "tester", "fail", branchNewestY)
		atZ := rig.record(t, "c9", "tester", "pass", branchNewestZ)
		if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Reason != "" || !slices.Equal(got.Roles, []string{"tester"}) ||
			!slices.Equal(got.Results, []string{atZ}) || got.Commit != branchNewestZ {
			t.Fatalf("c9 answers %+v, want yes from tester, decided by the pass at Z %s", got, atZ)
		}
	})
	t.Run("default_branch", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.record(t, "d9", "tester", "pass", branchNewestX)
		atY := rig.record(t, "d9", "tester", "fail", branchNewestY)
		if got := rig.stands(t, "d9"); got.Answer != "no" || got.Reason != "fail" ||
			!slices.Equal(got.Results, []string{atY}) || got.Commit != branchNewestY {
			t.Fatalf("d9 answers %+v, want no for fail, decided by the fail at Y %s", got, atY)
		}
	})
	t.Run("newest not placed", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.record(t, "c9", "tester", "pass", branchNewestC)
		atW := rig.record(t, "c9", "tester", "fail", branchNewestW)
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "not_placed" ||
			!slices.Equal(got.Results, []string{atW}) || got.Commit != branchNewestW {
			t.Fatalf("c9 answers %+v, want unknown for not_placed, as Dispatch could not place the newest result %s", got, atW)
		}
	})
}

func TestSupersessionRequiresIndependentAuthentication(t *testing.T) {
	t.Parallel()
	options, github := afterMergeGitHubOptions(t, nil)
	github.carry("main", headCommit)
	rig := newBrokerTokenRigOn(t, options)
	issue := issueInRepository(t, rig.handler, brokerTestProject, "acme/widgets", "Independent result review")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", branchNewestChecks)
	earlier := recordResultAsSession(t, rig.handler, issue.Key, "ses-earlier",
		resultBody("c9", "fail", headCommit, map[string]any{"failed": 1, "run_branch": "main"}))

	writer := newBrokerCaller(t)
	const writerToken = "result-writer"
	rig.broker.Says(writerToken, liveNamedToken(writer.jkt))
	recording := rig.serve(writer.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", writerToken,
		resultBody("c9", "pass", headCommit, map[string]any{"run_branch": "main"})))
	if recording.Code != http.StatusCreated {
		t.Fatalf("record the writer's result: %d %s", recording.Code, recording.Body.String())
	}
	later := decodeBody[recordedResult](t, recording).Result
	requireSessionProven(t, "the later result's actor", later.Actor, true)

	const explanation = "The replay used the same branch after the gateway recovered."
	path := "/api/v2/results/" + later.ID + "/supersession"
	const countKey = `select count(*) from request_keys where idempotency_key = $1`
	const countClaims = `select case when is_called then last_value else 0 end from supersession_key_claims`
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create sequence supersession_key_claims;
		create function count_supersession_key_claim() returns trigger language plpgsql as $$
		begin
			perform nextval('supersession_key_claims');
			return new;
		end;
		$$;
		create trigger count_supersession_key_claim before insert on request_keys for each row
			when (new.idempotency_key like 'supersession-%')
			execute function count_supersession_key_claim();
	`); err != nil {
		t.Fatalf("track insert attempts for supersession request keys: %v", err)
	}
	for _, scenario := range []struct {
		name           string
		resolvedCaller bool
	}{
		{"session_named_by_the_shared_bearer", false},
		{"resolved_session_without_proof", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			const session = "ses_0000000000bb"
			body := supersessionBody(earlier.ID, explanation)
			body["actor"] = map[string]string{"kind": "session", "id": session}
			request := newDispatchRequest(t, http.MethodPut, path, body, "")
			key := "supersession-" + scenario.name
			request.Header.Set("Idempotency-Key", key)
			if scenario.resolvedCaller {
				control := newDispatchRequest(t, http.MethodPut, path, body, "")
				control.Header.Set("Idempotency-Key", key)
				if got := rig.serve(control); got.Code != http.StatusUnauthorized {
					t.Fatalf("without the resolved caller, got %d %s, want 401", got.Code, got.Body.String())
				}
				caller := resolvedCaller{actor: model.Actor{
					Kind: "session", ID: session, Credential: &model.Credential{Session: session},
				}}
				request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, caller))
			} else {
				request.Header.Set("Authorization", "Bearer agent-token")
			}
			response := rig.serve(request)
			if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != "RESULT_SUPERSESSION_FORBIDDEN" {
				t.Fatalf("the caller without session proof got %d %s, want 403 RESULT_SUPERSESSION_FORBIDDEN", response.Code, response.Body.String())
			}
			if got := response.Header().Get("Idempotency-Key"); got != key {
				t.Errorf("the refusal echoed key %q, want %q", got, key)
			}
			if got := countRows(t, rig.database, countKey, key); got != 0 {
				t.Errorf("the refusal left %d request-key rows, want 0", got)
			}
			if got := countRows(t, rig.database, countClaims); got != 0 {
				t.Errorf("the refusal tried to claim a key %d times, want 0", got)
			}
		})
	}
	response := rig.serve(writer.presenting(t, http.MethodPut, path, writerToken, supersessionBody(earlier.ID, explanation)))
	if response.Code != http.StatusForbidden {
		t.Fatalf("a proved writer reviewed its own measurement: %d %s, want 403", response.Code, response.Body.String())
	}
	claimed := supersessionBody(earlier.ID, explanation)
	claimed["actor"] = map[string]string{"kind": "session", "id": "ses-false-reviewer"}
	response = rig.serve(writer.presenting(t, http.MethodPut, path, writerToken, claimed))
	if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("a proved writer asserted another session: %d %s, want 403 ACTOR_SESSION_MISMATCH", response.Code, response.Body.String())
	}
	response = dispatchRequest(t, rig.handler, http.MethodPut, path, supersessionBody(earlier.ID, explanation), brokerTestPerson)
	if response.Code != http.StatusForbidden {
		t.Fatalf("the writer's authenticated owner reviewed its own measurement: %d %s, want 403", response.Code, response.Body.String())
	}

	reviewer := newBrokerCaller(t)
	const reviewerToken = "independent-result-reviewer"
	reviewerIdentity := liveNamedToken(reviewer.jkt)
	reviewerIdentity.Session, reviewerIdentity.Person = "ses_0000000000bb", "bob"
	rig.broker.Says(reviewerToken, reviewerIdentity)
	attestation := supersessionBody(earlier.ID, explanation)
	attestation["attest_legacy_branches"] = true
	const key = "supersession-attestation"
	request := reviewer.presenting(t, http.MethodPut, path, reviewerToken, attestation)
	request.Header.Set("Idempotency-Key", key)
	response = rig.serve(request)
	if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != "RESULT_SUPERSESSION_FORBIDDEN" {
		t.Fatalf("a distinct authenticated session submitted an attestation: %d %s, want 403 for a non-person", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Idempotency-Key"); got != key {
		t.Errorf("refused attestation echoed Idempotency-Key %q, want %q", got, key)
	}
	if got := countRows(t, rig.database, countKey, key); got != 0 {
		t.Errorf("refused attestation left %d request key rows, want 0", got)
	}
	if got := countRows(t, rig.database, countClaims); got != 0 {
		t.Errorf("refusing the attestation tried to claim a key %d times, want 0", got)
	}
	request = reviewer.presenting(t, http.MethodPut, path, reviewerToken, supersessionBody(earlier.ID, explanation))
	request.Header.Set("Idempotency-Key", key)
	response = rig.serve(request)
	if response.Code != http.StatusOK {
		t.Fatalf("the distinct proved reviewer was refused: %d %s", response.Code, response.Body.String())
	}
	if got := countRows(t, rig.database, countKey, key); got != 1 {
		t.Fatalf("accepted supersession left %d request key rows, want 1", got)
	}
	if got := countRows(t, rig.database, countClaims); got != 1 {
		t.Fatalf("accepting the same key triggered %d claim attempts, want 1", got)
	}
}

func TestSupersessionRejectsARecorderSwitchingToSharedBearer(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-gateway-failure",
		resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "git switch main && check-gateway"}))
	posted := dispatchRequest(t, rig.rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
		resultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway"}), "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("record the operator's authenticated pass: %d %s", posted.Code, posted.Body.String())
	}
	const reason = "The gateway recovered and the repeated measurement passed."
	authored := decodeBody[recordedResult](t, posted).Result
	refused := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+authored.ID+"/supersession",
		supersessionBody(fail.ID, reason), "alice")
	if refused.Code != http.StatusForbidden {
		t.Fatalf("self-review of the authenticated pass returned %d, want 403", refused.Code)
	}
	shared := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-alice-shared-bearer",
		resultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway --replay"}))
	claimed := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+shared.ID+"/supersession",
		supersessionBody(fail.ID, reason), "alice")
	stands := rig.stands(t, "c9")
	if claimed.Code != http.StatusForbidden || stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("after the shared-bearer pass, cookie annotation returned %d and pass_stands=%s/%s, want 403 and unknown/pass_and_fail",
			claimed.Code, stands.Answer, stands.Reason)
	}
}

func TestSupersessionRejectsARelabelledRunBranch(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	rig.rig.github.carry("release", branchNewestC)
	post := func(actor, verdict, branch string) string {
		t.Helper()
		fields := map[string]any{"run": "git switch " + branch + " && check-gateway"}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		response := dispatchRequest(t, rig.rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
			resultBody("c9", verdict, branchNewestC, fields), actor)
		if response.Code != http.StatusCreated {
			t.Fatalf("record the %s run on %s: %d %s", verdict, branch, response.Code, response.Body.String())
		}
		return decodeBody[recordedResult](t, response).Result.ID
	}
	earlier, later := post("alice", "fail", "main"), post("bob", "pass", "release")
	path := "/api/v2/results/" + later + "/supersession"
	const reason = "The gateway recovered and the repeated measurement passed."
	crossBranch := supersessionBody(earlier, reason)
	crossBranch["later_context"] = map[string]string{"branch": "release", "environment": "Repaired gateway"}
	if response := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, crossBranch, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("the cross-branch declaration returned %d, want 400", response.Code)
	}
	relabelled := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, supersessionBody(earlier, reason), "alice")
	stands := rig.stands(t, "c9")
	if relabelled.Code != http.StatusBadRequest || stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("declaring both runs as main returned %d and pass_stands=%s/%s, want 400 and unknown/pass_and_fail for a recorded release run",
			relabelled.Code, stands.Answer, stands.Reason)
	}
	conflicting := dispatchRequest(t, rig.rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
		resultBody("c9", "pass", branchNewestC, map[string]any{
			"run": "git switch release && check-gateway", "run_branch": "main",
		}), "bob")
	if conflicting.Code != http.StatusBadRequest {
		t.Fatalf("recording accepted a branch that disagrees with the run: %d %s", conflicting.Code, conflicting.Body.String())
	}
}

func TestSupersessionCanUseLegacyRecordedBranchWithoutVerifiedWriter(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-legacy-run",
		resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "git switch main && check-gateway"}))
	pass := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-legacy-run",
		resultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway --replay"}))
	if _, err := rig.rig.database.Pool.Exec(t.Context(), `
		update check_results set recorded_at = null, run_branch = '' where id in ($1, $2)`, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	annotateTestResult(t, rig.rig.handler, pass.ID, fail.ID)
	if got := rig.stands(t, "c9"); got.Answer != "yes" || !slices.Equal(got.Results, []string{pass.ID}) {
		t.Fatalf("the person-reviewed legacy pair with a recorded run branch answers %+v, want yes", got)
	}
}

func TestBET2750ArchivedResultsRequireSignedInBranchAttestation(t *testing.T) {
	t.Parallel()
	const (
		commit = "cdea829fc8dd3c9639ce3aae01071b29f284c3fe"
		failID = "aa9e1558-8673-4155-8cd3-c091f3956a1d"
		passID = "ce1c4a58-04c0-4f18-856f-a1d26f17f4d1"
		reason = "The gateway repair changed the response from 403 to 429."
	)
	rig := newBranchNewestRigAt(t, commit)
	check := checkOf(t, readResults(t, rig.rig.handler, rig.issue), "c9")
	_, err := rig.rig.database.Pool.Exec(t.Context(), `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, failed, verdict, session, actor, created_at, recorded_at, run_branch)
		values
			($1, $3, $3, $4, 'c9', $5, $6, '', $7, 1, 'fail', 'ses-archived-failure',
				'{"kind":"session","id":"ses-archived-failure","proven":true}', '2026-12-25T20:41:44.758749Z', null, ''),
			($2, $3, $3, $4, 'c9', $5, $6, '', $7, 0, 'pass', 'ses-archived-recovery',
				'{"kind":"session","id":"ses-archived-recovery","proven":true}', '2026-12-25T21:10:23.008225Z', null, '')`,
		failID, passID, rig.issue, check.ArtifactID, check.Version, check.SHA256, commit)
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
		got.Commit != commit || !slices.Equal(got.Results, []string{passID, failID}) {
		t.Fatalf("the archived pair answers %+v before review, want unknown/pass_and_fail naming both original results", got)
	}
	before := settledResultsCut(t, rig.rig.database, rig.rig.served)
	path := "/api/v2/results/" + passID + "/supersession"
	t.Run("no explicit attestation", func(t *testing.T) {
		response := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, supersessionBody(failID, reason), "alice")
		if response.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, response).Code != "RESULT_SUPERSESSION_INPUT" {
			t.Errorf("historical branch labels without attestation: %d %s, want 400 RESULT_SUPERSESSION_INPUT", response.Code, response.Body.String())
		}
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("the unreviewed historical pair answers %+v, want unknown/pass_and_fail", got)
		}
	})
	t.Run("a commit name is not a branch attestation", func(t *testing.T) {
		body := supersessionBody(failID, reason)
		body["attest_legacy_branches"] = true
		body["earlier_context"] = map[string]string{"branch": commit, "environment": "Original gateway"}
		body["later_context"] = map[string]string{"branch": commit, "environment": "Repaired gateway"}
		response := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, body, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("the attestation used the commit as a branch: %d %s, want 400", response.Code, response.Body.String())
		}
	})
	t.Run("person attests the archived branches", func(t *testing.T) {
		body := supersessionBody(failID, reason)
		body["attest_legacy_branches"] = true
		response := dispatchRequest(t, rig.rig.handler, http.MethodPut, path, body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("signed-in person's attestation of the historical pair: %d %s, want 200", response.Code, response.Body.String())
		}
		record := decodeBody[displaymodel.CheckResultSupersession](t, response)
		if !record.LegacyBranchesAttested {
			t.Fatalf("the write has no recorded branch attestation: %s", response.Body.String())
		}
		read := checkOf(t, readResults(t, rig.rig.handler, rig.issue), "c9")
		if len(read.Results) != 2 || read.Results[0].ID != passID || read.Results[1].ID != failID ||
			read.Results[0].RunBranch != "" || read.Results[1].RunBranch != "" ||
			read.Results[0].Retracted != nil || read.Results[1].Retracted != nil {
			t.Fatalf("the archived rows must keep their IDs, blank branches and unretracted state: %+v", read.Results)
		}
		link := read.Results[0].Supersession
		if link == nil || !link.LegacyBranchesAttested || link.Supersedes != failID || link.Reason != reason ||
			link.Actor.Kind != "user" || link.Actor.ID != "alice" || !link.Actor.Proven ||
			link.EarlierContext.Branch != "main" || link.LaterContext.Branch != "main" {
			t.Fatalf("the recorded attestation does not attribute both branches to alice: %+v", link)
		}
		if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Commit != commit || !slices.Equal(got.Results, []string{passID}) {
			t.Fatalf("the attested archived pair answers %+v, want yes from the original recovery", got)
		}
		history := dispatchRequest(t, rig.rig.handler, http.MethodGet,
			withAsOf(t, "/api/v1/issues/"+rig.issue+"/results", before), nil, "alice")
		if history.Code != http.StatusOK {
			t.Fatalf("read the pair before the attestation: %d %s", history.Code, history.Body.String())
		}
		past := checkOf(t, decodeBody[issueResults](t, history), "c9")
		if len(past.Results) != 2 || past.Results[0].ID != passID || past.Results[1].ID != failID ||
			past.Results[0].Supersession != nil || past.Results[0].Verdict != "pass" ||
			past.Results[1].Verdict != "fail" || past.PassStands.Answer != "" {
			t.Fatalf("before the attestation, want both original verdicts and no current comparison: %+v", past)
		}
	})
}

func TestBranchAttestationCannotFillFreshMeasurementBranches(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"fail", "pass"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			rig := newBranchNewestRig(t)
			record := func(verdict string) string {
				t.Helper()
				fields := map[string]any{"run_branch": "main"}
				if verdict == missing {
					delete(fields, "run_branch")
				}
				if verdict == "fail" {
					fields["failed"] = 1
				}
				return recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
					resultBody("c9", verdict, branchNewestC, fields)).ID
			}
			fail, pass := record("fail"), record("pass")
			body := supersessionBody(fail, "The gateway repair changed the response from 403 to 429.")
			body["attest_legacy_branches"] = true
			response := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession", body, "alice")
			if response.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, response).Code != "RESULT_SUPERSESSION_INPUT" {
				t.Fatalf("attest to the fresh %s branch: %d %s, want 400 for missing run branch", missing, response.Code, response.Body.String())
			}
			if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
				t.Fatalf("the fresh pair with a missing branch answers %+v, want unknown/pass_and_fail", got)
			}
		})
	}
}

func TestLegacySupersessionRejectsATagAndPlacesAgainstTheExactBranch(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
		resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1}))
	pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
		resultBody("c9", "pass", branchNewestC, nil))
	if _, err := rig.rig.database.Pool.Exec(t.Context(), `
		update check_results set recorded_at = null where id in ($1, $2)`, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
		t.Fatalf("the unannotated pair must be placed on main before it moves: %+v", got)
	}
	rig.rig.github.shadowBranchWithTag("main", branchNewestX, branchNewestH)
	path := "/api/v2/results/" + pass.ID + "/supersession"
	const reason = "The gateway repair changed the response from 403 to 429."
	attest := func(branch string) *httptest.ResponseRecorder {
		t.Helper()
		body := supersessionBody(fail.ID, reason)
		body["attest_legacy_branches"] = true
		body["earlier_context"] = map[string]string{"branch": branch, "environment": "Original gateway"}
		body["later_context"] = map[string]string{"branch": branch, "environment": "Repaired gateway"}
		return dispatchRequest(t, rig.rig.handler, http.MethodPut, path, body, "alice")
	}
	if reply := attest("refs/tags/main"); reply.Code != http.StatusBadRequest {
		t.Errorf("the tag took the annotation slot: %d %s, want 400", reply.Code, reply.Body.String())
	}
	reply := attest("main")
	if reply.Code != http.StatusOK {
		t.Errorf("correcting the annotation to the branch returned %d %s, want 200", reply.Code, reply.Body.String())
	}
	comparesBeforeRead := rig.rig.github.comparesOf(branchNewestX, branchNewestC)
	if comparesBeforeRead == 0 {
		t.Error("the annotation did not check the commit against the exact branch head")
	}
	if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Commit != branchNewestC ||
		!slices.Equal(got.Results, []string{pass.ID}) {
		t.Errorf("the tag shadows main's branch head: %+v, want yes from %s", got, pass.ID)
	}
	if got := rig.rig.github.comparesOf(branchNewestX, branchNewestC); got == comparesBeforeRead {
		t.Error("the verdict read did not place the result against the exact branch head")
	}

	rig.rig.github.mu.Lock()
	rig.rig.github.heads["main"] = branchNewestH
	rig.rig.github.carries["main"] = []string{branchNewestH}
	rig.rig.github.tags["main"] = branchNewestX
	rig.rig.github.mu.Unlock()
	if got := rig.stands(t, "c9"); got.Answer == "yes" {
		t.Errorf("the recovery still stands after main moved off its commit: %+v", got)
	}
	if got := rig.rig.github.comparesOf(branchNewestH, branchNewestC); got != 1 {
		t.Errorf("the verdict checked recovery against the moved head %d times, want once", got)
	}
}

func TestSupersessionChecksGitHubBeforeTakingTheIssueLock(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
		resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"}))
	pass := recordBranchResultAsPerson(t, rig.rig.handler, rig.issue, "bob",
		resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"}))

	reachedGitHub := make(chan struct{})
	ctx := testwait.Context(t)
	gate, releaseGitHub := context.WithCancel(ctx)
	defer releaseGitHub()
	rig.rig.github.mu.Lock()
	rig.rig.github.beforeExactBranch = func() {
		close(reachedGitHub)
		<-gate.Done()
	}
	rig.rig.github.mu.Unlock()
	pending := startRequest(func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession",
			supersessionBody(fail.ID, "The repaired environment passed the same check."), "alice")
	})
	select {
	case <-reachedGitHub:
	case <-pending.done:
		t.Fatalf("annotation finished before checking GitHub: %s", pending)
	case <-ctx.Done():
		t.Fatal("the annotation did not reach GitHub")
	}

	taken, err := store.TryLockOwners(ctx, rig.rig.database.Pool, store.IssueOwner(rig.issue))
	if err != nil {
		t.Fatal(err)
	}
	if len(taken) != 1 {
		t.Fatal("the annotation held the issue lock while waiting for GitHub")
	}
	requireTaken(t, "retract the earlier result while GitHub is waiting",
		retractAsPerson(t, rig.rig.handler, fail.ID, "The measurement was retracted while review was in progress."), http.StatusCreated)
	releaseGitHub()
	select {
	case <-pending.done:
	case <-ctx.Done():
		t.Fatal("the annotation did not finish after GitHub answered")
	}
	if code, _ := refusalOf(t, pending.response); pending.response.Code != http.StatusConflict || code != "RESULT_RETRACTED" {
		t.Fatalf("annotation of a result retracted during branch verification: %s, want 409 RESULT_RETRACTED", pending)
	}
}

func TestDispositionCheckClosesAfterAnIndependentSameHeadRecovery(t *testing.T) {
	t.Parallel()
	const check = "delivery-head"
	const branch = "main"
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "Disposition leaves its agreed check required", `
:::check{#delivery-head when="default_branch"}
The disposition preserves the original attempt and all agreed verification.
:::

:::check{#other-check when="default_branch"}
A different observation cannot answer the disposition check.
:::
`)
	rig.github.carry(branch, branchNewestC)
	rig.github.setPull(31, afterMergePull(issue, 31, branchNewestH, "legion/work", branch, branchNewestC, "2026-11-20T12:00:00Z"), 0)
	writeHeadOnBase(t, rig.database, "acme/widgets", 31, branchNewestH, "merged", issue, branch)

	record := func(actor, id, verdict string) displaymodel.CheckResult {
		t.Helper()
		fields := map[string]any{"run_branch": branch, "run": "Run the disposition verification at the delivered revision."}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		result := recordBranchResultAsPerson(t, rig.handler, issue, actor, resultBody(id, verdict, branchNewestC, fields))
		if result.Actor.Kind != "user" || result.Actor.ID != actor || !result.Actor.Proven {
			t.Fatalf("result %s actor = %+v, want the authenticated writer %s", result.ID, result.Actor, actor)
		}
		t.Logf("result write accepted: %s %s by %s at %s", verdict, result.ID, actor, result.CommitSHA)
		return result
	}
	record("alice", "other-check", "pass")
	close := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue+"/status-writes", map[string]any{
			"status": "done", "expected_sequence": issueLastSeq(t, rig.database, issue), "write_id": uuid.NewString(),
		}, "alice")
	}
	hold := func(reason string) {
		t.Helper()
		reply := close()
		closeCheckRefusal(t, reply, http.StatusConflict, closeCheckNotPassing, reason)
		closeCheckStatus(t, rig.database, issue, "triage", false)
		t.Logf("close refused: %d %s", reply.Code, reason)
	}
	hold(check + " (no, no_result)")
	fail := record("alice", check, "fail")
	hold(check + " (no, fail)")
	pass := record("bob", check, "pass")
	hold(check + " (unknown, pass_and_fail)")

	annotate := func(actor, earlier string) *httptest.ResponseRecorder {
		t.Helper()
		body := supersessionBody(earlier, "The independent rerun passed after the test environment recovered.")
		body["earlier_context"] = map[string]string{"branch": branch, "environment": "Original environment"}
		body["later_context"] = map[string]string{"branch": branch, "environment": "Repaired environment"}
		return dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", body, actor)
	}
	if reply := annotate("bob", fail.ID); reply.Code != http.StatusForbidden {
		t.Fatalf("the recovery writer tried to clear their own result: %d %s, want 403", reply.Code, reply.Body.String())
	}
	t.Log("self-clear refused: 403")
	other := record("alice", "other-check", "pass")
	if reply := annotate("alice", other.ID); reply.Code != http.StatusBadRequest {
		t.Fatalf("a result of another check was accepted as the earlier measurement: %d %s, want 400", reply.Code, reply.Body.String())
	}
	t.Log("different check refused: 400")
	before := settledResultsCut(t, rig.database, rig.served)
	reply := annotate("alice", fail.ID)
	if reply.Code != http.StatusOK {
		t.Fatalf("independent same-head annotation: %d %s, want 200", reply.Code, reply.Body.String())
	}
	link := decodeBody[displaymodel.CheckResultSupersession](t, reply)
	if link.Supersedes != fail.ID || !link.Actor.Proven || link.Actor.ID != "alice" || link.LaterContext.Branch != branch {
		t.Fatalf("annotation = %+v, want independent actor, earlier result and exact branch", link)
	}
	t.Logf("independent annotation accepted: %d, %s replaces %s", reply.Code, pass.ID, fail.ID)
	assertPair := func(results []displaymodel.CheckResult, annotated bool) {
		t.Helper()
		if len(results) != 2 || results[0].ID != pass.ID || results[0].Verdict != "pass" ||
			results[1].ID != fail.ID || results[1].Verdict != "fail" || results[1].Supersession != nil ||
			results[0].Retracted != nil || results[1].Retracted != nil || (results[0].Supersession != nil) != annotated {
			t.Fatalf("result history (annotation expected %t) = %+v, want both original verdicts", annotated, results)
		}
	}
	history := dispatchRequest(t, rig.handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+issue+"/results", before), nil, "alice")
	requireTaken(t, "read the cut before the annotation", history, http.StatusOK)
	assertPair(checkOf(t, decodeBody[issueResults](t, history), check).Results, false)
	current := checkOf(t, readResults(t, rig.handler, issue), check)
	assertPair(current.Results, true)
	if current.PassStands.Answer != "yes" || current.PassStands.Commit != branchNewestC ||
		!slices.Equal(current.PassStands.Results, []string{pass.ID}) {
		t.Errorf("disposition verdict after annotation: %+v, want yes from the same-head recovery", current.PassStands)
	}
	reply = close()
	if reply.Code != http.StatusOK {
		t.Errorf("verified close after independent same-head recovery: %d %s, want 200", reply.Code, reply.Body.String())
		return
	}
	closeCheckStatus(t, rig.database, issue, "done", true)
	t.Logf("verified close accepted: %d, issue %s is done", reply.Code, issue)
	assertPair(checkOf(t, readResults(t, rig.handler, issue), check).Results, true)
	t.Logf("history retained after close: pass %s and failure %s, both unretracted", pass.ID, fail.ID)
}
