package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ownershipTestRecord() ownershipRecord {
	return ownershipRecord{Version: 1, Sequence: 1, Run: "run", Child: "child", Connection: 1,
		Identity: backendIdentity{ServerStartMicros: 1000000, DatabaseOID: 17, PID: 41, BackendStartMicros: 2000000},
		Kind:     "connected", Purpose: purposeApplying, QueryStarted: time.Unix(3, 0).UTC(), QueryEnded: time.Unix(4, 0).UTC(), RawIdentity: `["1000000","17","41","2000000"]`}
}

func TestOwnershipFramesRejectIncompleteAndCorruptRecords(t *testing.T) {
	record := ownershipTestRecord()
	frame, err := encodeOwnershipFrame(record)
	if err != nil {
		t.Fatal(err)
	}
	for size := range len(frame) {
		got, n, pending, err := decodeOwnershipFrame(frame[:size])
		if err != nil || !pending || n != 0 || got.Sequence != 0 {
			t.Fatalf("prefix %d: record=%+v n=%d pending=%t err=%v", size, got, n, pending, err)
		}
	}
	got, n, pending, err := decodeOwnershipFrame(append(bytes.Clone(frame), frame...))
	if err != nil || pending || n != len(frame) || got != record {
		t.Fatalf("complete frame: %+v n=%d pending=%t err=%v", got, n, pending, err)
	}
	for _, corrupt := range []string{"magic", "zero_length", "large_length", "terminator", "version", "unknown_field", "missing_field", "null_identity"} {
		t.Run(corrupt, func(t *testing.T) {
			bad := bytes.Clone(frame)
			switch corrupt {
			case "magic":
				bad[0] = 'X'
			case "zero_length":
				binary.BigEndian.PutUint32(bad[4:8], 0)
			case "large_length":
				binary.BigEndian.PutUint32(bad[4:8], maxOwnershipPayload+1)
			case "terminator":
				bad[len(bad)-1] = 'x'
			default:
				var payload map[string]any
				if err := json.Unmarshal(frame[8:len(frame)-1], &payload); err != nil {
					t.Fatal(err)
				}
				switch corrupt {
				case "version":
					payload["version"] = 2
				case "unknown_field":
					payload["extra"] = true
				case "missing_field":
					delete(payload, "connection")
				case "null_identity":
					payload["identity"] = nil
				}
				body, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				bad = append([]byte("DML1\x00\x00\x00\x00"), body...)
				binary.BigEndian.PutUint32(bad[4:8], uint32(len(body)))
				bad = append(bad, '\n')
			}
			if _, _, _, err := decodeOwnershipFrame(bad); err == nil {
				t.Fatal("corrupt frame was accepted")
			}
		})
	}
}

func TestOwnershipObservationDoesNotReplaceMigrationFailure(t *testing.T) {
	records := retryBudgetRecords(false)
	original := childFromRetryRecords(t, records)
	if !original.exhaustedAttempts("20261207150000_things_kind.up.sql") {
		t.Fatal("control did not prove exhaustion")
	}
	line, err := json.Marshal(map[string]any{"msg": ownershipFailed, "error": "append: short write"})
	if err != nil {
		t.Fatal(err)
	}
	original.Output += "\n" + string(line) + "\n"
	_, failure, completion := readChildLog(original.Output)
	original.ObservationError = readChildObservationError(original.Output)
	if failure != original.Error || completion != "" || original.ObservationError != "append: short write" {
		t.Fatalf("separate outcomes: %+v failure=%q completion=%q", original, failure, completion)
	}
	if original.exhaustedAttempts("20261207150000_things_kind.up.sql") {
		t.Fatal("observation fault proved exhaustion")
	}
}

func ownershipTestInvocation(t *testing.T) (*ownershipInvocation, *os.File) {
	t.Helper()
	writer, err := os.CreateTemp(t.TempDir(), "ledger-")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(writer.Name())
	if err != nil {
		t.Fatal(err)
	}
	i := newOwnershipInvocation(testwait.Context(t), "run", "child", writer)
	t.Cleanup(func() { i.sealAndJoin(); _ = i.closeWriter(); _ = reader.Close() })
	return i, reader
}

func ownershipRecordsForTest(t *testing.T, file *os.File) []ownershipRecord {
	t.Helper()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var records []ownershipRecord
	for len(data) != 0 {
		r, n, pending, err := decodeOwnershipFrame(data)
		if err != nil || pending {
			t.Fatalf("read ledger: pending=%t err=%v", pending, err)
		}
		records = append(records, r)
		data = data[n:]
	}
	return records
}

func ownershipConnectionForTest(t *testing.T, i *ownershipInvocation, previous pgconn.AfterConnectFunc) *pgx.ConnConfig {
	t.Helper()
	config, err := store.ConnConfig(serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	if previous != nil {
		config.AfterConnect = previous
	}
	config.AfterConnect = i.wrapAfterConnect(config.AfterConnect)
	return config
}

func TestOwnershipDirectAndPooledWatchPurpose(t *testing.T) {
	for _, direct := range []bool{true, false} {
		t.Run(map[bool]string{true: "direct", false: "pooled"}[direct], func(t *testing.T) {
			i, file := ownershipTestInvocation(t)
			ctx := judgingContext(t)
			config := ownershipConnectionForTest(t, i, nil)
			var pooled *pgxpool.Conn
			var pool *pgxpool.Pool
			var dial func(context.Context) (*pgx.Conn, func(), error)
			if direct {
				dial = func(ctx context.Context) (*pgx.Conn, func(), error) {
					conn, err := pgx.ConnectConfig(ctx, config.Copy())
					return conn, nil, err
				}
			} else {
				pc, err := pgxpool.ParseConfig(serverURL(t))
				if err != nil {
					t.Fatal(err)
				}
				pc.ConnConfig = config
				pool, err = pgxpool.NewWithConfig(ctx, pc)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				var errAcquire error
				pooled, errAcquire = pool.Acquire(ctx)
				if errAcquire != nil {
					t.Fatal(errAcquire)
				}
				if _, err := pooled.Exec(ctx, "select 1"); err != nil {
					t.Fatal(err)
				}
				pooled.Release()
				dial = func(ctx context.Context) (*pgx.Conn, func(), error) {
					borrowed, err := pool.Acquire(ctx)
					if err != nil {
						return nil, nil, err
					}
					return borrowed.Conn(), borrowed.Release, nil
				}
			}
			conn, release, err := i.watchDial(ctx, ctx, direct, dial)
			if err != nil {
				t.Fatal(err)
			}
			records := ownershipRecordsForTest(t, file)
			want := 1
			if !direct {
				want = 2
			}
			if len(records) != want || records[len(records)-1].Purpose != purposeWatchOnly {
				t.Fatalf("watch returned before purpose publication: %+v", records)
			}
			if !direct && (records[0].Purpose != purposeApplying || records[1].Kind != "watch-only" || records[0].Identity != records[1].Identity || records[0].Connection != records[1].Connection) {
				t.Fatalf("borrowed identity lost its applying history: %+v", records)
			}
			if _, err := conn.Exec(ctx, "select 1"); err != nil {
				t.Fatal(err)
			}
			if err := conn.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if release != nil {
				release()
			}
			if i.err() != nil {
				t.Fatal(i.err())
			}
		})
	}
}

func TestOwnershipPreviousCallbackFailureIsNotObservationFailure(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	ordinary := errors.New("ordinary setup refused")
	config := ownershipConnectionForTest(t, i, func(context.Context, *pgconn.PgConn) error { return ordinary })
	conn, err := pgx.ConnectConfig(judgingContext(t), config)
	if conn != nil || !errors.Is(err, ordinary) || i.err() != nil || len(ownershipRecordsForTest(t, file)) != 0 {
		t.Fatalf("ordinary setup was relabelled: conn=%v err=%v observation=%v", conn, err, i.err())
	}
}

func TestOwnershipLiveIdentityQueryFailureLatches(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	config := ownershipConnectionForTest(t, i, func(ctx context.Context, conn *pgconn.PgConn) error {
		_, err := conn.Exec(ctx, "begin; select 1/0").ReadAll()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			return errors.New("failed to put the identity connection in a failed transaction")
		}
		return nil
	})
	conn, err := pgx.ConnectConfig(judgingContext(t), config)
	if conn != nil || err == nil || i.err() == nil || len(ownershipRecordsForTest(t, file)) != 0 {
		t.Fatalf("genuine failed query was not latched: conn=%v err=%v latch=%v", conn, err, i.err())
	}
	var pgErr *pgconn.PgError
	if !errors.As(i.err(), &pgErr) || pgErr.Code != "25P02" {
		t.Fatalf("not the real identity failure: %v", i.err())
	}
}

func TestOwnershipUnpublishedWatchUsesBothActualContexts(t *testing.T) {
	for _, ended := range []string{"watch", "dial", "neither", "applying"} {
		t.Run(ended, func(t *testing.T) {
			i, file := ownershipTestInvocation(t)
			watch, stopWatch := context.WithCancel(judgingContext(t))
			defer stopWatch()
			dialCtx, stopDial := context.WithCancel(watch)
			defer stopDial()
			config := ownershipConnectionForTest(t, i, func(ctx context.Context, conn *pgconn.PgConn) error {
				_, err := conn.Exec(ctx, "begin; select 1/0").ReadAll()
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
					return errors.New("failed transaction control failed")
				}
				switch ended {
				case "watch":
					stopWatch()
				case "dial":
					stopDial()
				case "applying":
					stopDial()
				}
				return nil
			})
			if ended == "applying" {
				_, _ = pgx.ConnectConfig(dialCtx, config)
			} else {
				_, _, _ = i.watchDial(watch, dialCtx, true, func(ctx context.Context) (*pgx.Conn, func(), error) {
					conn, err := pgx.ConnectConfig(ctx, config)
					return conn, nil, err
				})
			}
			wantFault := ended == "neither" || ended == "applying"
			if (i.err() != nil) != wantFault || len(ownershipRecordsForTest(t, file)) != 0 {
				t.Fatalf("%s: latch=%v", ended, i.err())
			}
		})
	}
}

func TestOwnershipSealJoinsAdmittedAndRefusesLateCallbacks(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	var proceedOnce sync.Once
	unblock := func() { proceedOnce.Do(func() { close(proceed) }) }
	defer unblock()
	ctx := testwait.Context(t)
	config := ownershipConnectionForTest(t, i, func(ctx context.Context, conn *pgconn.PgConn) error {
		close(entered)
		select {
		case <-proceed:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})
	type result struct {
		conn *pgx.Conn
		err  error
	}
	done := make(chan result, 1)
	go func() { conn, err := pgx.ConnectConfig(ctx, config); done <- result{conn, err} }()
	testwait.Receive(t, "callback admission", entered)
	sealed := make(chan struct{})
	go func() { i.sealAndJoin(); close(sealed) }()
	testwait.Until(t, "callback gate to seal", func() (bool, bool) { i.mu.Lock(); defer i.mu.Unlock(); return i.sealed, i.sealed })
	select {
	case <-sealed:
		t.Fatal("seal did not join the admitted callback")
	default:
	}
	late, err := pgx.ConnectConfig(judgingContext(t), config.Copy())
	if late != nil || !errors.Is(err, errOwnershipClosing) {
		t.Fatalf("late setup was admitted: %v %v", late, err)
	}
	unblock()
	connected := testwait.Receive(t, "admitted callback completion", done)
	if connected.err != nil {
		t.Fatal(connected.err)
	}
	if err := connected.conn.Close(judgingContext(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "sealed callback join", sealed)
	if i.err() != nil || len(ownershipRecordsForTest(t, file)) != 1 {
		t.Fatalf("seal cancelled healthy work or published late work: latch=%v", i.err())
	}
}

func TestOwnershipCopiedPoolAndDetachedDiagnosisShareLatch(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	ctx := judgingContext(t)
	database, err := store.Open(ctx, serverURL(t), store.WithConnectionObservationForTest(i.hooks()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { i.sealAndJoin(); database.Pool.Close() }()
	copyConfig := database.Pool.Config().Copy()
	copyPool, err := pgxpool.NewWithConfig(context.Background(), copyConfig)
	if err != nil {
		database.Pool.Close()
		t.Fatal(err)
	}
	defer func() { i.sealAndJoin(); copyPool.Close() }()
	if err := copyPool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ownershipRecordsForTest(t, file)) != 2 {
		t.Fatal("copied pool did not publish to the same invocation")
	}
	if err := i.writer.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, err = i.watchDial(context.Background(), ctx, true, func(dialCtx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(dialCtx, copyConfig.ConnConfig.Copy())
		return conn, nil, err
	})
	if err == nil || i.err() == nil {
		t.Fatal("detached callback lost the shared publication fault")
	}
	i.sealAndJoin()
	copyPool.Close()
	database.Pool.Close()
	_ = i.closeWriter()
	if i.err() == nil {
		t.Fatal("finalization cleared the latch")
	}
}

func TestOwnershipPublicationFailureSurvivesCancellation(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	if err := i.writer.Close(); err != nil {
		t.Fatal(err)
	}
	record := ownershipTestRecord()
	i.cancel(context.Canceled)
	if err := i.appendLocked(record); err == nil {
		t.Fatal("closed writer accepted publication")
	}
	if i.err() == nil || len(ownershipRecordsForTest(t, file)) != 0 {
		t.Fatalf("publication fault disappeared: %v", i.err())
	}
}

func TestOwnershipWatchMarkerFailureClosesBeforeRelease(t *testing.T) {
	i, _ := ownershipTestInvocation(t)
	ctx := judgingContext(t)
	conn, err := pgx.ConnectConfig(ctx, ownershipConnectionForTest(t, i, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := i.writer.Close(); err != nil {
		t.Fatal(err)
	}
	released := false
	watched, _, err := i.watchDial(ctx, ctx, false, func(context.Context) (*pgx.Conn, func(), error) {
		return conn, func() {
			released = true
			if !conn.IsClosed() {
				t.Error("released a live unmarked watch")
			}
		}, nil
	})
	if watched != nil || err == nil || !released || !conn.IsClosed() || i.err() == nil {
		t.Fatalf("unmarked watch escaped: conn=%v err=%v released=%t latch=%v", watched, err, released, i.err())
	}
}

func TestOwnershipConcurrentRegistrationKeepsSequence(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	ctx := judgingContext(t)
	config := ownershipConnectionForTest(t, i, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			conn, err := pgx.ConnectConfig(ctx, config.Copy())
			if err != nil {
				t.Error(err)
				return
			}
			if err := conn.Close(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	i.sealAndJoin()
	records := ownershipRecordsForTest(t, file)
	if len(records) != 8 {
		t.Fatalf("got %d records, want 8", len(records))
	}
	seen := map[uint64]bool{}
	for n, r := range records {
		if r.Sequence != uint64(n+1) || seen[r.Connection] {
			t.Fatalf("interleaved publication: %+v", records)
		}
		seen[r.Connection] = true
	}
}

func TestOwnershipWriterCloseFaultRemainsIndependent(t *testing.T) {
	i, _ := ownershipTestInvocation(t)
	i.sealAndJoin()
	if err := i.writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := i.closeWriter(); err == nil || i.err() == nil {
		t.Fatal("writer close failure was not latched")
	}
	if !strings.Contains(i.err().Error(), "close") || errors.Is(i.err(), io.EOF) {
		t.Fatalf("wrong close fault: %v", i.err())
	}
}

func TestOwnershipRecognizedObservationLogCannotBecomeMigrationFailure(t *testing.T) {
	for _, output := range []string{
		`{"msg":"dispatch-migration-locks: the connection ownership observation failed","error":""}`,
		`{"msg":"dispatch-migration-locks: the connection ownership observation failed","error":17}`,
		`{"msg":"dispatch-migration-locks: the connection ownership observation failed","error":`,
	} {
		if got := readChildObservationError(output); got == "" {
			t.Fatalf("recognized observation failure was lost: %s", output)
		}
		_, ordinary, _ := readChildLog(output)
		if ordinary != "" {
			t.Fatalf("observation failure became migration failure: %q", ordinary)
		}
	}
}

func TestOwnershipChildObservationOnlyExit(t *testing.T) {
	c := testChecker(t, io.Discard)
	binary := c.applyBinary
	launcher := filepath.Join(t.TempDir(), "bad-ledger-child")
	script := "#!/bin/sh\nexec 5</dev/null\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(launcher, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c.applyBinary = launcher
	ctx := testwait.Context(t)
	ch, err := c.startChild(ctx, "observation-only", c.server.url.Path[1:], c.server.nextName("a"), t.TempDir(), runOptions{watchCompletion: true})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "observation-only child exit", ch.done)
	defer ch.ledger.Close()
	defer os.Remove(ch.ledgerPath)
	if ch.run.Exit == 0 || ch.run.Error != "" || ch.run.ObservationError == "" || ch.run.CompletionError != "" {
		t.Fatalf("observation-only status was relabelled: %+v", ch.run)
	}
}

type ownershipQueryBarrier struct {
	net.Conn
	entered chan struct{}
	resume  <-chan struct{}
	once    sync.Once
}

func (c *ownershipQueryBarrier) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte(ownershipIdentitySQL)) {
		c.once.Do(func() { close(c.entered) })
		<-c.resume
	}
	return c.Conn.Write(data)
}

func TestOwnershipRealUnpublishedQueryCancellation(t *testing.T) {
	for _, ending := range []string{"watch", "dial", "applying", "invocation"} {
		t.Run(ending, func(t *testing.T) {
			i, file := ownershipTestInvocation(t)
			watch, stopWatch := context.WithCancel(testwait.Context(t))
			defer stopWatch()
			dialCtx, stopDial := context.WithCancel(watch)
			defer stopDial()
			entered, resume := make(chan struct{}), make(chan struct{})
			var resumeOnce sync.Once
			unblock := func() { resumeOnce.Do(func() { close(resume) }) }
			defer unblock()
			config := ownershipConnectionForTest(t, i, nil)
			originalDial := config.DialFunc
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := originalDial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return &ownershipQueryBarrier{Conn: conn, entered: entered, resume: resume}, nil
			}
			done := make(chan error, 1)
			go func() {
				var conn *pgx.Conn
				var err error
				if ending == "applying" {
					conn, err = pgx.ConnectConfig(dialCtx, config)
				} else {
					conn, _, err = i.watchDial(watch, dialCtx, true, func(ctx context.Context) (*pgx.Conn, func(), error) {
						conn, err := pgx.ConnectConfig(ctx, config)
						return conn, nil, err
					})
				}
				if conn != nil {
					_ = conn.Close(dialCtx)
				}
				done <- err
			}()
			testwait.Receive(t, "real ownership query send", entered)
			switch ending {
			case "watch":
				stopWatch()
			case "dial", "applying":
				stopDial()
			case "invocation":
				i.fail(errors.New("independent invocation fault"))
			}
			unblock()
			if err := testwait.Receive(t, "cancelled identity query return", done); err == nil {
				t.Fatal("cancelled identity query returned a usable connection")
			}
			i.sealAndJoin()
			wantFault := ending == "applying" || ending == "invocation"
			if (i.err() != nil) != wantFault || len(ownershipRecordsForTest(t, file)) != 0 {
				t.Fatalf("%s: latch=%v", ending, i.err())
			}
			if ending == "dial" && watch.Err() != nil {
				t.Fatal("dial-only cancellation ended the outer watch")
			}
		})
	}
}

func TestOwnershipWatcherFaultSurvivesSuccessfulMigration(t *testing.T) {
	i, _ := ownershipTestInvocation(t)
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, ownershipConnectionForTest(t, i, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	control, err := pgx.Connect(ctx, serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(ctx)
	key := int64(control.PgConn().PID())
	if _, err := control.Exec(ctx, "select pg_catalog.pg_advisory_lock($1)", key); err != nil {
		t.Fatal(err)
	}
	watchDone := make(chan struct{})
	var notified sync.Once
	config := conn.Config().Copy()
	config.AfterConnect = i.wrapAfterConnect(func(ctx context.Context, pg *pgconn.PgConn) error {
		_, err := pg.Exec(ctx, "begin; select 1/0").ReadAll()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			return fmt.Errorf("prepare real query fault: %w", err)
		}
		return nil
	})
	locking := pgmigrate.Locking{WatchDialForTest: func(watch, dial context.Context, direct bool, raw func(context.Context) (*pgx.Conn, func(), error)) (*pgx.Conn, func(), error) {
		defer notified.Do(func() { close(watchDone) })
		return i.watchDial(watch, dial, direct, func(ctx context.Context) (*pgx.Conn, func(), error) {
			c, err := pgx.ConnectConfig(ctx, config)
			return c, nil, err
		})
	}}
	released := make(chan error, 1)
	go func() {
		select {
		case <-watchDone:
		case <-ctx.Done():
		}
		_, err := control.Exec(ctx, "select pg_catalog.pg_advisory_unlock($1)", key)
		released <- err
	}()
	migration := pgmigrate.Migration{Name: "ownership-safe", SQL: fmt.Sprintf("select pg_catalog.pg_advisory_xact_lock(%d)", key)}
	if err := locking.Exec(ctx, tx, migration, nil); err != nil {
		t.Fatalf("ordinary successful migration was replaced: %v", err)
	}
	if err := testwait.Receive(t, "holder released after ignored watch fault", released); err != nil {
		t.Fatal(err)
	}
	if i.err() == nil {
		t.Fatal("successful watchExec erased the real identity fault")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestOwnershipIdentityKeepsSessionDefaults(t *testing.T) {
	for _, style := range []string{"ISO, MDY", "SQL, DMY", "German, DMY", "Postgres, MDY", "Postgres, DMY"} {
		t.Run(style, func(t *testing.T) {
			i, file := ownershipTestInvocation(t)
			config := ownershipConnectionForTest(t, i, nil)
			config.RuntimeParams["DateStyle"] = style
			config.RuntimeParams["TimeZone"] = "America/New_York"
			conn, err := pgx.ConnectConfig(testwait.Context(t), config)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(testwait.Context(t))
			var actualStyle, zone string
			if err := conn.QueryRow(testwait.Context(t), "select current_setting('DateStyle'),current_setting('TimeZone')").Scan(&actualStyle, &zone); err != nil {
				t.Fatal(err)
			}
			records := ownershipRecordsForTest(t, file)
			if actualStyle != style || zone != "America/New_York" || len(records) != 1 || records[0].QueryStarted.IsZero() || records[0].QueryEnded.IsZero() {
				t.Fatalf("identity changed session defaults: style=%q zone=%q records=%+v", actualStyle, zone, records)
			}
		})
	}
}

func TestOwnershipAbandonedPooledConstructorRemainsApplying(t *testing.T) {
	i, file := ownershipTestInvocation(t)
	ctx := testwait.Context(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	var proceedOnce sync.Once
	unblock := func() { proceedOnce.Do(func() { close(proceed) }) }
	defer unblock()
	config, err := pgxpool.ParseConfig(serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig = ownershipConnectionForTest(t, i, func(ctx context.Context, _ *pgconn.PgConn) error {
		close(entered)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unblock(); i.sealAndJoin(); pool.Close() }()
	watch, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	dialCtx, stopDial := context.WithCancel(watch)
	defer stopDial()
	done := make(chan error, 1)
	go func() {
		_, _, err := i.watchDial(watch, dialCtx, false, func(ctx context.Context) (*pgx.Conn, func(), error) {
			pooled, err := pool.Acquire(ctx)
			if err != nil {
				return nil, nil, err
			}
			return pooled.Conn(), pooled.Release, nil
		})
		done <- err
	}()
	testwait.Receive(t, "pooled constructor before cancelled acquire", entered)
	stopDial()
	if err := testwait.Receive(t, "cancelled pooled watch acquire", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("pooled acquire returned %v", err)
	}
	unblock()
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pooled.Exec(ctx, "select 1"); err != nil {
		pooled.Release()
		t.Fatal(err)
	}
	pooled.Release()
	records := ownershipRecordsForTest(t, file)
	if i.err() != nil || watch.Err() != nil || len(records) != 1 || records[0].Purpose != purposeApplying {
		t.Fatalf("abandoned constructor became a watcher: latch=%v records=%+v", i.err(), records)
	}
}

func TestOwnershipSealRetainsAdmittedQueryAndPublicationFaults(t *testing.T) {
	for _, fault := range []string{"query", "append", "format"} {
		t.Run(fault, func(t *testing.T) {
			i, file := ownershipTestInvocation(t)
			if fault == "format" {
				i.child = strings.Repeat("x", maxOwnershipPayload)
			}
			ctx := testwait.Context(t)
			entered, proceed := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(proceed) }) }
			defer unblock()
			config := ownershipConnectionForTest(t, i, func(ctx context.Context, conn *pgconn.PgConn) error {
				close(entered)
				select {
				case <-proceed:
				case <-ctx.Done():
					return ctx.Err()
				}
				switch fault {
				case "query":
					_, err := conn.Exec(ctx, "begin; select 1/0").ReadAll()
					var pgErr *pgconn.PgError
					if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
						return fmt.Errorf("prepare failed identity transaction: %w", err)
					}
				case "append":
					if err := i.writer.Close(); err != nil {
						return err
					}
				}
				return nil
			})
			done := make(chan error, 1)
			go func() {
				conn, err := pgx.ConnectConfig(context.WithoutCancel(ctx), config)
				if conn != nil {
					_ = conn.Close(ctx)
				}
				done <- err
			}()
			testwait.Receive(t, "admitted fault callback", entered)
			sealed := make(chan struct{})
			go func() { i.sealAndJoin(); close(sealed) }()
			testwait.Until(t, "fault callback admission sealed", func() (bool, bool) { i.mu.Lock(); defer i.mu.Unlock(); return i.sealed, i.sealed })
			select {
			case <-sealed:
				t.Fatal("seal ignored admitted fault callback")
			default:
			}
			unblock()
			if err := testwait.Receive(t, "real admitted fault", done); err == nil {
				t.Fatal("fault returned a usable connection")
			}
			testwait.Receive(t, "fault callback joined", sealed)
			if i.err() == nil || len(ownershipRecordsForTest(t, file)) != 0 {
				t.Fatalf("admitted %s fault was lost: %v", fault, i.err())
			}
			first := i.err()
			_ = i.closeWriter()
			if i.err() != first {
				t.Fatal("writer finalization replaced the first observation fault")
			}
		})
	}
}
