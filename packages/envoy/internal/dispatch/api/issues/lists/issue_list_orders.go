package lists

import (
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

const (
	sortCreated      = "created"
	sortDeliveryRank = "delivery_rank"
)

var (
	issueKeyColumn     = keyset.Column{SQL: "i.key", Type: keyset.Text}
	issueCreatedColumn = keyset.Column{SQL: "i.created_at", Type: keyset.Time}
	issueRankColumn    = keyset.Column{SQL: "i.rank", Type: keyset.Text}
	issueClosedColumn  = keyset.Column{SQL: "i.closed_at", Type: keyset.Time, Empty: keyset.EmptyAlwaysLast}

	issuesByStatus = keyset.Order{Name: issuelist.SortStatus, Columns: []keyset.Column{
		{SQL: issuekit.IssueStatusCase, Type: keyset.Integer, Empty: keyset.EmptyLast},
		issueRankColumn, issueCreatedColumn, issueKeyColumn,
	}}
	issuesByRank    = keyset.Order{Name: issuelist.SortRank, Columns: []keyset.Column{issueRankColumn, issueCreatedColumn, issueKeyColumn}}
	issuesByCreated = keyset.Order{Name: sortCreated, Fixed: true, Columns: []keyset.Column{issueCreatedColumn, issueKeyColumn}}
	issuesByClosed  = keyset.Order{Name: issuelist.SortClosed, Columns: []keyset.Column{issueClosedColumn, issueKeyColumn}}

	issuesByDeliveryRank = keyset.Order{Name: sortDeliveryRank, Columns: []keyset.Column{{Type: keyset.Text}}}
)

// V2IssueOrders are the orders of the two issue lists of /api/v2. Only an issue's creation time and
// key never change, so created alone is fixed: a change of status, which closes or opens an issue too,
// or a move in the delivery order takes an issue to another place of the others. The order by delivery rank
// has no statement: the server ranks the whole list on each page, and a row's place is its
// deliveryrank.Admission.SortKey.
var V2IssueOrders = []keyset.Order{issuesByStatus, issuesByRank, issuesByCreated, issuesByClosed, issuesByDeliveryRank}

// V2IssueOwnPage says of an issue list's query that it reads the changes after an event, by the
// cursor of changed_after, or a later page of a list that continuation=true kept.
func V2IssueOwnPage(query url.Values) bool {
	if query.Has("changed_after") {
		return true
	}
	_, err := continuation.DecodeToken(query.Get("page_token"))
	return err == nil
}

type v2Order int

const (
	v2OrderStatus v2Order = iota
	v2OrderStatusReversed
	v2OrderRank
	v2OrderRankReversed
	v2OrderCreated
	v2OrderCreatedReversed
	v2OrderClosed
	v2OrderClosedReversed
)

var v2Orders = []v2Order{
	v2OrderStatus, v2OrderStatusReversed, v2OrderRank, v2OrderRankReversed,
	v2OrderCreated, v2OrderCreatedReversed, v2OrderClosed, v2OrderClosedReversed,
}

func v2OrderOf(sort core.QuerySort) v2Order {
	named := slices.IndexFunc(v2OrderKeysets[:], func(order keyset.Order) bool { return order.Name == sort.Field })
	if named < 0 {
		panic("v2OrderOf: no statement of the issue list reads the order " + sort.Field)
	}
	if sort.Descending {
		named++
	}
	return v2Order(named)
}

func (o v2Order) closed() bool { return o == v2OrderClosed || o == v2OrderClosedReversed }

func (o v2Order) ofColumns() bool {
	switch o {
	case v2OrderRank, v2OrderRankReversed, v2OrderCreated, v2OrderCreatedReversed:
		return true
	}
	return false
}

var v2OrderKeysets = [...]keyset.Order{
	v2OrderStatus:          issuesByStatus,
	v2OrderStatusReversed:  issuesByStatus.Reversed(),
	v2OrderRank:            issuesByRank,
	v2OrderRankReversed:    issuesByRank.Reversed(),
	v2OrderCreated:         issuesByCreated,
	v2OrderCreatedReversed: issuesByCreated.Reversed(),
	v2OrderClosed:          issuesByClosed,
	v2OrderClosedReversed:  issuesByClosed.Reversed(),
}

func (o v2Order) keyset() keyset.Order { return v2OrderKeysets[o] }

func (o v2Order) terms() string { return o.keyset().Terms() }

func (o v2Order) place() string { return o.keyset().Place() }

func (o v2Order) columns() string {
	switch o {
	case v2OrderCreated, v2OrderCreatedReversed:
		return `i.key, i.created_at`
	case v2OrderRank, v2OrderRankReversed:
		return `i.key, i.created_at, i.rank`
	case v2OrderClosed, v2OrderClosedReversed:
		return `i.key, i.closed_at`
	}
	return `i.key, i.created_at, i.rank, i.status`
}

type v2PlacedKey struct {
	key   string
	place keyset.Place
}

func placeOfKey(key v2PlacedKey) keyset.Place { return key.place }

func placeItself(place keyset.Place) keyset.Place { return place }
