//go:build multiprocess

package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// requireRepeatedCutRenewsNothing calls Cut with a later deadline before and after two Closes,
// once r's first Cut has returned, and requires that none of them moved the fake clock or the
// cut's instant: the first Cut's deadline bounds every later call. It answers the instant it
// started, for a test to check that its own later steps took no time either.
func requireRepeatedCutRenewsNothing(t *testing.T, r *backendResources) time.Time {
	t.Helper()
	finished, cutAt := time.Now(), r.cutAt
	r.Cut(finished.Add(time.Hour))
	r.Close()
	r.Close()
	r.Cut(finished.Add(time.Hour))
	if time.Now() != finished || r.cutAt != cutAt {
		t.Errorf("repeated Cut/Cleanup renewed the cut: elapsed=%v at=%v, want %v", time.Since(finished), r.cutAt, cutAt)
	}
	return finished
}

func TestResourceAttributionCut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		hook, sampler bool
		reason        string
	}{
		{"drains callbacks and sampler", true, true, ""},
		{"callback deadline", false, true, "callbacks did not finish"},
		{"sampler deadline", true, false, "sampler did not stop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				stops, cancels := 0, 0
				cancelledWithHook := false
				r := newBackendResources(t, context.Background())
				stopObservation := r.cancel
				r.stop = func() { stops++ }
				r.cancel = func() {
					r.mu.Lock()
					cancelledWithHook = cancelledWithHook || r.hooks != 0
					r.mu.Unlock()
					cancels++
					stopObservation()
					if c.sampler && cancels == 1 {
						close(r.done)
					}
				}
				if !r.enterHook(pgrelay.StatementStart{}, false) {
					t.Fatal("open window refused its callback")
				}
				hookDone := make(chan struct{})
				defer func() { <-hookDone }()
				go func() {
					defer close(hookDone)
					time.Sleep(time.Second)
					if c.hook {
						r.mu.Lock()
						r.hooks--
						r.mu.Unlock()
					}
				}()
				start := time.Now()
				r.Cut(start.Add(2 * time.Second))
				if r.enterHook(pgrelay.StatementStart{}, false) {
					t.Fatal("a hook copied before stop was admitted after the cut")
				}
				if stops != 1 || cancels != 1 || r.cutAt.IsZero() || !r.cut {
					t.Fatalf("cut did not stop observation: stops=%d cancels=%d cut=%t at=%v", stops, cancels, r.cut, r.cutAt)
				}
				if c.reason == "" {
					if r.err != "" || cancelledWithHook || time.Since(start) < time.Second {
						t.Fatalf("cut did not drain its admitted callback before cancellation: elapsed=%v cancelled_with_hook=%t error=%q", time.Since(start), cancelledWithHook, r.err)
					}
					r.Cut(start.Add(2 * time.Second))
					if stops != 1 {
						t.Fatalf("cut removed its hook more than once: %d", stops)
					}
				} else {
					if !strings.Contains(r.err, c.reason) {
						t.Fatalf("an incomplete cut lost its UNKNOWN reason: got %q, want %q", r.err, c.reason)
					}
					report, err := r.Report(context.Background(), resourceAttribution{})
					if err == nil || !strings.Contains(err.Error(), c.reason) || report["row_attribution"] != "UNKNOWN" || time.Since(start) != 2*time.Second {
						t.Fatalf("an incomplete cut did not record UNKNOWN at its deadline: %+v / %v, elapsed=%v", report, err, time.Since(start))
					}
				}
				requireRepeatedCutRenewsNothing(t, r)
				if stops != 1 || cancels != 1 {
					t.Fatalf("repeated Cut/Cleanup renewed observation: stops=%d cancels=%d", stops, cancels)
				}
			})
		})
	}
}

// backendCutContainer answers only the observation commands, without starting a process.
type backendCutContainer struct {
	testcontainers.Container
	t *testing.T
}

func (c backendCutContainer) GetContainerID() string { return "backend-cut-fixture" }

func (c backendCutContainer) Exec(_ context.Context, argv []string, _ ...tcexec.ProcessOption) (int, io.Reader, error) {
	switch {
	case len(argv) == 3 && argv[0] == "sh" && strings.Contains(argv[2], "clear_refs"):
		return 0, strings.NewReader("reset=0\n"), nil
	case slices.Equal(argv, []string{"cat", "/proc/103/status"}):
		return 0, strings.NewReader("VmRSS:\t10 kB\nVmHWM:\t40 kB\nRssAnon:\t20 kB\nRssShmem:\t5 kB\n"), nil
	default:
		c.t.Fatalf("unexpected backend observation command: %q", argv)
		return 0, nil, nil
	}
}

// backendCutBlockedContainer holds observation I/O through the cut and releases its answer
// only after Cleanup, so the callback must not query the closed report connection.
type backendCutBlockedContainer struct {
	backendCutContainer
	entered, cancelled chan struct{}
	release            <-chan struct{}
}

func (c backendCutBlockedContainer) Exec(ctx context.Context, argv []string, opts ...tcexec.ProcessOption) (int, io.Reader, error) {
	c.entered <- struct{}{}
	select {
	case <-ctx.Done():
		c.cancelled <- struct{}{}
		<-c.release
		return 0, nil, ctx.Err()
	case <-c.release:
		// The failure path also releases an Exec given a context that Cut cannot cancel.
		return c.backendCutContainer.Exec(ctx, argv, opts...)
	}
}

// backendCutHeldStatusContainer answers as backendCutContainer does, but holds the one
// read that takes the token the test puts in hold, as a sampler read still in flight at the cut.
// That read answers what the test sends on fail, or its context's error once Cut cancels it.
type backendCutHeldStatusContainer struct {
	backendCutContainer
	hold, entered chan struct{}
	fail          chan error
}

func (c backendCutHeldStatusContainer) Exec(ctx context.Context, argv []string, opts ...tcexec.ProcessOption) (int, io.Reader, error) {
	select {
	case <-c.hold:
	default:
		return c.backendCutContainer.Exec(ctx, argv, opts...)
	}
	c.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case err := <-c.fail:
		return 0, nil, err
	}
}

type backendCutDB struct {
	backendResourceDB
	t             *testing.T
	reads, closes int
	order         *[]string
}

func (db *backendCutDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if db.closes != 0 || sql != "select pg_log_backend_memory_contexts($1)" || !reflect.DeepEqual(args, []any{int32(103)}) {
		db.t.Fatalf("unexpected completion query: closed=%d sql=%q args=%v", db.closes, sql, args)
	}
	db.reads++
	*db.order = append(*db.order, "completion query")
	return backendCutRow{}
}

func (db *backendCutDB) Close(ctx context.Context) error {
	if ctx.Err() == nil {
		db.t.Error("report connection close outlived the cancelled observation context")
	}
	db.closes++
	*db.order = append(*db.order, "connection close")
	return nil
}

type backendCutRow struct{}

func (backendCutRow) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

func TestResourceAttributionOpenSourceCompletion(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	for _, c := range []struct {
		name string
		// sql is the statement that completes the open source; empty, the source never completes.
		sql string
	}{
		{"close " + auditFillCursor, "close " + auditFillCursor},
		{"rollback", "rollback"},
		{"missing completion", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var order []string
				db := &backendCutDB{t: t, order: &order}
				r := newBackendResources(t, context.Background())
				ctx, cancel := r.ctx, r.cancel
				r.service, r.db = backendCutContainer{t: t}, db
				r.stop = func() {
					r.mu.Lock()
					defer r.mu.Unlock()
					if c.sql != "" && (r.operations[0].End.IsZero() || r.operations[0].CloseOrdinal != 5 || len(r.current) != 0 || r.hooks != 0) {
						t.Error("hook detached before the admitted source completed")
					}
					order = append(order, "hook detach")
				}
				r.cancel = func() {
					order = append(order, "sampler stop")
					cancel()
					close(r.done)
				}
				declare := pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"}
				r.steer(ctx, declare)
				if len(r.operations) != 1 || len(r.current) != 1 || r.hooks != 0 {
					t.Fatalf("DECLARE did not admit an open source: %+v / %v / hooks=%d", r.operations, r.current, r.hooks)
				}
				start := time.Now()
				go func() {
					time.Sleep(time.Second)
					r.mu.Lock()
					cutting, detached := r.cut, r.detached
					r.mu.Unlock()
					if !cutting || detached {
						t.Error("Cut detached instead of draining the already-open source")
					}
					// A copied DECLARE must not admit a second source while the first drains.
					late := declare
					late.Ordinal = 22
					r.steer(ctx, late)
					if c.sql != "" {
						r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: c.sql})
					}
				}()
				r.Cut(start.Add(2 * time.Second))
				if len(r.operations) != 1 || db.closes != 0 {
					t.Fatalf("Cut admitted a late source or closed the report connection: %+v / closes=%d", r.operations, db.closes)
				}
				op := r.operations[0]
				source := resourceSourceObservation{
					Native:   resourceNativeOperation{Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5},
					Selected: []resourceRowIdentity{resourceIdentity(attributionIdentity(7, 1))},
					Kind:     "fill", Joined: true, Closed: true, Begin: op.Begin, End: start.Add(time.Second + time.Millisecond),
				}
				r.boundary.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 2, Start: op.Begin}}}})
				logs := []auditPGLog{{PID: 103, At: start.Add(time.Second), Kind: "memory-contexts", Bytes: 100}}
				report, err := resourceBackendReport(r.operations, resourceAttribution{Sources: []resourceSourceObservation{source}}, r.boundary, logs)
				if c.sql == "" {
					if r.err == "" || !op.End.IsZero() || err == nil || report["row_attribution"] != "UNKNOWN" || time.Since(start) != 2*time.Second {
						t.Fatalf("missing source end did not remain UNKNOWN at the original deadline: %+v / %v / %q / elapsed=%v", report, err, r.err, time.Since(start))
					}
					if !slices.Equal(order, []string{"hook detach", "sampler stop"}) {
						t.Fatalf("missing completion invented observations: %v", order)
					}
				} else {
					if r.err != "" || err != nil || op.End.IsZero() || op.CloseOrdinal != 5 || db.reads != 1 || len(r.current) != 0 {
						t.Fatalf("Cut lost the admitted source completion: op=%+v report=%+v error=%v cut_error=%q reads=%d", op, report, err, r.err, db.reads)
					}
					if !slices.Equal(order, []string{"completion query", "hook detach", "sampler stop"}) {
						t.Fatalf("observation stopped before source completion: %v", order)
					}
				}
				reads := db.reads
				finished := requireRepeatedCutRenewsNothing(t, r)
				r.steer(ctx, declare)
				r.steer(context.Background(), pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
				if time.Now() != finished || db.closes != 1 || len(r.operations) != 1 || db.reads != reads {
					t.Fatalf("Cleanup renewed the cut or a late callback touched closed observations: elapsed=%v closes=%d operations=%d reads=%d order=%v", time.Since(finished), db.closes, len(r.operations), db.reads, order)
				}
			})
		})
	}
}

func TestResourceAttributionContextBound(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	synctest.Test(t, func(t *testing.T) {
		var order []string
		db := &backendCutDB{t: t, order: &order}
		r := newBackendResources(t, context.Background())
		ctx := r.ctx
		r.stop, r.db, r.service = func() {}, db, backendCutContainer{t: t}
		defer r.Close()
		declare := pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"}
		r.steer(ctx, declare)
		release, hookDone := make(chan struct{}), make(chan struct{})
		blocked := backendCutBlockedContainer{
			backendCutContainer: backendCutContainer{t: t},
			entered:             make(chan struct{}, 2),
			cancelled:           make(chan struct{}, 2),
			release:             release,
		}
		r.service = blocked
		func() {
			defer close(release)
			go func() {
				defer close(hookDone)
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
			}()
			go func() {
				defer close(r.done)
				r.sample(ctx, 103)
			}()
			synctest.Wait()
			if len(blocked.entered) != 2 || r.hooks != 1 {
				t.Fatalf("callback and sampler did not block in container I/O: execs=%d hooks=%d", len(blocked.entered), r.hooks)
			}
			start := time.Now()
			deadline := start.Add(2 * time.Second)
			r.Cut(deadline)
			synctest.Wait()
			if ctx.Err() != context.Canceled || len(blocked.cancelled) != 2 {
				t.Errorf("cut deadline left observation Exec blocked: context=%v cancelled=%d, want 2", ctx.Err(), len(blocked.cancelled))
			}
			if time.Now() != deadline || r.cutDeadline != deadline || !strings.Contains(r.err, "callbacks did not finish") || db.closes != 0 {
				t.Errorf("blocked I/O changed the bounded cut or closed the report connection: elapsed=%v deadline=%v error=%q closes=%d", time.Since(start), r.cutDeadline, r.err, db.closes)
			}
			requireRepeatedCutRenewsNothing(t, r)
			if db.closes != 1 || r.db != nil {
				t.Errorf("Cleanup left the report connection open: closes=%d db=%v", db.closes, r.db)
			}
		}()
		synctest.Wait()
		select {
		case <-hookDone:
		default:
			t.Error("cancelled callback did not exit after Cleanup")
		}
		select {
		case <-r.done:
		default:
			t.Error("cancelled sampler did not exit after Cleanup")
		}
		r.steer(context.Background(), pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
		if r.hooks != 0 || db.reads != 0 || db.closes != 1 || len(r.operations) != 1 || !r.operations[0].End.IsZero() {
			t.Fatalf("callback touched closed observations or invented completion after Cleanup: hooks=%d reads=%d closes=%d operations=%+v", r.hooks, db.reads, db.closes, r.operations)
		}
	})
}

func TestResourceAttributionCutCancelsSamplerRead(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	for _, c := range []struct {
		name string
		fail error
	}{
		{"clean drain cancels the read", nil},
		{"read fails while observing", errors.New("container daemon refused the status read")},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var order []string
				db := &backendCutDB{t: t, order: &order}
				held := backendCutHeldStatusContainer{
					backendCutContainer: backendCutContainer{t: t},
					hold:                make(chan struct{}, 1),
					entered:             make(chan struct{}, 1),
					fail:                make(chan error, 1),
				}
				r := newBackendResources(t, context.Background())
				ctx := r.ctx
				r.stop, r.db, r.service = func() {}, db, held
				defer r.Close()
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"})
				held.hold <- struct{}{}
				go func() {
					defer close(r.done)
					r.sample(ctx, 103)
				}()
				synctest.Wait()
				if len(held.entered) != 1 || len(r.current) != 1 {
					t.Fatalf("the sampler's status read of the open source is not in flight: execs=%d open=%d", len(held.entered), len(r.current))
				}
				if c.fail != nil {
					held.fail <- c.fail
					synctest.Wait()
				}
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "close " + auditFillCursor})
				start := time.Now()
				deadline := start.Add(2 * time.Second)
				r.Cut(deadline)
				if ctx.Err() != context.Canceled || !time.Now().Before(deadline) {
					t.Fatalf("Cut did not cancel observation and join the sampler after its drain: context=%v elapsed=%v", ctx.Err(), time.Since(start))
				}
				op := r.operations[0]
				if op.End.IsZero() || op.CloseOrdinal != 5 || len(r.current) != 0 || db.reads != 1 || op.BaselineRSS != 10 || op.VmHWM != 40 || op.AnonPeak != 20 || op.SharedPeak != 5 {
					t.Fatalf("the admitted source lost its completion or raw observations before the cut: %+v reads=%d", op, db.reads)
				}
				source := resourceSourceObservation{
					Native:   resourceNativeOperation{Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5},
					Selected: []resourceRowIdentity{resourceIdentity(attributionIdentity(7, 1))},
					Kind:     "fill", Joined: true, Closed: true, Begin: op.Begin, End: op.End,
				}
				attribution := resourceAttribution{Sources: []resourceSourceObservation{source}}
				r.boundary.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 2, Start: op.Begin}}}})
				if c.fail == nil {
					logs := []auditPGLog{{PID: 103, At: op.Begin, Kind: "memory-contexts", Bytes: 100}}
					report, err := resourceBackendReport(r.operations, attribution, r.boundary, logs)
					if r.err != "" || err != nil {
						t.Fatalf("the clean cut's cancellation of the sampler's read made a complete measurement UNKNOWN: cut_error=%q report=%+v error=%v", r.err, report, err)
					}
					return
				}
				measured := slices.Clone(r.operations)
				report, err := r.Report(context.Background(), attribution)
				if err == nil || err.Error() != c.fail.Error() || report["row_attribution"] != "UNKNOWN" || !reflect.DeepEqual(report["operations"], measured) {
					t.Fatalf("a read that failed while observation was open did not keep UNKNOWN with the raw measurements: %+v / %v", report, err)
				}
			})
		})
	}
}
