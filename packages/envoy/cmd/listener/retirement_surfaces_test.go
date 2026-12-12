package main

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
)

// retirementSurfacesFile is the manifest listener-retirement-reader.sh judges each listener's use
// by: every surface of the listener a role or a session can use, with the series and label it is
// read from.
const retirementSurfacesFile = "../../scripts/lib/listener-retirement-surfaces.json"

type retirementSurfaces struct {
	Surfaces []struct {
		Surface string            `json:"surface"`
		Family  string            `json:"family"`
		Source  string            `json:"source"`
		Series  *string           `json:"series"`
		Label   map[string]string `json:"label"`
		Use     string            `json:"use"`
	} `json:"surfaces"`
}

// servedPatterns lists the patterns mux routes by. A ServeMux offers no list of them, so this reads
// the index it keeps of every pattern it was given (net/http's routingIndex: segments, and multis
// for a pattern that ends in a multi-segment wildcard); a Go whose ServeMux keeps them elsewhere
// lists none here, and the test fails saying so rather than passing on an empty list.
func servedPatterns(t *testing.T, mux *http.ServeMux) []string {
	t.Helper()
	index := reflect.ValueOf(mux).Elem().FieldByName("index")
	if !index.IsValid() || index.Kind() != reflect.Struct {
		t.Fatal("this Go's http.ServeMux keeps no index, which the test lists the routes by")
	}
	segments, multis := index.FieldByName("segments"), index.FieldByName("multis")
	if segments.Kind() != reflect.Map || multis.Kind() != reflect.Slice {
		t.Fatal("this Go's http.ServeMux keeps no index.segments and index.multis, which the test lists the routes by")
	}
	seen := map[string]bool{}
	add := func(patterns reflect.Value) {
		for i := range patterns.Len() {
			seen[patterns.Index(i).Elem().FieldByName("str").String()] = true
		}
	}
	for keys := segments.MapRange(); keys.Next(); {
		add(keys.Value())
	}
	add(multis)
	patterns := make([]string, 0, len(seen))
	for pattern := range seen {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)
	if len(patterns) == 0 {
		t.Fatal("the routes' ServeMux lists no pattern: this Go keeps them elsewhere than index.segments and index.multis")
	}
	return patterns
}

// The retirement reader judges a listener's use only by the surfaces its manifest names, so every
// route the listener mounts under /v1 (registerV1Routes, the session successors and the relay
// socket among them) is named there by the path label envoy_listener_requests_total gives it, the
// pattern the request reached; a route the manifest does not name would be used unseen. Each path
// the manifest names is a route that is mounted, and each series it reads from the collector's
// lines is one the collector logs.
func TestTheRetirementManifestNamesEveryV1Route(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(retirementSurfacesFile)
	if err != nil {
		t.Fatalf("read the manifest: %v", err)
	}
	var manifest retirementSurfaces
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("the manifest %s is no JSON of its shape: %v", retirementSurfacesFile, err)
	}
	named := map[string]bool{}
	for _, surface := range manifest.Surfaces {
		if surface.Source != "collector" || surface.Series == nil {
			continue
		}
		if !slices.Contains(legacySubjectsLogMetrics, *surface.Series) {
			t.Errorf("the manifest's surface %q reads %s from the collector's lines, which carry %v alone", surface.Surface, *surface.Series, legacySubjectsLogMetrics)
		}
		if *surface.Series == listenerRequestsMetric {
			named[surface.Label["path"]] = true
		}
	}

	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{}, "retirement-manifest", logging.NewWithWriter("retirement-manifest", &cmdtest.LockedBuffer{}))
	served := servedPatterns(t, routes)
	for _, pattern := range served {
		if !named[pattern] {
			t.Errorf("the listener mounts %s, which no surface of %s names", pattern, retirementSurfacesFile)
		}
	}
	for path := range named {
		if !slices.Contains(served, path) {
			t.Errorf("%s names the path %q, which the listener does not mount (it mounts %v)", retirementSurfacesFile, path, served)
		}
	}
}
