package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

func repositoryJoinRig(t *testing.T) *privacyRouteRig {
	t.Helper()
	return newPrivacyRouteRig(t, func(c *privacyRigConfig) {
		c.confirmers["lane-writes-h"] = "system:serviceaccount:privacy-test:lane"
		c.repositories = []string{"lane-writes-h"}
	})
}

func (r *privacyRouteRig) fenced() projectRepositoriesAnswer {
	r.t.Helper()
	var answer projectRepositoriesAnswer
	if err := json.Unmarshal(r.expect("GET", "/api/v1/access/projects/"+r.key+"/repositories", "access", nil, 200, ""), &answer); err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *privacyRouteRig) githubAnswer(repository string, answer switchHarnessRepository) {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	r.github.repositories[repository] = answer
}

func (r *privacyRouteRig) missRepositoryChange(issue, repository string) {
	r.t.Helper()
	ctx := r.t.Context()
	if _, err := r.database.Pool.Exec(ctx, `alter table issues disable trigger project_repository_members_issue_update`); err != nil {
		r.t.Fatal(err)
	}
	defer func() {
		if _, err := r.database.Pool.Exec(context.WithoutCancel(ctx), `alter table issues enable trigger project_repository_members_issue_update`); err != nil {
			r.t.Error(err)
		}
	}()
	if _, err := r.database.Pool.Exec(ctx, `update issues set repo=$2 where key=$1`, issue, repository); err != nil {
		r.t.Fatal(err)
	}
}

func TestARepositoryJoinsOnlyAfterEveryRepositoryStopperFencesIt(t *testing.T) {
	// Not parallel: recovery cases capture the process-wide logger and measure its periodic pass.
	names := []string{
		"joinRequestListsTheRepositoryOnR7AtOnce", "createNamingANewRepositoryRefusedUntilReady", "repoWriteNamingANewRepositoryRefusedUntilReady", "defaultChangeRefusedUntilReady",
		"createRetriedAfterTheRequestBeforeConfirmationsRefused", "repoWriteRetriedAfterTheRequestBeforeConfirmationsRefused", "defaultChangeRetriedAfterTheRequestBeforeConfirmationsRefused",
		"externalAuthorCannotLinkWhileACopierWriteIsUnresolved", "unresolvedWriteHoldsAcrossARestart", "readyOnlyWhenEveryRepositoryStopperConfirms", "confirmationOfAnotherJoinNotCounted", "secondJoinWhilePendingIsSeparate",
		"joinUsedUpByTheWrite", "leftRepositoryStaysFencedWhileAnExistingWriterWrites", "leftRepositoryStaysFencedAcrossARestart", "leftRepositoryComesBackWithNoNewJoin", "defaultIsAlwaysAMember", "unlinkToTheDefaultAddsNothing", "renameFencesBothNames",
		"membershipsAndJoinsSurviveARestart", "passRecoversAMissedChange", "nonRepositoryStopperCannotConfirmAJoin", "joinConfirmationWithoutCountRefused", "joinOnAPublicProjectRefused", "joinRequestOnAHiddenProjectIs404", "joinRequestOnAnAbsentProjectIs404", "joinRequestWithoutWriteOnAVisibleProjectIs403",
		"privacyReadGivesTheJoinsExactly", "returnToPublicEndsJoinsMembershipsAndFences", "allPublicRefusesNothingAndRecordsNothing", "joinRecordsTheVerifiedRepositoryId", "joinNamingAnotherFullNameIs409", "joinWhenGitHubDoesNotAnswerIs503AndRecordsNothing", "closingStartsOnlyWithEveryMembersId", "readyJoinThenNameReusedRefusesTheWrite", "admittedNameReusedRefusesTheWrite", "writeWhenGitHubDoesNotAnswerIs503", "renamedRepositoryWhoseOldNameIsReusedKeepsItsRecordedId", "leftRepositoryRowsHiddenFromFullMembers", "reusedNameOfAnotherPrivateProjectNotPassedThroughAnAdmission",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			r := repositoryJoinRig(t)
			base := "example/base"
			if name == "leftRepositoryRowsHiddenFromFullMembers" {
				base = "acme/widgets"
			}
			r.defaultRepository(base)
			issue := r.create("Initial member", base, 201)
			joinPath := "/api/v2/projects/" + r.key + "/privacy/repository-joins"
			write := func(status int) {
				switch {
				case strings.HasPrefix(name, "repoWrite"), name == "externalAuthorCannotLinkWhileACopierWriteIsUnresolved", name == "unresolvedWriteHoldsAcrossARestart":
					r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]string{"repo": "example/joined"}, status, map[int]string{409: "REPOSITORY_JOIN_NOT_READY"}[status])
				case strings.HasPrefix(name, "defaultChange"):
					r.expect("PUT", "/api/v1/projects/"+r.key+"/default-repository", "alice", map[string]string{"repo": "example/joined"}, status, map[int]string{409: "REPOSITORY_JOIN_NOT_READY"}[status])
				default:
					r.create("New workload", "example/joined", status)
				}
			}
			if name == "allPublicRefusesNothingAndRecordsNothing" {
				r.create("Public contribution", "example/public", 201)
				r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]string{"repo": "example/other"}, 200, "")
				r.defaultRepository("example/public-default")
				var rows int
				if err := r.database.Pool.QueryRow(t.Context(), `select (select count(*) from project_repository_members)+(select count(*) from project_repository_admissions)+(select count(*) from project_repository_joins)`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("all-public writes recorded %d rows: %v", rows, err)
				}
				return
			}
			if name == "joinOnAPublicProjectRefused" {
				r.expect("POST", joinPath, "alice", map[string]string{"repository": "example/joined"}, 409, "PROJECT_PUBLIC")
				return
			}
			if name == "closingStartsOnlyWithEveryMembersId" {
				r.githubAnswer(base, switchHarnessRepository{Unavailable: true})
				_, _, err := r.server.startClosing(r.ownerContext(), r.key, model.Actor{Kind: "user", ID: "alice"})
				if err == nil || r.privacy("alice").State != "public" {
					t.Fatalf("unanswered member id started closing: %v", err)
				}
				wrong := "example/another"
				r.githubAnswer(base, switchHarnessRepository{FullName: &wrong})
				if _, _, err := r.server.startClosing(r.ownerContext(), r.key, model.Actor{Kind: "user", ID: "alice"}); err == nil || r.privacy("alice").State != "public" {
					t.Fatalf("unverified member id started closing: %v", err)
				}
				return
			}
			since := r.close()
			switch name {
			case "createNamingANewRepositoryRefusedUntilReady", "repoWriteNamingANewRepositoryRefusedUntilReady", "defaultChangeRefusedUntilReady":
				write(409)
				join := r.join("example/joined")
				r.ready(join)
				if strings.HasPrefix(name, "create") {
					write(201)
				} else {
					write(200)
				}
			case "createRetriedAfterTheRequestBeforeConfirmationsRefused", "repoWriteRetriedAfterTheRequestBeforeConfirmationsRefused", "defaultChangeRetriedAfterTheRequestBeforeConfirmationsRefused":
				join := r.join("example/joined")
				write(409)
				r.ready(join)
				if strings.HasPrefix(name, "create") {
					write(201)
				} else {
					write(200)
				}
			case "joinRequestListsTheRepositoryOnR7AtOnce":
				join := r.join("example/joined")
				answer := r.fenced()
				if !slices.Contains(answer.Repositories, join.Repository) || answer.RepositoryIDs == nil || !slices.ContainsFunc(*answer.RepositoryIDs, func(id access.RepositoryIdentity) bool {
					return id.Repository == join.Repository && id.RepositoryID == join.RepositoryID
				}) {
					t.Fatalf("open join missing from R7: %+v", answer)
				}
			case "externalAuthorCannotLinkWhileACopierWriteIsUnresolved", "unresolvedWriteHoldsAcrossARestart":
				join := r.join("example/joined")
				r.expect("PUT", joinPath+"/confirmations/ci-exchange", "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}, 200, "")
				write(409)
				if name == "unresolvedWriteHoldsAcrossARestart" {
					r.restart()
					write(409)
				}
				// The copier's unresolved work has now ended; only then does it attest its inventory.
				r.expect("PUT", joinPath+"/confirmations/lane-writes-h", "lane-writes-h", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 1}, 200, "")
				write(200)
			case "readyOnlyWhenEveryRepositoryStopperConfirms":
				join := r.join("example/joined")
				for i, stopper := range r.server.repositoryStopperNames() {
					r.expect("PUT", joinPath+"/confirmations/"+stopper, stopper, map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}, 200, "")
					state := (*r.privacy("alice").RepositoryJoins)[0].State
					if (state == "ready") != (i+1 == len(r.server.repositoryStopperNames())) {
						t.Fatalf("readiness after %s: %s", stopper, state)
					}
				}
			case "confirmationOfAnotherJoinNotCounted":
				join := r.join("example/joined")
				at, _ := time.Parse(time.RFC3339Nano, join.RequestedAt)
				r.expect("PUT", joinPath+"/confirmations/ci-exchange", "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": at.Add(-time.Microsecond), "count": 0}, 404, "REPOSITORY_JOIN_NOT_FOUND")
				if (*r.privacy("alice").RepositoryJoins)[0].State != "pending" {
					t.Fatal("another join's proof counted")
				}
			case "secondJoinWhilePendingIsSeparate":
				first := r.join("example/joined")
				second := r.join("example/second")
				r.ready(first)
				joins := *r.privacy("alice").RepositoryJoins
				if len(joins) != 2 || joins[0].Repository != first.Repository || joins[0].State != "ready" || joins[1].Repository != second.Repository || joins[1].State != "pending" {
					t.Fatalf("joins were not independent: %+v", joins)
				}
			case "joinUsedUpByTheWrite":
				join := r.join("example/joined")
				r.ready(join)
				r.create("Consume admission", join.Repository, 201)
				if len(*r.privacy("alice").RepositoryJoins) != 0 {
					t.Fatal("used join remains open")
				}
				r.expect("PUT", joinPath+"/confirmations/ci-exchange", "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}, 404, "REPOSITORY_JOIN_NOT_FOUND")
			case "leftRepositoryStaysFencedWhileAnExistingWriterWrites", "leftRepositoryStaysFencedAcrossARestart", "leftRepositoryComesBackWithNoNewJoin":
				join := r.join("example/joined")
				r.ready(join)
				created := r.create("Departing writer", join.Repository, 201)
				r.expect("PATCH", "/api/v2/issues/"+created, "alice", map[string]string{"repo": base}, 200, "")
				if name == "leftRepositoryStaysFencedAcrossARestart" {
					r.restart()
				}
				if !slices.Contains(r.fenced().Repositories, join.Repository) {
					t.Fatal("left repository lost its fence")
				}
				if name != "leftRepositoryStaysFencedAcrossARestart" {
					r.create("Returning contributor", join.Repository, 201)
				}
			case "defaultIsAlwaysAMember":
				var member bool
				if err := r.database.Pool.QueryRow(t.Context(), `select exists(select 1 from project_repository_members where project_key=$1 and repository=$2)`, r.key, base).Scan(&member); err != nil || !member {
					t.Fatalf("default not a member: %v", err)
				}
			case "unlinkToTheDefaultAddsNothing":
				before := r.fenced()
				r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]any{"repo": nil}, 200, "")
				after := r.fenced()
				if !slices.Equal(before.Repositories, after.Repositories) {
					t.Fatalf("unlink changed fenced set: %+v => %+v", before, after)
				}
			case "renameFencesBothNames", "renamedRepositoryWhoseOldNameIsReusedKeepsItsRecordedId":
				id := stableSwitchHarnessRepositoryID(base)
				renamed := "example/renamed"
				r.githubAnswer(renamed, switchHarnessRepository{ID: &id})
				pass := store.RewriteRenamedRepositories(t.Context(), r.database.Pool, []store.RepoRename{{From: base, To: renamed}}, r.server.deps.GitHub.RepositoryID)
				if err := pass.Err(); err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(r.fenced().Repositories, base) || !slices.Contains(r.fenced().Repositories, renamed) {
					t.Fatalf("rename dropped an admitted name: %+v", r.fenced())
				}
				if name == "renamedRepositoryWhoseOldNameIsReusedKeepsItsRecordedId" {
					other := id + 1
					r.githubAnswer(base, switchHarnessRepository{ID: &other})
					r.create("Reused original", base, 409)
					var recorded int64
					if err := r.database.Pool.QueryRow(t.Context(), `select repository_id from project_repository_admissions where project_key=$1 and repository=$2`, r.key, base).Scan(&recorded); err != nil || recorded != id {
						t.Fatalf("old name's id moved: %d %v", recorded, err)
					}
				}
			case "membershipsAndJoinsSurviveARestart":
				join := r.join("example/joined")
				r.ready(join)
				before := r.privacy("alice")
				r.restart()
				after := r.privacy("alice")
				left, _ := json.Marshal(before)
				right, _ := json.Marshal(after)
				if string(left) != string(right) {
					t.Fatalf("restart changed durable records: %s => %s", left, right)
				}
			case "passRecoversAMissedChange":
				var logs logtest.Buffer
				logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
				r.missRepositoryChange(issue, "example/recovered")
				if err := access.ReconcileRepositoryMemberships(t.Context(), r.database.Pool, r.server.deps.GitHub); err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(r.fenced().Repositories, "example/recovered") {
					t.Fatal("pass did not recover the missed member")
				}
				if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "repository=example/recovered") {
					t.Fatalf("no identifier-only recovery warning: %s", logs.String())
				}
			case "nonRepositoryStopperCannotConfirmAJoin":
				join := r.join("example/joined")
				r.expect("PUT", joinPath+"/confirmations/session-watch", "session-watch", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}, 403, "CLOSING_CONFIRMER_REQUIRED")
			case "joinConfirmationWithoutCountRefused":
				join := r.join("example/joined")
				r.expect("PUT", joinPath+"/confirmations/ci-exchange", "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt}, 400, "CLOSING_CONFIRMATION_INPUT")
			case "joinRequestOnAHiddenProjectIs404":
				r.confirmExcept(since)
				r.ageFloor()
				r.completeCode("")
				r.expect("POST", joinPath, "bob", map[string]string{"repository": "example/joined"}, 404, "PROJECT_NOT_FOUND")
			case "joinRequestOnAnAbsentProjectIs404":
				r.expect("POST", "/api/v2/projects/MISSING/privacy/repository-joins", "alice", map[string]string{"repository": "example/joined"}, 404, "PROJECT_NOT_FOUND")
			case "joinRequestWithoutWriteOnAVisibleProjectIs403":
				readOnly := mintPersonalToken(t, r.handler, "alice", "read-only-join", []string{model.ScopeRead}).Token
				r.expect("POST", joinPath, readOnly, map[string]string{"repository": "example/joined"}, 403, "READ_ONLY_TOKEN")
			case "privacyReadGivesTheJoinsExactly":
				pending := r.join("example/pending")
				ready := r.join("example/ready")
				r.ready(ready)
				joins := *r.privacy("alice").RepositoryJoins
				if len(joins) != 2 || joins[0].RequestedAt != pending.RequestedAt || joins[0].State != "pending" || joins[1].RequestedAt != ready.RequestedAt || joins[1].State != "ready" || len(joins[1].Confirmations) != 2 {
					t.Fatalf("privacy joins: %+v", joins)
				}
			case "returnToPublicEndsJoinsMembershipsAndFences":
				r.join("example/joined")
				r.public()
				var rows int
				if err := r.database.Pool.QueryRow(t.Context(), `select (select count(*) from project_repository_members where project_key=$1)+(select count(*) from project_repository_admissions where project_key=$1)+(select count(*) from project_repository_joins where project_key=$1)`, r.key).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("return left %d rows: %v", rows, err)
				}
			case "joinRecordsTheVerifiedRepositoryId":
				id := int64(810217)
				r.githubAnswer("example/joined", switchHarnessRepository{ID: &id})
				join := r.join("example/joined")
				if join.RepositoryID != id {
					t.Fatalf("join id=%d", join.RepositoryID)
				}
			case "joinNamingAnotherFullNameIs409":
				other := "example/another"
				r.githubAnswer("example/joined", switchHarnessRepository{FullName: &other})
				r.expect("POST", joinPath, "alice", map[string]string{"repository": "example/joined"}, 409, "REPOSITORY_ID_UNVERIFIED")
			case "joinWhenGitHubDoesNotAnswerIs503AndRecordsNothing":
				r.githubAnswer("example/joined", switchHarnessRepository{Unavailable: true})
				r.expect("POST", joinPath, "alice", map[string]string{"repository": "example/joined"}, 503, "REPOSITORY_ID_UNAVAILABLE")
				if len(*r.privacy("alice").RepositoryJoins) != 0 {
					t.Fatal("unanswered id recorded a join")
				}
			case "readyJoinThenNameReusedRefusesTheWrite":
				join := r.join("example/joined")
				r.ready(join)
				changed := join.RepositoryID + 1
				r.githubAnswer(join.Repository, switchHarnessRepository{ID: &changed})
				r.create("Changed identity", join.Repository, 409)
				if len(*r.privacy("alice").RepositoryJoins) != 1 {
					t.Fatal("another id consumed the ready join")
				}
			case "admittedNameReusedRefusesTheWrite":
				changed := stableSwitchHarnessRepositoryID(base) + 1
				r.githubAnswer(base, switchHarnessRepository{ID: &changed})
				r.create("Replacement source", base, 409)
			case "writeWhenGitHubDoesNotAnswerIs503":
				r.githubAnswer(base, switchHarnessRepository{Unavailable: true})
				r.expect("POST", "/api/v2/issues", "alice", map[string]any{"project": r.key, "title": "Unavailable identity", "repo": base}, 503, "REPOSITORY_ID_UNAVAILABLE")
			case "leftRepositoryRowsHiddenFromFullMembers":
				r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]any{"repo": nil}, 200, "")
				r.expect("PUT", "/api/v1/projects/"+r.key+"/default-repository", "alice", map[string]any{"repo": nil}, 200, "")
				for _, state := range []string{"closing", "private"} {
					if state == "private" {
						r.confirmExcept(since)
						r.ageFloor()
						r.completeCode("")
					}
					assertLeftRepositoryRowsHidden(t, r, base)
				}
			case "reusedNameOfAnotherPrivateProjectNotPassedThroughAnAdmission":
				createSuggestionProject(t, r.handler, "OTHERP")
				r.expect("PUT", "/api/v1/projects/OTHERP/default-repository", "alice", map[string]string{"repo": base}, 200, "")
				reusedID := stableSwitchHarnessRepositoryID(base) + 1
				r.githubAnswer(base, switchHarnessRepository{ID: &reusedID})
				original := r.key
				r.key = "OTHERP"
				otherSince := r.close()
				r.confirmExcept(otherSince)
				r.ageFloor()
				r.completeCode("")
				r.key = original
				r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]any{"repo": nil}, 200, "")
				r.expect("PUT", "/api/v1/projects/"+r.key+"/default-repository", "alice", map[string]any{"repo": nil}, 200, "")
				var visible bool
				if err := r.server.deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), personViewer(t, r.database, "bob")), `select dispatch_repo_visible($1)`, base).Scan(&visible); err != nil || visible {
					t.Fatalf("old admission granted another private project's reused name: visible=%t error=%v", visible, err)
				}
			}
		})
	}
}

func assertLeftRepositoryRowsHidden(t *testing.T, r *privacyRouteRig, repository string) {
	t.Helper()
	if _, err := delivery.PutSettings(t.Context(), r.database.Pool, pipelineSettings(), model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	seedPipelineRun(t, r.database.Pool, delivery.DeliveryRun{RunID: 9401, Kind: delivery.DeliveryRunKindDeploy, StartedAt: at, CompletedAt: new(at.Add(time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess), HeadBranch: new("main"), Event: new("push")}, nil)
	if err := delivery.UpsertPullRequest(t.Context(), r.database.Pool, delivery.DeliveryPullRequest{Repo: repository, Number: 77, Title: "Admitted but left repository", Author: "octocat", URL: "https://github.com/" + repository + "/pull/77", CreatedAt: &at, MergedAt: &at}); err != nil {
		t.Fatal(err)
	}
	r.expect("GET", "/api/v1/delivery/runs/9401", "alice", nil, 404, "")
	window := url.Values{"from": {at.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
	for _, path := range []string{"/api/v1/delivery/timeline?" + window, "/api/v1/delivery/measures?" + window, "/api/v1/delivery/pipeline?at=" + url.QueryEscape(now.Format(time.RFC3339))} {
		body := r.expect("GET", path, "alice", nil, 200, "")
		if strings.Contains(string(body), "Admitted but left repository") || strings.Contains(string(body), "/actions/runs/9401") {
			t.Fatalf("left repository escaped through %s: %s", path, body)
		}
	}
	var visible bool
	if err := r.server.deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), personViewer(t, r.database, "alice")), `select dispatch_repo_visible($1)`, repository).Scan(&visible); err != nil || visible {
		t.Fatalf("left repository rule = %t, %v", visible, err)
	}
}
