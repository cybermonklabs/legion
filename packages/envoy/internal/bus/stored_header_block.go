package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go/jetstream"
)

// StoredHeaderBlock reads the header block stream stores for its message at sequence seq from the
// stream's leader, byte for byte: one stream message get naming seq alone, never a direct get
// and never with no_hdr, which answers no block. nats.go's decoder,
// GetMsg's and DecodeHeadersMsg's, stops at a block's first empty line and keeps no raw copy, so it
// reads a block that holds bytes past that line as less than the stream holds; this answers all of
// it. A message with no headers answers an empty block that is not nil. A sequence the stream holds
// no message at is ErrNoMessage, and a stream name that would not stay one subject token
// ErrInvalidSubject; its other errors are requestConfirmed's and the stream's other error answers.
func (c *Client) StoredHeaderBlock(ctx context.Context, stream string, seq uint64) ([]byte, error) {
	block, err := func() ([]byte, error) {
		if err := checkName("stream", stream); err != nil {
			return nil, err
		}
		request := append(strconv.AppendUint([]byte(`{"seq":`), seq, 10), '}')
		reply, err := c.requestConfirmed(ctx, jsAPI("STREAM.MSG.GET", stream), request)
		if err != nil {
			return nil, err
		}
		var response struct {
			Message *struct {
				Header []byte `json:"hdrs"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return nil, fmt.Errorf("decode the stream's answer: %w", err)
		}
		switch {
		case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
			return nil, fmt.Errorf("%w: %w", ErrNoMessage, response.Error)
		case response.Error != nil:
			return nil, response.Error
		case response.Message == nil:
			return nil, errors.New("the stream's answer holds no message")
		}
		return response.Message.Header, nil
	}()
	if err != nil {
		return nil, fmt.Errorf("bus: read the header block of the message at sequence %d of stream %s from its leader: %w", seq, stream, err)
	}
	if block == nil {
		return []byte{}, nil
	}
	return block, nil
}
