package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// mixSchema is the version of INFRA-7159's mix file that the plan step reads.
const mixSchema = 1

// mixFile is the part of a mix the plan is made from: a member it does not name here is not read.
// planOf looks each text it does name up in what the code declares, and copies none.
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
		Forms            []struct{}         `json:"forms"`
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
	fmt.Fprintf(stdout, "dispatch-side-by-side plan: it holds %d of the mix's %d routes and leaves out %s; mix sha256 %s; plan sha256 %s\n",
		len(plan.Routes), plan.Mixed, leftOutSaid(plan.LeftOut), plan.Mix, sumOf(encoded))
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

// leftOutSaid is what a plan leaves out of its mix, by count alone.
func leftOutSaid(left sidebyside.LeftOut) string {
	return fmt.Sprintf("%d routes that no API document of its checkout holds (%d answers), %d path values, of which it keeps the shares, %d wildcards, "+
		"%d caller kinds, %d search shapes and %d status classes it does not know, and %d query forms",
		left.Routes, left.Answers, left.PathValues, left.Wildcards, left.CallerKinds, left.SearchShapes, left.StatusClasses, left.QueryForms)
}

// documentedRoutes answers the routes a plan can hold, by name: those of the checkout's two API
// documents, the two sockets, and those of sidebyside.MixedElsewhere.
func documentedRoutes(checkout string) (map[string]sidebyside.PlanRoute, error) {
	routes := map[string]sidebyside.PlanRoute{}
	add := func(method, pattern string) {
		route := sidebyside.PlanRoute{Method: method, Pattern: pattern}
		routes[route.Name()] = route
	}
	add(http.MethodGet, "/ws/live")
	add(http.MethodGet, "/ws/doc/{room}")
	for name := range sidebyside.MixedElsewhere {
		method, pattern, _ := strings.Cut(name, " ")
		add(method, pattern)
	}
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
				add(strings.ToUpper(method), pattern)
			}
		}
	}
	return routes, nil
}

// planOf makes a plan of a mix out of what the code declares: the routes given, the wildcards of a
// route's pattern, and package sidebyside's caller kinds, search shapes and status classes. It copies
// no string of the mix, into the plan or into an error: a text of the mix only picks the declared one it
// equals, and one that picks none is counted (sidebyside.LeftOut).
func planOf(text []byte, routes map[string]sidebyside.PlanRoute) (sidebyside.Plan, error) {
	var mix mixFile
	if err := json.Unmarshal(text, &mix); err != nil {
		return sidebyside.Plan{}, errors.New("the mix is not JSON of the form this step reads" + placeIn(err))
	}
	if mix.Schema != mixSchema {
		return sidebyside.Plan{}, fmt.Errorf("the mix is not of schema %d, the one this step reads", mixSchema)
	}
	plan := sidebyside.Plan{Form: sidebyside.PlanForm, Mix: sumOf(text), Mixed: len(mix.Routes)}
	left := &plan.LeftOut
	for _, mixed := range mix.Routes {
		left.QueryForms += len(mixed.Forms)
		for _, key := range mixed.Keys {
			left.PathValues += len(key.Top)
		}
		route, declared := routes[mixed.Method+" "+mixed.Route]
		if !declared {
			left.Routes++
			for _, count := range mixed.Statuses {
				left.Answers += count
			}
			continue
		}
		wildcards := sidebyside.PathNames(route.Pattern)
		for _, key := range mixed.Keys {
			hole := sidebyside.PlanHole{Name: declaredName(key.Hole, wildcards, &left.Wildcards), Weights: []float64{}, Rest: key.RestWeight}
			for _, value := range key.Top {
				hole.Weights = append(hole.Weights, value.Weight)
			}
			route.Holes = append(route.Holes, hole)
		}
		route.Callers = sharesOf(mixed.CallerKinds, slices.Collect(maps.Keys(sidebyside.MixCallers)), &left.CallerKinds)
		route.Searches = sharesOf(mixed.SearchShapes, slices.Collect(maps.Keys(sidebyside.MixSearches)), &left.SearchShapes)
		route.NotModified = mixed.NotModifiedShare
		route.Statuses = map[string]int{}
		for class, count := range mixed.Statuses {
			route.Statuses[declaredName(class, sidebyside.MixStatuses, &left.StatusClasses)] += count
		}
		plan.Routes = append(plan.Routes, route)
	}
	return plan, nil
}

// declaredName is the declared name a text of the mix equals, or Other, counted.
func declaredName(text string, declared []string, unknown *int) string {
	if at := slices.Index(declared, text); at >= 0 {
		return declared[at]
	}
	*unknown++
	return sidebyside.Other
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

// sharesOf splits a mix's counts into the shares of the declared names they are counted under.
func sharesOf(counts map[string]float64, declared []string, unknown *int) map[string]float64 {
	total := 0.0
	for _, count := range counts {
		total += count
	}
	if total <= 0 {
		return nil
	}
	shares := map[string]float64{}
	for text, count := range counts {
		shares[declaredName(text, declared, unknown)] += count / total
	}
	return shares
}
