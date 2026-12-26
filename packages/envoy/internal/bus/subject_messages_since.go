package bus

import (
	"context"
	"fmt"
	"time"
)

// NextBySubjectSince reads the first message stream holds on a subject filter matches (wildcards
// allowed) that the stream stored at or after since, from the stream's leader: one stream message
// get naming start_time and next_by_subj, never a direct get (subject_messages.go's header says
// why). The stream finds the first sequence it stored at or after since, by its own stored times,
// and reads the filter's first message from there, so a reader that holds a time and no sequence
// starts where the stream's stored times say. It answers the message as LastBySubject does.
//
// A filter that matches no message stored at or after since is ErrNoMessage; its other errors are
// LastBySubject's. An empty filter is refused too, before anything is sent, as NextBySubject
// refuses one.
func (c *Client) NextBySubjectSince(ctx context.Context, stream, filter string, since time.Time) (SubjectMessage, error) {
	message, err := c.streamMessageGet(ctx, StreamRead{Stream: stream, Subject: filter}, struct {
		StartTime time.Time `json:"start_time"`
		NextFor   string    `json:"next_by_subj"`
	}{StartTime: since.UTC(), NextFor: filter}, filter)
	if err != nil {
		return SubjectMessage{}, fmt.Errorf("bus: read the first message stored at or after %s on %s of stream %s from its leader: %w", since.UTC().Format(time.RFC3339Nano), filter, stream, err)
	}
	return message, nil
}
