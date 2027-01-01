package consumernames

import (
	"context"

	natsgo "github.com/nats-io/nats.go"
)

func EmptyMemStore() *memStore { return emptyMemStore() }

func NewConnRequester(conn *natsgo.Conn) Requester { return connRequester{conn} }

func (n *Names) SelectCreating(ctx context.Context, logical string, create CreateFunc) (Selection, error) {
	return n.selectRecord(ctx, logical, CreateRequest{Create: create}, createMissing)
}
