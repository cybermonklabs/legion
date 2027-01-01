//go:build testhooks

package accesslog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// Each request's time is charged to its caller in order: a signed-in person by the login, a
// session by its id whichever credential named or proved it, a personal or Kubernetes
// service-account token by its own id (never its owner or subject, so two tokens of one owner or
// one service account take two keys), and a request whose credential names no caller or no token
// id - the shared token alone, no credential, a broker token proving no session, or a token with
// an empty id - by the address the line writes, which behind a trusted proxy is the client its
// X-Forwarded-For names, never the proxy. A request the server makes for a caller it already
// resolved (WithCaller) is charged to that caller.
//
//nolint:paralleltest // it swaps the default logger in each subtest (capture, logtest.SetDefault) and reads the access lines written there.
func TestTheChargeKeysEachCredentialByItsCaller(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	direct := func(*testing.T) *http.Request { return httptest.NewRequest(http.MethodGet, "/r", nil) }
	const serviceSubject = "system:serviceaccount:example-ns:example-worker"
	for _, row := range []struct {
		name        string
		request     func(t *testing.T) *http.Request
		note        func(ctx context.Context)
		kind, key   string
		lineCarries []string
		lineForbids []string
		wantCaller  [2]string
	}{
		{
			name:        "a person, by the login",
			request:     direct,
			note:        func(ctx context.Context) { Note(ctx, KindUser, "sami@d.example") },
			kind:        "person",
			key:         "sami@d.example",
			lineCarries: []string{"caller_kind=user", "caller=sami@d.example"},
		},
		{
			name:    "a session noted after a personal token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindToken, "owner@d.example", "tok-1")
				Note(ctx, KindSession, "session-0123456789abcdef")
			},
			kind:        "session",
			key:         "session-0123456789abcdef",
			lineCarries: []string{"caller_kind=session", "caller=session-0123456789abcdef", "credential=token:owner@d.example"},
		},
		{
			name:    "a session a personal token's request names, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindToken, "owner@d.example", "tok-1")
				NoteActingSession(ctx, "session-acting-0123456789")
			},
			kind:        "session",
			key:         "session-acting-0123456789",
			lineCarries: []string{"caller_kind=session", "caller=session-acting-0123456789", "credential=token:owner@d.example"},
			wantCaller:  [2]string{KindToken, "owner@d.example"},
		},
		{
			name:    "a session a service-account token's request names, by the session",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "44444444-5555-4666-8777-888888888888")
				NoteActingSession(ctx, "session-acting-of-a-workload")
			},
			kind:        "session",
			key:         "session-acting-of-a-workload",
			lineCarries: []string{"caller_kind=session", "caller=session-acting-of-a-workload", "credential=service:" + serviceSubject},
			wantCaller:  [2]string{KindService, serviceSubject},
		},
		{
			name: "a session named on a request made for a person, by the person",
			request: func(t *testing.T) *http.Request {
				request, err := http.NewRequestWithContext(WithCaller(t.Context(), KindUser, "alice"), http.MethodGet, "https://dispatch.example/r", nil)
				if err != nil {
					t.Fatalf("build the request: %v", err)
				}
				return request
			},
			note:        func(ctx context.Context) { NoteActingSession(ctx, "session-of-no-token") },
			kind:        "person",
			key:         "alice",
			lineCarries: []string{"caller_kind=user", "caller=alice"},
			lineForbids: []string{"credential", "session-of-no-token"},
			wantCaller:  [2]string{KindUser, "alice"},
		},
		{
			name:    "a session noted after the shared token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				Note(ctx, KindSharedToken, "")
				Note(ctx, KindSession, "session-fedcba9876543210")
			},
			kind:        "session",
			key:         "session-fedcba9876543210",
			lineCarries: []string{"caller_kind=session", "caller=session-fedcba9876543210", "credential=shared-token"},
		},
		{
			name:    "a session the server accepts for the shared token, by the session",
			request: direct,
			note: func(ctx context.Context) {
				Note(ctx, KindSharedToken, "")
				NoteActingSession(ctx, "session-accepted-for-the-shared-token")
			},
			kind:        "session",
			key:         "session-accepted-for-the-shared-token",
			lineCarries: []string{"caller_kind=session", "caller=session-accepted-for-the-shared-token", "credential=shared-token"},
		},
		{
			name:        "a personal token, by its id",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "tok-personal-1") },
			kind:        "token",
			key:         "tok-personal-1",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example"},
		},
		{
			name:        "a second personal token of the same owner, by its own id",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "tok-personal-2") },
			kind:        "token",
			key:         "tok-personal-2",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example"},
		},
		{
			name:    "a service-account token, by its jti",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "11111111-2222-4333-8444-555555555555")
			},
			kind:        "token",
			key:         "11111111-2222-4333-8444-555555555555",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject},
		},
		{
			name:    "a service-account token with no jti, by its pod uid",
			request: direct,
			note: func(ctx context.Context) {
				NoteToken(ctx, KindService, serviceSubject, "33333333-4444-4555-8666-777777777777")
			},
			kind:        "token",
			key:         "33333333-4444-4555-8666-777777777777",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject},
		},
		{
			name:        "a service-account token with neither jti nor pod uid, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindService, serviceSubject, "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=service", "caller=" + serviceSubject, "address=192.0.2.1"},
		},
		{
			name:        "a broker token that names no actor, by its session",
			request:     direct,
			note:        func(ctx context.Context) { NoteBrokerToken(ctx, "alice@d.example", "ses_broker_1", "ses_broker_1") },
			kind:        "session",
			key:         "ses_broker_1",
			lineCarries: []string{"caller_kind=session", "caller=ses_broker_1", "credential=broker-token:alice@d.example"},
			wantCaller:  [2]string{KindBrokerToken, "alice@d.example"},
		},
		{
			name:        "a broker token that proves no session, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteBrokerToken(ctx, "alice@d.example", "", "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=broker-token", "caller=alice@d.example", "address=192.0.2.1"},
			lineForbids: []string{"credential"},
			wantCaller:  [2]string{KindBrokerToken, "alice@d.example"},
		},
		{
			name:    "a broker token then its session",
			request: direct,
			note: func(ctx context.Context) {
				NoteBrokerToken(ctx, "alice@d.example", "ses_broker_2", "ses_broker_2")
				Note(ctx, KindSession, "ses_broker_2")
			},
			kind:        "session",
			key:         "ses_broker_2",
			lineCarries: []string{"caller_kind=session", "caller=ses_broker_2", "credential=broker-token:alice@d.example"},
			wantCaller:  [2]string{KindSession, "ses_broker_2"},
		},
		{
			name:        "the shared token alone, by the address",
			request:     direct,
			note:        func(ctx context.Context) { Note(ctx, KindSharedToken, "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=shared-token", "caller=", "host=example.com", "address=192.0.2.1"},
		},
		{
			name:        "no credential, by the address",
			request:     direct,
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=anonymous", "caller=", "host=example.com", "address=192.0.2.1"},
		},
		{
			name:        "a personal token whose id is empty, by the address",
			request:     direct,
			note:        func(ctx context.Context) { NoteToken(ctx, KindToken, "owner@d.example", "") },
			kind:        "address",
			key:         "192.0.2.1",
			lineCarries: []string{"caller_kind=token", "caller=owner@d.example", "address=192.0.2.1"},
		},
		{
			name: "a request through a trusted proxy, by the client its X-Forwarded-For names",
			request: func(t *testing.T) *http.Request {
				request := httptest.NewRequest(http.MethodGet, "/r", nil)
				request.RemoteAddr = "10.0.0.5:40000"
				request.Header.Set("X-Forwarded-For", "198.51.100.8, 203.0.113.1")
				address, err := auth.ResolveForwardedAddress(request, trusted)
				if err != nil {
					t.Fatalf("resolve the address behind the trusted proxy: %v", err)
				}
				return request.WithContext(auth.WithForwardedAddress(request.Context(), address))
			},
			kind:        "address",
			key:         "198.51.100.8",
			lineCarries: []string{"address=198.51.100.8", "peer=10.0.0.5"},
		},
		{
			name: "a request made for a caller it resolved (WithCaller)",
			request: func(t *testing.T) *http.Request {
				request, err := http.NewRequestWithContext(WithCaller(t.Context(), KindUser, "alice"), http.MethodGet, "https://dispatch.example/r", nil)
				if err != nil {
					t.Fatalf("build the request: %v", err)
				}
				return request
			},
			kind:        "person",
			key:         "alice",
			lineCarries: []string{"caller_kind=user", "caller=alice"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := capture(t)
			shares := NewShares(metrics.New(), clocktest.New(testMinute))
			var charges []accesslogtest.Charge
			shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
				charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
			})
			Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if row.note != nil {
					row.note(r.Context())
				}
				if row.wantCaller[0] != "" {
					gotKind, gotID := Caller(r.Context())
					if [2]string{gotKind, gotID} != row.wantCaller {
						t.Errorf("Caller(ctx) = (%q, %q), want %q", gotKind, gotID, row.wantCaller)
					}
				}
				TimingOf(r.Context()).AddDatabase(7*time.Millisecond, 1)
			}), shares).ServeHTTP(httptest.NewRecorder(), row.request(t))
			got := line(t, logged)
			carries(t, got, row.lineCarries...)
			for _, forbid := range row.lineForbids {
				if strings.Contains(got, forbid) {
					t.Errorf("access-log line %q carries forbidden %q", got, forbid)
				}
			}
			want := []accesslogtest.Charge{{Kind: row.kind, Key: row.key, Spent: 7 * time.Millisecond}}
			if !slices.Equal(charges, want) || accesslogtest.Timings(t, got)[0] != 7 {
				t.Fatalf("the request's charges are %+v, want %+v, the 7 ms its handler spent, which its line writes as db_ms; its line: %s", charges, want, got)
			}
		})
	}

	for _, pair := range []struct {
		name, kind, owner, idA, idB string
	}{
		{"two tokens of one owner, two keys", KindToken, "owner@d.example", "tok-alpha", "tok-beta"},
		{"two tokens of one service account, two keys", KindService, serviceSubject, "jti-alpha", "jti-beta"},
	} {
		t.Run(pair.name, func(t *testing.T) {
			_ = capture(t)
			shares := NewShares(metrics.New(), clocktest.New(testMinute))
			var charges []accesslogtest.Charge
			shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
				charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
			})
			for _, id := range []string{pair.idA, pair.idB} {
				Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					NoteToken(r.Context(), pair.kind, pair.owner, id)
					TimingOf(r.Context()).AddDatabase(7*time.Millisecond, 1)
				}), shares).ServeHTTP(httptest.NewRecorder(), direct(t))
			}
			want := []accesslogtest.Charge{{Kind: "token", Key: pair.idA, Spent: 7 * time.Millisecond}, {Kind: "token", Key: pair.idB, Spent: 7 * time.Millisecond}}
			if !slices.Equal(charges, want) {
				t.Fatalf("charges = %+v, want %+v", charges, want)
			}
		})
	}
}
