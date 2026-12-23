package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_BROKER_URL":          TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_PROXY_URL":    TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_CA_FILE":      TestMergeBotBrokerSettings,
	"DISPATCH_TEST_BROKER_IAM_URL": TestMergeBotBrokerSettings,
})

func TestMergeBotBrokerSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.crt")
	if err := os.WriteFile(empty, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const brokerURL, proxyURL, iamURL = "https://secrets.internal.example", "http://secrets.internal.example:3128", "http://127.0.0.1:4242"
	for _, row := range []struct {
		name              string
		url, proxy, file  string
		iam               string
		hooks             bool
		want              brokertokens.Config
		refusal, withheld string
		problems          []string
	}{
		{name: "unset"},
		{name: "all three", url: brokerURL + "/", proxy: proxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca}},
		{name: "the broker alone", url: brokerURL,
			problems: []string{"DISPATCH_BROKER_CA_FILE: required", "DISPATCH_BROKER_PROXY_URL: required"}},
		{name: "the certificate alone", file: ca,
			problems: []string{"DISPATCH_BROKER_PROXY_URL: required", "DISPATCH_BROKER_URL: required"}},
		{name: "a broker URL with a password", url: "https://user:hunter2-broker@secrets.internal.example", proxy: proxyURL, file: ca,
			refusal: "DISPATCH_BROKER_URL", withheld: "hunter2-broker"},
		{name: "a proxy URL that is no http(s) URL", url: brokerURL, proxy: "socks5://secrets.internal.example:1080", file: ca,
			refusal: "DISPATCH_BROKER_PROXY_URL"},
		{name: "a plain-http broker on the network", url: "http://secrets.example", proxy: proxyURL, file: ca,
			refusal: "DISPATCH_BROKER_URL must be an https URL, or http on a loopback host"},
		{name: "a plain-http broker on loopback", url: "http://127.0.0.1:8443", proxy: proxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: "http://127.0.0.1:8443", ProxyURL: proxyURL, CAFile: ca}},
		{name: "a broker URL with a path", url: "https://secrets.example/v1", proxy: proxyURL, file: ca,
			refusal: "expected an absolute http(s) URL with no path"},
		{name: "a broker URL with a trailing slash", url: brokerURL + "/", proxy: proxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca}},
		{name: "a certificate file with no certificate", url: brokerURL, proxy: proxyURL, file: empty,
			refusal: "DISPATCH_BROKER_CA_FILE holds no PEM certificate"},
		{name: "a certificate file that is not there", url: brokerURL, proxy: proxyURL, file: filepath.Join(dir, "missing.crt"),
			refusal: "DISPATCH_BROKER_CA_FILE cannot be read", withheld: "missing.crt"},
		{name: "a stand-in IAM under the test hooks", url: brokerURL, proxy: proxyURL, file: ca, iam: iamURL, hooks: true,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, IAMCredentialsURL: iamURL}},
		{name: "a stand-in IAM without the test hooks", url: brokerURL, proxy: proxyURL, file: ca, iam: iamURL,
			refusal: "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_BROKER_IAM_URL"},
		{name: "a stand-in IAM beside no broker", iam: iamURL, hooks: true,
			refusal: "DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{}
			for name, value := range map[string]string{"DISPATCH_BROKER_URL": row.url, "DISPATCH_BROKER_PROXY_URL": row.proxy, "DISPATCH_BROKER_CA_FILE": row.file, "DISPATCH_TEST_BROKER_IAM_URL": row.iam} {
				if value != "" {
					env[name] = value
				}
			}
			if row.hooks {
				env["DISPATCH_TEST_HOOKS"] = "1"
			}
			if row.problems != nil {
				_, _, problems := collectConfig(bootEnvironment(env), nil)
				r1CheckExpected(t, problems, row.problems)
				r1CheckBoot(t, signInEnvironment(env), problems)
				return
			}
			boot, err := resolveBootConfig(bootEnvironment(env))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig = %v; want the refusal %q", err, row.refusal)
				}
				if row.withheld != "" && strings.Contains(err.Error(), row.withheld) {
					t.Fatalf("the refusal prints the value: %v", err)
				}
				return
			}
			if err != nil || boot.MergeBotBroker != row.want {
				t.Fatalf("MergeBotBroker = %+v, %v; want %+v", boot.MergeBotBroker, err, row.want)
			}
		})
	}
}

func TestBrokerIAMURLRecordsHooksAndBrokerSelectors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, row := range []struct {
		name, hooks, broker string
		refused             bool
	}{
		{name: "refused hooks", hooks: "yes", refused: true},
		{name: "refused broker", hooks: "1", broker: "http://remote.example"},
		{name: "accepted selectors", hooks: "1", broker: "https://secrets.example"},
		{name: "missing broker", hooks: "1", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, problems := collectConfigJudged(bootEnvironment(map[string]string{
				"DISPATCH_TEST_BROKER_IAM_URL": "http://127.0.0.1:4242",
				"DISPATCH_TEST_HOOKS":          row.hooks,
				"DISPATCH_BROKER_URL":          row.broker,
			}), nil)
			refused := false
			for _, problem := range problems.found {
				if problem.Name == "DISPATCH_TEST_BROKER_IAM_URL" {
					refused = true
				}
			}
			if refused != row.refused {
				t.Fatalf("IAM override refused = %t; want %t: %v", refused, row.refused, problems.found)
			}
		})
	}
}

func TestDevSignInFenceRunsBeforeSignInRequirements(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, flag := range []string{"1", "yes"} {
		t.Run(flag, func(t *testing.T) {
			_, _, problems := collectConfigJudged(devSignInEnvironment(map[string]string{
				"DISPATCH_DEV_SIGNIN":    flag,
				"DISPATCH_SIGNIN_ISSUER": "https://issuer.example",
			}), nil)
			found := false
			for _, problem := range problems.found {
				if problem.Class == "required" && strings.HasPrefix(problem.Name, "DISPATCH_SIGNIN_") {
					t.Fatalf("a refused or open sign-in issuer enabled %s", problem.Name)
				}
				if (flag == "1" && problem.Name == "DISPATCH_SIGNIN_ISSUER" && problem.Class == "conflict") ||
					(flag == "yes" && problem.Name == "DISPATCH_DEV_SIGNIN" && problem.Class == "invalid") {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing independent dev sign-in refusal: %v", problems.found)
			}
		})
	}
}

func TestGitHubReaderConstructorWaitsForAcceptedInputs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, row := range []struct {
		name, broker string
		tokenRefused bool
	}{
		{name: "outside dev fence", broker: "https://remote.example"},
		{name: "inside dev fence", broker: "http://127.0.0.1:1", tokenRefused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const tokenSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
			env := devSignInEnvironment(map[string]string{
				"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ",
				"DISPATCH_GITHUB_READ_REPOSITORY":     "example/widgets",
				"DISPATCH_GITHUB_READ_BROKER_SERVICE": "example-results",
				"DISPATCH_AGENT_SECRETS_URL":          row.broker,
				"DISPATCH_GITHUB_API_BASE":            "http://127.0.0.1:2",
				tokenSetting:                          filepath.Join(t.TempDir(), "missing-token"),
			})
			var problems settingProblems
			boot := collectBootConfig(env, &problems)
			if boot.ResultsGitHubTokenSource != nil {
				t.Fatal("collection installed the GitHub reader")
			}
			for _, check := range problems.judgments.checks {
				if check.name == tokenSetting && check.err != nil {
					t.Fatalf("collection read the projected token: %v", check.err)
				}
			}
			problems.settle()
			problems.construct(&boot)
			tokenRefused := false
			for _, problem := range problems.found {
				if problem.Name == tokenSetting {
					tokenRefused = true
				}
			}
			if tokenRefused != row.tokenRefused {
				t.Fatalf("projected token refused = %t; want %t: %v", tokenRefused, row.tokenRefused, problems.found)
			}
		})
	}
}

func mergeBotBrokerEnvironment(t *testing.T) map[string]string {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"DISPATCH_BROKER_URL": "https://secrets.internal.example", "DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128", "DISPATCH_BROKER_CA_FILE": ca,
	}
}

func testAuthorityPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
