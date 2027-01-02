package barrierread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

var (
	floor        = strings.Repeat("a", 40)
	renderCommit = strings.Repeat("e", 40)
)

const (
	renderVersion  = "9.9.9"
	renderTag      = "envoy-infra-v" + renderVersion
	hubConfigMap   = "example-nats-config"
	hubStatefulSet = "example-nats"
	updateRev      = "example-nats-7b9f8c6d5a"
	olderRev       = "example-nats-6c8e7b5d49"
)

type fakeRelease struct {
	compares map[string]CompareStatus
	tags     map[string]string
	failing  map[string]error
}

func newFakeRelease() *fakeRelease {
	return &fakeRelease{compares: map[string]CompareStatus{floor + "...main": Ahead, floor + "..." + renderCommit: Ahead}, tags: map[string]string{renderTag: renderCommit}, failing: map[string]error{}}
}

func (f *fakeRelease) Compare(_ context.Context, base, head string) (CompareStatus, error) {
	if err := f.failing["compare "+base+"..."+head]; err != nil {
		return "", err
	}
	status, ok := f.compares[base+"..."+head]
	if !ok {
		return "", fmt.Errorf("gh: Not Found for %s...%s", base, head)
	}
	return status, nil
}

func (f *fakeRelease) TagCommit(_ context.Context, tag string) (string, error) {
	commit, ok := f.tags[tag]
	if !ok {
		return "", fmt.Errorf("gh: No commit found for refs/tags/%s", tag)
	}
	return commit, nil
}

type fakeCluster struct {
	items   []map[string]any
	failing map[string]error
	mu      sync.Mutex
	calls   []string
}

func (f *fakeCluster) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	out.Header().Set("Content-Type", "application/json")
	parts := strings.Split(r.URL.Path, "/")
	if r.Method != http.MethodGet || len(parts) < 3 {
		http.Error(out, `{"kind":"Status","status":"Failure","code":403,"reason":"Forbidden"}`, 403)
		return
	}
	namespace, kind, name := "", parts[len(parts)-2], parts[len(parts)-1]
	for i, part := range parts {
		if part == "namespaces" && i+1 < len(parts) {
			namespace = parts[i+1]
		}
	}
	kind = strings.TrimSuffix(kind, "s")
	if f.failing[kind+" "+name] != nil {
		out.WriteHeader(403)
		_ = json.NewEncoder(out).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "fixture read refused"})
		return
	}
	for _, item := range f.items {
		if kindOf(item) == kind && lookup(item, "metadata", "namespace") == namespace && lookup(item, "metadata", "name") == name {
			_ = json.NewEncoder(out).Encode(item)
			return
		}
	}
	out.WriteHeader(404)
	_ = json.NewEncoder(out).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
}

func kindOf(item map[string]any) string {
	kind, _ := item["kind"].(string)
	return strings.ToLower(kind)
}

func lookup(value any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			object, ok := value.(map[string]any)
			if !ok {
				return nil
			}
			value = object[key]
		case int:
			list, ok := value.([]any)
			if !ok || key >= len(list) {
				return nil
			}
			value = list[key]
		}
	}
	return value
}

func set(object map[string]any, value any, path ...any) {
	var parent any = object
	for i, step := range path {
		last := i == len(path)-1
		switch key := step.(type) {
		case string:
			m := parent.(map[string]any)
			if last {
				if value == nil {
					delete(m, key)
				} else {
					m[key] = value
				}
				return
			}
			if _, ok := m[key]; !ok {
				m[key] = map[string]any{}
			}
			parent = m[key]
		case int:
			list := parent.([]any)
			if last {
				list[key] = value
				return
			}
			parent = list[key]
		}
	}
}

type stack struct {
	t       *testing.T
	cluster *fakeCluster
	source  Source
	rel     *fakeRelease
	in      Inputs
	census  census.Reading
}

func newStack(t *testing.T, authConf, earlier string) *stack {
	return newRolledStack(t, authConf, authConf, earlier)
}

func newRolledStack(t *testing.T, authConf, rolled, earlier string) *stack {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "stack.json"))
	require.NoError(t, err)
	quoted, err := json.Marshal(authConf)
	require.NoError(t, err)
	text := strings.NewReplacer(`"AUTH_CONF"`, string(quoted), "DENY_RENDER_OF_AUTH_CONF", digest(t, rolled), "DENY_RENDER_OF_EARLIER_RENDER", digest(t, earlier)).Replace(string(raw))
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &list))
	cluster := &fakeCluster{items: list.Items, failing: map[string]error{}}
	server := httptest.NewServer(cluster)
	t.Cleanup(server.Close)
	source, err := OpenKubernetes(kubeconfig(server.URL))
	require.NoError(t, err)
	expected := filepath.Join(t.TempDir(), "expected-auth.conf")
	require.NoError(t, os.WriteFile(expected, []byte(stepRender(t)), 0600))
	return &stack{t: t, cluster: cluster, source: source, rel: newFakeRelease(), in: Inputs{Namespace: "example-hub", HubStatefulSet: hubStatefulSet, RenderFloor: floor, RenderRelease: renderVersion, ExpectedRender: expected}, census: levelReading()}
}

func kubeconfig(server string) string {
	return fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: example\ncontexts:\n- name: example\n  context: {cluster: example, user: example}\nclusters:\n- name: example\n  cluster: {server: %s}\nusers:\n- name: example\n  user: {token: example-token}\n", server)
}

var hubLevel, _ = natslevel.FirstDeny(bus.MailboxHoldBarrier)

func levelReading() census.Reading {
	r := census.Reading{Hub: census.Hub{Namespace: "example-hub", StatefulSet: hubStatefulSet, UID: "example-uid", Generation: 2}, StartedAt: "2026-12-23T11:59:58Z", FinishedAt: "2026-12-23T12:00:00Z", GuardLookbackNanos: "2000000000"}
	for i := range 3 {
		v := census.Varz{Version: "2.15.4", GitCommit: "abc1234", Now: "2026-12-23T12:00:00Z", Start: "2026-12-23T10:00:00Z", ConfigLoadTime: "2026-12-23T10:00:00Z", ConfigDigest: "sha256:example"}
		r.Servers = append(r.Servers, census.ServerReading{Name: fmt.Sprintf("example-nats-%d", i), ID: fmt.Sprintf("SERVER%d", i), VarzBefore: &v, VarzAfter: &v, ClosedWindow: census.ClosedWindow{Complete: true, Since: v.Start}, Connections: []census.Connection{}, Login: &census.LoginReading{Level: hubLevel, Services: []string{}, ServicesEnded: []string{}, Clients: []census.LoginClients{}}})
	}
	return r
}

func releaseStack(t *testing.T) *stack { return newStack(t, releaseRender(t), mainRender(t)) }
func digest(t *testing.T, authConf string) string {
	t.Helper()
	d, err := core.DenyRenderDigestOf([]byte(authConf))
	require.NoError(t, err)
	return d
}

func (s *stack) object(kind, name string) map[string]any {
	s.t.Helper()
	for _, item := range s.cluster.items {
		if kindOf(item) == kind && lookup(item, "metadata", "name") == name {
			return item
		}
	}
	s.t.Fatalf("fixture holds no %s %s", kind, name)
	return nil
}
func (s *stack) remove(kind, name string) {
	s.t.Helper()
	before := len(s.cluster.items)
	s.cluster.items = slices.DeleteFunc(s.cluster.items, func(item map[string]any) bool {
		return kindOf(item) == kind && lookup(item, "metadata", "name") == name
	})
	require.Less(s.t, len(s.cluster.items), before)
}
func (s *stack) copyOf(kind, name, rename string) map[string]any {
	s.t.Helper()
	raw, err := json.Marshal(s.object(kind, name))
	require.NoError(s.t, err)
	var item map[string]any
	require.NoError(s.t, json.Unmarshal(raw, &item))
	set(item, rename, "metadata", "name")
	s.cluster.items = append(s.cluster.items, item)
	return item
}
func (s *stack) setAuthConf(text string) {
	set(s.object("configmap", hubConfigMap), text, "data", "auth.conf")
}

func (s *stack) mountOwnFile(text string) string {
	s.t.Helper()
	name, err := hubfile.ConfigMapName(hubStatefulSet, []byte(text))
	require.NoError(s.t, err)
	own := s.copyOf("configmap", hubConfigMap, name)
	set(own, map[string]any{"auth.conf": text}, "data")
	template := []any{"spec", "template"}
	hub := s.object("statefulset", hubStatefulSet)
	set(hub, "include ./auth.conf\n", append(template, "metadata", "annotations", "example.org/nats-conf")...)
	set(hub, []any{map[string]any{"name": hubfile.OwnVolume, "projected": map[string]any{"sources": []any{
		map[string]any{"configMap": map[string]any{"name": name, "items": []any{map[string]any{"key": "auth.conf", "path": "auth.conf"}}}},
		map[string]any{"downwardAPI": map[string]any{"items": []any{map[string]any{"path": "nats.conf", "fieldRef": map[string]any{"fieldPath": "metadata.annotations['example.org/nats-conf']"}}}}},
	}}}}, append(template, "spec", "volumes")...)
	return name
}

type readFunc func(context.Context, Source, Release, census.Reading, Inputs) (Result, error)

func readBarrier(ctx context.Context, src Source, _ Release, reading census.Reading, in Inputs) (Result, error) {
	return Read(ctx, src, reading, in)
}
func (s *stack) read() (Result, error)     { return s.reading(readBarrier) }
func (s *stack) stepRead() (Result, error) { return s.reading(StepRead) }
func (s *stack) reading(read readFunc) (Result, error) {
	result, err := s.readWith(read)
	s.requireRestartClears(read, err)
	return result, err
}
func (s *stack) readWith(read readFunc) (Result, error) {
	return read(s.t.Context(), s.source, s.rel, s.census, s.in)
}

func (s *stack) requireRestartClears(read readFunc, err error) {
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Remedy != RemedyRestartHubPods {
		return
	}
	s.t.Run("after-restart", func(t *testing.T) {
		result, err := s.restarted(t).readWith(read)
		if s.in.RoleLeaseKeys {
			requirePassedCovering(t, result, err)
		} else {
			requirePassed(t, result, err)
		}
	})
}

func (s *stack) restarted(t *testing.T) *stack {
	t.Helper()
	r := *s
	r.t = t
	raw, err := json.Marshal(s.cluster.items)
	require.NoError(t, err)
	r.cluster = &fakeCluster{failing: maps.Clone(s.cluster.failing)}
	require.NoError(t, json.Unmarshal(raw, &r.cluster.items))
	server := httptest.NewServer(r.cluster)
	t.Cleanup(server.Close)
	r.source, err = OpenKubernetes(kubeconfig(server.URL))
	require.NoError(t, err)
	const revision = "example-nats-restarted"
	current, _ := lookup(r.object("statefulset", hubStatefulSet), "status", "updateRevision").(string)
	r.copyOf("controllerrevision", current, revision)
	set(r.object("statefulset", hubStatefulSet), revision, "status", "updateRevision")
	for _, item := range r.cluster.items {
		if kindOf(item) == "pod" {
			set(item, revision, "metadata", "labels", revisionLabel)
			set(item, "Running", "status", "phase")
		}
	}
	return &r
}

var both = map[string]func(*stack) (Result, error){"barrier-read": (*stack).read, "step-read": (*stack).stepRead}

func requirePassed(t *testing.T, result Result, err error) {
	t.Helper()
	require.NoError(t, err)
	require.Equal(t, Result{Authority: PrerequisitesOnly}, result)
}
func requirePassedCovering(t *testing.T, result Result, err error) {
	t.Helper()
	require.NoError(t, err)
	require.Equal(t, Result{Authority: PrerequisitesOnly, RoleLeaseKeys: roleLeaseKeys()}, result)
}
func requireRefused(t *testing.T, result Result, err error, want Refusal) {
	t.Helper()
	require.Error(t, err, "the read passed")
	require.Equal(t, Result{}, result)
	requireRefusal(t, err, want)
}
func requireRefusal(t *testing.T, err error, want Refusal) {
	t.Helper()
	var refusal *Refusal
	require.ErrorAs(t, err, &refusal)
	require.ErrorContains(t, err, want.Object, "the sentence names the object, since the commands print it alone")
	got := *refusal
	if want.Err != nil {
		require.ErrorIs(t, got.Err, want.Err)
	}
	got.Err, got.message, want.Err = nil, "", nil
	require.Equal(t, want, got)
}
func keyed(name, nkey string, p core.Permissions) core.User {
	return core.User{Name: name, NKey: nkey, Publish: &p.Publish, Subscribe: &p.Subscribe, HasSeed: true}
}

const (
	operatorKey = "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV"
	handKey     = "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW"
)

func rendered(t *testing.T, kind core.UserKind, machineID string, webhook bool) core.Permissions {
	t.Helper()
	grant, ok := core.KindGrant(kind, machineID, webhook)
	require.True(t, ok)
	return grant
}
func hubUsers(t *testing.T) []core.User {
	t.Helper()
	sessions := core.SessionPermissions()
	return []core.User{
		keyed("example-listener", "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", rendered(t, core.KindListener, "example-listener", false)),
		keyed("example-listener-host", "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", rendered(t, core.KindListenerHost, "example-listener-host", false)),
		keyed("example-webhook", "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", rendered(t, core.KindListenerHost, "example-webhook", true)),
		keyed("example-dispatch", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", rendered(t, core.KindDispatch, "example-dispatch", false)),
		keyed("example-host", "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", rendered(t, core.KindHost, "example-host", false)),
		keyed("example-daemon", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", core.DaemonPermissions()),
		{Name: "example-program", NKey: "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT", HasSeed: true, Publish: &core.Rules{Allow: []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}},
		{Name: "example-sessions", NKey: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", Publish: &sessions.Publish, Subscribe: &sessions.Subscribe},
		{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", HasSeed: true, Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
	}
}
func hubAuthorization(t *testing.T, users ...core.User) core.Authorization {
	return core.Authorization{LoginLevel: new(hubLevel), Users: append(hubUsers(t), users...), NoAuthUser: "example-sessions", Callout: &core.AuthCallout{Issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", XKey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", ServiceUser: "example-auth"}}
}
func render(t *testing.T, a core.Authorization) string {
	t.Helper()
	text, err := a.Render(nil)
	require.NoError(t, err)
	return text
}
func releaseRender(t *testing.T, users ...core.User) string {
	return render(t, hubAuthorization(t, users...))
}
func mainRender(t *testing.T) string {
	t.Helper()
	a := hubAuthorization(t)
	for i, u := range a.Users {
		publish := *u.Publish
		publish.Deny = slices.DeleteFunc(slices.Clone(publish.Deny), func(s string) bool { return s == holdBarrier || s == mailboxBarrier })
		a.Users[i].Publish = &publish
	}
	return render(t, a)
}

func fanoutDenies() []string {
	var denies []string
	for _, call := range natsgrant.FanoutCalls() {
		denies = append(denies, call.Subject)
	}
	return denies
}

func stepRender(t *testing.T, users ...core.User) string {
	t.Helper()
	return stepRenderAt(t, new(hubLevel), users...)
}

func stepRenderAt(t *testing.T, level *int, users ...core.User) string {
	t.Helper()
	a := hubAuthorization(t, users...)
	a.Layout, a.LoginLevel, a.StaticPublishDeny = natslayout.StepFirstHold, level, fanoutDenies()
	return render(t, a)
}

func raised(render string, level int) string {
	return strings.NewReplacer(natslevel.Queue(hubLevel), natslevel.Queue(level), natslevel.UserName(hubLevel), natslevel.UserName(level),
		levelMark(hubLevel), levelMark(level)).Replace(render)
}

func levelMark(level int) string { return fmt.Sprintf(`"%s": "%d"`, natslevel.MetadataKey, level) }

func heldRender(t *testing.T) string {
	t.Helper()
	kinds := map[string]core.UserKind{"example-listener": core.KindListener, "example-listener-host": core.KindListenerHost, "example-webhook": core.KindListenerHost, "example-dispatch": core.KindDispatch, "example-host": core.KindHost, "example-daemon": core.KindDaemon, "example-program": core.KindPermissions, "example-sessions": core.KindSession, "example-auth": core.KindPermissions}
	a := hubAuthorization(t)
	for i, u := range a.Users {
		a.Users[i].Kind = kinds[u.Name]
	}
	a.Layout, a.Held, a.StaticPublishDeny = natslayout.StepFirstHold, true, fanoutDenies()
	return render(t, a)
}
func noCalloutRender(t *testing.T, users ...core.User) string {
	t.Helper()
	return render(t, core.Authorization{Users: append(hubUsers(t)[:2:2], users...)})
}
func operator(deny ...string) core.User {
	return core.User{Name: "example-operator", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions, Publish: &core.Rules{Allow: []string{">"}, Deny: deny}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
}

const (
	holdBarrier    = "notifications.envoy.hold.barrier"
	mailboxBarrier = "notifications.envoy.mailbox.hold.barrier"
	firstForm      = "$JS.FC.KV_envoy_context_records.>"
	secondForm     = "$JS.FC._.*.KV_envoy_context_records.>"
)

func requiredSubjects() []string {
	return append([]string{holdBarrier, mailboxBarrier, firstForm, secondForm}, roleMailBarriers()...)
}

func roleMailBarriers() []string {
	return []string{
		"notifications.envoy.mailbox.role.0.hold.barrier", "notifications.envoy.mailbox.role.1.hold.barrier",
		"notifications.envoy.mailbox.role.2.hold.barrier", "notifications.envoy.mailbox.role.3.hold.barrier",
	}
}

func barriers() []string { return append([]string{holdBarrier, mailboxBarrier}, roleMailBarriers()...) }

func roleLeaseKeys() []string {
	return []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"}
}
func without(drop string) []string {
	return slices.DeleteFunc(requiredSubjects(), func(s string) bool { return s == drop })
}

var missingRows = map[string]string{
	"missing-hold-barrier":      holdBarrier,
	"missing-mailbox-barrier":   mailboxBarrier,
	"missing-first-form-deny":   firstForm,
	"missing-second-form-deny":  secondForm,
	"missing-role-mail-barrier": roleMailBarriers()[3],
}

func sortedRows[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

var errRead = errors.New("the fixture refuses the read")
