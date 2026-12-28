package daemon

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const (
	planProber       claim.Role = "prober"
	planProberModel             = "prober-model"
	planProberPrompt            = "# Prober\n\nProbe the change."
	planFuzzer       claim.Role = "fuzzer"
	planFuzzerPrompt            = "# Fuzzer\n\nFuzz the change."
	planFuzzerFile              = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + planFuzzerPrompt + "\n"
)

const planRolesMigration = "_plan_roles.up.sql"

type planRolesRig struct {
	*ownerStepsRig
}

func servingRoleFile(role claim.Role, text func() string) func(*ownerStepsRig) {
	return func(r *ownerStepsRig) {
		if r.roleFiles != nil {
			r.roleFiles[role] = text
			return
		}
		r.roleFiles = map[claim.Role]func() string{role: text}
		behind, err := url.Parse(r.github.url)
		if err != nil {
			r.t.Fatalf("parse the GitHub stand-in's address: %v", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(behind)
		dir := "/repos/" + liveRepo + "/contents/" + repositoryRolesDir
		r.github.url = githubtest.Server(r.t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodGet {
				proxy.ServeHTTP(w, request)
				return
			}
			if request.URL.Path == dir {
				var entries []string
				for _, served := range slices.Sorted(maps.Keys(r.roleFiles)) {
					if text := r.roleFiles[served](); text != "" {
						entries = append(entries, fmt.Sprintf(`{"name":%q,"type":"file","size":%d}`, string(served)+".md", len(text)))
					}
				}
				if len(entries) == 0 {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"Not Found"}`)
					return
				}
				_, _ = io.WriteString(w, "["+strings.Join(entries, ",")+"]")
				return
			}
			for served, text := range r.roleFiles {
				if request.URL.Path != "/repos/"+liveRepo+"/contents/"+repositoryRolePath(served) {
					continue
				}
				body := text()
				if body == "" {
					w.WriteHeader(http.StatusNotFound)
					body = `{"message":"Not Found"}`
				}
				_, _ = io.WriteString(w, body)
				return
			}
			proxy.ServeHTTP(w, request)
		}})
	}
}

func planWithProber(model string, block bool) string {
	text := deploymentPlanOf("implementer", string(planProber))
	if !block {
		return text
	}
	return ":::plan_role{#prober type=\"testing\" model=\"" + model + "\"}\n" + planProberPrompt + "\n:::\n\n" + text
}

type servedBlockSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name           string `json:"name"`
		CreatableSince int    `json:"creatable_since"`
	} `json:"types"`
}

func (r *planRolesRig) requirePlanRoleCreatable() {
	t := r.t
	t.Helper()
	var served servedBlockSchema
	if err := r.personRead("/api/v1/schema/blocks", &served); err != nil {
		t.Fatalf("read Dispatch's served block schema: %v", err)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_role" {
			continue
		}
		if creatable := max(typ.CreatableSince, 1); creatable > served.Version {
			t.Fatalf("Dispatch serves a schema at version %d that creates plan_role only from version %d", served.Version, creatable)
		}
		return
	}
	t.Fatalf("Dispatch serves a schema at version %d that declares no plan_role", served.Version)
}
