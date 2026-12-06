package api

import (
	"reflect"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/listenerwire"
)

// The list views beside the delivery views (INFRA-7334): the sessions a page draws, or every
// session, as GET /api/v1/agents/states and GET /api/v1/agents answer them (live_list_agents.go);
// the reader's own credential requests, as GET /api/v1/credential-requests answers them; and the
// Inbox, as GET /api/v1/inbox answers it. A credential_requests or inbox view names its kind and
// nothing else, and an agents view its scope and whether it names seen. Each is answered in the
// delivery views' frames (a DeliveryLiveSnapshot, then DeliveryLiveDeltas), and is resumed with a
// DeliveryLiveResume.
const (
	agentsLiveView             = "agents"
	credentialRequestsLiveView = "credential_requests"
	inboxLiveView              = "inbox"
)

// agentsLiveBody is an agents view's body. Agents is the state row (agentStateRow) of each session
// of the view's scope that its reader may see (access.SessionClause), ordered by session id, as the
// states read orders them: for a scoped view the page of them its query names, as GET
// /api/v1/agents/states answers it, and for a view of every session the first listAgentsBound of
// them. Total counts them all, those past the page or the bound included. Complete is false when
// the clause withheld a session of the view's scope that the listener's answer lists. Listener is
// what the listener's last answer said: "answered", or "refilling" or "unreachable" when it gave
// no list, and the rows are then those of the last answer that held one.
//
// The four maps are what a full row of GET /api/v1/agents adds to a state row, for a view that
// names seen and for the sessions of its rows alone, so a page builds the full rows from the two:
// LastSeen, the listener's epoch milliseconds of the session's last registration, for every one;
// LastActivity, the moment of its newest event, for a session that wrote one; OpenAsks, the count
// of its open asks, for every one; and TmuxPlace, the pane it runs in, for a session in one, as a
// full row leaves the field out for a session in none. No entry is ever null, which a delta's map
// change reads as an entry that left. A view that does not name seen holds each map empty.
type agentsLiveBody struct {
	Agents       []agentStateRow                   `json:"agents"`
	Total        int                               `json:"total"`
	Complete     bool                              `json:"complete"`
	Listener     string                            `json:"listener"`
	LastSeen     map[string]int64                  `json:"last_seen"`
	LastActivity map[string]string                 `json:"last_activity"`
	OpenAsks     map[string]int                    `json:"open_asks"`
	TmuxPlace    map[string]listenerwire.TmuxPlace `json:"tmux_place"`
}

// credentialRequestsLiveBody is a credential_requests view's body: the reader's own requests as
// GET /api/v1/credential-requests answers them, pending rows before expired ones, each newest
// first, then by record id; Total, the count of every row, those past the view's bound included;
// and Broker, what the broker answered: "answered", "unavailable" when its last read failed and
// Pending holds the rows of the read before, or "none" on a Dispatch with no broker, whose
// Pending is null.
type credentialRequestsLiveBody struct {
	Pending []wire.PendingEntry `json:"pending"`
	Total   int                 `json:"total"`
	Broker  string              `json:"broker"`
}

// inboxLiveBody is an inbox view's body: the Inbox's first rows, as listInbox answers them and in
// its order, up to the view's bound, and Total, the count of every row, those past the bound
// included.
type inboxLiveBody struct {
	Asks  []inboxAsk `json:"asks"`
	Total int        `json:"total"`
}

// listLiveKinds is each list view kind's classes: how a delta sends its body, which
// encodeDeliveryBody and diffDeliveryBody read, as they read a delivery kind's (deliveryLiveKinds).
// A state row is keyed by its session_id; a credential request has no id of its own, so the
// pending list is keyed by its record_id; an Inbox row is keyed by its ask's id, the default. An
// agents view's seen maps are sent entry by entry, so a heartbeat sends its one last_seen entry
// and no row. Each count is sent whole, and so are an agents view's complete and listener and the
// broker's answer.
var listLiveKinds = map[string]deliveryLiveClasses{
	agentsLiveView: {
		body:  reflect.TypeFor[agentsLiveBody](),
		lists: []string{"agents"},
		ids:   map[string]string{"agents": "session_id"},
		maps:  []string{"last_seen", "last_activity", "open_asks", "tmux_place"},
		whole: map[string][]string{"total": nil, "complete": nil, "listener": nil},
	},
	credentialRequestsLiveView: {
		body:  reflect.TypeFor[credentialRequestsLiveBody](),
		lists: []string{"pending"},
		ids:   map[string]string{"pending": "record_id"},
		whole: map[string][]string{"total": nil, "broker": nil},
	},
	inboxLiveView: {
		body:  reflect.TypeFor[inboxLiveBody](),
		lists: []string{"asks"},
		whole: map[string][]string{"total": nil},
	},
}
