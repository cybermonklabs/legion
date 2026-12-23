package ompsessions

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

const helperName = "inTransaction"

const pinnedName = "pinned"

const connName = "Conn"

const constructorName = "connectSessionURL"

var connMethods = []string{"Close", "IsClosed"}

var refusedImports = []string{"reflect", "unsafe"}

func driverPackage(path string) bool {
	return path == "github.com/jackc/pgx/v5" || strings.HasPrefix(path, "github.com/jackc/pgx/v5/") ||
		path == "database/sql" || path == "database/sql/driver"
}

var allowedDriverMethods = []string{
	"github.com/jackc/pgx/v5.Conn.Close",
	"github.com/jackc/pgx/v5.Conn.IsClosed",
	"github.com/jackc/pgx/v5.Conn.PgConn",
	"github.com/jackc/pgx/v5.Tx.Commit",
	"github.com/jackc/pgx/v5.Tx.Rollback",
	"github.com/jackc/pgx/v5.Row.Scan",
	"github.com/jackc/pgx/v5.Rows.Next",
	"github.com/jackc/pgx/v5.Rows.Scan",
	"github.com/jackc/pgx/v5.Rows.Close",
	"github.com/jackc/pgx/v5.Rows.Err",
	"github.com/jackc/pgx/v5/pgconn.CommandTag.RowsAffected",
	"github.com/jackc/pgx/v5/pgconn.MultiResultReader.Close",
	"github.com/jackc/pgx/v5/pgconn.ResultReader.Close",
	"github.com/jackc/pgx/v5/pgxpool.Conn.Release",
	"database/sql.Tx.Commit",
	"database/sql.Tx.Rollback",
	"database/sql.Row.Scan",
	"database/sql.Rows.Close",
}

var driverConstructors = []string{
	"github.com/jackc/pgx/v5.Connect",
	"github.com/jackc/pgx/v5.ConnectConfig",
	"github.com/jackc/pgx/v5.ParseConfig",
	"database/sql.Open",
}

func declaringType(method *types.Func, selection *types.Selection) (key, name string) {
	signature := method.Type().(*types.Signature)
	if signature.Recv() == nil {
		return "", ""
	}
	receiver := signature.Recv().Type()
	if _, ok := types.Unalias(receiver).(*types.Interface); ok && selection != nil {
		receiver = selection.Recv()
	}
	pointer := ""
	if p, ok := types.Unalias(receiver).(*types.Pointer); ok {
		receiver, pointer = p.Elem(), "*"
	}
	named, ok := types.Unalias(receiver).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", ""
	}
	object := named.Obj()
	return object.Pkg().Path() + "." + object.Name(), pointer + object.Pkg().Name() + "." + object.Name()
}

type place struct {
	pos  token.Pos
	what string
}

func statementsOutside(fset *token.FileSet, files []*ast.File, info *types.Info, pkg *types.Package) (outside []string, inside int) {
	helper := helperOf(pkg)
	lookupType := func(name string) *types.TypeName {
		typeName, _ := pkg.Scope().Lookup(name).(*types.TypeName)
		return typeName
	}
	pinnedType, connType := lookupType(pinnedName), lookupType(connName)
	constructor, _ := pkg.Scope().Lookup(constructorName).(*types.Func)
	var helperBody, constructorBody *ast.BlockStmt
	var bodies, pinnedMethods, connMethodBodies []*ast.BlockStmt
	isOf := func(typ types.Type, typeName *types.TypeName) bool {
		if typ == nil || typeName == nil {
			return false
		}
		if pointer, ok := typ.Underlying().(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		if parameter, ok := types.Unalias(typ).(*types.TypeParam); ok {
			constraint, ok := parameter.Constraint().Underlying().(*types.Interface)
			return ok && namesTypes(constraint) &&
				(types.Satisfies(typeName.Type(), constraint) || types.Satisfies(types.NewPointer(typeName.Type()), constraint))
		}
		return types.AssignableTo(typ, typeName.Type())
	}
	receiverOf := func(function *ast.FuncDecl) types.Type {
		if function.Recv == nil || len(function.Recv.List) != 1 {
			return nil
		}
		return info.Types[function.Recv.List[0].Type].Type
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			switch receiver := receiverOf(function); {
			case receiver == nil && helper != nil && info.Defs[function.Name] == helper:
				helperBody = function.Body
				bodies = append(bodies, function.Body)
			case receiver == nil && constructor != nil && info.Defs[function.Name] == constructor:
				constructorBody = function.Body
			case isOf(receiver, pinnedType):
				bodies = append(bodies, function.Body)
				pinnedMethods = append(pinnedMethods, function.Body)
			case isOf(receiver, connType) && slices.Contains(connMethods, function.Name.Name):
				connMethodBodies = append(connMethodBodies, function.Body)
			}
		}
	}
	within := func(body *ast.BlockStmt, pos token.Pos) bool {
		return body != nil && body.Pos() <= pos && pos < body.End()
	}
	inAny := func(list []*ast.BlockStmt, pos token.Pos) bool {
		return slices.ContainsFunc(list, func(body *ast.BlockStmt) bool { return within(body, pos) })
	}
	fieldsOf := func(typeName *types.TypeName) []*types.Var {
		var fields []*types.Var
		if typeName != nil {
			if structure, ok := typeName.Type().Underlying().(*types.Struct); ok {
				for i := range structure.NumFields() {
					fields = append(fields, structure.Field(i))
				}
			}
		}
		return fields
	}
	pinnedFields, connFields := fieldsOf(pinnedType), fieldsOf(connType)
	var places []place
	for _, field := range connFields {
		if field.Exported() || field.Embedded() {
			places = append(places, place{field.Pos(), fmt.Sprintf("%s.%s (an exported or embedded field of %s, which code outside the package reaches)",
				connName, field.Name(), connName)})
		}
	}
	holderOf := func(selection *types.Selection) types.Type {
		holder, path := selection.Recv(), selection.Index()
		for _, i := range path[:len(path)-1] {
			if pointer, ok := holder.Underlying().(*types.Pointer); ok {
				holder = pointer.Elem()
			}
			structure, ok := holder.Underlying().(*types.Struct)
			if !ok {
				return nil
			}
			holder = structure.Field(i).Type()
		}
		return holder
	}
	for selector, selection := range info.Selections {
		if field, ok := selection.Obj().(*types.Var); ok {
			holder := holderOf(selection)
			switch {
			case (slices.Contains(pinnedFields, field) || isOf(holder, pinnedType)) && !inAny(pinnedMethods, selector.Pos()):
				places = append(places, place{selector.Pos(), fmt.Sprintf("%s (the transaction a %s holds, reached outside %s's methods)",
					types.ExprString(selector), pinnedName, pinnedName)})
			case (slices.Contains(connFields, field) || isOf(holder, connType)) && !within(helperBody, selector.Pos()) &&
				!within(constructorBody, selector.Pos()) &&
				!inAny(connMethodBodies, selector.Pos()):
				places = append(places, place{selector.Pos(), fmt.Sprintf("%s (the connection a %s holds, reached outside %s, %s and %s's %s)",
					types.ExprString(selector), connName, helperName, constructorName, connName, strings.Join(connMethods, " and "))})
			}
			continue
		}
		method, ok := selection.Obj().(*types.Func)
		if !ok || method.Pkg() == nil || !driverPackage(method.Pkg().Path()) {
			continue
		}
		key, name := declaringType(method, selection)
		if slices.Contains(allowedDriverMethods, key+"."+method.Name()) {
			continue
		}
		if inAny(bodies, selector.Pos()) {
			inside++
			continue
		}
		places = append(places, place{selector.Sel.Pos(), fmt.Sprintf("%s (a method of %s)", types.ExprString(selector), name)})
	}
	for ident, object := range info.Uses {
		function, ok := object.(*types.Func)
		if !ok || function.Pkg() == nil || !driverPackage(function.Pkg().Path()) || function.Type().(*types.Signature).Recv() != nil {
			continue
		}
		if within(constructorBody, ident.Pos()) && slices.Contains(driverConstructors, function.Pkg().Path()+"."+function.Name()) {
			continue
		}
		if inAny(bodies, ident.Pos()) {
			inside++
			continue
		}
		places = append(places, place{ident.Pos(), fmt.Sprintf("%s.%s (a function of %s)", function.Pkg().Name(), function.Name(), function.Pkg().Name())})
	}
	qualifier := func(other *types.Package) string {
		if other == pkg {
			return ""
		}
		return other.Name()
	}
	built := func(expression ast.Expr) {
		typ := info.Types[expression].Type
		written := types.ExprString(expression)
		if literal, ok := expression.(*ast.CompositeLit); ok && literal.Type == nil {
			elements := "{}"
			if len(literal.Elts) > 0 {
				elements = "{…}"
			}
			written = types.TypeString(typ, qualifier) + elements
			if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
				written = "&" + types.TypeString(pointer.Elem(), qualifier) + elements
			}
		}
		switch {
		case isOf(typ, pinnedType) && !within(helperBody, expression.Pos()):
			places = append(places, place{expression.Pos(), fmt.Sprintf("%s (a %s transaction built outside %s)", written, pinnedName, helperName)})
		case isOf(typ, connType) && !within(constructorBody, expression.Pos()):
			places = append(places, place{expression.Pos(), fmt.Sprintf("%s (a %s built outside %s)", written, connName, constructorName)})
		}
	}
	shapeOf := func(typeName *types.TypeName) *types.Struct {
		if typeName == nil {
			return nil
		}
		structure, _ := typeName.Type().Underlying().(*types.Struct)
		return structure
	}
	pinnedShape, connShape := shapeOf(pinnedType), shapeOf(connType)
	selected := map[ast.Expr]bool{}
	for selector := range info.Selections {
		selected[ast.Unparen(selector.X)] = true
	}
	shaped := func(expression ast.Expr) {
		value, ok := info.Types[expression]
		if !ok || !value.IsValue() || selected[expression] {
			return
		}
		structure, ok := types.Unalias(value.Type).(*types.Struct)
		switch {
		case !ok:
		case pinnedShape != nil && types.Identical(structure, pinnedShape) && !within(helperBody, expression.Pos()):
			places = append(places, place{expression.Pos(), fmt.Sprintf("%s (a value of %s's struct type, which becomes a %s with no conversion, outside %s)",
				types.ExprString(expression), pinnedName, pinnedName, helperName)})
		case connShape != nil && types.Identical(structure, connShape) && !within(constructorBody, expression.Pos()):
			places = append(places, place{expression.Pos(), fmt.Sprintf("%s (a value of %s's struct type, which becomes a %s with no conversion, outside %s)",
				types.ExprString(expression), connName, connName, constructorName)})
		}
	}
	handles := driverTypes(pkg)
	for _, file := range files {
		for _, spec := range file.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); slices.Contains(refusedImports, path) {
				places = append(places, place{spec.Path.Pos(), fmt.Sprintf("the import of %s (through which code builds a %s or a %s, or reaches a field of one, where the check cannot see)",
					path, pinnedName, connName)})
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CompositeLit:
				built(node)
			case *ast.CallExpr:
				switch {
				case !info.Types[node.Fun].IsType():
					shaped(node)
				case len(node.Args) == 1 && info.Types[node.Args[0]].IsNil():
				default:
					built(node)
				}
			case *ast.InterfaceType:
				iface, ok := info.Types[node].Type.Underlying().(*types.Interface)
				if !ok || iface.NumMethods() == 0 {
					return true
				}
				if slices.ContainsFunc(handles, func(handle types.Type) bool { return types.Implements(handle, iface) }) {
					places = append(places, place{node.Pos(), "an interface a driver handle implements"})
				}
			case *ast.ParenExpr:
			case ast.Expr:
				shaped(node)
			}
			return true
		})
	}
	slices.SortFunc(places, func(a, b place) int { return cmp.Compare(a.pos, b.pos) })
	for _, p := range places {
		outside = append(outside, describePlace(fset.Position(p.pos), p.what, helperName))
	}
	return outside, inside
}

func namesTypes(constraint *types.Interface) bool {
	for i := range constraint.NumEmbeddeds() {
		embedded, ok := constraint.EmbeddedType(i).Underlying().(*types.Interface)
		if !ok || namesTypes(embedded) {
			return true
		}
	}
	return false
}

func driverTypes(pkg *types.Package) []types.Type {
	var handles []types.Type
	seen := map[*types.Package]bool{}
	var walk func(*types.Package)
	walk = func(imported *types.Package) {
		if seen[imported] {
			return
		}
		seen[imported] = true
		if driverPackage(imported.Path()) {
			scope := imported.Scope()
			for _, name := range scope.Names() {
				typeName, ok := scope.Lookup(name).(*types.TypeName)
				if !ok || typeName.IsAlias() {
					continue
				}
				named, ok := typeName.Type().(*types.Named)
				if !ok || named.TypeParams().Len() > 0 {
					continue
				}
				handles = append(handles, named)
				if !types.IsInterface(named) {
					handles = append(handles, types.NewPointer(named))
				}
			}
		}
		for _, next := range imported.Imports() {
			walk(next)
		}
	}
	walk(pkg)
	return handles
}

func describePlace(position token.Position, what, helper string) string {
	return fmt.Sprintf("%s:%d: %s runs a statement outside %s", filepath.Base(position.Filename), position.Line, what, helper)
}

func typeCheck(t *testing.T, path string, files []string, patterns ...string) (*token.FileSet, []*ast.File, *types.Info, *types.Package) {
	t.Helper()
	var lookups []importer.Lookup
	for _, pattern := range patterns {
		lookup, err := testtypes.CompiledDependencies(pattern)
		if err != nil {
			t.Fatal(err)
		}
		lookups = append(lookups, lookup)
	}
	lookup := func(path string) (io.ReadCloser, error) {
		var errs []string
		for _, lookup := range lookups {
			opened, err := lookup(path)
			if err == nil {
				return opened, nil
			}
			errs = append(errs, err.Error())
		}
		return nil, fmt.Errorf("no compiled types for %s: %s", path, strings.Join(errs, "; "))
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, file := range files {
		syntax, err := parser.ParseFile(fset, file, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		parsed = append(parsed, syntax)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup)}
	pkg, err := config.Check(path, fset, parsed, info)
	if err != nil {
		t.Fatalf("type-check %s: %v", strings.Join(files, ", "), err)
	}
	return fset, parsed, info, pkg
}

func helperOf(pkg *types.Package) *types.Func {
	helper, _ := pkg.Scope().Lookup(helperName).(*types.Func)
	return helper
}

var wantComment = regexp.MustCompile(`^// want "(.*)"$`)

func wanted(fset *token.FileSet, file *ast.File) []string {
	var want []string
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if match := wantComment.FindStringSubmatch(comment.Text); match != nil {
				want = append(want, describePlace(fset.Position(comment.Pos()), match[1], helperName))
			}
		}
	}
	return want
}

// Every statement the package runs runs inside inTransaction, whose transaction pins search_path,
// and the rest, before anything else runs in it (TestEveryTransactionPinsBeforeItsWork holds that
// order, and TestEveryPoolPinsItsSearchPath reads the pin), so the pin covers every statement.
// The helper hands its function a pinned, the one type whose methods run a statement, and only the
// helper builds one; Connect and ConnectURL hand their caller a Conn, whose connection only the
// helper, the constructor and Conn's Close and IsClosed reach, and only the constructor builds
// one. So outside the helper's body and pinned's methods no method or function of pgx's or
// database/sql's packages is called, or taken as a value, but the few allowedDriverMethods,
// each named with its type, and driverConstructors in the constructor's body;
// no pinned or Conn is built elsewhere, by a literal, a conversion or a value of its struct type
// written out, and no field of
// either is reached elsewhere; Conn exports and embeds no field; no interface the package declares
// or writes is one a driver handle implements; and the package imports neither reflect nor unsafe
// (statementsOutside). The check type-checks the package's own files, test files aside, since
// those seed fixtures. Its controls are the fixtures of testdata/outside, each type-checked alone
// with a helper and a pinned of its own: a pgx call outside the helper, a database/sql call, a
// pool's connection acquired and run, the other ways a transaction the helper did not open runs a
// statement, the Go shapes that carry one into the helper's function or a driver handle past the
// check, the ways a Conn's connection reaches other code, a pinned or a Conn built, or its methods
// declared, through an alias of it, with it declared as an alias, where no composite literal or
// conversion names its type, or from a value of its struct type written out with no conversion at
// all, and reflect and unsafe imported; and conversions that build nothing, of a type parameter
// whose constraint names no type and of nil. The check must name exactly the lines their want
// comments mark and none of the calls inside their helper, and it must find statements inside the
// helper in each, or it read nothing.
func TestNoStatementRunsOutsideTheHelper(t *testing.T) {
	t.Parallel()
	t.Run("this package", func(t *testing.T) {
		t.Parallel()
		names, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		var files []string
		for _, name := range names {
			if !strings.HasSuffix(name, "_test.go") {
				files = append(files, name)
			}
		}
		if !slices.Contains(files, "ompsessions.go") {
			t.Fatalf("UNKNOWN: the check read %v, which holds no ompsessions.go: it runs in the package's own directory", files)
		}
		const path = "github.com/sjawhar/legion/daemon/internal/ompsessions"
		fset, parsed, info, pkg := typeCheck(t, path, files, path)
		if helperOf(pkg) == nil {
			t.Errorf("the package declares no function %s, the helper every statement runs through", helperName)
		}
		if _, ok := pkg.Scope().Lookup(pinnedName).(*types.TypeName); !ok {
			t.Errorf("the package declares no type %s, the transaction %s hands its function", pinnedName, helperName)
		}
		if _, ok := pkg.Scope().Lookup(connName).(*types.TypeName); !ok {
			t.Errorf("the package declares no type %s, the connection only %s builds and only %s unwraps", connName, constructorName, helperName)
		}
		if _, ok := pkg.Scope().Lookup(constructorName).(*types.Func); !ok {
			t.Errorf("the package declares no function %s, the one place a connection is opened", constructorName)
		}
		outside, inside := statementsOutside(fset, parsed, info, pkg)
		for _, place := range outside {
			t.Error(place)
		}
		if inside == 0 {
			t.Errorf("UNKNOWN: the check found no statement inside %s or %s's methods in %v, so it read none of the package's statements", helperName, pinnedName, files)
		}
		t.Logf("%d statements inside %s and %s's methods in %v", inside, helperName, pinnedName, files)
	})

	t.Run("the connection cannot leave the package", func(t *testing.T) {
		t.Parallel()
		shapes := map[string]string{
			"held as another package's interface": `conn, err := OPEN(ctx, dsn)
	if err != nil {
		return nil, err
	}
	var q store.TxPool = conn
	return q, nil`,
			"assigned to it as part of a tuple": `var q store.TxPool
	var err error
	q, err = OPEN(ctx, dsn)
	return q, err`,
			"returned as it as part of a tuple": `return OPEN(ctx, dsn)`,
			"stored in a struct field of its type": `conn, err := OPEN(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return carrier{q: conn}.q, nil`,
			"handed to its function": `conn, err := OPEN(ctx, dsn)
	if err != nil {
		return nil, err
	}
	err = store.Transact(ctx, conn, func(context.Context, pgx.Tx) error { return nil })
	return nil, err`,
		}
		const refusal = "does not implement an interface (missing method BeginTx)"
		for _, name := range slices.Sorted(maps.Keys(shapes)) {
			for _, opener := range []string{"pgx.Connect", "ompsessions.ConnectURL"} {
				err := typeCheckSource(t, strings.Replace(outsider, "BODY", strings.ReplaceAll(shapes[name], "OPEN", opener), 1),
					"github.com/sjawhar/legion/daemon/internal/ompsessions", "github.com/sjawhar/legion/daemon/internal/store")
				switch {
				case opener == "pgx.Connect" && err != nil:
					t.Errorf("control: %s, with pgx.Connect's connection, does not type-check: %v", name, err)
				case opener == "ompsessions.ConnectURL" && (err == nil || !strings.Contains(err.Error(), "*ompsessions.Conn does not implement ") || !strings.Contains(err.Error(), "(missing method BeginTx)")):
					t.Errorf("%s, with ConnectURL's connection: the type check answered %v, want it refused: %s", name, err, refusal)
				default:
					t.Logf("%s, with %s's connection: %v", name, opener, err)
				}
			}
		}
	})

	fixtures, err := filepath.Glob(filepath.Join("testdata", "outside", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("UNKNOWN: testdata/outside holds no fixture, so no control ran")
	}
	for _, fixture := range fixtures {
		t.Run("control "+filepath.Base(fixture), func(t *testing.T) {
			t.Parallel()
			fset, parsed, info, pkg := typeCheck(t, "fixture", []string{fixture},
				"github.com/jackc/pgx/v5/pgxpool", "database/sql", "github.com/sjawhar/legion/daemon/internal/store")
			if helperOf(pkg) == nil {
				t.Fatalf("the fixture declares no function %s", helperName)
			}
			want := wanted(fset, parsed[0])
			if len(want) == 0 {
				t.Fatal("the fixture carries no want comment, so it controls nothing")
			}
			outside, inside := statementsOutside(fset, parsed, info, pkg)
			if !slices.Equal(outside, want) {
				t.Errorf("the check named\n\t%s\nwant\n\t%s", strings.Join(outside, "\n\t"), strings.Join(want, "\n\t"))
			}
			if inside == 0 {
				t.Errorf("the check found no statement inside the fixture's %s, which runs some", helperName)
			}
		})
	}
}

const outsider = `package outsider

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var _, _ = pgx.Connect, ompsessions.ConnectURL

type carrier struct{ q store.TxPool }

func shape(ctx context.Context, dsn string) (store.TxPool, error) {
	BODY
}
`

func typeCheckSource(t *testing.T, source string, patterns ...string) error {
	t.Helper()
	var lookups []importer.Lookup
	for _, pattern := range patterns {
		lookup, err := testtypes.CompiledDependencies(pattern)
		if err != nil {
			t.Fatal(err)
		}
		lookups = append(lookups, lookup)
	}
	lookup := func(path string) (io.ReadCloser, error) {
		var errs []string
		for _, lookup := range lookups {
			opened, err := lookup(path)
			if err == nil {
				return opened, nil
			}
			errs = append(errs, err.Error())
		}
		return nil, fmt.Errorf("no compiled types for %s: %s", path, strings.Join(errs, "; "))
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "outsider.go", source, 0)
	if err != nil {
		t.Fatalf("parse the outside package: %v\n%s", err, source)
	}
	var found []error
	config := types.Config{Importer: importer.ForCompiler(fset, "gc", lookup), Error: func(err error) { found = append(found, err) }}
	_, _ = config.Check("outsider", fset, []*ast.File{file}, nil)
	return errors.Join(found...)
}
