package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

// ErrNoMessage is wrapped by the error of a read the stream answered with no message:
// StoredHeaderBlock at a sequence that holds none. It never proves the message absent: nats-server
// v2.15.4 gives the same answer for a load error and from a leader that lost its quorum
// (server/jetstream_api.go). A caller proves absence only by a bound it reads after the miss that a
// stale answer can only weaken, such as the stream's first sequence above the place searched.
var ErrNoMessage = errors.New("bus: the stream's leader holds no such message")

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
				Sequence uint64 `json:"seq"`
				Header   []byte `json:"hdrs"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return nil, fmt.Errorf("decode the stream's answer: %w", err)
		}
		if response.Error != nil {
			eventline.APIErrorCode("Client.StoredHeaderBlock", "STREAM.MSG.GET", int(response.Error.ErrorCode))
		}
		switch {
		case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
			return nil, fmt.Errorf("%w: %w", ErrNoMessage, response.Error)
		case response.Error != nil:
			return nil, response.Error
		case response.Message == nil:
			return nil, errors.New("the stream's answer holds no message")
		case response.Message.Sequence != seq:
			return nil, otherSequence(stream, seq, response.Message.Sequence)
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

func checkName(kind, name string) error {
	if name == "" || strings.ContainsAny(name, ".*> \t\r\n") {
		return fmt.Errorf("%w: the %s name %q", ErrInvalidSubject, kind, name)
	}
	return nil
}
