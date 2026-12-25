//go:build unix

package testnats

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish counts as ingest only once a server's parser has read it whole: its subject, headers
// and body, the server and the client it came from, PUB and HPUB alike, each server recording its
// own clients.
func TestClientIngressRecordsCompletePayloadsAtEachServer(t *testing.T) {
	seen := map[string]bool{}
	for range 2 {
		server, _ := Start(t)
		records := server.RecordClientPublishes(t, "ingress.fixture")
		client := Connect(t, server.URL())
		if err := client.Publish("ingress.fixture.pub", []byte("plain")); err != nil {
			t.Fatal(err)
		}
		if err := client.PublishMsg(&natsgo.Msg{Subject: "ingress.fixture.hpub", Header: natsgo.Header{"Fixture": {"header"}}, Data: []byte("body")}); err != nil {
			t.Fatal(err)
		}
		if err := client.FlushWithContext(Context(t)); err != nil {
			t.Fatal(err)
		}
		got := records.Publishes(t)
		if len(got) != 2 {
			t.Fatalf("the parser recorded %d publishes, want PUB and HPUB", len(got))
		}
		if seen[got[0].Server] || got[0].Server != server.natsServer().ID() || got[0].Client == 0 || got[0].Subject != "ingress.fixture.pub" || string(got[0].Data) != "plain" || got[0].At.IsZero() {
			t.Fatalf("the PUB ingest record is %+v", got[0])
		}
		if got[1].Server != server.natsServer().ID() || got[1].Client != got[0].Client || got[1].Subject != "ingress.fixture.hpub" || string(got[1].Data) != "body" || got[1].Header.Get("Fixture") != "header" {
			t.Fatalf("the HPUB ingest record is %+v", got[1])
		}
		seen[got[0].Server] = true
	}
}

// Control: a PUB whose body has only partly arrived is not ingest, however long it waits; once the
// rest arrives the server parses it and it is recorded whole.
func TestClientIngressIgnoresAnIncompletePayload(t *testing.T) {
	server, _ := Start(t)
	records := server.RecordClientPublishes(t, "ingress.fixture")
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL(), "nats://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(conn, "CONNECT {\"verbose\":false}\r\nPUB ingress.fixture.partial 4\r\nab"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server to parse the PUB line whose body has only partly arrived", func() (int, bool) {
		records.mu.Lock()
		defer records.mu.Unlock()
		return len(records.pending), len(records.pending) == 1
	})
	if got := records.Publishes(t); len(got) != 0 {
		t.Fatalf("a PUB whose body had only partly arrived counted as ingest: %+v", got)
	}
	if _, err := fmt.Fprint(conn, "cd\r\nPING\r\n"); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("complete the payload and flush: %v", err)
		}
		if line == "PONG\r\n" {
			break
		}
		if line != "PING\r\n" {
			t.Fatalf("the server answered %q to the completed payload", line)
		}
		if _, err := fmt.Fprint(conn, "PONG\r\n"); err != nil {
			t.Fatal(err)
		}
	}
	got := records.Publishes(t)
	if len(got) != 1 || got[0].Subject != "ingress.fixture.partial" || string(got[0].Data) != "abcd" {
		t.Fatalf("the completed payload's ingest record is %+v", got)
	}
}
