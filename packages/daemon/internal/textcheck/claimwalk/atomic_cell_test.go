package claimwalk

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

// atomicCellSource passes a callback's address through a field cell, loads
// and nil-checks it, and calls the function with an input transaction.
func atomicCellSource(imports, beforeCall, extra string) string {
	return supersetSource(`; "sync/atomic"`+imports, `type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
type F func(context.Context, querier, string) error
type slot struct{ cell atomic.Pointer[F] }
func (s *slot) ReadWith(read F) { s.cell.Store(&read) }
func (s *slot) recordsOf() F {
	if read := s.cell.Load(); read != nil {
		return *read
	}
	return nil
}
func invoke(ctx context.Context, raw querier, read F, token string) error {
	return read(ctx, &tx{raw}, token)
}
func Send(ctx context.Context, raw querier, token string) error {
	s := &slot{}
	s.ReadWith(func(ctx context.Context, q querier, token string) error {
		q.Query(ctx, "select token from claims where token = $1", token)
		return nil
	})
`+beforeCall+`
	return invoke(ctx, raw, s.recordsOf(), token)
}
`+extra)
}

// atomicReadResolution resolves the callback that invoke receives, including
// the loaded pointer and every caller that supplies the stored parameter.
func atomicReadResolution(t *testing.T, root string) ([]string, string) {
	t.Helper()
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	read := plantedFunction(t, program, "invoke").Params[2]
	functions, reason := program.resolveFunctionValue(read, map[ssa.Value]bool{})
	var names []string
	for _, function := range functions {
		names = append(names, function.Name())
	}
	slices.Sort(names)
	return names, reason
}

func TestSSAAtomicPointerCellResolvesStoredCallbackParameter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, load string }{
		{"the declared field", "s.cell.Load()"},
		{"the field through an identical struct", "(*other)(s).cell.Load()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := atomicCellSource("", "", "type other struct{ cell atomic.Pointer[F] }")
			source = strings.Replace(source, "s.cell.Load()", tc.load, 1)
			root, texts, err := walkSupersetTexts(t, source)
			if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where token = $1"}) {
				t.Fatalf("the walk gives %v and lists %q, want the callback's query alone", err, texts)
			}
			if names, reason := atomicReadResolution(t, root); reason != "" || !slices.Equal(names, []string{"Send$1"}) {
				t.Fatalf("invoke's read resolves to %v (%s), want Send$1", names, reason)
			}
		})
	}
}

// Each write contributes even if CompareAndSwap cannot succeed or Swap
// returns the old value. A phi of two loads retains every alternative.
func TestSSAAtomicPointerCellsReadAllWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, outside, local, store string }{
		{"a package cell", "var cell atomic.Pointer[F]", "", "cell.Store(&first)"},
		{"a local cell", "", "var cell atomic.Pointer[F]", "cell.Store(&first)"},
		{"a captured stored pointer", "var cell atomic.Pointer[F]", "", "func() { cell.Store(&first) }()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "sync/atomic"`, `type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
type F func(context.Context, querier, string) error
`+tc.outside+`
func invoke(ctx context.Context, raw querier, read F, token string) error {
	return read(ctx, &tx{raw}, token)
}
func Send(ctx context.Context, raw querier, token string) error {
	`+tc.local+`
	first := F(func(ctx context.Context, q querier, token string) error {
		q.Query(ctx, "select token from claims where token = $1", token)
		return nil
	})
	second := F(func(context.Context, querier, string) error { return nil })
	third := F(func(context.Context, querier, string) error { return nil })
	`+tc.store+`
	old := cell.Swap(&second)
	cell.CompareAndSwap(nil, &third)
	cell.Store(nil)
	read := cell.Load()
	if token == "" { read = old }
	if read != nil { return invoke(ctx, raw, *read, token) }
	return nil
}`)
			root, texts, err := walkSupersetTexts(t, source)
			if err != nil || !slices.Equal(slices.Compact(texts), []string{"select token from claims where token = $1"}) {
				t.Fatalf("the walk gives %v and lists %q, want the callback's query alone", err, texts)
			}
			if names, reason := atomicReadResolution(t, root); reason != "" || !slices.Equal(names, []string{"Send$1", "Send$2", "Send$3"}) {
				t.Fatalf("invoke's read resolves to %v (%s), want every stored function", names, reason)
			}
		})
	}
}

// A cell-address escape, a write through a loaded pointer, a nonlocal stored
// pointer and a returned loaded pointer each invalidate the cell as a whole.
func TestSSAAtomicPointerCellUnclosedUsesRefuseTheSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, imports, before, extra, marker string
	}{
		{"an outside cell-address use", `; "fmt"`, `_ = fmt.Sprint(&s.cell)`, "", "func Send("},
		{"a write through a loaded pointer", "", "", `func (s *slot) Replace(other F) { *s.cell.Load() = other }`, "*s.cell.Load() = other"},
		{"a stored pointer parameter", "", "", `func (s *slot) StorePointer(read *F) { s.cell.Store(read) }`, "s.cell.Store(read)"},
		{"a returned loaded pointer", `; "fmt"`, `_ = fmt.Sprint(s.pointerOf())`, `func (s *slot) pointerOf() *F { return s.cell.Load() }`, "return s.cell.Load()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := atomicCellSource(tc.imports, tc.before, tc.extra)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			line := strings.Count(source[:strings.Index(source, tc.marker)], "\n") + 1
			where := fmt.Sprintf("%s:%d", filepath.Join(root, "main.go"), line)
			names, reason := atomicReadResolution(t, root)
			if !strings.Contains(reason, where) {
				t.Fatalf("invoke's read resolves to %v (%s), want the use at %s", names, reason, where)
			}
			if !strings.Contains(err.Error(), where) {
				t.Fatalf("the refusal %v must name the use at %s", err, where)
			}
		})
	}
}

// An exported cell can be written through the enclosing value outside the
// input, without an input use of the cell's own address. Anonymous atomic
// fields also expose their operations through the enclosing method set.
func TestSSAAtomicPointerCellsExposedLocationsRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, declaration, address, cell string }{
		{"an exported field", "type slot struct{ Cell atomic.Pointer[F] }", "s.Cell", "Cell"},
		{"an anonymous field", "type cellPointer = atomic.Pointer[F]\ntype slot struct{ cellPointer }", "s.cellPointer", "cellPointer"},
		{"an exported package variable", "type slot struct{}\nvar Cell atomic.Pointer[F]", "Cell", "Cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := atomicCellSource(`; "fmt"`, `_ = fmt.Sprint(s)`, "")
			source = strings.Replace(source, "type slot struct{ cell atomic.Pointer[F] }", tc.declaration, 1)
			source = strings.ReplaceAll(source, "s.cell", tc.address)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			if names, reason := atomicReadResolution(t, root); !strings.Contains(reason, tc.cell) {
				t.Fatalf("invoke's read resolves to %v (%s), want %s", names, reason, tc.cell)
			}
			if !strings.Contains(err.Error(), tc.cell) {
				t.Fatalf("the refusal %v must name %s", err, tc.cell)
			}
		})
	}
}

// Outside cells cannot have a closed set of writes in the input. Their
// selectable declarations are exported, so the exposure rule also refuses
// them when the outside-declaration rule is absent.
func TestSSAAtomicPointerCellsDeclaredOutsideTheInputRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, declaration, address string }{
		{"an outside field", "s := &dep.Slot{}", "s.Cell"},
		{"an outside package variable", "", "dep.Cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := supersetSource(`; "example.test/dep"`, `type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
type F = dep.F
func invoke(ctx context.Context, raw querier, read F, token string) error {
	return read(ctx, &tx{raw}, token)
}
func Send(ctx context.Context, raw querier, token string) error {
	`+tc.declaration+`
	read := F(func(ctx context.Context, q dep.Querier, token string) error {
		q.Query(ctx, "select token from claims where token = $1", token)
		return nil
	})
	`+tc.address+`.Store(&read)
	if loaded := `+tc.address+`.Load(); loaded != nil {
		return invoke(ctx, raw, *loaded, token)
	}
	return nil
}`)
			root := plantSSA(t, map[string]string{
				"go.mod":            "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n",
				"dependency/go.mod": "module example.test/dep\n\ngo 1.27.3\n",
				"dependency/dep.go": `package dep
import ("context"; "sync/atomic")
type Querier interface{ Query(context.Context, string, ...any) }
type F func(context.Context, Querier, string) error
type Slot struct{ Cell atomic.Pointer[F] }
var Cell atomic.Pointer[F]
`,
				"main.go": source,
			})
			result, err := Walk(root, "claims")
			var texts []string
			for _, statement := range result.Statements {
				texts = append(texts, statement.Text)
			}
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			if names, reason := atomicReadResolution(t, root); !strings.Contains(reason, "Cell") {
				t.Fatalf("invoke's read resolves to %v (%s), want the outside Cell", names, reason)
			}
			if !strings.Contains(err.Error(), "Cell") {
				t.Fatalf("the refusal %v must name the outside Cell", err)
			}
		})
	}
}
