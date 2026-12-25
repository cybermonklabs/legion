package consumernames

import natsgo "github.com/nats-io/nats.go"

func EmptyMemStore() *memStore { return emptyMemStore() }

func NewConnRequester(conn *natsgo.Conn) Requester { return connRequester{conn} }
