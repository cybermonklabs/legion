package posts

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/recipients"
)

// CommentThreadFollower is one session that a comment thread reaches, as PUT and GET
// /api/v2/comments/{id}/followers answer it. Title is the newest title the session stamped, empty
// where it stamped none or the caller may not see the session. How says why the thread reaches
// it: explicit, writer, document or spec. The answer of PUT also names the audience of the write.
type CommentThreadFollower struct {
	SessionID       string                      `json:"session_id"`
	Title           string                      `json:"title"`
	How             string                      `json:"how"`
	WriteRecipients *recipients.WriteRecipients `json:"write_recipients,omitempty"`
}

// CommentThreadFollowers is the answer of GET /api/v2/comments/{id}/followers: every session that
// the thread reaches, in one answer with no page. T is CommentThreadFollower, or json.RawMessage
// to keep each row as Dispatch sent it.
type CommentThreadFollowers[T any] struct {
	Followers []T `json:"followers"`
}

// CommentThreadLeft is the answer 200 of DELETE /api/v2/comments/{id}/followers/{session_id}, the
// route's WriteEmptyResponse: Value is null, and WriteRecipients names the audience of the write.
// Dispatch may answer 204 with no body in its place.
type CommentThreadLeft struct {
	Value           *struct{}                   `json:"value"`
	WriteRecipients *recipients.WriteRecipients `json:"write_recipients,omitempty"`
}

// Subscriber is one session that GET /api/v2/issues/{key}/subscribers lists: a session subscribed
// to the issue's topics, or one with an open unsubscribe request on the issue. LastSeen is the
// session's last heartbeat, Topics the topics it holds, Removable false where only a broader topic
// matches, and Via the first broader topic that matches.
type Subscriber struct {
	SessionID            string   `json:"session_id"`
	Title                string   `json:"title"`
	Live                 bool     `json:"live"`
	State                *string  `json:"state,omitempty"`
	LastSeen             int64    `json:"last_seen"`
	Topics               []string `json:"topics"`
	Removable            bool     `json:"removable"`
	UnsubscribeRequested *bool    `json:"unsubscribe_requested,omitempty"`
	Via                  *string  `json:"via,omitempty"`
}

// SubscriberPageQuery names one page of the subscribers of an issue: at most Limit rows, from 1 to
// 200, after the first Offset rows.
type SubscriberPageQuery struct {
	Limit, Offset int
}

// Values returns the query parameters limit and offset, both always sent.
func (q SubscriberPageQuery) Values() url.Values {
	return url.Values{"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)}}
}

// IssueRefQuery finds the issues that an external reference, owner/repo#n, is linked to, as GET
// /api/v2/issues?ref= lists them.
type IssueRefQuery struct {
	Ref string
}

// Values returns the query parameter ref.
func (q IssueRefQuery) Values() url.Values {
	return url.Values{"ref": {q.Ref}}
}
