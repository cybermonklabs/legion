// The observation build sends a raw CONSUMER.NAMES page through the same request accounting
// boundaries as the listener's other raw API calls.

package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
)

// StreamConsumerNamesSubject is the notification stream's consumer-names page request.
const StreamConsumerNamesSubject = jetStreamAPIPrefix + "CONSUMER.NAMES." + Stream

// consumerNamesPage is one page of the stream's consumer names as the server answers it (nats-server
// v2.15.1 server/jetstream_api.go, JSApiConsumerNamesResponse): how many consumers the stream holds,
// the offset the page starts at, the most names a page holds (1024 on that server, JSApiNamesLimit,
// where a page of the consumer list holds 256), the names, in name order, and the error of a page
// the server refused.
type consumerNamesPage struct {
	Total     int            `json:"total"`
	Offset    int            `json:"offset"`
	Limit     int            `json:"limit"`
	Consumers []string       `json:"consumers"`
	Error     *nats.APIError `json:"error"`
}

// consumerNamesPages sends one page within ctx.
type consumerNamesPages func(ctx context.Context, offset int) (consumerNamesPage, error)

// consumerNamesOn reads the server's grant refusal as it arrives and counts each raw request
// and returned operation in owner's bank.
func consumerNamesOn(owner *Client, conn *nats.Conn) consumerNamesPages {
	bank, wait := owner.apiBank(), owner.jetStreamWait()
	return func(ctx context.Context, offset int) (page consumerNamesPage, err error) {
		defer func() { bank.operationReturned(CallerStreamSubjects, OperationAPI, err) }()
		request, err := json.Marshal(struct {
			Offset int `json:"offset"`
		}{offset})
		if err != nil {
			return consumerNamesPage{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		answer, err := refusedBy(owner, []string{StreamConsumerNamesSubject}, func() (*nats.Msg, error) {
			attempt := bank.RawAttempt(CallerStreamSubjects, StreamConsumerNamesSubject)
			answer, err := conn.RequestWithContext(ctx, StreamConsumerNamesSubject, request)
			if err != nil {
				attempt.Refused(err)
				return nil, err
			}
			attempt.Answered(answer.Data, answer.Header)
			return answer, nil
		})
		if err != nil {
			return consumerNamesPage{}, Reconnecting(err)
		}
		return decodeConsumerNamesPage(answer.Data, offset)
	}
}

// decodeConsumerNamesPage is data, the server's answer to the page asked at offset, as a whole page:
// the server's coded error for a page it refused, and an error for an answer that is no page of the
// names (one that holds no page limit, which every page the server answers carries), one that
// answers another offset than the server answers this one at (offset, or the stream's count of
// consumers where offset passes it, server/jetstream_api.go jsConsumerNamesRequest), and one that
// holds fewer names than its count, its offset and its limit say it holds. So no answer becomes
// a list with fewer consumers than the stream holds.
func decodeConsumerNamesPage(data []byte, offset int) (consumerNamesPage, error) {
	var page consumerNamesPage
	if err := json.Unmarshal(data, &page); err != nil {
		return consumerNamesPage{}, fmt.Errorf("decode the server's answer: %w", err)
	}
	if page.Error != nil {
		return consumerNamesPage{}, page.Error
	}
	if page.Limit <= 0 {
		return consumerNamesPage{}, fmt.Errorf("the server's answer holds no page of the consumer names: %.200s", data)
	}
	if answered := min(offset, page.Total); page.Offset != answered {
		return consumerNamesPage{}, fmt.Errorf("the server answered the page at offset %d with the page at offset %d", answered, page.Offset)
	}
	if held := min(page.Limit, page.Total-offset); len(page.Consumers) < held {
		return consumerNamesPage{}, fmt.Errorf("the page holds %d names, where %d consumers past offset %d and a page of %d hold %d", len(page.Consumers), page.Total, offset, page.Limit, held)
	}
	return page, nil
}

