package sandbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	testDispatchURL = "https://dispatch.internal.example"
	testBrokerURL   = "https://secrets.internal.example"
)

func (r *Runtime) recordFor(role claim.Role, generation uint64, enrolled, dispatchToken bool) (string, error) {
	return r.launchRecord(role, generation, enrolled, dispatchToken, runtime.RebuiltRoleProfile)
}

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
		"the native NATS servers moved": {
			launched: func(o *Options) { o.NativeNATSURLs = []string{"wss://192.0.2.9:443", "wss://192.0.2.10:443"} },
			now:      func(o *Options) { o.NativeNATSURLs = []string{"wss://192.0.2.11:443", "wss://192.0.2.12:443"} },
			want:     &movedAddress{"ENVOY_NATIVE_NATS_URL", "wss://192.0.2.9:443,wss://192.0.2.10:443", "wss://192.0.2.11:443,wss://192.0.2.12:443"},
		},
		"the native NATS servers configured only now": {
			now:  func(o *Options) { o.NativeNATSURLs = []string{"wss://192.0.2.9:443"} },
			want: &movedAddress{"ENVOY_NATIVE_NATS_URL", "(unset)", "wss://192.0.2.9:443"},
		},
		"the native NATS servers no longer configured": {
			launched: func(o *Options) { o.NativeNATSURLs = []string{"wss://192.0.2.9:443"} },
			want:     &movedAddress{"ENVOY_NATIVE_NATS_URL", "wss://192.0.2.9:443", "(unset)"},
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

func TestAPodRecordedBeforeTheNativeNATSServersIsStaleOnlyOnceTheyAreConfigured(t *testing.T) {
	t.Parallel()
	const native = "ENVOY_NATIVE_NATS_URL"
	for name, tc := range map[string]struct {
		now  func(*Options)
		want []movedAddress
	}{
		"configured": {
			now:  func(o *Options) { o.NativeNATSURLs = []string{"wss://192.0.2.9:443"} },
			want: []movedAddress{{native, "(unrecorded)", "wss://192.0.2.9:443"}},
		},
		"not configured": {},
	} {
		t.Run(name, func(t *testing.T) {
			launched := addressRuntime(t, nil)
			pod := &corev1.Pod{Spec: podOf(t, launched, workerSpec(t))}
			written, err := launched.recordFor(claim.RoleTester, 1, launched.enrollsIn(&pod.Spec, claim.RoleTester), false)
			if err != nil {
				t.Fatal(err)
			}
			var record addressRecord
			if err := json.Unmarshal([]byte(written), &record); err != nil {
				t.Fatal(err)
			}
			record.Addresses = slices.DeleteFunc(record.Addresses, func(a recordedAddress) bool { return a.Variable == native })
			earlier, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			s := &sandbox{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{addressesAnnotation(claim.RoleTester): string(earlier)}}}
			moved, _, err := addressRuntime(t, tc.now).movedEnvironment(s, pod, claim.RoleTester, 1)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(moved, tc.want) {
				t.Fatalf("moved addresses %+v, want %+v", moved, tc.want)
			}
		})
	}
}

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

func TestAMovedAddressIsDescribedAsItHoldsThenWhatItIsHandedNow(t *testing.T) {
	t.Parallel()
	moved := []movedAddress{{connectFlag, "tcp://192.0.2.5:13371", "tcp://192.0.2.7:13371"}, {"ENVOY_URL", "(unset)", "https://envoy.internal.example"}}
	want := "--connect tcp://192.0.2.5:13371, now tcp://192.0.2.7:13371; ENVOY_URL (unset), now https://envoy.internal.example"
	if got := describeMoved(moved); got != want {
		t.Fatalf("describeMoved = %q, want %q", got, want)
	}
}

func TestAnUnreadableAddressRecordIsAnError(t *testing.T) {
	t.Parallel()
	r := addressRuntime(t, nil)
	s := &sandbox{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{addressesAnnotation(claim.RoleTester): "{not json"}}}
	if moved, _, err := r.movedEnvironment(s, &corev1.Pod{}, claim.RoleTester, 1); err == nil || !strings.Contains(err.Error(), "is unreadable") {
		t.Fatalf("movedEnvironment = %+v, %v; want the record's unreadability", moved, err)
	}
}

func TestTheAddressRecordHoldsNoCredential(t *testing.T) {
	t.Parallel()
	r := addressRuntime(t, func(o *Options) {
		o.DaemonURL = "http://legion:daemon-password@192.0.2.5:13370"
		o.NATSURLs = []string{"nats://legion:nats-password@192.0.2.9:4222/tenant%2Fnats-path", "nats://192.0.2.10:4222?token=nats-query"}
		o.NativeNATSURLs = []string{"wss://legion:native-password" + "@192.0.2.9:443/native-path"}
		o.EnvoyURL = "http://envoy-user@192.0.2.6:9020/envoy-path#envoy-fragment"
		o.DispatchURL = "https://legion:dispatch-password@dispatch.internal.example"
		o.AgentSecrets.URL = "https://secrets.internal.example/?token=broker-query"
	})
	record, err := r.recordFor(claim.RoleTester, 7, r.enrollsIn(nil, claim.RoleTester), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"daemon-password", "nats-password", "nats-path", "nats-query", "native-password", "native-path", "envoy-user", "envoy-path", "envoy-fragment",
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
