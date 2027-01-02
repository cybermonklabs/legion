package localsocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

type fakeRegistrar struct {
	view                              abi.SessionView
	describeErr, roleErr, unfollowErr error
	registrationError                 string
	followed, unfollowed              []string
	described                         atomic.Int32
	followCalls                       atomic.Int32
	sessionSequence                   []string
}

func (f *fakeRegistrar) Register(context.Context, abi.Registration) (abi.Answer, error) {
	panic("local socket must not register a session")
}

func (f *fakeRegistrar) End(context.Context) error { panic("local socket must not end a session") }

func (f *fakeRegistrar) Describe(context.Context) (abi.SessionView, error) {
	view := f.view
	if i := int(f.described.Add(1)) - 1; i < len(f.sessionSequence) {
		view.Session = f.sessionSequence[i]
	}
	return view, f.describeErr
}
func (f *fakeRegistrar) Role(_ context.Context, role string) (abi.RoleAnswer, error) {
	return abi.RoleAnswer{Role: role, Released: "old", Warnings: []string{"role warning"}}, f.roleErr
}
func (f *fakeRegistrar) Follow(_ context.Context, topics []string) (abi.FollowAnswer, error) {
	f.followCalls.Add(1)
	f.followed = slices.Clone(topics)
	return abi.FollowAnswer{Added: topics, Already: []string{}, RegistrationError: f.registrationError}, nil
}
func (f *fakeRegistrar) Unfollow(_ context.Context, topics []string) (abi.FollowAnswer, error) {
	if f.unfollowErr != nil && len(topics) == 0 {
		return abi.FollowAnswer{}, f.unfollowErr
	}
	f.unfollowed = slices.Clone(topics)
	return abi.FollowAnswer{Removed: topics, Kept: []string{}, RegistrationError: f.registrationError}, nil
}

func newRegistrar(session string) *fakeRegistrar {
	return &fakeRegistrar{view: abi.SessionView{Session: session, Title: "Terminal", MachineID: "machine", Dir: "/work", Connected: true}}
}

func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoy-local-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

func startClient(t *testing.T, path, key string, resolve func(string) Binding) *agentsocket.Client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if err := Start(ctx, path, key, resolve); err != nil {
		t.Fatal(err)
	}
	return agentsocket.New(agentsocket.Options{Path: path, Kind: agentsockettest.TerminalSocket.Name, Timeout: 15 * time.Second})
}

func clientFor(t *testing.T, f *fakeRegistrar) *agentsocket.Client {
	t.Helper()
	return startClient(t, socketPath(t), "thread", func(string) Binding { return Binding{Registrar: f} })
}

func assertFault(t *testing.T, err error, code string, status int, detail string) {
	t.Helper()
	var fault *agentsocket.Error
	if !errors.As(err, &fault) || fault.Code != code || fault.Status != status || fault.Detail != detail || fault.Applied != "no" || fault.Retryable != (code == "not_connected") {
		t.Fatalf("error = %#v (%v), want %s/%d %q with no write", fault, err, code, status, detail)
	}
}

func TestSocketBindsTheCallingThread(t *testing.T) {
	ctx := t.Context()
	const a, b = agentsessiontest.SessionA, agentsessiontest.SessionB
	regA, regB := newRegistrar(a), newRegistrar(b)
	resolve := func(key string) Binding {
		registrar := map[string]*fakeRegistrar{"thread-a": regA, "thread-b": regB}[key]
		return Binding{Registrar: registrar, Recent: func(limit int) []abi.Message {
			msgs := make([]abi.Message, limit)
			for i := range msgs {
				msgs[i] = abi.Message{ID: fmt.Sprintf("%s-%02d", key, i), State: "saved"}
			}
			return msgs
		}}
	}
	stale := socketPath(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	clientA := startClient(t, stale, "thread-a", resolve)
	clientB := startClient(t, socketPath(t), "thread-b", resolve)
	for _, row := range []struct {
		client     *agentsocket.Client
		owner, key string
	}{{clientB, b, "thread-b"}, {clientA, a, "thread-a"}, {clientB, b, "thread-b"}} {
		view, err := row.client.Session(ctx)
		if err != nil || view.Session != row.owner || view.MachineID != "machine" || view.Topics == nil || view.Refused == nil {
			t.Fatalf("%s GET /session = %+v, %v, want %s", row.key, view, err, row.owner)
		}
		for _, limit := range []struct{ input, want int }{{0, 50}, {2, 2}, {100, 50}} {
			inbox, err := row.client.Inbox(ctx, limit.input)
			if err != nil || len(inbox.Messages) != limit.want || inbox.Messages[0].ID != row.key+"-00" {
				t.Fatalf("%s inbox (%d) = %d messages, %v", row.key, limit.input, len(inbox.Messages), err)
			}
		}
	}
	follow, err := clientA.Subscribe(ctx, []string{"team.example.*", "notifications.team.example.*"})
	if err != nil || !slices.Equal(follow.Added, []string{"notifications.team.example.*"}) || follow.Warnings == nil || follow.Refused == nil || len(regB.followed) != 0 {
		t.Fatalf("thread A follow = %+v, %v, thread B = %v", follow, err, regB.followed)
	}
	unfollow, err := clientB.Unsubscribe(ctx, []string{"team.example.*"})
	if err != nil || !slices.Equal(unfollow.Removed, []string{"notifications.team.example.*"}) || len(regA.unfollowed) != 0 {
		t.Fatalf("thread B unfollow = %+v, %v, thread A = %v", unfollow, err, regA.unfollowed)
	}
	role, err := clientA.Role(ctx, "new")
	if err != nil || role.Role != "new" || role.Released != "old" || !slices.Equal(role.Warnings, []string{"role warning"}) {
		t.Fatalf("role = %+v, %v", role, err)
	}
}

func TestSocketConnectionKeepsTheOwnerItDescribed(t *testing.T) {
	first, second := newRegistrar(agentsessiontest.SessionA), newRegistrar(agentsessiontest.SessionB)
	var current atomic.Pointer[fakeRegistrar]
	current.Store(first)
	path := socketPath(t)
	client := startClient(t, path, "thread", func(string) Binding {
		return Binding{Registrar: current.Load()}
	})
	viewChecked := client.WithCheck(func(view agentsocket.Session) error {
		if view.Session != first.view.Session {
			return fmt.Errorf("the socket initially answered for %s", view.Session)
		}
		current.Store(second)
		return nil
	})
	answer, err := viewChecked.Subscribe(t.Context(), []string{"notifications.team.example"})
	if err != nil || !slices.Equal(answer.Added, []string{"notifications.team.example"}) {
		t.Fatalf("subscribe to original owner = %+v, %v", answer, err)
	}
	if first.followCalls.Load() != 1 || second.followCalls.Load() != 0 {
		t.Fatalf("subscription reached first owner %d times and replacement owner %d times", first.followCalls.Load(), second.followCalls.Load())
	}
	fresh := agentsocket.New(agentsocket.Options{Path: path, Kind: agentsockettest.TerminalSocket.Name})
	view, err := fresh.Session(t.Context())
	if err != nil || view.Session != second.view.Session {
		t.Fatalf("fresh connection view = %+v, %v", view, err)
	}
}

func TestSocketReplyAddresses(t *testing.T) {
	const owner = agentsessiontest.SessionA
	alias := agentsockettest.Alias(owner, "task")
	for _, row := range agentsockettest.ReplyAddressCases(owner, alias) {
		t.Run(row.Name, func(t *testing.T) {
			reg := newRegistrar(owner)
			if row.Member != "" {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(row.Member, `,"reply_address":`)), &reg.view.ReplyAddress); err != nil {
					t.Fatal(err)
				}
			}
			client := clientFor(t, reg)
			session, err := client.Session(t.Context())
			if err != nil || session.Session != owner || session.DirectSource() != row.Direct || session.ReplyAddress.Present != (row.Member != "") {
				t.Fatalf("session = %+v (%v), want reply address %q and direct source %q", session, err, row.Member, row.Direct)
			}
		})
	}
}

func TestSocketRefusals(t *testing.T) {
	ctx := t.Context()
	for _, row := range agentsockettest.Refusals() {
		t.Run(row.Route+"/"+row.Code, func(t *testing.T) {
			reg := newRegistrar(agentsessiontest.SessionA)
			var err error
			switch row.Route {
			case "/session":
				switch row.Code {
				case "no_session":
					reg.view.Session = ""
					_, err = clientFor(t, reg).Session(ctx)
				case "turn_over":
					session, err := clientFor(t, reg).Session(ctx)
					if err != nil || session.TurnMode != "" || session.ReplyGrant != nil {
						t.Fatalf("terminal session = %+v, %v", session, err)
					}
					return
				default:
					reg.describeErr = &Fault{Code: row.Code, Detail: row.Detail}
					client := clientFor(t, reg)
					_, err = client.Session(ctx)
					assertFault(t, err, row.Code, row.Status, row.Detail)
					_, err = client.Session(ctx)
				}
			case "/subscribe", "/unsubscribe":
				var body struct{ Topics []string }
				if err := json.Unmarshal([]byte(row.Request), &body); err != nil {
					t.Fatal(err)
				}
				if row.Code == "not_connected" {
					reg.unfollowErr = &Fault{Code: row.Code, Detail: row.Detail}
				}
				client := clientFor(t, reg)
				if row.Route == "/subscribe" {
					_, err = client.Subscribe(ctx, body.Topics)
				} else {
					_, err = client.Unsubscribe(ctx, body.Topics)
				}
				if len(reg.followed) != 0 || len(reg.unfollowed) != 0 {
					t.Fatal("refused request changed topics")
				}
			case "/role":
				var body struct{ Role string }
				if err := json.Unmarshal([]byte(row.Request), &body); err != nil {
					t.Fatal(err)
				}
				if row.Code != "invalid" {
					reg.roleErr = &Fault{Code: row.Code, Detail: row.Detail}
				}
				_, err = clientFor(t, reg).Role(ctx, body.Role)
			case "/inbox":
				_, err = clientFor(t, reg).Inbox(ctx, -1)
			default:
				t.Fatalf("uncovered fixture %s %s", row.Method, row.Route)
			}
			assertFault(t, err, row.Code, row.Status, row.Detail)
		})
	}
	for _, row := range agentsockettest.InvalidSubscriptions() {
		t.Run(row.Name, func(t *testing.T) {
			reg := newRegistrar(agentsessiontest.SessionA)
			client := clientFor(t, reg)
			_, err := client.Subscribe(ctx, []string{strings.TrimPrefix(row.Topic, "notifications.")})
			assertFault(t, err, "invalid", http.StatusBadRequest, row.Detail)
			if len(reg.followed) != 0 {
				t.Fatalf("invalid subscription reached registrar: %v", reg.followed)
			}
		})
	}
}

func TestSocketFirstBinding(t *testing.T) {
	for _, row := range agentsockettest.FirstBindingStarts() {
		var start struct{ Code, Error string }
		if err := json.Unmarshal([]byte(row.Body), &start); err != nil {
			t.Fatal(err)
		}
		t.Run(start.Code+fmt.Sprint(row.Status), func(t *testing.T) {
			reg := newRegistrar(agentsessiontest.SessionA)
			var current atomic.Pointer[fakeRegistrar]
			current.Store(reg)
			ready := make(chan struct{})
			if start.Code != "no_session" {
				close(ready)
			}
			resolve := func(string) Binding { return Binding{Ready: ready, Registrar: current.Load()} }
			next := newRegistrar(agentsessiontest.SessionB)
			next.sessionSequence = []string{agentsessiontest.SessionA, agentsessiontest.SessionB}
			path := socketPath(t)
			var client *agentsocket.Client
			if start.Code == "" {
				fixture := agentsockettest.New(t)
				path = fixture.Path
				fixture.Script(http.MethodGet, "/session", row)
				client = agentsocket.New(agentsocket.Options{Path: path, Kind: "terminal"})
				_, err := client.Subscribe(t.Context(), []string{"team.test"})
				if !errors.Is(err, agentsession.ErrInvalidSocketSession) || len(fixture.Requests()) != 1 {
					t.Fatalf("empty identity: %v, requests = %v", err, fixture.Requests())
				}
				fixture.Stop()
				current.Store(next)
				_ = startClient(t, path, "thread", resolve)
			} else {
				if start.Code != "no_session" {
					reg.describeErr = &Fault{Code: start.Code, Detail: start.Error}
				}
				client = startClient(t, path, "thread", resolve)
				before := time.Now()
				_, err := client.Subscribe(t.Context(), []string{"team.test"})
				detail := start.Error
				if start.Code == "no_session" {
					detail = agentsockettest.NoSessionText
					if elapsed := time.Since(before); elapsed < 10*time.Second || elapsed > 14*time.Second {
						t.Fatalf("session waited %s, want 10 seconds", elapsed)
					}
				}
				assertFault(t, err, start.Code, row.Status, detail)
				if reg.followCalls.Load() != 0 {
					t.Fatal("first refused write reached registrar")
				}
				current.Store(next)
				if start.Code == "no_session" {
					close(ready)
				}
			}
			results := make(chan error, 2)
			for range 2 {
				go func() {
					answer, err := client.Subscribe(t.Context(), []string{"team.test"})
					if err == nil && !slices.Equal(answer.Added, []string{"notifications.team.test"}) {
						err = fmt.Errorf("wrong subscribe result: %+v", answer)
					}
					results <- err
				}()
			}
			first, second := <-results, <-results
			if first != nil {
				first, second = second, first
			}
			var changed *agentsocket.Error
			if first != nil || !errors.As(second, &changed) || changed.Code != "SESSION_CHANGED" || next.followCalls.Load() != 1 {
				t.Fatalf("concurrent writes = %v and %v, reached registrar %d times", first, second, next.followCalls.Load())
			}
		})
	}
}
