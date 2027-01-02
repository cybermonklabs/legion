package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/me/inbox/mute", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightUntilPrivate,
		Description: "Mute the caller's named Reply threads. Send threads (reply:<thread id>) and seen_replies keyed by " +
			"those ids, each entry with the version GET /api/v2/me/threads answered for the thread. A row whose " +
			"displayed replies have changed is left as it is. A mute marks the thread read and keeps it in Dismissed " +
			"through later writes. Muting a dismissed thread keeps its dismissal time. An already muted thread changes " +
			"nothing. The answer's dismissed count includes each thread that the mute took out of the Inbox. The route " +
			"requires named threads and refuses filters and restore. An Agent thread (agent:<root message id>) has no " +
			"mute: a request that names one answers 400 INBOX_MUTE_AGENT_THREAD and mutes nothing. Use dismissed false " +
			"on PATCH /api/v2/me/marks or restore on POST /api/v1/me/inbox/dismiss to put a thread back and end its " +
			"mute. While creation is disabled, a new request answers 503 INBOX_MUTE_HELD. An identical request under " +
			"its original key can still replay its answer.",
		Handler:             (&Server{Server: s}).muteInbox,
		Resource:            "mute",
		Kind:                routing.KindCollection,
		Body:                routing.RequestBody{Kind: routing.BodyJSON, Type: inboxMuteRequest{}},
		Shape:               core.RouteShape{Status: http.StatusOK, Response: inboxDismissResponse{}},
		Scope:               routing.ScopeSession,
		RefuseNewKeyedWrite: (&Server{Server: s}).refuseNewInboxMute,
		Refusals: []apicode.Refusal{
			{Condition: apicode.InboxMuteInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.InboxMuteOfAgent, Code: apicode.InboxMuteAgentThread},
			{Condition: apicode.InboxMuteDisabled, Code: apicode.InboxMuteHeld},
		},
	}
})
