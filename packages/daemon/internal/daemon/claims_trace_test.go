package daemon

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type claimsTrace struct {
	mu    sync.Mutex
	sent  []tracedStatement
	begun map[uint32]string
}

type tracedStatement struct {
	SQL     string
	Args    []any
	PID     uint32
	Begin   string
	Callers []string
}

func (c *claimsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	var callers []string
	if claimsRelation.MatchString(data.SQL) {
		callers = claimsCallers()
	}
	c.record(conn, data.SQL, data.Args, conn.PgConn().TxStatus() == 'I', callers)
	return ctx
}

func (*claimsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *claimsTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	idle := conn.PgConn().TxStatus() == 'I'
	for i, query := range data.Batch.QueuedQueries {
		var callers []string
		if claimsRelation.MatchString(query.SQL) {
			callers = claimsCallers()
		}
		c.record(conn, query.SQL, query.Arguments, idle && i == 0, callers)
	}
	return ctx
}

func (*claimsTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*claimsTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *claimsTrace) record(conn *pgx.Conn, sql string, args []any, idle bool, callers []string) {
	pid := conn.PgConn().PID()
	if c.begun == nil {
		c.begun = map[uint32]string{}
	}
	if idle {
		delete(c.begun, pid)
	}
	if sql == "begin" || strings.HasPrefix(sql, "begin ") {
		c.begun[pid] = sql
	}
	c.sent = append(c.sent, tracedStatement{SQL: sql, Args: slices.Clone(args), PID: pid, Begin: c.begun[pid], Callers: callers})
}

func (c *claimsTrace) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

func (c *claimsTrace) since(mark int) []tracedStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent[mark:])
}

func tracedStore(t *testing.T, dsn string, trace *claimsTrace) *store.Store {
	t.Helper()
	st, err := store.OpenGated(context.Background(), dsn, pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	testpg.ForProject(st.Pool())
	t.Cleanup(st.Close)
	return st
}

type claimsRead struct {
	tracedStatement
	methods []claimsMethod
}

type claimsMethod struct {
	key, kind string
}

func (r claimsRead) matches(key string) bool {
	fields := strings.Fields(key)
	if len(fields) != 3 {
		return false
	}
	function := fields[1]
	if receiver, method, ok := strings.Cut(function, "."); ok {
		function = "(*" + receiver + ")." + method
	}
	want := "github.com/sjawhar/legion/daemon/" + fields[0] + "." + function
	return slices.ContainsFunc(r.Callers, func(frame string) bool {
		return frame == want || strings.HasPrefix(frame, want+".func")
	})
}

func (r claimsRead) is(key string) bool {
	return slices.ContainsFunc(r.methods, func(method claimsMethod) bool { return method.key == key })
}

func (r claimsRead) ofKind(kind string) bool {
	return len(r.methods) > 0 && !slices.ContainsFunc(r.methods, func(method claimsMethod) bool {
		return method.kind != kind
	})
}

func (r claimsRead) String() string {
	return fmt.Sprintf("%s with %v (callers: %v)", r.SQL, r.Args, r.Callers)
}

var claimsRelation = regexp.MustCompile(`(?is)(?:\b(?:from|join|using|update|into)\s+claims\b|\bfrom\b[^;]*,\s*claims\s+\w+)`)

func claimsCallers() []string {
	size := 64
	for {
		pcs := make([]uintptr, size)
		n := runtime.Callers(2, pcs)
		if n == len(pcs) {
			size *= 2
			continue
		}
		frames := runtime.CallersFrames(pcs[:n])
		var callers []string
		for {
			frame, more := frames.Next()
			if strings.HasPrefix(frame.Function, "github.com/sjawhar/legion/daemon/") {
				callers = append(callers, frame.Function)
			}
			if !more {
				return callers
			}
		}
	}
}

var claimsMethods = sync.OnceValues(func() ([]claimsMethod, error) {
	file, err := os.Open("../store/testdata/claims-statements.txt")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var methods []claimsMethod
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 4 {
			return nil, fmt.Errorf("invalid claims plan row %q", scanner.Text())
		}
		methods = append(methods, claimsMethod{key: strings.Join(fields[:3], " "), kind: fields[3]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("claims plan list has no methods")
	}
	return methods, nil
})

var claimsPlumbingFrames = []string{
	"/daemon.(*claimsTrace).TraceQueryStart", "/daemon.(*claimsTrace).TraceBatchStart",
	"/store.(*Pool).Query", "/store.(*Pool).QueryRow", "/store.(*Pool).Exec",
	"/pg.(*Pool).QueryText", "/pg.(*Pool).QueryRowText", "/pg.(*Pool).ExecText",
	"/pg.(*storeTx).Query", "/pg.(*storeTx).QueryRow", "/pg.(*storeTx).Exec", "/pg.(*storeTx).SendBatch",
	"/pg.(*MigrationTx).Exec", "/pg.(*MigrationTx).Query", "/pg.(*MigrationTx).QueryRow",
	"/store.TransactWith", "/store.Transact", "/store.ReadOnly", "/pg.TransactRaw", "/pg.runWrite",
	"/store.queryClaims", "/store.readClaims", "/store.liveRead",
	"/store.(*Store).readClaimsOnly", "/store.(*Store).claimColumn", "/store.(*Store).claimWhere",
	"/record.holderClaims", "/record.queryIssues", "/record.taskActs",
	"/store.(*PodRecords).listenerClaim",
	"/store.claimInRelease",
}

func isPlumbingFrame(frame string) bool {
	return slices.ContainsFunc(claimsPlumbingFrames, func(plumbing string) bool {
		return strings.HasSuffix(frame, plumbing) ||
			strings.Contains(frame, plumbing+".func") || strings.Contains(frame, plumbing+"[")
	})
}

func recognizeClaimsRead(statement tracedStatement, methods []claimsMethod) claimsRead {
	read := claimsRead{tracedStatement: statement}
	for _, frame := range statement.Callers {
		if !strings.HasPrefix(frame, "github.com/sjawhar/legion/daemon/internal/") || isPlumbingFrame(frame) {
			continue
		}
		sender := claimsRead{tracedStatement: tracedStatement{Callers: []string{frame}}}
		for _, method := range methods {
			if sender.matches(method.key) {
				read.methods = append(read.methods, method)
			}
		}
		return read
	}
	return read
}

func claimsReads(t *testing.T, sent []tracedStatement) []claimsRead {
	t.Helper()
	methods, err := claimsMethods()
	if err != nil {
		t.Fatalf("read claims plan methods: %v", err)
	}
	var reads []claimsRead
	for _, statement := range sent {
		if claimsRelation.MatchString(statement.SQL) {
			read := recognizeClaimsRead(statement, methods)
			if len(read.methods) == 0 {
				t.Errorf("a statement of claims has no plan-tested caller:\n%s\ncallers: %v", statement.SQL, statement.Callers)
			}
			reads = append(reads, read)
		}
	}
	return reads
}

func projectReads(reads []claimsRead) []claimsRead {
	return slices.DeleteFunc(slices.Clone(reads), func(read claimsRead) bool {
		return !slices.ContainsFunc(read.methods, func(method claimsMethod) bool {
			return method.kind == "project" || method.kind == "project-page"
		})
	})
}

func (r claimsRead) argNames(value string) bool {
	return slices.Contains(r.stringArgs(), value)
}

func (r claimsRead) stringArgs() []string {
	var strs []string
	for _, arg := range r.Args {
		v := reflect.ValueOf(arg)
		switch {
		case v.Kind() == reflect.String:
			strs = append(strs, v.String())
		case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
			for i := range v.Len() {
				strs = append(strs, v.Index(i).String())
			}
		}
	}
	return strs
}
