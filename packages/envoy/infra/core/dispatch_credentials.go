package core

import (
	"regexp"
	"slices"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
)

// DispatchLegionStateToken binds a project's read-only token to its daemon URL.
type DispatchLegionStateToken struct {
	Project  string             `pulumi:"project"`
	StateURL string             `pulumi:"stateUrl"`
	Secret   pulumi.StringInput `pulumi:"secret" provider:"secret"`
}

// DispatchLegionStateTokenDir is where Dispatch looks for project-scoped tokens.
const DispatchLegionStateTokenDir = "/var/run/secrets/legion-state-tokens"

var dispatchLegionProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// DispatchLegionStateTokens validates the bindings and prepares the associated paths and URLs.
func DispatchLegionStateTokens[T any](tokens []T, binding func(T) DispatchLegionStateToken) (keys []string, urls string, err error) {
	keys = make([]string, 0, len(tokens))
	bindings := make([]statetoken.Binding, 0, len(tokens))
	for i, value := range tokens {
		token := binding(value)
		if !dispatchLegionProjectKey.MatchString(token.Project) {
			return nil, "", InputErrorf("legionStateTokens", "legionStateTokens[%d].project %q is no Dispatch project key: %s", i, token.Project, contracts.ProjectKeyRule)
		}
		if slices.Contains(keys, token.Project) {
			return nil, "", InputErrorf("legionStateTokens", "legionStateTokens names project %s twice: Dispatch reads one token file for each project", token.Project)
		}
		stateURL, refusal := statetoken.StateURL(token.StateURL)
		if refusal != "" {
			return nil, "", InputErrorf("legionStateTokens", "legionStateTokens[%d] (%s).stateUrl %s: it is the daemon URL that project's Legion setting names, the only URL Dispatch presents the token to", i, token.Project, refusal)
		}
		if token.Secret == nil {
			return nil, "", InputErrorf("legionStateTokens", "legionStateTokens[%d] (%s) names no secret: the Secret Manager secret whose value is that project's token", i, token.Project)
		}
		keys = append(keys, token.Project)
		bindings = append(bindings, statetoken.Binding{Project: token.Project, URL: stateURL})
	}
	return keys, statetoken.Format(bindings), nil
}

// DispatchVAPIDKey converts RandomBytes' standard base64 to the form Dispatch consumes.
func DispatchVAPIDKey(value string) string {
	return strings.NewReplacer("+", "-", "/", "_", "=", "").Replace(value)
}
