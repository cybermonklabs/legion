package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// StreamConsumerNamesSubject is the subject of a request for one page of the notification stream's
// consumer names (consumerNamesOn).
const StreamConsumerNamesSubject = "$JS.API.CONSUMER.NAMES." + Stream

type consumerNamesPage struct {
	Total     int            `json:"total"`
	Offset    int            `json:"offset"`
	Limit     int            `json:"limit"`
	Consumers []string       `json:"consumers"`
	Error     *nats.APIError `json:"error"`
}

type consumerNamesPages func(ctx context.Context, offset int) (consumerNamesPage, error)

func consumerNamesOn(owner *Client, conn *nats.Conn) consumerNamesPages {
	wait := owner.jetStreamWait()
	return func(ctx context.Context, offset int) (consumerNamesPage, error) {
		request, err := json.Marshal(struct {
			Offset int `json:"offset"`
		}{offset})
		if err != nil {
			return consumerNamesPage{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		answer, err := refusedBy(owner, []string{StreamConsumerNamesSubject}, func() (*nats.Msg, error) {
			return conn.RequestWithContext(ctx, StreamConsumerNamesSubject, request)
		})
		if err != nil {
			return consumerNamesPage{}, Reconnecting(err)
		}
		page, err := decodeConsumerNamesPage(answer.Data, offset)
		eventline.APIError("consumerNamesOn", "CONSUMER.NAMES", err)
		return page, err
	}
}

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

func listConsumerNames(ctx context.Context, pages consumerNamesPages) ([]string, error) {
	var names []string
	for offset := 0; ; {
		page, err := pages(ctx, offset)
		if err != nil {
			return nil, fmt.Errorf("bus: list the consumers of %s from offset %d: %w", Stream, offset, err)
		}
		names = append(names, page.Consumers...)
		offset += len(page.Consumers)
		if len(page.Consumers) == 0 || offset >= page.Total {
			return names, nil
		}
	}
}
