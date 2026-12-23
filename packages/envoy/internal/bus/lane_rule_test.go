package bus

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// laneMessageIDFixture holds the shared vectors of the lane ids, which the TypeScript declaration
// and fan-out run too.
const laneMessageIDFixture = "../../../contracts/fixtures/envoy-native/lane-message-id.json"

// writersBlock is the header block a writer's publish stores: the status line, each of lines, and
// the empty line that ends the block at its last byte.
func writersBlock(lines ...string) []byte {
	block := "NATS/1.0\r\n"
	for _, line := range lines {
		block += line + "\r\n"
	}
	return []byte(block + "\r\n")
}

// A message stored under the broker's lane or the notice lane is applied only when its raw header
// block ends at its first empty line, holds none of a direct get's four headers, and carries its
// writer's id for that lane; every other is refused by the first clause it fails, in the order
// lane_header_block, lane_direct_get, lane_message_id. The lane ids' shared vectors give the id
// clause's answers, and a message on neither lane is not judged, whatever its header.
func TestTheLaneRuleAppliesOnlyAWritersMessageStoredUnderItsLane(t *testing.T) {
	t.Parallel()
	const (
		wake            = "notifications.envoy.brokerwake.ses_a"
		notice          = "notifications.envoy.notice.INFRA.ses_a"
		noticeNoProject = "notifications.envoy.notice._.ses_a"
		nonce           = "0123456789abcdef0123456789abcdef"
	)
	wakeID, keptID, catchupID := "brokerwake."+nonce, "notice.kept."+nonce, "notice.catchup."+nonce
	type row struct {
		name, subject string
		block         []byte
		want          string
	}
	rows := []row{
		{"the broker's wake under its id", wake, writersBlock("Nats-Msg-Id: " + wakeID), ""},
		{"the listener's notice under its id", notice, writersBlock("Nats-Msg-Id: " + keptID), ""},
		{"catch-up's notice of no project under its id", noticeNoProject, writersBlock("Nats-Msg-Id: " + catchupID), ""},
		{"a writer's id beside another header", notice, writersBlock("Nats-Msg-Id: "+keptID, "Envoy-Origin-Subject: notifications.role.INFRA.reviewer"), ""},
		{"a message with an empty block", wake, []byte{}, LaneRefusedMessageID},
		{"a message with no header", notice, nil, LaneRefusedMessageID},
		{"a block that names no id", notice, writersBlock("Envoy-Origin-Subject: notifications.role.INFRA.reviewer"), LaneRefusedMessageID},
		{"a block no decoder reads, with no empty line", wake, []byte("NATS/1.0\r\nNats-Msg-Id: " + wakeID + "\r\n"), LaneRefusedMessageID},
		{"a block whose status line is not NATS's", wake, []byte("HTTP/1.1\r\nNats-Msg-Id: " + wakeID + "\r\n\r\n"), LaneRefusedMessageID},
		{"a block past its end holding no direct get's header", wake, []byte("NATS/1.0\r\nNats-Msg-Id: " + wakeID + "\r\n\r\nX-Planted: after\r\n\r\n"), LaneRefusedHeaderBlock},
	}
	for _, header := range []string{"Nats-Stream: KV_envoy_interests", "Nats-Subject: $KV.envoy_interests.host", "Nats-Sequence: 7", "Nats-Time-Stamp: 2026-12-23T10:00:00.000000000Z"} {
		rows = append(rows,
			row{"a block holding " + header, wake, writersBlock(header), LaneRefusedDirectGet},
			row{"a block holding " + header + " beside the broker's id", wake, writersBlock("Nats-Msg-Id: "+wakeID, header), LaneRefusedDirectGet},
			row{"a block holding " + header + " beside the listener's id", notice, writersBlock("Nats-Msg-Id: "+keptID, header), LaneRefusedDirectGet})
	}
	for _, end := range []struct{ name, bytes string }{
		{`\r\n\r\n`, "\r\n\r\n"},
		{`\r\n\n`, "\r\n\n"},
		{`\n\n`, "\n\n"},
		{`\n\r\n`, "\n\r\n"},
	} {
		block := []byte("NATS/1.0\r\nNats-Msg-Id: " + wakeID + end.bytes + "Nats-Stream: KV_lane_forger\r\nNats-Subject: $KV.lane_forger.planted\r\nNats-Sequence: 1\r\nNats-Time-Stamp: 2026-12-23T10:00:00Z\r\n\r\n")
		rows = append(rows, row{"a block with bytes past its first empty line, written " + end.name, wake, block, LaneRefusedHeaderBlock})
	}

	var fixture struct {
		Vectors []struct {
			LaneSubject string `json:"lane_subject"`
			MsgID       string `json:"msg_id"`
			Allowed     bool   `json:"allowed"`
		} `json:"vectors"`
		OffLane []struct {
			LaneSubject string `json:"lane_subject"`
			MsgID       string `json:"msg_id"`
		} `json:"off_lane"`
	}
	data, err := os.ReadFile(laneMessageIDFixture)
	if err != nil {
		t.Fatalf("read %s: %v", laneMessageIDFixture, err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode %s: %v", laneMessageIDFixture, err)
	}
	onLane := 0
	for _, vector := range fixture.Vectors {
		if !strings.HasPrefix(vector.LaneSubject, native.BrokerWakePrefix) && !strings.HasPrefix(vector.LaneSubject, native.NoticePrefix) {
			continue
		}
		onLane++
		want := LaneRefusedMessageID
		if vector.Allowed {
			want = ""
		}
		block := writersBlock()
		if vector.MsgID != "" {
			block = writersBlock("Nats-Msg-Id: " + vector.MsgID)
		}
		rows = append(rows, row{"the vector " + vector.MsgID + " on " + vector.LaneSubject, vector.LaneSubject, block, want})
	}
	if onLane < 20 || len(fixture.OffLane) < 5 {
		t.Fatalf("UNKNOWN: %s holds %d vectors on a lane and %d off one, want the shared set", laneMessageIDFixture, onLane, len(fixture.OffLane))
	}
	offLane := []string{"notifications.agent.ses_a", "notifications.agent.INFRA.ses_a"}
	for _, vector := range fixture.OffLane {
		offLane = append(offLane, vector.LaneSubject)
	}
	for _, subject := range offLane {
		for _, block := range []struct {
			name  string
			bytes []byte
		}{
			{"no header", nil},
			{"a writer's id", writersBlock("Nats-Msg-Id: " + wakeID)},
			{"a direct get's header", writersBlock("Nats-Msg-Id: "+keptID, "Nats-Stream: KV_envoy_interests")},
			{"bytes past its first empty line", []byte("NATS/1.0\r\nNats-Msg-Id: " + catchupID + "\n\nNats-Stream: KV_lane_forger\r\n\r\n")},
		} {
			rows = append(rows, row{"a message on " + subject + " with " + block.name, subject, block.bytes, ""})
		}
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			stored := StoredMessage{Sequence: 9, Subject: row.subject, Data: []byte(`{"topic":"notifications.agent.ses_a"}`), HeaderBlock: row.block}
			if got := LaneMessageRefusal(stored); got != row.want {
				t.Fatalf("LaneMessageRefusal(%s, %q) = %q, want %q", row.subject, row.block, got, row.want)
			}
		})
	}
}
