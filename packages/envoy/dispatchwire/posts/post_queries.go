package posts

import "net/url"

// ThreadReadQuery reads the thread of a comment or a message as the agent session that Session
// names, so the thread shows that session's deliveries. An empty Session sends no query.
type ThreadReadQuery struct {
	Session string
}

// Values returns the query parameters of the thread read.
func (q ThreadReadQuery) Values() url.Values {
	if q.Session == "" {
		return nil
	}
	return url.Values{"session": {q.Session}}
}

// ReplyQuery asks that a reply to a post the caller already answered is posted as a follow-up,
// threaded under the caller's earlier reply. A false FollowUp sends no query.
type ReplyQuery struct {
	FollowUp bool
}

// Values returns the query parameters of the reply.
func (q ReplyQuery) Values() url.Values {
	if !q.FollowUp {
		return nil
	}
	return url.Values{"follow_up": {"true"}}
}
