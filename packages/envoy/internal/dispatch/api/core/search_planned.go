package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchGenericPlans = `set local plan_cache_mode = force_generic_plan`

// plannedRead is a statement of a search at a past time that its connection has parsed and planned
// before its last arguments are known. It is the connection's unnamed statement, so it leaves none
// prepared, and the next text the connection parses, or its next simple query, ends it.
type plannedRead struct {
	conn        *pgx.Conn
	description *pgconn.StatementDescription
}

// planAhead has the connection of tx plan a statement without the arguments whose numbers open
// names. Every other argument stands in the text as a constant, so the plan is the one that a
// statement with all its arguments gets. The statement runs once with the open arguments null: that
// is what makes PostgreSQL plan it, and with them null it must read next to nothing.
func planAhead(ctx context.Context, tx pgx.Tx, statement string, arguments []any, open ...int) (*plannedRead, error) {
	text, err := withConstants(statement, arguments, open)
	if err != nil {
		return nil, err
	}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		if text, err = asof.Bind(text, cut); err != nil {
			return nil, err
		}
	}
	bare, ok := tx.(interface{ Unwrapped() pgx.Tx })
	if !ok {
		return nil, fmt.Errorf("plan a statement ahead on a %T", tx)
	}
	planned := &plannedRead{conn: bare.Unwrapped().Conn()}
	if _, err := planned.conn.Exec(ctx, searchGenericPlans); err != nil {
		return nil, err
	}
	if planned.description, err = planned.conn.PgConn().Prepare(ctx, "", text, nil); err != nil {
		return nil, err
	}
	rows, err := planned.run(ctx, make([]any, len(open))...)
	if err != nil {
		return nil, err
	}
	rows.Close()
	return planned, rows.Err()
}

func (p *plannedRead) run(ctx context.Context, open ...any) (pgx.Rows, error) {
	var builder pgx.ExtendedQueryBuilder
	if err := builder.Build(p.conn.TypeMap(), p.description, open); err != nil {
		return nil, err
	}
	reader := p.conn.PgConn().ExecPrepared(ctx, "", builder.ParamValues, builder.ParamFormats, builder.ResultFormats)
	return pgx.RowsFromResultReader(p.conn.TypeMap(), reader), nil
}

func (p *plannedRead) runWithin(ctx context.Context, bound time.Duration, open ...any) (pgx.Rows, error) {
	if _, err := p.conn.Exec(ctx, `select set_config('statement_timeout', $1, true)`,
		strconv.FormatInt(store.StatementTimeout(bound).Milliseconds(), 10)); err != nil {
		return nil, err
	}
	return p.run(ctx, open...)
}

var searchParamNumbers = regexp.MustCompile(`\$([0-9]+)`)

func withConstants(statement string, arguments []any, open []int) (string, error) {
	constants := make([]string, len(arguments))
	for at, argument := range arguments {
		if place := slices.Index(open, at+1); place >= 0 {
			constants[at] = searchParam(place + 1)
			continue
		}
		constant, err := sqlConstant(argument)
		if err != nil {
			return "", err
		}
		constants[at] = constant
	}
	return searchParamNumbers.ReplaceAllStringFunc(statement, func(param string) string {
		number, _ := strconv.Atoi(param[1:])
		return constants[number-1]
	}), nil
}

func sqlConstant(argument any) (string, error) {
	switch value := argument.(type) {
	case nil:
		return "null", nil
	case string:
		return sqlQuoted(value)
	case []byte:
		return sqlQuoted(string(value))
	case json.RawMessage:
		return sqlQuoted(string(value))
	case bool:
		return strconv.FormatBool(value), nil
	case int:
		return "(" + strconv.Itoa(value) + ")", nil
	case float64:
		return "(" + strconv.FormatFloat(value, 'g', -1, 64) + ")", nil
	case time.Time:
		return sqlQuoted(value.UTC().Format(time.RFC3339Nano))
	case *time.Time:
		if value == nil {
			return "null", nil
		}
		return sqlConstant(*value)
	case []string:
		quoted := make([]string, len(value))
		for at, one := range value {
			element, err := sqlQuoted(one)
			if err != nil {
				return "", err
			}
			quoted[at] = element
		}
		return "array[" + strings.Join(quoted, ", ") + "]::text[]", nil
	}
	return "", fmt.Errorf("a statement planned ahead holds a %T", argument)
}

func sqlQuoted(value string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("a constant of a statement holds a zero byte")
	}
	return "'" + strings.ReplaceAll(value, "'", "''") + "'", nil
}
