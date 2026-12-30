package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestRouteHooks are the two hooks a load test sets on a route of the table, each under
// a server built with the testhooks tag alone (cmd/dispatch), which production never runs:
//
//   - DelayRoute's every request waits Delay before the route's handler runs, inside the time its
//     access-log line and its series record (accesslog.Observer), so the server's own time shows
//     the delay: what the load test's judge must see fail (DISPATCH_TEST_ROUTE_DELAY).
//   - PlantRoute's every 2xx JSON answer holds one item more: a member "planted", or one element
//     more for an array answer, holding PlantIssue's GET /api/v1/issues/{key} answer as the server's
//     own viewer reads it (model.ServerReader), whatever the caller may read: what the load test's
//     access probe must count as a leak (DISPATCH_TEST_PLANT_ITEM).
//
// A route is "<METHOD> <pattern>", as the table mounts it (ParseTestRouteHook); empty is none.
// They reach the server as Deps.TestRouteHooks, so register refuses a hook on a route its table
// does not mount (UnmountedTestRouteHooks), wraps the hooked routes alone, and mounts every other
// route's handler as it is.
type TestRouteHooks struct {
	DelayRoute string
	Delay      time.Duration
	PlantRoute string
	PlantIssue string
}

// ParseTestRouteHook reads one route hook's value, `<METHOD> <pattern>=<argument>`, answering the
// route as "<METHOD> <pattern>" and the argument as it stands. It reads the value's syntax alone,
// and the route table not at all: register refuses a route the table does not mount
// (UnmountedTestRouteHooks).
func ParseTestRouteHook(value string) (route, argument string, err error) {
	route, argument, ok := strings.Cut(strings.TrimSpace(value), "=")
	method, pattern, spaced := strings.Cut(strings.TrimSpace(route), " ")
	if !ok || !spaced || method == "" || strings.TrimSpace(pattern) == "" || strings.TrimSpace(argument) == "" {
		return "", "", fmt.Errorf("%q is not <METHOD> <pattern>=<value>", value)
	}
	return method + " " + strings.TrimSpace(pattern), strings.TrimSpace(argument), nil
}

func UnmountedTestRouteHooks(hooks TestRouteHooks, routes []ApiRoute) []string {
	var unmounted []string
	for _, hook := range []struct{ setting, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", hooks.DelayRoute},
		{"DISPATCH_TEST_PLANT_ITEM", hooks.PlantRoute},
	} {
		if hook.route != "" && !slices.ContainsFunc(routes, func(mounted ApiRoute) bool { return mounted.Method+" "+mounted.Pattern == hook.route }) {
			unmounted = append(unmounted, hook.setting+": the route table mounts no "+hook.route)
		}
	}
	return unmounted
}

func (s *Server) TestRouteHooked(route ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hooks, name := s.Deps.TestRouteHooks, route.Method+" "+route.Pattern
	if hooks.DelayRoute == name && hooks.Delay > 0 {
		delayed := handler
		handler = func(w http.ResponseWriter, r *http.Request) {
			if err := s.Clock().Sleep(r.Context(), hooks.Delay); err != nil {
				return
			}
			delayed(w, r)
		}
	}
	if hooks.PlantRoute == name {
		planted := handler
		handler = func(w http.ResponseWriter, r *http.Request) {
			s.plantItem(w, r, hooks.PlantIssue, planted)
		}
	}
	return handler
}

const plantedMember = "planted"

func (s *Server) plantItem(w http.ResponseWriter, r *http.Request, issue string, handler http.HandlerFunc) {
	held := &heldAnswer{header: w.Header()}
	handler(held, r)
	body := held.body.Bytes()
	status := held.status
	if status == 0 {
		status = http.StatusOK
	}
	if planted, err := s.withPlantedItem(r.Context(), status, w.Header(), body, issue); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("plant %s in the answer: %w", issue, err))
		return
	} else if planted != nil {
		body = planted
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) withPlantedItem(ctx context.Context, status int, header http.Header, body []byte, issue string) ([]byte, error) {
	media, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	trimmed := bytes.TrimSpace(body)
	if status < 200 || status > 299 || media != "application/json" || len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, nil
	}
	read, err := s.readIssue(ctx, model.ServerReader, issue, false, everyIssueReadPart)
	if err != nil {
		return nil, err
	}
	item, err := json.Marshal(read)
	if err != nil {
		return nil, err
	}
	if trimmed[0] == '[' {
		var elements []json.RawMessage
		if err := json.Unmarshal(trimmed, &elements); err != nil {
			return nil, err
		}
		return json.Marshal(append(elements, item))
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil {
		return nil, err
	}
	if _, taken := members[plantedMember]; taken {
		return nil, errors.New("the answer holds a member " + strconv.Quote(plantedMember) + " already")
	}
	members[plantedMember] = item
	return json.Marshal(members)
}

type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) Header() http.Header { return h.header }

func (h *heldAnswer) WriteHeader(status int) {
	if h.status == 0 {
		h.status = status
	}
}

func (h *heldAnswer) Write(body []byte) (int, error) {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	return h.body.Write(body)
}
