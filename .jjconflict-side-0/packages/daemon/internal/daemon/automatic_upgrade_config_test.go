package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// The automatic-upgrade live proof (scripts/e2e/automatic-upgrade-kind.sh, whose driver is
// automatic_upgrade_live_test.go, built with -tags e2e) boots the whole daemon twice on the
// legion.yaml written here, through the loader `legion start` runs (config.Load): once on the
// worker image the run starts from and once on the image it upgrades to. The writer is untagged
// so `go test` holds each file the proof writes to the loader's current contract on every run.

// upgradeFile is what one boot of the automatic-upgrade proof configures: the project, the
// addresses the run's own services answer on, the cluster and the worker image of the boot, the
// ConfigMap holding the pods' model route, the run's own git server with the CA bundle git
// trusts for it alone, and the run's secrets broker (kindBroker). Every path is absolute.
type upgradeFile struct {
	Dir                               string
	Project                           string
	StateDir, DSN                     string
	Bind, AdvertiseHost               string
	Port, WorkerStreamPort            int
	DaemonURL, EnvoyURL, DispatchURL  string
	NatsURLs                          []string
	EnvoyTokenFile, OperatorTokenFile string
	Instructions                      string
	Image, Kubeconfig, Context        string
	RouteConfigMap                    string
	GitBaseURL, GitCAFile             string
	Broker                            kindBroker
}

// The proof's clocks: a pod quiet for a minute is released, a released worker whose phase is open
// is brought back two minutes after its release, and an update round reads the pod's workspace a
// minute after it opens. Each is the shortest the loader takes, so the run waits out minutes,
// not the production ten, sixty and thirty.
const (
	upgradeIdleMinutes       = 1
	upgradeBackstopMinutes   = 2
	upgradeRoundGraceMinutes = 1
)

// writeUpgradeConfig writes f's legion.yaml under f.Dir and answers its path. The project's
// controller is the operator's (`controller: operator`), and the proof starts none: no controller
// runs at any point of the run.
func writeUpgradeConfig(t testing.TB, f upgradeFile) string {
	t.Helper()
	pod := f.Broker.trustedBy(kindRoutePod("upgrade-route", f.RouteConfigMap))
	file := map[string]any{
		"project":                     f.Project,
		"port":                        f.Port,
		"bind":                        f.Bind,
		"advertise_host":              f.AdvertiseHost,
		"worker_stream_port":          f.WorkerStreamPort,
		"postgres_dsn":                f.DSN,
		"state_dir":                   f.StateDir,
		"daemon_url":                  f.DaemonURL,
		"operator_token_file":         f.OperatorTokenFile,
		"envoy_url":                   f.EnvoyURL,
		"envoy_token_file":            f.EnvoyTokenFile,
		"dispatch_url":                f.DispatchURL,
		"dispatch_token_broker":       true,
		"nats_urls":                   f.NatsURLs,
		"controller":                  string(config.ControllerLaunchOperator),
		"instructions":                f.Instructions,
		"admission_cap":               10,
		"worker_boot_timeout_seconds": 600,
		"worker_wakes_per_minute":     0,
		"pod_update_grace_minutes":    upgradeRoundGraceMinutes,
		"projects":                    map[string]any{f.Project: map[string]any{}},
		// The workflow's two Apps, as every workflow file names them; the driver stands in for
		// their tokens (overrides.workflowTokens), so neither key signs anything, and the run's
		// git server asks no credential.
		"github_apps": map[string]any{
			"implement": map[string]any{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]any{"app_id": "2", "private_key": "review-test-key"},
		},
		// The run's own https git server on the kind network, whose CA git trusts for that base
		// alone: every clone, fetch and push of the run reaches it in place of GitHub.
		"git_base_url": f.GitBaseURL,
		"git_ca_file":  f.GitCAFile,
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace":          roleProfileNamespace,
			"image":              f.Image,
			"storage_class":      "standard",
			"kubeconfig":         f.Kubeconfig,
			"context":            f.Context,
			"session_store":      "postgres",
			"session_dsn_secret": "SESSION_DSN",
			// controller: operator launches no controller pod, so the file sizes the issue pods alone.
			"resources":     map[string]any{"issue": kindSmallResources},
			"pod":           pod,
			"agent_secrets": f.Broker.agentSecrets(),
			"idle_release":  map[string]int{"idle_minutes": upgradeIdleMinutes, "backstop_minutes": upgradeBackstopMinutes},
		}},
	}
	body, err := yaml.Marshal(file)
	if err != nil {
		t.Fatalf("encode the proof's legion.yaml: %v", err)
	}
	path := filepath.Join(f.Dir, "legion.yaml")
	if err := os.WriteFile(path, append([]byte("# Written by packages/daemon/internal/daemon/automatic_upgrade_config_test.go.\n"), body...), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// The file each boot of the automatic-upgrade proof writes passes the loader `legion start` runs:
// the boot's worker image, the operator's controller, the rebuilt roles, the proof's release
// and round clocks, and the git server with its CA bundle.
func TestTheAutomaticUpgradeProofsFilesLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	caPEM, _ := upgradeCertificates(t, net.IPv4(172, 18, 0, 9))
	ca := write("origin-ca.pem", string(caPEM))
	envoyToken, operatorToken := write("envoy-token", "envoy\n"), write("operator-token", "operator\n")
	brokerToken, instructions := write("broker-token", "broker\n"), write("instructions.md", "The proof's instructions.\n")
	kubeconfig := write("kubeconfig", "apiVersion: v1\nkind: Config\n")
	for _, image := range []string{
		"ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
		"docker.io/library/legion-e2e-upgrade@sha256:" + strings.Repeat("b", 64),
	} {
		boot := t.TempDir()
		f := upgradeFile{
			Dir: boot, Project: "UPGRADE", StateDir: filepath.Join(boot, "state"), DSN: "postgres://legion@127.0.0.1:5432/legion",
			Bind: "0.0.0.0", AdvertiseHost: "172.18.0.9", Port: 18080, WorkerStreamPort: 18081, DaemonURL: "http://172.18.0.9:18080",
			EnvoyURL: "http://172.18.0.9:18082", DispatchURL: "http://172.18.0.9:18083", NatsURLs: []string{"nats://172.18.0.9:4222"},
			EnvoyTokenFile: envoyToken, OperatorTokenFile: operatorToken, Instructions: instructions,
			Image: image, Kubeconfig: kubeconfig, Context: "kind-upgrade",
			RouteConfigMap: "automatic-upgrade-route", GitBaseURL: "https://172.18.0.9:18443/git", GitCAFile: ca,
			Broker: kindBroker{URL: "https://172.18.0.2:30443", TokenFile: brokerToken},
		}
		cfg := loadRoleProfileConfig(t, writeUpgradeConfig(t, f))
		k := cfg.Runtime.Kubernetes
		switch {
		case k == nil:
			t.Fatalf("the file of image %s loads no Kubernetes runtime", image)
		case !cfg.DispatchTokenBroker || k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience != kindBrokerExchangeAudience:
			t.Errorf("the file of image %s is not on the broker: dispatch_token_broker %t, agent_secrets %+v", image, cfg.DispatchTokenBroker, k.AgentSecrets)
		case k.Image != image:
			t.Errorf("the file of image %s loads the image %s", image, k.Image)
		case k.IdleRelease.IdleMinutes != upgradeIdleMinutes || k.IdleRelease.BackstopMinutes != upgradeBackstopMinutes:
			t.Errorf("the file of image %s loads the idle release %+v, want %d and %d minutes", image, k.IdleRelease, upgradeIdleMinutes, upgradeBackstopMinutes)
		}
		if cfg.PodUpdateGrace != upgradeRoundGraceMinutes*time.Minute {
			t.Errorf("the file of image %s loads a round grace of %s, want %d minutes", image, cfg.PodUpdateGrace, upgradeRoundGraceMinutes)
		}
		if cfg.ControllerLaunch != config.ControllerLaunchOperator {
			t.Errorf("the file of image %s loads the controller launch %q, want the operator's", image, cfg.ControllerLaunch)
		}
	}
}

// upgradeCertificates is a CA of the run's own, in PEM, and a server certificate it signs for ip
// alone: the run's git server serves the second, and git_ca_file names a file of the first, so
// git trusts that server at the base URL the daemon names and nothing else on its word.
func upgradeCertificates(t testing.TB, ip net.IP) ([]byte, tls.Certificate) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "automatic upgrade proof CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: ip.String()}, IPAddresses: []net.IP{ip},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
}
