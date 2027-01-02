//go:build testhooks

package callerfixture

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/sidebyside"
)

type MountedCase struct {
	Route core.ApiRouteForTest
	Entry core.CaseEntry
}

func (at *MountedCase) Name() string {
	if at.Entry.DryRun {
		return at.Entry.Name + ", dry run"
	}
	return at.Entry.Name
}

func (mount CallerMount) Address() (method, pattern, caseName string) {
	if mount.At == nil {
		return mount.Method, mount.Pattern, ""
	}
	return mount.At.Route.Method, mount.At.Route.Pattern, mount.At.Name()
}

func CallerMountName(method, pattern, caseName string) string {
	return sidebyside.Mount{Method: method, Pattern: pattern, Case: caseName}.Name()
}

func CallerMountsOf(route core.ApiRouteForTest) []CallerMount {
	if !route.HasCases() {
		return []CallerMount{{Method: route.Method, Pattern: route.Pattern, Route: route}}
	}
	var mounts []CallerMount
	for _, entry := range route.Entries {
		mounts = append(mounts, CallerMount{Method: entry.Route.Method, Pattern: entry.Route.Pattern, Route: entry.Route, Whole: true, At: &MountedCase{route, entry}})
	}
	return mounts
}

func (mount CallerMount) ServedBy(routes []core.ApiRouteForTest) (CallerMount, bool) {
	for _, route := range routes {
		for _, served := range CallerMountsOf(route) {
			if served.Name() == mount.Name() {
				mount.Route, mount.At = served.Route, served.At
				return mount, true
			}
		}
	}
	return CallerMount{}, false
}

func (request CallerRequest) ToItsCase() CallerRequest {
	return func(t *testing.T, w *CallerWorld, mount CallerMount) func(t *testing.T) CallerBuilt {
		build := request(t, w, mount)
		return func(t *testing.T) CallerBuilt {
			built := build(t)
			built.Send.At = mount.At
			return built
		}
	}
}

func (s CallerSend) AtEntry() CallerSend {
	s.At = nil
	return s
}

func (s CallerSend) AtItsCase(t *testing.T) CallerSend {
	t.Helper()
	if s.At == nil {
		return s
	}
	asked, members := testserver.AtCase(t, s.At.Route, s.At.Entry, s.Target)
	moved := s
	moved.At, moved.Method, moved.Target = nil, asked.Method, asked.Target
	encoded := s.Raw
	if encoded == nil && s.Body != nil {
		var err error
		if encoded, err = json.Marshal(s.Body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.Method, s.Target, err)
		}
	}
	body := map[string]any{}
	readable := len(encoded) == 0 || json.Unmarshal(encoded, &body) == nil
	maps.Copy(body, members)
	asked.Body = body
	asked = testserver.NamingCase(t, s.At.Route, s.At.Entry, asked)
	moved.Target = asked.Target
	if !readable {
		return moved
	}
	testserver.RequireCase(t, s.At.Route, s.At.Entry, asked)
	if named := asked.Body.(map[string]any); len(members) > 0 || len(named) > len(body) {
		moved.Raw, moved.Body = nil, named
	}
	return moved
}
