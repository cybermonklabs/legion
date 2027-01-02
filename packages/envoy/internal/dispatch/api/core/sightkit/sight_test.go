package sightkit

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type mount string

func (route mount) ServedRoute() (string, bool) { return string(route), route != "" }

func TestARequestSeesNothingUntilItsViewerIsReadAndTheServersOwnWorkSeesEverything(t *testing.T) {
	t.Parallel()
	const project = "FERRY"
	request := func(read bool, viewer model.Viewer, err error) context.Context {
		lazy := &LazyViewer{Viewer: viewer, Err: err}
		lazy.Read.Store(read)
		return context.WithValue(t.Context(), RequestViewerKey{}, lazy)
	}
	served := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{})
	mounted := func(route string) context.Context {
		return context.WithValue(t.Context(), wirekit.MountKey{}, mount(route))
	}
	for _, row := range []struct {
		name                string
		ctx                 context.Context
		carried, read, sees bool
	}{
		{"the server's own work", t.Context(), false, false, true},
		{"the server's own work under a mount of no route", mounted(""), false, false, true},
		{"a request that net/http serves and that carries no viewer", served, true, false, false},
		{"a request to a mounted route that carries no viewer", mounted("GET /ferries"), true, false, false},
		{"work that outlives a request that carries no viewer", context.WithoutCancel(served), true, false, false},
		{"a request whose viewer nobody has read", request(false, model.Viewer{}, nil), true, false, false},
		{"a request whose viewer could not be read", request(true, model.Viewer{}, errors.New("the database is away")), true, true, false},
		{"a limited member who does not see the project", request(true, model.Viewer{Restricted: true}, nil), true, true, false},
		{"a limited member who sees the project", request(true, model.Viewer{Restricted: true, Sees: []string{project}}, nil), true, true, true},
		{"a person who sees every project", request(true, model.Viewer{Open: true}, nil), true, true, true},
	} {
		viewer, carried := ViewerFrom(row.ctx)
		if _, read := ReadViewerFrom(row.ctx); carried != row.carried || read != row.read {
			t.Errorf("%s: a viewer is carried %t and read %t, want %t and %t", row.name, carried, read, row.carried, row.read)
		}
		if carried && viewer.Restricted == viewer.Open {
			t.Errorf("%s: the viewer %+v is both limited and open, or neither", row.name, viewer)
		}
		if sees := ProjectSeen(row.ctx)(project); sees != row.sees {
			t.Errorf("%s: sees the project %t, want %t", row.name, sees, row.sees)
		}
	}
}

//nolint:paralleltest // it captures the process's default logger, which the tests that run beside it also write to
func TestARequestWhoseCallersSightIsNotReadIsLoggedOnceWithItsRoute(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	const route = "GET /logged-ferries"
	t.Cleanup(func() {
		loggedUnseen.Range(func(logged, _ any) bool {
			if logged.(unseenRoute).route == route {
				loggedUnseen.Delete(logged)
			}
			return true
		})
	})
	none := context.WithValue(t.Context(), wirekit.MountKey{}, mount(route))
	unread := context.WithValue(none, RequestViewerKey{}, &LazyViewer{})
	for _, ctx := range []context.Context{t.Context(), none, none, unread, unread} {
		ViewerFrom(ctx)
		ReadViewerFrom(ctx)
	}
	var logged []string
	for _, record := range records.Records() {
		line := record.Level.String()
		record.Attrs(func(attr slog.Attr) bool {
			line += " " + attr.Key + "=" + attr.Value.String()
			return true
		})
		logged = append(logged, line)
	}
	if want := []string{
		"ERROR route=" + route + " reason=the request carries no viewer",
		"ERROR route=" + route + " reason=nobody has read what the caller sees",
	}; !slices.Equal(logged, want) {
		t.Errorf("the log has the lines %q, want %q", logged, want)
	}
}
