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
		name, imports, before, extra, kind, marker string
	}{
		{"an outside cell-address use", `; "fmt"`, `_ = fmt.Sprint(&s.cell)`, "", "*ssa.MakeInterface", "func Send("},
		{"a write through a loaded pointer", "", "", `func (s *slot) Replace(other F) { *s.cell.Load() = other }`, "*ssa.Store", "*s.cell.Load() = other"},
		{"a stored pointer parameter", "", "", `func (s *slot) StorePointer(read *F) { s.cell.Store(read) }`, "*ssa.Parameter", "s.cell.Store(read)"},
		{"a returned loaded pointer", `; "fmt"`, `_ = fmt.Sprint(s.pointerOf())`, `func (s *slot) pointerOf() *F { return s.cell.Load() }`, "*ssa.Return", "return s.cell.Load()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := atomicCellSource(tc.imports, tc.before, tc.extra)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			line := strings.Count(source[:strings.Index(source, tc.marker)], "\n") + 1
			where := fmt.Sprintf("%s:%d", filepath.Join(root, "main.go"), line)
			names, reason := atomicReadResolution(t, root)
			if !strings.Contains(reason, tc.kind) || !strings.Contains(reason, where) {
				t.Fatalf("invoke's read resolves to %v (%s), want the use %s at %s", names, reason, tc.kind, where)
			}
			if !strings.Contains(err.Error(), tc.kind) || !strings.Contains(err.Error(), where) {
				t.Fatalf("the refusal %v must name the use %s at %s", err, tc.kind, where)
			}
		})
	}
}

// An exported cell can be written through the enclosing value outside the
// input, without an input use of the cell's own address. Anonymous atomic
// fields also expose their operations through the enclosing method set.
func TestSSAAtomicPointerCellsExposedLocationsRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, declaration, address, reason string }{
		{"an exported field", "type slot struct{ Cell atomic.Pointer[F] }", "s.Cell", "an exported or anonymous atomic.Pointer field Cell"},
		{"an anonymous field", "type slot struct{ atomic.Pointer[F] }", "s.Pointer", "an exported or anonymous atomic.Pointer field Pointer"},
		{"an exported package variable", "type slot struct{}\nvar Cell atomic.Pointer[F]", "Cell", "an exported atomic.Pointer package variable Cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := atomicCellSource(`; "fmt"`, `_ = fmt.Sprint(s)`, "")
			source = strings.Replace(source, "type slot struct{ cell atomic.Pointer[F] }", tc.declaration, 1)
			source = strings.ReplaceAll(source, "s.cell", tc.address)
			root, texts, err := walkSupersetTexts(t, source)
			refusesAt(t, root, source, "t.raw.Query", err, texts)
			if names, reason := atomicReadResolution(t, root); !strings.Contains(reason, tc.reason) {
				t.Fatalf("invoke's read resolves to %v (%s), want %s", names, reason, tc.reason)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("the refusal %v must name %s", err, tc.reason)
			}
		})
	}
}
