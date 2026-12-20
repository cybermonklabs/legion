package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMergeStateOldBucketGrantKeepsExistingWebhooksServing(t *testing.T) {
	t.Parallel()
	// Everything the previous listener used remains granted, but none of the new
	// bucket's calls are available. A later release grants these without restarting.
	denied := []string{
		"$JS.API.STREAM.INFO.KV_envoy_merge_state", "$JS.API.STREAM.CREATE.KV_envoy_merge_state",
		"$JS.API.STREAM.UPDATE.KV_envoy_merge_state", "$JS.API.DIRECT.GET.KV_envoy_merge_state.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_merge_state", "$KV.envoy_merge_state.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_merge_state.>", "$JS.API.CONSUMER.DELETE.KV_envoy_merge_state.>",
		"$JS.FC.KV_envoy_merge_state.>", "$JS.API.STREAM.PURGE.KV_envoy_merge_state",
	}
	config := func(deny []string) string {
		quoted := make([]string, len(deny))
		for i, s := range deny {
			quoted[i] = fmt.Sprintf("%q", s)
		}
		return `jetstream {}
authorization { users = [{user: "old", password: "old", permissions: {publish: {allow: [">"], deny: [` + strings.Join(quoted, ",") + `]}, subscribe: [">"]}}] }`
	}
	server, uri := testnats.StartConfig(t, config(denied), []string{"-js"}, false)
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword("old", "old")
	uri = parsed.String()
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "old-merge-grant", "ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+webhookTestSecret, "ENVOY_VERDICT_APP_ID=123")
	listener.waitHealthy(t)
	body := []byte(`{"action":"created","repository":{"full_name":"acme/widgets"},"issue":{"number":7},"comment":{"body":"hello"},"sender":{"login":"someone","type":"User"}}`)
	addr := fmt.Sprintf("127.0.0.1:%d", listener.port)
	first := postWebhook(t, t.Context(), addr, "/webhook/github", githubHeaders(webhookTestSecret, "before-merge-grant", body), body)
	if first.status != http.StatusOK {
		t.Fatalf("old grant removed an existing webhook: status=%d body=%s", first.status, first.body)
	}
	if err := server.Reload(t, config(nil)); err != nil {
		t.Fatal(err)
	}
	listener.WaitForOutput(t, "listener merge state ready")
	second := postWebhook(t, t.Context(), addr, "/webhook/github", githubHeaders(webhookTestSecret, "after-merge-grant", body), body)
	if second.status != http.StatusOK {
		t.Fatalf("grant reload interrupted the webhook: status=%d body=%s", second.status, second.body)
	}
}
