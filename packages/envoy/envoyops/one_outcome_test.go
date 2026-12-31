package envoyops_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest/seam"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// switched is config with every bool field set, so that any switch of Config that selects another
// outcome of a rule is on.
func switched(t *testing.T, config envoyops.Config) envoyops.Config {
	t.Helper()
	v := reflect.ValueOf(&config).Elem()
	for i := range v.NumField() {
		if field := v.Field(i); field.Kind() == reflect.Bool && field.CanSet() {
			field.SetBool(true)
			t.Logf("switch %s set", v.Type().Field(i).Name)
		}
	}
	return config
}

// Spec v96 R41 gives one outcome, a refusal, and no switch of Config selects another (c-envoy-ops
// part (2)): with every bool field of Config set, without a socket, in each detection case of R7,
// the five local operations exit with NO_SOCKET, and the listener, the socket and the broker
// record nothing.
func TestNoSwitchMakesALocalOperationWithoutASocketReachTheListener(t *testing.T) {
	t.Parallel()
	calls := map[string]func(context.Context, *envoyops.Ops) error{
		"Follow": func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Follow(ctx, []string{followed})
			return err
		},
		"Unfollow": func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{followed}})
			return err
		},
		"Unfollow all": func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{All: true})
			return err
		},
		"Topics":    func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.Topics(ctx); return err },
		"ClaimRole": func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.ClaimRole(ctx, claimed); return err },
		"Inbox":     func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.Inbox(ctx, 10); return err },
	}
	for _, place := range []struct {
		name string
		rig  func(*envoyopstest.Rig) envoyops.Config
	}{
		{"sessionless", func(r *envoyopstest.Rig) envoyops.Config { return r.Config() }},
		{"an agent session with an identity", func(r *envoyopstest.Rig) envoyops.Config { return r.UnderOhMyPi(sessionA).Config() }},
		{"a live terminal session", func(r *envoyopstest.Rig) envoyops.Config {
			r.Processes = agentsessiontest.Terminal
			return r.Config()
		}},
		{"an agent session of unknown identity", func(r *envoyopstest.Rig) envoyops.Config {
			r.Processes = agentsessiontest.UnderOhMyPi
			r.Env["AGENT_SECRETS_SESSION"] = sessionC
			config := r.Config()
			config.Detect = seam.UnknownIdentity
			return config
		}},
	} {
		for name, run := range calls {
			t.Run(place.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t)
				scriptListenerRoutes(r, "")
				err := run(t.Context(), openConfig(t, switched(t, place.rig(r))))
				wantOwn(t, err, envoyops.CodeNoSocket)
				wantRoutes(t, r, map[string]int{})
				wantNoTrade(t, r)
			})
		}
	}
}

// Spec v96 R15 gives one preview, and no switch of Config selects another (c-broadcast-preview
// part (1)): with every bool field of Config set, the preview reads the whole matching set once,
// with no limit, lists it, and writes nothing, with a socket and without one.
func TestNoSwitchMakesTheBroadcastPreviewSkipItsRead(t *testing.T) {
	t.Parallel()
	for _, socket := range []bool{false, true} {
		t.Run(map[bool]string{false: "no socket", true: "a socket"}[socket], func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t)
			want := map[string]int{"listener GET /v1/sessions": 1}
			if socket {
				r.WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
				want["socket GET /session"] = 1
			} else {
				r.UnderOhMyPi(sessionA)
			}
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"}]`})
			preview, err := openConfig(t, switched(t, r.Config())).PreviewBroadcast(t.Context(), envoyops.BroadcastInput{})
			if err != nil {
				t.Fatalf("PreviewBroadcast: %v", err)
			}
			wantRoutes(t, r, want)
			if preview.Sessions == nil || len(preview.Sessions.Items) != 1 || preview.Sessions.Items[0].SessionID != sessionB {
				t.Fatalf("sessions %+v; want the listener's one session B", preview.Sessions)
			}
			if read := r.Requests("/v1/sessions"); len(read) != 1 || read[0].Query.Has("limit") {
				t.Errorf("reads %+v; want one with no limit", read)
			}
			if r.Socket != nil && len(r.Socket.Effects()) != 0 {
				t.Errorf("%d socket effects; want none", len(r.Socket.Effects()))
			}
		})
	}
}
