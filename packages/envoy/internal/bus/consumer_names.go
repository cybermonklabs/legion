// The list of the notification stream's consumer names that a start's migration of legacy consumer
// filters reads (migrateLegacyConsumerFilters): a paginated $JS.API.CONSUMER.NAMES request of this
// package's own, sent on the connection the start ensures the stream on, each page counted where it
// is sent and each page's failure returned to the migration.
//
// nats.go v1.55.0's legacy listing methods (ConsumerNames, ConsumersInfo, StreamNames, Streams and
// the like) build a context of their own that drops the bank's trace (jsm.go:1821-1849), and end
// their channel at a page that failed with nothing to say so (jsm.go:846-870): a page the server
// refused or never answered read as a list with no consumer. So no path of this package calls them.

package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
)

// StreamConsumerNamesSubject is the subject of a page of the notification stream's consumer names,
// $JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS: the one read of a start that moves the role lanes off
// a stream that still carries them lists the stream's consumers with (consumerNamesOn). Only a
// listener's start owns the stream, and the listener beside envoy-dispatch connects as Dispatch's
// user, so of the programs' grants only the listener's and Dispatch's hold it for that read
// (natsgrant.Listener, natsgrant.Dispatch); the read-only grants hold it too (natsgrant.Measure,
// natsgrant.JSRead, and the operator hold's release).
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

// consumerNamesPages is the page of the stream's consumer names from offset on, asked within ctx: a
// whole page, or the error that kept it from the caller. A start is handed one with the context it
// ensures the stream through (ensureStreamWithConfig): the page sender of the connection it
// ensures the stream on (consumerNamesOn), or a test's own.
type consumerNamesPages func(ctx context.Context, offset int) (consumerNamesPage, error)

// consumerNamesOn is the page sender of the stream's consumer names on conn, the connection owner
// ensures the stream on: the one it is installing, before conn is owner's Conn and before
// clientOwning can find owner by it (install), or the one a reconnect hook was handed
// (ensureStreamOn). Each page is one request on conn (RequestWithContext), sent with the offset it
// starts at, read for the server's refusal of the subject as it arrives, in owner's record
// (refusedBy), so a page the grant refuses ends at once naming the refusal. Its wait is the start's
// context, which ends a page whose connection the reconnect's run gave up on, bounded by owner's
// request wait (WithRequestWait), the wait of each request of the context the start sends its other
// requests through. Each page is a raw request of the caller stream_subjects, counted at its send
// and its answer in owner's bank (WithJetStreamAPIBank), and what it returns is one operation of
// that caller, as each page of a bucket's key list is (KeyValue.subjectsPageAt): no other operation
// of the inventory holds the list (docs/architecture.md, "JetStream API requests"). An owner nil, a
// connection no client owns, reads no record and counts nothing.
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

// listConsumerNames is the name of every consumer the stream holds, read page by page through pages
// within ctx: from offset 0, each page asked at the offset past the names already taken, until the
// names taken reach the server's count, or a page holds none, as the server answers a page asked past
// a count that consumers removed meanwhile lowered. A consumer created or removed between two pages
// shifts the later offsets, so it can be listed twice or not at all, as nats.go's own listing does.
// The first page that fails ends the list with its error, so a list a failed page left out of is
// never returned, nor an empty one in its place.
func listConsumerNames(ctx context.Context, pages consumerNamesPages) ([]string, error) {
	var names []string
	for offset := 0; ; {
		observeAPIPage("consumer-names-before-page", offset, nil)
		page, err := pages(ctx, offset)
		if err != nil {
			failure := fmt.Errorf("bus: list the consumers of %s from offset %d: %w", Stream, offset, err)
			observeAPIPage("consumer-names-after-failure", offset, failure)
			return nil, failure
		}
		names = append(names, page.Consumers...)
		offset += len(page.Consumers)
		if len(page.Consumers) == 0 || offset >= page.Total {
			return names, nil
		}
	}
}
