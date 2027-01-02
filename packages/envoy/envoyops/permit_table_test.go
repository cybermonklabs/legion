package envoyops_test

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

type permitWant struct {
	exit      int
	code      string
	status    int
	sends     int
	publishes int
	local     int
}

type permitRow struct {
	id    string
	kind  string
	reads []agentsockettest.Answer
	setup func(c *run)
	do    func(c *run)
	want  permitWant
	check func(t *testing.T, c *run)
}

func aliasOf(owner, child string) string { return listenerclienttest.TaskAlias(owner, child) }

func replyMember(value string) string {
	if value == "null" {
		return `,"reply_address":null`
	}
	return `,"reply_address":"` + value + `"`
}

func stalledRefusalPath(t *testing.T, status int) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoy-stall-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		for _, conn := range conns {
			_ = conn.Close()
		}
		_ = os.RemoveAll(dir)
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, conn)
			go func() {
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: 200\r\n\r\n{\"code\":\"", status, http.StatusText(status))
			}()
		}
	}()
	return path
}

func stepApplied(t *testing.T, c *run) map[string]string {
	t.Helper()
	var result envoyops.BroadcastResult
	switch v := c.value.(type) {
	case envoyops.BroadcastResult:
		result = v
	default:
		t.Fatalf("value %T is no broadcast result", c.value)
	}
	out := map[string]string{}
	for _, step := range append(slices.Clone(result.Sent), result.Failed...) {
		out[step.Session] = step.Applied()
	}
	return out
}

func sentTo(c *run) []string {
	var out []string
	for _, b := range c.bodies("/v1/messages/send") {
		out = append(out, fmt.Sprint(b["target_session"]))
	}
	return out
}

func eachKind(id string, f func(kind string) permitRow) []permitRow {
	var rows []permitRow
	for _, kind := range []string{kindProgram, kindTerminal, kindHarness} {
		row := f(kind)
		row.id, row.kind = id+"/"+kind, kind
		rows = append(rows, row)
	}
	return rows
}

func permitRows() []permitRow {
	var rows []permitRow
	rows = append(rows, eachKind("B01", func(kind string) permitRow {
		return permitRow{
			reads: []agentsockettest.Answer{ofKind(kind, ownerA, "")},
			setup: func(c *run) { c.r.UnderOhMyPi(ownerB) },
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := firstBody(c, "/v1/messages/send")["source_session"]; got != ownerA {
					t.Errorf("source_session = %v; want %s", got, ownerA)
				}
				onlyTrades(t, c, ownerA)
				if w := c.wire.writes("/v1/messages/send"); len(w) != 1 || w[0].gets < 2 {
					t.Errorf("GET /session reads before the write = %+v; want the pin and at least one more", w)
				}
			},
		}
	})...)
	for _, op := range []struct {
		name string
		do   func(*run)
	}{
		{"follow", followTopics(teamTopic)},
		{"unfollow", unfollowTopics(teamTopic)},
		{"unfollow-all", unfollowTopics()},
		{"claim", claimRole("infra-lead")},
	} {
		rows = append(rows, permitRow{
			id: "B02/" + op.name, kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			do:    op.do,
			want:  permitWant{exit: 0, local: 1},
			check: func(t *testing.T, c *run) {
				requests := c.r.Socket.Requests()
				gets := 0
				for i, request := range requests {
					if request.Method == http.MethodGet && request.Path == "/session" {
						gets++
						continue
					}
					if request.Method != http.MethodPost {
						continue
					}
					if gets < 2 || i == 0 || requests[i-1].Path != "/session" {
						t.Errorf("the local write came after %d GET /session reads (previous %v); want a pin and a fresh read just before it", gets, requests[max(i-1, 0)].Path)
					}
					for _, member := range []string{`"session`, `"source_session"`, `"sender"`} {
						if strings.Contains(string(request.Body), member) {
							t.Errorf("the local request %s names %s", request.Body, member)
						}
					}
				}
				for _, request := range requests {
					if request.Header.Get("Authorization") != "" {
						t.Errorf("a socket request carried a login")
					}
				}
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want none", n)
				}
			},
		})
	}
	rows = append(rows,
		permitRow{id: "B03/missing-path", kind: kindNone,
			setup: func(c *run) {
				c.r.UnderOhMyPi(ownerB)
				c.r.Env["ENVOY_TOKEN"] = "tok-b03"
				c.r.Env["ENVOY_AGENT_SOCKET"] = agentsockettest.RefusedPath(c.t)
			},
			do:   sendTo(recipientX, ""),
			want: permitWant{exit: 1, code: "not_connected"},
			check: func(t *testing.T, c *run) {
				if c.took < envoyopstest.SocketBound-200*time.Millisecond || c.took > envoyopstest.SocketBound+1500*time.Millisecond {
					t.Errorf("ended after %s; want the socket bound %s", c.took, envoyopstest.SocketBound)
				}
				if n := len(c.r.Listener.Requests()) + len(c.trades()); n != 0 {
					t.Errorf("%d listener requests or trades; want none", n)
				}
			},
		},
		permitRow{id: "B03/accept-close", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: func(c *run) {
				c.r.UnderOhMyPi(ownerB)
				c.r.Env["ENVOY_TOKEN"] = "tok-b03"
				c.r.Socket.RefuseDials(func(int) bool { return true })
			},
			do:   sendTo(recipientX, ""),
			want: permitWant{exit: 1, code: "not_connected"},
			check: func(t *testing.T, c *run) {
				if dials := c.r.Socket.Dials(); dials < 10 || dials > 80 {
					t.Errorf("%d dials in the %s bound; want one about every 50 ms", dials, envoyopstest.SocketBound)
				}
				if n := len(c.r.Listener.Requests()) + len(c.trades()); n != 0 {
					t.Errorf("%d listener requests or trades; want none", n)
				}
			},
		},
		permitRow{id: "B04", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), {Hold: true}},
			setup: func(c *run) { c.r.UnderOhMyPi(ownerB); c.r.Env["ENVOY_TOKEN"] = "tok-b04" },
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 1},
			check: func(t *testing.T, c *run) { onlyTrades(t, c, ownerA); noBearer(t, c, "tok-b04") },
		},
	)
	for _, start := range []string{`"bad"`, `""`, ``, `null`} {
		body := `{"session":` + start + `,"connected":true}`
		if start == `` {
			body = `{"connected":true}`
		}
		rows = append(rows, permitRow{id: "B05/" + start, kind: kindProgram,
			reads: []agentsockettest.Answer{{Body: body}},
			setup: func(c *run) { c.r.UnderOhMyPi(ownerB) },
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 1, code: envoyops.CodeInvalidSocketSession},
			check: func(t *testing.T, c *run) {
				if n := len(c.trades()); n != 0 {
					t.Errorf("%d trades; want none", n)
				}
			},
		})
	}
	for _, value := range []string{`123`, `true`, `{}`, `[]`} {
		bad := agentsockettest.Answer{Body: `{"session":` + value + `,"connected":true}`}
		rows = append(rows,
			permitRow{id: "B06/startup/" + value, kind: kindProgram, reads: []agentsockettest.Answer{bad},
				do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: envoyops.CodeInvalidSocketSession},
				check: func(t *testing.T, c *run) {
					if n := len(c.trades()); n != 0 {
						t.Errorf("%d trades; want none", n)
					}
				},
			},
			permitRow{id: "B06/fresh/" + value, kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), bad},
				do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: envoyops.CodeInvalidSocketSession}},
		)
	}
	for _, broken := range []struct {
		name   string
		answer agentsockettest.Answer
	}{{"cut", agentsockettest.Answer{Body: `{"session":`, Cut: true}}, {"held", agentsockettest.Answer{Hold: true}}} {
		rows = append(rows,
			permitRow{id: "B07/startup/" + broken.name, kind: kindProgram, reads: []agentsockettest.Answer{broken.answer},
				setup: func(c *run) { c.r.UnderOhMyPi(ownerB); c.r.Env["ENVOY_TOKEN"] = "tok-b07" },
				do:    sendTo(recipientX, ""), want: permitWant{exit: 1},
				check: func(t *testing.T, c *run) {
					if n := len(c.trades()); n != 0 {
						t.Errorf("%d trades; want none", n)
					}
				},
			},
			permitRow{id: "B07/fresh/" + broken.name, kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), broken.answer},
				setup: func(c *run) { c.r.Env["ENVOY_TOKEN"] = "tok-b07" },
				do:    sendTo(recipientX, ""), want: permitWant{exit: 1},
				check: func(t *testing.T, c *run) { onlyTrades(t, c, ownerA); noBearer(t, c, "tok-b07") },
			},
		)
	}
	rows = append(rows,
		permitRow{id: "B08", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(strings.ToUpper(ownerA), "")},
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := firstBody(c, "/v1/messages/send")["source_session"]; got != ownerA {
					t.Errorf("source_session = %v; want the owner %s", got, ownerA)
				}
				onlyTrades(t, c, ownerA)
			},
		},
		permitRow{id: "B09/send", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			do:    changeAfterPin(envoyopstest.SocketSession(ownerB, ""), sendTo(recipientX, "")),
			want:  permitWant{exit: 1, code: "SESSION_CHANGED"},
			check: func(t *testing.T, c *run) { onlyTrades(t, c, ownerA) },
		},
		permitRow{id: "B09/follow", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			do:    changeAfterPin(envoyopstest.SocketSession(ownerB, ""), followTopics(teamTopic)),
			want:  permitWant{exit: 1, code: "SESSION_CHANGED"},
		},
		permitRow{id: "B09/send/slow-first-dial", kind: kindProgram,
			reads: []agentsockettest.Answer{slowAnswer(envoyopstest.SocketSession(ownerA, ""))},
			do:    changeAfterPin(envoyopstest.SocketSession(ownerB, ""), sendTo(recipientX, "")),
			want:  permitWant{exit: 1, code: "SESSION_CHANGED"},
			check: func(t *testing.T, c *run) { onlyTrades(t, c, ownerA) },
		},
		permitRow{id: "B09/follow/slow-first-dial", kind: kindProgram,
			reads: []agentsockettest.Answer{slowAnswer(envoyopstest.SocketSession(ownerA, ""))},
			do:    changeAfterPin(envoyopstest.SocketSession(ownerB, ""), followTopics(teamTopic)),
			want:  permitWant{exit: 1, code: "SESSION_CHANGED"},
		},
	)
	for _, tc := range []struct {
		id, member, source string
	}{
		{"B10", "", ownerA},
		{"B11", replyMember(aliasOf(ownerA, "child")), aliasOf(ownerA, "child")},
		{"B12", replyMember("null"), ""},
	} {
		rows = append(rows, permitRow{id: tc.id, kind: kindTerminal,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, tc.member)},
			do: func(c *run) {
				sendTo(recipientX, "")(c)
				if c.err != nil {
					return
				}
				viewSelf(c)
			},
			want: permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				body := firstBody(c, "/v1/messages/send")
				source, named := body["source_session"]
				if tc.source == "" && named || tc.source != "" && source != tc.source {
					t.Errorf("source_session = %v (present %t); want %q", source, named, tc.source)
				}
				if self := c.value.(envoyops.Self); self.ReplyAddress != tc.source {
					t.Errorf("session view --self reply address = %q; want %q", self.ReplyAddress, tc.source)
				}
				if auth := firstHeader(c, "/v1/messages/send").Get("Authorization"); !strings.HasPrefix(auth, "DPoP ") {
					t.Errorf("the send went with %q; want the owner's login", auth)
				}
				onlyTrades(t, c, ownerA)
			},
		})
	}
	rows = append(rows,
		permitRow{id: "B13", kind: kindTerminal,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "ghost")))},
			setup: func(c *run) {
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusForbidden, Body: `{"code":"FORBIDDEN","error":"the alias is not registered"}`})
			},
			do:   sendTo(recipientX, ""),
			want: permitWant{exit: 1, status: http.StatusForbidden, sends: 1},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Effects("/v1/messages/send")); n != 0 {
					t.Errorf("%d stored; want none", n)
				}
			},
		},
		permitRow{id: "B14", kind: kindTerminal,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerB, "child")))},
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 1, code: "CREDENTIAL_SESSION_MISMATCH"},
		},
	)
	for _, member := range []string{replyMember(aliasOf(ownerA, "child")), replyMember("null"), ""} {
		rows = append(rows, permitRow{id: "B15/" + member, kind: kindTerminal,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, member)},
			do:    publishTo(teamTopic, ""),
			want:  permitWant{exit: 0, publishes: 1},
			check: func(t *testing.T, c *run) {
				if got := firstBody(c, "/v1/messages/publish")["source_session"]; got != ownerA {
					t.Errorf("publish source_session = %v; want the owner %s", got, ownerA)
				}
			},
		})
	}
	for _, tc := range []struct {
		name, first, fresh, source string
	}{
		{"old-new", replyMember(aliasOf(ownerA, "old")), replyMember(aliasOf(ownerA, "new")), aliasOf(ownerA, "new")},
		{"absent-null", "", replyMember("null"), ""},
		{"null-absent", replyMember("null"), "", ownerA},
	} {
		reads := []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, tc.first), envoyopstest.SocketSession(ownerA, tc.fresh)}
		rows = append(rows,
			permitRow{id: "B16/send/" + tc.name, kind: kindTerminal, reads: reads,
				do: sendTo(recipientX, ""), want: permitWant{exit: 0, sends: 1},
				check: func(t *testing.T, c *run) {
					source, named := firstBody(c, "/v1/messages/send")["source_session"]
					if tc.source == "" && named || tc.source != "" && source != tc.source {
						t.Errorf("source_session = %v (present %t); want the fresh read's %q", source, named, tc.source)
					}
				},
			},
			permitRow{id: "B16/publish/" + tc.name, kind: kindTerminal, reads: reads,
				do: publishTo(teamTopic, ""), want: permitWant{exit: 0, publishes: 1},
				check: func(t *testing.T, c *run) {
					if got := firstBody(c, "/v1/messages/publish")["source_session"]; got != ownerA {
						t.Errorf("publish source_session = %v; want %s", got, ownerA)
					}
				},
			},
		)
	}
	for _, member := range []string{`,"reply_address":123`, replyMember(""), replyMember("unregistered-address")} {
		rows = append(rows, permitRow{id: "B17/" + member, kind: kindTerminal,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, member)},
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 1},
		})
	}
	for _, tc := range []struct {
		id     string
		answer agentsockettest.Answer
		code   string
		status int
	}{
		{"B18", refusal(http.StatusForbidden, "refused", "alias already belongs to another registration"), "refused", http.StatusForbidden},
		{"B19", refusal(http.StatusServiceUnavailable, "not_connected", "Envoy is unavailable"), "not_connected", http.StatusServiceUnavailable},
		{"B20/cut-403", agentsockettest.Answer{Status: http.StatusForbidden, Body: `{"code":"refused"`, Cut: true}, "", http.StatusForbidden},
		{"B20/cut-503", agentsockettest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"not_connected"`, Cut: true}, "", http.StatusServiceUnavailable},
		{"B21", refusal(http.StatusServiceUnavailable, "no_session", "no conversation"), "no_session", http.StatusServiceUnavailable},
	} {
		rows = append(rows,
			permitRow{id: tc.id + "/startup", kind: kindTerminal, reads: []agentsockettest.Answer{tc.answer},
				do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: tc.code, status: tc.status},
				check: func(t *testing.T, c *run) {
					if n := len(c.trades()); n != 0 {
						t.Errorf("%d trades; want none", n)
					}
				},
			},
			permitRow{id: tc.id + "/fresh", kind: kindTerminal, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), tc.answer},
				do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: tc.code, status: tc.status}},
		)
	}
	for _, status := range []int{http.StatusForbidden, http.StatusServiceUnavailable} {
		rows = append(rows, permitRow{id: fmt.Sprintf("B20/stalled-%d", status), kind: kindNone,
			setup: func(c *run) { c.r.Env["ENVOY_AGENT_SOCKET"] = stalledRefusalPath(c.t, status) },
			do:    sendTo(recipientX, ""), want: permitWant{exit: 1, status: status},
		})
	}
	offline := agentsockettest.Session(ownerA, `,"connected":false,"topics":[],"refused":[]`)
	regErr := "not connected to Envoy: this holds from the next connection"
	rows = append(rows,
		permitRow{id: "B22/follow", kind: kindProgram, reads: []agentsockettest.Answer{offline},
			setup: func(c *run) {
				c.r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + teamTopic + `"],"already":[],"refused":[],"warnings":[],"registration_error":"` + regErr + `"}`})
			},
			do: followTopics(teamTopic), want: permitWant{exit: 0, local: 1},
			check: func(t *testing.T, c *run) {
				if got := c.value.(envoyops.FollowResult).Answer; got.RegistrationError != regErr || !slices.Equal(got.Added, []string{teamTopic}) {
					t.Errorf("answer %+v; want the addition and the registration error apart", got)
				}
				if n := len(c.r.Socket.Effects()); n != 1 {
					t.Errorf("%d saved changes; want one", n)
				}
			},
		},
		permitRow{id: "B22/unfollow", kind: kindProgram, reads: []agentsockettest.Answer{offline},
			setup: func(c *run) {
				c.r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["` + teamTopic + `"],"kept":[],"registration_error":"` + regErr + `"}`})
			},
			do: unfollowTopics(teamTopic), want: permitWant{exit: 0, local: 1},
			check: func(t *testing.T, c *run) {
				if got := c.value.(envoyops.UnfollowResult).Answer; got.RegistrationError != regErr {
					t.Errorf("answer %+v; want the registration error", got)
				}
			},
		},
	)
	for _, op := range []struct {
		name, route string
		do          func(*run)
	}{{"claim", "/role", claimRole("infra-lead")}, {"unfollow-all", "/unsubscribe", unfollowTopics()}} {
		rows = append(rows, permitRow{id: "B23/" + op.name, kind: kindProgram, reads: []agentsockettest.Answer{offline},
			setup: func(c *run) {
				c.r.Socket.Script(http.MethodPost, op.route, refusal(http.StatusServiceUnavailable, "not_connected", "Envoy is not connected"))
			},
			do: op.do, want: permitWant{exit: 1, code: "not_connected", status: http.StatusServiceUnavailable, local: 1},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Socket.Effects()); n != 0 {
					t.Errorf("%d saved changes; want none", n)
				}
			},
		})
	}
	rows = append(rows, permitRow{id: "B24", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
		setup: func(c *run) {
			c.r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["T1"],"already":[],"refused":[{"topic":"T2","reason":"private"}],"warnings":["w"],"registration_error":"r"}`})
		},
		do: followTopics("T1", "T2"), want: permitWant{exit: 0, local: 1},
		check: func(t *testing.T, c *run) {
			got := c.value.(envoyops.FollowResult).Answer
			if !slices.Equal(got.Added, []string{"T1"}) || len(got.Refused) != 1 || got.Refused[0] != (agentsocket.TopicRefusal{Topic: "T2", Reason: "private"}) || !slices.Equal(got.Warnings, []string{"w"}) || got.RegistrationError != "r" {
				t.Errorf("answer %+v; want the addition, the refusal, the warning and the registration error apart", got)
			}
		},
	})
	for _, topic := range []string{"notifications.role.infra", "notifications.agent." + ownerB} {
		rows = append(rows,
			permitRow{id: "B25/refused/" + topic, kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
				setup: func(c *run) {
					c.r.Socket.Script(http.MethodPost, "/subscribe", refusal(http.StatusBadRequest, "invalid", "that topic cannot be followed"))
				},
				do: followTopics(topic), want: permitWant{exit: 1, code: "invalid", status: http.StatusBadRequest, local: 1},
				check: func(t *testing.T, c *run) {
					if n := len(c.r.Socket.Effects()); n != 0 {
						t.Errorf("%d saved; want none", n)
					}
				},
			},
			permitRow{id: "B25/accepted/" + topic, kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
				do: followTopics(topic), want: permitWant{exit: 0, local: 1},
				check: func(t *testing.T, c *run) {
					if n := len(c.r.Socket.Effects()); n != 1 {
						t.Errorf("%d saved; want one", n)
					}
				},
			},
		)
	}
	for _, tc := range []struct {
		code   string
		status int
	}{{"role_held", http.StatusConflict}, {"role_fixed", http.StatusConflict}, {"refused", http.StatusForbidden}} {
		rows = append(rows, permitRow{id: "B26/" + tc.code, kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: func(c *run) {
				c.r.Socket.Script(http.MethodPost, "/role", refusal(tc.status, tc.code, "the role is not yours"))
			},
			do: claimRole("infra-lead"), want: permitWant{exit: 1, code: tc.code, status: tc.status, local: 1},
		})
	}
	rows = append(rows, bearerBesideSocketRows()...)
	rows = append(rows, barrierRows()...)
	rows = append(rows, harnessRows()...)
	rows = append(rows, retryRows()...)
	rows = append(rows, broadcastRows()...)
	rows = append(rows, inboxAndRegistrationRows()...)
	rows = append(rows, silentSocketRows()...)
	rows = append(rows, outcomeRows()...)
	return rows
}

func bearerSources() []struct {
	name  string
	setup func(c *run)
} {
	return []struct {
		name  string
		setup func(c *run)
	}{
		{"ENVOY_TOKEN", func(c *run) { c.r.Env["ENVOY_TOKEN"] = "TOKEN_B" }},
		{"ENVOY_TOKEN_FILE", func(c *run) {
			path := filepath.Join(c.t.TempDir(), "token")
			if err := os.WriteFile(path, []byte("TOKEN_B\n"), 0o600); err != nil {
				c.t.Fatal(err)
			}
			c.r.Env["ENVOY_TOKEN_FILE"] = path
		}},
		{"envoy.token", func(c *run) {
			writeSettings(c, map[string]any{"enabled": true, "url": c.r.Listener.URL(), "token": "TOKEN_B"})
		}},
		{"envoy.token-command", func(c *run) {
			marker := filepath.Join(c.t.TempDir(), "ran")
			c.r.Env["MARKER_PATH"] = marker
			writeSettings(c, map[string]any{"enabled": true, "url": c.r.Listener.URL(), "token": "!touch " + marker + "; printf TOKEN_B"})
		}},
	}
}

func writeSettings(c *run, envoy map[string]any) string {
	c.t.Helper()
	path := filepath.Join(c.t.TempDir(), "envoy.json")
	writeJSON(c.t, path, map[string]any{"envoy": envoy})
	c.r.Env["ENVOY_CONFIG_FILE"] = path
	return path
}

func markerAbsent(t *testing.T, c *run) {
	t.Helper()
	if marker := c.r.Env["MARKER_PATH"]; marker != "" {
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("the envoy.token command ran (%s exists)", marker)
		}
	}
}

func bearerBesideSocketRows() []permitRow {
	var rows []permitRow
	refuse := func(c *run) { c.r.Broker.Refuse(true) }
	for _, source := range append([]struct {
		name  string
		setup func(c *run)
	}{{"no-bearer", func(*run) {}}}, bearerSources()...) {
		for _, op := range []struct {
			name string
			do   func(*run)
		}{{"send", sendTo(recipientX, "")}, {"publish", publishTo(teamTopic, "")}} {
			rows = append(rows, permitRow{id: "B27/" + op.name + "/" + source.name, kind: kindProgram,
				reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
				setup: func(c *run) { refuse(c); source.setup(c) },
				do:    op.do,
				want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"},
				check: func(t *testing.T, c *run) {
					if n := len(c.r.Listener.Requests()); n != 0 {
						t.Errorf("%d listener requests; want none", n)
					}
					markerAbsent(t, c)
				},
			})
		}
		if source.name == "no-bearer" {
			continue
		}
		rows = append(rows, permitRow{id: "B27/unrelated-identity/" + source.name, kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: func(c *run) { c.gated().only = ownerB; source.setup(c) },
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 1, code: "NOT_SIGNED_IN"},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want none", n)
				}
				onlyTrades(t, c, ownerA)
			},
		})
		rows = append(rows, permitRow{id: "B28/" + source.name, kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: source.setup,
			do:    sendTo(recipientX, ""),
			want:  permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				if auth := firstHeader(c, "/v1/messages/send").Get("Authorization"); auth != "DPoP "+brokerJWT {
					t.Errorf("the send went with %q; want the owner's login", auth)
				}
				onlyTrades(t, c, ownerA)
				markerAbsent(t, c)
			},
		})
	}
	rows = append(rows, permitRow{id: "B28/standalone-control", kind: kindNone,
		setup: func(c *run) { c.r.Env["ENVOY_TOKEN"] = "TOKEN_B" },
		do:    sendTo(recipientX, ""),
		want:  permitWant{exit: 0, sends: 1},
		check: func(t *testing.T, c *run) {
			if auth := firstHeader(c, "/v1/messages/send").Get("Authorization"); auth != "Bearer TOKEN_B" {
				t.Errorf("the standalone send went with %q; want its bearer", auth)
			}
		},
	})
	for _, listener := range []string{"requires-credentials", "takes-any-bearer"} {
		rows = append(rows, permitRow{id: "B29/" + listener, kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: func(c *run) {
				c.gated().only = ownerB
				if listener == "requires-credentials" {
					c.r.Listener.Credential("DPoP "+brokerJWT, ownerB)
				}
			},
			do:   sendTo(recipientX, ""),
			want: permitWant{exit: 1},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want none", n)
				}
			},
		})
	}
	return rows
}

func barrierRows() []permitRow {
	switchDuring := func(change agentsockettest.Answer, op func(*run)) func(*run) {
		return func(c *run) {
			c.gated().holdTrades()
			c.open()
			done := make(chan struct{})
			go func() {
				defer close(done)
				op(c)
			}()
			select {
			case <-c.gate.arrived:
			case <-time.After(5 * time.Second):
				c.t.Fatal("no trade began")
			}
			c.r.Socket.Script(http.MethodGet, "/session", change)
			c.gate.release()
			<-done
		}
	}
	var rows []permitRow
	for _, op := range []struct {
		name string
		do   func(*run)
	}{{"send", sendTo(recipientX, "")}, {"publish", publishTo(teamTopic, "")}, {"broadcast", broadcastAll}} {
		rows = append(rows,
			permitRow{id: "B30/changed/" + op.name, kind: kindProgram,
				reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
				do:    switchDuring(envoyopstest.SocketSession(ownerB, ""), op.do),
				want:  permitWant{exit: 1},
				check: func(t *testing.T, c *run) {
					if code := c.problem().Code; code != "SESSION_CHANGED" && !strings.Contains(problemText(c.problem()), "SESSION_CHANGED") {
						t.Errorf("problem %s; want SESSION_CHANGED", problemText(c.problem()))
					}
				},
			},
			permitRow{id: "B30/turn_over/" + op.name, kind: kindHarness,
				reads: []agentsockettest.Answer{harnessAssigned(ownerA)},
				do:    switchDuring(turnOver(), op.do),
				want:  permitWant{exit: 1},
				check: func(t *testing.T, c *run) {
					if !strings.Contains(problemText(c.problem()), "turn_over") {
						t.Errorf("problem %s; want turn_over", problemText(c.problem()))
					}
				},
			},
		)
	}
	return rows
}

func harnessRows() []permitRow {
	sendGrant := grantMember("envoy.send", recipientX, "delivery-1")
	sendKey := referenceGrantKey("envoy.send", recipientX, "delivery-1")
	topicGrant := grantMember("envoy.publish", teamTopic, "delivery-1")
	topicKey := referenceGrantKey("envoy.publish", teamTopic, "delivery-1")
	keyed := func(path, want string) func(t *testing.T, c *run) {
		return func(t *testing.T, c *run) {
			got := fmt.Sprint(firstBody(c, path)["idempotency_key"])
			if got != want || !grantKeyForm.MatchString(got) {
				t.Errorf("idempotency_key = %s; want the grant's key %s (32 lower-case hex digits)", got, want)
			}
			onlyTrades(t, c, ownerA)
		}
	}
	rows := []permitRow{
		{id: "B31/no-turn-mode", kind: kindHarness, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")}, do: sendTo(recipientX, ""), want: permitWant{exit: 1}},
		{id: "B31/fresh-no-turn-mode", kind: kindHarness, reads: []agentsockettest.Answer{harnessAssigned(ownerA), envoyopstest.SocketSession(ownerA, "")}, do: sendTo(recipientX, ""), want: permitWant{exit: 1}},
		{id: "B31/message-no-grant", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, "")}, do: sendTo(recipientX, ""), want: permitWant{exit: 1}},
		{id: "B31/message-null-grant", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, `,"reply_grant":null`)}, do: sendTo(recipientX, ""), want: permitWant{exit: 1}},
		{id: "B32/send-no-key", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)}, do: sendTo(recipientX, ""), want: permitWant{exit: 0, sends: 1}, check: keyed("/v1/messages/send", sendKey)},
		{id: "B32/send-same-key", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)}, do: sendTo(recipientX, sendKey), want: permitWant{exit: 0, sends: 1}, check: keyed("/v1/messages/send", sendKey)},
		{id: "B32/publish-topic-route", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, topicGrant)}, do: publishTo(teamTopic, ""), want: permitWant{exit: 0, publishes: 1}, check: keyed("/v1/messages/publish", topicKey)},
		{id: "B33/other-key", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)}, do: sendTo(recipientX, "6f1c2b3a-4d5e-4f60-8a7b-9c0d1e2f3a4b"), want: permitWant{exit: 1}},
		{id: "B33/control-grant-key", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)}, do: sendTo(recipientX, sendKey), want: permitWant{exit: 0, sends: 1}},
		{id: "B34/other-recipient", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)}, do: sendTo(recipientY, ""), want: permitWant{exit: 1}},
		{id: "B34/publish-under-direct-grant", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, grantMember("envoy.send", teamTopic, "delivery-1"))}, do: publishTo(teamTopic, ""), want: permitWant{exit: 1}},
		{id: "B34/other-topic", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, topicGrant)}, do: publishTo("notifications.team.other.all", ""), want: permitWant{exit: 1}},
	}
	for _, kind := range []string{kindProgram, kindTerminal} {
		rows = append(rows, permitRow{id: "B35/" + kind, kind: kind,
			reads: []agentsockettest.Answer{harnessMessage(ownerA, sendGrant)},
			do:    sendTo(recipientY, ""),
			want:  permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				if key := fmt.Sprint(firstBody(c, "/v1/messages/send")["idempotency_key"]); key == sendKey || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-`).MatchString(key) {
					t.Errorf("idempotency_key = %s; want an ordinary UUID key", key)
				}
			},
		})
	}
	for _, tc := range []struct{ name, extra string }{
		{"paused", `,"turn_mode":"paused"`},
		{"no-delivery", `,"turn_mode":"message","reply_grant":{"recipient":"` + ownerA + `","route":"envoy.send","destination":"` + recipientX + `"}`},
		{"empty-destination", `,"turn_mode":"message"` + grantMember("envoy.send", "", "delivery-1")},
		{"wrong-type", `,"turn_mode":"message","reply_grant":{"recipient":"` + ownerA + `","delivery":7,"route":"envoy.send","destination":"` + recipientX + `"}`},
	} {
		rows = append(rows, permitRow{id: "B36/" + tc.name, kind: kindHarness, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, tc.extra)}, do: sendTo(recipientX, ""), want: permitWant{exit: 1}})
	}
	rows = append(rows,
		permitRow{id: "B37/startup", kind: kindHarness, reads: []agentsockettest.Answer{turnOver()}, do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: "turn_over", status: http.StatusConflict}},
		permitRow{id: "B37/before-write", kind: kindHarness, reads: []agentsockettest.Answer{harnessAssigned(ownerA), turnOver()}, do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: "turn_over", status: http.StatusConflict}},
		permitRow{id: "B37/at-the-write", kind: kindHarness, reads: []agentsockettest.Answer{harnessAssigned(ownerA), harnessAssigned(ownerA), turnOver()}, do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: "turn_over", status: http.StatusConflict}},
	)
	return rows
}

func retryRows() []permitRow {
	failFirst := func(c *run) { c.wire.fail[http.MethodPost+" /v1/messages/send"] = 1 }
	grant := grantMember("envoy.send", recipientX, "delivery-1")
	var rows []permitRow
	for _, tc := range []struct {
		name  string
		kind  string
		read  agentsockettest.Answer
		key   string
		wantK string
	}{
		{"ordinary", kindProgram, envoyopstest.SocketSession(ownerA, ""), "5b7c2d1e-0f3a-4b6c-9d8e-7f6a5b4c3d2e", "5b7c2d1e-0f3a-4b6c-9d8e-7f6a5b4c3d2e"},
		{"grant", kindHarness, harnessMessage(ownerA, grant), "", referenceGrantKey("envoy.send", recipientX, "delivery-1")},
	} {
		rows = append(rows, permitRow{id: "B38/" + tc.name, kind: tc.kind, reads: []agentsockettest.Answer{tc.read},
			setup: failFirst, do: sendTo(recipientX, tc.key), want: permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				w := c.wire.writes("/v1/messages/send")
				if len(w) != 2 || w[1].gets <= w[0].gets {
					t.Fatalf("attempts %+v; want a fresh GET /session between the failed attempt and the second", w)
				}
				if got := fmt.Sprint(firstBody(c, "/v1/messages/send")["idempotency_key"]); got != tc.wantK {
					t.Errorf("the second attempt's key = %s; want %s", got, tc.wantK)
				}
			},
		})
	}
	for _, tc := range []struct {
		name   string
		kind   string
		reads  []agentsockettest.Answer
		expect string
	}{
		{"changed", kindProgram, []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerB, "")}, "SESSION_CHANGED"},
		{"registration", kindProgram, []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, `,"registration_error":"registration withdrawn"`)}, envoyops.CodeRegistrationFailed},
		{"grant-withdrawn", kindHarness, []agentsockettest.Answer{harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, "")}, "refused"},
		{"turn_over", kindHarness, []agentsockettest.Answer{harnessAssigned(ownerA), harnessAssigned(ownerA), harnessAssigned(ownerA), turnOver()}, "turn_over"},
	} {
		rows = append(rows, permitRow{id: "B39/" + tc.name, kind: tc.kind, reads: tc.reads,
			setup: func(c *run) { c.refuseFirstDial() }, do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: tc.expect},
		})
	}
	rows = append(rows, permitRow{id: "B39/local", kind: kindProgram,
		reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), {Drop: true}, envoyopstest.SocketSession(ownerB, "")},
		do:    followTopics(teamTopic), want: permitWant{exit: 1, code: "SESSION_CHANGED"},
	})
	shut := envoyopstest.SocketSession(ownerA, "")
	shut.Shut = true
	rows = append(rows, permitRow{id: "B38/local", kind: kindProgram,
		reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), shut, envoyopstest.SocketSession(ownerA, "")},
		do:    followTopics(teamTopic), want: permitWant{exit: 0, local: 1},
		check: func(t *testing.T, c *run) {
			if reads := len(c.r.SocketRequests("/session")); reads != 3 {
				t.Errorf("%d session reads; want three: the pin, the connection whose POST failed before a byte, and a fresh read before the second attempt", reads)
			}
		},
	})
	rows = append(rows, permitRow{id: "B39/local-zero-byte-post", kind: kindProgram,
		reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), shut, envoyopstest.SocketSession(ownerB, "")},
		do:    followTopics(teamTopic), want: permitWant{exit: 1, code: "SESSION_CHANGED"},
	})
	dropFirst := func(c *run) {
		c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
	}
	rows = append(rows,
		permitRow{id: "B40/stable", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: dropFirst, do: sendTo(recipientX, ""), want: permitWant{exit: 0, sends: 2},
			check: func(t *testing.T, c *run) {
				w := c.wire.writes("/v1/messages/send")
				if len(w) != 2 || w[1].gets <= w[0].gets || string(w[0].body) != string(w[1].body) {
					t.Errorf("attempts %+v; want the same bytes after a fresh GET /session", w)
				}
				if n := len(c.r.Listener.Effects("/v1/messages/send")); n != 1 {
					t.Errorf("%d stored; want one", n)
				}
			},
		},
		permitRow{id: "B40/address-changed", kind: kindTerminal,
			reads: []agentsockettest.Answer{
				envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))), envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))),
				envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))), envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "new"))),
			},
			setup: dropFirst, do: sendTo(recipientX, ""), want: permitWant{exit: 0, sends: 2},
			check: func(t *testing.T, c *run) {
				bodies := c.bodies("/v1/messages/send")
				if bodies[0]["source_session"] != aliasOf(ownerA, "old") || bodies[1]["source_session"] != aliasOf(ownerA, "old") || bodies[0]["idempotency_key"] != bodies[1]["idempotency_key"] {
					t.Errorf("bodies %v; want the second attempt to keep the first's bytes", bodies)
				}
			},
		},
	)
	for _, tc := range []struct {
		name  string
		kind  string
		reads []agentsockettest.Answer
		grant bool
	}{
		{"changed", kindProgram, []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerB, "")}, false},
		{"turn_over", kindHarness, []agentsockettest.Answer{harnessAssigned(ownerA), harnessAssigned(ownerA), harnessAssigned(ownerA), turnOver()}, false},
		{"grant-withdrawn", kindHarness, []agentsockettest.Answer{harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, "")}, true},
		{"grant-changed", kindHarness, []agentsockettest.Answer{harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, grant), harnessMessage(ownerA, grantMember("envoy.send", recipientX, "delivery-2"))}, true},
	} {
		rows = append(rows, permitRow{id: "B41/" + tc.name, kind: tc.kind, reads: tc.reads,
			setup: func(c *run) {
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
			},
			do: sendTo(recipientX, ""), want: permitWant{exit: 75, sends: 1},
			check: func(t *testing.T, c *run) {
				p := c.problem()
				sent := fmt.Sprint(firstBody(c, "/v1/messages/send")["idempotency_key"])
				if tc.grant {
					if p.IdempotencyKey != "" || strings.Contains(p.Hint, sent) || strings.Contains(p.Hint, "--idempotency-key") {
						t.Errorf("problem %s; want no caller recovery for the grant key", problemText(p))
					}
					return
				}
				if p.IdempotencyKey != sent {
					t.Errorf("problem key %q; want the sent key %s", p.IdempotencyKey, sent)
				}
			},
		})
	}
	return rows
}

func broadcastRows() []permitRow {
	steady := func(kind string) agentsockettest.Answer { return ofKind(kind, ownerA, "") }
	var rows []permitRow
	rows = append(rows, permitRow{id: "B42", kind: kindHarness, reads: []agentsockettest.Answer{harnessAssigned(ownerA)},
		do: broadcastAll, want: permitWant{exit: 0, sends: 3},
		check: func(t *testing.T, c *run) {
			if n := len(c.r.Requests("/v1/sessions")); n != 1 {
				t.Errorf("%d discovery reads; want one", n)
			}
			w := c.wire.writes("/v1/messages/send")
			keys := map[string]bool{}
			for i, write := range w {
				previous := 1
				if i > 0 {
					previous = w[i-1].gets
				}
				if write.gets <= previous {
					t.Errorf("write %d came after %d GET /session reads, the one before after %d; want a fresh read before each", i, write.gets, previous)
				}
			}
			for _, b := range c.bodies("/v1/messages/send") {
				keys[fmt.Sprint(b["idempotency_key"])] = true
			}
			if len(keys) != 3 {
				t.Errorf("keys %v; want three distinct keys", keys)
			}
			onlyTrades(t, c, ownerA)
		},
	})
	rows = append(rows, eachKind("B43", func(kind string) permitRow {
		return permitRow{
			reads: []agentsockettest.Answer{steady(kind), steady(kind), steady(kind), ofKind(kind, ownerB, ""), steady(kind)},
			do:    broadcastAll,
			want:  permitWant{exit: 1, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := sentTo(c); !slices.Equal(got, []string{recipientX}) {
					t.Errorf("sent to %v; want only X", got)
				}
				if !strings.Contains(c.problem().Detail, "SESSION_CHANGED") {
					t.Errorf("problem %s; want the refusal reported", problemText(c.problem()))
				}
			},
		}
	})...)
	rows = append(rows,
		permitRow{id: "B44/baseline", kind: kindHarness,
			reads: []agentsockettest.Answer{harnessAssigned(ownerA), harnessAssigned(ownerA), harnessAssigned(ownerA), turnOver(), harnessAssigned(ownerA)},
			do:    broadcastAll, want: permitWant{exit: 1, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := stepApplied(t, c); got[recipientX] != "yes" || got[recipientY] != "no" || got[recipientZ] != "no" {
					t.Errorf("steps %v; want X yes, Y and Z no", got)
				}
			},
		},
		permitRow{id: "B44/after-uncertain", kind: kindHarness,
			reads: []agentsockettest.Answer{harnessAssigned(ownerA), harnessAssigned(ownerA), harnessAssigned(ownerA), turnOver(), harnessAssigned(ownerA)},
			setup: func(c *run) {
				c.r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
			},
			do: broadcastAll, want: permitWant{exit: 75, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := stepApplied(t, c); got[recipientX] != "unknown" || got[recipientY] != "no" || got[recipientZ] != "no" {
					t.Errorf("steps %v; want X unknown, Y and Z no", got)
				}
			},
		},
		permitRow{id: "B45", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			do: func(c *run) {
				previewAll(c)
				if c.err != nil {
					return
				}
				preview := c.value.(envoyops.BroadcastPreview)
				broadcastAll(c)
				c.value = preview
			},
			want: permitWant{exit: 0, sends: 3},
			check: func(t *testing.T, c *run) {
				preview := c.value.(envoyops.BroadcastPreview)
				reads := c.r.Requests("/v1/sessions")
				if len(reads) != 2 || reads[0].Query.Encode() != reads[1].Query.Encode() || reads[0].Query.Has("limit") {
					t.Errorf("discovery reads %v; want the preview's one read with no limit and the same query as the send", reads)
				}
				var ids []string
				for _, item := range preview.Sessions.Items {
					ids = append(ids, item.SessionID)
				}
				if !slices.Equal(ids, []string{recipientX, recipientY, recipientZ}) {
					t.Errorf("preview lists %v; want X, Y, Z", ids)
				}
				if w := c.wire.writes("/v1/messages/send"); len(w) == 0 || w[0].gets < 3 {
					t.Errorf("the preview wrote or the send wrote before its reads: %+v", w)
				}
			},
		},
		permitRow{id: "B46", kind: kindHarness, reads: []agentsockettest.Answer{harnessMessage(ownerA, grantMember("envoy.send", recipientX, "delivery-1"))},
			do: func(c *run) {
				previewAll(c)
				if c.err != nil {
					return
				}
				preview := c.value.(envoyops.BroadcastPreview)
				if n := len(c.r.Requests("/v1/messages/send")); n != 0 {
					c.t.Errorf("the preview wrote %d messages", n)
				}
				broadcastAll(c)
				c.value = []any{preview, c.value}
			},
			want: permitWant{exit: 1, sends: 1},
			check: func(t *testing.T, c *run) {
				preview := c.value.([]any)[0].(envoyops.BroadcastPreview)
				var ids []string
				for _, item := range preview.Sessions.Items {
					ids = append(ids, item.SessionID)
				}
				if !slices.Equal(ids, []string{recipientX}) {
					t.Errorf("preview lists %v; want only the grant's destination X", ids)
				}
				if got := sentTo(c); !slices.Equal(got, []string{recipientX}) {
					t.Errorf("sent to %v; want only X", got)
				}
			},
		},
		permitRow{id: "B47/refused", kind: kindTerminal, reads: []agentsockettest.Answer{refusal(http.StatusForbidden, "refused", "alias refused")},
			do: previewAll, want: permitWant{exit: 1, code: "refused", status: http.StatusForbidden},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want none", n)
				}
			},
		},
		permitRow{id: "B47/turn_over", kind: kindHarness, reads: []agentsockettest.Answer{turnOver()},
			do: previewAll, want: permitWant{exit: 1, code: "turn_over", status: http.StatusConflict},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want none", n)
				}
			},
		},
		permitRow{id: "B47/no-login-bearer", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, "")},
			setup: func(c *run) { c.r.Broker.Refuse(true); c.r.Env["ENVOY_TOKEN"] = "TOKEN_B" },
			do:    previewAll, want: permitWant{exit: 1, code: "NOT_SIGNED_IN"},
			check: func(t *testing.T, c *run) {
				if n := len(c.r.Listener.Requests()); n != 0 {
					t.Errorf("%d listener requests; want no claim of any cohort", n)
				}
			},
		},
	)
	rows = append(rows, permitRow{id: "B50", kind: kindTerminal,
		reads: []agentsockettest.Answer{
			envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))),
			envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))), envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "old"))),
			envoyopstest.SocketSession(ownerA, replyMember("null")), envoyopstest.SocketSession(ownerA, replyMember("null")),
			envoyopstest.SocketSession(ownerA, replyMember(aliasOf(ownerA, "new"))),
		},
		do: broadcastAll, want: permitWant{exit: 0, sends: 3},
		check: func(t *testing.T, c *run) {
			bodies := c.bodies("/v1/messages/send")
			want := []string{aliasOf(ownerA, "old"), "", aliasOf(ownerA, "new")}
			for i, b := range bodies {
				source, named := b["source_session"]
				if want[i] == "" && named || want[i] != "" && source != want[i] {
					t.Errorf("recipient %d source_session = %v (present %t); want %q", i, source, named, want[i])
				}
			}
			onlyTrades(t, c, ownerA)
		},
	})
	return rows
}

func inboxAndRegistrationRows() []permitRow {
	withdrawn := `,"registration_error":"registration withdrawn"`
	return []permitRow{
		{id: "B48", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerB, "")},
			setup: func(c *run) {
				c.r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{"messages":[{"id":"m","from":"agent:` + ownerB + `","text":"private-B"}]}`})
			},
			do: readInbox, want: permitWant{exit: 1, code: "SESSION_CHANGED"},
			check: func(t *testing.T, c *run) {
				if answer := c.value.(agentsocket.InboxAnswer); len(answer.Messages) != 0 {
					t.Errorf("inbox %+v; want nothing of B", answer)
				}
			},
		},
		{id: "B49/send", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, withdrawn)},
			do: sendTo(recipientX, ""), want: permitWant{exit: 1, code: envoyops.CodeRegistrationFailed}},
		{id: "B49/broadcast", kind: kindProgram,
			reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, withdrawn)},
			do:    broadcastAll, want: permitWant{exit: 1, sends: 1},
			check: func(t *testing.T, c *run) {
				if got := sentTo(c); !slices.Equal(got, []string{recipientX}) {
					t.Errorf("sent to %v; want only X", got)
				}
			},
		},
		{id: "B49/local-follow", kind: kindProgram, reads: []agentsockettest.Answer{envoyopstest.SocketSession(ownerA, ""), envoyopstest.SocketSession(ownerA, withdrawn)},
			do: followTopics(teamTopic), want: permitWant{exit: 0, local: 1}},
	}
}

func silentSocketRows() []permitRow {
	return []permitRow{
		{id: "B51/silent-open", kind: kindProgram, reads: []agentsockettest.Answer{{Hold: true}},
			do: func(c *run) {
				healthy := agentsockettest.New(c.t)
				healthy.Script(http.MethodGet, "/session", envoyopstest.SocketSession(ownerA, ""))
				first := c.r.Socket
				go func() {
					time.Sleep(time.Second)
					_ = os.Rename(healthy.Path, first.Path)
				}()
				c.within(5*time.Second, sendTo(recipientX, ""))
				c.value = first.Dials()
			},
			want: permitWant{exit: 0, sends: 1},
			check: func(t *testing.T, c *run) {
				if dials := c.value.(int); dials < 2 {
					t.Errorf("%d dials to the silent socket; want it dialled again while it waited", dials)
				}
				if c.took > envoyopstest.SocketBound {
					t.Errorf("took %s; want the send before the %s bound", c.took, envoyopstest.SocketBound)
				}
			},
		},
		{id: "B51/control-close-on-read", kind: kindProgram, reads: []agentsockettest.Answer{{Drop: true}, envoyopstest.SocketSession(ownerA, "")},
			do: sendTo(recipientX, ""), want: permitWant{exit: 0, sends: 1}},
	}
}

func TestWritePermitTable(t *testing.T) {
	runPermitTable(t, permitRows())
}

func runPermitTable(t *testing.T, rows []permitRow) {
	if len(rows) == 0 {
		t.Fatal("the table has no row: UNKNOWN")
	}
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			c := newRun(t, row.kind, row.reads...)
			if row.setup != nil {
				row.setup(c)
			}
			started := time.Now()
			if c.ops == nil && !strings.HasPrefix(row.id, "B30/") {
				c.open()
			}
			row.do(c)
			c.took = time.Since(started)
			p := c.problem()
			if got := exitOf(c.err); got != row.want.exit {
				t.Errorf("exit %d (%s); want %d", got, problemText(p), row.want.exit)
			}
			if row.want.code != "" && p.Code != row.want.code {
				t.Errorf("code %q (%s); want %q", p.Code, problemText(p), row.want.code)
			}
			if row.want.status != 0 && p.Status != row.want.status {
				t.Errorf("status %d (%s); want %d", p.Status, problemText(p), row.want.status)
			}
			if n := len(c.r.Requests("/v1/messages/send")); n != row.want.sends {
				t.Errorf("%d sends reached the listener; want %d", n, row.want.sends)
			}
			if n := len(c.r.Requests("/v1/messages/publish")); n != row.want.publishes {
				t.Errorf("%d publishes reached the listener; want %d", n, row.want.publishes)
			}
			if n := c.localPosts(); n != row.want.local {
				t.Errorf("%d local writes; want %d", n, row.want.local)
			}
			if row.check != nil {
				row.check(t, c)
			}
		})
	}
}

var _ = listenerclient.AppliedNo
var _ = problem.AppliedNo

func slowAnswer(answer agentsockettest.Answer) agentsockettest.Answer {
	answer.Delay = 200 * time.Millisecond
	return answer
}

func changeAfterPin(change agentsockettest.Answer, op func(*run)) func(*run) {
	return func(c *run) {
		c.t.Helper()
		config := c.r.Config()
		config.Transport = c.wire
		lookup := config.Lookup
		var switched sync.Once
		config.Lookup = func(name string) (string, bool) {
			if len(c.r.SocketRequests("/session")) > 0 {
				switched.Do(func() { c.r.Socket.Script(http.MethodGet, "/session", change) })
			}
			return lookup(name)
		}
		ops, err := envoyops.New(config)
		if err != nil {
			c.t.Fatalf("New: %v", err)
		}
		c.ops = ops
		op(c)
	}
}
