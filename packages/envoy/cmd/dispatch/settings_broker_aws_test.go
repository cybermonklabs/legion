package main

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

const dispatchAWSTokenSetting = "DISPATCH_BROKER_AWS_TOKEN_FILE"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	dispatchAWSTokenSetting: TestDispatchAWSRoleUsesAirlock,
})

// Not parallel: it overrides the Google metadata host so a wrong identity source stays local.
func TestDispatchAWSRoleUsesAirlock(t *testing.T) {
	const (
		role     = "arn:aws:iam::123456789012:role/workloads/dispatch"
		unlisted = "arn:aws:iam::123456789012:role/other/dispatch"
		profile  = "GITHUB_MERGE_BOT_STAGE"
		host     = "api.github.test"
		repo     = "example/project"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	rig := accountsessiontest.NewAWSRoleRig(t, role)
	rig.GitHub(host)
	proxyURL, proxyRoot := rig.TLSProxy()
	tunnelRoot, err := os.ReadFile(rig.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	metadata := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))
	dir := t.TempDir()
	awsFile := filepath.Join(dir, "sts.jwt")
	bundle := filepath.Join(dir, "combined.pem")
	if err := os.WriteFile(bundle, append(tunnelRoot, proxyRoot...), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{
		"DISPATCH_BROKER_URL":       rig.BrokerURL,
		"DISPATCH_BROKER_PROXY_URL": proxyURL,
		"DISPATCH_BROKER_CA_FILE":   bundle,
		dispatchAWSTokenSetting:     " " + awsFile + "\t",
	}
	if _, err := resolveBootConfig(bootEnvironment(map[string]string{dispatchAWSTokenSetting: awsFile})); err == nil || !strings.Contains(err.Error(), dispatchAWSTokenSetting) {
		t.Fatalf("an AWS token file without the Airlock settings returned %v", err)
	}
	open := func() *brokertokens.Client {
		t.Helper()
		boot, err := resolveBootConfig(bootEnvironment(settings))
		if err != nil {
			t.Fatal(err)
		}
		return brokerOf(t, boot)
	}
	client := open()
	probe := func(client *brokertokens.Client) error {
		return client.Probe(ctx, "https://"+host, []string{repo}, []string{profile})[profile]
	}
	if err := probe(client); err == nil || !brokertokens.Unanswered(err) || !strings.Contains(err.Error(), dispatchAWSTokenSetting) || strings.Contains(err.Error(), awsFile) {
		t.Fatalf("before the first token rotation, want a retryable file read failure that names its setting, got %v", err)
	}
	rotate := func(token string) {
		t.Helper()
		staged := filepath.Join(dir, "next.jwt")
		if err := os.WriteFile(staged, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(staged, awsFile); err != nil {
			t.Fatal(err)
		}
	}
	for _, blank := range []string{"", " \t"} {
		rotate(blank)
		if err := probe(client); err == nil || !brokertokens.Unanswered(err) || !strings.Contains(err.Error(), dispatchAWSTokenSetting) || strings.Contains(err.Error(), awsFile) {
			t.Fatalf("before the first token, an empty or whitespace-only file should be retryable without exposing its path, got %v", err)
		}
	}
	rejected := rig.AWSRoleToken(unlisted)
	rotate(rejected)
	if err := probe(client); err == nil || brokertokens.Unanswered(err) || !strings.Contains(err.Error(), "the AWS role is not listed") || strings.Contains(err.Error(), rejected) {
		t.Fatal("an unlisted role should receive a definitive refusal without exposing its token")
	}
	if rig.Trades() != 0 || len(rig.Requests()) != 0 || len(rig.Tunnels()) != 0 {
		t.Fatal("an unlisted role traded a credential, requested a grant or reached the proxy")
	}
	rotate(rig.AWSRoleToken(role))
	if err := probe(client); err != nil {
		t.Fatal(err)
	}
	requests, tunnels, reads := rig.Requests(), rig.Tunnels(), rig.Reads()
	if rig.Trades() != 1 || len(requests) != 1 || requests[0].Service != "dispatch-writer" || len(requests[0].Profiles) != 1 || requests[0].Profiles[0] != profile {
		t.Fatalf("wanted one exchange and a grant for %s requested by dispatch-writer, got %d trades and %+v", profile, rig.Trades(), requests)
	}
	if len(tunnels) != 1 || tunnels[0] != (accountsessiontest.Tunnel{Host: host, Profile: profile}) || len(reads) != 1 || reads[0] != (accountsessiontest.Read{Repo: repo, Profile: profile}) {
		t.Fatalf("wanted one authenticated HTTPS proxy tunnel and repository read, got %+v and %+v", tunnels, reads)
	}
	for _, row := range []struct {
		name       string
		roots      []byte
		newTunnels int
	}{
		{name: "proxy root omitted", roots: tunnelRoot, newTunnels: 0},
		{name: "tunnel root omitted", roots: proxyRoot, newTunnels: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(dir, "one-root.pem")
			if err := os.WriteFile(path, row.roots, 0o600); err != nil {
				t.Fatal(err)
			}
			settings["DISPATCH_BROKER_CA_FILE"] = path
			before := len(rig.Tunnels())
			err := probe(open())
			var untrusted x509.UnknownAuthorityError
			if !errors.As(err, &untrusted) {
				t.Fatalf("expected a certificate verification failure, got %v", err)
			}
			if got := len(rig.Tunnels()) - before; got != row.newTunnels || len(rig.Reads()) != 1 {
				t.Fatalf("opened %d new tunnels, want %d, with no further GitHub reads", got, row.newTunnels)
			}
		})
	}
}
