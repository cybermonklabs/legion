package access

import (
	"net/http"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const credentialRequestsListedText = "They are those naming the caller or a " +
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
	"caller Dispatch calls a restricted member is no approver of a secret or of a service's machine login, " +
	"so their list holds their own machine logins alone; while the broker cannot ask Dispatch what kind of " +
	"member the caller is, it holds none of those other rows either, unless the broker kept the caller as a " +
	"full member. "

// The broker is asked for the signed-in person and for a state that Dispatch has checked, so a refusal
// of either is a fault of Dispatch's own and no refusal that the caller's next request can answer.
func withoutDispatchsOwnInputs(call BrokerCall) BrokerCall {
	return call.Without(apicode.ApproverIsGroup).Without(apicode.ApproverRequired).Without(apicode.StateInput)
}

var (
	myPendingPageCall  = withoutDispatchsOwnInputs(brokerPendingCall)
	myPendingCountCall = withoutDispatchsOwnInputs(brokerPendingCountCall)
)

type myCredentialRequestsV2Query struct {
	State     string            `query:"state" enum:"pending,expired"`
	Sort      routing.QuerySort `query:"sort" enum:"requested_at" default:"-requested_at"`
	Limit     int               `query:"limit"`
	PageToken *string           `query:"page_token"`
}

type credentialRequestsPageV2 struct {
	Items []cipherwire.PendingEntry `json:"items"`
	Total *int                      `json:"total" description:"How many requests the list holds in all, read only for limit=0. Null on every other page."`
	Next  *string                   `json:"next" description:"The address of the next page, whole. Null on the last page and for limit=0."`
}

func (s *Server) listMyCredentialRequestsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(actor.ID)
	query := core.V2Query[myCredentialRequestsV2Query](r)
	if query.Limit == 0 {
		s.countMyCredentialRequestsV2(w, r, client, login, query.State)
		return
	}
	page := ciphercontrol.PendingPage{State: query.State, OldestFirst: !query.Sort.Descending, Limit: query.Limit}
	if query.PageToken != nil {
		// The client leaves an empty place out, so the broker would answer the first page again.
		if *query.PageToken == "" {
			core.WriteError(w, r, apicode.PageTokenInvalid, BrokerFixedMessages[apicode.PageTokenInvalid])
			return
		}
		page.After = *query.PageToken
	}
	answer, err := client.PendingPage(r.Context(), login, page)
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, myPendingPageCall)
		return
	}
	list, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	cipher.SortPending(list.Pending, page.OldestFirst)
	requests := credentialRequestsPageV2{Items: list.Pending}
	if requests.Items == nil {
		requests.Items = []cipherwire.PendingEntry{}
	}
	if list.NextAfter != "" {
		decoded, _ := core.DecodedV2(r)
		next := continuation.NextTarget(r.URL.EscapedPath(), decoded.Values, list.NextAfter)
		requests.Next = &next
	}
	routing.WriteJSON(w, http.StatusOK, requests)
}

func (s *Server) countMyCredentialRequestsV2(w http.ResponseWriter, r *http.Request, client *ciphercontrol.Approver, login, state string) {
	answer, err := cipher.PendingCount(r.Context(), client, login, state)
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, myPendingCountCall)
		return
	}
	count, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, credentialRequestsPageV2{Items: []cipherwire.PendingEntry{}, Total: &count.Pending})
}
