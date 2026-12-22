package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	testDispatchURL = "https://dispatch.internal.example"
	testBrokerURL   = "https://secrets.internal.example"
)

// recordFor builds a current launch record, whose controller catalog is rebuilt.
func (r *Runtime) recordFor(role claim.Role, generation uint64, enrolled, dispatchToken bool) (string, error) {
	return r.launchRecord(role, generation, enrolled, dispatchToken, runtime.RebuiltRoleProfile)
}

// addressRuntime is a runtime with testOptions, Dispatch and the secrets broker configured, then
// edited by edit (nil for none).
func addressRuntime(t *testing.T, edit func(*Options)) *Runtime {
	t.Helper()
	opts := testOptions()
	opts.AgentSecrets = &AgentSecrets{URL: testBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	opts.DispatchURL, opts.Dispatch = brokerDispatchFor(opts.AgentSecrets)
	if edit != nil {
		edit(&opts)
	}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// movedSince is what a runtime named now reads of a tester launched under launched: the stream its
// issue pod's launcher dials, then its generation-1 record, written with that pod's own
// enrollment decision (Runtime.enrollsIn) and compared against what a generation started in that
// same pod would be handed now.
func movedSince(t *testing.T, launched, now *Runtime) []movedAddress {
	t.Helper()
	pod := &corev1.Pod{Spec: podOf(t, launched, workerSpec(t))}
	record, err := launched.recordFor(claim.RoleTester, 1, launched.enrollsIn(&pod.Spec, claim.RoleTester), false)
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{addressesAnnotation(claim.RoleTester): record}}}
	var moved []movedAddress
	if stream, ok := now.movedStream(pod, podContainer(claim.RoleTester)); ok {
		moved = append(moved, stream)
	}
	environment, _, err := now.movedEnvironment(s, pod, claim.RoleTester, 1)
	if err != nil {
		t.Fatal(err)
	}
	return append(moved, environment...)
}

// Each address the runtime hands a role process is compared on its own: a process launched under a
// configuration that differs in that one address alone, whether moved, configured only now or no
// longer configured, is named for exactly that address, held and handed each as namedURL names it
// (TestANamedAddressShowsOnlyItsSchemeHostAndPort holds what that name keeps), and one launched
// under the configuration the runtime has now is named for none, a `$` the kubelet would expand
// included.
func TestEachAddressARoleIsHandedIsComparedAlone(t *testing.T) {
	t.Parallel()
	commas := []string{"nats://user,more:password@192.0.2.9:4222", "nats://user:password,more@192.0.2.10:4222"}
	credentialed := "https://legion:dispatch-password@dispatch.internal.example"
	for name, tc := range map[string]struct {
		launched, now func(*Options)
		want          *movedAddress
	}{
		"nothing moved": {},
		"the worker stream moved": {
			launched: moveStream,
			want:     &movedAddress{connectFlag, movedStreamURL, testOptions().StreamURL},
		},
		"the daemon's API moved": {
			launched: func(o *Options) { o.DaemonURL = movedDaemonURL },
			want:     &movedAddress{"LEGION_DAEMON_URL", movedDaemonURL, testOptions().DaemonURL},
		},
		"NATS moved": {
			launched: func(o *Options) { o.NATSURLs = []string{"nats://192.0.2.9:4222", "nats://192.0.2.10:4222"} },
			want:     &movedAddress{"ENVOY_NATS_URL", "nats://192.0.2.9:4222,nats://192.0.2.10:4222", "nats://192.0.2.250:4222"},
		},
		"Envoy moved": {
			launched: func(o *Options) { o.EnvoyURL = "http://192.0.2.9:9020" },
			want:     &movedAddress{"ENVOY_URL", "http://192.0.2.9:9020", testOptions().EnvoyURL},
		},
		"Dispatch moved": {
			launched: func(o *Options) { o.DispatchURL = "https://dispatch-old.internal.example" },
			want:     &movedAddress{"DISPATCH_URL", "https://dispatch-old.internal.example", testDispatchURL},
		},
		"the secrets broker moved": {
			launched: func(o *Options) { o.AgentSecrets.URL = "https://secrets-old.internal.example" },
			want:     &movedAddress{"AGENT_SECRETS_URL", "https://secrets-old.internal.example", testBrokerURL},
		},
		"Dispatch configured only now": {
			launched: func(o *Options) { o.DispatchURL, o.Dispatch = "", DispatchCredential{} },
			want:     &movedAddress{"DISPATCH_URL", "(unset)", testDispatchURL},
		},
		// Dispatch needs the broker, which needs the agent-secrets block: a daemon without the
		// block configures no Dispatch, so both sides leave it out and the broker's address is the
		// one compared.
		"the secrets broker no longer configured": {
			launched: func(o *Options) { o.DispatchURL, o.Dispatch = "", DispatchCredential{} },
			now:      func(o *Options) { o.AgentSecrets, o.DispatchURL, o.Dispatch = nil, "", DispatchCredential{} },
			want:     &movedAddress{"AGENT_SECRETS_URL", testBrokerURL, "(unset)"},
		},
		"a path change is stale though both names are the same": {
			launched: func(o *Options) { o.EnvoyURL = "http://192.0.2.9:9020/tenant/old" },
			now:      func(o *Options) { o.EnvoyURL = "http://192.0.2.9:9020/tenant/new" },
			want:     &movedAddress{"ENVOY_URL", "http://192.0.2.9:9020", "http://192.0.2.9:9020"},
		},
		"a moved address is named, never quoted": {
			now:  func(o *Options) { o.DispatchURL = credentialed },
			want: &movedAddress{"DISPATCH_URL", testDispatchURL, namedURL(credentialed)},
		},
		"a moved NATS list is named entry by entry, never split on its commas": {
			launched: func(o *Options) { o.NATSURLs = commas },
			want:     &movedAddress{"ENVOY_NATS_URL", namedNATSURLs(commas), "nats://192.0.2.250:4222"},
		},
		"an address the kubelet would expand, unmoved": {
			launched: func(o *Options) { o.EnvoyURL = "http://192.0.2.250:9020/$(HOME)" },
			now:      func(o *Options) { o.EnvoyURL = "http://192.0.2.250:9020/$(HOME)" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			moved := movedSince(t, addressRuntime(t, tc.launched), addressRuntime(t, tc.now))
			var want []movedAddress
			if tc.want != nil {
				want = []movedAddress{*tc.want}
			}
			if !slices.Equal(moved, want) {
				t.Fatalf("moved addresses %+v, want %+v", moved, want)
			}
		})
	}
}

// A name is all an observation's detail and the address record ever carry of an address: its
// scheme, host and port, its scheme and `[a URL with credentials]` when it carries userinfo or an
// "@" past its host (where a credential holding a "/", "?" or "#" written as the user lands, its
// head read as the host), `(unset)` for none, and `xxxxx` whole when it yields no scheme and host.
// Userinfo, path, query and fragment never enter it, a raw comma in the userinfo and a password
// holding an "@" (with a host after it or none) included, and a NATS list is named entry by entry.
func TestANamedAddressShowsOnlyItsSchemeHostAndPort(t *testing.T) {
	t.Parallel()
	const withCredentials = "://" + redact.URLWithCredentials
	for address, want := range map[string]string{
		"":                      "(unset)",
		"nats://192.0.2.9:4222": "nats://192.0.2.9:4222",
		"nats://legion:nats-password" + "@192.0.2.9:4222":                 "nats" + withCredentials,
		"nats://nats-token@192.0.2.10:4222":                               "nats" + withCredentials,
		"nats://user,more:password,more" + "@192.0.2.11:4222":             "nats" + withCredentials,
		"http://user:p" + "@ssword@192.0.2.9:9020":                        "http" + withCredentials,
		"http://user:p" + "@ssword":                                       "http" + withCredentials,
		"nats://192.0.2.9:4222?token=nats-old-token":                      "nats://192.0.2.9:4222",
		"nats://192.0.2.9:4222/tenant%2Fnats-old-credential":              "nats://192.0.2.9:4222",
		"nats://192.0.2.9:4222/route@blue":                                "nats" + withCredentials,
		"nats://madeUpHead0123?madeUpTail0123@192.0.2.9:4222":             "nats" + withCredentials,
		"nats://madeUpHead0123#madeUpTail0123@192.0.2.9:4222":             "nats" + withCredentials,
		"http://192.0.2.9:9020?access_token=envoy-old-token":              "http://192.0.2.9:9020",
		"http://192.0.2.9:9020#access_token=envoy-old-token":              "http://192.0.2.9:9020",
		"http://192.0.2.9:9020/tenant/old":                                "http://192.0.2.9:9020",
		"http://user,more:password,more" + "@192.0.2.9:9020":              "http" + withCredentials,
		"https://legion:dispatch-password" + "@dispatch.internal.example": "https" + withCredentials,
		"192.0.2.9:4222": "xxxxx",
	} {
		if got := namedURL(address); got != want {
			t.Errorf("namedURL(%q) = %q, want %q", address, got, want)
		}
	}
	list := []string{"nats://user,more:password" + "@192.0.2.9:4222", "nats://192.0.2.10:4222?token=nats-query"}
	if got, want := namedNATSURLs(list), "nats"+withCredentials+",nats://192.0.2.10:4222"; got != want {
		t.Errorf("namedNATSURLs(%q) = %q, want %q", list, got, want)
	}
	if got := namedNATSURLs(nil); got != "(unset)" {
		t.Errorf("namedNATSURLs(nil) = %q, want (unset)", got)
	}
}

// An observation's detail names each moved address as `<variable> <held>, now <handed>`, one after
// another (docs/kubernetes/a-pod-whose-address-moved.md, "A pod whose address moved").
func TestAMovedAddressIsDescribedAsItHoldsThenWhatItIsHandedNow(t *testing.T) {
	t.Parallel()
	moved := []movedAddress{{connectFlag, "tcp://192.0.2.5:13371", "tcp://192.0.2.7:13371"}, {"ENVOY_URL", "(unset)", "https://envoy.internal.example"}}
	want := "--connect tcp://192.0.2.5:13371, now tcp://192.0.2.7:13371; ENVOY_URL (unset), now https://envoy.internal.example"
	if got := describeMoved(moved); got != want {
		t.Fatalf("describeMoved = %q, want %q", got, want)
	}
}

// The Apps a pod holds a bundle of are the Apps its roles act as, each named once, a role of the
// deployment's acting as the App its setting names (appauth.AppRoleFor). A role that neither
// Legion, the deployment nor the issue's plan defines is an error, never a pod read as holding
// fewer Apps than its roles act as.
func TestAPodsAppsAreItsRolesAppsAndARoleNobodyDefinesIsAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		roles    []claim.Role
		deployed appauth.DeploymentApps
		want     []appauth.AppRole
	}{
		{"an issue pod", claim.Roles, nil, []appauth.AppRole{appauth.Review, appauth.Implement}},
		{"the controller's pod", []claim.Role{claim.RoleController}, nil, []appauth.AppRole{appauth.Review}},
		{"a pod of a review role and a deployment role set to implement", []claim.Role{claim.RoleArchitect, "checker"},
			appauth.DeploymentApps{"checker": appauth.Implement}, []appauth.AppRole{appauth.Review, appauth.Implement}},
	} {
		if apps, err := podAppRoles(tc.deployed, tc.roles); err != nil || !slices.Equal(apps, tc.want) {
			t.Errorf("%s: podAppRoles = %v, %v; want %v", tc.name, apps, err, tc.want)
		}
	}
	apps, err := podAppRoles(nil, []claim.Role{claim.RoleArchitect, "checker"})
	if !errors.Is(err, appauth.ErrRoleNotDefined) || apps != nil {
		t.Errorf("podAppRoles of a pod holding checker, which nothing defines = %v, %v; want no Apps and an error that is appauth.ErrRoleNotDefined", apps, err)
	}
}

// A record that cannot be read proves nothing about the generation's addresses: it is an error, which
// evaluate reads as stale, rather than a generation with nothing moved.
func TestAnUnreadableAddressRecordIsAnError(t *testing.T) {
	t.Parallel()
	r := addressRuntime(t, nil)
	s := &sandbox{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{addressesAnnotation(claim.RoleTester): "{not json"}}}
	if moved, _, err := r.movedEnvironment(s, &corev1.Pod{}, claim.RoleTester, 1); err == nil || !strings.Contains(err.Error(), "is unreadable") {
		t.Fatalf("movedEnvironment = %+v, %v; want the record's unreadability", moved, err)
	}
}

// The record is a cluster object anyone who can read the Sandbox reads, so it holds no address's
// credentials: no userinfo, path, query or fragment, only each address's scheme, host and port and a
// digest of its whole value.
func TestTheAddressRecordHoldsNoCredential(t *testing.T) {
	t.Parallel()
	r := addressRuntime(t, func(o *Options) {
		o.DaemonURL = "http://legion:daemon-password@192.0.2.5:13370"
		o.NATSURLs = []string{"nats://legion:nats-password@192.0.2.9:4222/tenant%2Fnats-path", "nats://192.0.2.10:4222?token=nats-query"}
		o.EnvoyURL = "http://envoy-user@192.0.2.6:9020/envoy-path#envoy-fragment"
		o.DispatchURL = "https://legion:dispatch-password@dispatch.internal.example"
		o.AgentSecrets.URL = "https://secrets.internal.example/?token=broker-query"
	})
	record, err := r.recordFor(claim.RoleTester, 7, r.enrollsIn(nil, claim.RoleTester), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"daemon-password", "nats-password", "nats-path", "nats-query", "envoy-user", "envoy-path", "envoy-fragment",
		"dispatch-password", "broker-query", "tenant", "token=",
	} {
		if strings.Contains(record, secret) {
			t.Errorf("the record %s holds %q", record, secret)
		}
	}
	for _, want := range []string{
		`"generation":7`, "http://" + redact.URLWithCredentials, "nats://" + redact.URLWithCredentials + ",nats://192.0.2.10:4222",
		addressDigest(r.envoyURL),
	} {
		if !strings.Contains(record, want) {
			t.Errorf("the record %s lacks %q", record, want)
		}
	}
}
