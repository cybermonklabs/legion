package pgplan

import (
	"context"
	"encoding/json"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SourceWitness records what pgx was asked to send while Meter measures it. It also records the
// call stack, so a measurement can require the production method rather than a test's own SQL.
type SourceWitness struct {
	Meter *Meter
	mu    sync.Mutex
	sent  []sourceStatement
}

type sourceStatement struct {
	sql     string
	args    []any
	callers []string
}

type sourceWitnessKey struct{}

func (w *SourceWitness) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if nested, _ := ctx.Value(sourceWitnessKey{}).(bool); nested {
		return context.WithValue(ctx, sourceWitnessKey{}, false)
	}
	pcs := make([]uintptr, 64)
	count := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:count])
	var callers []string
	for {
		frame, more := frames.Next()
		callers = append(callers, frame.Function)
		if !more {
			break
		}
	}
	before := len(w.Meter.Statements())
	ctx = w.Meter.TraceQueryStart(context.WithValue(ctx, sourceWitnessKey{}, true), conn, data)
	if len(w.Meter.Statements()) > before {
		w.mu.Lock()
		w.sent = append(w.sent, sourceStatement{sql: data.SQL, args: slices.Clone(data.Args), callers: callers})
		w.mu.Unlock()
	}
	return ctx
}

func (w *SourceWitness) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if outer, _ := ctx.Value(sourceWitnessKey{}).(bool); outer {
		w.Meter.TraceQueryEnd(ctx, conn, data)
	}
}

// Require compares every measured statement with the actual pgx send and requires its production
// caller. It independently plans the traced SQL and arguments on oracle, then compares relations in
// each plan form. The oracle's executions run in transactions that are rolled back by MeasureWith.
func (w *SourceWitness) Require(t testing.TB, caller string, oracle *pgxpool.Pool) {
	t.Helper()
	w.mu.Lock()
	sent := slices.Clone(w.sent)
	w.mu.Unlock()
	statements := w.Meter.Statements()
	if len(sent) != len(statements) {
		t.Errorf("source trace recorded %d statements, meter measured %d", len(sent), len(statements))
		return
	}
	if len(sent) == 0 {
		t.Errorf("source trace recorded no statements from %s", caller)
		return
	}
	for i, source := range sent {
		statement := statements[i]
		if source.sql != statement.SQL || !reflect.DeepEqual(source.args, statement.Args) {
			t.Errorf("statement %d differs from the pgx send by %s", i+1, caller)
			continue
		}
		if !slices.ContainsFunc(source.callers, func(name string) bool { return strings.HasSuffix(name, caller) }) {
			t.Errorf("statement %d was not sent by %s; callers: %v", i+1, caller, source.callers)
			continue
		}
		for _, measured := range statement.Measured {
			actual := &Statement{SQL: source.sql, Args: source.args}
			replayed, err := w.Meter.MeasureWith(context.Background(), oracle, actual, measured.Form, nil)
			if err != nil {
				t.Errorf("replay traced statement %d (%s): %v", i+1, measured.Form, err)
				continue
			}
			got, want := sourceRelations(t, measured.Plan), sourceRelations(t, replayed.Plan)
			if !slices.Equal(got, want) {
				t.Errorf("statement %d (%s) plan relations %v differ from the traced call's %v", i+1, measured.Form, got, want)
			}
			t.Logf("source caller=%s statement=%d form=%s relations=%v", caller, i+1, measured.Form, want)
		}
	}
}

func sourceRelations(t testing.TB, plan json.RawMessage) []string {
	t.Helper()
	set := map[string]bool{}
	for _, node := range Nodes(t, plan) {
		if node.Relation != "" {
			set[node.Relation] = true
		}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
