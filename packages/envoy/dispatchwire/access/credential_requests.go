package access

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
)

// CredentialRequestsQuery names one page of GET /api/v2/credential-requests.
type CredentialRequestsQuery struct {
	dispatchwire.PageQuery
}

// Values encodes the page, its limit and its offset both.
func (q CredentialRequestsQuery) Values() url.Values {
	return url.Values{"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)}}
}

// CredentialRequestPage is one page of GET /api/v2/credential-requests, the credential requests
// that wait on the caller, as the secrets broker lists them. Total is a pointer, so a reader
// tells an answer with no total, which is no list, from an empty list. Item is CredentialRequest,
// or json.RawMessage for a reader that passes each row on as Dispatch sent it.
type CredentialRequestPage[Item any] struct {
	Items  []Item `json:"items"`
	Total  *int   `json:"total"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

// CredentialRequest is one credential request that waits on the caller: a secret request, a
// machine login or a Dispatch sign-in, which names the scopes it asks for in DispatchScopes and
// is the only kind that does. State is pending or expired, and a row with no state is pending.
// RequestedAt and ExpiresAt are RFC 3339 times, kept as Dispatch sent them. ApproveURL is the
// broker's page where a secret request is decided.
type CredentialRequest struct {
	RecordID       string                    `json:"record_id"`
	Kind           string                    `json:"kind"`
	Identifiers    []string                  `json:"identifiers"`
	DispatchScopes *[]string                 `json:"dispatch_scopes"`
	RequestedAt    string                    `json:"requested_at"`
	State          *string                   `json:"state"`
	ExpiresAt      *string                   `json:"expires_at"`
	Reason         *string                   `json:"reason"`
	Session        *CredentialRequestSession `json:"session"`
	ApproveURL     *string                   `json:"approve_url"`
}

// CredentialRequestSession is the two session ids of a credential request, each null where it
// was never set: Request, the id the request stated in its body, and Enrollment, the id the
// requesting session's enrollment stated.
type CredentialRequestSession struct {
	Request    *string `json:"request"`
	Enrollment *string `json:"enrollment"`
}
