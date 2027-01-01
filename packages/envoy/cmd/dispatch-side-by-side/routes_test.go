package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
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
		got, err := selectRoutes(someMounts, test.routes)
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
		if got, err := selectRoutes(someMounts, []string{route}); err == nil || !strings.Contains(err.Error(), route) {
			t.Errorf("%q selected %q (%v), want a refusal that names it", route, names(got), err)
		}
	}
}
