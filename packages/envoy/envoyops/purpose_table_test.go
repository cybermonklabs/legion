package envoyops_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

const completionBound = 2 * time.Second

type completion struct {
	request *http.Request
	proxy   *url.URL
	err     error
}

func complete(c *run) {
	ctx, cancel := context.WithTimeout(c.t.Context(), completionBound)
	defer cancel()
	done := make(chan completion, 1)
	go func() {
		request, proxy, err := c.ops.CompletionRequest(ctx)
		done <- completion{request: request, proxy: proxy, err: err}
	}()
	select {
	case got := <-done:
		c.value = got
	case <-time.After(completionBound + time.Second):
		c.value = completion{err: errors.New("the completion request did not return")}
	}
}

func completionOf(t *testing.T, c *run) completion {
	t.Helper()
	got, ok := c.value.(completion)
	if !ok {
		t.Fatalf("the row ran no completion (value %T)", c.value)
	}
	return got
}

func noCandidates(t *testing.T, c *run) {
	t.Helper()
	if got := completionOf(t, c); got.request != nil {
		t.Errorf("completion built a request to %s (Authorization %q); want none", got.request.URL.Redacted(), got.request.Header.Get("Authorization"))
	}
	if c.took > completionBound+500*time.Millisecond {
		t.Errorf("completion took %s; want at most %s", c.took, completionBound)
	}
	if n := len(c.r.Listener.Requests()); n != 0 {
		t.Errorf("%d listener requests; want none", n)
	}
	if n := len(c.trades()); n != 0 {
		t.Errorf("%d trades (%v); want none", n, c.trades())
	}
}

func says(t *testing.T, c *run, words ...string) {
	t.Helper()
	text := problemText(c.problem())
	if c.err != nil {
		text += " " + c.err.Error()
	}
	for _, word := range words {
		if !strings.Contains(text, word) {
			t.Errorf("the refusal %s does not say %q", text, word)
		}
	}
}

func never(t *testing.T, c *run, secrets ...string) {
	t.Helper()
	text := problemText(c.problem())
	if c.err != nil {
		text += " " + c.err.Error()
	}
	holds(t, "the refusal", text, secrets...)
}

func sentWith(want string) func(t *testing.T, c *run) {
	return func(t *testing.T, c *run) {
		t.Helper()
		requests := c.r.Listener.Requests()
		if len(requests) == 0 {
			t.Fatalf("no listener request; want one with Authorization %q", want)
		}
		for _, request := range requests {
			if got := request.Header.Get("Authorization"); got != want {
				t.Errorf("%s %s went with Authorization %q; want %q", request.Method, request.Path, got, want)
			}
		}
	}
}

func nothingSent(t *testing.T, c *run) {
	t.Helper()
	if n := len(c.r.Listener.Requests()); n != 0 {
		t.Errorf("%d listener requests; want none", n)
	}
}

func noTrade(t *testing.T, c *run) {
	t.Helper()
	if n := len(c.trades()); n != 0 {
		t.Errorf("%d trades (%v); want none", n, c.trades())
	}
}

func all(checks ...func(*testing.T, *run)) func(*testing.T, *run) {
	return func(t *testing.T, c *run) {
		t.Helper()
		for _, check := range checks {
			check(t, c)
		}
	}
}

func tokenFile(content string) func(c *run) {
	return func(c *run) {
		path := filepath.Join(c.t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			c.t.Fatal(err)
		}
		c.r.Env["ENVOY_TOKEN_FILE"] = path
	}
}

func fileToken(token string) func(c *run) {
	return func(c *run) {
		writeSettings(c, map[string]any{"enabled": true, "url": c.r.Listener.URL(), "token": token})
	}
}

func markedCommand(rest string) func(c *run) {
	return func(c *run) {
		marker := filepath.Join(c.t.TempDir(), "ran")
		c.r.Env["MARKER_PATH"] = marker
		fileToken("!touch " + marker + "; " + rest)(c)
	}
}

func steps(fs ...func(c *run)) func(c *run) {
	return func(c *run) {
		for _, f := range fs {
			f(c)
		}
	}
}

func noBrokerRoute(c *run) {
	for _, name := range envoyopstest.BrokerVariables {
		delete(c.r.Env, name)
	}
}

func unknownIdentity(c *run) {
	c.r.UnderOhMyPi("")
	delete(c.r.Env, "OMP_SESSION_ID")
}

func foundSession(c *run) { c.r.UnderOhMyPi(ownerB) }

func pagedSessions(c *run) {
	c.r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"3"}}, Body: sessionsJSON(recipientX, recipientY, recipientZ)})
}

func tradesOnce(session string) func(t *testing.T, c *run) {
	return func(t *testing.T, c *run) {
		t.Helper()
		if got := c.trades(); len(got) != 1 || got[0] != session {
			t.Errorf("trades %v; want one naming %s", got, session)
		}
	}
}

func fifo(c *run) string {
	c.t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoy-fifo-")
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		c.t.Fatal(err)
	}
	return path
}

func pipeNeverOpened(key string) func(t *testing.T, c *run) {
	return func(t *testing.T, c *run) {
		t.Helper()
		path := c.r.Env[key]
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			_ = syscall.Close(fd)
			t.Errorf("a reader holds the named pipe %s open; want it never opened", key)
			return
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Errorf("the writer-side probe of %s answered %v; want ENXIO", key, err)
		}
	}
}

func purposeRows() []permitRow {
	sendX := sendTo(recipientX, "")
	login := "DPoP " + brokerJWT
	refuse := func(c *run) { c.r.Broker.Refuse(true) }
	var rows []permitRow
	rows = append(rows,
		permitRow{id: "C37", kind: kindNone, do: sendX,
			setup: steps(tokenFile("c37-file-tok\n"), func(c *run) { c.r.Env["ENVOY_TOKEN"] = "c37-env-other" }, fileToken("c37-ft")),
			want:  permitWant{exit: 0, sends: 1}, check: all(sentWith("Bearer c37-file-tok"), noTrade)},
		permitRow{id: "C38", kind: kindNone, do: sendX,
			setup: func(c *run) {
				c.r.Env["ENVOY_TOKEN_FILE"] = "/nonexistent/c38"
				c.r.Env["ENVOY_TOKEN"] = "c38-env-other"
			},
			want:  permitWant{exit: 1},
			check: all(nothingSent, func(t *testing.T, c *run) { says(t, c, "ENVOY_TOKEN_FILE"); noBearer(t, c, "c38-env-other") })},
		permitRow{id: "C39", kind: kindNone, do: sendX,
			setup: func(c *run) { c.r.Env["ENVOY_TOKEN_FILE"] = ""; c.r.Env["ENVOY_TOKEN"] = "c39-tok" },
			want:  permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c39-tok")},
		permitRow{id: "C40", kind: kindNone, do: sendX, setup: tokenFile(""),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { says(t, c, "names a file that is empty") })},
		permitRow{id: "C41", kind: kindNone, do: sendX, setup: tokenFile("c41left c41right"),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) {
				says(t, c, "holds whitespace or a control character")
				never(t, c, "c41left", "c41right")
			})},
		permitRow{id: "C42", kind: kindNone, do: sendX, setup: tokenFile("  c42-tok  \n"),
			want: permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c42-tok")},
		permitRow{id: "C43", kind: kindNone, do: sendX, setup: func(c *run) { c.r.Env["ENVOY_TOKEN"] = " c43-tok" },
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) {
				says(t, c, "ENVOY_TOKEN", "holds whitespace or a control character")
				never(t, c, "c43-tok")
			})},
		permitRow{id: "C44", kind: kindNone, do: sendX, setup: steps(func(c *run) { c.r.Env["ENVOY_TOKEN"] = "" }, fileToken("c44-ft")),
			want: permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c44-ft")},
		permitRow{id: "C45", kind: kindNone, do: sendX, setup: fileToken(""),
			want: permitWant{exit: 1}, check: all(nothingSent, noTrade, func(t *testing.T, c *run) { says(t, c, "envoy.token", "must be a non-empty bearer token") })},
		permitRow{id: "C46", kind: kindNone, do: sendX,
			setup: func(c *run) {
				foundSession(c)
				writeSettings(c, map[string]any{"url": c.r.Listener.URL(), "token": "c46-ft"})
			},
			want: permitWant{exit: 0, sends: 1}, check: all(func(t *testing.T, c *run) { noBearer(t, c, "c46-ft") }, tradesOnce(ownerB))},
		permitRow{id: "C47", kind: kindNone, do: sendX, setup: fileToken("!printf c47-tok"),
			want: permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c47-tok")},
		permitRow{id: "C48", kind: kindNone, do: sendX,
			setup: func(c *run) {
				dir := c.t.TempDir()
				writeFile(c.t, filepath.Join(dir, "tokfile"), "c48-tok")
				writeJSON(c.t, filepath.Join(dir, "envoy.json"), map[string]any{"envoy": map[string]any{"enabled": true, "url": c.r.Listener.URL(), "token": "!cat ./tokfile"}})
				c.r.Env["ENVOY_CONFIG_FILE"] = filepath.Join(dir, "envoy.json")
			},
			want: permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c48-tok")},
		permitRow{id: "C49", kind: kindNone, do: sendX,
			setup: func(c *run) {
				a, b := c.t.TempDir(), c.t.TempDir()
				writeFile(c.t, filepath.Join(a, "tokfile"), "c49-tok-of-a")
				writeJSON(c.t, filepath.Join(b, "real.json"), map[string]any{"envoy": map[string]any{"enabled": true, "url": c.r.Listener.URL(), "token": "!cat ./tokfile"}})
				if err := os.Symlink(filepath.Join(b, "real.json"), filepath.Join(a, "envoy.json")); err != nil {
					c.t.Fatal(err)
				}
				c.r.Env["ENVOY_CONFIG_FILE"] = filepath.Join(a, "envoy.json")
			},
			want: permitWant{exit: 0, sends: 1}, check: sentWith("Bearer c49-tok-of-a")},
		permitRow{id: "C50", kind: kindNone, do: sendX, setup: fileToken("!sleep 11; printf c50-tok"),
			want: permitWant{exit: 1}, check: all(nothingSent, noTrade, func(t *testing.T, c *run) {
				says(t, c, "did not finish within 10 s")
				if c.took < 9*time.Second || c.took > 11*time.Second {
					t.Errorf("the command stopped after %s; want 10 s", c.took)
				}
			})},
		permitRow{id: "C51", kind: kindNone, do: sendX, setup: fileToken("!printf c51-tok; exit 3"),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { says(t, c, "exited with status 3"); never(t, c, "c51-tok") })},
		permitRow{id: "C52", kind: kindNone, do: sendX, setup: fileToken(`!printf 'c52first\nc52second'`),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) {
				says(t, c, "printed more than one line, or whitespace inside its value")
				never(t, c, "c52first", "c52second")
			})},
		permitRow{id: "C53", kind: kindNone, do: sendX, setup: fileToken("!true"),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { says(t, c, "printed nothing") })},
		permitRow{id: "C54/E6-command-stderr", kind: kindNone, do: sendX, setup: fileToken("!echo c54-secret-xyz >&2; exit 1"),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { never(t, c, "c54-secret-xyz") })},
		permitRow{id: "E6-token-file", kind: kindNone, do: sendX, setup: tokenFile("a E6-FILE-MARKER"),
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { never(t, c, "E6-FILE-MARKER") })},
		permitRow{id: "E6-seed", kind: kindNone,
			setup: func(c *run) {
				writeSettings(c, map[string]any{"enabled": true, "url": c.r.Listener.URL(), "natsSeed": "a E6-SEED-MARKER"})
			},
			do: func(c *run) {
				settings, err := envoysettings.Load(c.r.Lookup, "")
				if err == nil {
					_, err = settings.CheckSeed(c.t.Context())
				}
				c.err = err
			},
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) { never(t, c, "E6-SEED-MARKER") })},
	)
	rows = append(rows,
		permitRow{id: "C69", kind: kindNone, do: sendX, setup: foundSession,
			want: permitWant{exit: 0, sends: 1}, check: all(sentWith(login), tradesOnce(ownerB))},
		permitRow{id: "C70", kind: kindNone, do: sendX, setup: func(c *run) { foundSession(c); c.gated().status = http.StatusInternalServerError },
			want: permitWant{exit: 1}, check: nothingSent},
		permitRow{id: "C71", kind: kindNone, do: sendX, setup: steps(foundSession, noBrokerRoute),
			want: permitWant{exit: 0, sends: 1}, check: sentWith("")},
		permitRow{id: "C72", kind: kindNone, do: sendX,
			setup: func(c *run) {
				foundSession(c)
				noBrokerRoute(c)
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusUnauthorized, Body: `{"code":"unauthorized","error":"c72-reason-R"}`})
			},
			want: permitWant{exit: 1, sends: 1}, check: func(t *testing.T, c *run) { says(t, c, "c72-reason-R") }},
		permitRow{id: "C73", kind: kindNone, do: sendX, setup: func(c *run) { foundSession(c); c.gated().holdTrades() },
			want: permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) {
				if c.took < 19*time.Second || c.took > 22*time.Second {
					t.Errorf("the trade stopped after %s; want 20 s", c.took)
				}
			})},
		permitRow{id: "C74", kind: kindNone, do: sendX, setup: func(c *run) { c.r.Env["AGENT_SECRETS_SESSION"] = "memory-experiment-job" },
			want: permitWant{exit: 0, sends: 1}, check: all(tradesOnce("memory-experiment-job"), func(t *testing.T, c *run) {
				for _, body := range c.bodies("/v1/messages/send") {
					if source, ok := body["source_session"]; ok && source != "" {
						t.Errorf("the body names source_session %v; want none", source)
					}
				}
			})},
		permitRow{id: "C75", kind: kindNone, do: sendX,
			setup: func(c *run) { c.r.Env["DISPATCH_SESSION_ID"] = "image-check"; c.r.Broker.RequireSession(true) },
			want:  permitWant{exit: 1}, check: all(nothingSent, func(t *testing.T, c *run) {
				for _, traded := range c.trades() {
					if traded == "image-check" {
						t.Errorf("a trade names image-check")
					}
				}
			})},
		permitRow{id: "C76", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX,
			want: permitWant{exit: 0, sends: 1}, check: all(sentWith(login), tradesOnce(ownerA))},
		permitRow{id: "C77", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX, setup: refuse,
			want: permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: nothingSent},
		permitRow{id: "C78", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX,
			setup: func(c *run) { refuse(c); c.r.Env["ENVOY_TOKEN"] = "c78-tok" },
			want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: all(nothingSent, func(t *testing.T, c *run) { noBearer(t, c, "c78-tok") })},
		permitRow{id: "C79/ENVOY_TOKEN_FILE", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX,
			setup: steps(refuse, tokenFile("c79-file-tok\n")),
			want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: nothingSent},
		permitRow{id: "C79/envoy.token", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX,
			setup: steps(refuse, fileToken("c79-ft")),
			want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: nothingSent},
		permitRow{id: "C80", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendX,
			setup: func(c *run) { c.r.Env["ENVOY_TOKEN"] = "c80-tok" },
			want:  permitWant{exit: 0, sends: 1}, check: all(sentWith(login), tradesOnce(ownerA))},
		permitRow{id: "C81", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, grantMember("envoy.send", recipientX, "delivery-1"))},
			do:    sendTo(recipientX, referenceGrantKey("envoy.send", recipientX, "delivery-1")),
			setup: func(c *run) { refuse(c); c.r.Env["ENVOY_TOKEN"] = "c81-tok" },
			want:  permitWant{exit: 1}, check: nothingSent},
		permitRow{id: "C82", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: broadcastAll,
			setup: func(c *run) { refuse(c); c.r.Env["ENVOY_TOKEN"] = "c82-tok" },
			want:  permitWant{exit: 1}, check: func(t *testing.T, c *run) { noBearer(t, c, "c82-tok") }},
		permitRow{id: "C83", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: listSessions,
			setup: func(c *run) { refuse(c); pagedSessions(c); c.r.Env["ENVOY_TOKEN"] = "c83-tok" },
			want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: nothingSent},
		permitRow{id: "C84", kind: kindProgram, reads: []agentsockettest.Answer{{Hold: true}}, do: sendX,
			setup: func(c *run) { c.r.Env["ENVOY_TOKEN"] = "c84-tok" },
			want:  permitWant{exit: 1}, check: nothingSent},
		permitRow{id: "C85", kind: kindNone, do: listSessions, setup: unknownIdentity,
			want: permitWant{exit: 1, code: envoyops.CodeUnknownIdentity}, check: all(nothingSent, noTrade)},
		permitRow{id: "C86", kind: kindNone, do: listSessions, setup: steps(unknownIdentity, pagedSessions, func(c *run) { c.r.Env["ENVOY_TOKEN"] = "c86-tok" }),
			want: permitWant{exit: 0}, check: all(sentWith("Bearer c86-tok"), func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 1 {
					t.Errorf("%d listener requests; want one", n)
				}
			})},
		permitRow{id: "C87", kind: kindNone, do: sendX, setup: steps(unknownIdentity, func(c *run) { c.r.Env["ENVOY_TOKEN"] = "c87-tok" }),
			want: permitWant{exit: 1, code: envoyops.CodeUnknownIdentity}, check: nothingSent},
		permitRow{id: "B6", kind: kindNone, do: sendX,
			setup: func(c *run) {
				foundSession(c)
				for _, name := range envoyopstest.BrokerVariables {
					if name != cipherclient.BrokerURLVar {
						delete(c.r.Env, name)
					}
				}
			},
			want: permitWant{exit: 1, code: "NOT_SIGNED_IN"}, check: nothingSent},
	)
	rows = append(rows,
		permitRow{id: "C88/E4a", kind: kindNone, do: complete,
			setup: func(c *run) { foundSession(c); c.r.Env["ENVOY_TOKEN_FILE"] = fifo(c) },
			check: all(noCandidates, pipeNeverOpened("ENVOY_TOKEN_FILE"))},
		permitRow{id: "C89/E4b", kind: kindNone, do: complete, setup: steps(foundSession, markedCommand("printf c89-tok")),
			check: all(noCandidates, markerAbsent)},
		permitRow{id: "C90/E4c", kind: kindNone, do: complete, setup: func(c *run) { foundSession(c); c.gated().holdTrades() },
			check: noCandidates},
		permitRow{id: "C91", kind: kindNone, do: complete, setup: func(c *run) { foundSession(c); c.r.Env["ENVOY_TOKEN"] = "c91-tok" },
			check: func(t *testing.T, c *run) {
				got := completionOf(t, c)
				if got.request == nil {
					t.Fatalf("completion built no request (%v); want one with the configured bearer", got.err)
				}
				if auth := got.request.Header.Get("Authorization"); auth != "Bearer c91-tok" {
					t.Errorf("the completion request carries %q; want Bearer c91-tok", auth)
				}
				if limit := got.request.URL.Query().Get("limit"); limit != "20" {
					t.Errorf("limit %q; want 20", limit)
				}
				noTrade(t, c)
			}},
		permitRow{id: "C91/literal-envoy.token", kind: kindNone, do: complete, setup: steps(foundSession, fileToken("c91-ft")),
			check: func(t *testing.T, c *run) {
				got := completionOf(t, c)
				if got.request == nil || got.request.Header.Get("Authorization") != "Bearer c91-ft" {
					t.Errorf("completion %+v; want one request with Bearer c91-ft", got)
				}
			}},
		permitRow{id: "C112/completion", kind: kindNone, do: complete,
			setup: func(c *run) {
				foundSession(c)
				c.r.Env["ENVOY_TOKEN"] = "c112-tok"
				c.r.Env["ENVOY_URL"] = "http://listener.invalid:1"
				c.r.Env["http_proxy"] = "http://proxy.invalid:3128"
			},
			check: func(t *testing.T, c *run) {
				got := completionOf(t, c)
				if got.request == nil {
					t.Fatalf("completion built no request (%v); want one through the given proxy", got.err)
				}
				if got.proxy == nil || got.proxy.String() != "http://proxy.invalid:3128" {
					t.Errorf("completion goes through %v; want http://proxy.invalid:3128 from the given http_proxy", got.proxy)
				}
			}},
		permitRow{id: "C94", kind: kindNone, do: complete,
			setup: func(c *run) {
				foundSession(c)
				writeSettings(c, map[string]any{"enabled": true, "url": "http://localhost:9020", "token": "c94-ft"})
				c.r.Env["ENVOY_URL"] = c.r.Listener.URL()
			},
			check: noCandidates},
		permitRow{id: "C94/command-token", kind: kindNone, do: complete,
			setup: func(c *run) {
				foundSession(c)
				marker := filepath.Join(c.t.TempDir(), "ran")
				c.r.Env["MARKER_PATH"] = marker
				writeSettings(c, map[string]any{"enabled": true, "url": "http://localhost:9020", "token": "!touch " + marker + "; printf c94-tok"})
				c.r.Env["ENVOY_URL"] = c.r.Listener.URL()
			},
			check: all(noCandidates, markerAbsent)},
		permitRow{id: "C95", kind: kindNone, do: complete,
			setup: func(c *run) {
				foundSession(c)
				c.r.Env["ENVOY_TOKEN"] = "c95-tok"
				writeSettings(c, map[string]any{"enabled": false, "url": c.r.Listener.URL()})
			},
			check: noCandidates},
		permitRow{id: "C17/settings-fifo", kind: kindNone, do: complete,
			setup: func(c *run) { foundSession(c); c.r.Env["ENVOY_CONFIG_FILE"] = fifo(c) },
			check: noCandidates},
		permitRow{id: "T3/managed-completion", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: complete,
			setup: steps(tokenFile("t3-file-tok\n")),
			check: noCandidates},
	)
	return rows
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialPurposeTable(t *testing.T) {
	runPermitTable(t, purposeRows())
}
