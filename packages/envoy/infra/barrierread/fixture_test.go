package barrierread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/natslayout"
)

var (
	floor         = strings.Repeat("a", 40)
	authRevision  = strings.Repeat("b", 40)
	olderRevision = strings.Repeat("c", 40)
	laterRevision = strings.Repeat("d", 40)
	renderCommit  = strings.Repeat("e", 40)
)

const (
	authImage     = "registry.example/envoy@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	olderImage    = "registry.example/envoy@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	laterImage    = "registry.example/envoy@sha256:4444444444444444444444444444444444444444444444444444444444444444"
	renderVersion = "9.9.9"
	renderTag     = "envoy-infra-v" + renderVersion

	hubConfigMap   = "example-nats-config"
	hubStatefulSet = "example-nats"
	authDeployment = "example-auth/example-auth"

	firstAuthPod  = "example-auth-5d7f9b8c6-q8m3z"
	secondAuthPod = "example-auth-5d7f9b8c6-x2k4p"
	olderRS       = "example-auth-4c6e8a7b5"
	updateRev     = "example-nats-7b9f8c6d5a"
	olderRev      = "example-nats-6c8e7b5d49"
)

type fakeRelease struct {
	revisions map[string][]string
	compares  map[string]CompareStatus
	tags      map[string]string
	failing   map[string]error
}

func newFakeRelease() *fakeRelease {
	return &fakeRelease{
		revisions: map[string][]string{
			authImage:  {authRevision, authRevision},
			olderImage: {olderRevision, olderRevision},
			laterImage: {laterRevision, laterRevision},
		},
		compares: map[string]CompareStatus{
			floor + "...main":             Ahead,
			floor + "..." + authRevision:  Ahead,
			floor + "..." + olderRevision: Behind,
			floor + "..." + laterRevision: Ahead,
			floor + "..." + renderCommit:  Ahead,
		},
		tags:    map[string]string{renderTag: renderCommit},
		failing: map[string]error{},
	}
}

func (f *fakeRelease) Revisions(_ context.Context, imageID string) ([]string, error) {
	if err := f.failing["registry "+imageID]; err != nil {
		return nil, err
	}
	revisions, ok := f.revisions[imageID]
	if !ok {
		return nil, fmt.Errorf("ERROR: %s: not found", imageID)
	}
	return revisions, nil
}

func (f *fakeRelease) Compare(_ context.Context, base, head string) (CompareStatus, error) {
	if err := f.failing["compare "+base+"..."+head]; err != nil {
		return "", err
	}
	status, ok := f.compares[base+"..."+head]
	if !ok {
		return "", fmt.Errorf("gh: Not Found (HTTP 404) for %s...%s", base, head)
	}
	return status, nil
}

func (f *fakeRelease) TagCommit(_ context.Context, tag string) (string, error) {
	commit, ok := f.tags[tag]
	if !ok {
		return "", fmt.Errorf("gh: No commit found for SHA: refs/tags/%s (HTTP 422)", tag)
	}
	return commit, nil
}

type fakeCluster struct {
	items   []map[string]any
	failing map[string]error
}

func (f *fakeCluster) Cluster(context.Context) (routes.Cluster, error) {
	return routes.Cluster{Context: "example-context", Server: "https://example-context.example.invalid"}, nil
}

func (f *fakeCluster) GetJSON(_ context.Context, namespace string, args ...string) ([]byte, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("fake kubectl: get %v names no object", args)
	}
	kind := args[0]
	if err := f.failing[kind+" "+args[1]]; err != nil {
		return nil, err
	}
	if args[1] == "--selector" {
		selector := map[string]string{}
		for _, pair := range strings.Split(args[2], ",") {
			key, value, _ := strings.Cut(pair, "=")
			selector[key] = value
		}
		items := []map[string]any{}
		for _, item := range f.items {
			labels, _ := lookup(item, "metadata", "labels").(map[string]any)
			if kindOf(item) == kind && lookup(item, "metadata", "namespace") == namespace && holds(labels, selector) {
				items = append(items, item)
			}
		}
		return json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": items})
	}
	for _, item := range f.items {
		if kindOf(item) == kind && lookup(item, "metadata", "namespace") == namespace && lookup(item, "metadata", "name") == args[1] {
			return json.Marshal(item)
		}
	}
	if slices.Contains(args, "--ignore-not-found") {
		return nil, nil
	}
	return nil, fmt.Errorf("kubectl get %s: exit status 1: Error from server (NotFound): %ss %q not found", strings.Join(args, " "), kind, args[1])
}

func kindOf(item map[string]any) string {
	kind, _ := item["kind"].(string)
	return strings.ToLower(kind)
}

func holds(labels map[string]any, selector map[string]string) bool {
	for key, value := range selector {
		if labels[key] != value {
			return false
		}
	}
	return true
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
	rel     *fakeRelease
	in      Inputs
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
	text := strings.NewReplacer(
		`"AUTH_CONF"`, string(quoted),
		"DENY_RENDER_OF_AUTH_CONF", digest(t, rolled),
		"DENY_RENDER_OF_EARLIER_RENDER", digest(t, earlier),
	).Replace(string(raw))
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &list))
	expected := filepath.Join(t.TempDir(), "expected-auth.conf")
	require.NoError(t, os.WriteFile(expected, []byte(stepRender(t)), 0o600))
	return &stack{
		t:       t,
		cluster: &fakeCluster{items: list.Items, failing: map[string]error{}},
		rel:     newFakeRelease(),
		in: Inputs{
			Namespace: "example-hub", HubConfigMap: hubConfigMap, HubStatefulSet: hubStatefulSet,
			AuthDeployment: authDeployment, AuthFloor: floor, RenderRelease: renderVersion, ExpectedRender: expected,
		},
	}
}

func releaseStack(t *testing.T) *stack {
	return newStack(t, releaseRender(t), mainRender(t))
}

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
	s.t.Fatalf("the fixture stack holds no %s %s", kind, name)
	return nil
}

func (s *stack) remove(kind, name string) {
	s.t.Helper()
	before := len(s.cluster.items)
	s.cluster.items = slices.DeleteFunc(s.cluster.items, func(item map[string]any) bool {
		return kindOf(item) == kind && lookup(item, "metadata", "name") == name
	})
	require.Less(s.t, len(s.cluster.items), before, "the fixture stack holds no %s %s", kind, name)
}

func (s *stack) copyOf(kind, name, rename string) map[string]any {
	s.t.Helper()
	body, err := json.Marshal(s.object(kind, name))
	require.NoError(s.t, err)
	var item map[string]any
	require.NoError(s.t, json.Unmarshal(body, &item))
	set(item, rename, "metadata", "name")
	s.cluster.items = append(s.cluster.items, item)
	return item
}

func (s *stack) setAuthConf(text string) {
	set(s.object("configmap", "example-nats-config"), text, "data", "auth.conf")
}

func (s *stack) imageOf(pod, image string) {
	set(s.object("pod", pod), image, "status", "containerStatuses", 0, "imageID")
}

type readFunc func(context.Context, Source, Release, Inputs) (Result, error)

func (s *stack) read() (Result, error) {
	return s.reading(Read)
}

func (s *stack) stepRead() (Result, error) {
	return s.reading(StepRead)
}

func (s *stack) reading(read readFunc) (Result, error) {
	result, err := s.readWith(read)
	s.requireRestartClears(read, err)
	return result, err
}

func (s *stack) readWith(read readFunc) (Result, error) {
	return read(context.Background(), jsonSource{reader: s.cluster}, s.rel, s.in)
}

func (s *stack) requireRestartClears(read readFunc, err error) {
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Remedy != RemedyRestartHubPods {
		return
	}
	rule := refusal.Rule
	s.t.Run("after-restart", func(t *testing.T) {
		t.Logf("a rollout restart of the hub's pods after the refusal %s", rule)
		result, err := s.restarted(t).readWith(read)
		if s.in.RoleLeaseKeys {
			requirePassedCovering(t, result, err)
		} else {
			requirePassed(t, result, err)
		}
	})
}

const restartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

const restartRev = "example-nats-5f4e3d2c1b"

var restartTime = rolloutEndOf.Add(time.Hour)

func (s *stack) restarted(t *testing.T) *stack {
	t.Helper()
	body, err := json.Marshal(s.cluster.items)
	require.NoError(t, err)
	r := &stack{t: t, cluster: &fakeCluster{failing: maps.Clone(s.cluster.failing)}, rel: s.rel, in: s.in}
	require.NoError(t, json.Unmarshal(body, &r.cluster.items))

	sts := r.object("statefulset", s.in.HubStatefulSet)
	update, _ := lookup(sts, "status", "updateRevision").(string)
	latest := 0.0
	for _, item := range r.cluster.items {
		if n, ok := lookup(item, "revision").(float64); ok && kindOf(item) == "controllerrevision" {
			latest = max(latest, n)
		}
	}
	at := restartTime.Format(time.RFC3339)
	revision := r.copyOf("controllerrevision", update, restartRev)
	set(revision, latest+1, "revision")
	set(revision, strings.TrimPrefix(restartRev, s.in.HubStatefulSet+"-"), "metadata", "labels", "controller.kubernetes.io/hash")
	set(revision, at, "data", "spec", "template", "metadata", "annotations", restartedAtAnnotation)

	set(sts, at, "spec", "template", "metadata", "annotations", restartedAtAnnotation)
	generation, ok := lookup(sts, "metadata", "generation").(float64)
	require.True(t, ok, "the StatefulSet names no generation")
	set(sts, generation+1, "metadata", "generation")
	set(sts, generation+1, "status", "observedGeneration")
	set(sts, restartRev, "status", "updateRevision")
	set(sts, restartRev, "status", "currentRevision")

	replicas, ok := lookup(sts, "spec", "replicas").(float64)
	require.True(t, ok, "the StatefulSet declares no replicas")
	pods := fixturePods(t)
	for i := range int(replicas) {
		name := fmt.Sprintf("%s-%d", s.in.HubStatefulSet, i)
		r.cluster.items = slices.DeleteFunc(r.cluster.items, func(item map[string]any) bool {
			return kindOf(item) == "pod" && lookup(item, "metadata", "name") == name
		})
		pod, ok := pods[name]
		require.True(t, ok, "testdata/stack.json holds no pod %s", name)
		set(pod, restartRev, "metadata", "labels", revisionLabel)
		set(pod, restartTime.Add(time.Duration(i+1)*30*time.Second).Format(time.RFC3339), "status", "startTime")
		r.cluster.items = append(r.cluster.items, pod)
	}
	return r
}

func fixturePods(t *testing.T) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "stack.json"))
	require.NoError(t, err)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(raw, &list))
	pods := map[string]map[string]any{}
	for _, item := range list.Items {
		if name, ok := lookup(item, "metadata", "name").(string); ok && kindOf(item) == "pod" {
			pods[name] = item
		}
	}
	return pods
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
	require.ErrorAs(t, err, &refusal, "the read refused with no Refusal")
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

func rendered(t *testing.T, kind core.UserKind, machineID string, githubWebhook bool) core.Permissions {
	t.Helper()
	grant, ok := core.KindGrant(kind, machineID, githubWebhook)
	require.True(t, ok, "%s has no grant", kind)
	return grant
}

func hubUsers(t *testing.T) []core.User {
	t.Helper()
	edge, err := core.EdgePermissions("example-edge", []string{"PRIV"})
	require.NoError(t, err)
	sessions := core.SessionPermissions()
	return []core.User{
		keyed("example-listener", "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", rendered(t, core.KindListener, "example-listener", false)),
		keyed("example-listener-host", "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", rendered(t, core.KindListenerHost, "example-listener-host", false)),
		keyed("example-webhook", "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", rendered(t, core.KindListenerHost, "example-webhook", true)),
		keyed("example-dispatch", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", rendered(t, core.KindDispatch, "example-dispatch", false)),
		keyed("example-host", "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", rendered(t, core.KindHost, "example-host", false)),
		keyed("example-daemon", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", core.DaemonPermissions()),
		keyed("example-edge", "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT", edge),
		{Name: "example-sessions", NKey: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", Publish: &sessions.Publish, Subscribe: &sessions.Subscribe},
		{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", HasSeed: true,
			Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
	}
}

func hubAuthorization(t *testing.T, users ...core.User) core.Authorization {
	return core.Authorization{
		Users:      append(hubUsers(t), users...),
		NoAuthUser: "example-sessions",
		Callout: &core.AuthCallout{Issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
			XKey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", ServiceUser: "example-auth"},
	}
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
		publish.Deny = slices.DeleteFunc(slices.Clone(publish.Deny), func(s string) bool {
			return s == holdBarrier || s == mailboxBarrier
		})
		a.Users[i].Publish = &publish
	}
	return render(t, a)
}

func stepRender(t *testing.T, users ...core.User) string {
	t.Helper()
	a := hubAuthorization(t, users...)
	a.Layout = natslayout.StepFirstHold
	return render(t, a)
}

func heldRender(t *testing.T) string {
	t.Helper()
	kinds := map[string]core.UserKind{
		"example-listener": core.KindListener, "example-listener-host": core.KindListenerHost, "example-webhook": core.KindListenerHost,
		"example-dispatch": core.KindDispatch, "example-host": core.KindHost, "example-daemon": core.KindDaemon,
		"example-edge": core.KindPermissions, "example-sessions": core.KindSession, "example-auth": core.KindPermissions,
	}
	a := hubAuthorization(t)
	for i, u := range a.Users {
		kind, ok := kinds[u.Name]
		require.True(t, ok, "the fixture names no kind for %s", u.Name)
		a.Users[i].Kind = kind
	}
	a.Layout, a.Held = natslayout.StepFirstHold, true
	return render(t, a)
}

func noCalloutRender(t *testing.T, users ...core.User) string {
	t.Helper()
	return render(t, core.Authorization{Users: append(hubUsers(t)[:2:2], users...)})
}

func operator(deny ...string) core.User {
	return core.User{Name: "example-operator", NKey: operatorKey, HasSeed: true, Kind: core.KindPermissions,
		Publish: &core.Rules{Allow: []string{">"}, Deny: deny}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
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

func sortedRows[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

var errRead = errors.New("Error from server (Forbidden): the server refused the read")
