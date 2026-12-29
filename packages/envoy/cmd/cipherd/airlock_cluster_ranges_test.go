package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const clusterServiceHost = "34.118.224.1"

func TestMainRefusesToStartInAClusterWithoutItsRanges(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, row := range []struct {
		name, host, ranges string
		want               []string
	}{
		{"the setting missing", clusterServiceHost, "",
			[]string{"BROKER_AIRLOCK_CLUSTER_RANGES is required", "KUBERNETES_SERVICE_HOST"}},
		{"an element that is no prefix", clusterServiceHost, "34.118.224.0/20, not-a-range",
			[]string{"BROKER_AIRLOCK_CLUSTER_RANGES", "element 2 is not a CIDR prefix"}},
		{"an empty element", clusterServiceHost, "34.118.224.0/20,,198.51.100.0/24",
			[]string{"BROKER_AIRLOCK_CLUSTER_RANGES", "element 2 is empty"}},
		{"a KUBERNETES_SERVICE_HOST that is not an address", "kubernetes.default.svc", "34.118.224.0/20",
			[]string{"BROKER_AIRLOCK_CLUSTER_RANGES", "KUBERNETES_SERVICE_HOST is not an IP address"}},
		{"a range that does not hold KUBERNETES_SERVICE_HOST", clusterServiceHost, "198.51.100.0/24",
			[]string{"BROKER_AIRLOCK_CLUSTER_RANGES", "KUBERNETES_SERVICE_HOST " + clusterServiceHost + " is inside no range"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := runRefusedBroker(t, binary, append(airlockEnv(t),
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				"BROKER_PROFILES_FILE="+profilesFile(t, deelKindFile),
				"KUBERNETES_SERVICE_HOST="+row.host,
				"BROKER_AIRLOCK_CLUSTER_RANGES="+row.ranges,
			)...)
			for _, want := range row.want {
				if !strings.Contains(out, want) {
					t.Fatalf("broker refused, but its output does not say %q: %s", want, out)
				}
			}
			if strings.Contains(out, "not-a-range") {
				t.Fatalf("the refusal quotes an element that is no CIDR prefix: %s", out)
			}
		})
	}
}

func TestMainInAClusterStartsWithItsRangesAndItsProxyRefusesThem(t *testing.T) {
	t.Parallel()
	const (
		podAudience  = "example-broker-pod"
		service      = "example-service"
		loginAccount = "system:serviceaccount:example-system:example-service-login"
		podAccount   = "system:serviceaccount:example:example-worker"
		secretName   = "AIRLOCK_TOKEN"
		boundKind    = "airlock"
		boundHost    = "bound.airlock.test"
		boundAddress = "192.0.2.1"
		insideRange  = "198.51.100.7"
	)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, memorySecretsFile, `{"secrets": [
		{"name": "`+testSecretsPrefix+`airlock-token",
		 "tags": {"owner": "`+service+`", "tier": "agent", "`+policy.TagProxy+`": "`+boundKind+`"}, "value": "the-real-airlock-token"}
	]}`)
	airlock := airlockEnv(t)
	certFile := envSetting(t, airlock, "BROKER_AIRLOCK_CA_CERT_FILE")
	binary, giveUp := brokerGivingUpInCluster(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(airlock,
		giveUp,
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+podAudience,
		"BROKER_SERVICE_LOGINS="+service+"="+loginAccount,
		"BROKER_SERVICES="+service+"="+podAccount,
		"BROKER_PROFILES_FILE="+profilesFile(t,
			`{"kinds": [{"name": "`+boundKind+`", "hosts": ["`+boundHost+`"], "headers": ["authorization"], "ways": ["swap"]}], "profiles": []}`),
		"BROKER_AIRLOCK_TEST_RESOLVE="+boundHost+"="+boundAddress,
		"KUBERNETES_SERVICE_HOST="+clusterServiceHost,
		"BROKER_AIRLOCK_CLUSTER_RANGES=34.118.224.0/20, 198.51.100.0/24",
	)})
	requireHealthy(t, broker.Addr)
	proxyAddr := airlockProxyAddr(t, broker)

	api := podBroker{t: t, base: "http://" + broker.Addr, issuer: issuer, key: podKey, audience: podAudience}
	launcher := api.logIn(service, loginAccount)
	p := api.enroll(launcher, "airlock-pod", podAccount, "")
	granted := api.ask(p, secretName)
	if granted.GrantID == nil {
		t.Fatalf("the pod's request for %s = %+v, want a grant at once", secretName, granted)
	}
	password, _ := airlockOf(api, p, *granted.GrantID)
	if password == "" {
		t.Fatal("the release carries no proxy password")
	}

	_, status, body := connectThrough(t, proxyAddr, password, net.JoinHostPort(insideRange, "443"))
	if status != http.StatusForbidden || !strings.Contains(body, "inside BROKER_AIRLOCK_CLUSTER_RANGES, the broker cluster's own addresses") {
		t.Fatalf("CONNECT %s through the broker's proxy = %d %q; want 403 naming BROKER_AIRLOCK_CLUSTER_RANGES", insideRange, status, body)
	}

	anchor := x509.NewCertPool()
	certificate, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	if !anchor.AppendCertsFromPEM(certificate) {
		t.Fatalf("the airlock authority's certificate did not parse: %s", certFile)
	}
	tunnel, status, body := connectThrough(t, proxyAddr, password, net.JoinHostPort(boundHost, "443"))
	if status != http.StatusOK {
		t.Fatalf("control: CONNECT %s, the bound host, through the broker's proxy = %d %q; want 200", boundHost, status, body)
	}
	decrypted := tls.Client(tunnel, &tls.Config{ServerName: boundHost, RootCAs: anchor, MinVersion: tls.VersionTLS12})
	if err := decrypted.Handshake(); err != nil {
		t.Fatalf("control: the TLS handshake for %s inside its CONNECT, trusting the airlock's authority alone: %v; want it to complete, as the proxy's own takeover of a bound host does", boundHost, err)
	}
}

func TestMainOutsideAClusterStartsWithoutTheRanges(t *testing.T) {
	t.Parallel()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker := startBroker(t, brokerOptions{Env: append(airlockEnv(t),
		"BROKER_DATABASE_URL="+storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecretsFile,
		"BROKER_PROFILES_FILE="+profilesFile(t, deelKindFile),
		"KUBERNETES_SERVICE_HOST=",
		"BROKER_AIRLOCK_CLUSTER_RANGES=",
	)})
	requireHealthy(t, broker.Addr)
}

func envSetting(t *testing.T, env []string, key string) string {
	t.Helper()
	for _, setting := range env {
		if value, ok := strings.CutPrefix(setting, key+"="); ok {
			return value
		}
	}
	t.Fatalf("the environment sets no %s: %v", key, env)
	return ""
}

func connectThrough(t *testing.T, proxyAddr, password, target string) (net.Conn, int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatalf("dial the broker's proxy port: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	credential := base64.StdEncoding.EncodeToString([]byte("agent:" + password))
	if _, err := conn.Write([]byte("CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\nProxy-Authorization: Basic " + credential + "\r\n\r\n")); err != nil {
		t.Fatalf("write the CONNECT: %v", err)
	}
	reader := bufio.NewReader(conn)
	answer, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("CONNECT %s: no answer within 10s; the proxy is dialling it rather than refusing it", target)
		}
		t.Fatalf("read the answer to CONNECT %s: %v", target, err)
	}
	if answer.StatusCode == http.StatusOK {
		return readerConn{Conn: conn, reader: reader}, answer.StatusCode, ""
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the refusal of CONNECT %s: %v", target, err)
	}
	conn.Close()
	return nil, answer.StatusCode, string(body)
}

type readerConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c readerConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
