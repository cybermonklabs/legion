package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const anyMethod = "ANY"

var methodShape = regexp.MustCompile(`^[A-Z]+$`)

// routeFlag is the --route flag: each route as it is set, refused there when it is malformed, so the
// run never builds a server for a mistyped route.
type routeFlag []string

func (r *routeFlag) String() string { return strings.Join(*r, ", ") }

func (r *routeFlag) Set(text string) error {
	if _, _, err := parseRoute(text); err != nil {
		return err
	}
	*r = append(*r, text)
	return nil
}

func parseRoute(text string) (method, pattern string, err error) {
	method, pattern, ok := strings.Cut(strings.TrimSpace(text), " ")
	pattern = strings.TrimSpace(pattern)
	if !ok || !methodShape.MatchString(method) || !strings.HasPrefix(pattern, "/") {
		return "", "", fmt.Errorf("the route %q is not <METHOD> <pattern>, with an upper-case method or ANY and a pattern that starts with /", text)
	}
	return method, pattern, nil
}

// selectRoutes is each mount a route names by its method (ANY for every one) and its pattern, where
// * stands for any run of characters; every mount where no route is given. A route that names no
// mount is refused, as a mistyped one.
func selectRoutes(mounts []sidebyside.Mount, routes []string) ([]sidebyside.Mount, error) {
	if len(routes) == 0 {
		return mounts, nil
	}
	type route struct {
		text, method string
		pattern      *regexp.Regexp
		named        bool
	}
	var given []*route
	for _, text := range routes {
		method, pattern, err := parseRoute(text)
		if err != nil {
			return nil, err
		}
		quoted := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")
		given = append(given, &route{text: text, method: method, pattern: regexp.MustCompile("^" + quoted + "$")})
	}
	var selected []sidebyside.Mount
	for _, mount := range mounts {
		chosen := false
		for _, r := range given {
			if (r.method == anyMethod || r.method == mount.Method) && r.pattern.MatchString(mount.Pattern) {
				r.named, chosen = true, true
			}
		}
		if chosen {
			selected = append(selected, mount)
		}
	}
	for _, r := range given {
		if !r.named {
			return nil, fmt.Errorf("the route %q names no mount of the base's route table", r.text)
		}
	}
	return selected, nil
}
