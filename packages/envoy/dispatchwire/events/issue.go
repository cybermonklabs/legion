package events

import (
	"encoding/json"
	"net/url"
	"strconv"
	"time"
)

// Event is the immutable event-log record for a Dispatch mutation.
type Event[Actor, Payload, Scope any] struct {
	ID             int64                      `json:"id"`
	IssueKey       *string                    `json:"issue_key"`
	ArtifactID     *string                    `json:"artifact_id"`
	ProjectKey     *string                    `json:"-"`
	Project        string                     `json:"project"`
	Seq            int                        `json:"seq"`
	Type           string                     `json:"type"`
	Actor          Actor                      `json:"actor"`
	Notify         bool                       `json:"notify"`
	CreatedAt      time.Time                  `json:"created_at"`
	Payload        Payload                    `json:"payload"`
	Trees          map[string]json.RawMessage `json:"trees,omitempty"`
	Scope          Scope                      `json:"-"`
	QuotedAskScope Scope                      `json:"-"`
}

// IssuePageQuery selects events after a sequence number.
type IssuePageQuery struct {
	After int
	Limit int
	AsOf  string
}

// Values encodes the sequence window in oldest-first order.
func (q IssuePageQuery) Values() url.Values {
	values := url.Values{"after": {strconv.Itoa(q.After)}, "limit": {strconv.Itoa(q.Limit)}}
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	return values
}
