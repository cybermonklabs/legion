package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk this package owns over
// an issue's claims reaches a second claim of one role, not the role's own token alone: two claims
// of one issue can hold one role (record.WorkerClaim), a numbered agent `…-implementer-2` beside the
// role's own claim. Each row stores an issue's role's own claim and a second agent's and asserts the
// walk acts on the second claim.
//
// This package's rows are the cancel of a release that did not finish (CancelIssueRelease resumes
// every claim it suspended that is still released, stillReleasedClaims) and the wake that brings one
// claim back (TakePodWake records a resume naming the claim). A row's control narrows that walk's
// read of the claim to the role's own token, which leaves the second claim untouched.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"the cancel resumes the second claim of a role it suspended", cancelResumesSecondClaim},
		{"the wake names the second claim of a role it brings back", wakeNamesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// secondAgentClaimToken is the token of a numbered agent of role on the root issue, the role's
// numbered name `<role>-<n>` (claim.NumberedAgentName): a second claim of the role beside its own
// token (record.WorkerClaim).
func secondAgentClaimToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", rootIssue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", rootIssue, role, err)
	}
	return token
}

// releasedClaimOf is one claim of the root issue the daemon's release left suspended as `released`,
// by its token, with its role, the state a cancel and a wake act on.
func releasedClaimOf(t *testing.T, st *Store, token claim.Token, role claim.Role) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: role, TreeEpoch: 1, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("seed the released claim %s: %v", token, err)
	}
}

// markReleaseTokens is the mark ReleaseIdleIssue leaves for a release whose stops suspended the
// claims tokens, written by hand so the cancel can be driven on its own: the ids of the release's
// first row, its boundary and its last, and the tokens in its suspended set.
func markReleaseTokens(t *testing.T, st *Store, first, boundary, last int64, tokens ...claim.Token) {
	t.Helper()
	strs := make([]string, 0, len(tokens))
	for _, token := range tokens {
		strs = append(strs, string(token))
	}
	if _, err := st.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, 1, $2, $3, $4, 0, 'implementer', $5, now())`, rootIssue, first, boundary, last, strs); err != nil {
		t.Fatalf("mark the release of %s: %v", rootIssue, err)
	}
}

// keyedResumeRow builds the resume row a cancel queues for one claim, as the daemon's own builder
// does: a `start` of the claim's role at the generation the cancel read, naming the claim where it
// is not its role's own token (record.SuperviseClaimNamed), which the executor reads back
// (record.SuperviseRequest.ClaimOf).
func keyedResumeRow(token claim.Token, role claim.Role, generation uint64, _ DroppedWake) (IdleReleaseRow, error) {
	named, err := record.SuperviseClaimNamed("legion", rootIssue, role, token)
	if err != nil {
		return IdleReleaseRow{}, err
	}
	payload, err := json.Marshal(record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: role, Claim: named, Generation: generation})
	if err != nil {
		return IdleReleaseRow{}, err
	}
	return IdleReleaseRow{Kind: "supervise", Payload: payload}, nil
}

// resumeNamesClaim is whether a `start` row queued for the root issue names want, the claim it
// resumes, as the executor reads it (record.SuperviseRequest.ClaimOf).
func resumeNamesClaim(t *testing.T, st *Store, want claim.Token) bool {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, rootIssue)
	if err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a start row of %s: %v", rootIssue, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode a start row of %s: %v", rootIssue, err)
		}
		token, err := req.ClaimOf("legion", rootIssue)
		if err == nil && token == want {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	return found
}

// cancelResumesSecondClaim seeds a release that suspended two claims of the implementer role — the
// role's own and a numbered agent's — both still `released`, and checks that the cancel queues a resume
// naming the second claim (stillReleasedClaims reaches every such claim). A read narrowed to the
// role's own token would name it in no resume, and the second claim would stay released for ever.
func cancelResumesSecondClaim(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	releasedClaimOf(t, st, own, claim.RoleImplementer)
	releasedClaimOf(t, st, second, claim.RoleImplementer)
	markReleaseTokens(t, st, first, boundary, last, own, second)

	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue, keyedResumeRow, record.OutOfWorkflow,
		ReleaseCancelPause{At: time.Now()}); err != nil {
		t.Fatalf("cancel the release: %v", err)
	}
	if !resumeNamesClaim(t, st, second) {
		t.Fatalf("no resume of %s names the second claim %s: the cancel must resume every claim its release suspended", rootIssue, second)
	}
}

// wakeNamesSecondClaim seeds two claims of the implementer role left `released` and a recorded
// release, takes a wake of the second claim, and checks that the wake records a resume naming it
// (TakePodWake records the resume for the claim the wake brings back). A take narrowed to the role's
// own token would record the resume under the own claim, and leave the second claim with no resume.
func wakeNamesSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	releasedClaimOf(t, st, own, claim.RoleImplementer)
	releasedClaimOf(t, st, second, claim.RoleImplementer)
	recordRelease(t, st, time.Now().UTC().Add(-time.Hour))

	taken, err := st.TakePodWake(ctx, "legion", rootIssue, second, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), 0)
	if err != nil || !taken {
		t.Fatalf("the wake of the second claim = %t, %v; want it taken", taken, err)
	}
	var resumes int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pod_resumes where issue = $1 and claim = $2`,
		rootIssue, string(second)).Scan(&resumes); err != nil {
		t.Fatalf("count the resumes of the second claim: %v", err)
	}
	if resumes != 1 {
		t.Fatalf("resumes naming the second claim %s = %d, want 1: the wake must name the claim it brings back", second, resumes)
	}
}
