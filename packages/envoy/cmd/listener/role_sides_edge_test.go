//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	sidesEdgeMachine = "sides-edge"
	sidesEdgeEntry   = "edge-listener/" + sidesEdgeMachine + "/INFRA"
)

func (h *sidesHub) fixedKey(t *testing.T) string {
	t.Helper()
	seed, err := os.ReadFile(h.AdminSeedFile())
	if err != nil {
		t.Fatal(err)
	}
	return string(seed)
}

func startEdgeHub(t *testing.T, small, rest roles.Group, listeners ...string) *sidesHub {
	t.Helper()
	var listed []string
	for _, entry := range append(listeners, sidesEdgeEntry, passRoleService, passRoleStorage) {
		listed = append(listed, entry+"="+strings.ToLower(passAccount(entry)))
	}
	hub := &sidesHub{passHub: &passHub{dir: t.TempDir()}, logs: &logtest.Buffer{}}
	hub.Hub = testnatscallout.Start(t, strings.Join(listed, " "), func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		account, unnamed := natscred.Identity(raw)
		expiry, endless := natscred.ExpiryOf(raw)
		return strings.ToLower(account), false, time.Now(), expiry, errors.Join(unnamed, endless)
	})
	hub.admin = hub.Admin(t)
	if err := bustest.Provision(hub.admin, 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	bustest.ProvisionStream(t, []string{hub.URL()}, testnatsstream.Settings{Environment: testnats.SeedOnly(hub.fixedKey(t))})
	js, err := hub.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for bucket, life := range map[string]time.Duration{bus.LegionAgentBucket: 0, bus.MergeStateBucket: 0, bus.DPoPProofBucket: spentProofRetention} {
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, TTL: life, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("make %s, which an edge listener may not make: %v", bucket, err)
		}
	}
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{testnats.ServerAt(hub.URL())}}, hub.admin)
	rolestoretest.Private(t, hub.admin)
	rolestoretest.Serve(t, hub.admin, small, rest)
	return hub
}

func (h *sidesHub) asks(t *testing.T, entry, machine string, projects ...string) *roleService {
	t.Helper()
	options := []bus.ConnectOption{bus.WithEnvironment(h.environment(t, entry))}
	if len(projects) > 0 {
		grant, err := newEdgeGrant(machine, projects, metrics.New())
		if err != nil {
			t.Fatal(err)
		}
		options = append(grant.connectOptions(), options...)
	}
	client, err := bus.Connect([]string{h.URL()}, bustest.Answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect as %s: %v", entry, err)
	}
	t.Cleanup(client.Close)
	service, err := newRoleService(client.Connection, machine, projects)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func (h *sidesHub) present(t *testing.T, session string) {
	t.Helper()
	if _, err := presence.Write(testwait.Context(t), h.admin, session, native.Presence{
		SessionID: session, ClientInstanceID: "epoch-1", Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
	}); err != nil {
		t.Fatalf("write the presence of %s: %v", session, err)
	}
}

func lastWrites(t *testing.T, conn *natsgo.Conn) map[string]uint64 {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	streams := []string{"KV_" + bus.RoleClaimBucket, "KV_" + bus.RoleLeasesBucket, "KV_" + bus.RoleSuccessionBucket, "KV_" + bus.RoleOutcomesBucket, bus.Stream, native.RoleMailboxStream}
	last := map[string]uint64{}
	for _, stream := range streams {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		last[stream] = info.State.LastSeq
	}
	return last
}

func sidesSend(t *testing.T, session, role, key string) native.RoleSendRequest {
	t.Helper()
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	item := passEnvelope(role, "agent", session, key, "for the holder")
	return native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: name.Role, Project: name.Project, Projects: contracts.SubjectProjects(item.Topic),
		Envelope: marshalListenerEnvelope(t, item), DeliveryMode: native.RoleDeliveryOrdinary,
	}
}

func TestAListenerOfOneProjectReachesTheRolesOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	const shared, elsewhere, nowhere = "listener/sides-every/*", "CORE.reviewer", "_.reviewer"
	hub := startEdgeHub(t, onListener(sidesSmall), onService(), shared)
	hub.serveRoles(t)
	hub.present(t, sidesHolder)
	every, edge := hub.asks(t, shared, "sides-every"), hub.asks(t, sidesEdgeEntry, sidesEdgeMachine, "INFRA")
	ctx := testwait.Context(t)
	holder := func(scope string, projects ...string) roleCaller {
		return roleCaller{Kind: native.RoleCallerSession, Identity: sidesHolder, Session: sidesHolder, Process: "epoch-1",
			Scope: native.CanonicalScope{Scope: scope, Projects: append([]string{}, projects...), OnBehalfOf: "person:outside@example.com"}}
	}
	named := func(role string) contracts.RoleClaimName {
		t.Helper()
		name, err := contracts.RoleClaimOf(role)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	claim := func(through *roleService, by roleCaller, role, mode string) native.RoleClaimAnswer {
		t.Helper()
		name := named(role)
		answer, err := through.claim(ctx, by, native.RoleClaimRequest{Role: name.Role, Project: name.Project, ClientInstanceID: "epoch-1", Mode: mode})
		if err != nil {
			t.Fatalf("a %s claim of %s: %v\n%s", mode, role, err, hub.logs)
		}
		return answer
	}
	release := func(through *roleService, by roleCaller, role, mode string, epoch uint64) native.RoleEndAnswer {
		t.Helper()
		name := named(role)
		answer, err := through.release(ctx, by, native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: epoch}, Mode: mode})
		if err != nil {
			t.Fatalf("a %s of %s: %v\n%s", mode, role, err, hub.logs)
		}
		return answer
	}
	read := func(through *roleService, by roleCaller, role string) native.RoleLeaseRead {
		t.Helper()
		answer, err := through.holder(ctx, &by, named(role))
		if err != nil {
			t.Fatalf("a lookup of %s: %v\n%s", role, err, hub.logs)
		}
		return answer
	}
	send := func(through *roleService, by roleCaller, role, key string) native.RoleSendAnswer {
		t.Helper()
		answer, err := through.send(ctx, by, sidesSend(t, sidesHolder, role, key))
		if err != nil {
			t.Fatalf("a send to %s: %v\n%s", role, err, hub.logs)
		}
		return answer
	}
	epochs := map[string]uint64{}
	for _, role := range []string{elsewhere, nowhere, sidesRole} {
		taken := claim(every, holder(native.RoleScopeNamed, "CORE", "INFRA"), role, native.RoleClaimModeSoft)
		if taken.Result != native.RoleClaimResultHeld {
			t.Fatalf("UNKNOWN: the listener of every project took no %s: %+v\n%s", role, taken, hub.logs)
		}
		epochs[role] = taken.HolderEpoch
	}

	t.Run("the hub refuses it the scope of every project", func(t *testing.T) {
		conn := edge.conn()
		everywhere, err := newRoleService(edge.conn, sidesEdgeMachine, nil)
		if err != nil {
			t.Fatal(err)
		}
		if everywhere.contextID == edge.contextID {
			t.Fatal("UNKNOWN: the two scopes give one subject")
		}
		for _, verb := range []string{native.RoleSendVerb, native.RoleCallVerbClaim, native.RoleCallVerbRelease, native.RoleCallVerbRead, native.RoleHoldersVerb} {
			subject, err := native.RoleServiceSubject(verb, native.RoleCallerListener, everywhere.identity, everywhere.contextID)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(conn.Publish(subject, nil), conn.FlushWithContext(ctx)); err != nil {
				t.Fatal(err)
			}
			if refused := conn.LastError(); refused == nil || !strings.Contains(refused.Error(), fmt.Sprintf("Permissions Violation for Publish to %q", subject)) {
				t.Errorf("the hub's last word after a call %s that states every project is %v, want that it refuses the subject", verb, refused)
			}
		}
	})

	for _, scope := range []string{native.RoleScopePublic, native.RoleScopePerson} {
		t.Run("a caller of the scope "+scope, func(t *testing.T) {
			by, before := holder(scope), lastWrites(t, hub.admin)
			for _, role := range []string{elsewhere, nowhere} {
				for _, mode := range []string{native.RoleClaimModeSoft, native.RoleClaimModeHard} {
					if answer := claim(edge, by, role, mode); answer.Result != native.RoleClaimResultRefused || answer.Reason != native.RoleClaimRefusalNotAllowed || answer.Holder != nil {
						t.Errorf("a %s claim of %s answered %+v, want it refused and no holder named", mode, role, answer)
					}
				}
				for _, mode := range []string{native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack} {
					if answer := release(edge, by, role, mode, epochs[role]); answer.Result == native.RoleEndResultDone {
						t.Errorf("a %s of %s was done", mode, role)
					}
				}
				if answer := read(edge, by, role); answer.Result != native.LeaseResultNotAllowed || answer.Holder != nil {
					t.Errorf("a lookup of %s answered %+v, want it refused", role, answer)
				}
				if answer := send(edge, by, role, "outside-"+scope+"-"+role); answer.Outcome != native.RoleSendOutcomeRefused || answer.Reason != native.RoleSendRefusalTopicNotInProject {
					t.Errorf("a send to %s answered %+v, want it refused", role, answer)
				}
			}
			if after := lastWrites(t, hub.admin); !maps.Equal(after, before) {
				t.Errorf("the refused calls moved the stores from %v to %v", before, after)
			}

			own := "INFRA.as-" + scope
			taken := claim(edge, by, own, native.RoleClaimModeSoft)
			if taken.Result != native.RoleClaimResultHeld {
				t.Fatalf("a claim of its own project's %s answered %+v\n%s", own, taken, hub.logs)
			}
			if answer := read(edge, by, own); answer.Holder == nil || answer.Holder.Session != sidesHolder || answer.HolderEpoch != taken.HolderEpoch {
				t.Errorf("a lookup of %s answered %+v, want %s with epoch %d", own, answer, sidesHolder, taken.HolderEpoch)
			}
			if answer := send(edge, by, own, "inside-"+scope); answer.Outcome != native.RoleSendOutcomeDelivered {
				t.Errorf("a send to %s answered %+v, want it delivered", own, answer)
			}
			if answer := release(edge, by, own, native.RoleReleaseModeRelease, taken.HolderEpoch); answer.Result != native.RoleEndResultDone {
				t.Errorf("a release of %s answered %+v", own, answer)
			}
		})
	}

	t.Run("its list of the held roles", func(t *testing.T) {
		held := func(through *roleService) []string {
			t.Helper()
			answer, err := through.holders(testwait.Context(t), "")
			if err != nil {
				t.Fatalf("the list of the held roles: %v\n%s", err, hub.logs)
			}
			var names []string
			for _, holder := range answer.Holders {
				names = append(names, holder.Project+"."+holder.Role)
			}
			slices.Sort(names)
			return names
		}
		testwait.Until(t, "the service to list each held role to the listener of every project", func() ([]string, bool) {
			names := held(every)
			return names, slices.Equal(names, slices.Sorted(maps.Keys(epochs)))
		})
		if names := held(edge); !slices.Equal(names, []string{sidesRole}) {
			t.Errorf("the listener of INFRA is told of the held roles %v, want %s alone", names, sidesRole)
		}
	})
}

type sidesEdge struct {
	*listenerProcess
	broker *ciphertokentest.StubBroker
	signer *ciphertokentest.Caller
}

func (h *sidesHub) edge(t *testing.T, projects string) *sidesEdge {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	broker.Repositories("INFRA")
	return &sidesEdge{broker: broker, signer: ciphertokentest.NewCaller(t), listenerProcess: startEdgeListenerProcess(t,
		cmdtest.Build(t, "envoy-listener"), h.URL(), sidesEdgeMachine, projects, broker.Server.URL, edgeAccountToken,
		bus.ServiceTokenFileEnvVar+"="+h.credential(t, sidesEdgeEntry), bus.AllowRemoteEnvVar+"=1")}
}

func (e *sidesEdge) call(t *testing.T, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(e.port) + path
	request, err := http.NewRequestWithContext(testwait.Context(t), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = e.signer.Signed(t, method, url, token).Header.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", method, path, err, e.Output.String())
	}
	defer response.Body.Close()
	answer := httptest.NewRecorder()
	maps.Copy(answer.Header(), response.Header)
	answer.WriteHeader(response.StatusCode)
	if _, err := io.Copy(answer, response.Body); err != nil {
		t.Fatalf("%s %s: read the answer: %v", method, path, err)
	}
	return answer
}

func (h *sidesHub) mainConnections(t *testing.T) []string {
	t.Helper()
	listed, err := testnats.ServerAt(h.URL()).Connz()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, connection := range listed.Conns {
		if strings.HasPrefix(connection.Name, "envoy-listener ") {
			names = append(names, connection.Name)
		}
	}
	return names
}

func (h *sidesHub) requireNoListenerIsAsked(t *testing.T, which string) {
	t.Helper()
	service := h.roleService(t).service
	for _, subject := range []string{native.RolePassReadSubject, native.RolePassSubject} {
		if answer, err := service.RequestWithContext(testwait.Context(t), subject, []byte(`{}`)); !errors.Is(err, natsgo.ErrNoResponders) {
			t.Errorf("%s took what the role service asks on %s: %+v (%v)", which, subject, answer, err)
		}
	}
}

func TestAnEdgeListenerProcessPassesCallsOnAndTakesNoneOfTheRoleService(t *testing.T) {
	t.Parallel()
	hub := startEdgeHub(t, onListener(sidesSmall), onService())
	hub.serveRoles(t)
	edge := hub.edge(t, "INFRA")
	edge.waitHealthy(t)
	token := signSidesSession(t, edge.broker, edge.signer.JKT(), sidesHolder, "outside@example.com", native.TokenMemberFull, "INFRA")
	testwait.Until(t, "the edge listener to register "+sidesHolder, func() (string, bool) {
		answer := edge.call(t, token, http.MethodPost, "/v1/interests/subscribe", holderRegistration(sidesHolder))
		return answer.Body.String(), answer.Code == http.StatusOK
	})
	claim := func(role string) *httptest.ResponseRecorder {
		t.Helper()
		return edge.call(t, token, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"epoch-1"}`, sidesHolder, role))
	}
	send := func(role string) *httptest.ResponseRecorder {
		t.Helper()
		return edge.call(t, token, http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"for the holder"}`, contracts.RoleTopicPrefix+role, sidesHolder))
	}
	for role, service := range map[string]bool{sidesSmall: false, sidesRole: true} {
		requireStatus(t, claim(role), http.StatusOK, "the claim of "+role)
		if here, there := hub.written(t, bus.RoleClaimBucket, role), hub.written(t, bus.RoleLeasesBucket, role); here == service || there != service {
			t.Errorf("the claim of %s lies at the listener: %t, at the service: %t, want the service's: %t", role, here, there, service)
		}
		looked := edge.call(t, token, http.MethodGet, "/v1/roles/"+role, "")
		requireStatus(t, looked, http.StatusOK, "the lookup of "+role)
		sent := send(role)
		requireStatus(t, sent, http.StatusOK, "the send to "+role)
		for what, answer := range map[string]string{"lookup": looked.Body.String(), "send": sent.Body.String()} {
			if !strings.Contains(answer, fmt.Sprintf(`"holder":%q`, sidesHolder)) {
				t.Errorf("the %s for %s answered %s, want the holder %s", what, role, answer, sidesHolder)
			}
		}
	}

	hub.requireNoListenerIsAsked(t, "the edge listener")
	if output := edge.Output.String(); !strings.Contains(output, "role question not subscribed") || strings.Contains(output, "role question refused") {
		t.Errorf("the edge listener asked its hub for the role service's questions:\n%s", strings.Join(logLines(output, "role question"), ""))
	}
	if names := hub.mainConnections(t); len(names) != 1 || !strings.HasSuffix(names[0], "role-rules=1 role-keys=yes") {
		t.Errorf("the hub lists the edge listener as %q, want one connection that says role-keys=yes", names)
	}

	rolestoretest.Serve(t, hub.admin, onListener(sidesSmall), movingFrom(roles.GroupService))
	testwait.Until(t, "the edge listener to read that the group moves", func() (string, bool) {
		_, text := callListener(t, edge.port, http.MethodGet, "/metrics", "")
		return strings.Join(logLines(text, "envoy_listener_role_group_number"), ""), strings.Contains(text, fmt.Sprintf(`envoy_listener_role_group_number{group=%q,side="moving"}`, bus.RoleGroupRest))
	})
	before := lastWrites(t, hub.admin)
	const why = "is moving between the listener and the role service"
	requireTryAgain(t, claim(sidesRole), "a claim", listenerwire.CodeRoleClaimNotWritten, "", why)
	requireTryAgain(t, send(sidesRole), "a send", listenerwire.CodeNotSent, notSentPrefix, why)
	requireTryAgain(t, edge.call(t, token, http.MethodGet, "/v1/roles/"+sidesRole, ""), "a lookup", listenerwire.CodeBusUnanswered, "", why)
	requireTryAgain(t, edge.call(t, token, http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":"epoch-1"}`, sidesHolder, contracts.RoleTopicPrefix+sidesRole)),
		"a release", listenerwire.CodeBusUnanswered, "", why)
	if after := lastWrites(t, hub.admin); !maps.Equal(after, before) {
		t.Errorf("the calls for a role that moves changed the stores from %v to %v", before, after)
	}
	if t.Failed() {
		t.Logf("the edge listener:\n%s\nthe role service:\n%s", edge.Output.String(), hub.logs)
	}
}

func TestAListenerProcessWhoseSettingsAreNotThoseOfItsEntryEndsAtItsStart(t *testing.T) {
	t.Parallel()
	const every = "listener/sides-every/*"
	hub := startEdgeHub(t, onListener(sidesSmall), onListener(), every)
	edgeOf := func(projects string) func(*testing.T) *listenerProcess {
		return func(t *testing.T) *listenerProcess { return hub.edge(t, projects).listenerProcess }
	}
	for _, row := range []struct {
		name, entry string
		start       func(*testing.T) *listenerProcess
	}{
		{"an edge listener of another project", sidesEdgeEntry, edgeOf("CORE")},
		{"an edge listener of one project more", sidesEdgeEntry, edgeOf("CORE,INFRA")},
		{"a listener of every project with another machine id", every, func(t *testing.T) *listenerProcess { return hub.listener(t, every, "sides-other") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := row.start(t)
			output := testwait.Until(t, "the listener to end, or to open its routes", func() (string, bool) {
				select {
				case <-listener.Exited:
					return listener.Output.String(), true
				default:
				}
				output := listener.Output.String()
				return output, strings.Contains(output, `"msg":"envoy-listener /v1 open"`)
			})
			if strings.Contains(output, `"msg":"envoy-listener /v1 open"`) {
				listener.Terminate(t)
				listener.WaitExit(t, "SIGTERM")
				t.Fatalf("%s serves under the entry %s", row.name, row.entry)
			}
			if code := listener.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(output, "gives it another scope at the role service than its own settings do") || !strings.Contains(output, config.EdgeProjectsEnvVar) {
				t.Errorf("%s under the entry %s ended with %d and said:\n%s", row.name, row.entry, code, output)
			}
		})
	}
}

func TestAListenerProcessWithAFixedKeyOfTheHubServesEveryRole(t *testing.T) {
	t.Parallel()
	hub := startSidesHub(t, onService(sidesSmall), onService())
	hub.serveRoles(t)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), hub.URL(), "sides-fixed", bus.NkeySeedEnvVar+"="+hub.fixedKey(t))
	testwait.Until(t, "the listener to end, or to be healthy", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("a listener with a fixed key of the hub ended at its start:\n%s", listener.Output.String())
		default:
		}
		output := listener.Output.String()
		return output, strings.Contains(output, `"msg":"envoy-listener /v1 open"`)
	})
	listener.waitHealthy(t)
	for _, role := range []string{sidesSmall, sidesRole} {
		holder := claimRoleThrough(t, listener, role)
		if here, there := hub.written(t, bus.RoleClaimBucket, role), hub.written(t, bus.RoleLeasesBucket, role); !here || there {
			t.Errorf("the claim of %s lies at the listener: %t, at the service: %t, want the listener's alone", role, here, there)
		}
		status, looked := callListener(t, listener.port, http.MethodGet, "/v1/roles/"+role, "")
		if status != http.StatusOK || !strings.Contains(looked, fmt.Sprintf(`"holder":%q`, holder)) {
			t.Errorf("the lookup of %s answered %d %s, want %s", role, status, looked, holder)
		}
		status, sent := callListener(t, listener.port, http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"for the holder"}`, contracts.RoleTopicPrefix+role, holder))
		if status != http.StatusOK || !strings.Contains(sent, fmt.Sprintf(`"holder":%q`, holder)) {
			t.Errorf("the send to %s answered %d %s, want it delivered to %s", role, status, sent, holder)
		}
	}
	hub.requireNoListenerIsAsked(t, "the listener with a fixed key")
	if names := hub.mainConnections(t); len(names) != 1 || !strings.HasSuffix(names[0], "role-rules=1 role-keys=no") {
		t.Errorf("the hub lists the listener as %q, want one connection that says role-keys=no", names)
	}
	if _, text := callListener(t, listener.port, http.MethodGet, "/metrics", ""); strings.Contains(text, "envoy_listener_role_group_number{") {
		t.Errorf("a listener with a fixed key reads who serves a role:\n%s", strings.Join(logLines(text, "envoy_listener_role_group"), ""))
	}
}

func (r *sidesRig) edgeBeside(t *testing.T, project string) *sidesRig {
	t.Helper()
	projects := []string{project}
	edge := &sidesRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: r.url, noBucket: true}), admin: r.admin, serviceLogs: r.serviceLogs, stop: r.stop}
	edge.read(t)
	edge.broker, edge.caller, edge.brokers = r.broker, r.caller, listenerBrokerTokens(t, r.broker)
	logger := edge.harness.config.logger
	grant, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	edge.repositories.serve(projects...)
	reader := newEdgeRepositories(edge.repositories.server.URL, listenerBrokerAccount(edgeAccountToken), projects, newEdgeWithheldCounter(metrics.New()), logger)
	edge.projects, edge.reader = projects, reader
	edge.deps.delivery.edge, edge.relays.cfg.edge = grant, grant
	edge.deps.repositories, edge.relays.repositories = reader, reader
	edge.followSides(t)
	if edge.deps.sides.service, err = newRoleService(edge.harness.client.Connection, "test-machine", projects); err != nil {
		t.Fatal(err)
	}
	edge.handler = apiAuth(listenerAPIAuth{brokers: edge.brokers, edgeProjects: projects, logger: logger}, edge.mux)
	return edge
}

type clockedRoleGroups struct {
	roleservice.GroupRecords
	at func(time.Time) time.Time
}

func (g clockedRoleGroups) Read(ctx context.Context) (roleservice.Groups, error) {
	read, err := g.GroupRecords.Read(ctx)
	read.StoreTime = g.at(read.StoreTime)
	return read, err
}

type establishedRolePresence struct {
	roleservice.Presence
}

func (p establishedRolePresence) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	read, err := p.Presence.Read(ctx, session, process)
	if err == nil {
		read.Since = read.Since.Add(-time.Hour)
	}
	return read, err
}

func establishedPresence(p roleservice.Presence) roleservice.Presence {
	return establishedRolePresence{p}
}

type forwardClock struct {
	mu    sync.Mutex
	moves []forwardMove
}

type forwardMove struct {
	at time.Time
	by time.Duration
}

func (c *forwardClock) of(wall time.Time) time.Time {
	if wall.IsZero() {
		return wall
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	shown := wall
	for _, m := range c.moves {
		if !wall.Before(m.at) {
			shown = shown.Add(m.by)
		}
	}
	return shown
}

func (c *forwardClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.moves = append(c.moves, forwardMove{time.Now(), d})
}

type forwardRolePresence struct {
	roleservice.Presence
	clock *forwardClock
}

func (p forwardRolePresence) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	read, err := p.Presence.Read(ctx, session, process)
	read.Seen, read.Since = p.clock.of(read.Seen), p.clock.of(read.Since)
	return read, err
}

func (c *forwardClock) presence(p roleservice.Presence) roleservice.Presence {
	return forwardRolePresence{p, c}
}

// serviceOnAClock moves the clock of the groups' stores with that of the service, which takes no claim where the two differ.
func (r *sidesRig) serviceOnAClock(t *testing.T) (later func(time.Duration)) {
	t.Helper()
	ahead := &atomic.Int64{}
	r.serviceWithClock(t, func(at time.Time) time.Time { return at.Add(time.Duration(ahead.Load())) }, nil)
	return func(d time.Duration) { ahead.Add(int64(d)) }
}

func (r *sidesRig) serviceWithClock(t *testing.T, at func(time.Time) time.Time, presences func(roleservice.Presence) roleservice.Presence) {
	t.Helper()
	r.stop()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dial := func(inbox string) func() (*natsgo.Conn, error) {
		return func() (*natsgo.Conn, error) {
			return natsgo.Connect(r.url, natsgo.CustomInboxPrefix(inbox), natsgo.NoReconnect())
		}
	}
	shifts := &server.Shifts{
		Calls: dial(natsgrant.RoleServiceInbox), Stores: dial(natsgrant.RoleStorageInbox),
		Left: func(context.Context, *natsgo.Conn) (time.Duration, error) { return time.Hour, nil },
	}
	shifts.Open = func(ctx context.Context, conn *natsgo.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error) {
		stores, end, err := rolestore.Open(ctx, conn, seen, signals, logger)
		stores.Groups = clockedRoleGroups{stores.Groups, at}
		if presences != nil {
			stores.Presence = presences(stores.Presence)
		}
		shifts.Options.Now = func() time.Time { return at(time.Now()) }
		return stores, end, err
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- server.RunOn(ctx, listener, shifts, slog.New(slog.NewJSONHandler(r.serviceLogs, nil)))
	}()
	r.stop = sync.OnceFunc(func() {
		stop()
		if err := testwait.Receive(t, "the role service on a clock to end", ended); err != nil {
			t.Errorf("the role service: %v", err)
		}
	})
	t.Cleanup(r.stop)
	testwait.Until(t, "the role service on a clock to be ready", func() (string, bool) {
		response, err := http.Get("http://" + listener.Addr().String() + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		return r.serviceLogs.String(), response.StatusCode == http.StatusOK
	})
}

func TestASoftClaimAcrossAnEdgeListenerAndTheServiceWaitsUntilTheHolderIsSilent(t *testing.T) {
	t.Parallel()
	const before, after = "ses_edge_before", "ses_edge_after"
	mine := namedScope("outside@example.com", "INFRA")
	itself := func(t *testing.T, rig, _ *sidesRig, _, session, previous string) (taken bool, answer string) {
		t.Helper()
		claimed := rig.claimsItself(t, session, sidesRole, mine, native.RoleClaimModeSoft, previous)
		return claimed.Result == native.RoleClaimResultHeld, fmt.Sprintf("%+v", claimed)
	}
	through := func(t *testing.T, _, edge *sidesRig, token, session, previous string) (taken bool, answer string) {
		t.Helper()
		recorder := edge.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": session, "role": sidesRole, "soft": true, "previous_session_id": previous})
		if recorder.Code != http.StatusOK && recorder.Code != http.StatusConflict {
			t.Fatalf("a soft claim through the edge listener answered %d %s, want 200 or 409", recorder.Code, recorder.Body)
		}
		return recorder.Code == http.StatusOK, recorder.Body.String()
	}
	type way = func(t *testing.T, rig, edge *sidesRig, token, session, previous string) (taken bool, answer string)
	for _, row := range []struct {
		name          string
		first, second way
	}{
		{"the edge and then the service itself", through, itself},
		{"the service itself and then the edge", itself, through},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			later := rig.serviceOnAClock(t)
			edge := rig.edgeBeside(t, "INFRA")
			tokens := map[string]string{}
			for _, session := range []string{before, after} {
				tokens[session] = edge.register(t, session, "epoch-1", "INFRA")
			}
			if taken, answer := row.first(t, rig, edge, tokens[before], before, ""); !taken {
				t.Fatalf("UNKNOWN: the first session holds nothing: %s\n%s", answer, rig.serviceLogs)
			}
			held := rig.storedHolder(t, sidesRole)
			if taken, answer := row.second(t, rig, edge, tokens[after], after, before); taken || rig.storedHolder(t, sidesRole) != held {
				t.Errorf("while its predecessor is live the successor's soft claim answered %s, and the lease names %s", answer, rig.storedHolder(t, sidesRole).session)
			}

			later(6 * time.Minute)
			if taken, answer := row.second(t, rig, edge, tokens[after], after, before); !taken || rig.storedHolder(t, sidesRole).session != after {
				t.Errorf("once its predecessor is silent the successor's soft claim answered %s, and the lease names %s\n%s", answer, rig.storedHolder(t, sidesRole).session, rig.serviceLogs)
			}
			if rig.linked(t, after, before) {
				t.Errorf("the service linked %s to %s on the word of a listener of some projects", after, before)
			}
		})
	}
}

func TestASuccessorBehindAnEdgeListenerGetsTheDirectMailOnceItClaimsThroughAListenerOfEveryProject(t *testing.T) {
	t.Parallel()
	const (
		second = "INFRA.second"
		writer = "ses_sides_writer"
	)
	shared := newSidesRig(t, onListener(sidesSmall), onListener())
	edge := shared.edgeBeside(t, "INFRA")
	first, sender := shared.register(t, sidesHolder, "epoch-1", "INFRA"), shared.register(t, writer, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, second, sidesSmall} {
		shared.takes(t, first, sidesHolder, role)
		requireStatus(t, shared.publish(t, sender, writer, role, "for-"+role), http.StatusOK, "a send to "+role)
	}
	requireStatus(t, shared.claimRole(t, sender, "/v1/messages/send", map[string]any{
		"target_session": sidesHolder, "source_session": writer, "message": "for the predecessor itself",
	}), http.StatusOK, "a direct message")

	shared.serve(t, onListener(sidesSmall), onService())
	testwait.Eventually(t, "the edge listener to follow the group", func() bool { return edge.deps.sides.of(sidesRole).service() })
	edge.takes(t, first, sidesHolder, sidesRole)
	next := edge.register(t, sidesOther, "epoch-1", "INFRA")
	successor := map[string]any{"session_id": sidesOther, "role": sidesRole, "previous_session_id": sidesHolder}
	claimed := edge.claimRole(t, next, "/v1/roles/set", successor)
	requireStatus(t, claimed, http.StatusOK, "the successor's claim through the edge listener")
	var answer roleSetResponse
	if err := json.Unmarshal(claimed.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.HolderEpoch == 0 || !slices.Contains(answer.Topics, contracts.RoleTopicPrefix+sidesRole) ||
		!slices.ContainsFunc(answer.Warnings, func(warning string) bool {
			return strings.HasPrefix(warning, "this edge listener hands over no messages")
		}) {
		t.Errorf("the successor's claim through the edge listener answered %s, want the role and the word that the edge hands nothing over", claimed.Body)
	}
	if err := shared.deps.sessions.Delete(testwait.Context(t), sidesHolder); err != nil {
		t.Fatalf("end the predecessor: %v", err)
	}

	mail := func() (copies int) {
		for _, item := range shared.storedFor(t, sidesOther) {
			if strings.Contains(item.PayloadSummary, "for the predecessor itself") {
				copies++
			}
		}
		return copies
	}
	records := func() []bus.StoredTakeoverRecord {
		t.Helper()
		stored, err := shared.harness.client.TakeoverRecords(testwait.Context(t), sidesRole)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	requireKept := func(when string, kept map[string]bool) {
		t.Helper()
		for role, want := range kept {
			_, err := shared.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
			if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatal(err)
			}
			if got := err == nil; got != want {
				t.Errorf("%s a copy of the message to %s lies in its kept lane: %t, want %t", when, role, got, want)
			}
		}
		for _, item := range shared.storedFor(t, writer) {
			t.Errorf("%s the sender is told %q", when, item.PayloadSummary)
		}
	}
	const behind = "after the claim through the edge listener"
	if written, copies := records(), mail(); len(written) != 0 || copies != 0 {
		t.Errorf("%s there are %d hand-over records and %d copies of the direct mail, want none", behind, len(written), copies)
	}
	if shared.linked(t, sidesOther, sidesHolder) {
		t.Errorf("%s the service links the two sessions", behind)
	}
	requireKept(behind, map[string]bool{sidesRole: false, second: false, sidesSmall: false})

	requireStatus(t, shared.claimRole(t, next, "/v1/roles/set", successor), http.StatusOK, "the successor's claim through the listener of every project")
	if len(records()) == 0 {
		t.Fatal("the successor's claim through the listener of every project wrote no hand-over record")
	}
	testwait.Until(t, "the hand-over to copy the predecessor's direct mail", func() (string, bool) {
		written := records()
		more, err := runTakeoverPasses(testwait.Context(t), *shared.deps.delivery, written)
		return fmt.Sprintf("%d records %+v, more %t: %v", len(written), written, more, err), mail() > 0
	})
	const whole = "after the claim through the listener of every project"
	if copies := mail(); copies != 1 {
		t.Errorf("%s the successor has %d copies of its predecessor's direct mail, want one", whole, copies)
	}
	if epoch := shared.lease(t, sidesRole).HolderEpoch; epoch != answer.HolderEpoch {
		t.Errorf("%s the role has epoch %d, want %d still", whole, epoch, answer.HolderEpoch)
	}
	if shared.linked(t, sidesOther, sidesHolder) {
		t.Errorf("%s the service links the two sessions", whole)
	}
	requireKept(whole, map[string]bool{sidesRole: false, second: false, sidesSmall: true})
}
