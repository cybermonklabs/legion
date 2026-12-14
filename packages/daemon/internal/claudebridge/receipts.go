package claudebridge

import (
	"cmp"
	"encoding/json"
	"net"
)

// A receipts connection is an inbox connection whose one opening line is
// {"kind":"receipts","id":"<id>"}: a client that marks its lines take_receipts opens it while it
// holds an attempt answered undecided, take_unrecorded or frame_unrecorded. The bridge writes on
// it each settled or refused line the journal holds durable and the client has not acknowledged
// (Journal.Receipts), every one again on each new connection, and each new one as it becomes
// durable; the opening line gets no answer of its own. The client answers each with
// {"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"settled"|"refused","count":n},
// count only for a refused line, and the bridge journals the ack, which retires that line.

// receiptLine is one settled or refused line.
type receiptLine struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Error string `json:"error,omitempty"`
	Count int    `json:"count,omitempty"`
}

// receiptAck is a client's acknowledgement of one receipt line.
type receiptAck struct {
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Of    string `json:"of"`
	Count int    `json:"count"`
}

// receiptsWatch is one receipts connection: lines holds what the loop has for its writer, sent
// each receipt the loop has handed it, and dropped is closed where its writer fell behind.
type receiptsWatch struct {
	id       string
	lines    chan receiptLine
	sent     map[JournalReceipt]bool
	dropped  chan struct{}
	peerGone chan struct{}
}

func newReceiptsWatch(id string) *receiptsWatch {
	return &receiptsWatch{id: id, lines: make(chan receiptLine, inboxPending), sent: make(map[JournalReceipt]bool),
		dropped: make(chan struct{}), peerGone: make(chan struct{})}
}

// refusedReason is the error a refused line carries: Claude Code ended the frame's turn before it
// checked its prompt (A2), a positive non-take.
const refusedReason = "Claude Code refused this delivery before it checked its prompt"

// readAcks reads a receipts connection's acknowledgements and hands each to the loop, until the
// client closes the connection.
func readAcks(reader interface{ ReadBytes(byte) ([]byte, error) }, w *receiptsWatch, hand func(event) bool) {
	defer close(w.peerGone)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var ack struct {
			Kind string `json:"kind"`
			receiptAck
		}
		if json.Unmarshal(line, &ack) != nil || ack.Kind != "ack" || ack.ID == "" || ack.UUID == "" {
			continue
		}
		if !hand(event{ack: &ack.receiptAck}) {
			return
		}
	}
}

// serveReceipts writes the receipt lines the loop hands w, until the client goes, the loop drops
// w, or the inbox stops.
func serveReceipts(conn net.Conn, encoder *json.Encoder, w *receiptsWatch, hand func(event) bool, stop <-chan struct{}) {
	if !hand(event{receipts: w}) {
		return
	}
	defer hand(event{unreceipts: w})
	for {
		select {
		case line := <-w.lines:
			if err := encoder.Encode(line); err != nil {
				_ = conn.Close()
				return
			}
		case <-w.peerGone:
			return
		case <-w.dropped:
			_ = conn.Close()
			return
		case <-stop:
			return
		}
	}
}

// addReceipts takes a new receipts connection and writes it every receipt the journal owes.
func (b *bridge) addReceipts(w *receiptsWatch) {
	if b.receiptConns == nil {
		b.receiptConns = make(map[*receiptsWatch]struct{})
	}
	b.receiptConns[w] = struct{}{}
	b.log.Printf("receipts connection %s opened", w.id)
	b.publishReceipts()
}

func (b *bridge) removeReceipts(w *receiptsWatch) {
	delete(b.receiptConns, w)
}

// publishReceipts writes on each receipts connection each receipt the journal owes that it has
// not written there yet. A connection whose writer has fallen inboxPending lines behind is closed;
// its client reconnects and is written every one again.
func (b *bridge) publishReceipts() {
	if b.journal == nil || len(b.receiptConns) == 0 {
		return
	}
	owed := b.journal.Receipts()
	for w := range b.receiptConns {
		for _, r := range owed {
			if w.sent[r] {
				continue
			}
			line := receiptLine{Kind: r.Of, ID: r.Attempt.ID, UUID: r.Attempt.UUID}
			if r.Of == JournalAckRefused {
				line.Error, line.Count = cmp.Or(r.Reason, refusedReason), r.Count
			}
			select {
			case w.lines <- line:
				w.sent[r] = true
			default:
				b.log.Printf("closing receipts connection %s, which stopped reading", w.id)
				delete(b.receiptConns, w)
				close(w.dropped)
			}
			if _, open := b.receiptConns[w]; !open {
				break
			}
		}
	}
}

// acknowledged journals a client's ack of a receipt line, which retires it once durable.
func (b *bridge) acknowledged(a receiptAck) {
	record := JournalRecord{Kind: JournalAck, ID: a.ID, UUID: a.UUID, Of: a.Of}
	if a.Of == JournalAckRefused {
		record.Count = a.Count
	}
	if err := checkJournalRecord(record); err != nil {
		b.log.Printf("ignoring an ack of %s: %v", a.ID, err)
		return
	}
	b.record(&journalOp{records: []JournalRecord{record},
		durable: func() { b.log.Printf("the %s line of Envoy delivery %s is acknowledged", a.Of, a.ID) },
		unwritable: func(err error) bool {
			b.log.Printf("the ack of %s's %s line waits for the journal: %v", a.ID, a.Of, err)
			return true
		}})
}
