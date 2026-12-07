//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// The sites of a request.judged row the writer flows claim beside applyDecisionAttempt's: a row
// logJudged writes for a verdict cipher-judge posted (CommitVerdict, LogJudged's one caller in the
// broker now, writes through the same logJudged), and one the decision's own transaction writes
// when it takes no posted grant or refusal.
const (
	writerLogJudgedSite  = "requests.Machine.LogJudged"
	writerCommitSite     = "requests.Machine.CommitVerdict via logJudged"
	writerHandOverSite   = "requests.Machine.handOverPosted"
	writerCancelledSite  = "requests.endPendingRequests via requests.Machine.Cancel"
	writerJudgedPerson   = "WRITER_JUDGED_PERSON"
	writerJudgedMismatch = "WRITER_JUDGED_MISMATCH"
	writerJudgedScope    = "WRITER_JUDGED_SCOPE"
	writerJudgedLifetime = "WRITER_JUDGED_LIFETIME"
)

// writerBoundKeys are the keys of a request past cipher-judge's model-call bound: one more than its
// 8 calls at once, so it hands the request over at once (cmd/cipher-judge/README.md, "serve").
var writerBoundKeys = []string{
	"WRITER_BOUND_A", "WRITER_BOUND_B", "WRITER_BOUND_C", "WRITER_BOUND_D", "WRITER_BOUND_E",
	"WRITER_BOUND_F", "WRITER_BOUND_G", "WRITER_BOUND_H", "WRITER_BOUND_I",
}

// writerJudgedSecrets is judgedSecrets and the writer's own judge keys: one the model leaves to its
// person, one it grants with a reason that names another issue first, one whose scope moves while
// its call is held, one whose judge tag drops below its lifetime while its call is held, and the
// keys of the bound.
func writerJudgedSecrets() []memory.Secret {
	secrets := judgedSecrets()
	for _, name := range append([]string{writerJudgedPerson, writerJudgedMismatch, writerJudgedScope, writerJudgedLifetime}, writerBoundKeys...) {
		secrets = append(secrets, policytest.Judged(policytest.Secret(name, judgedOwner, policy.TierHuman, "writer-judged-value"), 900, judgedGuidance))
	}
	return secrets
}

// writerJudgedRig is a writer rig whose broker, behind a PostgreSQL relay, holds the judged keys
// for cipher-judge serve, which runs beside it as the caller judge, and the pod of writerAccount
// that asks for them; the operator's entry maps that account to judgedProject. dispatchURL is the
// Dispatch the judge reads, judgedDispatch's when "".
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
	answers := judgedAnswers()
	answers[writerJudgedPerson], answers[writerJudgedMismatch] = answerPerson, answerOtherIssue
	answers[writerJudgedScope], answers[writerJudgedLifetime] = answerGrant, answerGrant
	model := startJudgedModel(t, answers)
	if dispatchURL == "" {
		dispatchURL = startPlainService(t, judgedDispatch().Answer).URL()
	}
	secrets := writerJudgedSecrets()
	r.secrets = writeJudgedSecrets(t, secrets)
	r.boot(append(judgedProjectEnv(writerAccount), "BROKER_DATABASE_URL="+dbURL, "BROKER_MEMORY_SECRETS_FILE="+r.secrets,
		"BROKER_API_ACCOUNTS=dispatch="+apiAccount+" judge="+judgeAccount)...)
	judge, prompt := startAuditJudge(t, r.front.URL, accountToken(t, r.issuer, r.key, judgeAccount), model.URL(), dispatchURL, judgeKeysOf(secrets))
	by := r.login(writerService, writerLoginAccount, "")
	pod := r.cliPod(by, "writer-judged-pod")
	return r, &judgedRig{in: w.in, broker: r.broker, judge: judge, prompt: prompt, base: r.front.URL, pod: pod, relay: relay, model: model, dbURL: r.dbURL, psqlURL: libpqURL(t, r.dbURL), observer: r.db}
}

// askJudged has j's pod ask for names through the real CLI, with a reason naming judgedIssue and,
// where target, the target judgedTarget, and answers the pending request the judge holds.
func (r *writerRig) askJudged(j *judgedRig, label string, target bool, names ...string) writerAsk {
	r.t.Helper()
	args := append(append([]string{"request"}, names...), "--reason", judgedReason(strings.Join(names, " ")), "--json")
	if target {
		args = append(args, "--target", judgedTarget)
	}
	code, data := r.cli(j.pod, args...)
	if code != cliExitPending {
		r.t.Fatalf("judged CLI request %s exited %d (output withheld); want %d, pending", label, code, cliExitPending)
	}
	a := r.asked(data, label)
	if a.Record == nil {
		r.t.Fatalf("judged request %s names no record", label)
	}
	return a
}

// ended waits for cipher-judge's run for a to end, and fails r.t unless it ended as end
// (judgedRunEnds).
func (r *writerRig) ended(j *judgedRig, a writerAsk, end string) {
	r.t.Helper()
	if got := j.awaitRunEnd(*a.Record); got != end {
		r.t.Fatalf("cipher-judge's run for request %s ended %q; want %q", a.ID, got, end)
	}
}

// heldCall gates secret's model call, asks for it, and once cipher-judge has asked the model runs
// between before it lets the call answer.
func (r *writerRig) heldCall(j *judgedRig, label, secret string, between func()) writerAsk {
	r.t.Helper()
	j.model.gate(secret)
	a := r.askJudged(j, label, true, secret)
	select {
	case <-j.model.asked[secret]:
	case <-time.After(60 * time.Second):
		r.t.Fatalf("cipher-judge never asked the model about %s", secret)
	}
	between()
	j.model.release(secret)
	return a
}

// judgedSites are the sites of the rows a judged request's step claims through writerRun.step: its
// creation, its decision and, for a request cancelled while the judge holds it, its end.
func judgedSites() map[string]string {
	return writerSites("request.created", writerInsertSite, "request.granted", writerDecideSite, "request.denied", writerDecideSite,
		"request.cancelled", writerCancelledSite)
}

func (w *writerRun) judgedFlows(t *testing.T) {
	for _, c := range judgedCases {
		w.run(t, "writer-judged-"+c.name, func(t *testing.T) {
			r, j := w.writerJudgedRig(t, "")
			r.step("request-judged/"+c.name, "real CLI, cipher-judge serve posting its verdict, deterministic model and shared PostgreSQL relay; "+c.name,
				judgedSites(), func() { j.driveObserved(t, w.evidence, c, false) })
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
			w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerCommitSite)
		})
	}
	// The model leaves the key to its person: the posted verdict hands the request over with the
	// call's verdict person.
	w.run(t, "writer-judged-person", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		r.step("request-judged/person", "real CLI; the model answers person; cipher-judge posts the hand-over", judgedSites(), func() {
			r.ended(j, r.askJudged(j, "judged-person", true, writerJudgedPerson), "wrote")
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerCommitSite)
	})
	// A request of more keys than cipher-judge's model-call bound: it posts the hand-over at once,
	// its one check the bound, with no model call.
	w.run(t, "writer-judged-bound", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		r.step("request-judged/bound", "real CLI request of nine judge keys; cipher-judge posts the hand-over at its keys bound", judgedSites(), func() {
			r.ended(j, r.askJudged(j, "judged-bound", false, writerBoundKeys...), "wrote")
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerCommitSite)
	})
	// The model grants with a reason whose first issue is another than the request's: cipherd
	// takes no grant, 409 VERDICT_ISSUE_MISMATCH, and the decision's transaction hands it over.
	w.run(t, "writer-judged-issue-mismatch", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		r.step("request-judged/issue-mismatch", "real CLI; the model's grant names another issue first; cipherd hands the request over", judgedSites(), func() {
			r.ended(j, r.askJudged(j, "judged-issue-mismatch", true, writerJudgedMismatch), "issue-mismatch")
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerHandOverSite)
	})
	// The key's guidance moves while its model call is held: the grant cipher-judge posts names
	// the policy revision it read, not the committed one, so cipherd takes no decision, 409
	// SCOPE_CHANGED, and the decision's transaction hands the request to its person.
	w.run(t, "writer-judged-scope-changed", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		r.step("request-judged/scope-changed", "hold the real model call; reread a changed guidance; cipherd refuses the posted grant's scope", judgedSites(), func() {
			a := r.heldCall(j, "judged-scope-changed", writerJudgedScope, func() {
				r.retag(strings.ToLower(strings.ReplaceAll(writerJudgedScope, "_", "-")), policy.TagGuidance, "grant the audit scenario's requests, read again")
			})
			r.ended(j, a, "scope-changed")
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerHandOverSite)
	})
	// The key's judge tag drops below the request's lifetime while its model call is held: cipherd
	// cannot make the posted grant (record.MayJudge), so the verdict's row hands the request over
	// with applied false and why not.
	w.run(t, "writer-judged-not-applied", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, "")
		r.step("request-judged/not-applied", "hold the real model call; reread a judge tag below the lifetime; cipherd cannot make the posted grant", judgedSites(), func() {
			a := r.heldCall(j, "judged-not-applied", writerJudgedLifetime, func() {
				r.retag(strings.ToLower(strings.ReplaceAll(writerJudgedLifetime, "_", "-")), policy.TagJudge, "60")
			})
			r.ended(j, a, "wrote")
		})
		w.claimJudgedRows(t, &w.corpus.Cases[len(w.corpus.Cases)-1], writerCommitSite)
	})
	// A pending request the judge holds ends while cipher-judge reads its issue: the actual CLI
	// cancel ends it (endPendingRequests), and the judge, which reads the record again before the
	// model, posts nothing.
	w.run(t, "writer-judged-cancelled", func(t *testing.T) {
		arrived, release := make(chan struct{}, 1), make(chan struct{})
		stand := judgedDispatch()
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
		r.step("request-cancelled/judged", "hold cipher-judge's Dispatch issue read; actual CLI cancel; the judge posts nothing", judgedSites(), func() {
			a := r.askJudged(j, "judged-cancelled", true, judgedCases[0].secret)
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatal("cipher-judge made no issue read")
			}
			code, _ := r.cli(j.pod, "cancel", a.ID)
			close(release)
			if code != 0 {
				t.Fatalf("actual CLI cancel exited %d", code)
			}
			r.ended(j, a, "left-hold")
			if n := r.count(`select count(*) from audit where request_id=$1 and kind='request.judged'`, a.ID); n != 0 {
				t.Fatalf("the cancelled request has %d request.judged rows; want none, the judge having posted nothing", n)
			}
		})
	})
}

// claimJudgedRows claims each request.judged row of c by the producer that wrote it. A row whose
// applied is a boolean and that says nothing of why it was not applied is the decision's own
// (applyDecisionAttempt): every other row of a fallible decision records not_applied, its
// unknown form included. A row with not_applied in a flow whose decision's transaction handed the
// request over (handOverSite handOverPosted) is that transaction's. Every other row is logJudged's,
// which writes LogJudged's rows and, for a verdict cipher-judge posted, CommitVerdict's: a posted
// verdict is the only way the broker writes it now, so such a row is claimed for both sites.
func (w *writerRun) claimJudgedRows(t *testing.T, c *writerCaptureCase, handOverSite string) {
	for _, row := range c.Rows {
		if row.Kind != "request.judged" {
			continue
		}
		var d map[string]any
		writerDecode(t, row.Detail, &d)
		_, decided := d["applied"].(bool)
		_, why := d["not_applied"]
		switch {
		case decided && !why:
			w.claim(c, row.Kind, writerDecideSite, row.Actor, d)
		case why && handOverSite == writerHandOverSite:
			w.claim(c, row.Kind, writerHandOverSite, row.Actor, d)
		default:
			w.claim(c, row.Kind, writerLogJudgedSite, row.Actor, d)
			w.claim(c, row.Kind, writerCommitSite, row.Actor, d)
		}
	}
	// A landed approval whose COMMIT answer was lost leaves that one row: logJudged answers
	// JudgedAlreadyApplied and appends nothing, so no logJudged applied=true row exists to claim.
}
