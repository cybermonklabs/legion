package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	refsMeasureViewer     = "viewer"
	refsMeasureSight      = "sight"
	refsMeasureStatus     = "status"
	refsMeasureBegin      = "begin"
	refsMeasureSettings   = "closure settings"
	refsMeasureBudget     = "closure budget"
	refsMeasureLinksOut   = "links out"
	refsMeasureLinksIn    = "links in"
	refsMeasureLoader     = "loader"
	refsMeasureRollback   = "rollback"
	refsMeasureMemberLoad = "member load"
	refsMeasureOther      = "other"
)

type refsMeasureRecorder struct {
	mu     sync.Mutex
	traced []refsMeasureTraced
}

type refsMeasureTraced struct {
	sql        string
	start, end time.Time
	rows       int64
	err        error
}

type refsMeasureTraceKey struct{}

type refsMeasureTraceStart struct {
	sql string
	at  time.Time
}

func (r *refsMeasureRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, refsMeasureTraceKey{}, refsMeasureTraceStart{sql: data.SQL, at: time.Now()})
}

func (r *refsMeasureRecorder) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	ended := time.Now()
	started, ok := ctx.Value(refsMeasureTraceKey{}).(refsMeasureTraceStart)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.traced = append(r.traced, refsMeasureTraced{
		sql: started.sql, start: started.at, end: ended, rows: data.CommandTag.RowsAffected(), err: data.Err,
	})
}

func (r *refsMeasureRecorder) take() []refsMeasureTraced {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.traced
	r.traced = nil
	return taken
}

type refsMeasureStatement struct {
	Stage   string  `json:"stage"`
	Part    string  `json:"part"`
	ID      string  `json:"id"`
	Variant string  `json:"variant,omitempty"`
	MS      float64 `json:"ms"`
	Rows    int64   `json:"rows"`
	Error   string  `json:"error,omitempty"`

	sql        string
	start, end time.Time
}

func refsMeasureStatementID(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return fmt.Sprintf("%x", sum[:6])
}

func refsMeasureStatementsOf(stage string, traced []refsMeasureTraced, variants *refsMeasureVariants) []refsMeasureStatement {
	slices.SortStableFunc(traced, func(a, b refsMeasureTraced) int { return a.start.Compare(b.start) })
	statements := make([]refsMeasureStatement, 0, len(traced))
	closureReads := 0
	for _, sent := range traced {
		statement := refsMeasureStatement{
			Stage: stage, ID: refsMeasureStatementID(sent.sql), Variant: variants.nameOf(sent.sql),
			MS: refsMeasureSpan(sent.start, sent.end), Rows: sent.rows, sql: sent.sql, start: sent.start, end: sent.end,
		}
		if sent.err != nil {
			statement.Error = sent.err.Error()
		}
		body, tagged := strings.CutPrefix(sent.sql, refs.ClosureTag)
		switch {
		case sent.sql == access.VisibleProjectsSQL:
			statement.Part = refsMeasureViewer
		case sent.sql == sightIssueStatement:
			statement.Part = refsMeasureSight
		case sent.sql == issueStatusRead:
			statement.Part = refsMeasureStatus
		case sent.sql == closureSettings:
			statement.Part = refsMeasureSettings
		case tagged && strings.HasPrefix(body, "select set_config('statement_timeout'"):
			statement.Part = refsMeasureBudget
		case tagged:
			closureReads++
			switch closureReads {
			case 1:
				statement.Part = refsMeasureLinksOut
			case 2:
				statement.Part = refsMeasureLinksIn
			default:
				statement.Part = refsMeasureLoader
			}
		case sent.sql == artifactsByRefKeyQuery || sent.sql == latestArtifactsByRefKeyQuery:
			statement.Part = refsMeasureMemberLoad
		case strings.HasPrefix(sent.sql, "begin"):
			statement.Part = refsMeasureBegin
		case sent.sql == "rollback":
			statement.Part = refsMeasureRollback
		default:
			statement.Part = refsMeasureOther
		}
		statements = append(statements, statement)
	}
	return statements
}

type refsMeasureParts struct {
	Viewer            float64 `json:"viewer_ms"`
	Sight             float64 `json:"sight_ms"`
	Status            float64 `json:"status_ms"`
	Closure           float64 `json:"closure_ms"`
	ClosureStatements float64 `json:"closure_statements_ms"`
	ClosureGo         float64 `json:"closure_go_ms"`
	ClosureTail       float64 `json:"closure_tail_ms"`
	Budget            float64 `json:"budget_ms"`
	LinksOut          float64 `json:"links_out_ms"`
	LinksIn           float64 `json:"links_in_ms"`
	Loaders           float64 `json:"loaders_ms"`
	LoaderStatements  int     `json:"loader_statements"`
	MemberLoad        float64 `json:"member_load_ms"`
	MembersGo         float64 `json:"members_go_ms"`
	Other             float64 `json:"other_ms"`
	WithoutLinks      float64 `json:"without_links_ms"`
}

func refsMeasureInClosure(part string) bool {
	switch part {
	case refsMeasureBegin, refsMeasureSettings, refsMeasureBudget, refsMeasureLinksOut, refsMeasureLinksIn, refsMeasureLoader, refsMeasureRollback:
		return true
	}
	return false
}

func refsMeasurePartsOf(statements []refsMeasureStatement, membersMS float64) refsMeasureParts {
	var parts refsMeasureParts
	var begin, rollback, lastRead *refsMeasureStatement
	for index := range statements {
		statement := &statements[index]
		switch statement.Part {
		case refsMeasureViewer:
			parts.Viewer += statement.MS
		case refsMeasureSight:
			parts.Sight += statement.MS
		case refsMeasureStatus:
			parts.Status += statement.MS
		case refsMeasureBudget:
			parts.Budget += statement.MS
		case refsMeasureLinksOut:
			parts.LinksOut += statement.MS
			lastRead = statement
		case refsMeasureLinksIn:
			parts.LinksIn += statement.MS
			lastRead = statement
		case refsMeasureLoader:
			parts.Loaders += statement.MS
			parts.LoaderStatements++
			lastRead = statement
		case refsMeasureMemberLoad:
			parts.MemberLoad += statement.MS
		case refsMeasureOther:
			parts.Other += statement.MS
		case refsMeasureBegin:
			if begin == nil {
				begin = statement
			}
		case refsMeasureRollback:
			rollback = statement
		}
		if refsMeasureInClosure(statement.Part) {
			parts.ClosureStatements += statement.MS
		}
	}
	if begin == nil || rollback == nil {
		return parts
	}
	parts.Closure = refsMeasureSpan(begin.start, rollback.end)
	parts.ClosureGo = parts.Closure - parts.ClosureStatements
	if lastRead != nil {
		parts.ClosureTail = refsMeasureSpan(lastRead.end, rollback.start)
	}
	parts.MembersGo = membersMS - parts.Status - parts.Closure - parts.MemberLoad
	return parts
}

func refsMeasureSpan(from, to time.Time) float64 {
	if from.IsZero() || to.IsZero() {
		return 0
	}
	return float64(to.Sub(from)) / float64(time.Millisecond)
}

type refsMeasureVariant struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

type refsMeasureVariants struct {
	mu          sync.Mutex
	list        []refsMeasureVariant
	listForm    bool
	fired       map[string]int
	ever        map[string]int
	unrewritten map[string]int
}

func newRefsMeasureVariants(list []refsMeasureVariant, listForm bool) (*refsMeasureVariants, error) {
	if len(list) == 0 && !listForm {
		return nil, nil
	}
	variants := &refsMeasureVariants{listForm: listForm, fired: map[string]int{}, ever: map[string]int{}, unrewritten: map[string]int{}}
	for _, variant := range list {
		variant.From = strings.TrimPrefix(variant.From, refs.ClosureTag)
		variant.To = strings.TrimPrefix(variant.To, refs.ClosureTag)
		switch {
		case variant.Name == "" || variant.From == "" || variant.To == "":
			return nil, fmt.Errorf("variant %q needs a name, the text it replaces (from) and the text it sends (to)", variant.Name)
		case variant.Name == refsMeasureListFormAsks || variant.Name == refsMeasureListFormMessages:
			return nil, fmt.Errorf("variant %q takes the name of the list-form emulation", variant.Name)
		case variant.From == variant.To:
			return nil, fmt.Errorf("variant %q sends the text it replaces", variant.Name)
		case slices.ContainsFunc(variants.list, func(other refsMeasureVariant) bool {
			return other.Name == variant.Name || other.From == variant.From || other.To == variant.To
		}):
			return nil, fmt.Errorf("variant %q repeats another variant's name or text", variant.Name)
		}
		variants.list = append(variants.list, variant)
	}
	return variants, nil
}

func (v *refsMeasureVariants) sql(sql string) string {
	if v == nil {
		return sql
	}
	body, tagged := strings.CutPrefix(sql, refs.ClosureTag)
	sent, name := body, ""
	for _, variant := range v.list {
		if body == variant.From {
			sent, name = variant.To, variant.Name
			break
		}
	}
	if v.listForm {
		formed, loader, rewritten := refsMeasureListFormOf(body)
		switch {
		case name == "" && rewritten:
			sent, name = formed, loader
		case loader != "":
			v.mu.Lock()
			v.unrewritten[loader]++
			v.mu.Unlock()
		}
	}
	if name == "" {
		return sql
	}
	v.mu.Lock()
	v.fired[name]++
	v.ever[name]++
	v.mu.Unlock()
	if tagged {
		return refs.ClosureTag + sent
	}
	return sent
}

func (v *refsMeasureVariants) nameOf(sql string) string {
	if v == nil {
		return ""
	}
	body := strings.TrimPrefix(sql, refs.ClosureTag)
	for _, variant := range v.list {
		if body == variant.To {
			return variant.Name
		}
	}
	if v.listForm {
		return refsMeasureListFormName(body)
	}
	return ""
}

func (v *refsMeasureVariants) take() (fired, unrewritten map[string]int) {
	if v == nil {
		return nil, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	fired, unrewritten = v.fired, v.unrewritten
	v.fired, v.unrewritten = map[string]int{}, map[string]int{}
	return fired, unrewritten
}

func (v *refsMeasureVariants) unfired() []string {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var names []string
	for _, variant := range v.list {
		if v.ever[variant.Name] == 0 {
			names = append(names, variant.Name)
		}
	}
	return names
}

func refsMeasureRewriting(rewrite func(string) string) store.Decorator {
	return func(conn store.Conn) store.Conn {
		return refsMeasureRewriteConn{Conn: conn, rewrite: rewrite}
	}
}

type refsMeasureRewriteConn struct {
	store.Conn
	rewrite func(string) string
}

func (c refsMeasureRewriteConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.Conn.Query(ctx, c.rewrite(sql), args...)
}

func (c refsMeasureRewriteConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return c.Conn.QueryRow(ctx, c.rewrite(sql), args...)
}

func (c refsMeasureRewriteConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.Conn.Exec(ctx, c.rewrite(sql), args...)
}

func (c refsMeasureRewriteConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return refsMeasureRewriteTx{Tx: tx, rewrite: c.rewrite}, nil
}

type refsMeasureRewriteTx struct {
	pgx.Tx
	rewrite func(string) string
}

func (tx refsMeasureRewriteTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.Tx.Query(ctx, tx.rewrite(sql), args...)
}

func (tx refsMeasureRewriteTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return tx.Tx.QueryRow(ctx, tx.rewrite(sql), args...)
}

func (tx refsMeasureRewriteTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return tx.Tx.Exec(ctx, tx.rewrite(sql), args...)
}
