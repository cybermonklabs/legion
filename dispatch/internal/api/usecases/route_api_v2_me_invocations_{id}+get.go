package usecases

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/invocations"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/invocations/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI, FullMembersOnly: true,
		OwnerRules:          []store.OwnerRule{store.OwnerMaintainsRequestKeys},
		Read:                core.ReadNoHistory,
		CallerIntrospection: true,
		Description: "The caller's own named invocation {id}, scoped to its key owner (requestKeyLogin): " +
			"{id, digest, steps}, with no command member and no stored response body or header. " +
			"{id} is opaque case-sensitive text of 1 to 128 letters, digits, '.', '_', ':' or '-', never " +
			"UUID-normalized; an id outside that grammar is 400 KEY_INVALID. An unknown, expired or other " +
			"owner's id answers digest null and only the requested step keys as state none. " +
			"Without step_key it returns every stored logical step of the live generation; repeated step_key " +
			"(at most 200 values, each in the same 1 to 128 character grammar) unions missing requested keys " +
			"as state none without filtering stored steps or creating state, sorted and deduplicated. " +
			"More than 200 requested values is 400 INVALID_QUERY; a malformed step_key is 400 KEY_INVALID. " +
			"Each step is {key, state, status}: a stored status means answered, otherwise a live lease means " +
			"in_flight, an abandoned recovery point means recovered, a durable commit mark means committed, " +
			"and every other step means none. A commit mark comes before the recovery point of a change outside " +
			"Dispatch's database, and after every other recovery point. status is the stored HTTP status or null. " +
			"The digest comes from Dispatch-Invocation-Digest: exactly 64 ASCII hexadecimal digits, accepted " +
			"in either case and compared byte-for-byte without normalization; Dispatch-Invocation-Id uses " +
			"the path id's grammar. Both write headers must be present once together with a valid " +
			"Idempotency-Key; an incomplete, duplicate or malformed combination is 400 KEY_INVALID. " +
			"This read answers the present only and claims, resumes or replays nothing.",
		Handler:  requestkit.Of((&Server{Server: s}).Server).GetInvocationV2,
		Resource: "invocations", Kind: core.KindItemForAPI, Key: "{id}",
		Query: requestkit.InvocationReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: invocations.Response{}},
		IDs: &core.IdRoute{
			Opaque: true,
			Reason: "an invocation id is opaque case-sensitive caller text, not a Dispatch UUID with a prefix table",
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.InvocationKeyMalformed, Code: apicode.KeyInvalid},
			{Condition: apicode.InvocationQueryTooLarge, Code: apicode.InvalidQuery},
		},
	}
})
