//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

func (w *writerRun) writerJudgedRig(t *testing.T, dispatchURL string) (*writerRig, *judgedRig) {
	r := w.rig(t)
	parsed, err := url.Parse(r.dbURL)
	if err != nil {
		t.Fatal("parse scenario database endpoint")
	}
	relay := pgrelay.Start(t, parsed.Host)
	dbURL, err := relay.URL(r.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	w.substitute(relay.Addr(), "@postgres-relay")
	model := startJudgedModel(t)
	if dispatchURL == "" {
		dispatchURL = startPlainService(t, proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer).URL()
	}
	metadata := startPlainService(t, proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	r.boot("BROKER_DATABASE_URL="+dbURL, "BROKER_MEMORY_SECRETS_FILE="+judgedSecretsFile(t),
		"BROKER_JUDGE_MODEL_URL="+model.URL(), "BROKER_JUDGE_MODEL="+testJudgeModel, "BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience,
		"BROKER_JUDGE_DISPATCH_URL="+dispatchURL, "BROKER_JUDGE_DISPATCH_TOKEN_FILE="+judgeTokenFile(t), "GCE_METADATA_HOST="+metadata.Addr())
	by := r.login(writerService, writerLoginAccount, "")
	pod := r.cliPod(by, "writer-judged-pod")
	return r, &judgedRig{in: w.in, broker: r.broker, base: r.front.URL, pod: pod, relay: relay, model: model, dbURL: r.dbURL, psqlURL: libpqURL(t, r.dbURL), observer: r.db}
}

// writerJudgedSites places each row of a judged step: request.created, request.granted,
// request.denied and request.cancelled by kind, and each request.judged row by its detail. A
// decision's row (applyDecisionAttempt) has an applied boolean and no not_applied; every fallible
// decision's LogJudged row records not_applied, its unknown form included.
func writerJudgedSites() writerSiteOf {
	sites := writerSites("request.created", writerInsertSite, "request.granted", writerDecideSite, "request.denied", writerDecideSite,
		"request.cancelled", "requests.endPendingRequests via requests.Machine.Cancel")
	return func(row writerCapturedRow, d map[string]any) string {
		if row.Kind != "request.judged" {
			return sites(row, d)
		}
		if _, ok := d["applied"].(bool); ok && d["not_applied"] == nil {
			return writerDecideSite
		}
		return "requests.Machine.LogJudged"
	}
}

func (w *writerRun) judgedFlows(t *testing.T) {
	for _, c := range judgedCases {
		w.run(t, "writer-judged-"+c.name, func(t *testing.T) {
			r, j := w.writerJudgedRig(t, "")
			// The rig's fatalf fails the request's check, so a capture's step ends at its release's
			// own refusal of the CLI's request (driveObserved).
			r.step("request-judged/"+c.name, "real CLI, deterministic model and shared PostgreSQL relay; "+c.name,
				writerJudgedSites(), func() { j.driveObserved(t, w.evidence, c, r.fatalf, false) })
			// Register identities from the actual request and its actual grant. This is an
			// observation, not an INSERT or a replacement producer.
			var id, recordID string
			var grant *string
			if err := r.db.QueryRow(context.Background(), `select r.id::text,r.record_id,(select g.id::text from grants g where g.request_id=r.id) from requests r where r.enrollment_id=$1 order by r.created_at desc limit 1`, j.pod.enrollmentID).Scan(&id, &recordID, &grant); err != nil {
				t.Fatal(err)
			}
			w.substitute(id, "@request:judged-"+c.name)
			w.substitute(recordID, "@record:judged-"+c.name)
			if grant != nil {
				w.substitute(*grant, "@grant:judged-"+c.name)
			}
		})
	}
	// Force a known pre-COMMIT refusal after a real model grant. This specifically exercises
	// LogJudged's boolean false, not applyDecisionAttempt's denial row.
	w.run(t, "writer-judged-not-applied", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		c := judgedCases[2]
		j.model.mu.Lock()
		j.model.gates[c.secret] = make(chan struct{})
		j.model.mu.Unlock()
		r.step("request-judged/not-applied", "hold real model answer; arrange expired judge hold; ApplyJudgeDecision refuses; LogJudged writes false", writerJudgedSites(), func() {
			a := r.askCLI(j.pod, "judged-not-applied", c.secret)
			select {
			case <-j.model.asked[c.secret]:
			case <-time.After(60 * time.Second):
				t.Fatal("model was not called")
			}
			r.sql(`update requests set judge_until=now()-interval '1 second' where id=$1`, a.ID)
			j.model.release(c.secret)
			if a.Record == nil || j.awaitRunEnd(*a.Record) == "" {
				t.Fatal("judge run did not finish")
			}
		})
	})
	// Hold the actual issue lookup before stillPending. Cancellation after the model call
	// starts would exercise not_applied instead, and would not prove not_pending.
	w.run(t, "writer-judged-not-pending", func(t *testing.T) {
		arrived, release := make(chan struct{}, 1), make(chan struct{})
		stand := proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{})
		dispatch := startPlainService(t, func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
			select {
			case arrived <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return true
			}
			return stand.Answer(w, r, seen)
		})
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		r, j := w.writerJudgedRig(t, dispatch.URL())
		r.step("request-judged/not-pending", "hold Dispatch issue lookup; actual CLI cancel; lookup completes before stillPending", writerJudgedSites(), func() {
			code, data := r.cli(j.pod, "request", judgedCases[0].secret, "--reason", "ACME-7123 needs this key", "--json")
			r.exited("judged CLI request", code, cliExitPending)
			a := r.asked(data, "judged-not-pending")
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatal("judge made no issue lookup")
			}
			code, _ = r.cli(j.pod, "cancel", a.ID)
			close(release)
			r.exited("actual CLI cancel", code, 0)
			if a.Record == nil || j.awaitRunEnd(*a.Record) == "" {
				t.Fatal("cancelled judge run did not finish")
			}
		})
	})
}
