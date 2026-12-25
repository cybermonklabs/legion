package bus

import "github.com/nats-io/nats.go"

// ClientOn is a client of conn, a connection dialled elsewhere, with options applied to it as
// Connect applies them to the client it makes, its request wait among them. It dials nothing and
// keeps no stream, so an option that only a dial or a stream's keeper reads changes nothing.
func ClientOn(conn *nats.Conn, options ...ConnectOption) *Client {
	c := clientOf(parseConnectOptions(options))
	c.Conn = conn
	return c
}
