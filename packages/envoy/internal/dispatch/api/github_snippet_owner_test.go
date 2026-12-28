package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var snippetBackingTables = []string{
	"github_repository_generations", "github_repository_visibility", "github_reader_proofs",
	"github_read_claims", "github_snippet_files", "github_snippet_refs",
}

func TestGitHubSnippetOwnerRulesPreserveAuthorityPublicationAndHideRawRows(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.connect(t, "alice", 10)
	rig.connect(t, "bob", 20)
	rig.github.denied["ghu_bob"] = true
	operationalFalsePolicies(t, rig.database, snippetBackingTables...)

	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + "/repositories/" + snippetRepository + "/snippet?blob=" + snippetCommit + "/main.go&from=10&to=12"
		response := dispatchRequest(t, rig.handlers[0], http.MethodGet, target, nil, "alice")
		answer, _ := snippetAnswer(t, response)
		requireLines(t, answer, snippetCommit, 10, 12)
		if response.Header().Get(contracts.GitHubSnippetRepositoryIDHeader) != "3130" || response.Header().Get(contracts.GitHubSnippetValidityMSHeader) == "" {
			t.Fatalf("%s missing authority headers: %v", version, response.Header())
		}
	}
	second := rig.response(t, 1, "alice", snippetCommit, "main.go")
	answer, _ := snippetAnswer(t, second)
	requireLines(t, answer, snippetCommit, 10, 12)
	if rig.github.count() != 1 {
		t.Fatalf("GitHub calls across warm processes under false policies = %d, want 1", rig.github.count())
	}
	denied, deniedBody := snippetAnswer(t, rig.response(t, 1, "bob", snippetCommit, "main.go"))
	requireNoSnippet(t, "bob under false policies", denied, deniedBody)
	before := rig.github.count()
	seedExec(t, rig.database, "remove repository naming admission", `update projects set default_repo = null where key = 'AUTH'`)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, rig.handlers[0], http.MethodGet, version+"/repositories/"+snippetRepository+
			"/snippet?blob="+snippetCommit+"/main.go&from=10&to=12", nil, "alice")
		answer, body := snippetAnswer(t, response)
		requireNoSnippet(t, "cached repository no visible project names", answer, body)
	}
	if rig.github.count() != before {
		t.Fatalf("a repository with no naming admission asked GitHub: %d calls, want %d", rig.github.count(), before)
	}

	seedExec(t, rig.database, "invalidate repository for eviction", `update github_repository_generations set generation = generation + 1 where repository = $1`, snippetRepository)
	background := store.WithViewer(t.Context(), store.Viewer{})
	removed, err := rig.servers[0].githubSnippets.evictInvalidated(background, rig.servers[0].deps.Store.Pool)
	if err != nil || len(removed) != 1 || removed[0] != snippetRepository {
		t.Fatalf("background eviction under false policies: removed=%v error=%v, want [%s]", removed, err, snippetRepository)
	}
	for _, table := range snippetBackingTables {
		operationalInvokerSeesNothing(t, rig.servers[0].deps.Store, table)
	}
}

func TestGitHubSnippetRemovingBackingRulesDefeatsAuthorityAndPublicationOutput(t *testing.T) {
	t.Parallel()
	const branchTarget = "/api/v2/repositories/" + snippetRepository + "/snippet?blob=main/main.go&from=10&to=12"
	for _, rule := range []struct {
		name       string
		rule       store.OwnerRule
		warm       bool
		wantStatus int
	}{
		{"authority", store.OwnerReadsGitHubSnippetAuthority, false, http.StatusInternalServerError},
		{"claim", store.OwnerClaimsGitHubSnippetRead, false, http.StatusOK},
		{"cache", store.OwnerReadsGitHubSnippetCache, true, http.StatusOK},
		{"publish", store.OwnerPublishesGitHubSnippetRead, false, http.StatusOK},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetAuthorityRig(t, "PRIVATE")
			rig.connect(t, "alice", 10)
			operationalFalsePolicies(t, rig.database, snippetBackingTables...)
			if rule.warm {
				warm := dispatchRequest(t, rig.handlers[0], http.MethodGet, branchTarget, nil, "alice")
				answer, _ := snippetAnswer(t, warm)
				requireLines(t, answer, snippetBranchHead, 10, 12)
			}
			response := dispatchRequest(t, operationalWithoutRule(t, rig.servers[1], rule.rule), http.MethodGet, branchTarget, nil, "alice")
			if response.Code != rule.wantStatus {
				t.Fatalf("without %s: status=%d body=%s, want %d", rule.name, response.Code, response.Body.String(), rule.wantStatus)
			}
			if rule.wantStatus == http.StatusOK {
				answer, body := snippetAnswer(t, response)
				requireNoSnippet(t, "without "+rule.name, answer, body)
				if response.Header().Get(contracts.GitHubSnippetRepositoryIDHeader) != "" || response.Header().Get(contracts.GitHubSnippetValidityMSHeader) != "" {
					t.Fatalf("without %s: emitted authority headers %v", rule.name, response.Header())
				}
			}
			if !rule.warm {
				var files, proofs int
				if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from github_snippet_files),
					(select count(*) from github_reader_proofs)`).Scan(&files, &proofs); err != nil || files != 0 || proofs != 0 {
					t.Fatalf("without %s: published files=%d proofs=%d error=%v, want none", rule.name, files, proofs, err)
				}
			}
			for _, table := range snippetBackingTables {
				operationalInvokerSeesNothing(t, rig.servers[1].deps.Store, table)
			}
		})
	}
}
