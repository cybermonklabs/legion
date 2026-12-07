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

func (w *writerRun) judgedFlows(t *testing.T) {
	for _, c := range judgedCases {
		w.run(t, "writer-judged-"+c.name, func(t *testing.T) {
			r, j := w.writerJudgedRig(t, "")
			r.step("request-judged/"+c.name, "real CLI, deterministic model and shared PostgreSQL relay; "+c.name,
				writerSites("request.created", writerInsertSite, "request.granted", writerDecideSite, "request.denied", writerDecideSite), func() { j.driveObserved(t, w.evidence, c, false) })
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
			w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1])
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
		r.step("request-judged/not-applied", "hold real model answer; arrange expired judge hold; ApplyJudgeDecision refuses; LogJudged writes false", nil, func() {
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
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1])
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
		r.step("request-judged/not-pending", "hold Dispatch issue lookup; actual CLI cancel; lookup completes before stillPending", nil, func() {
			code, data := r.cli(j.pod, "request", judgedCases[0].secret, "--reason", "ACME-7123 needs this key", "--json")
			if code != cliExitPending {
				t.Fatalf("judged CLI request exited %d", code)
			}
			a := r.asked(data, "judged-not-pending")
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatal("judge made no issue lookup")
			}
			code, _ = r.cli(j.pod, "cancel", a.ID)
			if code != 0 {
				close(release)
				t.Fatalf("actual CLI cancel exited %d", code)
			}
			close(release)
			if a.Record == nil || j.awaitRunEnd(*a.Record) == "" {
				t.Fatal("cancelled judge run did not finish")
			}
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1])
	})
}

func (w *writerRun) claimJudgedRows(t *testing.T, c *writerCaptureCase) {
	for _, row := range c.Rows {
		if row.Kind != "request.judged" {
			continue
		}
		var d map[string]any
		writerDecode(t, row.Detail, &d)
		site := "requests.Machine.LogJudged"
		// A decision row has an applied boolean but no not_applied. Every fallible decision's
		// LogJudged row explicitly records not_applied, including its unknown form.
		if _, ok := d["applied"].(bool); ok && d["not_applied"] == nil {
			site = writerDecideSite
		}
		for _, want := range w.catalog {
			if want.Kind == row.Kind && want.Site == site && writerVariant(want.Variant, d, row.Actor) {
				c.Claims = append(c.Claims, want)
				w.covered[want] = append(w.covered[want], c.Name)
			}
		}
	}
	// A successful judge decision is applyDecisionAttempt's row (applied true, verdict granted).
	// A landed approval whose COMMIT answer was lost leaves that one row: LogJudged answers
	// JudgedAlreadyApplied and appends nothing, so no LogJudged applied=true row exists to claim.
}
