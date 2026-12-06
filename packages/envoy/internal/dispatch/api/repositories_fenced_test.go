package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheRepositoriesRouteOfAClosingOrPrivateProject(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"defaultAlwaysListed", "openJoinListedFromItsRequest", "leftRepositoryStillListed", "renamedRepositoryListedUnderBothNames", "sortedEachOnce", "publicProjectAsBefore", "repositoryIdsBesideEachName", "brokerReadsEachIdBesideItsName"} {
		t.Run(name, func(t *testing.T) {
			for _, state := range []string{"closing", "private"} {
				t.Run(state, func(t *testing.T) {
					r := repositoryJoinRig(t)
					r.defaultRepository("example/base")
					issue := ""
					if name != "defaultAlwaysListed" {
						issue = r.create("Existing member", "example/base", 201)
					}
					since := r.close()
					switch name {
					case "openJoinListedFromItsRequest":
						r.join("example/joined")
					case "leftRepositoryStillListed":
						r.expect("PATCH", "/api/v2/issues/"+issue, "alice", map[string]any{"repo": nil}, 200, "")
						r.expect("PUT", "/api/v1/projects/"+r.key+"/default-repository", "alice", map[string]any{"repo": nil}, 200, "")
					case "renamedRepositoryListedUnderBothNames":
						id := stableSwitchHarnessRepositoryID("example/base")
						r.githubAnswer("example/renamed", switchHarnessRepository{ID: &id})
						if pass := store.RewriteRenamedRepositories(t.Context(), r.database.Pool, []store.RepoRename{{From: "example/base", To: "example/renamed"}}, r.server.deps.GitHub.RepositoryID); pass.Err() != nil {
							t.Fatal(pass.Err())
						}
					case "sortedEachOnce":
						r.join("example/z")
						r.join("example/a")
					case "repositoryIdsBesideEachName", "brokerReadsEachIdBesideItsName":
						if _, err := r.database.Pool.Exec(t.Context(), `insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values($1,'example/base',810299,'join')`, r.key); err != nil {
							t.Fatal(err)
						}
					}
					if state == "private" {
						r.confirmExcept(since)
						r.ageFloor()
						r.completeCode("")
					}
					if name == "publicProjectAsBefore" {
						r.public()
					}
					answer := r.fenced()
					if name == "publicProjectAsBefore" {
						if answer.RepositoryIDs != nil || !slices.Equal(answer.Repositories, []string{"example/base"}) {
							t.Fatalf("public answer changed: %+v", answer)
						}
						return
					}
					if answer.RepositoryIDs == nil || len(*answer.RepositoryIDs) < len(answer.Repositories) {
						t.Fatalf("fenced answer omitted complete ids: %+v", answer)
					}
					if !slices.IsSorted(answer.Repositories) || len(slices.Compact(slices.Clone(answer.Repositories))) != len(answer.Repositories) {
						t.Fatalf("names not sorted and unique: %+v", answer)
					}
					if !slices.Contains(answer.Repositories, "example/base") {
						t.Fatalf("default/left repository was not fenced: %+v", answer)
					}
					if name == "openJoinListedFromItsRequest" && !slices.Contains(answer.Repositories, "example/joined") {
						t.Fatalf("pending join not listed: %+v", answer)
					}
					if name == "renamedRepositoryListedUnderBothNames" && !slices.Contains(answer.Repositories, "example/renamed") {
						t.Fatalf("new verified name not listed beside old: %+v", answer)
					}
					if name == "repositoryIdsBesideEachName" && len(*answer.RepositoryIDs) != 2 {
						t.Fatalf("reused name did not retain both ids: %+v", answer)
					}
					if name == "brokerReadsEachIdBesideItsName" {
						client := projectrepos.NewOn(nil, r.http.URL, ciphertoken.NewAccountToken("fixture", accountTokenFile(t, r.tokens["access"])), http.DefaultClient)
						whole, err := client.Answer(t.Context(), r.key)
						if err != nil {
							t.Fatal(err)
						}
						left, _ := json.Marshal(whole.RepositoryIDs)
						right, _ := json.Marshal(answer.RepositoryIDs)
						if string(left) != string(right) || !slices.Equal(whole.Repositories, answer.Repositories) {
							t.Fatalf("broker lost name/id pairs: %+v; route %+v", whole, answer)
						}
					}
				})
			}
		})
	}
}
