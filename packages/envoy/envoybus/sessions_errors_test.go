//go:build unix

package envoybus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/presence"
)

func TestTheDispatchSessionErrorsAreToldApart(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"Follows", "Resolve"} {
		for _, cause := range []string{"nobody listening", "refilling", "too_large", "busy", "bad_request", "timeout", "lost connection", "undecodable", "another request_id", "the outcome of a read", "refused replies"} {
			t.Run(operation+"/"+cause, func(t *testing.T) {
				t.Parallel()
				seed, public := testnats.User(t)
				grant := natsgrant.Dispatch(dispatchIdentity, natslayout.StoreAccountWords())
				if cause == "refused replies" {
					grant.Subscribe = []string{"example.unused"}
				}
				hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
					Publish: testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny}, Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
				}})
				link := testnats.StartProxy(t, hub.URL())
				client := connectSessions(t, link.URL(), seed)
				service := testnats.Connect(t, hub.AdminURL)
				endpoint := native.DispatchEndpointInterestsList
				if operation == "Resolve" {
					endpoint = native.DispatchEndpointSendsResolve
				}
				subject, err := native.DispatchEndpointSubject(endpoint, dispatchIdentity)
				require.NoError(t, err)
				heard := make(chan struct{}, 2)
				require.NoError(t, client.AwaitReplies(testwait.Context(t)))
				ctx := testwait.Context(t)
				if cause == "timeout" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
					defer cancel()
				}
				if cause != "nobody listening" {
					_, err := service.Subscribe(subject, func(request *nats.Msg) {
						heard <- struct{}{}
						names := listenerwire.ReadDispatchRequestNames(request.Data)
						answer := map[string]any{"request_id": names.RequestID}
						switch cause {
						case "timeout":
							return
						case "lost connection":
							link.Cut()
							return
						case "undecodable":
							_ = request.Respond([]byte("not json"))
							return
						case "another request_id":
							answer["request_id"] = "another-request"
							answer["outcome"] = "bad_request"
							answer["error"] = "wrong request"
						case "bad_request":
							answer["outcome"], answer["error"] = "bad_request", "the endpoint refused these fields"
						case "the outcome of a read":
							answer["outcome"] = "not_found"
						default:
							answer["outcome"], answer["reason"], answer["error"], answer["retry_after_ms"] = "unavailable", cause, "the endpoint's words", 1234
						}
						body, _ := json.Marshal(answer)
						_ = request.Respond(body)
					})
					require.NoError(t, err)
					require.NoError(t, service.Flush())
				}
				if operation == "Follows" {
					_, err = client.Follows(ctx, "notifications.example")
				} else {
					_, err = client.Resolve(ctx, listenerwire.SendsResolveRequest{SessionID: "ses_a"}, nil)
				}
				if cause == "nobody listening" || cause == "refused replies" {
					require.Empty(t, heard)
				} else {
					testwait.Receive(t, "the endpoint to hear the request", heard)
					if cause == "busy" {
						testwait.Receive(t, "the busy endpoint to hear the request again", heard)
					}
					require.Empty(t, heard, "a request goes out again after the answer busy alone")
				}
				switch cause {
				case "timeout":
					require.ErrorIs(t, err, context.DeadlineExceeded)
				case "lost connection":
					require.ErrorIs(t, err, bus.ErrRequestLostWithConnection)
				case "undecodable":
					require.ErrorContains(t, err, "the body is not a JSON object")
				case "another request_id":
					require.ErrorContains(t, err, `answer request_id "another-request" differs from`)
				}
				var unavailable *envoybus.ErrUnavailable
				var maybe *envoybus.ErrMayHaveActed
				var bad *envoybus.ErrBadRequest
				switch {
				case cause == "bad_request":
					require.ErrorAs(t, err, &bad)
					require.Equal(t, "the endpoint refused these fields", bad.Words)
				case operation == "Resolve" && (cause == "timeout" || cause == "lost connection" || cause == "undecodable" || cause == "another request_id" || cause == "the outcome of a read"):
					require.ErrorAs(t, err, &maybe)
				default:
					require.ErrorAs(t, err, &unavailable)
					if cause == "refilling" || cause == "too_large" || cause == "busy" {
						require.Equal(t, cause, unavailable.Reason)
						require.Equal(t, 1234*time.Millisecond, unavailable.RetryAfter)
					}
				}
				require.Equal(t, 1, boolInt(errors.As(err, &unavailable))+boolInt(errors.As(err, &maybe))+boolInt(errors.As(err, &bad)), "one error must have exactly one meaning: %v", err)
			})
		}
	}
	t.Run("busy once", func(t *testing.T) {
		t.Parallel()
		hub := testnats.StartGranted(t)
		client, service := connectSessions(t, hub.AdminURL, ""), testnats.Connect(t, hub.AdminURL)
		subject, err := native.DispatchEndpointSubject(native.DispatchEndpointInterestsList, dispatchIdentity)
		require.NoError(t, err)
		asked := 0
		_, err = service.Subscribe(subject, func(request *nats.Msg) {
			asked++
			answer := map[string]any{"request_id": listenerwire.ReadDispatchRequestNames(request.Data).RequestID}
			if asked == 1 {
				answer["outcome"], answer["reason"], answer["error"], answer["retry_after_ms"] = "unavailable", "busy", "too many requests", 1
			} else {
				answer["outcome"], answer["interests"] = "interests", []any{}
			}
			body, _ := json.Marshal(answer)
			_ = request.Respond(body)
		})
		require.NoError(t, err)
		require.NoError(t, service.Flush())
		_, err = client.Follows(testwait.Context(t), "notifications.example")
		require.NoError(t, err)
	})
	t.Run("busy, and then past the limit", func(t *testing.T) {
		t.Parallel()
		hub := testnats.StartGranted(t)
		client, service := connectSessions(t, hub.AdminURL, ""), testnats.Connect(t, hub.AdminURL)
		subject, err := native.DispatchEndpointSubject(native.DispatchEndpointSendsResolve, dispatchIdentity)
		require.NoError(t, err)
		var asked atomic.Int32
		_, err = service.Subscribe(subject, func(request *nats.Msg) {
			asked.Add(1)
			_ = request.Respond(fmt.Appendf(nil, `{"request_id":%q,"outcome":"unavailable","reason":"busy","error":"too many requests","retry_after_ms":1}`, listenerwire.ReadDispatchRequestNames(request.Data).RequestID))
		})
		require.NoError(t, err)
		require.NoError(t, service.Flush())
		_, err = client.Resolve(testwait.Context(t), listenerwire.SendsResolveRequest{SessionID: "ses_a"}, func() bool { return asked.Load() > 0 })
		require.ErrorIs(t, err, envoybus.ErrLimitPassed)
		var maybe *envoybus.ErrMayHaveActed
		require.NotErrorAs(t, err, &maybe)
		require.Equal(t, int32(1), asked.Load(), "no request goes out past the limit")
	})
	t.Run("no presence bucket", func(t *testing.T) {
		t.Parallel()
		hub := testnats.StartGranted(t)
		client := connectSessions(t, hub.AdminURL, "")
		for _, read := range []func(context.Context) error{
			func(ctx context.Context) error { _, err := client.EverySession(ctx); return err },
			func(ctx context.Context) error { _, err := client.Present(ctx, []string{"ses_missing"}); return err },
		} {
			err := read(testwait.Context(t))
			var unavailable *envoybus.ErrUnavailable
			var refused *presence.Refused
			require.ErrorAs(t, err, &unavailable)
			require.ErrorAs(t, err, &refused)
		}
	})
	t.Run("no right to the presence records", func(t *testing.T) {
		t.Parallel()
		seed, public := testnats.User(t)
		hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"example.unused"}},
			Subscribe: testnats.GrantRules{Allow: []string{natsgrant.DispatchEndpointsReplyPrefix(dispatchIdentity) + ".>"}},
		}})
		admin := testnats.Connect(t, hub.AdminURL)
		testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.PresenceBucket})
		client := connectSessions(t, hub.URL(), seed)
		require.NoError(t, client.AwaitReplies(testwait.Context(t)))
		const readers = 10
		answers := make(chan error, 2*readers+1)
		// A read that ended together with its limit would lose the refusal by chance, so many share one end.
		shared, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		defer cancel()
		for range readers {
			go func() { _, err := client.EverySession(shared); answers <- err }()
			go func() { _, err := client.Present(shared, []string{"ses_missing"}); answers <- err }()
		}
		go func() { _, err := client.EverySession(testwait.Context(t)); answers <- err }()
		guard := time.NewTimer(20 * time.Second)
		defer guard.Stop()
		for range cap(answers) {
			var err error
			select {
			case err = <-answers:
			case <-guard.C:
				t.Fatal("a presence read whose caller gives no limit outlasted the operation's own")
			}
			var unavailable *envoybus.ErrUnavailable
			var refused *presence.Refused
			require.ErrorAs(t, err, &unavailable)
			require.ErrorAs(t, err, &refused)
		}
	})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
