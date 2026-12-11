package claimwalk

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// genericServersSource is a main package whose apply hands an input *tx,
// whose Query sends the text it is given, to the input interface Settler's
// Settle. main sends the claims query through its own *tx, and imports a
// dependency, outside the input, that declares dependency.
func genericServersSource(dependency string) map[string]string {
	return map[string]string{
		"go.mod":            "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n",
		"dependency/go.mod": "module example.test/dep\n\ngo 1.27.3\n",
		"dependency/dep.go": "package dep\n\nimport (\n\t\"context\"\n\t\"sync\"\n)\n\nvar _ context.Context\nvar _ sync.Mutex\n\n" + dependency,
		"main.go": `package main
import (
	"context"
	"example.test/dep"
)
type querier interface{ Query(context.Context, string, ...any) }
type tx struct{ raw querier }
func (t *tx) Query(ctx context.Context, text string, args ...any) { t.raw.Query(ctx, text, args...) }
type Settler interface {
	Open(ctx context.Context) context.Context
	Settle(ctx context.Context, held any) error
}
type settle struct{}
func (settle) Open(ctx context.Context) context.Context { return ctx }
func (settle) Settle(ctx context.Context, held any) error { return nil }
func apply(ctx context.Context, s Settler, raw querier) error { return s.Settle(ctx, &tx{raw}) }
var _ = dep.Used
func main() {
	var raw querier
	_ = apply(context.Background(), settle{}, raw)
	(&tx{raw}).Query(context.Background(), "select token from claims where token = $1", "a")
}
`,
	}
}

// A generic type of a package outside the input serves an interface only
// where it declares or promotes a method of each of the interface's names: Go
// embeds no type parameter, so every instance has its generic type's method
// names. A generic type that embeds a sync.Mutex, or an instance of another
// generic type, and so has none of Settler's names, leaves Settler served by
// input types alone: the *tx apply gives Settle reaches no code outside the
// input, and the walk lists main's query. A generic type that declares both of
// Settler's names can serve it, so the *tx reaches code outside the input,
// which can call its Query with any text, and the walk refuses that send.
func TestSSAGenericOutsideTypeServesAnInterfaceOnlyWithItsMethodNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dependency string
		served           bool
	}{
		{"an embedded mutex", "type Cache[K comparable, V any] struct {\n\tsync.Mutex\n\tdata map[K]V\n}\n\nvar Used Cache[string, int]\n", false},
		{"an embedded generic instance", "type node[K comparable, V any] struct{ key K }\n\nfunc (n *node[K, V]) Key() K { return n.key }\n\ntype Entry[K comparable, V any] struct {\n\tnode[K, V]\n\tvalue V\n}\n\nvar Used Entry[string, int]\n", false},
		{"both names declared", "type Server[T any] struct {\n\tsync.Mutex\n\tv T\n}\n\nfunc (s *Server[T]) Open(ctx context.Context) context.Context { return ctx }\n\nfunc (s *Server[T]) Settle(ctx context.Context, held any) error { return nil }\n\nvar Used Server[int]\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := genericServersSource(tc.dependency)
			root := plantSSA(t, files)
			result, err := Walk(root, "claims")
			if !tc.served {
				if err != nil || len(result.Statements) != 1 || result.Statements[0].Text != "select token from claims where token = $1" {
					t.Fatalf("a generic type with none of Settler's names must leave it served by input types alone: %v, %v", result, err)
				}
				return
			}
			line := strings.Count(files["main.go"][:strings.Index(files["main.go"], "t.raw.Query")], "\n") + 1
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("sends at %s:%d ", filepath.Join(root, "main.go"), line)) {
				t.Fatalf("a generic type with Settler's names can serve it, so the send at main.go:%d must refuse: %v, %v", line, result, err)
			}
		})
	}
}
