package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/me/inbox/mute", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Description: "Mute the caller's named Reply or Agent threads. Send threads (reply:<thread id> or " +
			"agent:<root message id>) and seen_replies keyed by those ids. A Reply entry takes its version. " +
			"An Agent entry takes newest_reply and unread_replies, using reply.id and unread_reply_ids from the list. " +
			"A row whose displayed replies have changed is left as it is. A mute marks the thread read and keeps it " +
			"in Dismissed through later writes. Muting a dismissed thread keeps its dismissal time. An already muted " +
			"thread changes nothing. The answer's dismissed count includes each new mute. The route requires named " +
			"threads and refuses filters and restore. Use dismissed false on PATCH /api/v2/me/marks or restore " +
			"on POST /api/v1/me/inbox/dismiss to put a thread back and end its mute. While creation is disabled, " +
			"a new request answers 503 INBOX_MUTE_HELD. An identical request under its original key can still replay its answer.",
		Handler:             s.muteInbox,
		Resource:            "mute",
		Kind:                kindCollection,
		Body:                requestBody{Kind: bodyJSON, Type: inboxMuteRequest{}},
		Shape:               routeShape{Status: http.StatusOK, Response: inboxDismissResponse{}},
		OAuthScopes:         v2PersonScope,
		Scope:               scopeSession,
		RefuseNewKeyedWrite: s.refuseNewInboxMute,
		Refusals: []apicode.Refusal{
			{Condition: apicode.InboxMuteInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.InboxMuteDisabled, Code: apicode.InboxMuteHeld},
		},
	}
})
