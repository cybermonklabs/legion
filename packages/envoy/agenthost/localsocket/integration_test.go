package localsocket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/session"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSocketAliasRefusalStopsWrites(t *testing.T) {
	for _, row := range agentsockettest.SessionRefusals() {
		t.Run(row.Name, func(t *testing.T) {
			reg := newRegistrar(agentsessiontest.SessionA)
			client := startClient(t, socketPath(t), "thread", func(string) Binding {
				return Binding{Registrar: reg, ReplyAddress: func(context.Context) (abi.ReplyAddress, error) {
					return abi.ReplyAddress{}, &Fault{Code: row.Code, Detail: row.Detail}
				}}
			})
			for range 2 {
				write, err := client.PrepareWrite(t.Context(), agentsocket.Write{Route: "envoy.send", Destination: agentsessiontest.SessionB})
				assertFault(t, err, row.Code, row.Status, row.Detail)
				if write.Session.Session != "" {
					t.Fatalf("failed alias exposed session %+v", write.Session)
				}
			}
			_, err := client.Subscribe(t.Context(), []string{"team.example"})
			assertFault(t, err, row.Code, row.Status, row.Detail)
			if reg.followCalls.Load() != 0 {
				t.Fatal("alias refusal allowed a local write")
			}
		})
	}
}

func TestSocketRefusesAnEmptySession(t *testing.T) {
	reg := newRegistrar("")
	client := clientFor(t, reg)
	view, err := client.Session(t.Context())
	assertFault(t, err, "no_session", http.StatusServiceUnavailable, agentsockettest.NoSessionText)
	if view.Session != "" {
		t.Fatalf("no session returned %+v", view)
	}
	_, err = client.Subscribe(t.Context(), []string{"team.example"})
	assertFault(t, err, "no_session", http.StatusServiceUnavailable, agentsockettest.NoSessionText)
	if reg.followCalls.Load() != 0 {
		t.Fatal("an empty session allowed a local write")
	}
}

type onlineReceiver struct{}

func (onlineReceiver) Connected() bool             { return true }
func (onlineReceiver) Flush(context.Context) error { return nil }
func (onlineReceiver) Subscribe(string) error      { return nil }

func TestSocketServesRegisteredTerminal(t *testing.T) {
	const owner = agentsessiontest.SessionA
	const inboxTopic = "notifications.agent." + owner
	const followTopic = "notifications.team.example"
	const aliasValue = "task-reply-address"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		var req listenerwire.SubscribeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode listener request: %v", err)
		}
		if req.SessionID != owner {
			t.Errorf("listener request names %q, want %q", req.SessionID, owner)
		}
		answer := listenerwire.SubscribeResponse{
			Interest: listenerwire.Interest{SessionID: owner, MachineID: "machine", Dir: req.Dir, Topics: append([]string{inboxTopic}, req.Topics...)},
			Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", Subject: "notifications.envoy.deliver." + owner},
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("encode listener response: %v", err)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx := t.Context()
	caller, err := listenerclient.NewCaller(ctx, listenerclient.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	r, err := session.New(session.Config{Caller: caller, HTTP: &listenerclient.Client{URL: server.URL, HTTP: server.Client()},
		StateDir: t.TempDir(), Inbound: onlineReceiver{}, Lookup: func(string) string { return "" },
		Status: func() (string, string, bool) { return "relay", "listener", true }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Register(ctx, abi.Registration{SessionID: owner, Dir: "/work", Title: "terminal"}); err != nil {
		t.Fatal(err)
	}
	path := socketPath(t)
	client := startClient(t, path, owner, func(key string) Binding {
		if key != owner {
			t.Errorf("socket looked up %s, want %s", key, owner)
		}
		return Binding{Registrar: r, ReplyAddress: func(context.Context) (abi.ReplyAddress, error) {
			return abi.ReplyAddress{Present: true, Value: new(aliasValue)}, nil
		}}
	})
	answered, err := client.Subscribe(ctx, []string{"team.example"})
	if err != nil || !slices.Equal(answered.Added, []string{followTopic}) {
		t.Fatalf("subscribe = %+v, %v", answered, err)
	}
	view, err := client.Session(ctx)
	if err != nil || view.Session != owner || view.MachineID != "machine" || view.Dir != "/work" || view.Title != "terminal" ||
		view.DirectSource() != aliasValue || !view.Connected || view.Transport != "relay" || view.Build != "listener" ||
		!slices.Equal(view.Topics, []agentsocket.Topic{{Topic: inboxTopic, Source: "registry"}, {Topic: followTopic, Source: "both"}}) {
		t.Fatalf("wired session = %+v, %v", view, err)
	}
	_, err = client.Subscribe(ctx, []string{"agent." + agentsessiontest.SessionB})
	assertFault(t, err, "invalid", http.StatusBadRequest, agentsockettest.InvalidSubscriptions()[1].Detail)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", info.Mode().Perm())
	}
}
