package boot_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// The accounts the listed services of these rows run as, of each kind.
const (
	natsDaemonAccount  = "system:serviceaccount:example-ns:example-daemon"
	natsMeasureAccount = "example-measure@example-project.iam.gserviceaccount.com"
)

// TestEveryListedNATSServiceNeedsItsKindsAudience holds the boot to what
// natscallout.RequireAudiences held the broker to before the audiences moved into the providers:
// every service the NATS auth service answers needs its own kind's NATS audience, a service of
// each kind, an edge listener of each kind, both audiences together, and a broker that lists no
// service at all.
//
// It drives boot.Open with the listed services, so the check this slice moved into the boot (the
// loop over Shared.NATSServices) is what answers: taking that loop out fails these rows, where a
// test calling Settings.Serves by hand would still pass.
func TestEveryListedNATSServiceNeedsItsKindsAudience(t *testing.T) {
	i := newIssuers(t)
	withAudiences := func(k8s, googleAudience string) map[string]string {
		env := everyIssuer(i)
		if k8s != "" {
			env["BROKER_NATS_K8S_AUDIENCE"] = k8s
		}
		if googleAudience != "" {
			env["BROKER_NATS_GOOGLE_AUDIENCE"] = googleAudience
		}
		return env
	}
	daemon := identity.NATSService{Kind: kubernetes.Kind, Name: "daemon/" + natsDaemonAccount}
	measure := identity.NATSService{Kind: google.Kind, Name: "measure/" + natsMeasureAccount}
	edgeK8s := identity.NATSService{Kind: kubernetes.Kind, Name: "edge-listener/edge-a/PRIV=" + natsDaemonAccount}
	edgeGoogle := identity.NATSService{Kind: google.Kind, Name: "edge-listener/edge-g/OTHER=google:" + natsMeasureAccount}

	for _, c := range []struct {
		name     string
		services []identity.NATSService
		k8s      string
		google   string
		// refusal is what the boot must say, or empty where it must boot.
		refusal []string
	}{
		{name: "a Kubernetes service with no cluster audience", services: []identity.NATSService{daemon}, google: "envoy-nats-google",
			refusal: []string{"BROKER_NATS_K8S_AUDIENCE", "BROKER_NATS_SERVICES", daemon.Name}},
		{name: "a Google service with no Google audience", services: []identity.NATSService{measure}, k8s: "envoy-nats",
			refusal: []string{"BROKER_NATS_GOOGLE_AUDIENCE", "BROKER_NATS_SERVICES", measure.Name}},
		{name: "a Kubernetes edge listener with no cluster audience", services: []identity.NATSService{edgeK8s}, google: "envoy-nats-google",
			refusal: []string{"BROKER_NATS_K8S_AUDIENCE", "BROKER_NATS_SERVICES", edgeK8s.Name}},
		{name: "a Google edge listener with no Google audience", services: []identity.NATSService{edgeGoogle}, k8s: "envoy-nats",
			refusal: []string{"BROKER_NATS_GOOGLE_AUDIENCE", "BROKER_NATS_SERVICES", edgeGoogle.Name}},
		{name: "both audiences, every service of both kinds", services: []identity.NATSService{daemon, measure, edgeK8s, edgeGoogle},
			k8s: "envoy-nats", google: "envoy-nats-google"},
		{name: "no service and no audience", services: nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			settings := settingsOf(t, withAudiences(c.k8s, c.google)).WithShared(identity.Shared{NATSServices: c.services})
			reads := &countingKeys{reads: map[string]int{}}
			b, err := boot.Open(context.Background(), settings, reads.keys)
			if len(c.refusal) == 0 {
				if err != nil {
					t.Fatalf("Open = %v, want the boot to take it", err)
				}
				// Each kind of service has a verifier of its own, so the auth service can answer
				// every connection the entries name.
				for _, service := range c.services {
					var served bool
					for _, verifier := range b.Registry.Callers(identity.UseNATS) {
						served = served || verifier.Kind() == service.Kind
					}
					if !served {
						t.Errorf("the boot built no NATS verifier of the kind %s, which %s needs", service.Kind, service.Name)
					}
				}
				return
			}
			if err == nil {
				t.Fatalf("Open took %d service(s) with the audiences %q and %q, want a refusal naming %v", len(c.services), c.k8s, c.google, c.refusal)
			}
			for _, words := range c.refusal {
				if !strings.Contains(err.Error(), words) {
					t.Errorf("Open refused with %q, which does not name %q", err, words)
				}
			}
		})
	}
}
