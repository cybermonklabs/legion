//go:build testhooks

package main

import (
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A relay socket's census records keep none of the memory of the request that opened it: with the
// process's Log installed and its writer held, so the records wait in its queue, sockets that a
// client opens on a path whose query brings the request line near the server's limit, and closes,
// grow the heap by less than the queue's byte bound while their records wait, where records
// holding the session the path names, a slice of that request line, would hold the line for each.
// Once the writer is released each socket's opened and closed records name the session.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the test reads the heap, which tests beside it would grow.
func TestARelaySocketsRecordsKeepNoneOfTheMemoryOfItsRequest(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "census-socket-request", time.Hour)
	rig := newRelaySocketRig(t)
	logs := &cmdtest.LockedBuffer{}
	rig.sockets.records = newTestCensusRecords(t, logs)
	const session, sockets, queueBytes = "ses_census_socket_request", 16, 4 << 20
	padding := "pad=" + strings.Repeat("p", http.DefaultMaxHeaderBytes-16<<10)
	token := "access-token-of-" + session
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
	openAndClose := func() {
		t.Helper()
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
		conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session)+"?"+padding, rig.upgradeHeader(t, session, token))
		if err != nil {
			t.Fatalf("open the relay socket of %s with a padded query: %v (%s)", session, err, describeUpgrade(response))
		}
		client := startRelaySocketClient(t, conn)
		client.writeMu.Lock()
		err = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second))
		client.writeMu.Unlock()
		if err != nil {
			t.Fatalf("close the socket: %v", err)
		}
		client.closeCode(10 * time.Second)
		testwait.Until(t, "the closed socket's place to be given back, after its closed record", func() (int, bool) {
			open := rig.sockets.openCount()
			return open, open == 0
		})
	}
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	release, held := make(chan struct{}), make(chan struct{})
	releaseHold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHold)
	eventline.HoldWriter(release, func() { close(held) })
	testwait.Receive(t, "the Log's writer to reach the hold", held)
	before := heap()
	for range sockets {
		openAndClose()
	}
	if grown := heap() - before; grown > queueBytes {
		t.Fatalf("while the records of %d sockets opened with a padded query wait in the queue the heap grew %d bytes, want under the queue's bound, %d", sockets, grown, queueBytes)
	}
	releaseHold()
	lines.Bytes()
	records := censusRecordsOf(t, logs.String())
	if len(records) != 2*sockets {
		t.Fatalf("the sockets wrote %d census records, want an opened and a closed record for each of %d: %v", len(records), sockets, records)
	}
	for i, record := range records {
		kind := censusRecordSocketOpened
		if i%2 == 1 {
			kind = censusRecordSocketClosed
		}
		if record["kind"] != kind || record["session_id"] != session || record["pairing"] != records[i-i%2]["pairing"] {
			t.Fatalf("record %d is %.300v, want the %s record of %s, of the pairing its socket was opened under", i+1, record, kind, session)
		}
	}
}
