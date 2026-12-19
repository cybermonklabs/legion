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

// consumerListReads is how many times listConsumers reads a consumer list from its start before it
// gives the list up. A read that does not add up met a change of the stream's consumers while it
// read: a consumer that closed between the server's listing and its info, which the server takes
// out of the stream's consumers in the same call that closed it (nats-server v2.15.1
// server/consumer.go:6750-6856, stopWithFlags), or a create or a delete between two pages. Each is
// one consumer's create or delete, done by the time the next read asks again, a round trip later,
// so that read adds up unless another change meets it too. Three reads let two changes in a row
// pass. A list that changes under each of three reads changes as fast as it is read, so no read of
// it can show that it holds every consumer the stream held all through it; its caller then acts on
// no list and lists again at its own next turn (the listener's sweep at its next pass, each relay
// with a read of its own consumer at the start), rather than a loop holding the call while the
// stream's consumers go on changing. The one list that fails every read with no change is a
// clustered stream's whose order moves from page to page (readConsumerList).
const consumerListReads = 3

// consumerListPage is one page of the consumer list ($JS.API.CONSUMER.LIST): the fields of
// nats-server v2.15.1's JSApiConsumerListResponse (server/jetstream_api.go:905-911) a reader of
// the pages takes. Consumers holds the records the server answered; Missing the names of consumers
// it holds and could not answer; and Offline, name to reason, the consumers it reports offline,
// whose names are in Missing too. A clustered server reports each position of its page in those
// fields. For a consumer all of whose peers are offline it puts a stand-in record in Consumers,
// with the consumer's config, created time and cluster but an empty name, beside the consumer's
// name in Missing (server/jetstream_cluster.go:12091-12100), and a consumer whose own answer and an
// offline answer both reach it is in Consumers and in Offline and Missing (12125-12135). A single
// server reports an offline consumer in Offline and Missing and an answered one in Consumers, and
// reports a consumer that closed between its listing and its info in no field, while its Total
// still counts it (server/jetstream_api.go:5523-5538, server/consumer.go:3546-3548).
type consumerListPage struct {
	Total     int                       `json:"total"`
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                  `json:"missing"`
	Offline   map[string]string         `json:"offline"`
	Error     *jetstream.APIError       `json:"error"`
}

// positions is the page's positions: the distinct names, empty ones aside, across its Consumers,
// Missing and Offline together. So a consumer is one position however many fields name it, and the
// empty-named stand-in record of a consumer whose peers are all offline is none beside its name in
// Missing.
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
// pages.
func ListConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]*jetstream.ConsumerInfo, error) {
	subject := "$JS.API.CONSUMER.LIST." + stream
	listed, err := listConsumers(ctx, stream, func(ctx context.Context, offset int) (consumerListPage, error) {
		request, err := json.Marshal(struct {
			Offset int `json:"offset"`
		}{offset})
		if err != nil {
			return consumerListPage{}, err
		}
		answer, err := conn.RequestWithContext(ctx, subject, request)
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
	if err != nil {
		return nil, err
	}
	return listed.Consumers, nil
}

// listConsumers reads the consumer list of stream through page, which asks for the page at an
// offset, and answers the consumers it lists: each answered record whose name is not empty and
// that no page names in Missing or Offline, once, in the order the pages answer them. So it
// answers neither a consumer the server could not read nor the stand-in of one whose peers are all
// offline (consumerListPage). Beside them it answers the names the same read's pages report
// missing and offline (ConsumerList.Missing, ConsumerList.Offline), and no Selections. It answers
// only from a read whose pages add up to one list (readConsumerList), collected whole before it is
// answered, so a caller never acts on a read it then throws away, and reads a list that does not
// add up again from its start, up to consumerListReads reads; past them it fails, naming stream
// and why each read did not add up. A page that fails fails the list with its error: one the NATS
// user may not ask for, one lost with its connection, or one whose ctx ended.
func listConsumers(ctx context.Context, stream string, page func(ctx context.Context, offset int) (consumerListPage, error)) (ConsumerList, error) {
	var changed []string
	for read := 1; read <= consumerListReads; read++ {
		listed, change, err := readConsumerList(ctx, page)
		if err != nil {
			return ConsumerList{}, err
		}
		if change == "" {
			return listed, nil
		}
		changed = append(changed, fmt.Sprintf("read %d: %s", read, change))
	}
	return ConsumerList{}, fmt.Errorf("bus: the consumer list of %s did not add up in %d reads: %s",
		stream, consumerListReads, strings.Join(changed, "; "))
}

// readConsumerList reads the consumer list once, from its start, through page. The server sorts
// a stream's consumers and answers a page with the positions from its offset on (nats-server
// v2.15.1 server/jetstream_api.go:5514-5543, server/jetstream_cluster.go:12022-12039), so a page's
// positions (consumerListPage.positions) are a run of the list. Each page after the first is asked
// at the offset of the last position of the page before it, so the two pages share that one
// consumer where the list did not move between them. The order of the names a page reports need
// not be the list's order: a clustered server sorts by the configured name and reports the
// assigned one (server/jetstream_cluster.go:12022-12025, 12100, 12128), and a consumer made on the
// bare create subject is given a generated name while its configured name stays empty
// (12608-12621), so it sorts first whatever that name. So the read counts the names two pages share
// rather than reading which name a page begins with. Such consumers tie on the empty name, and the
// server copies the stream's consumers out of a map and sorts them with a sort that keeps no order
// among ties (12017-12024), so their order moves from one request to the next: a list that holds
// more of them than a page, 256, almost never adds up, and its list fails though nothing changed.
// Nothing here makes such a consumer; nats.go's jetstream package names each consumer it creates.
//
// The read adds up when every page reports the first page's total, each page after the first
// shares exactly one name with the page before it, and the pages together name as many distinct
// consumers as that total counts. It then answers the consumers the pages answered, with the
// names, empty ones aside, its pages report missing, each once in the order the pages report them,
// and offline, with the reason the last page that names one gives (ConsumerList), and "".
// Otherwise it answers why not, at the first page that shows it:
//   - A page reports another total: a consumer was created or deleted between two pages.
//   - A page shares no name, or two, with the page before it: a delete or a create before its
//     offset moved the list by one, which the total does not show where a create or a delete past
//     it came too; the shared consumer closed between the two pages; or, on a single server, a
//     consumer of the page before closed while the server read that page, so the server walked
//     past it to its page limit of records and that page covered one position more than it named
//     (server/jetstream_api.go:5523-5538).
//   - A page names no consumer past its offset, or no consumer past the one it shares, short of
//     the total: a single server counts in its total a consumer that closed between its listing
//     and its info, and names it in no field (server/consumer.go:3546-3548).
//   - The pages together name fewer distinct consumers than the total, which the rule of one
//     shared name does not rule out where a page names again a consumer of a page before the one
//     it follows.
//
// The read ends once its pages' positions reach the total, which is how it ends at a list its
// first page holds whole, an empty one among them, whose page reports a total of 0.
func readConsumerList(ctx context.Context, page func(context.Context, int) (consumerListPage, error)) (ConsumerList, string, error) {
	var (
		answered []*jetstream.ConsumerInfo
		named    = map[string]struct{}{}
		unlisted = map[string]struct{}{}
		missed   map[string]struct{}
		missing  []string
		offline  map[string]string
		previous map[string]struct{}
		total    int
	)
	for offset := 0; ; {
		p, err := page(ctx, offset)
		if err != nil {
			return ConsumerList{}, "", err
		}
		if offset == 0 {
			total = p.Total
		} else if p.Total != total {
			return ConsumerList{}, fmt.Sprintf("the page at offset %d reported a total of %d, the first page %d", offset, p.Total, total), nil
		}
		positions := p.positions()
		if len(positions) == 0 && (offset > 0 || total > 0) {
			return ConsumerList{}, fmt.Sprintf("the page at offset %d named no consumer, of a total of %d", offset, total), nil
		}
		if offset > 0 {
			shared := 0
			for name := range positions {
				if _, ok := previous[name]; ok {
					shared++
				}
			}
			if shared != 1 {
				return ConsumerList{}, fmt.Sprintf("the page at offset %d shared %d names with the page before it, not one", offset, shared), nil
			}
		}
		for name := range positions {
			named[name] = struct{}{}
		}
		for _, name := range p.Missing {
			unlisted[name] = struct{}{}
			if _, kept := missed[name]; name != "" && !kept {
				if missed == nil {
					missed = map[string]struct{}{}
				}
				missed[name] = struct{}{}
				missing = append(missing, name)
			}
		}
		for name, reason := range p.Offline {
			unlisted[name] = struct{}{}
			if name != "" {
				if offline == nil {
					offline = map[string]string{}
				}
				offline[name] = reason
			}
		}
		answered = append(answered, p.Consumers...)
		end := offset + len(positions)
		if end >= total {
			break
		}
		// The next page begins at this page's last position, so a page that names no position
		// past the one it begins with, short of the total, moves the read on to no new one.
		if end-1 <= offset {
			return ConsumerList{}, fmt.Sprintf("the page at offset %d named %d consumers, short of a total of %d", offset, len(positions), total), nil
		}
		offset, previous = end-1, positions
	}
	if len(named) != total {
		return ConsumerList{}, fmt.Sprintf("its pages named %d distinct consumers, of a total of %d", len(named), total), nil
	}
	handed := map[string]struct{}{}
	consumers := slices.DeleteFunc(answered, func(info *jetstream.ConsumerInfo) bool {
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
	})
	return ConsumerList{Consumers: consumers, Missing: missing, Offline: offline}, "", nil
}
