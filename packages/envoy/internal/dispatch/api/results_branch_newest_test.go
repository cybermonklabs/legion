package api

import (
	"net/http"
	"slices"
	"testing"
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
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A check of the deploy", branchNewestChecks)
	rig.github.carry("main", branchNewestC, branchNewestX, branchNewestY, branchNewestZ)
	rig.github.hold(branchNewestC, branchNewestX, branchNewestY, branchNewestZ)
	rig.github.fail(branchNewestW)
	rig.github.setPull(31, afterMergePull(issue, 31, branchNewestH, "legion/"+issue, "main", branchNewestC, "2026-11-20T12:00:00Z"), 0)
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

func TestTheNewestResultDecidesACheckComparedWithABranch(t *testing.T) {
	t.Parallel()
	t.Run("a pass then two fails", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.record(t, "c9", "tester", "pass", branchNewestC)
		rig.record(t, "c9", "tester", "fail", branchNewestC)
		newer := rig.record(t, "c9", "tester", "fail", branchNewestC)
		if got := rig.stands(t, "c9"); got.Answer != "no" || got.Reason != "fail" ||
			!slices.Equal(got.Results, []string{newer}) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want no for the newest failure %s at %s", got, newer, branchNewestC)
		}
	})
	t.Run("a fail then a pass", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := rig.record(t, "c9", "tester", "fail", branchNewestC)
		pass := rig.record(t, "c9", "tester", "pass", branchNewestC)
		if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Reason != "" ||
			!slices.Equal(got.Results, []string{pass}) || got.Commit != branchNewestC {
			t.Fatalf("pass_stands=%s reason=%s results=%v, want yes from recovery %s after failure %s at %s",
				got.Answer, got.Reason, got.Results, pass, fail, branchNewestC)
		}
	})
	t.Run("same recorded time", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := rig.record(t, "c9", "tester", "fail", branchNewestC)
		pass := rig.record(t, "c9", "tester", "pass", branchNewestC)
		_, err := rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set created_at = (select created_at from check_results where id = $1)
			where id = $2`, fail, pass)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{fail, pass}
		slices.Sort(want)
		got := rig.stands(t, "c9")
		slices.Sort(got.Results)
		if got.Answer != "unknown" || got.Reason != "same_recorded_time" ||
			!slices.Equal(got.Results, want) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want unknown and both tied results %v", got, want)
		}
		annotation := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession",
			map[string]any{"supersedes": fail, "reason": "Same-time records cannot supersede each other."}, "alice")
		if annotation.Code != http.StatusBadRequest {
			t.Fatalf("annotate a tied result: status=%d body=%s", annotation.Code, annotation.Body.String())
		}
	})
	t.Run("superseded failure stays readable", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		other := rig.record(t, "d9", "tester", "pass", branchNewestC)
		fail := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-failed-run",
			resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "observed": "Gateway returned 403."}))
		pass := recordResultAsSession(t, rig.rig.handler, rig.issue, "ses-recovery-run",
			resultBody("c9", "pass", branchNewestC, map[string]any{"observed": "Gateway returned 429 with Retry-After."}))
		before := settledResultsCut(t, rig.rig.database, rig.rig.served)
		invalidID := dispatchRequest(t, rig.rig.handler, http.MethodPut, "/api/v2/results/not-a-result/supersession",
			map[string]any{"supersedes": fail.ID, "reason": "A valid explanation for a missing result."}, "alice")
		if invalidID.Code != http.StatusNotFound {
			t.Errorf("supersede a malformed result ID: status=%d body=%s, want 404", invalidID.Code, invalidID.Body.String())
		}
		const reason = "The gateway was fixed before the isolated replay."
		path := "/api/v2/results/" + pass.ID + "/supersession"
		annotate := func(session, earlier, why string) int {
			t.Helper()
			response := bearerRequest(t, rig.rig.handler, http.MethodPut, path, map[string]any{
				"actor": map[string]any{"kind": "session", "id": session}, "supersedes": earlier, "reason": why,
			})
			t.Logf("annotate as %s: %d %s", session, response.Code, response.Body.String())
			return response.Code
		}
		if got := annotate("ses-failed-run", fail.ID, reason); got != http.StatusForbidden {
			t.Fatalf("another lane annotates the recovery: status=%d, want 403", got)
		}
		if got := annotate("ses-recovery-run", fail.ID, " "); got != http.StatusBadRequest {
			t.Fatalf("blank supersession reason: status=%d, want 400", got)
		}
		if got := annotate("ses-recovery-run", other, reason); got != http.StatusBadRequest {
			t.Fatalf("another check is accepted as a predecessor: status=%d, want 400", got)
		}
		_, err := rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'production', check_program = 'gateway' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := annotate("ses-recovery-run", fail.ID, reason); got != http.StatusBadRequest {
			t.Fatalf("a different measured subject is accepted as a predecessor: status=%d, want 400", got)
		}
		_, err = rig.rig.database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'code', check_program = '' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if got := annotate("ses-recovery-run", fail.ID, reason); got != http.StatusOK {
				t.Fatalf("record or retry the supersession: status=%d, want 200", got)
			}
		}
		if got := annotate("ses-recovery-run", fail.ID, "A different reason."); got != http.StatusConflict {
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
			recovery.Supersession.Supersedes != fail.ID || recovery.Supersession.Reason != reason {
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
		fail := rig.record(t, "c9", "tester", "fail", branchNewestC)
		pass := rig.record(t, "c9", "tester", "pass", branchNewestC)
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
