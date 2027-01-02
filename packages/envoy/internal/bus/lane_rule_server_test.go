package bus

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheLaneRuleReadsTheHeaderNamesNATSWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ native, nats string }{
		{native.HeaderNatsMsgID, nats.MsgIdHdr},
		{native.HeaderNatsStream, nats.JSStream},
		{native.HeaderNatsSubject, nats.JSSubject},
		{native.HeaderNatsSequence, nats.JSSequence},
		{native.HeaderNatsTimeStamp, nats.JSTimeStamp},
	} {
		if row.native != row.nats {
			t.Errorf("native names the header %q, and nats.go %q", row.native, row.nats)
		}
	}
}

func directGetAnswerOnto(t *testing.T, conn *nats.Conn, bucket, key, reply string) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key, reply, nil); err != nil {
		t.Fatalf("send the direct get of %s with its reply on %s: %v", key, reply, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the direct get of %s: %v", key, err)
	}
}

func awaitKeyStored(t *testing.T, client *Client, bucket, key string) {
	t.Helper()
	subject := "$KV." + bucket + "." + key
	testwait.Until(t, "the stream of the bucket "+bucket+" to hold "+subject, func() (uint64, bool) {
		info, err := client.JS().StreamInfo("KV_"+bucket, &nats.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read the stream of the bucket %s: %v", bucket, err)
		}
		return info.State.Subjects[subject], info.State.Subjects[subject] > 0
	})
}

func storedAnswerOn(t *testing.T, client *Client, subject string) StoredMessage {
	t.Helper()
	return storedOnFrom(t, client, subject, 1)
}

func storedOnFrom(t *testing.T, client *Client, subject string, seq uint64) StoredMessage {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the stream to hold a message on %s from sequence %d", subject, seq), func() (StoredMessage, bool) {
		stored, err := client.NextStoredMessage(testwait.Context(t), subject, seq)
		return stored, err == nil
	})
}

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
			awaitKeyStored(t, client, bucket, row.key)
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
			if got := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); got != copyrules.LaneRefusedHeaderBlock {
				t.Fatalf("LaneMessageRefusal of the answer stored on %s under block %q = %q, want %q", lane, stored.HeaderBlock, got, copyrules.LaneRefusedHeaderBlock)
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
			if got := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); got != copyrules.LaneRefusedHeaderBlock {
				t.Fatalf("LaneMessageRefusal of raw HPUB %q = %q, want %q", stored.HeaderBlock, got, copyrules.LaneRefusedHeaderBlock)
			}
		})
	}
}

func TestALaneIDTheServersSearchMissesIsRefusedOnEveryStoredCopy(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	captureEnvoyLanes(t, client)
	data := []byte(`{"topic":"notifications.agent.ses_hidden"}`)
	for i, hiding := range []struct{ name, line string }{
		{"the id's name twice at the start of another header's value", "X: Nats-Msg-IdNats-Msg-Id"},
		{"the id's name twice as another header's name", "Nats-Msg-IdNats-Msg-Id: x"},
	} {
		for j, copies := range [][]string{{"hidden", "hidden"}, {"hidden", "clean"}, {"clean", "hidden"}} {
			t.Run(hiding.name+", "+strings.Join(copies, " then "), func(t *testing.T) {
				writerID, err := native.BrokerWakeMessageID(id.New())
				if err != nil {
					t.Fatal(err)
				}
				lane := fmt.Sprintf("notifications.envoy.brokerwake.ses_hidden_%d_%d", i, j)
				hidden := []byte("NATS/1.0\r\n" + hiding.line + "\r\nNats-Msg-Id: " + writerID + "\r\n\r\n")
				clean := func() *nats.PubAck {
					msg := nats.NewMsg(lane)
					msg.Header.Set(nats.MsgIdHdr, writerID)
					msg.Data = data
					ack, err := client.JS().PublishMsg(msg)
					if err != nil {
						t.Fatalf("publish the clean copy under %s: %v", writerID, err)
					}
					return ack
				}
				next, cleanSent := uint64(1), false
				for _, kind := range copies {
					if kind == "clean" {
						ack := clean()
						if ack.Duplicate {
							t.Fatalf("the server took the clean copy under %s for a duplicate: %+v", writerID, ack)
						}
						stored := storedOnFrom(t, client, lane, ack.Sequence)
						if got := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); got != "" {
							t.Fatalf("LaneMessageRefusal of the clean copy %q = %q, want it applied", stored.HeaderBlock, got)
						}
						next, cleanSent = ack.Sequence+1, true
						continue
					}
					rawHeaderPublish(t, uri, lane, hidden, data)
					stored := storedOnFrom(t, client, lane, next)
					if !bytes.Equal(stored.HeaderBlock, hidden) {
						t.Fatalf("UNKNOWN: the stream holds %q at %d on %s, want the hidden copy %q", stored.HeaderBlock, stored.Sequence, lane, hidden)
					}
					if got := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); got != copyrules.LaneRefusedHeaderBlock {
						t.Fatalf("LaneMessageRefusal of the hidden copy %q stored at %d = %q, want %q", stored.HeaderBlock, stored.Sequence, got, copyrules.LaneRefusedHeaderBlock)
					}
					next = stored.Sequence + 1
				}
				if cleanSent {
					if ack := clean(); !ack.Duplicate {
						t.Fatalf("UNKNOWN: the server stored a second clean copy under %s: %+v; it does not deduplicate the clean id", writerID, ack)
					}
				}
			})
		}
	}
}

func captureEnvoyLanes(t *testing.T, owner *Client) {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.Subjects = append(slices.Clone(config.Subjects), native.BrokerWakePrefix+">", native.NoticePrefix+">")
	if _, err := owner.JS().UpdateStream(&config); err != nil {
		t.Fatalf("capture the envoy lanes: %v", err)
	}
}
