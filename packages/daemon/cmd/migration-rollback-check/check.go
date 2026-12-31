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

// A previous daemon that does not know an added column leaves it out of its inserts and never
// sets it in its updates, so each row it inserts holds the column's default, or NULL where the
// column has none. A CHECK that reads only that column then accepts those rows exactly when it is
// true or unknown (SQL NULL) for that value. checkOnAddedColumn decides this from the migration's
// text, or says why it cannot. An AND whose part is false for the default is false for it, also
// where the text cannot decide another part, since PostgreSQL then finds it false or fails; either
// way it rejects the row. classifyMigration refuses, with no finding, a later change of the default
// of a column that the candidate adds with a CHECK.
//
// The text decides it only where PostgreSQL compares the column with a literal by a pg_catalog
// operator for exactly the operand types: a smallint, integer or bigint column with an integer
// literal, which PostgreSQL types as integer or bigint, and a text column with a text literal, which
// takes the column's type. Each such pair has an exact operator in pg_catalog, and PostgreSQL
// searches pg_catalog first unless the search path names it later, so no operator defined elsewhere
// for the same types is chosen instead. A number literal that PostgreSQL types as numeric is
// undecided, since an operator defined elsewhere for exactly that pair would be chosen before
// pg_catalog's, which needs a cast; so is a comparison of two literals, two text literals having no
// type until PostgreSQL chooses one from the operators it can find. The column's type must be
// PostgreSQL's own: classifyMigration refuses a CHECK whose unqualified type name a relation or type
// of the migration could take, and a CHECK after a refused statement that a record accepts refuses on
// its own, with the finding of the statement that adds it, unless the evaluator decides it is false,
// which no record can accept. A statement that changes the search path or writes a system catalog
// refuses with no finding a record can list. What remains is the search path a migration's session
// starts with, and what a record's audit shows of a statement the check cannot read, such as a DO
// block.
// Two settings can change how PostgreSQL reads a CHECK's text, and the parts they change are
// undecided here: an = with a NULL operand, which transform_null_equals rewrites as IS NULL, and a
// text literal with a backslash, which standard_conforming_strings reads. With that setting off, a
// U&'' literal fails the migration itself, so it cannot reach a previous daemon's writes.

type sqlTruth int

const (
	truthUnknown sqlTruth = iota
	truthFalse
	truthTrue
)

func (t sqlTruth) not() sqlTruth {
	switch t {
	case truthTrue:
		return truthFalse
	case truthFalse:
		return truthTrue
	}
	return truthUnknown
}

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

// sqlValue is a number or text value, or NULL. A NULL literal has no family; the added column's
// value has the column's family when it is NULL too.
type sqlValue struct {
	family string // "number", "text", or "" for a NULL literal
	null   bool
	number *big.Rat
	text   string
	shown  string
	column bool // the added column's value, where a literal is not
}

func (v sqlValue) String() string {
	if v.null {
		return "NULL"
	}
	return v.shown
}

// undecided is why the migration's text cannot decide a CHECK.
type undecided string

func (u undecided) Error() string { return string(u) }

// falseOrFails is why the text cannot decide a part of an AND whose other part is false for the
// default. PostgreSQL then finds the AND false, or fails while it evaluates the undecided part, and
// either way rejects the row, so the AND is false here too. A NOT or an OR of it is undecided.
type falseOrFails struct{ reason error }

func (f falseOrFails) Error() string { return f.reason.Error() }

// andParts is the AND of parts, each a truth and the error that evaluating it gave. A part that
// errs makes the AND undecided, unless another part is false, which makes it false or failing.
func andParts(truths []sqlTruth, errs []error) (sqlTruth, error) {
	var reason error
	isFalse := false
	for i, err := range errs {
		var part falseOrFails
		switch {
		case errors.As(err, &part):
			isFalse = true
			err = part.reason
		case err == nil:
			isFalse = isFalse || truths[i] == truthFalse
			continue
		}
		if reason == nil {
			reason = err
		}
	}
	switch {
	case reason == nil:
		return and(truths...), nil
	case isFalse:
		return truthFalse, falseOrFails{reason: reason}
	}
	return truthUnknown, reason
}

// decided is err where a NOT or an OR applies to the part that gave it: a false or failing part of
// an AND is undecided there, since NOT makes false true and OR reads its other parts.
func decided(err error) error {
	var part falseOrFails
	if errors.As(err, &part) {
		return part.reason
	}
	return err
}

var integerBounds = map[string][2]int64{
	"int2": {-1 << 15, 1<<15 - 1},
	"int4": {-1 << 31, 1<<31 - 1},
	"int8": {-1 << 63, 1<<63 - 1},
}

// checkOnAddedColumn returns why the CHECK expression on the added column c can reject a row that
// the previous daemon inserts, or "" when it cannot. falseForDefault says the CHECK evaluator decides,
// with PostgreSQL's built-in types and operators, that the CHECK is false for the column's default,
// also where an AND joins a false part with a part it cannot decide; undecided says the evaluator
// cannot decide it. Neither is set where the reason is what the CHECK's text shows it reads.
func checkOnAddedColumn(c column, def *pgquery.ColumnDef, defaultExpr, expr *pgquery.Node) (problem string, falseForDefault, undecided bool) {
	if expr == nil {
		return "whose expression the rollback check cannot read", false, false
	}
	if other := otherColumnRead(c, expr); other != "" {
		return "that reads " + other, false, false
	}
	value, err := effectiveDefault(def, defaultExpr)
	if err == nil {
		var truth sqlTruth
		truth, err = addedColumnCheck{column: c, defaultValue: value}.truth(expr)
		if truth == truthFalse && (err == nil || errors.As(err, new(falseOrFails))) {
			return "that is false for its default " + value.String(), true, false
		}
		if err == nil {
			return "", false, false
		}
	}
	return "whose result for its default the rollback check cannot decide: " + err.Error(), false, true
}

// otherColumnRead names a column, other than c, that expr reads.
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

// effectiveDefault is the value that PostgreSQL gives the added column in a row whose insert
// leaves it out: its literal default cast to the column's type, or NULL where it has no default.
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

// columnFamily is "number", with the type's bounds, for smallint, integer and bigint, and "text"
// for text without a COLLATE clause. Other types are undecided: the cast of a default to them, or
// their comparisons, are not decided here.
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
		// PostgreSQL types a decimal integer literal too large for integer as bigint where it fits,
		// and a number with a fraction or an exponent, or too large for bigint, as numeric. Any
		// number but a decimal integer within bigint is undecided, a base prefix or underscores too.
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

// addedColumnCheck evaluates a CHECK on the added column, whose effective default is defaultValue.
type addedColumnCheck struct {
	column       column
	defaultValue sqlValue
}

// truth evaluates a CHECK expression with PostgreSQL's three-valued logic. It decides comparisons,
// IN, BETWEEN, IS [NOT] NULL, AND, OR and NOT over the column and literals, and nothing else. An
// AND, a NOT IN or a BETWEEN with a false part is false, with a falseOrFails error, where another
// part is undecided.
func (e addedColumnCheck) truth(node *pgquery.Node) (sqlTruth, error) {
	switch {
	case node.GetBoolExpr() != nil:
		expr := node.GetBoolExpr()
		var truths []sqlTruth
		var errs []error
		for _, arg := range expr.GetArgs() {
			truth, err := e.truth(arg)
			truths = append(truths, truth)
			errs = append(errs, err)
		}
		if expr.GetBoolop() == pgquery.BoolExprType_AND_EXPR {
			return andParts(truths, errs)
		}
		for _, err := range errs {
			if err != nil {
				return truthUnknown, decided(err)
			}
		}
		switch expr.GetBoolop() {
		case pgquery.BoolExprType_OR_EXPR:
			return or(truths...), nil
		case pgquery.BoolExprType_NOT_EXPR:
			if len(truths) == 1 {
				return truths[0].not(), nil
			}
		}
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
	var rightErrs []error
	var listErr error
	for _, item := range list.GetItems() {
		value, err := e.value(item)
		right = append(right, value)
		rightErrs = append(rightErrs, err)
		if listErr == nil {
			listErr = err
		}
	}
	// part compares the column with the i-th listed value, or gives the error of reading it.
	part := func(operator string, i int) (sqlTruth, error) {
		if rightErrs[i] != nil {
			return truthUnknown, rightErrs[i]
		}
		return compare(left, operator, right[i])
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
		truths := make([]sqlTruth, len(right))
		errs := make([]error, len(right))
		for i := range right {
			truths[i], errs[i] = part(operator, i)
		}
		// NOT IN is an AND of <> parts, and IN an OR of = parts.
		if operator == "<>" {
			return andParts(truths, errs)
		}
		for _, err := range errs {
			if err != nil {
				return truthUnknown, err
			}
		}
		return or(truths...), nil
	case (kind == pgquery.A_Expr_Kind_AEXPR_BETWEEN || kind == pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN) && len(right) == 2:
		low, lowErr := part(">=", 0)
		high, highErr := part("<=", 1)
		truth, err := andParts([]sqlTruth{low, high}, []error{lowErr, highErr})
		if kind == pgquery.A_Expr_Kind_AEXPR_NOT_BETWEEN {
			if err != nil {
				return truthUnknown, decided(err)
			}
			return truth.not(), nil
		}
		return truth, err
	}
	if listErr != nil {
		return truthUnknown, listErr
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

// compare applies a built-in comparison, which is strict: a NULL operand gives unknown. A NULL
// literal takes the other operand's type. Text compares for equality alone, since its order
// depends on the collation. One operand must be the column, since two literals can have no type
// until PostgreSQL chooses an operator for them.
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
