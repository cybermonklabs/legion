package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/testnatscallout"
)

const (
	servedMachine   = "example-dispatch"
	servingMachine  = "example-hub"
	servedAccount   = "system:serviceaccount:example-ns:example-dispatch"
	servingAccount  = "system:serviceaccount:example-ns:example-listener"
	besideAccount   = "system:serviceaccount:example-ns:example-dispatch-listener"
	roleHostAccount = "system:serviceaccount:example-ns:example-role-service"
	servedProject   = "TT"
)

type rolePrograms struct {
	admin    *natsgo.Conn
	connect  roleservicetest.Connect
	answers  *testnats.Proxy
	sessions *session.SessionRegistry
	claims   *envoystore.Registry
	database *store.Store
	dispatch *dispatchProcess
	issues   int

	mu    sync.Mutex
	asked []string
}

func startRolePrograms(t *testing.T, side roles.GroupSide, sessionDelivery string) *rolePrograms {
	t.Helper()
	accounts, issued := map[string]string{}, time.Now().Truncate(time.Second)
	tokenOf := func(account string) string {
		token, file := testnatscallout.ServiceToken(t, account, issued)
		accounts[token] = account
		return file
	}
	dispatchToken, listenerToken, besideToken, roleToken := tokenOf(servedAccount), tokenOf(servingAccount), tokenOf(besideAccount), tokenOf(roleHostAccount)
	hub := testnatscallout.Start(t, strings.Join([]string{
		"dispatch/" + servedMachine + "/*=" + servedAccount, "listener/" + servingMachine + "/*=" + servingAccount,
		"dispatch-listener/" + servedMachine + "/*=" + besideAccount,
		"role-service/-/*=" + roleHostAccount, "role-storage/-/*=" + roleHostAccount,
	}, " "), func(_ context.Context, token string) (string, bool, time.Time, time.Time, error) {
		account, known := accounts[token]
		if !known {
			return "", false, time.Time{}, time.Time{}, errors.New("the token of no program of this test")
		}
		return account, false, issued, issued.Add(50 * time.Minute), nil
	})
	p := &rolePrograms{admin: hub.Admin(t), connect: hub.Admin, answers: testnats.StartProxy(t, hub.URL()), database: storetest.Open(t)}
	provisionHub(t, p.admin)
	roleservicetest.Provision(t, p.connect, side)
	p.sessions, p.claims = listenertest.OpenSessionRegistry(t, p.admin), listenertest.OpenRoleRegistry(t, p.admin)

	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	command := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-role-service", Target: "../role-service"}))
	command.Env = []string{
		"NATS_URLS=" + p.answers.URL(), natscred.ServiceTokenFileEnvVar + "=" + roleToken, "ENVOY_ROLE_LISTEN_ADDR=" + address,
	}
	roleService := cmdtest.Start(t, "the role service", command)
	awaitReady(t, "the role service", roleService, "http://"+address)

	const listenerKey = "dispatch-test-account-token"
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: hub.URL(), MachineID: servingMachine, Token: listenerKey, Unprovisioned: true,
		Env: []string{natscred.ServiceTokenFileEnvVar + "=" + listenerToken},
	})
	awaitReady(t, "the listener", listener.Process, listener.URL)
	if sessionDelivery == sessionDeliveryEnvoy {
		beside := listenertest.Start(t, listenertest.Options{
			NATSURL: hub.URL(), MachineID: servedMachine, Token: listenerKey, Unprovisioned: true,
			Env: []string{
				natscred.ServiceTokenFileEnvVar + "=" + besideToken, bus.NoSessionConsumerGrantEnvVar + "=true", "ENVOY_DISPATCH_ENDPOINTS=on",
			},
		})
		awaitReady(t, "the listener beside Dispatch", beside.Process, beside.URL)
	}
	target, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	noRoles := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/roles/") {
			p.mu.Lock()
			p.asked = append(p.asked, r.Method+" "+r.URL.Path)
			p.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(noRoles.Close)

	p.dispatch = startDispatchProcessWith(t, databaseURLOf(t, p.database), dispatchOptions{
		NATSURL: hub.URL(), SkipProvision: true,
		Env: map[string]string{
			natscred.ServiceTokenFileEnvVar: dispatchToken, "ENVOY_URL": noRoles.URL, "ENVOY_ACCOUNT_TOKEN_FILE": writeFile(t, "listener-token", listenerKey),
			roleDeliverySetting: roleDeliveryService, sessionDeliverySetting: sessionDelivery, machineIDSetting: servedMachine,
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s\nThe role service's:\n%s\nThe listener's:\n%s", dispatchOutputHeading, p.dispatch.Output, roleService.Output, listener.Output)
		}
	})
	p.dispatch.waitHealthy(t)
	p.dispatch.createProject(t, servedProject, "Test")
	return p
}

func provisionHub(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	stream := bus.StreamConfig()
	stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, conn, stream)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(envoybustest.Provision(conn, 1), envoybustest.ProvisionPrivateProjects(js, 1), envoybustest.ProvisionCIEvidence(js, 1)); err != nil {
		t.Fatalf("make the stores of the programs: %v", err)
	}
}

func awaitReady(t *testing.T, name string, process *cmdtest.Process, base string) {
	t.Helper()
	testwait.Until(t, name+" to be ready", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("%s ended before it was ready:\n%s", name, process.Output)
		default:
		}
		response, err := dispatchTestClient.Get(base + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
}

func requireToken(raw, token string) error {
	if raw != token {
		return errors.New("the token of no program of this test")
	}
	return nil
}

type roleIssue struct{ key, role string }

func (p *rolePrograms) issue(t *testing.T) roleIssue {
	t.Helper()
	p.issues++
	key, _ := p.dispatch.createIssueIn(t, servedProject, fmt.Sprintf("Issue %d", p.issues), "")
	return roleIssue{key: key, role: legionclaim.RoleToken(strings.ToLower(servedProject), key, "planner")}
}

func (p *rolePrograms) route(t *testing.T, key, role string) {
	t.Helper()
	p.dispatch.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"route":"role:`+role+`"}`, http.StatusOK)
}

func (p *rolePrograms) take(t *testing.T, session, process, role string) uint64 {
	t.Helper()
	return roleservicetest.NewSession(t, p.connect, session, process, servedProject).Take(t, role)
}

func (p *rolePrograms) hold(t *testing.T, session, role string) {
	t.Helper()
	if _, _, err := p.claims.SetRole(session, servingMachine, role, false); err != nil {
		t.Fatalf("claim %s for %s at the listener: %v", role, session, err)
	}
}

func (p *rolePrograms) list(t *testing.T, ids ...string) {
	t.Helper()
	modes := []string{"steer"}
	for _, id := range ids {
		if err := p.sessions.Put(id, session.SessionEntry{
			MachineID: servingMachine, Title: id, UpdatedAt: time.Now().UnixMilli(), SelfSubscribed: true, Capabilities: modes,
		}); err != nil {
			t.Fatalf("register %s with the listener: %v", id, err)
		}
		if _, err := presence.Write(testnats.Context(t), p.admin, id, native.Presence{
			SessionID: id, ClientInstanceID: "process-1", Plugin: "test", PluginVersion: "1", MachineID: servingMachine, Host: "host", Dir: "/", Title: id,
			Capabilities: modes,
		}); err != nil {
			t.Fatalf("write the presence of %s: %v", id, err)
		}
	}
}

type rolePost struct {
	kind, id   string
	recipients []model.WriteRecipient
	events     []int64
}

func (p *rolePrograms) post(t *testing.T, kind string, issue roleIssue, body map[string]any) rolePost {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID         string                `json:"id"`
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	answer := p.dispatch.call(t, http.MethodPost, "/api/v1/issues/"+issue.key+"/"+kind+"s", string(encoded), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
		t.Fatalf("read the new %s: %v: %s", kind, err, answer)
	}
	return rolePost{kind: kind, id: created.ID, recipients: created.Recipients.Items, events: created.Recipients.EventIDs}
}

func (p *rolePrograms) sendToRole(t *testing.T, kind string, issue roleIssue) rolePost {
	t.Helper()
	target := "role:" + issue.role
	if kind == "message" {
		return p.post(t, kind, issue, map[string]any{"body": "Work for the role.", "target": target, "delivery": "steer"})
	}
	return p.post(t, kind, issue, map[string]any{"body": "Work for the role.", "mentions": []map[string]any{{"target": target}}})
}

func (p *rolePrograms) awaitSent(t *testing.T, sent rolePost, session string) {
	t.Helper()
	testwait.Until(t, "the "+sent.kind+" to be sent to "+session, func() (string, bool) {
		var state, holder string
		err := p.database.Pool.QueryRow(t.Context(), `select state, coalesce(session_id, '') from `+sent.kind+`_deliveries where `+sent.kind+`_id = $1`, sent.id).
			Scan(&state, &holder)
		return fmt.Sprintf("%s to %q (%v)", state, holder, err), err == nil && state == model.DeliveryStateSent && holder == session
	})
}

func (p *rolePrograms) awaitRecorded(t *testing.T, key string) {
	t.Helper()
	testwait.Until(t, "each event of "+key+" to be recorded as sent", func() (string, bool) {
		var owed int
		err := p.database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery where issue_key = $1 and published_at is null`, key).Scan(&owed)
		return fmt.Sprintf("%d are owed (%v)", owed, err), err == nil && owed == 0
	})
}

func (p *rolePrograms) requireReply(t *testing.T, sent rolePost, session string, status int, code string) {
	t.Helper()
	answer := p.dispatch.send(t, http.MethodPost, "/api/v2/"+sent.kind+"s/"+sent.id+"/replies",
		`{"actor":{"kind":"session","id":"`+session+`"},"attempt":1,"body":"Done."}`, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != status || code != "" && !strings.Contains(string(answer.body), `"`+code+`"`) {
		t.Fatalf("%s answers the %s and gets %s, want %d %s", session, sent.kind, answer, status, code)
	}
}

func (p *rolePrograms) written(t *testing.T) string {
	t.Helper()
	var rows string
	if err := p.database.Pool.QueryRow(t.Context(), `
		select format('%s comments, %s messages, %s events, %s answered attempts',
			(select count(*) from comments), (select count(*) from messages), (select count(*) from events),
			(select count(*) from comment_deliveries where reply_id is not null) + (select count(*) from message_deliveries where reply_id is not null))
	`).Scan(&rows); err != nil {
		t.Fatalf("count what Dispatch wrote: %v", err)
	}
	return rows
}

func (p *rolePrograms) rolesOfAgents(t *testing.T) map[string][]string {
	t.Helper()
	var agents []struct {
		SessionID string   `json:"session_id"`
		Roles     []string `json:"roles"`
	}
	answer := p.dispatch.call(t, http.MethodGet, "/api/v1/agents", "", http.StatusOK)
	if err := json.Unmarshal(answer, &agents); err != nil {
		t.Fatalf("read the agents: %v: %s", err, answer)
	}
	held := map[string][]string{}
	for _, agent := range agents {
		held[agent.SessionID] = slices.Sorted(slices.Values(agent.Roles))
	}
	return held
}

func (p *rolePrograms) requireNoRoleRequest(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.asked) != 0 {
		t.Errorf("Dispatch asked the listener about roles: %q", p.asked)
	}
}
