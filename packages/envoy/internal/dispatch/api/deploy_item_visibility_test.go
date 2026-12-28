package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestDeployListsProtectRunsAndShippedItemsWithoutLosingOtherPrograms(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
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
	visible := []string{"a-route", "d-visible", "e-route"}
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
	read(t, "v2", accessFull, "&limit=1&offset=1", []string{"d-visible"}, len(visible))
	read(t, "v2", accessFull, "&limit=1&offset=2", []string{"e-route"}, len(visible))
	read(t, "v2", accessFull, "&limit=1&offset=3", []string{}, len(visible))
	for _, version := range deployVersions {
		response := f.send(t, http.MethodGet, "/api/"+version+"/deploys?repo=not-a-repository", nil, accessFull)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "DEPLOY_INPUT") {
			t.Errorf("invalid repository: %d %s, want 400 DEPLOY_INPUT", response.Code, response.Body)
		}
	}
}
