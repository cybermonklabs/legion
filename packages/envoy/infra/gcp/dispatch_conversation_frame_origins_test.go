package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

// conversationFrameOrigins renders DISPATCH_CONVERSATION_FRAME_ORIGINS wherever it is set, in every
// mode that runs the app, beside whatever else is set: the entries comma-joined in the order given,
// one trailing slash trimmed, right after DISPATCH_TRUSTED_PROXY_RANGES, or right after the last of
// Dispatch's address settings where no range renders. Unset or sent empty, no variable renders. The
// input changes no other object: every registration but the app's Deployment carries what the same
// mode carries without it, and that Deployment differs by the one variable alone.
//
// Control: render nothing for the input, and every row that sets it fails on the missing variable;
// render it while it is unset, and every unset row fails; render it into the listener or the front
// door too, and requireOnlyTheAppEnvDiffers fails on that object.
func TestDispatchRendersTheConversationFrameOrigins(t *testing.T) {
	t.Parallel()
	sites := []string{"https://evals.example", "https://dashboards.example/"}
	const joined = "https://evals.example,https://dashboards.example"
	withLists := dispatchArgsWith(func(a *gcp.DispatchArgs) {
		a.ServedOrigins = []string{dispatchServedOrigin}
		a.FormerOrigins = []string{dispatchFormerOrigin}
	})
	withRanges := dispatchArgsWith(func(a *gcp.DispatchArgs) { a.TrustedProxyRanges = []string{"10.129.0.0/23"} })
	for _, row := range []struct {
		name        string
		args        func() *gcp.DispatchArgs
		set         []string
		want, after string
	}{
		{"set beside the front door", dispatchArgs, sites, joined, "DISPATCH_SERVER_URL"},
		{"set beside the front door and both lists", withLists, sites, joined, "DISPATCH_FORMER_ORIGINS"},
		{"set beside the trusted proxy ranges", withRanges, sites, joined, "DISPATCH_TRUSTED_PROXY_RANGES"},
		{"set beside the front door and publicOrigin", dispatchFrontDoorPublicOriginArgs, sites, joined, "DISPATCH_SERVED_ORIGINS"},
		{"set beside publicOrigin", dispatchPublicOriginArgs, sites, joined, "DISPATCH_SERVER_URL"},
		{"set behind the IAP door", dispatchIAPArgs, sites, joined, "DISPATCH_SERVER_URL"},
		{"set in the sandbox", dispatchSandboxArgs, sites, joined, "DISPATCH_SERVER_URL"},
		{"one site", dispatchArgs, []string{"https://evals.example"}, "https://evals.example", "DISPATCH_SERVER_URL"},
		{"unset beside the front door", dispatchArgs, nil, "", ""},
		{"unset beside publicOrigin", dispatchPublicOriginArgs, nil, "", ""},
		{"unset in the sandbox", dispatchSandboxArgs, nil, "", ""},
		{"sent empty beside the front door", dispatchArgs, []string{}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.ConversationFrameOrigins = row.set
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			if row.want == "" {
				require.NotContains(t, appEnv(t, m), "DISPATCH_CONVERSATION_FRAME_ORIGINS")
				return
			}
			require.Equal(t, row.want, appEnv(t, m)["DISPATCH_CONVERSATION_FRAME_ORIGINS"])
			requireRightAfter(t, m, row.after, "DISPATCH_CONVERSATION_FRAME_ORIGINS")
			base, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, base, m, "DISPATCH_CONVERSATION_FRAME_ORIGINS")
		})
	}
}

// Each conversationFrameOrigins entry that Dispatch's boot refuses is refused before anything
// registers, as a core.InputError naming the input whose message names the entry by its index: an
// entry that is no origin written as a browser writes it, one that is not https, and one on the host
// of one of Dispatch's own addresses, compared by name at any port (the front door's name,
// publicOrigin, the sandbox's own Service, a served and a former address). The same sites on hosts
// of their own resolve.
func TestDispatchRefusesAConversationFrameOriginDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	const otherSites = ": the input names other sites, and a page of Dispatch's own needs no setting to frame one"
	frontDoorHost := strings.TrimPrefix(dispatchFrontDoorURL, "https://")
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
		want string
	}{
		{"an http site", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{"https://evals.example", "http://dashboards.example"}
		}), "conversationFrameOrigins[1] must be an https origin: a page served over plain HTTP may frame no page of Dispatch's"},
		{"a site with a path", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{"https://evals.example/panel"}
		}), "conversationFrameOrigins[0]: must be an absolute http or https URL with no path, user, query or fragment, as an origin is (not echoed)"},
		{"a wildcard site", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{"https://*.example"}
		}), `conversationFrameOrigins[0]: host label "*" is not a lowercase DNS label`},
		{"the front door's host at another port", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{dispatchFrontDoorURL + ":8443"}
		}), "conversationFrameOrigins[0]'s host " + frontDoorHost + " is the front door's" + otherSites},
		{"publicOrigin's host", editedDispatchArgs(dispatchPublicOriginArgs, func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{"https://evals.example", dispatchPublicOrigin}
		}), "conversationFrameOrigins[1]'s host dispatch.example.com is publicOrigin's" + otherSites},
		{"the sandbox's own host", editedDispatchArgs(dispatchSandboxArgs, func(a *gcp.DispatchArgs) {
			a.ConversationFrameOrigins = []string{"https://example-dispatch.dispatch.svc.cluster.local"}
		}), "conversationFrameOrigins[0]'s host example-dispatch.dispatch.svc.cluster.local is the app's own Service's" + otherSites},
		{"a served address's host", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.ServedOrigins = []string{dispatchServedOrigin}
			a.ConversationFrameOrigins = []string{dispatchServedOrigin}
		}), "conversationFrameOrigins[0]'s host b.example.com is servedOrigins[0]'s" + otherSites},
		{"a former address's host", dispatchArgsWith(func(a *gcp.DispatchArgs) {
			a.FormerOrigins = []string{dispatchFormerOrigin}
			a.ConversationFrameOrigins = []string{"https://old.example.test:9443"}
		}), "conversationFrameOrigins[0]'s host old.example.test is formerOrigins[0]'s" + otherSites},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.EqualError(t, err, row.want)
			requireInputError(t, err, "conversationFrameOrigins")
			m, err := runDispatch(t, row.args(), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.NotContains(t, m.Types(), deploymentType, "nothing of Dispatch's registers")
		})
	}
	_, err := gcp.ResolveDispatch(dispatchArgsWith(func(a *gcp.DispatchArgs) {
		a.ServedOrigins = []string{dispatchServedOrigin}
		a.FormerOrigins = []string{dispatchFormerOrigin}
		a.ConversationFrameOrigins = []string{"https://evals.example", "https://dashboards.example"}
	})())
	require.NoError(t, err, "two sites on hosts of their own beside each kind of Dispatch's own address")
}
