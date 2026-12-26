package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type backendIdentity struct {
	ServerStartMicros  int64  `json:"server_start_microseconds"`
	DatabaseOID        uint32 `json:"database_oid"`
	PID                int32  `json:"pid"`
	BackendStartMicros int64  `json:"backend_start_microseconds"`
}

type incarnationKey struct {
	Run, Child string
	backendIdentity
}

type connectionPurpose uint8

const (
	purposeUnknown connectionPurpose = iota
	purposeApplying
	purposeWatchOnly
	purposeProbe
	purposeExcluded
)

type ownershipRecord struct {
	Version      uint16            `json:"version"`
	Sequence     uint64            `json:"sequence"`
	Run          string            `json:"run"`
	Child        string            `json:"child"`
	Connection   uint64            `json:"connection"`
	Identity     backendIdentity   `json:"identity"`
	Kind         string            `json:"kind"`
	Purpose      connectionPurpose `json:"purpose"`
	QueryStarted time.Time         `json:"query_started"`
	QueryEnded   time.Time         `json:"query_ended"`
	RawIdentity  string            `json:"raw_identity"`
}

const ownershipFormatVersion = 1
const maxOwnershipPayload = 65536

const ownershipIdentitySQL = `with started as materialized (
	select pg_catalog.clock_timestamp() as at
)
select (pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.pg_postmaster_start_time()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8 as server_start_microseconds,
	a.datid::pg_catalog.oid as database_oid,
	a.pid::pg_catalog.int4 as own_pid,
	(pg_catalog.extract('epoch'::pg_catalog.text, a.backend_start) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8 as backend_start_microseconds,
	(pg_catalog.extract('epoch'::pg_catalog.text, started.at) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8 as query_started_microseconds,
	(pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.clock_timestamp()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8 as query_ended_microseconds
from started cross join pg_catalog.pg_stat_activity as a
where a.pid OPERATOR(pg_catalog.=) pg_catalog.pg_backend_pid()`

func validateOwnershipRecord(r ownershipRecord) error {
	if r.Version != ownershipFormatVersion {
		return fmt.Errorf("unsupported ownership format version %d", r.Version)
	}
	if r.Sequence == 0 || r.Connection == 0 || r.Run == "" || r.Child == "" {
		return errors.New("ownership record lacks its sequence, connection or invocation identity")
	}
	if r.Identity.ServerStartMicros <= 0 || r.Identity.DatabaseOID == 0 || r.Identity.PID <= 0 || r.Identity.BackendStartMicros <= 0 {
		return errors.New("ownership record lacks a complete backend identity")
	}
	switch r.Kind {
	case "connected":
		if r.Purpose != purposeApplying && r.Purpose != purposeWatchOnly {
			return errors.New("connected ownership record has an invalid purpose")
		}
		if r.QueryStarted.IsZero() || r.QueryEnded.IsZero() || r.RawIdentity == "" {
			return errors.New("connected ownership record lacks its identity query result or bounds")
		}
	case "watch-only":
		if r.Purpose != purposeWatchOnly || !r.QueryStarted.IsZero() || !r.QueryEnded.IsZero() || r.RawIdentity != "" {
			return errors.New("watch-only ownership record has an invalid purpose or query payload")
		}
	default:
		return fmt.Errorf("unknown ownership event kind %q", r.Kind)
	}
	return nil
}

func encodeOwnershipFrame(record ownershipRecord) ([]byte, error) {
	if err := validateOwnershipRecord(record); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encode ownership record: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxOwnershipPayload {
		return nil, fmt.Errorf("ownership payload length %d is outside 1..%d", len(payload), maxOwnershipPayload)
	}
	frame := make([]byte, 8+len(payload)+1)
	copy(frame, "DML1")
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
	copy(frame[8:], payload)
	frame[len(frame)-1] = '\n'
	return frame, nil
}

func decodeOwnershipFrame(data []byte) (record ownershipRecord, n int, pending bool, err error) {
	if len(data) < 4 {
		if !bytes.Equal(data, []byte("DML1")[:len(data)]) {
			return record, 0, false, errors.New("invalid ownership frame magic")
		}
		return record, 0, true, nil
	}
	if string(data[:4]) != "DML1" {
		return record, 0, false, errors.New("invalid ownership frame magic")
	}
	if len(data) < 8 {
		return record, 0, true, nil
	}
	size := binary.BigEndian.Uint32(data[4:8])
	if size == 0 || size > maxOwnershipPayload {
		return record, 0, false, fmt.Errorf("invalid ownership payload length %d", size)
	}
	end := 8 + int(size)
	if len(data) <= end {
		return record, 0, true, nil
	}
	if data[end] != '\n' {
		return record, 0, false, errors.New("invalid ownership frame terminator")
	}
	payload := data[8:end]
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return ownershipRecord{}, 0, false, fmt.Errorf("decode ownership record: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return ownershipRecord{}, 0, false, errors.New("ownership payload contains trailing JSON")
	}
	if err := ownershipJSONShape(payload); err != nil {
		return ownershipRecord{}, 0, false, err
	}
	if err := validateOwnershipRecord(record); err != nil {
		return ownershipRecord{}, 0, false, err
	}
	return record, end + 1, false, nil
}

func ownershipJSONShape(payload []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	var object func([]string) error
	object = func(required []string) error {
		token, err := decoder.Token()
		if err != nil || token != json.Delim('{') {
			return errors.New("ownership JSON must contain an object")
		}
		seen := make(map[string]bool, len(required))
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := token.(string)
			if !ok || seen[name] {
				return errors.New("ownership JSON has a duplicate or invalid field")
			}
			known := false
			for _, field := range required {
				if field == name {
					known = true
					break
				}
			}
			if !known {
				return fmt.Errorf("unknown ownership JSON field %q", name)
			}
			seen[name] = true
			if name == "identity" {
				if err := object([]string{"server_start_microseconds", "database_oid", "pid", "backend_start_microseconds"}); err != nil {
					return err
				}
			} else {
				var value json.RawMessage
				if err := decoder.Decode(&value); err != nil {
					return err
				}
				if bytes.Equal(value, []byte("null")) {
					return fmt.Errorf("null ownership JSON field %q", name)
				}
			}
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
		if len(seen) != len(required) {
			return errors.New("ownership JSON lacks required fields")
		}
		return nil
	}
	return object([]string{"version", "sequence", "run", "child", "connection", "identity", "kind", "purpose", "query_started", "query_ended", "raw_identity"})
}

var errOwnershipClosing = errors.New("connection ownership observation is closing")

const ownershipWatchCloseTimeout = time.Second

type ownershipWatchContextKey struct{}
type ownershipWatchContexts struct{ watch, dial context.Context }

type ownershipInvocation struct {
	ctx            context.Context
	cancel         context.CancelCauseFunc
	run, child     string
	writer         *os.File
	mu             sync.Mutex
	quiescent      *sync.Cond
	sealed         bool
	active         int
	first          error
	gate           chan struct{}
	sequence       uint64
	nextConnection uint64
	connections    map[*pgconn.PgConn]ownershipRecord
	closeOnce      sync.Once
	closeError     error
}

func newOwnershipInvocation(ctx context.Context, run, child string, writer *os.File) *ownershipInvocation {
	owned, cancel := context.WithCancelCause(ctx)
	i := &ownershipInvocation{ctx: owned, cancel: cancel, run: run, child: child, writer: writer, gate: make(chan struct{}, 1), connections: make(map[*pgconn.PgConn]ownershipRecord)}
	i.quiescent = sync.NewCond(&i.mu)
	return i
}

func (i *ownershipInvocation) hooks() store.ConnectionObservationForTest {
	return store.ConnectionObservationForTest{WrapAfterConnect: i.wrapAfterConnect, WatchDialForTest: i.watchDial}
}

func (i *ownershipInvocation) fail(err error) error {
	if err == nil {
		return nil
	}
	i.mu.Lock()
	if i.first == nil {
		i.first = err
		i.cancel(err)
	}
	first := i.first
	i.mu.Unlock()
	return first
}

func (i *ownershipInvocation) err() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.first
}

func (i *ownershipInvocation) stateError() error {
	if err := i.err(); err != nil {
		return err
	}
	return context.Cause(i.ctx)
}

func (i *ownershipInvocation) enter() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.sealed {
		return errOwnershipClosing
	}
	if i.first != nil {
		return i.first
	}
	if err := context.Cause(i.ctx); err != nil {
		return err
	}
	i.active++
	return nil
}

func (i *ownershipInvocation) leave() {
	i.mu.Lock()
	i.active--
	if i.active == 0 {
		i.quiescent.Broadcast()
	}
	i.mu.Unlock()
}

func (i *ownershipInvocation) sealAndJoin() {
	i.mu.Lock()
	i.sealed = true
	for i.active != 0 {
		i.quiescent.Wait()
	}
	i.mu.Unlock()
}

func (i *ownershipInvocation) closeWriter() error {
	i.closeOnce.Do(func() {
		i.mu.Lock()
		quiescent := i.sealed && i.active == 0
		i.mu.Unlock()
		if !quiescent {
			i.closeError = i.fail(errors.New("close ownership writer before callback quiescence"))
			return
		}
		if err := i.writer.Close(); err != nil {
			i.closeError = i.fail(fmt.Errorf("close ownership ledger: %w", err))
		}
		i.cancel(errOwnershipClosing)
	})
	return i.closeError
}

func (i *ownershipInvocation) callbackContext(ctx context.Context) (context.Context, func()) {
	var combined context.Context
	var cancel context.CancelFunc
	if deadline, ok := i.ctx.Deadline(); ok {
		combined, cancel = context.WithDeadline(ctx, deadline)
	} else {
		combined, cancel = context.WithCancel(ctx)
	}
	joined := make(chan struct{})
	stop := context.AfterFunc(i.ctx, func() { cancel(); close(joined) })
	if i.ctx.Err() != nil {
		cancel()
	}
	return combined, func() {
		if !stop() {
			<-joined
		}
		cancel()
	}
}

func (i *ownershipInvocation) wrapAfterConnect(previous pgconn.AfterConnectFunc) pgconn.AfterConnectFunc {
	return func(ctx context.Context, conn *pgconn.PgConn) error {
		if err := i.enter(); err != nil {
			return err
		}
		defer i.leave()
		queryCtx, stop := i.callbackContext(ctx)
		defer stop()
		if err := i.stateError(); err != nil {
			return err
		}
		if previous != nil {
			if err := previous(queryCtx, conn); err != nil {
				return err
			}
		}
		watch, watchOnly := ctx.Value(ownershipWatchContextKey{}).(ownershipWatchContexts)
		queryFailure := func(err error) error {
			if !watchOnly || watch.watch.Err() == nil && watch.dial.Err() == nil {
				i.fail(fmt.Errorf("read connection ownership identity: %w", err))
			}
			return err
		}
		if err := i.stateError(); err != nil {
			return err
		}
		if err := queryCtx.Err(); err != nil {
			return queryFailure(err)
		}
		results, err := conn.Exec(queryCtx, ownershipIdentitySQL).ReadAll()
		if err != nil {
			return queryFailure(err)
		}
		record, err := ownershipIdentityRecord(conn, results)
		if err != nil {
			return queryFailure(err)
		}
		record.Purpose = purposeApplying
		if watchOnly {
			record.Purpose = purposeWatchOnly
		}
		if err := i.stateError(); err != nil {
			return err
		}
		if err := queryCtx.Err(); err != nil {
			return queryFailure(err)
		}
		if err := func() error {
			if err := i.acquireGate(queryCtx); err != nil {
				return queryFailure(err)
			}
			defer i.releaseGate()
			if err := i.stateError(); err != nil {
				return err
			}
			if err := queryCtx.Err(); err != nil {
				return queryFailure(err)
			}
			if _, exists := i.connections[conn]; exists {
				return i.fail(errors.New("connection ownership identity was registered twice"))
			}
			if i.nextConnection == math.MaxUint64 {
				return i.fail(errors.New("connection ownership identifier overflow"))
			}
			i.nextConnection++
			record.Connection = i.nextConnection
			if err := i.appendLocked(record); err != nil {
				return err
			}
			record.Version, record.Sequence, record.Run, record.Child = ownershipFormatVersion, i.sequence, i.run, i.child
			i.connections[conn] = record
			return nil
		}(); err != nil {
			return err
		}
		if err := i.stateError(); err != nil {
			return err
		}
		return queryCtx.Err()
	}
}

func ownershipIdentityRecord(conn *pgconn.PgConn, results []*pgconn.Result) (ownershipRecord, error) {
	r := ownershipRecord{Kind: "connected"}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 6 {
		return r, errors.New("ownership identity query did not return one six-column row")
	}
	row := results[0].Rows[0]
	for _, value := range row {
		if value == nil {
			return r, errors.New("ownership identity query returned NULL")
		}
	}
	var err error
	if r.Identity.ServerStartMicros, err = strconv.ParseInt(string(row[0]), 10, 64); err != nil {
		return r, err
	}
	database, err := strconv.ParseUint(string(row[1]), 10, 32)
	if err != nil {
		return r, err
	}
	r.Identity.DatabaseOID = uint32(database)
	pid, err := strconv.ParseInt(string(row[2]), 10, 32)
	if err != nil {
		return r, err
	}
	r.Identity.PID = int32(pid)
	if r.Identity.PID <= 0 || uint32(r.Identity.PID) != conn.PID() {
		return r, errors.New("ownership query returned another backend PID")
	}
	if r.Identity.BackendStartMicros, err = strconv.ParseInt(string(row[3]), 10, 64); err != nil {
		return r, err
	}
	started, err := strconv.ParseInt(string(row[4]), 10, 64)
	if err != nil {
		return r, err
	}
	ended, err := strconv.ParseInt(string(row[5]), 10, 64)
	if err != nil {
		return r, err
	}
	r.QueryStarted, r.QueryEnded = time.UnixMicro(started).UTC(), time.UnixMicro(ended).UTC()
	raw := make([]string, len(row))
	for n, value := range row {
		raw[n] = string(value)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return r, err
	}
	r.RawIdentity = string(encoded)
	return r, nil
}

func readBackendIdentity(ctx context.Context, conn *pgx.Conn) (backendIdentity, time.Time, time.Time, error) {
	var identity backendIdentity
	var started, ended int64
	err := conn.QueryRow(ctx, ownershipIdentitySQL).Scan(&identity.ServerStartMicros, &identity.DatabaseOID, &identity.PID, &identity.BackendStartMicros, &started, &ended)
	if err != nil {
		return identity, time.Time{}, time.Time{}, err
	}
	return identity, time.UnixMicro(started).UTC(), time.UnixMicro(ended).UTC(), nil
}

func (i *ownershipInvocation) acquireGate(ctx context.Context) error {
	if err := i.stateError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case i.gate <- struct{}{}:
		if err := i.stateError(); err != nil {
			i.releaseGate()
			return err
		}
		if err := ctx.Err(); err != nil {
			i.releaseGate()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-i.ctx.Done():
		return context.Cause(i.ctx)
	}
}

func (i *ownershipInvocation) releaseGate() { <-i.gate }

func (i *ownershipInvocation) appendLocked(record ownershipRecord) error {
	if i.sequence == math.MaxUint64 {
		return i.fail(errors.New("ownership sequence overflow"))
	}
	record.Version, record.Sequence, record.Run, record.Child = ownershipFormatVersion, i.sequence+1, i.run, i.child
	frame, err := encodeOwnershipFrame(record)
	if err != nil {
		return i.fail(fmt.Errorf("format connection ownership publication: %w", err))
	}
	n, err := i.writer.Write(frame)
	if err != nil {
		return i.fail(fmt.Errorf("append connection ownership publication: %w", err))
	}
	if n != len(frame) {
		return i.fail(fmt.Errorf("append connection ownership publication: %w", io.ErrShortWrite))
	}
	i.sequence++
	return nil
}

func (i *ownershipInvocation) watchDial(watchCtx, dialCtx context.Context, direct bool, dial func(context.Context) (*pgx.Conn, func(), error)) (*pgx.Conn, func(), error) {
	if err := i.enter(); err != nil {
		return nil, nil, err
	}
	defer i.leave()
	ctx := dialCtx
	if direct {
		ctx = context.WithValue(ctx, ownershipWatchContextKey{}, ownershipWatchContexts{watch: watchCtx, dial: dialCtx})
	}
	owned, stop := i.callbackContext(ctx)
	defer stop()
	conn, release, err := dial(owned)
	if err != nil {
		return nil, nil, err
	}
	refuse := func(err error) (*pgx.Conn, func(), error) {
		closing, cancel := context.WithTimeout(context.WithoutCancel(dialCtx), ownershipWatchCloseTimeout)
		_ = conn.Close(closing)
		cancel()
		if release != nil {
			release()
		}
		return nil, nil, err
	}
	if err := i.stateError(); err != nil {
		return refuse(err)
	}
	if err := owned.Err(); err != nil {
		return refuse(err)
	}
	if err := i.acquireGate(owned); err != nil {
		return refuse(err)
	}
	record, ok := i.connections[conn.PgConn()]
	if !ok {
		i.releaseGate()
		return refuse(i.fail(errors.New("watch connection has no ownership registration")))
	}
	if record.Purpose == purposeApplying {
		marker := ownershipRecord{Connection: record.Connection, Identity: record.Identity, Kind: "watch-only", Purpose: purposeWatchOnly}
		if err := i.appendLocked(marker); err != nil {
			i.releaseGate()
			return refuse(err)
		}
		record.Purpose = purposeWatchOnly
		i.connections[conn.PgConn()] = record
	}
	i.releaseGate()
	if err := i.stateError(); err != nil {
		return refuse(err)
	}
	if err := owned.Err(); err != nil {
		return refuse(err)
	}
	return conn, release, nil
}
