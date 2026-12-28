package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// mixSchema is the version of INFRA-7159's mix file that the plan step reads.
const mixSchema = 1

// mixFile is the part of a mix the plan is made from: a member it does not name here is not read,
// and each text it does name reaches the plan only as one of a closed set (planOf).
type mixFile struct {
	Schema int `json:"schema"`
	Routes []struct {
		Method string `json:"method"`
		Route  string `json:"route"`
		Keys   []struct {
			Hole string `json:"hole"`
			Top  []struct {
				Weight float64 `json:"weight"`
			} `json:"top"`
			RestWeight float64 `json:"rest_weight"`
		} `json:"keys"`
		CallerKinds      map[string]float64 `json:"caller_kinds"`
		NotModifiedShare float64            `json:"not_modified_share"`
		SearchShapes     map[string]float64 `json:"search_shapes"`
		Statuses         map[string]int     `json:"statuses"`
	} `json:"routes"`
}

// planMain is the plan step: it reads a request mix, whose path values are production's, and writes
// the plan that a run's Job may hold. It says nothing of the mix but counts, on any error too.
func planMain(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-side-by-side plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	mix := flags.String("mix", "", "the mix's file")
	out := flags.String("out", "", "the file the plan is written to")
	checkout := flags.String("checkout", ".", "a checkout whose API documents name the routes a plan may hold")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *mix == "" || *out == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "dispatch-side-by-side plan: --mix and --out are required, and no argument besides")
		flags.Usage()
		return 2
	}
	if err := writePlan(*mix, *out, *checkout, stdout); err != nil {
		fmt.Fprintln(stderr, "dispatch-side-by-side plan:", err)
		return 2
	}
	return 0
}

func writePlan(mix, out, checkout string, stdout io.Writer) error {
	text, err := os.ReadFile(mix)
	if err != nil {
		return err
	}
	routes, err := documentedRoutes(checkout)
	if err != nil {
		return err
	}
	plan, err := planOf(text, routes)
	if err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "dispatch-side-by-side plan: %d routes, and %d of the mix that are none of the checkout's; mix sha256 %s; plan sha256 %s\n",
		len(plan.Routes), plan.Unknown, plan.Mix, sumOf(encoded))
	return nil
}

// planned is the plan a run was given, and the sha256 of its file.
type planned struct {
	plan sidebyside.Plan
	sum  string
}

// readPlan reads the --plan file, or answers nil where none is given.
func readPlan(path string) (*planned, error) {
	if path == "" {
		return nil, nil
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	given := &planned{sum: sumOf(text)}
	if err := json.Unmarshal(text, &given.plan); err != nil {
		return nil, fmt.Errorf("decode the plan %s: %w", path, err)
	}
	if given.plan.Form != sidebyside.PlanForm {
		return nil, fmt.Errorf("the plan %s is of form %d, and this run reads form %d", path, given.plan.Form, sidebyside.PlanForm)
	}
	return given, nil
}

func sumOf(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// documentedRoutes answers the routes the checkout's two API documents hold, and the two sockets,
// each "METHOD pattern".
func documentedRoutes(checkout string) (map[string]bool, error) {
	routes := map[string]bool{"GET /ws/live": true, "GET /ws/doc/{room}": true}
	for _, document := range []string{"dispatch-openapi", "dispatch-openapi-v2"} {
		dir := filepath.Join(checkout, "packages", "contracts", "schemas", document, "paths")
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read the checkout's API document: %w", err)
		}
		for _, file := range files {
			pattern, err := url.PathUnescape(strings.TrimSuffix(file.Name(), ".json"))
			if err != nil {
				return nil, fmt.Errorf("the API document's file %s names no path: %w", file.Name(), err)
			}
			var operations map[string]json.RawMessage
			if err := readJSON(filepath.Join(dir, file.Name()), &operations); err != nil {
				return nil, err
			}
			for method := range operations {
				routes[strings.ToUpper(method)+" "+pattern] = true
			}
		}
	}
	return routes, nil
}

// planOf makes a plan of a mix. No text of the mix reaches it, or an error, unless it is one of a
// closed set: a route of routes or of sidebyside.MixedElsewhere, a wildcard of that route's pattern,
// and the caller kinds, search shapes and status classes that package sidebyside lists.
func planOf(text []byte, routes map[string]bool) (sidebyside.Plan, error) {
	var mix mixFile
	if err := json.Unmarshal(text, &mix); err != nil {
		return sidebyside.Plan{}, errors.New("the mix is not JSON of the form this step reads" + placeIn(err))
	}
	if mix.Schema != mixSchema {
		return sidebyside.Plan{}, fmt.Errorf("the mix is not of schema %d, the one this step reads", mixSchema)
	}
	plan := sidebyside.Plan{Form: sidebyside.PlanForm, Mix: sumOf(text)}
	for _, mixed := range mix.Routes {
		route := sidebyside.PlanRoute{Method: mixed.Method, Pattern: mixed.Route}
		if _, known := sidebyside.MixedElsewhere[route.Name()]; !known && !routes[route.Name()] {
			plan.Unknown++
			continue
		}
		for _, key := range mixed.Keys {
			hole := sidebyside.PlanHole{Name: sidebyside.Other, Weights: []float64{}, Rest: key.RestWeight}
			if slices.Contains(sidebyside.PathNames(route.Pattern), key.Hole) {
				hole.Name = key.Hole
			}
			for _, value := range key.Top {
				hole.Weights = append(hole.Weights, value.Weight)
			}
			route.Holes = append(route.Holes, hole)
		}
		route.Callers = sharesOf(mixed.CallerKinds, func(kind string) bool { _, known := sidebyside.MixCallers[kind]; return known })
		route.Searches = sharesOf(mixed.SearchShapes, func(shape string) bool { _, known := sidebyside.MixSearches[shape]; return known })
		route.NotModified = mixed.NotModifiedShare
		route.Statuses = map[string]int{}
		for class, count := range mixed.Statuses {
			if !slices.Contains(sidebyside.MixStatuses, class) {
				class = sidebyside.Other
			}
			route.Statuses[class] += count
		}
		plan.Routes = append(plan.Routes, route)
	}
	return plan, nil
}

// placeIn is where the mix breaks its form: the decoder's own words can quote it.
func placeIn(err error) string {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Sprintf(", at byte %d", syntax.Offset)
	case errors.As(err, &kind):
		return fmt.Sprintf(", at byte %d", kind.Offset)
	}
	return ""
}

func sharesOf(counts map[string]float64, known func(string) bool) map[string]float64 {
	total := 0.0
	for _, count := range counts {
		total += count
	}
	if total <= 0 {
		return nil
	}
	shares := map[string]float64{}
	for name, count := range counts {
		if !known(name) {
			name = sidebyside.Other
		}
		shares[name] += count / total
	}
	return shares
}
