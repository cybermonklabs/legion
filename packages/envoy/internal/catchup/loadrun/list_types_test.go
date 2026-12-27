//go:build catchupload

package loadrun

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	listLog            = "LIST_LOG"
	listRecords        = "LIST_RECORDS"
	listMemory         = "LIST_MEMORY"
	listRecipients     = "List-Recipients"
	listMessageID      = "List-Id"
	listSignal         = "list.signal."
	listReadSubject    = "list.read"
	listReceiptSubject = "list.receipt"
)

type listItem struct {
	Seq     uint64
	Direct  bool
	Project byte
}
type listRecord struct {
	Identity        [16]byte
	Looked, Expired uint64
	Entries         []listItem
}
type listPlace struct {
	Identity  [16]byte
	Floor     uint64
	Confirmed []uint64
}

func encodeList(r listRecord, limit int) ([]byte, error) {
	b := append([]byte{1}, r.Identity[:]...)
	b = binary.AppendUvarint(b, r.Looked)
	b = binary.AppendUvarint(b, r.Expired)
	b = binary.AppendUvarint(b, uint64(len(r.Entries)))
	var last uint64
	for _, e := range r.Entries {
		if e.Seq < last || e.Seq-last > ^uint64(0)>>1 {
			return nil, errors.New("list sequences decrease or overflow")
		}
		v := (e.Seq - last) << 1
		if e.Direct {
			v |= 1
		}
		b = binary.AppendUvarint(b, v)
		b = append(b, e.Project)
		last = e.Seq
	}
	if len(b) > limit {
		return nil, fmt.Errorf("list needs %d bytes, limit %d", len(b), limit)
	}
	return b, nil
}

func decodeList(b []byte) (r listRecord, err error) {
	if len(b) < 17 || b[0] != 1 {
		return r, errors.New("invalid list version or identity")
	}
	copy(r.Identity[:], b[1:17])
	b = b[17:]
	take := func() (v uint64) {
		if err != nil {
			return
		}
		v, n := binary.Uvarint(b)
		if n <= 0 {
			err = errors.New("truncated list varint")
			return 0
		}
		b = b[n:]
		return v
	}
	r.Looked = take()
	r.Expired = take()
	n := take()
	if err != nil || n > uint64(len(b)/2) {
		return r, errors.New("truncated list entries")
	}
	r.Entries = make([]listItem, 0, int(n))
	var last uint64
	for range n {
		v := take()
		if err != nil || len(b) == 0 || ^uint64(0)-last < v>>1 {
			return r, errors.New("invalid list entry")
		}
		last += v >> 1
		r.Entries = append(r.Entries, listItem{last, v&1 != 0, b[0]})
		b = b[1:]
	}
	if len(b) != 0 {
		return r, errors.New("trailing list bytes")
	}
	return r, err
}

func encodeListPlace(p listPlace) []byte {
	b := append([]byte{1}, p.Identity[:]...)
	b = binary.AppendUvarint(b, p.Floor)
	b = binary.AppendUvarint(b, uint64(len(p.Confirmed)))
	last := p.Floor
	for _, s := range p.Confirmed {
		b = binary.AppendUvarint(b, s-last)
		last = s
	}
	return b
}
func decodeListPlace(b []byte) (p listPlace, err error) {
	if len(b) < 17 || b[0] != 1 {
		return p, errors.New("invalid place version or identity")
	}
	copy(p.Identity[:], b[1:17])
	b = b[17:]
	take := func() (v uint64) {
		if err != nil {
			return
		}
		v, n := binary.Uvarint(b)
		if n <= 0 {
			err = errors.New("truncated place")
			return 0
		}
		b = b[n:]
		return v
	}
	p.Floor = take()
	n := take()
	if err != nil || n > uint64(len(b)) {
		return p, errors.New("truncated confirmations")
	}
	last := p.Floor
	for range n {
		d := take()
		if d == 0 || ^uint64(0)-last < d {
			return p, errors.New("invalid confirmation delta")
		}
		last += d
		p.Confirmed = append(p.Confirmed, last)
	}
	if len(b) != 0 {
		return p, errors.New("trailing place bytes")
	}
	return p, err
}
func placeHas(p listPlace, s uint64) bool {
	if s <= p.Floor {
		return true
	}
	_, ok := slices.BinarySearch(p.Confirmed, s)
	return ok
}
func placeAdvances(a, b listPlace) bool {
	if b.Floor < a.Floor {
		return false
	}
	for _, s := range a.Confirmed {
		if !placeHas(b, s) {
			return false
		}
	}
	return true
}
func advanceListPlace(old listPlace, r listRecord, handled []uint64) listPlace {
	p := old
	p.Confirmed = append(slices.Clone(old.Confirmed), handled...)
	slices.Sort(p.Confirmed)
	p.Confirmed = slices.Compact(p.Confirmed)
	floor := max(p.Floor, r.Looked)
	for _, e := range r.Entries {
		if !placeHas(p, e.Seq) {
			floor = min(floor, e.Seq-1)
			break
		}
	}
	p.Floor = max(old.Floor, floor)
	p.Confirmed = slices.DeleteFunc(p.Confirmed, func(s uint64) bool { return s <= p.Floor })
	return p
}

type listStored struct {
	Subject string
	Seq     uint64
	Data    []byte
	Header  natsgo.Header
	Time    time.Time
}

func listGet(ctx context.Context, nc *natsgo.Conn, stream string, request any) (listStored, error) {
	var answer struct {
		Message struct {
			Subject string    `json:"subject"`
			Seq     uint64    `json:"seq"`
			Data    []byte    `json:"data"`
			Header  []byte    `json:"hdrs"`
			Time    time.Time `json:"time"`
		} `json:"message"`
	}
	err := plainAPI(ctx, nc, "STREAM.MSG.GET."+stream, request, &answer)
	var api *plainAPIError
	if errors.As(err, &api) && api.ErrCode == 10037 {
		return listStored{}, errPlainNoCopy
	}
	if err != nil {
		return listStored{}, err
	}
	m := answer.Message
	var h natsgo.Header
	if len(m.Header) > 0 {
		h, err = natsgo.DecodeHeadersMsg(m.Header)
	}
	return listStored{m.Subject, m.Seq, m.Data, h, m.Time}, err
}
func listGetRecord(ctx context.Context, nc *natsgo.Conn, stream, subject string) (listStored, error) {
	return listGet(ctx, nc, stream, map[string]string{"last_by_subj": subject})
}
func listDirect(ctx context.Context, nc *natsgo.Conn, seq uint64) (listStored, error) {
	msg, err := nc.RequestWithContext(ctx, "$JS.API.DIRECT.GET."+listLog, encodePlain(map[string]uint64{"seq": seq}))
	if err != nil {
		return listStored{}, err
	}
	if status := msg.Header.Get("Status"); status != "" {
		if status == "404" {
			return listStored{}, errPlainNoCopy
		}
		return listStored{}, fmt.Errorf("direct get: %s %s", status, msg.Header.Get("Description"))
	}
	s, err := strconv.ParseUint(msg.Header.Get("Nats-Sequence"), 10, 64)
	if err != nil {
		return listStored{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, msg.Header.Get("Nats-Time-Stamp"))
	return listStored{msg.Header.Get("Nats-Subject"), s, msg.Data, msg.Header, at}, err
}
func listCAS(ctx context.Context, js jetstream.JetStream, subject string, body []byte, revision uint64) (uint64, error) {
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(revision, 10))
	msg.Data = body
	ack, err := js.PublishMsg(ctx, msg)
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}
func listConflict(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && (api.ErrorCode == 10071 || api.ErrorCode == 10164)
}

type listTrace struct {
	Kind           string `json:"kind"`
	Process        string `json:"process"`
	SID            string `json:"sid,omitempty"`
	Request        string `json:"request,omitempty"`
	Began, Ended   int64
	Revision       uint64
	Seqs           []uint64   `json:"seqs,omitempty"`
	Stored         []int64    `json:"stored,omitempty"`
	Signals        []string   `json:"signals,omitempty"`
	Before, Place  *listPlace `json:",omitempty"`
	Bytes, Added   int
	Slice          int
	Position       uint64
	Error          string `json:"error,omitempty"`
	Block          uint64
	Missing, Wrong int
}
type listTraceFile struct {
	mu      sync.Mutex
	file    *os.File
	process string
}

func openListTrace(path, process string) *listTraceFile {
	return &listTraceFile{file: must(os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)), process: process}
}
func (f *listTraceFile) write(row listTrace) {
	row.Process = f.process
	b := must(json.Marshal(row))
	b = append(b, '\n')
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.file.Write(b); err != nil {
		panic(err)
	}
}
func listReadTrace(path string) ([]listTrace, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []listTrace
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var row listTrace
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}
func listAt(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}
func listSession(i int) string { return fmt.Sprintf("s%026d", i) }
func listHasRecipient(h natsgo.Header, sid string) bool {
	for _, s := range splitListRecipients(h) {
		if s == sid {
			return true
		}
	}
	return false
}
func splitListRecipients(h natsgo.Header) []string {
	v := h.Get(listRecipients)
	if v == "" {
		return nil
	}
	return bytesToList(v)
}
func bytesToList(v string) []string {
	var out []string
	start := 0
	for i := range v {
		if v[i] == ',' {
			out = append(out, v[start:i])
			start = i + 1
		}
	}
	return append(out, v[start:])
}
