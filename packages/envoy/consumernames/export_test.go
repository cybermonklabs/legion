package consumernames

import natsgo "github.com/nats-io/nats.go"

// EmptyMemStore lets the external contract run, which must be external because consumernamestest
// imports this package, open the protocol rows' store.
func EmptyMemStore() *memStore { return emptyMemStore() }

// NewConnRequester lets the external contract run open KVStore over the test's own connection
// (connRequester), as this package's rows do.
func NewConnRequester(conn *natsgo.Conn) Requester { return connRequester{conn} }
