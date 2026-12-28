package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestAClaimRefusalNamesNoHiddenHolder holds a visible issue as an agent of a private project. A full member outside that
// project gets the refusal without the agent's id or title, in its words and in its claim: while the listener lists the agent
// as live, with a title, and where no listener can say whether it still works. The control is a member of the project, to whom
// each part names the agent.
func TestAClaimRefusalNamesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	const holder, title, holderToken = "holder-of-the-private-project", "The private holder", "a-token-of-the-private-holder"
	for _, row := range []struct {
		name string
		live bool
		code apicode.Code
	}{
		{"the holder is live", true, apicode.IssueClaimed},
		{"no listener is configured", false, apicode.EnvoyUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var options testServerOptions
			if row.live {
				live := &liveRegistry{}
				live.set(holder)
				options.envoyURL = claimListener(t, live, nil).URL
			}
			rig := newPrivateProjectRig(t, options)
			issue := rig.issue(t, brokerTestProject, "Work that an agent of the private project claims", nil)
			proves := liveNamedToken(rig.caller.jkt)
			proves.Session, proves.Projects = holder, []string{privateTestProject}
			rig.broker.Says(holderToken, proves)
			requireTaken(t, "claim as the private holder", rig.serve(rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
				holderToken, map[string]any{"actor": claimActorBody(holder, title)})), http.StatusOK)
			rig.makePrivate(t)
			seedMember(t, rig.database, rig.deps, "carol", "full", privateTestProject)
			seedMember(t, rig.database, rig.deps, "bob", "full", "")

			for version, method := range map[apiVersion]string{apiV1: http.MethodPost, apiV2: http.MethodPut} {
				code, status, _ := codePair(version, row.code)
				path := fmt.Sprintf("/api/v%d/issues/%s/claim", version, issue)
				for login, seesHolder := range map[string]bool{"carol": true, "bob": false} {
					response := dispatchRequest(t, rig.handler, method, path, map[string]any{}, login)
					refusal := decodeBody[struct {
						Claim json.RawMessage `json:"claim"`
						Code  string          `json:"code"`
						Error string          `json:"error"`
					}](t, response)
					if response.Code != status || refusal.Code != code {
						t.Fatalf("%s %s as %s: %d %s, want %d %s", method, path, login, response.Code, response.Body.String(), status, code)
					}
					parts := map[string]string{"words": refusal.Error}
					if row.live {
						parts["claim"] = string(refusal.Claim)
					}
					for part, text := range parts {
						if named := strings.Contains(text, holder) || strings.Contains(text, title); named != seesHolder {
							t.Errorf("%s %s as %s: the refusal's %s name the holder: %t, want %t: %s", method, path, login, part, named, seesHolder, text)
						}
					}
				}
			}
		})
	}
}
