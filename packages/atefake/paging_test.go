package atefake

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
)

func createActors(t *testing.T, c ateapi.ControlClient, space string, selector map[string]string, names ...string) map[string]string {
	t.Helper()
	uids := map[string]string{}
	for _, name := range names {
		a, err := c.CreateActor(t.Context(), &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
			Metadata:       &ateapi.ResourceMetadata{Atespace: space, Name: name},
			ActorTemplate:  &ateapi.ObjectRef{Atespace: "test", Name: "test"},
			WorkerSelector: &ateapi.Selector{MatchLabels: selector},
		}})
		must(t, err)
		uids[name] = a.GetMetadata().GetUid()
	}
	return uids
}

func actorNames(r *ateapi.ListActorsResponse) []string {
	var out []string
	for _, a := range r.GetActors() {
		out = append(out, a.GetMetadata().GetName())
	}
	return out
}

func listActors(t *testing.T, c ateapi.ControlClient, space string, size int32, token string) *ateapi.ListActorsResponse {
	t.Helper()
	r, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Atespace: space, Options: &ateapi.ListOptions{PageSize: size, PageToken: token}})
	must(t, err)
	return r
}

func TestListPageSizeIsCappedAtOneThousand(t *testing.T) {
	_, c := fixture(t, Config{})
	names := make([]string, 1001)
	for i := range names {
		names[i] = fmt.Sprintf("p-%04d", i)
	}
	createActors(t, c, "x", nil, names...)
	for _, size := range []int32{0, 1000, 1001} {
		first := listActors(t, c, "x", size, "")
		if got := actorNames(first); len(got) != 1000 || got[999] != "p-0999" || first.GetNextPageToken() == "" {
			t.Fatalf("page size %d: %d actors ending %q, next page %q; want 1000 ending p-0999 and a next page", size, len(got), got[len(got)-1], first.GetNextPageToken())
		}
		rest := listActors(t, c, "x", size, first.GetNextPageToken())
		if got := actorNames(rest); !slices.Equal(got, []string{"p-1000"}) || rest.GetNextPageToken() != "" {
			t.Fatalf("page size %d, second page: %v, next page %q; want [p-1000] and no next page", size, got, rest.GetNextPageToken())
		}
	}
	_, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Options: &ateapi.ListOptions{PageSize: -1}})
	code(t, err, codes.InvalidArgument)

	workers := map[string]map[string]string{}
	for i := range 1001 {
		workers[fmt.Sprintf("w-%04d", i)] = nil
	}
	_, c = fixture(t, Config{Workers: workers})
	r, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{})
	must(t, err)
	if len(r.GetWorkers()) != 1000 || r.GetNextPageToken() == "" {
		t.Fatalf("workers with no page size: %d and next page %q; want 1000 and a next page", len(r.GetWorkers()), r.GetNextPageToken())
	}
}

func TestListContinuesAfterTheLastReturnedKey(t *testing.T) {
	for _, space := range []string{"x", ""} {
		for _, row := range []struct {
			name   string
			change func(t *testing.T, c ateapi.ControlClient, uids map[string]string)
		}{
			{"no change", func(*testing.T, ateapi.ControlClient, map[string]string) {}},
			{"first page's actor deleted", func(t *testing.T, c ateapi.ControlClient, uids map[string]string) {
				_, err := c.DeleteActor(t.Context(), &ateapi.DeleteActorRequest{Actor: &ateapi.ObjectRef{Atespace: "x", Name: "b"}, Options: &ateapi.DeleteOptions{Uid: uids["b"]}})
				must(t, err)
			}},
			{"actor inserted before the first page's", func(t *testing.T, c ateapi.ControlClient, _ map[string]string) {
				createActors(t, c, "x", nil, "a")
			}},
		} {
			t.Run(fmt.Sprintf("atespace %q, %s", space, row.name), func(t *testing.T) {
				_, c := fixture(t, Config{})
				uids := createActors(t, c, "x", nil, "b", "c", "d")
				first := listActors(t, c, space, 1, "")
				if got := actorNames(first); !slices.Equal(got, []string{"b"}) || first.GetNextPageToken() == "" {
					t.Fatalf("first page: %v, next page %q", got, first.GetNextPageToken())
				}
				row.change(t, c, uids)
				next := listActors(t, c, space, 1, first.GetNextPageToken())
				if got := actorNames(next); !slices.Equal(got, []string{"c"}) || next.GetNextPageToken() == "" {
					t.Fatalf("page after b: %v, next page %q; want [c] and a next page", got, next.GetNextPageToken())
				}
			})
		}
	}

	t.Run("workers, first page's worker deleted", func(t *testing.T) {
		_, c := fixture(t, Config{Workers: map[string]map[string]string{"b": nil, "c": nil, "d": nil}})
		first, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: 1}})
		must(t, err)
		if len(first.GetWorkers()) != 1 || first.GetWorkers()[0].GetMetadata().GetName() != "b" {
			t.Fatalf("first page of workers: %v", first.GetWorkers())
		}
		_, err = c.DeleteWorker(t.Context(), &ateapi.DeleteWorkerRequest{Worker: &ateapi.ObjectRef{Name: "b"}})
		must(t, err)
		next, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: 1, PageToken: first.GetNextPageToken()}})
		must(t, err)
		if len(next.GetWorkers()) != 1 || next.GetWorkers()[0].GetMetadata().GetName() != "c" {
			t.Fatalf("page after worker b: %v; want worker c", next.GetWorkers())
		}
	})
}

func TestPageTokenBelongsToItsList(t *testing.T) {
	pool := map[string]string{"pool": "a"}
	_, c := fixture(t, Config{Workers: map[string]map[string]string{"a": pool, "b": {"pool": "b"}}})
	uids := createActors(t, c, "x", pool, "b", "c")
	createActors(t, c, "y", nil, "b", "c")
	for name, uid := range uids {
		_, err := resume(t.Context(), c, &ateapi.ObjectRef{Atespace: "x", Name: name}, uid)
		must(t, err)
	}
	actorsInX := listActors(t, c, "x", 1, "").GetNextPageToken()
	assignedToA, err := c.ListWorkerActorAssignments(t.Context(), &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "a"}, Options: &ateapi.ListOptions{PageSize: 1}})
	must(t, err)
	if actorsInX == "" || assignedToA.GetNextPageToken() == "" {
		t.Fatalf("no next page to replay: actors in x %q, assignments of a %q", actorsInX, assignedToA.GetNextPageToken())
	}
	for _, row := range []struct {
		name  string
		call  func(token string) error
		token string
	}{
		{"actors in another atespace", func(token string) error {
			_, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Atespace: "y", Options: &ateapi.ListOptions{PageToken: token}})
			return err
		}, actorsInX},
		{"actors in every atespace", func(token string) error {
			_, err := c.ListActors(t.Context(), &ateapi.ListActorsRequest{Options: &ateapi.ListOptions{PageToken: token}})
			return err
		}, actorsInX},
		{"workers", func(token string) error {
			_, err := c.ListWorkers(t.Context(), &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageToken: token}})
			return err
		}, actorsInX},
		{"assignments of another worker", func(token string) error {
			_, err := c.ListWorkerActorAssignments(t.Context(), &ateapi.ListWorkerActorAssignmentsRequest{Worker: &ateapi.ObjectRef{Name: "b"}, Options: &ateapi.ListOptions{PageToken: token}})
			return err
		}, assignedToA.GetNextPageToken()},
	} {
		t.Run(row.name, func(t *testing.T) {
			code(t, row.call(row.token), codes.InvalidArgument)
		})
	}
	r := listActors(t, c, "x", 1, actorsInX)
	if got := actorNames(r); !slices.Equal(got, []string{"c"}) {
		t.Fatalf("same list continued: %v, want [c]", got)
	}
}

// forkSource reads a file of the pinned Agent Substrate module: from Bazel's
// runfiles under a test, else from the module that the go command resolves.
func forkSource(t *testing.T, env, rel string) []byte {
	t.Helper()
	path := ""
	if dir, loc := os.Getenv("TEST_SRCDIR"), os.Getenv(env); dir != "" && loc != "" {
		path = filepath.Join(dir, loc)
	} else {
		out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "go.ate.dev/substrate").Output()
		if err != nil {
			t.Fatalf("locating the pinned fork: %v", err)
		}
		path = filepath.Join(strings.TrimSpace(string(out)), rel)
	}
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func declarations(t *testing.T, src []byte, names []string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	must(t, err)
	out := map[string]string{}
	add := func(name string, node ast.Node) {
		if !slices.Contains(names, name) {
			return
		}
		var buf bytes.Buffer
		must(t, printer.Fprint(&buf, fset, node))
		out[name] = strings.ReplaceAll(buf.String(), "store.ErrInvalidPageToken", "errInvalidPageToken")
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			add(d.Name.Name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name, s)
				case *ast.ValueSpec:
					add(s.Names[0].Name, s)
				}
			}
		}
	}
	return out
}

func TestPagingCopiesTheFork(t *testing.T) {
	names := []string{
		"pageTokenVersion", "resourceKind", "kindActor", "kindWorker", "kindWorkerAssign",
		"pageToken", "encodePageToken", "decodePageToken", "maxPageSize", "effectivePageSize",
	}
	fork := declarations(t, forkSource(t, "ATEFAKE_FORK_PAGETOKEN", "cmd/ateapi/internal/store/atepg/pagetoken.go"), names)
	for name, decl := range declarations(t, forkSource(t, "ATEFAKE_FORK_PAGINATION", "cmd/ateapi/internal/controlapi/pagination.go"), names) {
		fork[name] = decl
	}
	ours, err := os.ReadFile("paging.go")
	must(t, err)
	local := declarations(t, ours, names)
	for _, name := range names {
		if fork[name] == "" || local[name] == "" {
			t.Errorf("%s: found in fork %t, in paging.go %t", name, fork[name] != "", local[name] != "")
		} else if fork[name] != local[name] {
			t.Errorf("%s drifted from the fork:\nfork:\n%s\npaging.go:\n%s", name, fork[name], local[name])
		}
	}
}
