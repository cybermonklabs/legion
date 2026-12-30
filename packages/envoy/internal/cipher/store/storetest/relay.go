package storetest

import (
	"context"
	"net"
	"net/url"
	"sync"
	"testing"
)

// Relay answers the address of a relay to the database at databaseURL, which a program reaches with
// sslMode. It calls pass for each connection with its two ends, and closes both once pass returns, or once
// endRelay or the end of the test ends ctx.
func Relay(t testing.TB, databaseURL, sslMode string, pass func(ctx context.Context, client, server net.Conn)) (throughARelay string, endRelay func()) {
	t.Helper()
	address, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	database := address.Host
	address.Host = listener.Addr().String()
	query := address.Query()
	query.Set("sslmode", sslMode)
	address.RawQuery = query.Encode()

	ctx, end := context.WithCancel(context.Background())
	var passing sync.WaitGroup
	relay := func(client net.Conn) {
		defer client.Close()
		server, err := (&net.Dialer{}).DialContext(ctx, "tcp", database)
		if err != nil {
			return
		}
		defer server.Close()
		defer context.AfterFunc(ctx, func() {
			_ = client.Close()
			_ = server.Close()
		})()
		pass(ctx, client, server)
	}
	passing.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			passing.Go(func() { relay(client) })
		}
	})
	endRelay = sync.OnceFunc(func() {
		_ = listener.Close()
		end()
		passing.Wait()
	})
	t.Cleanup(endRelay)
	return address.String(), endRelay
}
