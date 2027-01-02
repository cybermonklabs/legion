//go:build e2e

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
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
)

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
	UseTokenCommands                  bool
}

const upgradeRoundGraceMinutes = 1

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
		"gates":                       map[string]any{"design": "off"},
		"github_apps": map[string]any{
			"implement": map[string]any{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]any{"app_id": "2", "private_key": "review-test-key"},
		},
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
			"resources":          map[string]any{"issue": kindSmallResources},
			"pod":                pod,
			"agent_secrets":      f.Broker.agentSecrets(),
		}},
	}
	if f.UseTokenCommands {
		file["github_apps"] = map[string]any{
			"implement": map[string]any{"app_id": "1", "token_command": upgradeGitHubTokenCommand("implement")},
			"review":    map[string]any{"app_id": "2", "token_command": upgradeGitHubTokenCommand("review")},
		}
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
