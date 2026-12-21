package bus

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

// fakeNATS is the address of a server that serves each client connection it takes: it answers the
// client's first PING, then writes after, raw protocol lines, to it, and reads what the client
// sends until the connection ends; it is closed when t ends. It serves every connection, not the
// first alone, since a client whose handshake a loaded machine cuts at connectTimeout dials again.
// pong is closed once the server has read, on any connection, a PONG the client sent after after
// was written: the client sends one only to answer a PING of the server's (nats.go v1.55.0
// processPing), once its parser has taken that PING, and the client's own PINGs are not PONGs.
func fakeNATS(t *testing.T, after string) (address string, pong <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	ponged := make(chan struct{})
	var once sync.Once
	serve := func(conn net.Conn) {
		defer conn.Close()
		_, _ = io.WriteString(conn, `INFO {"server_id":"fake","version":"2.10.0","proto":1,"max_payload":1048576}`+"\r\n")
		lines := bufio.NewReader(conn)
		// next reads the client's lines until one starts with op, and reports whether one did
		// before the connection ended.
		next := func(op string) bool {
			for {
				line, err := lines.ReadString('\n')
				if err != nil {
					return false
				}
				if strings.HasPrefix(line, op) {
					return true
				}
			}
		}
		if !next("PING") {
			return
		}
		_, _ = io.WriteString(conn, "PONG\r\n"+after)
		if !next("PONG") {
			return
		}
		once.Do(func() { close(ponged) })
		_, _ = io.Copy(io.Discard, lines)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return listener.Addr().String(), ponged
}

// A server's bytes the NATS client cannot parse, after the handshake, end the connection with an
// error the client formats from them, quoting them - its parser's (`nats: Parse Error [0]: '…'`) and
// processMsgArgs' for a MSG line it cannot read - and the bus's `envoy nats disconnected` line
// names that cause as a protocol error from the server, printing no part of a made-up marker in
// those bytes; no line the bus logs for the client holds it. The control is the same server sending
// a valid PING: the client answers it with a PONG, and once the server has read that the
// connection is up and no disconnect has been logged. Each row has its own server, logger and
// environment, so the rows run in parallel.
func TestAServersUnreadableBytesReachNoBusLine(t *testing.T) {
	t.Parallel()
	const marker = "madeUpServerBytesMarker0123456789"
	for _, tc := range []struct {
		name, after string
		protocol    bool
	}{
		{"a protocol operation the parser does not know", "XYZ " + marker + "\r\n", true},
		{"a MSG line processMsgArgs cannot read", "MSG legion.x " + marker + "\r\n", true},
		{"control: a valid PING", "PING\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := captureLogs()
			name := "server-bytes-" + strings.ReplaceAll(tc.name, " ", "-")
			address, pong := fakeNATS(t, tc.after)
			nc, err := Dial(name, []string{"nats://" + address}, lookupOf(nil), startDeadline(t), WithLogger(logs.logger))
			require.NoError(t, err)
			defer nc.Close()
			disconnect := func() map[string]any {
				for _, record := range logs.records(t) {
					if record["name"] == name && record["msg"] == "envoy nats disconnected" {
						return record
					}
				}
				return nil
			}
			if tc.protocol {
				testwait.Until(t, "the client's `envoy nats disconnected` line (the last read is every line logged)", func() (string, bool) {
					return logs.String(), disconnect() != nil
				})
				nc.Close()
				var mine []string
				for _, record := range logs.records(t) {
					if record["name"] == name {
						mine = append(mine, fmt.Sprint(record))
					}
				}
				for i := 0; i+10 <= len(marker); i++ {
					require.NotContains(t, strings.Join(mine, "\n"), marker[i:i+10], "a bus line prints a run of the made-up marker")
				}
				require.Equal(t, natsconn.ConnectionProtocolError, disconnect()["error"], "the disconnect's cause is not the protocol class")
				return
			}
			// The client answers the server's PING with a PONG once its parser has taken the PING,
			// and a parse failure ends the connection with no PONG. So the PONG is the later
			// action's effect the row waits for before it reads the connection and the log: by then
			// the client has handled the PING. The fake answers only the handshake's PING, so the
			// control flushes nothing.
			testwait.Receive(t, "the server to read the client's PONG to its PING", pong)
			require.True(t, nc.IsConnected(), "the connection did not stay up on a valid PING")
			require.Nil(t, disconnect(), "a disconnect was logged on a valid PING")
		})
	}
}

// The async error line names its error by its class, as every bus line does: an error nats.go
// formatted from what the server sent (its parser's, quoting the bytes), or any other it has no
// class for, prints none of its text, and nats.go's own fixed words print as they are. The control
// is the slow consumer's error, which prints whole. Each row builds the options over a logger of its
// own and reads nothing the process shares, so the rows run in parallel.
func TestTheAsyncErrorLinePrintsItsClass(t *testing.T) {
	t.Parallel()
	const marker = "madeUpAsyncErrorMarker0123456789"
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"the parser's error, quoting the bytes the server sent", fmt.Errorf("nats: Parse Error [%d]: '%s'", 0, "XYZ "+marker), natsconn.ConnectionProtocolError},
		{"an error with no class", errors.New("websocket read of " + marker + " failed"), natsconn.ConnectionUnprinted},
		{"control: the slow consumer's error", nats.ErrSlowConsumer, nats.ErrSlowConsumer.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := captureLogs()
			name := "async-class-" + strings.ReplaceAll(tc.name, " ", "-")
			lines := newCallbackLines(logs.logger, name)
			options(lines, name, []string{"nats://127.0.0.1:4222"}, connectCallbacks{}, nil).AsyncErrorCB(nil, nil, tc.err)
			var line map[string]any
			for _, record := range recordsHandedBefore(t, lines, logs, name) {
				if record["name"] == name && record["msg"] == "envoy nats async error" {
					line = record
				}
			}
			require.NotNil(t, line, "no async error line:\n%s", logs)
			for i := 0; i+10 <= len(marker); i++ {
				require.NotContains(t, fmt.Sprint(line), marker[i:i+10], "the async error line prints a run of the made-up marker")
			}
			require.Equal(t, tc.want, line["error"])
		})
	}
}
