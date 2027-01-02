package credentialrequests

import (
	"net/http"
	"net/url"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/me/credential-requests",
		Description: listDescription,
	},
	Policy: routing.Policy{
		Kind:         routing.KindCollection,
		Caller:       routing.Caller{Kind: routing.CallerPerson},
		Sight:        routing.SightOpenOnly,
		CrossProject: true,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:         routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		OwnPage:      brokersPage,
		Refusals: brokercall.Refusals([]apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		}, PageCall, CountCall),
	},
	Answers: routing.AnswerForm{Refusals: brokercall.RefusalAnswers(PageCall, CountCall)},
})

const listDescription = "The credential requests waiting on the caller, from the secrets broker, a page at a time: those " +
	"still pending and the expired ones nobody has dismissed, in one list ordered by requested_at, then " +
	"record_id, newest first, or oldest first with `sort=requested_at`. `state` narrows the list to those " +
	"pending or those expired. " + WhoseRequests +
	"`next` is the whole address of the next page, and null on the last one; " +
	"only `next` says that the list goes on, since a page can hold fewer requests than limit. A request " +
	"made while a caller reads the list moves none of the others to another page. " +
	"`limit=0` answers no request and in `total` how many there are in `state`, which is exact; `total` is null " +
	"on every other page, because the broker reads that page alone. A page_token that no page of the list " +
	"answered is 400 PAGE_TOKEN_INVALID. Needs the person scope. " +
	brokercall.RelayText + ", so a client tells a Dispatch with no broker from one with nothing waiting."

// WhoseRequests says which requests a person's list holds.
const WhoseRequests = "They are those naming the caller or a " +
	"group whose last good read lists the caller and is at most two hours old, a shared secret's request that " +
	"names the caller as the person responsible " +
	"for the agent that made it, names no such person, or names one who may not see it, and a service's " +
	"machine login, which anyone signed in decides (one an older broker opened naming a person is listed for " +
	"that person alone). A secret request of a private project the caller may not see is " +
	"left out, and one the broker cannot ask Dispatch about is left out while it cannot: a request for a " +
	"secret tagged with a project whatever the broker kept, and any other unless the broker kept an answer " +
	"from within the hour that showed the caller each project the request's session names or whose issue " +
	"its reason names. A secret request's approve_url is " +
	"the broker's own page where it is decided. The caller is the approver; no query names another. A " +
	"restricted member is refused with 403 RESTRICTED_MEMBER. While the broker cannot ask Dispatch what kind of " +
	"member the caller is, the list holds their own machine logins alone, unless the broker kept the caller as a " +
	"full member. "

func brokersPage(url.Values) bool { return true }

// PageCall and CountCall are what the list asks of the broker. Dispatch names the signed-in person and
// a state that Huma has checked, so a refusal of either is a fault of Dispatch's own, which no next
// request of the caller's can answer.
var (
	PageCall  = withoutDispatchsOwnInputs(brokercall.PendingPage)
	CountCall = withoutDispatchsOwnInputs(brokercall.PendingCount)
)

func withoutDispatchsOwnInputs(call brokercall.Call) brokercall.Call {
	return call.Without(apicode.ApproverIsGroup).Without(apicode.ApproverRequired).Without(apicode.StateInput)
}

type ListInput struct {
	routing.Chain
	State     string                   `query:"state" enum:"pending,expired" doc:"Narrows the list to the requests that wait, or to those that expired."`
	Sort      string                   `query:"sort" enum:"-requested_at,requested_at" default:"-requested_at" doc:"The newest first, or the oldest."`
	Limit     int                      `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most requests that the page holds. 0 answers none, and their number in total. A secrets broker that knows no pages puts its whole list on one page, whatever the limit."`
	PageToken routing.Optional[string] `query:"page_token" allowEmptyValue:"true" doc:"The place of this page. The next of the page before it holds it: send that address as it stands. It names a place alone: with another sort or state, the page holds what follows that place in the order and the state now asked for. limit=0 reads no page_token."`
}

type ListAnswer struct{ Body CredentialRequestsPageV2 }

type CredentialRequestsPageV2 struct {
	Items []cipherwire.PendingEntry `json:"items"`
	Total *int                      `json:"total" doc:"How many requests the list holds in all, read only for limit=0. Null on every other page."`
	Next  *string                   `json:"next" doc:"The address of the next page, whole. Null on the last page and for limit=0."`
}
