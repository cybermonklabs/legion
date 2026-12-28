package launcher

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	claudeSaveSocketVariable = "LEGION_CLAUDE_SAVE_SOCKET"
	claudeSaveSocketName     = "claude.sock"
	keeperRequestQueue       = 128
	keeperFrameBytes         = 4 << 20
	keeperExchangeBound      = 3 * saveTimeout
)

const (
	keeperReady       = "ready"
	keeperCommitted   = "committed"
	keeperUnavailable = "unavailable"
	keeperStaleOwner  = "stale-owner"
)

const (
	keeperSave        = ""
	keeperCapability  = "capability"
	keeperAcknowledge = "acknowledge-takeover"
)

type keeperBinding struct {
	SessionID string `json:"sessionId"`
	JournalID string `json:"journalId"`
}

type keeperJournal struct {
	JournalID   string `json:"journalId"`
	Incarnation string `json:"incarnation"`
}

type keeperBytes struct {
	Kind   string `json:"kind"`
	FileID string `json:"fileId"`
	Start  int64  `json:"startByte"`
	End    int64  `json:"endByteExclusive"`
	Digest string `json:"digest"`
}

type keeperRow struct {
	Binding  keeperBinding   `json:"binding"`
	Journal  keeperJournal   `json:"journal"`
	Location keeperBytes     `json:"location"`
	Person   json.RawMessage `json:"person,omitempty"`
}

type keeperPrefix struct {
	Binding keeperBinding `json:"binding"`
	Journal keeperJournal `json:"journal"`
	End     int64         `json:"endByteExclusive"`
	Digest  string        `json:"digest"`
}

type keeperCheckpoint struct {
	Sources        []json.RawMessage `json:"sources"`
	RecordsThrough *keeperPrefix     `json:"recordsThrough,omitempty"`
	UnfencedWrite  string            `json:"unfencedWrite,omitempty"`
}

type keeperRequest struct {
	RequestID      string            `json:"requestId"`
	SessionID      string            `json:"sessionId"`
	Operation      string            `json:"operation,omitempty"`
	Rows           []keeperRow       `json:"rows,omitempty"`
	RecordsThrough *keeperPrefix     `json:"recordsThrough,omitempty"`
	Checkpoint     *keeperCheckpoint `json:"checkpoint,omitempty"`
}

type keeperReceiptFence struct {
	Kind       string `json:"kind"`
	Generation string `json:"generation"`
	Owner      string `json:"owner"`
}

type keeperReceipt struct {
	Binding        keeperBinding      `json:"binding"`
	Journal        keeperJournal      `json:"journal"`
	Frontier       keeperBytes        `json:"frontier"`
	Fence          keeperReceiptFence `json:"fence"`
	RecordsThrough *keeperPrefix      `json:"recordsThrough,omitempty"`
}

type keeperReply struct {
	RequestID      string                     `json:"requestId"`
	Kind           string                     `json:"kind"`
	Reason         string                     `json:"reason,omitempty"`
	SessionID      string                     `json:"sessionId,omitempty"`
	Generation     string                     `json:"generation,omitempty"`
	Owner          string                     `json:"owner,omitempty"`
	Incarnation    string                     `json:"incarnation,omitempty"`
	TranscriptFile string                     `json:"transcriptFile,omitempty"`
	RecordsFile    string                     `json:"recordsFile,omitempty"`
	UnfencedWrite  *ompsessions.UnfencedWrite `json:"unfencedWrite,omitempty"`
	Rows           []keeperRow                `json:"rows,omitempty"`
	Receipts       []keeperReceipt            `json:"receipts,omitempty"`
	RecordsThrough *keeperPrefix              `json:"recordsThrough,omitempty"`
}

type keeperCall struct {
	request keeperRequest
	answer  chan keeperReply
}

func (k *claudeKeeper) own(claim string, generation uint64, owner string) {
	fence := ompsessions.KeeperFence{Claim: claim, Session: k.session, Generation: generation, Owner: owner}
	fenced := func(appended bool) rowWrite {
		return func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error {
			_, err := ompsessions.WriteKeeper(ctx, conn, fence, path, saved, content, mtime, appended)
			return err
		}
	}
	k.fence, k.appendRow, k.replaceRow = &fence, fenced(true), fenced(false)
}

func (k *claudeKeeper) fenced() bool { return k != nil && k.fence != nil }

func (k *claudeKeeper) acquire(ctx context.Context, conn *ompsessions.Conn) error {
	if k.fence == nil {
		return nil
	}
	state, err := ompsessions.AcquireKeeper(ctx, conn, *k.fence,
		ompsessions.KeeperFiles{Transcript: k.transcript.path, Phase: k.record.path, Records: k.hostRecords.path})
	if err != nil {
		return err
	}
	k.transcript.path, k.unfenced = state.Files.Transcript, state.Unfenced
	return nil
}

func (k *claudeKeeper) bind(ctx context.Context, f *keptFile) error {
	if f.path != "" {
		return nil
	}
	path := k.find()
	if path == "" || k.fence == nil {
		f.path = path
		return nil
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	if err := ompsessions.BindKeeperTranscript(ctx, k.conn, *k.fence, path); err != nil {
		return err
	}
	row, _, err := k.readRow(ctx, path)
	if err != nil {
		return err
	}
	f.path, f.saved = path, int64(len(row))
	if !blank(row) {
		return &ompsessions.MovedError{Path: path, Saved: ompsessions.Absent, Held: f.saved}
	}
	return nil
}

func (k *claudeKeeper) readRow(ctx context.Context, path string) ([]byte, bool, error) {
	if k.fence == nil {
		return ompsessions.Read(ctx, k.conn, path)
	}
	return ompsessions.ReadKeeper(ctx, k.conn, *k.fence, path)
}

func (k *claudeKeeper) incarnation() string {
	return k.fence.Owner + ":" + strconv.FormatUint(k.rewrites, 10)
}

func (k *claudeKeeper) startSocket(path string) error {
	listener, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen for save requests of Claude Code session %s: %w", k.session, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return fmt.Errorf("make the save socket of Claude Code session %s private: %w", k.session, err)
	}
	k.listener = listener
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go k.exchange(conn)
		}
	}()
	return nil
}

func (k *claudeKeeper) exchange(conn net.Conn) {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(keeperExchangeBound)); err != nil {
		return
	}
	line, err := bufio.NewReader(io.LimitReader(conn, keeperFrameBytes)).ReadBytes('\n')
	if err != nil {
		return
	}
	call := keeperCall{answer: make(chan keeperReply, 1)}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&call.request); err != nil {
		_ = json.NewEncoder(conn).Encode(keeperReply{RequestID: call.request.RequestID, Kind: keeperUnavailable,
			Reason: fmt.Sprintf("the keeper cannot read the request: %v", err)})
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return
	}
	select {
	case k.requests <- call:
	case <-k.ctx.Done():
		return
	}
	select {
	case reply := <-call.answer:
		_ = json.NewEncoder(conn).Encode(reply)
	case <-k.ctx.Done():
	}
}

func (k *claudeKeeper) serve(first keeperCall) {
	calls := []keeperCall{first}
	for range len(k.requests) {
		calls = append(calls, <-k.requests)
	}
	ctx, cancel := context.WithTimeout(k.ctx, saveTimeout)
	defer cancel()
	if k.periodicOnlyProof() {
		k.deferToPeriodicSave(ctx, calls)
		return
	}
	k.saveRequested(ctx)
	for _, call := range calls {
		call.answer <- k.answer(ctx, call.request)
	}
}

func (k *claudeKeeper) periodicOnlyProof() bool {
	if k.proofDir == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(k.proofDir, "keeper-control.json"))
	if err != nil {
		return false
	}
	var control struct {
		RequestedSave string `json:"requestedSave"`
	}
	return json.Unmarshal(raw, &control) == nil && control.RequestedSave == "periodic-only"
}

func (k *claudeKeeper) deferToPeriodicSave(ctx context.Context, calls []keeperCall) {
	var waiting []keeperCall
	var immediate []keeperCall
	defer func() {
		for _, call := range immediate {
			call.answer <- k.answer(ctx, call.request)
		}
	}()
	for _, call := range calls {
		if call.request.Operation == keeperSave || call.request.Operation == keeperAcknowledge {
			waiting = append(waiting, call)
		} else {
			immediate = append(immediate, call)
		}
	}
	if len(waiting) == 0 {
		return
	}
	file, err := os.OpenFile(filepath.Join(k.proofDir, "keeper-events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err == nil {
		point := struct {
			At        int64  `json:"at"`
			Operation string `json:"operation"`
			SessionID string `json:"sessionId"`
		}{At: time.Now().UnixMilli(), Operation: "periodic-only", SessionID: k.session}
		err = json.NewEncoder(file).Encode(point)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		for _, call := range waiting {
			call.answer <- keeperReply{RequestID: call.request.RequestID, Kind: keeperUnavailable, Reason: fmt.Sprintf("record the keeper's periodic-only proof control: %v", err)}
		}
		return
	}
	k.transcript.recheck = true
	k.periodicCalls = append(k.periodicCalls, waiting...)
}

func (k *claudeKeeper) saveRequested(ctx context.Context) {
	k.transcript.recheck = true
	k.save(ctx)
	for _, f := range k.files() {
		if len(f.pending) != 0 {
			k.save(ctx)
			return
		}
	}
}

func (k *claudeKeeper) answer(ctx context.Context, request keeperRequest) keeperReply {
	reply := keeperReply{RequestID: request.RequestID}
	err := k.answerInto(ctx, request, &reply)
	if err == nil {
		return reply
	}
	kind := keeperUnavailable
	if errors.Is(err, ompsessions.ErrStaleKeeper) {
		k.stale, kind = true, keeperStaleOwner
	}
	return keeperReply{RequestID: request.RequestID, Kind: kind, Reason: err.Error()}
}

func (k *claudeKeeper) answerInto(ctx context.Context, request keeperRequest, reply *keeperReply) error {
	if k.stale {
		return ompsessions.ErrStaleKeeper
	}
	if request.RequestID == "" || request.SessionID != k.session {
		return fmt.Errorf("the request names session %q, not the keeper's %s, or no request id", request.SessionID, k.session)
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	reply.Generation, reply.Owner = strconv.FormatUint(k.fence.Generation, 10), k.fence.Owner
	switch request.Operation {
	case keeperCapability:
		if _, err := ompsessions.ReadKeeperRanges(ctx, k.conn, *k.fence, nil); err != nil {
			return err
		}
		reply.Kind, reply.SessionID, reply.Incarnation = keeperReady, k.session, k.incarnation()
		reply.TranscriptFile, reply.RecordsFile, reply.UnfencedWrite = k.transcript.path, k.hostRecords.path, k.unfenced
		return nil
	case keeperAcknowledge:
		if request.Checkpoint == nil || request.Checkpoint.UnfencedWrite == "" || request.Checkpoint.RecordsThrough == nil {
			return errors.New("the takeover acknowledgement names no unfenced write or no saved host record of its checkpoint")
		}
		if err := k.confirm(ctx, nil, request.Checkpoint.RecordsThrough); err != nil {
			return err
		}
		if err := ompsessions.AcknowledgeKeeperTakeover(ctx, k.conn, *k.fence, request.Checkpoint.UnfencedWrite); err != nil {
			return err
		}
		k.unfenced, reply.Kind = nil, keeperCommitted
		return nil
	case keeperSave:
		if len(request.Rows) == 0 && request.RecordsThrough == nil {
			return errors.New("the save names no row and no host records")
		}
		if err := k.confirm(ctx, request.Rows, request.RecordsThrough); err != nil {
			return err
		}
		reply.Kind, reply.Rows, reply.RecordsThrough = keeperCommitted, request.Rows, request.RecordsThrough
		for _, row := range request.Rows {
			reply.Receipts = append(reply.Receipts, keeperReceipt{Binding: row.Binding, Journal: row.Journal, Frontier: row.Location,
				Fence: keeperReceiptFence{Kind: "keeper", Generation: reply.Generation, Owner: reply.Owner}, RecordsThrough: request.RecordsThrough})
		}
		return nil
	}
	return fmt.Errorf("the keeper has no operation %q", request.Operation)
}

func (k *claudeKeeper) named(binding keeperBinding, journal keeperJournal) error {
	switch {
	case binding.SessionID != k.session || binding.JournalID == "" || binding.JournalID != journal.JournalID:
		return errors.New("the reference is bound to another session or journal")
	case journal.Incarnation != k.incarnation():
		return fmt.Errorf("the reference names the transcript's incarnation %q, and it is now %q", journal.Incarnation, k.incarnation())
	}
	return nil
}

func (k *claudeKeeper) confirm(ctx context.Context, rows []keeperRow, records *keeperPrefix) error {
	if records != nil && k.hostRecords.changed {
		return fmt.Errorf("%s: %w", k.hostRecords.path, errRecordChanged)
	}
	for {
		if reopened := k.conn.Reopened(); reopened != k.reopened {
			k.reopened, k.hostRecords.confirmed = reopened, confirmedPrefix{}
		}
		if err := k.confirmSaved(ctx, rows, records); err != nil || k.conn.Reopened() == k.reopened {
			return err
		}
	}
}

func (k *claudeKeeper) confirmSaved(ctx context.Context, rows []keeperRow, records *keeperPrefix) error {
	var ranges []ompsessions.KeeperRange
	var local [][]byte
	expect := func(f *keptFile, start int64, body []byte) error {
		stored, err := f.stored(start, start+int64(len(body)))
		if err != nil {
			return err
		}
		for _, r := range stored {
			ranges, local = append(ranges, r), append(local, body[:r.End-r.Start])
			body = body[r.End-r.Start:]
		}
		return nil
	}
	if err := k.eachRow(rows, func(file *os.File, row keeperRow) error {
		if err := k.named(row.Binding, row.Journal); err != nil {
			return err
		}
		at := row.Location
		if at.Kind != "bytes" || at.FileID == "" || at.FileID != k.transcript.path {
			return fmt.Errorf("the row names %q, not bytes of the keeper's transcript %q", at.FileID, k.transcript.path)
		}
		body, err := rowBytes(file, at.Start, at.End)
		if err != nil {
			return err
		}
		if digestHex(body) != at.Digest {
			return incompleteRange(at.FileID, at.Start, at.End)
		}
		return expect(k.transcript, at.Start, body)
	}); err != nil {
		return err
	}
	var next confirmedPrefix
	var added []byte
	if records != nil {
		if err := k.named(records.Binding, records.Journal); err != nil {
			return err
		}
		var err error
		if next, added, err = k.hostRecords.extendConfirmed(records); err != nil {
			return err
		}
		if err := expect(k.hostRecords, records.End-int64(len(added)), added); err != nil {
			return err
		}
	}
	held, err := ompsessions.ReadKeeperRanges(ctx, k.conn, *k.fence, ranges)
	if err != nil {
		return err
	}
	for i, body := range held {
		if !bytes.Equal(body, local[i]) {
			return fmt.Errorf("the table's bytes of %s from %d to %d are not the ones the reference names", ranges[i].Path, ranges[i].Start, ranges[i].End)
		}
	}
	if err := k.eachRow(rows, func(file *os.File, row keeperRow) error {
		body, err := fileRange(file, row.Location.Start, row.Location.End)
		if err != nil || digestHex(body) != row.Location.Digest {
			return errors.New("the local transcript row changed during the saved-byte read")
		}
		return nil
	}); err != nil {
		return err
	}
	if len(added) != 0 {
		body, err := localRange(k.hostRecords.path, records.End-int64(len(added)), records.End)
		if err != nil || !bytes.Equal(body, added) {
			return errors.New("the local host-record prefix changed during the saved-byte read")
		}
	}
	if records != nil {
		k.hostRecords.confirmed = next
	}
	return nil
}

func incompleteRange(path string, start, end int64) error {
	return fmt.Errorf("the bytes of %s from %d to %d are not the complete ones the reference names", path, start, end)
}

func (f *keptFile) extendConfirmed(records *keeperPrefix) (confirmedPrefix, []byte, error) {
	for _, from := range []confirmedPrefix{f.confirmed, {digest: digestOf(nil)}} {
		if from.digest == nil || records.End <= 0 || from.end > records.End {
			continue
		}
		digest, err := from.digest.Clone()
		if err != nil {
			return confirmedPrefix{}, nil, err
		}
		var added []byte
		if from.end != records.End {
			if added, err = localRange(f.path, from.end, records.End); err != nil {
				return confirmedPrefix{}, nil, err
			}
			_, _ = digest.Write(added)
		}
		if hex.EncodeToString(digest.Sum(nil)) == records.Digest && (len(added) == 0 || added[len(added)-1] == '\n') {
			return confirmedPrefix{end: records.End, digest: digest}, added, nil
		}
	}
	return confirmedPrefix{}, nil, incompleteRange(f.path, 0, records.End)
}

func (f *keptFile) stored(start, end int64) ([]ompsessions.KeeperRange, error) {
	var ranges []ompsessions.KeeperRange
	covered := start
	if f.extends && !f.stopped {
		for _, span := range f.spans {
			from, through := max(start, span.start), min(end, span.end)
			if from == covered && from < through {
				ranges = append(ranges, ompsessions.KeeperRange{Path: f.path, Start: span.stored + from - span.start, End: span.stored + through - span.start})
				covered = through
			}
		}
	}
	if covered != end {
		return nil, fmt.Errorf("%s is saved only through byte %d, not %d", f.path, covered, end)
	}
	return ranges, nil
}

func (k *claudeKeeper) eachRow(rows []keeperRow, check func(*os.File, keeperRow) error) error {
	if len(rows) == 0 {
		return nil
	}
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, k.transcript.path, k.transcript.path, unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	for _, row := range rows {
		if err := check(file, row); err != nil {
			return err
		}
	}
	return nil
}

func rowBytes(file *os.File, start, end int64) ([]byte, error) {
	if start < 0 || end <= start {
		return nil, fmt.Errorf("the row range from %d to %d is invalid", start, end)
	}
	from := max(start-1, 0)
	body, err := fileRange(file, from, end)
	if err != nil {
		return nil, err
	}
	line := body[start-from:]
	if start > 0 && body[0] != '\n' || bytes.IndexByte(line, '\n') != len(line)-1 || !json.Valid(line) {
		return nil, fmt.Errorf("the bytes of %s from %d to %d are not one complete row", file.Name(), start, end)
	}
	return line, nil
}

func localRange(path string, start, end int64) ([]byte, error) {
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return fileRange(file, start, end)
}

func fileRange(file *os.File, start, end int64) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if start < 0 || end <= start || end > info.Size() {
		return nil, fmt.Errorf("%s holds %d bytes, not the ones from %d to %d", file.Name(), info.Size(), start, end)
	}
	body := make([]byte, end-start)
	if _, err := file.ReadAt(body, start); err != nil {
		return nil, err
	}
	return body, nil
}

func digestHex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
