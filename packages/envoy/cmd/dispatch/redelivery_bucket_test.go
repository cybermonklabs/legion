package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestTheWebhookSweepOpensItsBucketAndNeverMakesIt(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, url string, skipProvision bool) *dispatchProcess {
		t.Helper()
		github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "[]")
		}))
		t.Cleanup(github.Close)
		env := githubAppEnv(t, github.URL)
		env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "100ms"
		p := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{NATSURL: url, SkipProvision: skipProvision, Env: env})
		p.waitHealthy(t)
		return p
	}

	t.Run("a pass writes its cursor to the bucket that provisioning made", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		p := start(t, url, false)
		p.awaitLoggedLine(t, logLine("webhook redelivery sweep"))
		conn, js := streamCheckBus(t, url)
		state, err := redeliver.OpenState(t.Context(), conn, js)
		if err != nil {
			t.Fatalf("open the redelivery bucket: %v", err)
		}
		if _, err := state.Get("cursor"); err != nil {
			t.Fatalf("read the cursor of the first pass: %v\n%s", err, p.Output)
		}
	})

	t.Run("without the bucket the passes fail, the server serves and nothing makes the bucket", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
		_, js := streamCheckBus(t, url)
		writes := testnats.WatchStreamWrites(t, url)
		p := start(t, url, true)
		failed := logLine("webhook redelivery sweep failed").holding("error", envoybustest.WebhookRedeliveryBucket)
		testwait.Until(t, "two passes of the sweep to fail naming their bucket", func() (string, bool) {
			return p.Output.String(), len(p.linesMatching(failed)) >= 2
		})
		if status, health := p.health(t); status != http.StatusOK || !health.OK {
			t.Errorf("/healthz = %d %+v, want 200 with ok true", status, health)
		}
		p.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
		p.Terminate(t)
		p.WaitExit(t, "the sweep without its bucket")
		stream := "KV_" + envoybustest.WebhookRedeliveryBucket
		if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Errorf("%s after the failed passes: %v, want no such stream", stream, err)
		}
		if got := writes.Take(t); len(got) != 0 {
			t.Errorf("the server asked NATS to write streams: %v", got)
		}
	})
}
