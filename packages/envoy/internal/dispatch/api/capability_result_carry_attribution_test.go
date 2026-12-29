package api

import (
	"net/http"
	"sync/atomic"
	"testing"
)

func TestCapabilityCarryUsesTheWritersStoredPullRequestAttribution(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	const ownRepo = "acme/matrix-records"
	for _, row := range []struct {
		name, repo, readVia, state, commitRepo string
		ownHeldBoth, mixed, denied             bool
	}{
		{name: "linked-former-heads", repo: "acme/a-carry-linked", state: "open", commitRepo: "acme/a-carry-linked"},
		{name: "first-repository-wins", repo: "acme/a-carry-linked", state: "open", commitRepo: "acme/a-carry-linked", ownHeldBoth: true},
		{name: "parent-former-heads", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open"},
		{name: "merged-linked-former-heads", repo: "acme/a-carry-linked", state: "merged", commitRepo: "acme/a-carry-linked"},
		{name: "closed-unmerged", repo: "acme/a-carry-linked", state: "closed", denied: true},
		{name: "parent-head-and-fork-history", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open", mixed: true, denied: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			family := capabilityMatrixFamilies["records"]
			family.options = func(t *testing.T) testServerOptions { return matrixRecordsServers(t, &calls) }
			rig := newCapabilityMatrixRig(t, family, "browser")
			issue := matrixRecord(matrixCarryResults)
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				head, previous, credited := formerC, formerA, ""
				if row.readVia != "" {
					credited = issue
				}
				if row.mixed {
					head, previous = formerB, formerE
					seedExec(t, twin.database, "the fork's current head", `insert into pull_request_heads
						(repo, number, head_sha, state, issue_key, event_at)
						values ($1, 80, $2, 'open', $3, now())`, ownRepo, formerD, issue)
					seedExec(t, twin.database, "the fork's former head", `insert into pull_request_former_heads
						(repo, number, head_sha, event_at) values ($1, 80, $2, now())`, ownRepo, formerA)
				}
				seedExec(t, twin.database, "the attributed pull request", `insert into pull_request_heads
					(repo, number, head_sha, state, issue_key, read_via, event_at)
					values ($1, 80, $2, $3, nullif($4, ''), nullif($5, ''), now())`,
					row.repo, head, row.state, credited, row.readVia)
				seedExec(t, twin.database, "the attributed pull request's former heads", `insert into pull_request_former_heads
					(repo, number, head_sha, event_at) select $1, 80, unnest($2::text[]), now()`,
					row.repo, []string{previous, formerB})
				if row.readVia == "" {
					seedExec(t, twin.database, "the issue's linked pull request", `insert into issue_external_links
						(issue_key, url, kind) values ($1, $2, 'url')`, issue, "https://github.com/"+row.repo+"/pull/80")
				}
				if row.ownHeldBoth {
					seedExec(t, twin.database, "the issue repository's competing former head", `insert into pull_request_former_heads
						(repo, number, head_sha, event_at) values ($1, 700, $2, now())`, ownRepo, formerB)
				}
			}
			targets := map[string]string{"issue": issue}
			policy := map[string]any{"check": matrixCarryCheck, "commit": formerB, "carried_from": formerA, "reason": carryReason}
			before := calls.Load()
			response, _ := rig.tracedSend(t, rig.class, capabilityRequest(rig.class, "dispatch_result", targets, policy))
			if got := calls.Load() - before; got != 0 {
				t.Fatalf("the stored carry capability made %d GitHub requests, want none", got)
			}
			answer := decodeBody[capabilityAnswerForTest](t, response)
			step := oneStep(t, row.name, answer)
			want := wantAllowed()
			if row.denied {
				want = wantDenied("CARRY_SOURCE_NOT_IN_PULL_REQUEST")
			}
			if answer.Decision != want.verdict || len(answer.Gaps) != 0 || step.Verdict != want.verdict ||
				step.Code != want.code || step.Reason != "" || step.Input != "" ||
				step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/result-carries" ||
				step.Path != "/api/v2/issues/"+issue+"/result-carries" {
				t.Fatalf("the carry capability answered %+v, want %s", answer, want)
			}
			call := rig.makeCall(t, rig.class, "dispatch_result", callArguments(targets, policy), nil)
			requireStepAsCall(t, row.name, step, call, want)
			status := http.StatusCreated
			if row.denied {
				status = http.StatusConflict
			}
			if call.status != status {
				t.Fatalf("the carry answered %d %s, want %d", call.status, call.body, status)
			}
			if got := calls.Load() - before; got != 0 {
				t.Errorf("the stored carry capability and write made %d GitHub requests, want none", got)
			}
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				wantRows := int64(0)
				if twin == rig.call && !row.denied {
					wantRows = 1
				}
				if got := countRows(t, twin.database, `select count(*) from check_results
					where issue_key = $1 and commit_sha = $2`, issue, formerB); got != wantRows {
					t.Errorf("the carry stored %d results, want %d", got, wantRows)
				}
			}
			if !row.denied {
				var repo, from string
				if err := rig.call.database.Pool.QueryRow(t.Context(), `select coalesce(commit_repo, ''), carried_from
					from check_results where issue_key = $1 and commit_sha = $2`, issue, formerB).Scan(&repo, &from); err != nil {
					t.Fatalf("read the carried result: %v", err)
				}
				if repo != row.commitRepo || from != formerA {
					t.Errorf("the carry stored repository %q and source %q, want %q and %q", repo, from, row.commitRepo, formerA)
				}
			}
		})
	}
}
