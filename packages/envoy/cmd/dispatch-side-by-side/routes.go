package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

const anyMethod = "ANY"

var methodShape = regexp.MustCompile(`^[A-Z]+$`)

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
