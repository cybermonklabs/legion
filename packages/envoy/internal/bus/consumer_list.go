package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const consumerListReads = 3

type consumerListPage struct {
	Total     int                       `json:"total"`
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                  `json:"missing"`
	Offline   map[string]string         `json:"offline"`
	Error     *jetstream.APIError       `json:"error"`
}

func (p consumerListPage) positions() map[string]struct{} {
	names := map[string]struct{}{}
	add := func(name string) {
		if name != "" {
			names[name] = struct{}{}
		}
	}
	for _, name := range p.Missing {
		add(name)
	}
	for name := range p.Offline {
		add(name)
	}
	for _, info := range p.Consumers {
		if info != nil {
			add(info.Name)
		}
	}
	return names
}

// ListConsumers reads the consumers of stream with the paged consumer list
// ($JS.API.CONSUMER.LIST.<stream>) on conn, asked on the JetStream API with no domain or prefix, as
// listConsumers reads it: each consumer once, and every consumer the stream held all through the
// read, or an error when no read adds up (readConsumerList), where nats.go's lister
// (jetstream.Stream.ListConsumers) moves its offset on by the records a page answered alone
// (nats.go v1.55.0 jetstream/stream.go:812-837), so it answers a consumer twice when another
// closed while the server read a page, and misses one when a consumer is deleted between two
// pages. Each page is asked through the request helper: the owning client's requestConfirmed, and
// RequestConfirmedOnConn for a connection no client owns. So a page whose reply the connection's
// loss dropped fails the list at that loss with ErrRequestLostWithConnection, where nats.go's own
// request would wait out ctx, and a ctx with no deadline waits the helper's bound.
func ListConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]*jetstream.ConsumerInfo, error) {
	subject := "$JS.API.CONSUMER.LIST." + stream
	owner := clientOwning(conn)
	return listConsumers(ctx, stream, func(ctx context.Context, offset int) (consumerListPage, error) {
		request, err := json.Marshal(struct {
			Offset int `json:"offset"`
		}{offset})
		if err != nil {
			return consumerListPage{}, err
		}
		var answer *nats.Msg
		if owner != nil {
			answer, err = owner.requestConfirmed(ctx, subject, request)
		} else {
			answer, err = RequestConfirmedOnConn(ctx, conn, subject, request)
		}
		if err != nil {
			return consumerListPage{}, fmt.Errorf("bus: list the consumers of %s: %w", stream, err)
		}
		var page consumerListPage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return consumerListPage{}, fmt.Errorf("bus: decode the consumer list of %s: %w", stream, err)
		}
		if page.Error != nil {
			return consumerListPage{}, fmt.Errorf("bus: list the consumers of %s: %w", stream, page.Error)
		}
		return page, nil
	})
}

func listConsumers(ctx context.Context, stream string, page func(ctx context.Context, offset int) (consumerListPage, error)) ([]*jetstream.ConsumerInfo, error) {
	var changed []string
	for read := 1; read <= consumerListReads; read++ {
		listed, change, err := readConsumerList(ctx, page)
		if err != nil {
			return nil, err
		}
		if change == "" {
			return listed, nil
		}
		changed = append(changed, fmt.Sprintf("read %d: %s", read, change))
	}
	return nil, fmt.Errorf("bus: the consumer list of %s did not add up in %d reads: %s",
		stream, consumerListReads, strings.Join(changed, "; "))
}

func readConsumerList(ctx context.Context, page func(context.Context, int) (consumerListPage, error)) ([]*jetstream.ConsumerInfo, string, error) {
	var (
		answered []*jetstream.ConsumerInfo
		named    = map[string]struct{}{}
		unlisted = map[string]struct{}{}
		previous map[string]struct{}
		total    int
	)
	for offset := 0; ; {
		p, err := page(ctx, offset)
		if err != nil {
			return nil, "", err
		}
		if offset == 0 {
			total = p.Total
		} else if p.Total != total {
			return nil, fmt.Sprintf("the page at offset %d reported a total of %d, the first page %d", offset, p.Total, total), nil
		}
		positions := p.positions()
		if len(positions) == 0 && (offset > 0 || total > 0) {
			return nil, fmt.Sprintf("the page at offset %d named no consumer, of a total of %d", offset, total), nil
		}
		if offset > 0 {
			shared := 0
			for name := range positions {
				if _, ok := previous[name]; ok {
					shared++
				}
			}
			if shared != 1 {
				return nil, fmt.Sprintf("the page at offset %d shared %d names with the page before it, not one", offset, shared), nil
			}
		}
		for name := range positions {
			named[name] = struct{}{}
		}
		for _, name := range p.Missing {
			unlisted[name] = struct{}{}
		}
		for name := range p.Offline {
			unlisted[name] = struct{}{}
		}
		answered = append(answered, p.Consumers...)
		end := offset + len(positions)
		if end >= total {
			break
		}
		if end-1 <= offset {
			return nil, fmt.Sprintf("the page at offset %d named %d consumers, short of a total of %d", offset, len(positions), total), nil
		}
		offset, previous = end-1, positions
	}
	if len(named) != total {
		return nil, fmt.Sprintf("its pages named %d distinct consumers, of a total of %d", len(named), total), nil
	}
	handed := map[string]struct{}{}
	return slices.DeleteFunc(answered, func(info *jetstream.ConsumerInfo) bool {
		if info == nil || info.Name == "" {
			return true
		}
		if _, gone := unlisted[info.Name]; gone {
			return true
		}
		if _, twice := handed[info.Name]; twice {
			return true
		}
		handed[info.Name] = struct{}{}
		return false
	}), "", nil
}
