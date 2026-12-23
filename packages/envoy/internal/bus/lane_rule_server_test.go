package bus

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func directGetAnswerOnto(t *testing.T, conn *nats.Conn, bucket, key, reply string) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key, reply, nil); err != nil {
		t.Fatalf("send the direct get of %s with its reply on %s: %v", key, reply, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the direct get of %s: %v", key, err)
	}
}

func storedAnswerOn(t *testing.T, client *Client, subject string) StoredMessage {
	t.Helper()
	return testwait.Until(t, "the stream to hold a message on "+subject, func() (StoredMessage, bool) {
		stored, err := client.NextStoredMessage(testwait.Context(t), subject, 1)
		return stored, err == nil
	})
}

// rawHeaderPublish speaks the NATS protocol over TCP itself: nats.go encodes a message's header
// from its own map, so no client of it writes a block of the caller's choosing. The server takes
// HPUB only from a client whose CONNECT asks for headers, and answers the closing PING once it has
// processed the publish before it.
func rawHeaderPublish(t *testing.T, uri, subject string, block, data []byte) {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %s: %v", uri, err)
	}
	conn, err := net.Dial("tcp", server.Host)
	if err != nil {
		t.Fatalf("dial %s: %v", server.Host, err)
	}
	defer conn.Close()
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	reader := bufio.NewReader(conn)
	if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("read the server's INFO: %q, %v", line, err)
	}
	password, _ := server.User.Password()
	connect, err := json.Marshal(map[string]any{"verbose": false, "pedantic": false, "headers": true, "protocol": 1,
		"user": server.User.Username(), "pass": password, "name": "lane-forger-" + t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	frame := fmt.Sprintf("CONNECT %s\r\nHPUB %s %d %d\r\n%s%s\r\nPING\r\n", connect, subject, len(block), len(block)+len(data), block, data)
	if _, err := conn.Write([]byte(frame)); err != nil {
		t.Fatalf("write the raw publish on %s: %v", subject, err)
	}
	for {
		line, err := reader.ReadString('\n')
		switch {
		case err != nil:
			t.Fatalf("read the server's answer to the raw publish on %s: %v", subject, err)
		case strings.HasPrefix(line, "-ERR"):
			t.Fatalf("the server refused the raw publish on %s: %s", subject, strings.TrimSpace(line))
		case line == "PING\r\n":
			if _, err := conn.Write([]byte("PONG\r\n")); err != nil {
				t.Fatalf("answer the server's PING: %v", err)
			}
		case line == "PONG\r\n":
			return
		}
	}
}

func TestALaneMessageWhoseHeaderBlockRunsPastItsEndIsRefused(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	captureEnvoyLanes(t, client)
	const bucket = "lane_forger"
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket}); err != nil {
		t.Fatalf("create the forger's bucket: %v", err)
	}
	for _, row := range []struct {
		name, key, lane, end string
	}{
		{"its header ended by an empty line written CRLF", "planted", "ses_forged", "\r\n\r\n"},
		{"its header ended by a bare LF", "planted-bare", "ses_forged_bare", "\r\n\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			planted, err := native.BrokerWakeMessageID(id.New())
			if err != nil {
				t.Fatal(err)
			}
			block := []byte("NATS/1.0\r\nNats-Msg-Id: " + planted + row.end + "X-Planted: after the empty line\r\n\r\n")
			rawHeaderPublish(t, uri, "$KV."+bucket+"."+row.key, block, []byte(`{"topic":"notifications.agent.ses_forged"}`))
			lane, err := native.BrokerWakeSubject(row.lane)
			if err != nil {
				t.Fatal(err)
			}
			directGetAnswerOnto(t, client.Conn, bucket, row.key, lane)
			stored := storedAnswerOn(t, client, lane)

			decoded, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
			if err != nil {
				t.Fatalf("UNKNOWN: nats.go does not decode the stored block %q: %v", stored.HeaderBlock, err)
			}
			for _, header := range []string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp} {
				if _, held := decoded[header]; held {
					t.Fatalf("UNKNOWN: nats.go's decode of the stored block shows %s: %v; the block %q does not hide the direct get's headers", header, decoded, stored.HeaderBlock)
				}
				if !strings.Contains(string(stored.HeaderBlock), "\r\n"+header+": ") {
					t.Fatalf("UNKNOWN: the stored block %q holds no %s past its empty line: no direct get's answer", stored.HeaderBlock, header)
				}
			}
			if got := decoded.Get(nats.MsgIdHdr); got != planted {
				t.Fatalf("UNKNOWN: nats.go's decode of the stored block shows Nats-Msg-Id %q, want the planted %s", got, planted)
			}
			if got := LaneMessageRefusal(stored); got != LaneRefusedHeaderBlock {
				t.Fatalf("LaneMessageRefusal of the answer stored on %s under block %q = %q, want %q", lane, stored.HeaderBlock, got, LaneRefusedHeaderBlock)
			}
		})
	}
}

func TestALaneWriterIDMustAgreeWithTheServersHeaderSyntax(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	captureEnvoyLanes(t, client)
	for i, row := range []struct {
		name, prefix string
		second       bool
	}{
		{"an id hidden behind a bare LF", "X: a\n", false},
		{"conflicting ids separated by a bare LF", "X: a\n", true},
		{"two canonical conflicting ids", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, err := native.BrokerWakeMessageID(id.New())
			if err != nil {
				t.Fatal(err)
			}
			second, err := native.BrokerWakeMessageID(id.New())
			if err != nil {
				t.Fatal(err)
			}
			lane := fmt.Sprintf("notifications.envoy.brokerwake.ses_wire_%d", i)
			block := "NATS/1.0\r\n" + row.prefix + "Nats-Msg-Id: " + first + "\r\n"
			if row.second {
				block += "Nats-Msg-Id: " + second + "\r\n"
			}
			rawHeaderPublish(t, uri, lane, []byte(block+"\r\n"), []byte(`{"topic":"notifications.agent.ses_wire"}`))
			stored := storedAnswerOn(t, client, lane)
			decoded, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
			if err != nil || decoded.Get(nats.MsgIdHdr) != first {
				t.Fatalf("nats.go decoded %q as %v (%v), want the first id %s", stored.HeaderBlock, decoded, err, first)
			}
			probeID, duplicate := first, row.second
			if row.prefix != "" && row.second {
				probeID = second
			}
			probe := nats.NewMsg(lane)
			probe.Header.Set(nats.MsgIdHdr, probeID)
			probe.Data = []byte("dedupe probe")
			ack, err := client.JS().PublishMsg(probe)
			if err != nil || ack.Duplicate != duplicate {
				t.Fatalf("the server's duplicate probe for %s = %+v (%v), want duplicate %t", probeID, ack, err, duplicate)
			}
			if got := LaneMessageRefusal(stored); got != LaneRefusedHeaderBlock {
				t.Fatalf("LaneMessageRefusal of raw HPUB %q = %q, want %q", stored.HeaderBlock, got, LaneRefusedHeaderBlock)
			}
		})
	}
}
