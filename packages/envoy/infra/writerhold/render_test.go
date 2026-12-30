package writerhold

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// renderImage is the stock nats image of the nats-server version packages/envoy/infra/go.mod names,
// 2.15.4-alpine, by its upstream's name: CI fetches it from no registry. It makes no claim about
// production.
const renderImage = "docker.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"

// renderRevision is the fixture StatefulSet's status.updateRevision.
const renderRevision = "envoy-nats-6d9c8b7f5"

// renderTestdata is testdata/<name>.
func renderTestdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(data)
}

// userKey is a new nkey user's public key.
func userKey(t *testing.T) string {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := pair.PublicKey()
	require.NoError(t, err)
	return public
}

// chartStatefulSet is StatefulSet envoy-nats as nats chart 2.15.1 renders it for the hub
// (templates/stateful-set.yaml, helm template with gcp.clusteredHubChartValues' values): holdtest's
// ChartPodSpec of image and env, three replicas, and the one JetStream claim template
// envoy-nats-js.
func chartStatefulSet(image string, env []corev1.EnvVar) *appsv1.StatefulSet {
	replicas := int32(3)
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: DefaultStatefulSet, Namespace: DefaultNamespace},
		Spec: appsv1.StatefulSetSpec{
			Replicas:             &replicas,
			ServiceName:          "envoy-nats-headless",
			Template:             corev1.PodTemplateSpec{Spec: holdtest.ChartPodSpec(image, env)},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "envoy-nats-js"}}},
		},
		Status: appsv1.StatefulSetStatus{CurrentRevision: renderRevision, UpdateRevision: renderRevision},
	}
}

// renderDisk is the persistent disk under claim i's volume, holdtest's disk name, in the fixture's
// project and zone.
func renderDisk(i int) DiskRef {
	return DiskRef{Project: "example-infra", Zone: "us-west1-a", Name: holdtest.Name(i)}
}

// claimObjects are the three JetStream claims, each Bound to its volume, and the volumes, each a
// pd.csi.storage.gke.io volume whose handle names renderDisk(i).
func claimObjects() []runtime.Object {
	var out []runtime.Object
	for i := range 3 {
		claim := fmt.Sprintf("envoy-nats-js-envoy-nats-%d", i)
		volume := fmt.Sprintf("pv-envoy-nats-%d", i)
		out = append(out,
			&corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: claim, Namespace: DefaultNamespace},
				Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: volume},
				Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
			},
			&corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: volume},
				Spec: corev1.PersistentVolumeSpec{
					ClaimRef: &corev1.ObjectReference{Namespace: DefaultNamespace, Name: claim},
					PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
						Driver: pdDriver, VolumeHandle: renderDisk(i).String(),
					}},
				},
			},
		)
	}
	return out
}

// renderDisks are holdtest's disks of the fixture's three claims, read by name as compute's would be
// (stackDisks).
func renderDisks() stackDisks { return stackDisks{holdtest.NewDisks(3)} }

// renderHub is the clustered hub on a fake API server holding objects, its claims' disks
// renderDisks.
func renderHub(objects ...runtime.Object) (KubeHub, *fake.Clientset) {
	client := fake.NewClientset(objects...)
	return KubeHub{Client: client, Namespace: DefaultNamespace, StatefulSet: DefaultStatefulSet, ConfigMap: DefaultConfigMap, Disks: renderDisks()}, client
}

// precondition runs Precondition on a fake hub holding natsConf, authConf and the chart's
// StatefulSet.
func precondition(t *testing.T, natsConf, authConf string) (*Render, error) {
	t.Helper()
	hub, _ := renderHub(holdtest.RenderConfigMap(natsConf, authConf), chartStatefulSet(renderImage, holdtest.ChartEnv(3)))
	return Precondition(t.Context(), hub)
}

// TestHoldTheRender shows the render check (step 1's "The render"):
// the clustered hub's render, the ConfigMap envoy-nats-config the chart renders and the
// StatefulSet that starts each pod with it, read through the Kubernetes API and parsed with
// nats-server's own conf package, stops the hold naming each account block, subject mapping,
// import and export, and the gateway, leafnodes, unauthorized cluster block and missing callout
// the precondition names. Precondition takes no workflow, so the same render stops every
// workflow's preflight. Positive control: the $G-only render, chart 2.15.1's nats.conf with the
// route authorization and core's auth.conf holding the callout and the auth service's own user,
// passes, and names the two route variables it cannot resolve from the pod spec. Production change
// that would fail it: a check that misses a block, that matches keys with their case, or that does
// not read the included auth.conf.
func TestHoldTheRender(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	natsConf := holdtest.ChartNatsConf
	authConf := holdtest.AuthConf(t, keys)

	r, err := precondition(t, natsConf, authConf)
	require.NoError(t, err, "the $G-only render with auth_callout and the auth service's own user")
	require.Equal(t, []string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2"}, r.Servers)
	for _, pod := range r.Servers {
		require.Equal(t, []string{
			"$NATS_ROUTE_PASSWORD (secretKeyRef envoy-nats-route/route-1)",
			"$NATS_ROUTE_URLS ($(NATS_ROUTE_PASSWORD) of secretKeyRef envoy-nats-route/route-1)",
		}, r.Unresolved[pod], "the route variables %s's render references", pod)
	}
	require.Empty(t, r.Digests, "no digest is the pods' while a variable stays unresolved")

	for _, c := range []struct {
		name, add string
		names     []string
	}{
		{"an account block", "accounts { A: {} }\n", []string{"an accounts block (accounts: A)"}},
		{"an account block spelled with capitals", "Accounts { A: {} }\n", []string{"an accounts block (Accounts: A)"}},
		{"an import and an export", "accounts {\n  A: { imports: [ { stream: { account: B, subject: \"x.>\" } } ] }\n  B: { exports: [ { stream: \"x.>\" } ] }\n}\n",
			[]string{"account A's imports", "account B's exports"}},
		{"a service import", "accounts {\n  A: { imports: [ { service: { account: B, subject: \"$KV.envoy_sessions.>\" } } ] }\n  B: { exports: [ { service: \"$KV.envoy_sessions.>\" } ] }\n}\n",
			[]string{"account A's imports", "account B's exports"}},
		{"a top-level subject mapping", "mappings { \"in.>\": \"$KV.envoy_sessions.>\" }\n", []string{"a subject mapping block (mappings: in.>)"}},
		{"a mapping spelled maps", "maps { \"in.>\": \"out.>\" }\n", []string{"a subject mapping block (maps: in.>)"}},
		{"an account's mapping", "accounts { A: { mappings { \"a\": \"b\" } } }\n", []string{"account A's subject mappings (mappings: a)"}},
		{"an operator's JWT accounts", "operator: \"/etc/nats/operator.jwt\"\nresolver: MEMORY\n",
			[]string{"an account source outside $G (operator)", "an account source outside $G (resolver)"}},
		{"a gateway", "gateway { name: other, port: 7222 }\n", []string{"a gateway block (gateway)"}},
		{"a leafnodes block", "leafnodes { port: 7422 }\n", []string{"a leafnodes block (leafnodes)"}},
		{"a leafnodes block spelled leaf", "leaf { remotes: [ { url: \"nats://elsewhere:7422\" } ] }\n", []string{"a leafnodes block (leaf)"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := precondition(t, natsConf, authConf+c.add)
			requireRefusal(t, err, StepPreflight, c.names...)
		})
	}

	t.Run("today's cluster block, with no route authorization", func(t *testing.T) {
		_, err := precondition(t, renderTestdata(t, "render-nats-today.conf"), authConf)
		requireRefusal(t, err, StepPreflight, "a cluster block without route authorization (cluster.authorization with a user and a password)")
	})
	t.Run("route authorization with no password", func(t *testing.T) {
		withoutPassword := strings.Replace(natsConf, `"password": $NATS_ROUTE_PASSWORD,`, "", 1)
		require.NotEqual(t, natsConf, withoutPassword)
		_, err := precondition(t, withoutPassword, authConf)
		requireRefusal(t, err, StepPreflight, "a cluster block without route authorization")
	})
	t.Run("no auth_callout", func(t *testing.T) {
		withoutCallout, err := core.Authorization{Users: []core.User{holdtest.AuthServiceUser(keys)}}.Render([]string{"no callout"})
		require.NoError(t, err)
		_, err = precondition(t, natsConf, withoutCallout)
		requireRefusal(t, err, StepPreflight, "no auth_callout in authorization")
	})
	t.Run("no authorization at all", func(t *testing.T) {
		_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", "", 1), authConf)
		requireRefusal(t, err, StepPreflight, "no authorization block, so no auth_callout")
	})
	t.Run("a callout placing clients outside $G", func(t *testing.T) {
		outside := strings.Replace(authConf, "  auth_callout {\n", "  auth_callout {\n    account: \"OTHER\"\n", 1)
		require.NotEqual(t, authConf, outside)
		_, err := precondition(t, natsConf, outside)
		requireRefusal(t, err, StepPreflight, "auth_callout places its clients in account OTHER, not $G")
	})
	t.Run("an include outside the ConfigMap is UNKNOWN", func(t *testing.T) {
		// The reader's directory is made under TMPDIR, beside a file outside.conf that parses, so
		// the include check alone refuses it, before any file is written or parsed. In the pod the
		// same include reads a file of the image the operator cannot see.
		scratch := t.TempDir()
		t.Setenv("TMPDIR", scratch)
		require.NoError(t, os.WriteFile(filepath.Join(scratch, "outside.conf"), []byte("max_payload: 1024\n"), 0o600))
		_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  include ../outside.conf;", 1), authConf)
		requireUnknown(t, err, StepPreflight, `the render envoy/envoy-nats-config includes "../outside.conf", which is not a file of the ConfigMap`)
	})
	t.Run("a render that does not parse is UNKNOWN", func(t *testing.T) {
		_, err := precondition(t, natsConf+"broken: \"no end\n", authConf)
		requireUnknown(t, err, StepPreflight, "parse the render envoy/envoy-nats-config as envoy-nats-0 reads it")
	})
	t.Run("an include the ConfigMap does not hold is UNKNOWN", func(t *testing.T) {
		_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  include params.conf;", 1), authConf)
		requireUnknown(t, err, StepPreflight, `the render envoy/envoy-nats-config includes "params.conf", which is not a file of the ConfigMap`)
	})
}

// TestHoldStaticUsers shows the static-user check (the only static user is the auth service's):
// the auth service's own user, the one user auth_callout's auth_users lists, does not stop
// the hold, and any other static user or credential does, named by the name core's render writes
// beside its key, as does an auth service user granted more than subscribe $SYS.REQ.USER.AUTH and
// publish under $SYS._INBOX. (core's serviceGrantRefusal rule). Control: the render whose only
// static user is the auth service's, with the callout's grant, passes, and Render.AuthUser is that
// user's public nkey, the authorized_user /connz shows for the auth service (report.go's
// Report.AuthUser). A render whose declared servers each name another auth service user, through a
// variable of the pod spec, stops the hold naming them. A hub's login level adds one name to
// auth_users that admits no client: it is no second user, at level 0 or above, and it hides none.
// Production change that would fail it: a check that skips a users entry, counts auth_users as the
// service, reads a missing permissions block as no grant rather than every subject, accepts an entry
// beyond the callout's subjects, leaves AuthUser unset or set from one server alone, counts the
// level's name as a user, or takes a name, a queue or a reported level that is not the one that
// core's render writes, in auth.conf or in the nats.conf around it.
func TestHoldStaticUsers(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	natsConf := holdtest.ChartNatsConf

	r, err := precondition(t, natsConf, holdtest.AuthConf(t, keys))
	require.NoError(t, err, "the auth service's own user alone")
	require.Equal(t, keys.ServicePublic, r.AuthUser, "the auth service's user, as auth_callout's auth_users lists it")

	t.Run("a server of its own auth service user each", func(t *testing.T) {
		// Each pod's POD_NAME is its own name (the chart's fieldRef), so each server's one static
		// user, and the one user its auth_users lists, is another.
		perPod := fmt.Sprintf("authorization {\n  users: [\n    { user: $POD_NAME, password: \"x\", permissions: { publish: { allow: [\"$SYS._INBOX.>\"] }, subscribe: { allow: [\"$SYS.REQ.USER.AUTH\"] } } }\n  ]\n"+
			"  auth_callout {\n    issuer: %q\n    auth_users: [ $POD_NAME ]\n    xkey: %q\n  }\n}\n", keys.IssuerPublic, keys.XKeyPublic)
		_, err := precondition(t, natsConf, perPod)
		requireRefusal(t, err, StepPreflight, "the declared servers' renders name different auth service users: envoy-nats-0, envoy-nats-1, envoy-nats-2")
	})
	t.Run("two authorization blocks", func(t *testing.T) {
		// nats-server applies both, in its map's order, so which auth service user is in force is
		// not known; each block alone would pass.
		authConf := holdtest.AuthConf(t, keys)
		second := strings.Replace(authConf, "authorization {", "Authorization {", 1)
		require.NotEqual(t, authConf, second)
		_, err := precondition(t, natsConf, authConf+second)
		requireRefusal(t, err, StepPreflight, "more than one authorization block (Authorization, authorization)")
	})

	listener := core.User{
		Name: "envoy-listener-hub-a", NKey: userKey(t), HasSeed: true,
		Publish: &core.Rules{Allow: []string{"$KV.envoy_sessions.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
	}
	t.Run("a second keyed user", func(t *testing.T) {
		_, err := precondition(t, natsConf, holdtest.AuthConf(t, keys, listener))
		requireRefusal(t, err, StepPreflight,
			"static user envoy-listener-hub-a ("+listener.NKey+") beside the auth service's own",
			"auth_callout's auth_users lists 2 users")
	})
	for _, level := range []int{0, 1} {
		t.Run(fmt.Sprintf("login level %d", level), func(t *testing.T) {
			r, err := precondition(t, natsConf, holdtest.AuthConfAtLevel(t, keys, level))
			require.NoError(t, err)
			require.Equal(t, keys.ServicePublic, r.AuthUser)
		})
	}
	t.Run("a second keyed user at a login level", func(t *testing.T) {
		_, err := precondition(t, natsConf, holdtest.AuthConfAtLevel(t, keys, 1, listener))
		requireRefusal(t, err, StepPreflight,
			"static user envoy-listener-hub-a ("+listener.NKey+") beside the auth service's own",
			"auth_callout's auth_users lists 2 users")
	})
	replaced := func(text, old, with string) string {
		t.Helper()
		require.Contains(t, text, old)
		return strings.Replace(text, old, with, 1)
	}
	around := func(text string) string {
		t.Helper()
		return replaced(natsConf, "include auth.conf;", "include auth.conf;\n"+text)
	}
	const (
		name     = `"envoy-login-level-1"]`
		reported = `{"envoy-login-level": "1"}`
		queue    = `"$SYS.REQ.USER.AUTH envoy-auth-1"`
		unread   = "a login level the hold cannot read: "
	)
	noLevel, atLevel := holdtest.AuthConf(t, keys), holdtest.AuthConfAtLevel(t, keys, 1)
	for _, c := range []struct {
		name, natsConf, authConf string
		names                    []string
	}{
		{"a level its auth_users do not name", natsConf, replaced(atLevel, reported, `{"envoy-login-level": "0"}`),
			[]string{unread, "server_metadata reports login level 0"}},
		{"a level that only server_metadata reports", natsConf, replaced(atLevel, ", "+name, "]"),
			[]string{unread, "server_metadata reports login level 1"}},
		{"a level that only auth_users names", natsConf, replaced(atLevel, "server_metadata: "+reported, ""),
			[]string{unread, "server_metadata reports no level"}},
		{"a level that only the queue names", natsConf, replaced(noLevel, `"$SYS.REQ.USER.AUTH"`, queue),
			[]string{"is granted subscribe $SYS.REQ.USER.AUTH envoy-auth-1, beyond"}},
		{"another level's name", natsConf, replaced(atLevel, name, `"envoy-login-level-2"]`),
			[]string{unread, "is not the one name of a level in auth_users", "auth_users lists 2 users"}},
		{"a name that only begins as the level's", natsConf, replaced(atLevel, name, `"envoy-login-level-1x"]`),
			[]string{unread, "is not the one name of a level in auth_users", "auth_users lists 2 users"}},
		{"the level's name twice", natsConf, replaced(atLevel, name, `"envoy-login-level-1", `+name),
			[]string{unread, "is not the one name of a level in auth_users", "auth_users lists 3 users"}},
		{"the level's name before the service key", natsConf,
			replaced(atLevel, fmt.Sprintf(`[%q, "envoy-login-level-1"]`, keys.ServicePublic), fmt.Sprintf(`["envoy-login-level-1", %q]`, keys.ServicePublic)),
			[]string{unread, "is not the one name of a level in auth_users", "auth_users lists 2 users"}},
		{"an adjacent unrecognized name", natsConf, replaced(atLevel, name, `"envoy-login-level-1x", `+name),
			[]string{unread, "is not the one name of a level in auth_users", "auth_users lists 3 users"}},
		{"one more name in auth_users", natsConf, replaced(atLevel, name, `"someone", `+name),
			[]string{unread, "auth_users does not hold the key of each user and no other", "auth_users lists 3 users"}},
		{"another level's queue", natsConf, replaced(atLevel, queue, `"$SYS.REQ.USER.AUTH envoy-auth-2"`),
			[]string{unread, "are not the one allow"}},
		{"a level that this release has no record of", natsConf,
			strings.NewReplacer("envoy-auth-1", "envoy-auth-999", "envoy-login-level-1", "envoy-login-level-999", reported, `{"envoy-login-level": "999"}`).Replace(atLevel),
			[]string{unread, "this release has no record of login level 999"}},
		{"a user with a password under the level's name", natsConf, replaced(atLevel, "  users: [\n", "  users: [\n    { user: \"envoy-login-level-1\", password: \"x\" }\n"),
			[]string{"static user envoy-login-level-1 beside the auth service's own"}},

		{"a level that only nats.conf reports", around(`"server_metadata": ` + reported + ","), noLevel,
			[]string{unread, "is not the one name of a level in auth_users"}},
		{"nats.conf reports another level", around(`"server_metadata": {"envoy-login-level": "0"},`), atLevel,
			[]string{unread, "is not the one name of a level in auth_users"}},
		{"nats.conf reports a second level under another spelling", around(`"Server_Metadata": {"envoy-login-level": "0"},`), atLevel,
			[]string{unread, "holds the key Server_Metadata, which no render writes"}},
		{"nats.conf's authorization block names no level", around(noLevel), atLevel,
			[]string{unread, "is not the one name of a level in auth_users"}},
		{"nats.conf's authorization block names the level twice", around(replaced(atLevel, name, `"envoy-login-level-1", `+name)), atLevel,
			[]string{unread, "auth_users lists 3 users"}},
		{"nats.conf's authorization block has another level's queue", around(replaced(atLevel, queue, `"$SYS.REQ.USER.AUTH envoy-auth"`)), atLevel,
			[]string{unread, "are not the one allow"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := precondition(t, c.natsConf, c.authConf)
			requireRefusal(t, err, StepPreflight, c.names...)
		})
	}
	t.Run("metadata of no login level", func(t *testing.T) {
		_, err := precondition(t, around(`"server_metadata": {"region": "hub-a"},`), noLevel)
		require.NoError(t, err)
	})
	t.Run("a numbered queue in default permissions without a level", func(t *testing.T) {
		permissions := `"permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}`
		auth := replaced(noLevel, `, `+permissions, "")
		auth = replaced(auth, "authorization {", `authorization {
  default_permissions: {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH envoy-auth-1"]}}`)
		_, err := precondition(t, natsConf, auth)
		requireRefusal(t, err, StepPreflight, "is granted subscribe $SYS.REQ.USER.AUTH envoy-auth-1, beyond")
	})

	service := fmt.Sprintf(`{"nkey": %q, "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}`, keys.ServicePublic)
	callout := fmt.Sprintf("  auth_callout {\n    issuer: %q\n    auth_users: [%q]\n    xkey: %q\n  }\n", keys.IssuerPublic, keys.ServicePublic, keys.XKeyPublic)
	handWritten := func(users, extra string) string {
		return "authorization {\n  users: [\n    # envoy-auth\n    " + service + "\n" + users + "  ]\n" + callout + extra + "}\n"
	}
	for _, c := range []struct {
		name, authConf string
		names          []string
	}{
		{"a user with a password, not in auth_users", handWritten("    { user: admin, password: \"s3cret\" }\n", ""), []string{"static user admin beside the auth service's own"}},
		{"a keyed user not in auth_users", handWritten("    # stray\n    { nkey: \""+listener.NKey+"\" }\n", ""), []string{"static user stray (" + listener.NKey + ") beside the auth service's own"}},
		{"the block's own user", handWritten("", "  user: root\n  password: x\n"), []string{"a static user root in authorization.user"}},
		{"a token", handWritten("", "  token: \"t0ken\"\n"), []string{"a static token in authorization.token"}},
		{"a fallback user", handWritten("", "") + "no_auth_user: \"" + keys.ServicePublic + "\"\n", []string{"no_auth_user " + keys.ServicePublic}},
		{"a websocket's own user", handWritten("", "") + "websocket { port: 8080, authorization { user: ws, password: x } }\n", []string{"a static credential in websocket.authorization (user)"}},
		{"an MQTT fallback user", handWritten("", "") + "mqtt { port: 1883, no_auth_user: anyone }\n", []string{"mqtt.no_auth_user anyone"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := precondition(t, natsConf, c.authConf)
			requireRefusal(t, err, StepPreflight, c.names...)
		})
	}

	t.Run("today's six static users and no callout", func(t *testing.T) {
		var users []core.User
		for _, name := range []string{"envoy-listener-hub-a", "envoy-listener-hub-b", "dispatch", "envoy-measure", "envoy-move", "envoy-sessions"} {
			users = append(users, core.User{Name: name, NKey: userKey(t), Publish: &core.Rules{Allow: []string{">"}}, Subscribe: &core.Rules{Allow: []string{">"}}})
		}
		today, err := core.Authorization{Users: users}.Render([]string{"today"})
		require.NoError(t, err)
		_, err = precondition(t, renderTestdata(t, "render-nats-today.conf"), today)
		requireRefusal(t, err, StepPreflight, "no auth_callout in authorization", "static user dispatch (", "the static envoy-move (",
			"a cluster block without route authorization")
	})

	for _, c := range []struct {
		name               string
		publish, subscribe []string
		names              []string
	}{
		{"a publish beyond its replies", []string{"$SYS._INBOX.>", "$JS.API.>"}, []string{"$SYS.REQ.USER.AUTH"},
			[]string{"the auth service's user envoy-auth (" + keys.ServicePublic + ") is granted publish $JS.API.>"}},
		{"the bare reply prefix's parent", []string{"$SYS.>"}, []string{"$SYS.REQ.USER.AUTH"}, []string{"is granted publish $SYS.>"}},
		{"a subscribe beyond the requests", []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH", "_INBOX.>"}, []string{"is granted subscribe _INBOX.>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wide := holdtest.AuthServiceUser(keys)
			wide.Publish, wide.Subscribe = &core.Rules{Allow: c.publish}, &core.Rules{Allow: c.subscribe}
			a := core.Authorization{Users: []core.User{wide}, Callout: &core.AuthCallout{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: "envoy-auth"}}
			text, err := a.Render([]string{"a wide auth service"})
			require.NoError(t, err)
			_, err = precondition(t, natsConf, text)
			requireRefusal(t, err, StepPreflight, c.names...)
		})
	}
	t.Run("a queue group on the requests is the callout's grant", func(t *testing.T) {
		queued := holdtest.AuthServiceUser(keys)
		queued.Subscribe = &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH envoy-auth"}}
		a := core.Authorization{Users: []core.User{queued}, Callout: &core.AuthCallout{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: "envoy-auth"}}
		text, err := a.Render([]string{"a queue group"})
		require.NoError(t, err)
		_, err = precondition(t, natsConf, text)
		require.NoError(t, err)
	})
	for _, c := range []struct {
		name, entry string
		names       []string
	}{
		{"no permissions", fmt.Sprintf(`{"nkey": %q}`, keys.ServicePublic), []string{"has no permissions, so it may publish and subscribe to every subject"}},
		{"no publish", fmt.Sprintf(`{"nkey": %q, "permissions": {"subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}`, keys.ServicePublic), []string{"may publish to every subject"}},
		{"an empty allow list", fmt.Sprintf(`{"nkey": %q, "permissions": {"publish": {"allow": []}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}`, keys.ServicePublic), []string{"has no publish allow list"}},
		{"a deny alone", fmt.Sprintf(`{"nkey": %q, "permissions": {"publish": {"deny": ["x"]}, "subscribe": "$SYS.REQ.USER.AUTH"}}`, keys.ServicePublic), []string{"has no publish allow list"}},
		{"allow_responses", fmt.Sprintf(`{"nkey": %q, "permissions": {"publish": ["$SYS._INBOX.>"], "subscribe": ["$SYS.REQ.USER.AUTH"], "allow_responses": true}}`, keys.ServicePublic), []string{"is granted allow_responses"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(handWritten("", ""), service, c.entry, 1)
			_, err := precondition(t, natsConf, text)
			requireRefusal(t, err, StepPreflight, c.names...)
		})
	}
}

// hubMovePublish is the deployment's envoy-move grant (envoy-cluster/hub.go:285-296), which
// reaches every protected stream through STREAM.UPDATE.* and STREAM.DELETE.*.
var hubMovePublish = []string{
	"$JS.API.INFO", "$JS.API.STREAM.NAMES", "$JS.API.STREAM.LIST", "$JS.API.STREAM.INFO.*", "$JS.API.STREAM.UPDATE.*",
	"$JS.API.STREAM.RESTORE.*", "$JS.SNAPSHOT.RESTORE.>", "$JS.API.STREAM.DELETE.*", "$JS.API.CONSUMER.NAMES.*",
	"$JS.API.CONSUMER.LIST.*", "$JS.API.CONSUMER.INFO.*.*",
}

// TestHoldPreflightNoEnvoyMove shows step 1's "No static envoy-move user": a
// render that still holds the deployment's static move user, as core renders it with its grant,
// stops the preflight naming envoy-move. Control: the same render without it passes. Production
// change that would fail it: a check that names users by key alone, or that reads the move user's
// key as the auth service's because auth_users lists it too.
func TestHoldPreflightNoEnvoyMove(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	natsConf := holdtest.ChartNatsConf
	move := core.User{
		Name: "envoy-move", NKey: userKey(t),
		Publish: &core.Rules{Allow: hubMovePublish}, Subscribe: &core.Rules{Allow: []string{"_INBOX_envoy_move.>"}},
	}
	withMove := holdtest.AuthConf(t, keys, move)
	require.Contains(t, withMove, "# envoy-move\n", "core names the user beside its key")

	_, err := precondition(t, natsConf, withMove)
	requireRefusal(t, err, StepPreflight, "the static envoy-move ("+move.NKey+") user, which connects past the callout")

	_, err = precondition(t, natsConf, holdtest.AuthConf(t, keys))
	require.NoError(t, err, "the control: the same render without envoy-move")
}

// operatorRight is one read the hold's Role and ClusterRole grant the operator: get on resource by
// name in namespace, or on every name when name is "".
type operatorRight struct {
	resource, namespace, name string
}

// operatorPreconditionRights are the operator's reads of the precondition and of step 1's claims:
// get on ConfigMap envoy-nats-config and StatefulSet envoy-nats, get on the three JetStream claims,
// and get on persistentvolumes, which are cluster-scoped.
func operatorPreconditionRights() []operatorRight {
	rights := []operatorRight{
		{"configmaps", DefaultNamespace, DefaultConfigMap},
		{"statefulsets", DefaultNamespace, DefaultStatefulSet},
		{"persistentvolumes", "", ""},
	}
	for i := range 3 {
		rights = append(rights, operatorRight{"persistentvolumeclaims", DefaultNamespace, fmt.Sprintf("envoy-nats-js-envoy-nats-%d", i)})
	}
	return rights
}

// grantOnly makes client answer Forbidden to every request but a get rights grants, as the API
// server's RBAC answers the operator's ServiceAccount, and records each request it answered.
func grantOnly(client *fake.Clientset, rights []operatorRight) *[]string {
	var mu sync.Mutex
	asked := &[]string{}
	client.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		name := ""
		if get, ok := action.(k8stesting.GetAction); ok {
			name = get.GetName()
		}
		resource := action.GetResource()
		mu.Lock()
		*asked = append(*asked, fmt.Sprintf("%s %s %s/%s", action.GetVerb(), resource.Resource, action.GetNamespace(), name))
		mu.Unlock()
		for _, r := range rights {
			if action.GetVerb() == "get" && r.resource == resource.Resource && r.namespace == action.GetNamespace() && (r.name == "" || r.name == name) {
				return false, nil, nil
			}
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: resource.Group, Resource: resource.Resource}, name,
			errors.New("the operator's Role grants no such request"))
	})
	return asked
}

// TestHoldThePreconditionReads shows that the precondition's reads need exactly the operator's
// Role's read rights: under a fake API server that grants the operator only that Role's gets by
// name, the render's ConfigMap and StatefulSet and step 1's claims and volumes are read, and each
// request the reader made is one of those gets. Control: each right removed in turn, its read is
// refused Forbidden and the hold stops as UNKNOWN naming that read. The VM instance's read is
// dropped with the VM hub (clustered hub only). Production change that would fail it: a reader that
// lists, watches or reads anything that Role does not grant, or that reads a refused read as empty.
func TestHoldThePreconditionReads(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	objects := append([]runtime.Object{
		holdtest.RenderConfigMap(holdtest.ChartNatsConf, holdtest.AuthConf(t, keys)),
		chartStatefulSet(renderImage, holdtest.ChartEnv(3)),
	}, claimObjects()...)
	run := func(rights []operatorRight) (*[]string, error) {
		hub, client := renderHub(objects...)
		asked := grantOnly(client, rights)
		r, err := Precondition(t.Context(), hub)
		if err != nil {
			return asked, err
		}
		_, err = ReadClaims(t.Context(), hub, r)
		return asked, err
	}

	asked, err := run(operatorPreconditionRights())
	require.NoError(t, err, "the reads under exactly the operator's Role's rights")
	require.Equal(t, []string{
		"get configmaps envoy/envoy-nats-config",
		"get statefulsets envoy/envoy-nats",
		"get persistentvolumeclaims envoy/envoy-nats-js-envoy-nats-0",
		"get persistentvolumes /pv-envoy-nats-0",
		"get persistentvolumeclaims envoy/envoy-nats-js-envoy-nats-1",
		"get persistentvolumes /pv-envoy-nats-1",
		"get persistentvolumeclaims envoy/envoy-nats-js-envoy-nats-2",
		"get persistentvolumes /pv-envoy-nats-2",
	}, *asked, "every request the reader made")

	for i, right := range operatorPreconditionRights() {
		t.Run("without get "+right.resource+" "+right.name, func(t *testing.T) {
			rights := append(append([]operatorRight{}, operatorPreconditionRights()[:i]...), operatorPreconditionRights()[i+1:]...)
			_, err := run(rights)
			what := map[string]string{
				"configmaps":   "read ConfigMap envoy/envoy-nats-config",
				"statefulsets": "read StatefulSet envoy/envoy-nats",
				// Without the ClusterRole, the first claim's volume is the first read refused.
				"persistentvolumes":      "read PersistentVolume pv-envoy-nats-0",
				"persistentvolumeclaims": "read PersistentVolumeClaim envoy/" + right.name,
			}[right.resource]
			unknown := requireUnknown(t, err, StepPreflight, what)
			require.True(t, apierrors.IsForbidden(unknown.Err), "the refusal is the API server's Forbidden: %v", unknown.Err)
		})
	}
}

// A variable the render references is read only as the pod's nats container declares it: one the
// container does not declare is UNKNOWN naming it when this process's own environment holds it, so
// no value of the operator's stands in for the pod's (parsePod). The render references $HOME, which
// the chart's container does not declare and the test's environment sets. A variable the render
// defines itself, and this process does not hold, still resolves. The control is a parse that
// unsets only the names the container declares, so nats-server's conf parser reads $HOME from
// this process and the render passes.
func TestHoldARenderVariableTheContainerDoesNotDeclareIsUnknown(t *testing.T) {
	t.Setenv("HOME", "/home/operator")
	keys := testnats.NewCalloutKeys(t)
	authConf := holdtest.AuthConf(t, keys)
	with := func(lines string) string {
		conf := strings.Replace(holdtest.ChartNatsConf, "\"http_port\": 8222,\n", "\"http_port\": 8222,\n"+lines, 1)
		require.NotEqual(t, holdtest.ChartNatsConf, conf)
		return conf
	}
	_, err := precondition(t, with("  \"server_tags\": [$HOME],\n"), authConf)
	requireUnknown(t, err, StepPreflight, "$HOME", "does not declare")

	_, err = precondition(t, with("  \"writerhold_render_tag\": \"edge\",\n  \"server_tags\": [$writerhold_render_tag],\n"), authConf)
	require.NoError(t, err, "a variable the render defines itself")
}

// TestHoldRenderRefusesOutsideIncludesBeforeReadingAnyFile shows that an include whose path is not
// exactly a key of the ConfigMap is refused, its path quoted, before the render writes or parses
// any file, so a ConfigMap cannot make the reader open a file outside the ConfigMap: an absolute
// path or one holding `..`, quoted or not; a quoted path holding white space, which nats-server's
// lexer reads whole to its closing quote and whose `..` the parse's filepath.Join cleans; the
// keyword in a case strings.ToLower folds to include, as the lexer reads it; and an include in an
// included file. A file x beside the render's temp dir holds invalid syntax, so a parse that opened
// it would fail on it rather than on the include. A file included from more than one place, which
// the parser parses again at each include, is refused before any file is written, naming it, and a
// megabyte of `include` and a no-break space, whose every keyword is followed by a path that is no
// key, is refused within a second. A nats container env value the parse would set is refused,
// naming the variable, the pod and the render, when it holds an include, which the parse would open
// relative to the reading process's working directory, or a variable reference, which the parse
// would read from the reading process's environment. The controls: the production render's
// `include auth.conf;`, and the same include quoted either way, are admitted.
func TestHoldRenderRefusesOutsideIncludesBeforeReadingAnyFile(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	natsConf := holdtest.ChartNatsConf
	authConf := holdtest.AuthConf(t, keys)
	refused := func(path string) string {
		return fmt.Sprintf("the render envoy/envoy-nats-config includes %q, which is not a file of the ConfigMap", path)
	}

	for _, c := range []struct {
		name, directive, want string
	}{
		{"absolute path", "include /etc/passwd;", "/etc/passwd"},
		{"quoted absolute path", `INCLUDE "/etc/passwd"`, "/etc/passwd"},
		{"parent traversal", "include ../x;", "../x"},
		{"quoted parent traversal", `include '../x'`, "../x"},
		{"a quoted path holding a space", `include "a b/../x"`, "a b/../x"},
		{"a single-quoted path holding a space", `include 'a b/../x'`, "a b/../x"},
		{"the keyword in a case strings.ToLower folds to include", "İnclude ../x;", "../x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			require.NoError(t, os.WriteFile(filepath.Join(scratch, "x"), []byte("canary: \"unterminated\n"), 0o600))

			_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  "+c.directive, 1), authConf)
			requireUnknown(t, err, StepPreflight, refused(c.want))
		})
	}

	t.Run("parent traversal in included file", func(t *testing.T) {
		scratch := t.TempDir()
		t.Setenv("TMPDIR", scratch)
		require.NoError(t, os.WriteFile(filepath.Join(scratch, "x"), []byte("canary: \"unterminated\n"), 0o600))

		_, err := precondition(t, natsConf, authConf+"\ninclude ../x;\n")
		requireUnknown(t, err, StepPreflight, refused("../x"))
	})

	// With TMPDIR a directory that does not exist, a render whose check passed would stop at its
	// temp dir's make, before it writes or parses a file.
	for _, c := range []struct{ name, directive, want string }{
		{"parent traversal", "include ../x;", "../x"},
		{"a quoted path holding a space that climbs to /etc/passwd", `include "a b/../../../../etc/passwd"`, "a b/../../../../etc/passwd"},
	} {
		t.Run("no temp dir is created or file read before refusing "+c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
			_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  "+c.directive, 1), authConf)
			requireUnknown(t, err, StepPreflight, refused(c.want))
		})
	}

	// A file that includes itself, or two that include each other, would make the parser recurse
	// until the run runs out of stack: refused before any file is written or parsed.
	for _, c := range []struct{ name, auth, want string }{
		{"a file that includes itself", authConf + "\ninclude auth.conf;\n", `"auth.conf" includes itself`},
		{"two files that include each other", authConf + "\ninclude nats.conf;\n", `includes itself`},
	} {
		t.Run("refused before any file is read: "+c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
			_, err := precondition(t, natsConf, c.auth)
			requireUnknown(t, err, StepPreflight, c.want)
		})
	}

	t.Run("control: an include of a file the ConfigMap holds is admitted, quoted or not", func(t *testing.T) {
		for _, directive := range []string{"include auth.conf;", `include "auth.conf";`, `include 'auth.conf'`} {
			_, err := precondition(t, strings.Replace(natsConf, "include auth.conf;", directive, 1), authConf)
			require.NoError(t, err, "%s", directive)
		}
	})

	// A file the parser reaches by more than one include is parsed again at each, so files each
	// including the next twice double the parse at each level: refused before any file is written,
	// whether the two includes are in one file or in two.
	for _, c := range []struct {
		name  string
		files map[string]string
	}{
		{"a file included twice from one file", map[string]string{
			"nats.conf": strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  include auth.conf;", 1), "auth.conf": authConf,
		}},
		{"a file included from two files", map[string]string{
			"nats.conf": strings.Replace(natsConf, "include auth.conf;", "include auth.conf;\n  include extra.conf;", 1), "auth.conf": authConf,
			"extra.conf": "include auth.conf;\n",
		}},
	} {
		t.Run("refused before any file is read: "+c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
			configMap := holdtest.RenderConfigMap(natsConf, authConf)
			configMap.Data = c.files
			hub, _ := renderHub(configMap, chartStatefulSet(renderImage, holdtest.ChartEnv(3)))
			_, err := Precondition(t.Context(), hub)
			requireUnknown(t, err, StepPreflight, `the render envoy/envoy-nats-config includes "auth.conf" from more than one place`)
		})
	}

	t.Run("a megabyte of include keywords is refused within a second, quoting at most 128 bytes of the path", func(t *testing.T) {
		const bound = time.Second
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
		keywords := strings.Repeat("include\u00a0", (1<<20)/len("include\u00a0")) + "x"
		start := time.Now()
		_, err := precondition(t, natsConf, authConf+"\n"+keywords)
		elapsed := time.Since(start)
		t.Logf("refused %d bytes of include keywords in %v", len(keywords), elapsed)
		var unknown *Unknown
		if !errors.As(err, &unknown) || unknown.Step != StepPreflight || !strings.Contains(unknown.Error(), "which is not a file of the ConfigMap") {
			text := fmt.Sprint(err)
			t.Fatalf("want an UNKNOWN of %s refusing an include that is no file of the ConfigMap, got %.300q", StepPreflight, text)
		}
		if elapsed >= bound {
			t.Fatalf("refusing %d bytes of include keywords took %v, want under %v", len(keywords), elapsed, bound)
		}
		require.Less(t, len(unknown.Error()), 1024, "the refusal quotes the whole path")
		require.Contains(t, unknown.Error(), fmt.Sprintf("(%d bytes)", len(keywords)-len("include")), "the refusal names the cut path's length")
	})

	// nats-server's parser reads a variable's value as configuration, with no file around it
	// (v2.15.1 conf/parse.go lookupVariable, 474-478): an include in it is opened relative to the
	// reading process's working directory, and a variable it references read from that process's
	// environment. The test runs in a directory beside outside.conf, which holds invalid syntax, so a
	// parse that opened it would fail on it, with $HOME set, so a parse that read it would pass.
	for _, c := range []struct{ name, value, want string }{
		{"an include", "n\ninclude ../outside.conf", `holds an include of "../outside.conf"`},
		{"a variable reference", "$HOME", `references the variable "HOME"`},
	} {
		t.Run("a nats container env value holding "+c.name+" is refused before it is set", func(t *testing.T) {
			t.Setenv("HOME", "/home/operator")
			scratch := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(scratch, "outside.conf"), []byte("canary: \"unterminated\n"), 0o600))
			cwd := filepath.Join(scratch, "cwd")
			require.NoError(t, os.Mkdir(cwd, 0o700))
			t.Chdir(cwd)
			env := holdtest.ChartEnv(3)
			i := slices.IndexFunc(env, func(e corev1.EnvVar) bool { return e.Name == "SERVER_NAME" })
			require.GreaterOrEqual(t, i, 0, "the chart's env declares SERVER_NAME")
			env[i].Value = c.value
			hub, _ := renderHub(holdtest.RenderConfigMap(natsConf, authConf), chartStatefulSet(renderImage, env))
			_, err := Precondition(t.Context(), hub)
			requireUnknown(t, err, StepPreflight, "$SERVER_NAME", holdtest.Pod(0), "envoy/envoy-nats-config", c.want)
		})
	}
}
