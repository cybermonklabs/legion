package api

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// asOfProbeRead is one read of the test: its route, what the test calls its caller, and its
// target. The context of the read carries it (probedRead).
type asOfProbeRead struct {
	route, caller, target string
}

// probedRead is the key of the asOfProbeRead that the context of a read of the test carries.
type probedRead struct{}

// probedStatementKey is the key of the probedStatement that TraceQueryStart gives to the context
// of the statement, for TraceQueryEnd.
type probedStatementKey struct{}

// probedStatement is one statement that a pool of the test sent: its SQL and its arguments as pgx
// got them, the read that sent it, whether its context carried a cut, and the error that it ended
// with.
type probedStatement struct {
	sql   string
	args  []any
	read  asOfProbeRead
	atCut bool
	err   error
}

// relationProbe traces the pools of the test. It
// records each statement that a read of the test sends (on a context that carries probedRead),
// and each statement that starts with the shadows' WITH list on another context. Only a read at
// a cut sends such a statement: for example, a statement of a transaction that a read opened at a
// cut, sent on a context of its own.
type relationProbe struct {
	// shadowsFirst matches a statement that starts with the shadows' WITH list (asof.Bind):
	// whitespace and comments, then with or with recursive, then a shadow.
	shadowsFirst *regexp.Regexp
	mu           sync.Mutex
	statements   []*probedStatement
}

func newRelationProbe() *relationProbe {
	return &relationProbe{shadowsFirst: regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*with\s+(?:recursive\s+)?(?:` +
		strings.Join(asof.ShadowedTables(), "|") + `)\s+as\s+not\s+materialized\s+\(`)}
}

// record keeps the statement when the probe records it (relationProbe), and gives it, or nil.
func (p *relationProbe) record(ctx context.Context, sql string, args []any) *probedStatement {
	read, marked := ctx.Value(probedRead{}).(asOfProbeRead)
	if !marked && !p.shadowsFirst.MatchString(sql) {
		return nil
	}
	_, atCut := asof.CutFrom(ctx)
	statement := &probedStatement{sql: sql, args: args, read: read, atCut: atCut}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, statement)
	return statement
}

func (p *relationProbe) ended(statement *probedStatement, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	statement.err = err
}

// recorded is a copy of each statement that the probe recorded, in the order they started.
func (p *relationProbe) recorded() []probedStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return probedCopies(p.statements)
}

// probedCopies is a copy of each of statements, in their order.
func probedCopies(statements []*probedStatement) []probedStatement {
	copies := make([]probedStatement, len(statements))
	for index, statement := range statements {
		copies[index] = *statement
	}
	return copies
}

func (p *relationProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if statement := p.record(ctx, data.SQL, data.Args); statement != nil {
		return context.WithValue(ctx, probedStatementKey{}, statement)
	}
	return ctx
}

func (p *relationProbe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(probedStatementKey{}).(*probedStatement); ok {
		p.ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *relationProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if statement := p.record(ctx, data.SQL, data.Args); statement != nil {
		p.ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statementStart is the first word of a statement after whitespace and comments, or the "(" that
// starts it.
var statementStart = regexp.MustCompile(`(?s)^(?:\s|--[^\n]*|/\*.*?\*/)*([A-Za-z]+|\()`)

// planned reports whether sql starts as a read that EXPLAIN plans: select, with, values, table or
// "(". The other statements that a read at a cut sends set no table (asof.Bind sends set, show,
// savepoint, release and rollback unbound), or they are the begin and the commit of pgx.
func planned(sql string) bool {
	match := statementStart.FindStringSubmatch(sql)
	return match != nil && slices.Contains([]string{"select", "with", "values", "table", "("}, strings.ToLower(match[1]))
}
