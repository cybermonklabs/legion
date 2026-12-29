package api

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

type asOfProbeRead struct {
	route, caller, target string
}

type probedRead struct{}

type probedStatementKey struct{}

type probedStatement struct {
	sql   string
	args  []any
	read  asOfProbeRead
	atCut bool
	err   error
}

type relationProbe struct {
	shadowsFirst *regexp.Regexp
	mu           sync.Mutex
	statements   []*probedStatement
}

func newRelationProbe() *relationProbe {
	return &relationProbe{shadowsFirst: regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*with\s+(?:recursive\s+)?(?:` +
		strings.Join(asof.ShadowedTables(), "|") + `)\s+as\s+not\s+materialized\s+\(`)}
}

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

func (p *relationProbe) recorded() []probedStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return probedCopies(p.statements)
}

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

var statementStart = regexp.MustCompile(`(?s)^(?:\s|--[^\n]*|/\*.*?\*/)*([A-Za-z]+|\()`)

func planned(sql string) bool {
	match := statementStart.FindStringSubmatch(sql)
	return match != nil && slices.Contains([]string{"select", "with", "values", "table", "("}, strings.ToLower(match[1])) &&
		!settingSelect.MatchString(sql)
}

var settingSelect = regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*select\s+set_config\s*\(`)
