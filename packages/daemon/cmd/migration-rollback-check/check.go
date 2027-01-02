//go:build cgo

package main

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type sqlTruth int

const (
	truthUnknown sqlTruth = iota
	truthFalse
	truthTrue
)

func truthOf(b bool) sqlTruth {
	if b {
		return truthTrue
	}
	return truthFalse
}

func and(args ...sqlTruth) sqlTruth {
	result := truthTrue
	for _, arg := range args {
		if arg == truthFalse {
			return truthFalse
		}
		if arg == truthUnknown {
			result = truthUnknown
		}
	}
	return result
}

func or(args ...sqlTruth) sqlTruth {
	result := truthFalse
	for _, arg := range args {
		if arg == truthTrue {
			return truthTrue
		}
		if arg == truthUnknown {
			result = truthUnknown
		}
	}
	return result
}

type sqlValue struct {
	family string
	null   bool
	number *big.Rat
	text   string
	shown  string
	column bool
}

func (v sqlValue) String() string {
	if v.null {
		return "NULL"
	}
	return v.shown
}

type undecided string

func (u undecided) Error() string { return string(u) }

type outcomes uint8

const (
	canTrue outcomes = 1 << iota
	canFalse
	canNull
	canFail
	canAny = canTrue | canFalse | canNull | canFail
)

func outcomeOf(t sqlTruth) outcomes {
	switch t {
	case truthTrue:
		return canTrue
	case truthFalse:
		return canFalse
	}
	return canNull
}

func combine(a, b outcomes, op func(x, y outcomes) outcomes) outcomes {
	var result outcomes
	for x := canTrue; x <= canFail; x <<= 1 {
		for y := canTrue; y <= canFail; y <<= 1 {
			if a&x != 0 && b&y != 0 {
				result |= op(x, y)
			}
		}
	}
	return result
}

func andOutcome(x, y outcomes) outcomes {
	switch {
	case x|y == canFail|canFalse:
		return canFail | canFalse
	case x == canFail || y == canFail:
		return canFail
	case x == canFalse || y == canFalse:
		return canFalse
	case x == canNull || y == canNull:
		return canNull
	}
	return canTrue
}

func orOutcome(x, y outcomes) outcomes {
	switch {
	case x|y == canFail|canTrue:
		return canFail | canTrue
	case x == canFail || y == canFail:
		return canFail
	case x == canTrue || y == canTrue:
		return canTrue
	case x == canNull || y == canNull:
		return canNull
	}
	return canFalse
}

func (o outcomes) not() outcomes {
	result := o & (canNull | canFail)
	if o&canTrue != 0 {
		result |= canFalse
	}
	if o&canFalse != 0 {
		result |= canTrue
	}
	return result
}

var integerBounds = map[string][2]int64{
	"int2": {-1 << 15, 1<<15 - 1},
	"int4": {-1 << 31, 1<<31 - 1},
	"int8": {-1 << 63, 1<<63 - 1},
}

func checkOnAddedColumn(c column, def *pgquery.ColumnDef, defaultExpr, expr *pgquery.Node) (problem string, falseForDefault, undecided bool) {
	if expr == nil {
		return "whose expression the rollback check cannot read", false, false
	}
	if other := otherColumnRead(c, expr); other != "" {
		return "that reads " + other, false, false
	}
	value, err := effectiveDefault(def, defaultExpr)
	if err == nil {
		var results outcomes
		results, err = addedColumnCheck{column: c, defaultValue: value}.possible(expr)
		switch {
		case results&(canTrue|canNull) == 0:
			return "that is false for its default " + value.String(), true, false
		case results&^(canTrue|canNull) == 0:
			return "", false, false
		case err == nil:
			err = errors.New("it can fail")
		}
	}
	return "whose result for its default the rollback check cannot decide: " + err.Error(), false, true
}

func otherColumnRead(c column, expr *pgquery.Node) string {
	var other string
	walkSQL(expr.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		ref, ok := message.(*pgquery.ColumnRef)
		if !ok || other != "" || refersTo(ref, c) {
			return
		}
		var names []string
		for _, field := range ref.GetFields() {
			if field.GetAStar() != nil {
				names = append(names, "*")
			} else {
				names = append(names, field.GetString_().GetSval())
			}
		}
		other = strings.Join(names, ".")
		if len(names) == 1 {
			other = column{relation: c.relation, name: names[0]}.String()
		}
	})
	return other
}

func refersTo(ref *pgquery.ColumnRef, c column) bool {
	var names []string
	for _, field := range ref.GetFields() {
		name := field.GetString_()
		if name == nil {
			return false
		}
		names = append(names, name.GetSval())
	}
	switch len(names) {
	case 1:
		return names[0] == c.name
	case 2:
		return names[0] == c.table && names[1] == c.name
	case 3:
		return names[0] == c.schema && names[1] == c.table && names[2] == c.name
	}
	return false
}

func effectiveDefault(def *pgquery.ColumnDef, expr *pgquery.Node) (sqlValue, error) {
	family, bounds, err := columnFamily(def)
	if err != nil {
		return sqlValue{}, err
	}
	if expr == nil {
		return sqlValue{family: family, null: true}, nil
	}
	literal := expr.GetAConst()
	if literal == nil {
		return sqlValue{}, undecided("its default is not a literal")
	}
	value, err := literalValue(literal)
	if err != nil {
		return sqlValue{}, err
	}
	switch {
	case value.null:
		return sqlValue{family: family, null: true}, nil
	case value.family != family:
		return sqlValue{}, undecided(fmt.Sprintf("its default %s is not a %s", value, family))
	case bounds != nil && (value.number.Num().Cmp(big.NewInt(bounds[0])) < 0 || value.number.Num().Cmp(big.NewInt(bounds[1])) > 0):
		return sqlValue{}, undecided(fmt.Sprintf("its default %s is out of the column's range", value))
	}
	return value, nil
}

func columnFamily(def *pgquery.ColumnDef) (string, *[2]int64, error) {
	typ := def.GetTypeName()
	names := typ.GetNames()
	unsupported := undecided("the column's type is not smallint, integer, bigint or text")
	if typ == nil || len(names) == 0 || len(names) > 2 || typ.GetSetof() || typ.GetPctType() ||
		len(typ.GetArrayBounds()) != 0 || len(typ.GetTypmods()) != 0 {
		return "", nil, unsupported
	}
	if len(names) == 2 && names[0].GetString_().GetSval() != "pg_catalog" {
		return "", nil, unsupported
	}
	name := names[len(names)-1].GetString_().GetSval()
	if bounds, ok := integerBounds[name]; ok {
		return "number", &bounds, nil
	}
	if name != "text" {
		return "", nil, unsupported
	}
	if def.GetCollClause() != nil {
		return "", nil, undecided("the column has a COLLATE clause")
	}
	return "text", nil, nil
}

func literalValue(literal *pgquery.A_Const) (sqlValue, error) {
	if literal.GetIsnull() {
		return sqlValue{null: true}, nil
	}
	switch val := literal.GetVal().(type) {
	case *pgquery.A_Const_Ival:
		number := val.Ival.GetIval()
		return sqlValue{family: "number", number: big.NewRat(int64(number), 1), shown: strconv.FormatInt(int64(number), 10)}, nil
	case *pgquery.A_Const_Fval:
		text := val.Fval.GetFval()
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return sqlValue{}, undecided("it has the number " + text + ", which is not a decimal integer within bigint")
		}
		return sqlValue{family: "number", number: big.NewRat(number, 1), shown: text}, nil
	case *pgquery.A_Const_Sval:
		text := val.Sval.GetSval()
		if strings.Contains(text, `\`) {
			return sqlValue{}, undecided("it has a text literal with a backslash, which standard_conforming_strings reads")
		}
		return sqlValue{family: "text", text: text, shown: "'" + strings.ReplaceAll(text, "'", "''") + "'"}, nil
	}
	return sqlValue{}, undecided("it has a literal that is not a number, text or NULL")
}

type addedColumnCheck struct {
	column       column
	defaultValue sqlValue
}

func (e addedColumnCheck) possible(node *pgquery.Node) (outcomes, error) {
	if expr := node.GetBoolExpr(); expr != nil && len(expr.GetArgs()) > 0 {
		var results outcomes
		var reason error
		for i, arg := range expr.GetArgs() {
			part, err := e.possible(arg)
			if reason == nil {
				reason = err
			}
			switch {
			case i == 0:
				results = part
			case expr.GetBoolop() == pgquery.BoolExprType_AND_EXPR:
				results = combine(results, part, andOutcome)
			case expr.GetBoolop() == pgquery.BoolExprType_OR_EXPR:
				results = combine(results, part, orOutcome)
			}
		}
		switch expr.GetBoolop() {
		case pgquery.BoolExprType_AND_EXPR, pgquery.BoolExprType_OR_EXPR:
			return results, reason
		case pgquery.BoolExprType_NOT_EXPR:
			if len(expr.GetArgs()) == 1 {
				return results.not(), reason
			}
		}
	}
	if expr := node.GetAExpr(); expr != nil && len(expr.GetName()) == 1 && expr.GetLexpr() != nil && len(expr.GetRexpr().GetList().GetItems()) == 2 &&
		(expr.GetKind() == pgquery.A_Expr_Kind_AEXPR_BETWEEN || expr.GetKind() == pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN) {
		left, err := e.value(expr.GetLexpr())
		if err != nil {
			return canAny, err
		}
		bounds := expr.GetRexpr().GetList().GetItems()
		parts := [2]outcomes{canAny, canAny}
		var reason error
		for i, operator := range []string{">=", "<="} {
			value, err := e.value(bounds[i])
			if err == nil {
				var truth sqlTruth
				if truth, err = compare(left, operator, value); err == nil {
					parts[i] = outcomeOf(truth)
				}
			}
			if reason == nil {
				reason = err
			}
		}
		results := combine(parts[0], parts[1], andOutcome)
		if expr.GetKind() == pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN {
			results = results.not()
		}
		return results, reason
	}
	truth, err := e.truth(node)
	if err != nil {
		return canAny, err
	}
	return outcomeOf(truth), nil
}

func (e addedColumnCheck) truth(node *pgquery.Node) (sqlTruth, error) {
	switch {
	case node.GetNullTest() != nil:
		test := node.GetNullTest()
		value, err := e.value(test.GetArg())
		if err != nil {
			return truthUnknown, err
		}
		switch test.GetNulltesttype() {
		case pgquery.NullTestType_IS_NULL:
			return truthOf(value.null), nil
		case pgquery.NullTestType_IS_NOT_NULL:
			return truthOf(!value.null), nil
		}
	case node.GetAExpr() != nil:
		return e.aExpr(node.GetAExpr())
	}
	return truthUnknown, describe(node)
}

func (e addedColumnCheck) aExpr(expr *pgquery.A_Expr) (sqlTruth, error) {
	unknownOperator := undecided("it has an operator the rollback check does not evaluate")
	names := expr.GetName()
	if len(names) != 1 || expr.GetLexpr() == nil || expr.GetRexpr() == nil {
		return truthUnknown, unknownOperator
	}
	operator := names[0].GetString_().GetSval()
	left, err := e.value(expr.GetLexpr())
	if err != nil {
		return truthUnknown, err
	}
	list := expr.GetRexpr().GetList()
	var right []sqlValue
	for _, item := range list.GetItems() {
		value, err := e.value(item)
		if err != nil {
			return truthUnknown, err
		}
		right = append(right, value)
	}
	switch kind := expr.GetKind(); {
	case kind == pgquery.A_Expr_Kind_AEXPR_OP && list == nil:
		value, err := e.value(expr.GetRexpr())
		if err != nil {
			return truthUnknown, err
		}
		if operator == "=" && (left.family == "" || value.family == "") {
			return truthUnknown, undecided("it compares with = NULL, which transform_null_equals can rewrite as IS NULL")
		}
		return compare(left, operator, value)
	case kind == pgquery.A_Expr_Kind_AEXPR_IN && (operator == "=" || operator == "<>") && len(right) > 0:
		var parts []sqlTruth
		for _, value := range right {
			part, err := compare(left, operator, value)
			if err != nil {
				return truthUnknown, err
			}
			parts = append(parts, part)
		}
		if operator == "<>" {
			return and(parts...), nil
		}
		return or(parts...), nil
	}
	return truthUnknown, unknownOperator
}

func (e addedColumnCheck) value(node *pgquery.Node) (sqlValue, error) {
	if ref := node.GetColumnRef(); ref != nil && refersTo(ref, e.column) {
		value := e.defaultValue
		value.column = true
		return value, nil
	}
	if literal := node.GetAConst(); literal != nil {
		return literalValue(literal)
	}
	return sqlValue{}, describe(node)
}

func compare(left sqlValue, operator string, right sqlValue) (sqlTruth, error) {
	if !slices.Contains([]string{"=", "<>", "<", "<=", ">", ">="}, operator) {
		return truthUnknown, undecided("it has the operator " + operator)
	}
	if !left.column && !right.column {
		return truthUnknown, undecided("it compares two literals, which PostgreSQL types from the operators it can find")
	}
	if left.family != "" && right.family != "" && left.family != right.family {
		return truthUnknown, undecided(fmt.Sprintf("it compares a %s with a %s", left.family, right.family))
	}
	text := left.family == "text" || right.family == "text"
	if text && operator != "=" && operator != "<>" {
		return truthUnknown, undecided("it orders text, which depends on the collation")
	}
	if left.null || right.null {
		return truthUnknown, nil
	}
	var order int
	if text {
		order = strings.Compare(left.text, right.text)
	} else {
		order = left.number.Cmp(right.number)
	}
	var result bool
	switch operator {
	case "=":
		result = order == 0
	case "<>":
		result = order != 0
	case "<":
		result = order < 0
	case "<=":
		result = order <= 0
	case ">":
		result = order > 0
	case ">=":
		result = order >= 0
	}
	return truthOf(result), nil
}

func describe(node *pgquery.Node) error {
	switch {
	case node.GetFuncCall() != nil:
		var names []string
		for _, name := range node.GetFuncCall().GetFuncname() {
			names = append(names, name.GetString_().GetSval())
		}
		return undecided("it calls " + strings.Join(names, "."))
	case node.GetTypeCast() != nil:
		return undecided("it has a type cast")
	}
	return undecided("it has an expression the rollback check does not evaluate")
}
