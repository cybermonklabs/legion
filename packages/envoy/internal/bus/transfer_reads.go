package bus

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// TransferReads is the API for the reads of the records of sessions' moves (native.TransfersBucket) and of the
// entries of Legion's agents (LegionAgentBucket). The server answers each on an address under
// TransferReplyPrefix.
func TransferReads(client *Client) JetStreamAPI {
	return JetStreamAPI{Requests: wholeListRequests{ownReplyRequests{client: client}}}
}

type ownReplyRequests struct{ client *Client }

func (r ownReplyRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return askOnOwnReply(ctx, r.client, &nats.Msg{Subject: subject, Data: data})
}

type wholeListRequests struct{ ownReplyRequests }

func (r wholeListRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	answer, err := r.ownReplyRequests.RequestWithContext(ctx, subject, data)
	stream, listed := strings.CutPrefix(subject, jsAPI("STREAM.INFO", ""))
	if err != nil || !listed {
		return answer, err
	}
	page, err := decodeSubjectsPage(answer.Data, stream)
	eventline.APIError("wholeListRequests.RequestWithContext", "STREAM.INFO", err)
	if err != nil {
		return nil, err
	}
	if len(page.State.Subjects) != page.Total {
		return nil, fmt.Errorf("the stream's leader lists %d of the %d subjects it counts", len(page.State.Subjects), page.Total)
	}
	return answer, nil
}
