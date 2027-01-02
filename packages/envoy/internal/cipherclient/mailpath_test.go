package cipherclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
)

func pathAnswer(n int, extra map[string]any) map[string]any {
	answer := map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 900}
	for name, value := range extra {
		answer[name] = value
	}
	return answer
}

func pathClient(t *testing.T, broker *stubBroker, change func(*Config)) *Client {
	t.Helper()
	cfg := Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), Session: "ses_new", HTTP: &http.Client{Transport: ownTransport(t)},
		Random: func() float64 { return 1 }}
	change(&cfg)
	client, err := New(cfg)
	require.NoError(t, err)
	return client
}

func TestATradeWithoutThePathOptionsIsTheWholeRequestOfBefore(t *testing.T) {
	t.Parallel()
	var got string
	broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the trade's body: %v", err)
		}
		r.Header.Set("DPoP", fmt.Sprintf("<%d proof>", len(r.Header.Values("DPoP"))))
		var headers strings.Builder
		if err := r.Header.Write(&headers); err != nil {
			t.Errorf("write the trade's headers: %v", err)
		}
		got = r.Method + " " + r.RequestURI + "\r\n" + headers.String() + "\r\n" + string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token-0","token_type":"DPoP","expires_in":900}`)
	})
	client, err := New(Config{
		BrokerURL: cipheraddr.New(broker), Key: testKey(t), Subject: projectedStub(),
		Actor:   &scriptedSource{token: "machine.identity.token", tokenType: "urn:envoy:params:oauth:token-type:machine-google-identity"},
		Session: "ses_new", Projects: []string{"PRIV", "PUB"}, NoLauncherCredential: true, Scope: "read", AsOf: "2026-11-19T08:30:00Z",
		ApproveRequest: true, UserAgent: "example-client/1", HTTP: &http.Client{Transport: ownTransport(t)},
	})
	require.NoError(t, err)
	token, err := client.Token(t.Context())
	require.NoError(t, err)

	body := "actor_token=machine.identity.token&actor_token_type=urn%3Aenvoy%3Aparams%3Aoauth%3Atoken-type%3Amachine-google-identity" +
		"&approve=true&as_of=2026-11-19T08%3A30%3A00Z&client_id=dispatch-token-exchange" +
		"&grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Atoken-exchange&launcher_credential=false&projects=PRIV+PUB&scope=read&session=ses_new" +
		"&subject_token=projected.service.account.token&subject_token_type=urn%3Aenvoy%3Aparams%3Aoauth%3Atoken-type%3Akubernetes-service-account"
	require.Equal(t, "POST /v1/oauth/token\r\nAccept-Encoding: gzip\r\nContent-Length: "+strconv.Itoa(len(body))+
		"\r\nContent-Type: application/x-www-form-urlencoded\r\nDpop: <1 proof>\r\nUser-Agent: example-client/1\r\n\r\n"+body, got)
	require.Empty(t, token.Path, "a path the answer did not name")
	require.Empty(t, token.PathProblem, "a problem the answer did not name")
}

func TestReplacedSessionsGoWithEachTradeUntilAnAdmission(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) { return 200, pathAnswer(n, nil) })
	now := outageStart
	client := pathClient(t, broker, func(cfg *Config) {
		cfg.Paths = []string{"legacy", "native"}
		cfg.Replaces = []string{"ses_2", "ses_1"}
		cfg.Now = func() time.Time { return now }
	})
	trade := func() url.Values {
		t.Helper()
		_, err := client.Token(t.Context())
		require.NoError(t, err)
		now = now.Add(10 * time.Minute)
		requests := broker.Requests()
		return requests[len(requests)-1].Form
	}
	for range 2 {
		form := trade()
		require.Equal(t, []string{"legacy native"}, form["envoy_paths"])
		require.Equal(t, []string{"ses_2 ses_1"}, form["envoy_replaces"])
	}
	client.Admitted()
	form := trade()
	require.Equal(t, []string{"legacy native"}, form["envoy_paths"])
	require.NotContains(t, form, "envoy_replaces", "a trade after the admission still names the replaced sessions")
	require.Len(t, broker.Requests(), 3)
}

func TestAProgramThatNamesItsPathsAsksForTheWord(t *testing.T) {
	t.Parallel()
	words := []string{"full", "limited"}
	broker := newStubBroker(t, func(n int, form url.Values) (int, map[string]any) {
		authority := map[string]any{
			"scope": "projects", "read_only": false, "approve_only": false, "projects": []string{"INFRA"},
			"binding_generation": 0, "on_behalf_of": "person:ada@example.com",
		}
		if form.Has("envoy_member") {
			authority["member"] = words[n]
		}
		return 200, pathAnswer(n, map[string]any{"envoy_path": "native", "authority": authority})
	})
	now := outageStart
	client := pathClient(t, broker, func(cfg *Config) {
		cfg.Paths, cfg.Now = []string{"native"}, func() time.Time { return now }
	})
	for n, word := range words {
		token, err := client.Token(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"true"}, broker.Requests()[n].Form["envoy_member"])
		authority, err := token.Authority()
		require.NoError(t, err)
		require.Equal(t, word, authority.Member)
		now = now.Add(10 * time.Minute)
	}
}

func TestOnlyTheNewestSixteenReplacedSessionsAreNamed(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) { return 200, pathAnswer(n, nil) })
	var names []string
	for i := range 17 {
		names = append(names, "ses_"+strconv.Itoa(17-i))
	}
	client := pathClient(t, broker, func(cfg *Config) { cfg.Replaces = names })
	_, err := client.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, names[:16], strings.Fields(broker.Requests()[0].Form.Get("envoy_replaces")))
}

func TestAPlaceholderTradeNamesNoPathAndNoReplacedSession(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) { return 400, map[string]any{"error": "invalid_grant"} })
	client := pathClient(t, broker, func(cfg *Config) {
		cfg.Paths = []string{"native"}
		cfg.Replaces = []string{"ses_1"}
	})
	_, err := client.AirlockPlaceholder(t.Context())
	require.Error(t, err)
	require.Equal(t, []string{"client_id", "grant_type", "requested_token_type", "subject_token", "subject_token_type"}, keysOf(broker.Requests()[0].Form))
}

func tryAgainUntil(good int) func(int, url.Values) (int, map[string]any) {
	return func(n int, _ url.Values) (int, map[string]any) {
		if n < good {
			return 200, pathAnswer(n, map[string]any{"envoy_path_problem": "try_again"})
		}
		return 200, pathAnswer(n, map[string]any{"envoy_path": "native"})
	}
}

func inTurn(numbers ...float64) func() float64 {
	drawn := 0
	return func() float64 {
		number := numbers[min(drawn, len(numbers)-1)]
		drawn++
		return number
	}
}

func TestATokenToTryAgainIsAskedForAtADrawnTime(t *testing.T) {
	t.Parallel()
	want := []time.Duration{0, 20 * time.Second, 50 * time.Second, 90 * time.Second, 540 * time.Second}

	t.Run("by the callers", func(t *testing.T) {
		t.Parallel()
		broker := newStubBroker(t, tryAgainUntil(3))
		now := outageStart
		client := pathClient(t, broker, func(cfg *Config) {
			cfg.Paths = []string{"legacy", "native"}
			cfg.Now, cfg.Random = func() time.Time { return now }, inTurn(0, 0.5, 1)
		})
		var asked []time.Duration
		for ; now.Before(outageStart.Add(10 * time.Minute)); now = now.Add(time.Second) {
			before := len(broker.Requests())
			token, err := client.Token(t.Context())
			require.NoError(t, err)
			if len(broker.Requests()) > before {
				asked = append(asked, now.Sub(outageStart))
			}
			if len(asked) < len(want) {
				require.Equal(t, want[len(asked)], client.RenewalAt(token).Sub(outageStart), "what the client says of its next trade")
			}
			path, problem := "", "try_again"
			if len(asked) > 3 {
				path, problem = "native", ""
			}
			require.Equal(t, []string{path, problem}, []string{token.Path, token.PathProblem})
		}
		require.Equal(t, want, asked, "the times of the trades")
	})

	t.Run("by the renewal loop", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		clock := &waitingClock{now: outageStart, stop: ctx}
		client := pathClient(t, newStubBroker(t, tryAgainUntil(3)), func(cfg *Config) {
			cfg.Paths = []string{"legacy", "native"}
			cfg.Now, cfg.After, cfg.Random = clock.Now, clock.After, inTurn(0, 0.5, 1)
		})
		var landed []string
		var asked []time.Duration
		require.NoError(t, client.Run(ctx, func(_ context.Context, token *Token) error {
			landed, asked = append(landed, token.AccessToken), append(asked, clock.Now().Sub(outageStart))
			if len(landed) == len(want) {
				cancel()
			}
			return nil
		}))
		require.Equal(t, []string{"token-0", "token-1", "token-2", "token-3", "token-4"}, landed)
		require.Equal(t, want, asked, "the times of the trades")
	})
}

func TestAFailedTradeForATokenToTryAgainIsMadeAgainSooner(t *testing.T) {
	t.Parallel()
	outage := keySetOutage(t)
	failed, busy := outage.Asking(""), outage.Asking("60")
	answers := []*unreadablekeysettest.Answer{nil, &failed, &failed, &failed, &failed, nil, &failed, &busy, nil}
	mint := func(n int) map[string]any {
		if n == len(answers)-1 {
			return pathAnswer(n, map[string]any{"envoy_path": "native"})
		}
		return pathAnswer(n, map[string]any{"envoy_path_problem": "try_again"})
	}
	drive := map[string]func(t *testing.T, ctx context.Context, clock *waitingClock, client *Client){
		"by the callers": func(t *testing.T, ctx context.Context, clock *waitingClock, client *Client) {
			for ctx.Err() == nil {
				_, err := client.Token(t.Context())
				require.NoError(t, err)
				clock.Advance(500 * time.Millisecond)
			}
		},
		"by the renewal loop": func(t *testing.T, ctx context.Context, _ *waitingClock, client *Client) {
			require.NoError(t, client.Run(ctx, func(context.Context, *Token) error { return nil }))
		},
	}
	for _, row := range []struct {
		name   string
		number float64
		want   []time.Duration
	}{
		{"the lowest number", 0, []time.Duration{
			20 * time.Second, 7500 * time.Millisecond, 15 * time.Second, 20 * time.Second, 20 * time.Second,
			20 * time.Second, 7500 * time.Millisecond, time.Minute,
		}},
		{"the highest number", 1, []time.Duration{
			40 * time.Second, 15 * time.Second, 30 * time.Second, 40 * time.Second, 40 * time.Second,
			40 * time.Second, 15 * time.Second, time.Minute,
		}},
	} {
		for how, trade := range drive {
			t.Run(row.name+"/"+how, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				clock := &waitingClock{now: outageStart, stop: ctx}
				broker := newOutageBroker(t, clock, func(n int) *unreadablekeysettest.Answer {
					if n == len(answers)-1 {
						cancel()
					}
					return answers[min(n, len(answers)-1)]
				}, mint)
				client := outageClient(t, broker, clock, nil)
				client.random = func() float64 { return row.number }
				trade(t, ctx, clock, client)
				arrivals := broker.Arrivals()
				require.Len(t, arrivals, len(answers), "the trades, at %v", sinceStart(arrivals))
				var waits []time.Duration
				for i := 1; i < len(arrivals); i++ {
					waits = append(waits, arrivals[i].Sub(arrivals[i-1]))
				}
				require.Equal(t, row.want, waits, "the waits after each answer")
			})
		}
	}
}

func TestATokenToTryAgainIsHandedOutUntilItsEndAlone(t *testing.T) {
	t.Parallel()
	const life = 890
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n > 0 {
			return 500, map[string]any{"error": "server_error"}
		}
		return 200, pathAnswer(n, map[string]any{"envoy_path_problem": "try_again", "expires_in": life})
	})
	now := outageStart
	client := pathClient(t, broker, func(cfg *Config) {
		cfg.Paths = []string{"legacy", "native"}
		cfg.Now = func() time.Time { return now }
	})
	for second := range life + 60 {
		now = outageStart.Add(time.Duration(second) * time.Second)
		if token, err := client.Token(t.Context()); (err == nil) != (second < life) {
			t.Fatalf("%d s into a life of %d s Token = %+v, %v; want the token until its end, and an error then", second, life, token, err)
		}
	}
}

func TestTheRenewalLoopTakesATokenThatACallerAskedForInItsPlace(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var moved atomic.Int64
	now := func() time.Time { return outageStart.Add(time.Duration(moved.Load())) }
	broker := newStubBroker(t, tryAgainUntil(3))
	var client *Client
	client = pathClient(t, broker, func(cfg *Config) {
		cfg.Paths = []string{"legacy", "native"}
		cfg.Now = now
		cfg.After = func(d time.Duration) <-chan time.Time {
			if ctx.Err() != nil {
				return nil
			}
			moved.Add(int64(d))
			_, err := client.Token(ctx)
			require.NoError(t, err)
			passed := make(chan time.Time, 1)
			passed <- now()
			return passed
		}
	})
	var landed []string
	require.NoError(t, client.Run(ctx, func(_ context.Context, token *Token) error {
		landed = append(landed, token.AccessToken)
		if token.Path == "native" || len(landed) == 8 {
			cancel()
		}
		return nil
	}))
	require.Equal(t, []string{"token-0", "token-1", "token-2", "token-3"}, landed)
	require.Len(t, broker.Requests(), 4, "the loop asked beside the caller that asked when its own wait ended")
}

func TestATokenFileHandsOnThePathAndItsProblem(t *testing.T) {
	t.Parallel()
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339)
	file := func(extra string) string {
		return `{"access_token":"file-token","token_type":"DPoP","session":"session-one","expires_at":"` + expiry + `"` + extra + `}`
	}
	for _, row := range []struct {
		name, extra, path, problem, differs string
		place                               *int64
		malformed                           bool
	}{
		{name: "an older file", extra: ``},
		{name: "a path", extra: `,"envoy_path":"native"`, path: "native"},
		{name: "the path of a session that never moved", extra: `,"envoy_path":"legacy","envoy_path_place":0`, path: "legacy", place: new(int64(0))},
		{name: "the path of a session that moved there and back", extra: `,"envoy_path":"legacy","envoy_path_place":2`, path: "legacy", place: new(int64(2))},
		{name: "a path and a problem", extra: `,"envoy_path":"native","envoy_path_problem":"program_too_old"`, path: "native", problem: "program_too_old"},
		{name: "another list", extra: `,"envoy_path":"native","envoy_path_problem":"another_list","envoy_list_differs":"projects identity"`,
			path: "native", problem: "another_list", differs: "projects identity"},
		{name: "a problem alone", extra: `,"envoy_path_problem":"try_again"`, problem: "try_again"},
		{name: "a path that is no text", extra: `,"envoy_path":1`, malformed: true},
		{name: "a problem that is no text", extra: `,"envoy_path_problem":["try_again"]`, malformed: true},
		{name: "a place that is no number", extra: `,"envoy_path":"native","envoy_path_place":"1"`, malformed: true},
		{name: "a place below 0", extra: `,"envoy_path":"native","envoy_path_place":-1`, malformed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := tokenFileEnv(t)
			require.NoError(t, os.WriteFile(env[TokenFileVar], []byte(file(row.extra)), 0o600))
			token, err := tokenFileClient(t, env, false, "").Token(t.Context())
			if row.malformed {
				require.ErrorContains(t, err, "does not hold a DPoP access token")
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"file-token", row.path, row.problem, row.differs}, []string{token.AccessToken, token.Path, token.PathProblem, token.ListDiffers})
			require.Equal(t, row.place, token.PathPlace)
		})
	}
}

func TestAnAnswerWithAMalformedPathIsNoToken(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]any{"envoy_path": 7, "envoy_path_problem": 7, "envoy_list_differs": 7, "envoy_path_place": -1} {
		broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
			return 200, pathAnswer(n, map[string]any{name: value})
		})
		token, err := pathClient(t, broker, func(*Config) {}).Token(t.Context())
		require.Error(t, err, name)
		require.Nil(t, token, name)
	}
}

func TestAnAnswerNamesWhatDiffersFromTheListThatTheSessionHolds(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, pathAnswer(n, map[string]any{"envoy_path": "native", "envoy_path_problem": "another_list", "envoy_list_differs": "projects access"})
	})
	now := outageStart
	client := pathClient(t, broker, func(cfg *Config) {
		cfg.Paths, cfg.Now = []string{"legacy", "native"}, func() time.Time { return now }
	})
	for range 2 {
		token, err := client.Token(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"native", PathAnotherList, "projects access"}, []string{token.Path, token.PathProblem, token.ListDiffers})
		now = now.Add(PathAskWithin + time.Second)
	}
	require.Len(t, broker.Requests(), 1, "the client asked for another token although the one it has is admitted once the list is free")
}
