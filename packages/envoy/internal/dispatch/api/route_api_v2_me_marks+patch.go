package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/me/marks", Auth: authAny, Versions: onlyV2,
		Description: "Write several of the caller's marks at once, answering updated, how many marks it wrote: an " +
			"issue item counts 1 and appends user_state.updated even where it moves no field. The body is either items, a named set, each " +
			"item {kind, id, ...fields} of one mark written as PATCH /api/v2/me/marks/{kind}/{id} writes it, every " +
			"target held to exist before anything is written, and " +
			"every item written in one transaction, so a refusal of any item writes none of them; or " +
			"the Inbox's own narrowing of its threads - filter {kind (reply, agent; both by default), priority (P0, P1, P2, P3, none, each matched " +
			"against the priority the thread's issue resolves to: its own, else that of the nearest issue above it " +
			"that has one, as the row's resolved_priority says), urgency (low, med, high, blocking, none), project (a " +
			"key, none), issue or artifact}, each " +
			"absent list meaning every value - with set read_through, marking read the unread threads it narrows " +
			"to whose newest reply is at or before read_through, an agent reply marked read by id; dismissed_through, " +
			"taking out of the Inbox the threads it narrows to whose newest reply is at or before it; or {dismissed: " +
			"false, dismissed_through?}, putting back the dismissed threads it narrows to, dismissed at or before " +
			"dismissed_through where it is given. Each time is RFC3339 and no more than a minute ahead of the server. " +
			"Both forms at once, neither, a malformed filter, and items naming one mark twice are 400 INVALID_QUERY. " +
			markWriteText + " Needs the person scope, which a project-scoped session's token does not hold. A " +
			"credential that proved a session, a token the secrets broker issued, writes through items the agent " +
			"marks of that session alone: an agent item of another session is 403 SESSION_SCOPE, and no item is " +
			"written. The filter form names no session, so with kind agent it marks agent replies across sessions. " +
			"Reading a thread or marking it read does not remove it from the Inbox. Dismissal also marks it read, " +
			"so a dismissed thread counts as unread nowhere. A person's own answer, decline or approval review " +
			"that answers an approval request dismisses the ask's thread at the write's time in the same " +
			"transaction. A person's own reply leaves the thread in the Inbox if it was there, and leaves it " +
			"dismissed if it was dismissed. An Agent reply marks the unread replies individually. A later write " +
			"by somebody else brings a dismissed thread back unread. " +
			"A named thread dismissal uses its non-negative version, not the request time. Another person's or " +
			"session's write advances that version. A named message dismissal uses newest_reply and unread_replies, " +
			"the UUIDs the page drew, with an empty unread_replies array allowed. That agent thread has no " +
			"user_threads version. Its dismissal marks those individual replies read, not the entire session. " +
			"A restore clears dismissal marks without comparing displayed replies. The filter form reads " +
			"the rows itself rather than taking displayed-reply checks from the caller.",
		Handler:  s.patchMarksV2,
		Resource: "marks", Kind: kindCollection, Key: "{kind}/{id}",
		Body: requestBody{Kind: bodyJSON, Type: marksPatchV2Input{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: markUpdatesV2{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: markStaleV2{}}},
		},
		OAuthScopes: v2PersonScope,
		Scope:       scopeSession,
		Refusals:    markWriteRefusals(),
	}
})
