package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var someMounts = []sidebyside.Mount{
	{Method: "GET", Pattern: "/api/v2/asks", Driven: true},
	{Method: "GET", Pattern: "/api/v2/asks/{id}", Driven: true},
	{Method: "PATCH", Pattern: "/api/v2/asks/{id}", Writes: true, Driven: true},
	{Method: "GET", Pattern: "/api/v2/issues/{key}", Driven: true},
	{Method: "POST", Pattern: "/api/v1/issues", Writes: true},
}

func names(mounts []sidebyside.Mount) []string {
	var named []string
	for _, mount := range mounts {
		named = append(named, mount.Name())
	}
	return named
}

func TestARouteSelectsMountsByMethodAndPatternGlob(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		routes []string
		want   []string
	}{
		{[]string{"GET /api/v2/asks*"}, []string{"GET /api/v2/asks", "GET /api/v2/asks/{id}"}},
		{[]string{"ANY /api/v2/asks/{id}"}, []string{"GET /api/v2/asks/{id}", "PATCH /api/v2/asks/{id}"}},
		{[]string{"POST /api/v1/issues", "GET /api/v2/issues/*"}, []string{"GET /api/v2/issues/{key}", "POST /api/v1/issues"}},
		{nil, []string{"GET /api/v2/asks", "GET /api/v2/asks/{id}", "PATCH /api/v2/asks/{id}", "GET /api/v2/issues/{key}", "POST /api/v1/issues"}},
	} {
		got, err := selectRoutes(someMounts, test.routes, nil)
		if err != nil {
			t.Fatalf("%q: %v", test.routes, err)
		}
		if !slices.Equal(names(got), test.want) {
			t.Errorf("%q selected %q, want %q", test.routes, names(got), test.want)
		}
	}
}

func TestARouteThatNamesNoMountIsRefused(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"GET /api/v2/asks/{key}", "/api/v2/asks", "get /api/v2/asks"} {
		if got, err := selectRoutes(someMounts, []string{route}, nil); err == nil || !strings.Contains(err.Error(), route) {
			t.Errorf("%q selected %q (%v), want a refusal that names it", route, names(got), err)
		}
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAModuleTakesTheRoutesWhoseFilesLieUnderItsPathsAtEitherCommit(t *testing.T) {
	t.Parallel()
	before, after := t.TempDir(), t.TempDir()
	note := "---\ntitle: Dispatch asks\nparent: dispatch-server\npaths:\n  - packages/envoy/internal/dispatch/asks\n  - packages/envoy/internal/dispatch/model/asks_model.go\n---\n\nThe asks.\n"
	for _, root := range []string{before, after} {
		writeFile(t, filepath.Join(root, ".dispatch/architecture/dispatch-asks.md"), note)
		writeFile(t, filepath.Join(root, "packages/envoy/internal/dispatch/model/asks_model.go"), "package model\n")
	}
	writeFile(t, filepath.Join(before, "packages/envoy/internal/dispatch/asks/route_api_v2_asks+get.go"), "package asks\n")
	writeFile(t, filepath.Join(after, "packages/envoy/internal/dispatch/asks/routes/route_api_v2_asks_{id}+patch.go"), "package routes\n")
	writeFile(t, filepath.Join(after, "packages/envoy/internal/dispatch/api/route_api_v2_asks_{id}+get.go"), "package api\n")
	files, err := moduleRoutes([]string{before, after}, "dispatch-asks", someMounts)
	if err != nil {
		t.Fatal(err)
	}
	got, err := selectRoutes(someMounts, nil, files)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/v2/asks", "PATCH /api/v2/asks/{id}"}; !slices.Equal(names(got), want) {
		t.Fatalf("the module's routes: %q, want %q", names(got), want)
	}
}

func TestAModuleWithNoNoteIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := moduleRoutes([]string{t.TempDir()}, "dispatch-nothing", someMounts); err == nil || !strings.Contains(err.Error(), "dispatch-nothing") {
		t.Fatalf("got %v, want a refusal that names the module", err)
	}
}
