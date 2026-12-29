package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// land stores the default branch of repo with commits on it.
func (f itemConsumerFixture) land(t *testing.T, repo string, commits ...string) {
	t.Helper()
	seedExec(t, f.database, "store the default branch of a repository", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	seedExec(t, f.database, "put commits on the default branch", `insert into branch_commits (repo, branch, sha, on_branch)
		select $1, 'main', sha, true from unnest($2::text[]) sha`, repo, commits)
}

func TestDeployListsHideADeployOfAHiddenRunAndKeepOneThatShippedAHiddenItem(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	for _, runID := range []int{0, 91001, 91002, 91003} {
		f.land(t, itemConsumerRepo, fmt.Sprintf("%040d", runID+1), fmt.Sprintf("s%d", runID))
	}
	record := func(program string, runID int64, number *int, source string) int64 {
		t.Helper()
		at := f.at.Add(time.Duration(runID) * time.Second)
		if runID != 0 {
			seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
				RunID: runID, Kind: delivery.DeliveryRunKindDeploy, PRNumber: number,
				StartedAt: at, CompletedAt: new(at.Add(time.Minute)), HeadBranch: new("main"),
			}, nil)
		}
		var id int64
		if err := f.database.Pool.QueryRow(t.Context(), `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, recorded_by)
			values ($1, $2, $3, $4, $5, nullif($6::bigint, 0), '{"kind":"system","id":"fixture"}') returning id`,
			itemConsumerRepo, program, fmt.Sprintf("%040d", runID+1), at, source, runID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	record("a-route", 0, nil, "route")
	record("b-run", 0, nil, "route")
	record("b-run", 91001, new(7102), "delivery_run")
	shipped := record("c-shipped", 91002, nil, "delivery_run")
	seedExec(t, f.database, "attribute visible and hidden items to one deploy", `update delivery_pull_requests set deploy_id=$1 where repo=$2 and number in (7101,7105)`, shipped, itemConsumerRepo)
	record("d-visible", 91003, new(7101), "delivery_run")
	record("e-route", 0, nil, "route")
	all := []string{"a-route", "b-run", "c-shipped", "d-visible", "e-route"}
	visible := []string{"a-route", "c-shipped", "d-visible", "e-route"}
	read := func(t *testing.T, version, login, query string, want []string, total int) {
		t.Helper()
		response := f.send(t, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets"+query, nil, login)
		requireTaken(t, "read the mounted deploy list", response, http.StatusOK)
		var deploys []displaymodel.Deploy
		if version == "v1" {
			deploys = decodeBody[deploysResponse](t, response).Deploys
		} else {
			answer := decodeBody[page[displaymodel.Deploy]](t, response)
			deploys = answer.Items
			if answer.Total != total {
				t.Errorf("deploy total as %s: got %d, want %d: %s", login, answer.Total, total, response.Body)
			}
		}
		programs := make([]string, len(deploys))
		for i, deploy := range deploys {
			programs[i] = deploy.Program
		}
		if !slices.Equal(programs, want) {
			t.Errorf("deploy programs at %s as %s: got %v, want %v: %s", version+query, login, programs, want, response.Body)
		}
	}
	for _, version := range deployVersions {
		read(t, version, accessFull, "", all, len(all))
	}
	f.makePrivate(t, "ITEMHIDE")
	for _, version := range deployVersions {
		read(t, version, accessOwner, "", all, len(all))
		read(t, version, accessFull, "", visible, len(visible))
		refused := f.send(t, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, accessRestricted)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "RESTRICTED_MEMBER") {
			t.Errorf("%s deploy list of a limited member: %d %s, want 403 RESTRICTED_MEMBER", version, refused.Code, refused.Body)
		}
	}
	read(t, "v2", accessFull, "&limit=1&offset=2", []string{"d-visible"}, len(visible))
	read(t, "v2", accessFull, "&limit=1&offset=4", []string{}, len(visible))
	for _, version := range deployVersions {
		response := f.send(t, http.MethodGet, "/api/"+version+"/deploys?repo=not-a-repository", nil, accessFull)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "DEPLOY_INPUT") {
			t.Errorf("invalid repository: %d %s, want 400 DEPLOY_INPUT", response.Code, response.Body)
		}
	}
}

// TestADeployRefusalTellsNobodyWhichRuleRefused posts as a member who does not see ITEMHIDE. That project names
// itemConsumerRepo beside a public one, closedDeployRepo alone, and unnamedDeployRepo not at all. Dispatch holds no default
// branch of the last one.
func TestADeployRefusalTellsNobodyWhichRuleRefused(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	seedExec(t, rig.database, "name the closed repository on the hidden issue", `update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden)
	rig.land(t, itemConsumerRepo)
	rig.land(t, closedDeployRepo)
	made := 0
	commit := func() string { made++; return fmt.Sprintf("%040x", 0xabc000+made) }
	landed := func(repo string) string {
		sha := commit()
		rig.land(t, repo, sha)
		return sha
	}
	post := func(version, login, repo, program, sha string, at time.Time) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys",
			map[string]any{"repo": repo, "program": program, "commit": sha, "deployed_at": at}, login)
	}
	requireMains := func(when, version string, answer *httptest.ResponseRecorder, standing string) {
		t.Helper()
		if code, text := refusalOf(t, answer); answer.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || !strings.HasPrefix(text, "the current deploy is "+standing+" at ") {
			t.Errorf("%s, %s: an older deploy answers %d %s, want 409 naming the current deploy %s", version, when, answer.Code, answer.Body, standing)
		}
	}

	for _, version := range deployVersions {
		for _, repo := range []string{itemConsumerRepo, closedDeployRepo, unnamedDeployRepo} {
			wantStatus(t, "an unknown commit in "+repo+" while every project is public", post(version, accessFull, repo, "public-"+version, commit(), rig.at), http.StatusCreated)
		}
		standing := landed(itemConsumerRepo)
		wantStatus(t, "a deploy that everybody sees", post(version, accessOwner, itemConsumerRepo, "seen-"+version, standing, rig.at), http.StatusCreated)
		requireMains("while every project is public", version, post(version, accessFull, itemConsumerRepo, "seen-"+version, commit(), rig.at.Add(-time.Hour)), standing)
	}
	rig.makePrivate(t, "ITEMHIDE")

	for _, version := range deployVersions {
		hiding := wantStatus(t, "a deploy to hide", post(version, accessOwner, itemConsumerRepo, "hiding-"+version, landed(itemConsumerRepo), rig.at), http.StatusCreated)
		rig.ship(t, deployIDIn(t, version, hiding), 7105)
		unknown := map[string]string{itemConsumerRepo: commit(), unnamedDeployRepo: commit()}
		first := ""
		for _, refused := range []struct{ what, repo, program, sha string }{
			{"an unknown commit where a hidden project names the repository", itemConsumerRepo, "fresh-" + version, unknown[itemConsumerRepo]},
			{"an unknown commit where no project names the repository", unnamedDeployRepo, "fresh-" + version, unknown[unnamedDeployRepo]},
			{"a landed commit in a closed repository", closedDeployRepo, "fresh-" + version, landed(closedDeployRepo)},
			{"a landed commit of a program with a hidden deploy", itemConsumerRepo, "hiding-" + version, landed(itemConsumerRepo)},
		} {
			before := rig.stored(t).rows
			answer := post(version, accessFull, refused.repo, refused.program, refused.sha, rig.at.Add(time.Hour))
			if code, text := refusalOf(t, answer); answer.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
				t.Errorf("%s, %s: %d %s, want 409 DEPLOY_NOT_NEWEST %q", version, refused.what, answer.Code, answer.Body, hiddenDeployStands)
			}
			if first == "" {
				first = answer.Body.String()
			}
			if answer.Body.String() != first {
				t.Errorf("%s, %s answers %s, and the first refusal %s", version, refused.what, answer.Body, first)
			}
			if rig.stored(t).rows != before {
				t.Errorf("%s, %s: the refused post left a deploy or an event", version, refused.what)
			}
		}

		standing := landed(itemConsumerRepo)
		wantStatus(t, "a deploy that everybody sees", post(version, accessOwner, itemConsumerRepo, "beside-"+version, standing, rig.at), http.StatusCreated)
		for _, login := range []string{accessFull, accessOwner} {
			requireMains("as "+login+" beside a private project", version, post(version, login, itemConsumerRepo, "beside-"+version, landed(itemConsumerRepo), rig.at.Add(-time.Hour)), standing)
		}
		wantStatus(t, "an unknown commit from who sees every project", post(version, accessOwner, itemConsumerRepo, "every-"+version, commit(), rig.at), http.StatusCreated)
		for repo, sha := range unknown {
			fresh := commit()
			rig.github.lands(sha, fresh)
			seedExec(t, rig.database, "let GitHub's stored answers grow old", `update branch_commits set checked_at = checked_at - interval '1 hour' where not on_branch`)
			for program, landed := range map[string]string{"fresh-" + version: sha, "asked-" + version: fresh} {
				what := fmt.Sprintf("%s, %s: a commit that GitHub alone finds on the default branch", version, repo)
				wantStatus(t, what, post(version, accessFull, repo, program, landed, rig.at.Add(time.Hour)), http.StatusCreated)
				wantStatus(t, what+", read again", post(version, accessFull, repo, program, landed, rig.at.Add(time.Hour)), http.StatusOK)
			}
		}
	}
}
