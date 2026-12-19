package api

// postsDeps holds the posts module's part of Deps.
type postsDeps struct {
	// AgentPublisher queues a person's targeted message on its session's own subject when neither
	// the listener's registry nor its known-session store holds that session. Nil is a deployment
	// with no NATS and no test hooks, where such a message settles failed instead.
	AgentPublisher AgentPublisher
	// OutboxPublishes is that an outbox publishes this deployment's events: cmd/dispatch sets it
	// unless NATS is disabled (DISPATCH_NATS_DISABLED=1). A mention's send then goes only once no
	// earlier event of its comment's owner still owes a send its recipient may take
	// (model.MentionCopyHolderSQL, deliverResolvedCommentMention), the order the outbox keeps for its
	// own sends; the recipient is the session the send goes to, or, for a send to a role no live
	// session holds, the role it is published for (mentionCopyRecipientOf). With no outbox no event
	// is ever sent, so there is no order to keep with them and the wait would never end: the send
	// goes at once, as it does in every test of this package that runs no outbox.
	OutboxPublishes bool
}

// PostsDepsInput holds the posts module's part of DepsInput.
type PostsDepsInput struct {
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher AgentPublisher
	// OutboxPublishes is that an outbox publishes this deployment's events; see
	// Deps.OutboxPublishes.
	OutboxPublishes bool
}

func newPostsDeps(input PostsDepsInput) postsDeps {
	return postsDeps{AgentPublisher: input.AgentPublisher, OutboxPublishes: input.OutboxPublishes}
}
