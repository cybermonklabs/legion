package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// A call that connects a NATS client (nats.Connect, or the Connect method of nats.Options, as the
// bus client connects) is a row from the call to the NATS server, named "NATS connection". It
// waits for the server, unless the call's package sets RetryOnFailedConnect: then it is named "NATS
// connection in the background", so that a program's waiting and background connects are two
// lines. A shared helper's connect is one row, at the helper's call; each program that reaches it
// places it. A call that does not connect gives no such row. No program had a line to the NATS
// server for its connection: the agent's and the secrets broker's links to NATS were missing.
func TestNATSConnectRowsRunToTheServer(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"conn/conn.go": `package conn

import "github.com/nats-io/nats.go"

// Connect is the shared helper several programs call.
func Connect(urls string, options ...nats.Option) (*nats.Conn, error) {
	return nats.Connect(urls, options...)
}
`,
		"bus/bus.go": `package bus

import "github.com/nats-io/nats.go"

func inBackground() nats.Option {
	return func(o *nats.Options) error {
		o.RetryOnFailedConnect = true
		return nil
	}
}

func Dial(servers []string, background bool) (*nats.Conn, error) {
	next := nats.GetDefaultOptions()
	next.Servers = servers
	if background {
		if err := inBackground()(&next); err != nil {
			return nil, err
		}
	}
	result := make(chan *nats.Conn, 1)
	go func() {
		conn, _ := next.Connect()
		result <- conn
	}()
	return <-result, nil
}
`,
		"cmd/one/main.go": `package main

import (
	"example.org/fixture/conn"
	"github.com/nats-io/nats.go"
)

func main() {
	nc, _ := conn.Connect("nats://one:4222", nats.Name("one"))
	nc.Publish("fixture.one", nil)
}
`,
		"cmd/two/main.go": `package main

import (
	"example.org/fixture/bus"
	"example.org/fixture/conn"
)

func main() {
	conn.Connect("nats://two:4222")
	bus.Dial([]string{"nats://two:4222"}, true)
}
`,
	})
	rows := natsRows(w)
	var connects []row
	for _, r := range rows {
		if r.Name == natsConnectName || r.Name == natsConnectBackgroundName {
			connects = append(connects, r)
		}
	}
	if len(connects) != 2 {
		t.Fatalf("want one connection row for each connect call (the helper's and the bus's), got %d: %+v", len(connects), connects)
	}
	for expr, wantWaits := range map[string]bool{
		`nats.Connect(urls, options...)`: true,
		`next.Connect()`:                 false,
	} {
		r := natsRowAt(t, rows, expr)
		if got, _ := json.Marshal(r.To); string(got) != `{"thing":"nats"}` {
			t.Fatalf("%s: to %s, want the NATS server", expr, got)
		}
		if len(r.Via) != 1 {
			t.Fatalf("%s: want one via, got %+v", expr, r.Via)
		}
		v := r.Via[0]
		wantName := natsConnectName
		if !wantWaits {
			wantName = natsConnectBackgroundName
		}
		if r.Name != wantName || v.Medium != "nats" || v.Role != "call" || v.Name != wantName || v.Open != "" || v.Waits != wantWaits {
			t.Fatalf("%s: via %+v, want a NATS connection call that waits=%v", expr, v, wantWaits)
		}
		if !wantWaits && !strings.Contains(v.How, "RetryOnFailedConnect") {
			t.Fatalf("%s: a connect that may not wait must cite RetryOnFailedConnect: %q", expr, v.How)
		}
		if wantWaits && !strings.Contains(v.How, "github.com/nats-io/nats.go.Connect") {
			t.Fatalf("%s: the how must name the connect call: %q", expr, v.How)
		}
	}
	if r := natsRowAt(t, rows, `nc.Publish("fixture.one", nil)`); r.Name == natsConnectName {
		t.Fatalf("a publish is not a connection: %+v", r)
	}
}
