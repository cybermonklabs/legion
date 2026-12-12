//go:build unix

package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	brokerfixture "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheAdminPortServesAHooksDeliveryPageAsGitHubAnsweredIt(t *testing.T) {
	// The real Cipher rig uses its isolated Postgres database and airlock proxy.
	directory := t.TempDir()
	first, err := filepath.Abs(testcheckout.In(t, "../../internal/intake/sweep/testdata/app-deliveries-1.json"))
	require.NoError(t, err)
	second, err := filepath.Abs(testcheckout.In(t, "../../internal/intake/sweep/testdata/app-deliveries-2.json"))
	require.NoError(t, err)
	const next = `<https://api.github.com/app/hook/deliveries?cursor=v1_12345677&per_page=2>; rel="next"`
	routes := []map[string]any{
		{"method": "GET", "path": "/app/hook/deliveries", "query": "cursor=v1_12345677&per_page=2", "file": second, "status": 202},
		{"method": "GET", "path": "/app/hook/deliveries", "query": "cursor=first-page&per_page=2", "file": first, "headers": map[string][]string{"Link": {next}}},
	}
	encoded, err := json.Marshal(routes)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, "routes.json"), encoded, 0o600))
	hook := proctest.FirstApp.Hook
	hook.Profile = "INTAKE_APP"
	profiles := fmt.Sprintf(`{"kinds":[{"name":"github","hosts":["api.github.com"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"/app"}]}],"profiles":[{"name":%q,"source":"RIG_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"app"}}]}`, hook.Profile)
	const account = "system:serviceaccount:example-ns:example-intake-processor"
	cipher := ciphertest.NewRig(t, ciphertest.WithProfiles(profiles), ciphertest.WithAirlockProxy(directory),
		brokerfixture.WithPersonPod(account, name, "ada@example.com"))
	cipher.Secrets.Put(policytest.Proxied(policytest.TypeSecret("RIG_APP", cipher.Operator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
	require.NoError(t, cipher.Policy.Refresh(t.Context()))
	rig := proctest.NewRig(t)
	// The processor's two broker tokens, each for one of the rig's audiences: the pod token it
	// enrolls with, and the exchange token its Dispatch credential trades.
	podTokenValue := cipher.MintAccountPodToken(t, account, "intake-admin-test-pod", time.Hour)
	podToken := filepath.Join(directory, "pod-token")
	require.NoError(t, os.WriteFile(podToken, []byte(podTokenValue), 0o600))
	exchangeTokenValue := cipher.MintSubjectToken(t, account, "intake-admin-test-pod")
	exchangeToken := filepath.Join(directory, "exchange-token")
	require.NoError(t, os.WriteFile(exchangeToken, []byte(exchangeTokenValue), 0o600))
	hookFile := filepath.Join(directory, "hooks.json")
	encoded, err = json.Marshal(struct {
		Hooks hooks.List `json:"hooks"`
	}{hooks.List{hook}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(hookFile, encoded, 0o600))
	listen := freeAddress(t)
	process, metrics := processorProcess(t, rig.URL, map[string]string{
		cipherclient.BrokerURLVar:        cipher.URL,
		processor.PodTokenFileSetting:    podToken,
		cipherclient.MachineTokenFileVar: exchangeToken,
		hooks.ListSetting:                hookFile,
		"ENVOY_INTAKE_ADMIN_LISTEN":      listen,
	})
	awaitCLIHealth(t, process, metrics, "/readyz", http.StatusOK)
	base := "http://" + listen + "/admin/hooks/"
	get := func(target string) (int, []byte, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
		require.NoError(t, err)
		answer, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer answer.Body.Close()
		body, err := io.ReadAll(answer.Body)
		require.NoError(t, err)
		return answer.StatusCode, body, answer.Header.Get("Link")
	}
	// The live-grant read happens after the keeper installs the airlock transport. Wait on
	// that fact, not a page's success, so a broken page fails its assertion immediately.
	testwait.Until(t, "the processor holds its App grant", func() (string, bool) {
		lines := process.Output.String()
		return lines, strings.Contains(lines, `"kind":"live"`)
	})
	follow := ""
	for i, file := range []string{first, second} {
		query := "cursor=first-page&per_page=2"
		if i == 1 {
			linkURL, err := url.Parse(strings.TrimSuffix(strings.TrimPrefix(follow, "<"), `>; rel="next"`))
			require.NoError(t, err)
			query = linkURL.RawQuery
		}
		calls := len(cipher.GitHubCalls())
		status, body, link := get(base + hook.ID + "/deliveries?" + query)
		want, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, []int{200, 202}[i], status)
		require.Equal(t, string(want), string(body), "the admin changed a byte, including repository_id")
		require.Len(t, cipher.GitHubCalls(), calls+1, "one admin request made more than one upstream call")
		if i == 0 {
			require.Equal(t, next, link)
			follow = link
		} else {
			require.Empty(t, link)
		}
	}
	before := len(cipher.GitHubCalls())
	status, _, _ := get(base + proctest.SecondApp.Hook.ID + "/deliveries?per_page=2")
	require.Equal(t, http.StatusNotFound, status)
	require.Len(t, cipher.GitHubCalls(), before, "an unlisted hook reached GitHub")
	for _, call := range cipher.GitHubCalls() {
		if call.Path == "/app/hook/deliveries" {
			require.Equal(t, "123456", call.AppID)
		}
	}
	// A credential of the processor's own cannot fetch the same page around Cipher.
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM([]byte(cipher.GitHubCA())))
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	for _, cred := range []struct {
		name  string
		token string
	}{
		{"pod token", podTokenValue},
		{"exchange token", exchangeTokenValue},
	} {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, cipher.GitHubURL()+"/app/hook/deliveries?cursor=first-page&per_page=2", nil)
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+cred.token)
		answer, err := (&http.Client{Transport: transport}).Do(request)
		require.NoError(t, err)
		require.NoError(t, answer.Body.Close())
		require.Equal(t, http.StatusUnauthorized, answer.StatusCode, "the processor's own %s reached GitHub around Cipher", cred.name)
	}
}
