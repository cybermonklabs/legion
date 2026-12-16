package main

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/topology"
)

// The listener signs each workflow_job it stores with the key ENVOY_CI_SIGNING_KEY holds, so a
// reader listing that key's id verifies the stored message. A listener started without the key
// stores none: it answers each workflow_job 503 and logs the `github ci lane unconfigured` line the
// deployment's alert reads, and the CI stream stays empty, since every reader would refuse an
// unsigned message.
func TestTheListenerSignsEachWorkflowJobWithItsKeyAndStoresNoneWithout(t *testing.T) {
	t.Parallel()
	const secret, delivery = "ci-signing-secret", "72d3162e-cc78-11e3-81ab-4c9367dc0958"
	binary := cmdtest.Build(t, "envoy-listener")
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := contracts.NewCISigner(key)
	keys, err := contracts.ParseCIVerifyKeys(signer.KeyID())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		env  []string
		want int
	}{
		{"with a key", []string{webhook.CISigningKeyEnvVar + "=" + base64.RawURLEncoding.EncodeToString(key.Seed())}, http.StatusOK},
		{"control: no key", nil, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			for _, store := range topology.Declared() {
				if store.Name() == topology.CIEventsStream {
					config := store.Config()
					config.Replicas, config.MaxBytes = 1, 1<<20
					if _, err := js.AddStream(&config); err != nil {
						t.Fatalf("make %s: %v", topology.CIEventsStream, err)
					}
				}
			}
			listener := startListenerProcess(t, binary, uri, "ci-signing",
				append([]string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + secret, "ENVOY_REVIEWER_APP_ID=1"}, row.env...)...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the listener's output:\n%s", listener.Output.String())
				}
			})
			listener.waitHealthy(t)

			body := `{"action":"queued","workflow_job":{"id":1,"run_id":2,"name":"lint","status":"queued"},"repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}}}`
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(body))
			request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-GitHub-Delivery", delivery)
			request.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
			request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			if code, answer := do(t, request); code != row.want {
				t.Fatalf("the workflow_job was answered %d %q, want %d", code, answer, row.want)
			}

			subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
			stored, err := js.GetLastMsg(topology.CIEventsStream, subject)
			if row.want != http.StatusOK {
				if err == nil {
					t.Fatalf("%s holds a message on %s from a listener with no key, want none", topology.CIEventsStream, subject)
				}
				if line := `github ci lane unconfigured delivery="` + delivery + `"`; !strings.Contains(listener.Output.String(), line) {
					t.Fatalf("the listener's output holds no line %q", line)
				}
				return
			}
			if err != nil {
				t.Fatalf("read the stored workflow_job: %v", err)
			}
			verified, err := contracts.VerifyCIMessage(keys, stored.Subject, stored.Header, stored.Data)
			if id := signer.MessageID(stored.Subject, delivery); err != nil || verified.Delivery != delivery || stored.Header.Get(nats.MsgIdHdr) != id {
				t.Fatalf("the stored workflow_job verifies as %+v, %v under id %q; want delivery %s under %s", verified, err, stored.Header.Get(nats.MsgIdHdr), delivery, id)
			}
		})
	}
}
