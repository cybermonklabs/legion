//go:build multiprocess

package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/judge/judgeconfig"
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

// writerJudge is how the tested release's model judge runs, as the release's own boot line says
// (judgeOf): cipher-judge beside the broker, posting its verdicts as the caller judge, or the
// broker's own judge, which such a release's broker runs in its process on the judge's settings.
type writerJudge int

const (
	// writerJudgeUnread is a run that has read no release's judge line yet.
	writerJudgeUnread writerJudge = iota
	writerJudgeCaller
	writerJudgeInBroker
)

// judgeOf reads how r's release runs its model judge from the one line its boot writes of it, with
// no judge configured: a broker of the caller judge says BROKER_API_ACCOUNTS names none, and one
// that judges in its own process says none of the judge's own settings, its model's URL among
// them, is set. A line that names neither or both fails r.t: no judge is guessed. A head run must
// read the caller judge, since cipher-judge beside the broker is what it exercises.
func (w *writerRun) judgeOf(r *writerRig) writerJudge {
	r.t.Helper()
	line := r.broker.AwaitRecord(r.t, "model judge", nil)
	detail, _ := line["detail"].(string)
	caller, inBroker := strings.Contains(detail, "BROKER_API_ACCOUNTS"), strings.Contains(detail, judgeconfig.ModelURLSetting)
	judge := writerJudgeUnread
	switch {
	case line["state"] == "off" && caller && !inBroker:
		judge = writerJudgeCaller
	case line["state"] == "off" && inBroker && !caller:
		judge = writerJudgeInBroker
	default:
		r.t.Fatalf("the tested broker's model judge line names neither the caller judge nor the judge's own settings: %v", line)
	}
	if !w.capture && judge != writerJudgeCaller {
		r.t.Fatalf("the head's broker must run cipher-judge as the caller judge, and its model judge line reads %v", line)
	}
	return judge
}

// writerJudgedRig is a writer rig whose broker, behind a PostgreSQL relay, holds the judged keys,
// and the pod of writerAccount that asks for them; the operator's entry maps that account to
// judgedProject. The judge runs as the release runs it (judgeOf): cipher-judge serve beside the
// broker as the caller judge, or the broker's own judge on the same settings in the broker's
// process. dispatch is the Dispatch the judge reads, judgedDispatch's when nil, which the
// spec-read seed refuses every spec read of (specReadRefused).
func (w *writerRun) writerJudgedRig(t *testing.T, dispatch proxyrulestest.Answer) (*writerRig, *judgedRig) {
	r := w.rig(t)
	w.judge = w.judgeOf(r)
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
	if dispatch == nil {
		dispatch = judgedDispatch().Answer
	}
	if w.seed == writerSpecReadRefusedSeed {
		dispatch = w.specReadRefused(dispatch)
	}
	dispatchURL := startPlainService(t, dispatch).URL()
	secrets := writerJudgedSecrets()
	r.secrets = writeJudgedSecrets(t, secrets)
	env := append(judgedProjectEnv(writerAccount), "BROKER_DATABASE_URL="+dbURL, "BROKER_MEMORY_SECRETS_FILE="+r.secrets)
	judge := auditJudge(t, model.URL(), dispatchURL, judgeKeysOf(secrets))
	j := &judgedRig{in: w.in, base: r.front.URL, relay: relay, model: model, dbURL: r.dbURL, psqlURL: libpqURL(t, r.dbURL), observer: r.db, noTarget: !w.releaseForms(t).Target}
	if w.judge == writerJudgeInBroker {
		r.boot(append(env, judge.modelEnv(t)...)...)
		r.broker.AwaitRecord(t, "model judge", map[string]any{"state": "on"})
	} else {
		r.boot(append(env, "BROKER_API_ACCOUNTS=dispatch="+apiAccount+" judge="+judgeAccount)...)
		r.broker.AwaitRecord(t, "model judge", map[string]any{"state": "remote"})
		judge.broker, judge.brokerToken = r.front.URL, accountToken(t, r.issuer, r.key, judgeAccount)
		j.judge, j.prompt = startJudge(t, judge)
	}
	j.broker = r.broker
	by := r.login(writerService, writerLoginAccount, "")
	j.pod = r.cliPod(by, "writer-judged-pod")
	return r, j
}

// specReadRefused is the spec-read seed's Dispatch (writerSpecReadRefusedSeed): dispatch's answers,
// but every read of an issue's spec document, the v2 artifact list of slug spec and the v1 spec
// text, refused 503, as Dispatch answers a read it cannot make, and counted.
func (w *writerRun) specReadRefused(dispatch proxyrulestest.Answer) proxyrulestest.Answer {
	return func(rw http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		query, _ := url.ParseQuery(seen.Query)
		v2 := strings.HasPrefix(seen.Path, "/api/v2/issues/") && strings.HasSuffix(seen.Path, "/artifacts") && query.Get("slug") == "spec"
		v1 := strings.HasPrefix(seen.Path, "/api/v1/issues/") && strings.HasSuffix(seen.Path, "/artifacts/spec/text")
		if seen.Method != http.MethodGet || !v1 && !v2 {
			return dispatch(rw, r, seen)
		}
		w.specReadsRefused.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(rw, `{"error":"the seeded Dispatch cannot read the spec","code":"UNAVAILABLE"}`)
		return true
	}
}

// modelCalled judges writerModelCall for the step name of a flow that means its request to reach
// the judge's model: the model stand answered a call naming each of keys, the request's own keys,
// which no other request of the rig asks for. A run that handed the request over before the model,
// at a Dispatch read that failed among others, fails it. Only call counts are kept, never a body.
// The failure is an assertion's, so the flow still ends.
func (r *writerRig) modelCalled(j *judgedRig, name string, keys ...string) {
	r.t.Helper()
	calls, missing := map[string]int{}, []string{}
	for _, seen := range j.model.Requests() {
		for _, key := range keys {
			if strings.Contains(seen.Body, key) {
				calls[key]++
			}
		}
	}
	for _, key := range keys {
		if calls[key] == 0 {
			missing = append(missing, key)
		}
	}
	r.w.evidence.judge(writerModelCall, name, len(missing) == 0, "the model stand answered a call of each of this request's own keys", map[string]any{"calls": calls})
	if len(missing) > 0 {
		r.t.Errorf("the judge's run for %s made no model call of %v: the request was handed over before the model", name, missing)
	}
}

// askJudged has j's pod ask for names through the real CLI, with a reason naming judgedIssue and,
// where target and the release's request takes one, the target judgedTarget, and answers the
// pending request the judge holds.
func (r *writerRig) askJudged(j *judgedRig, label string, target bool, names ...string) writerAsk {
	r.t.Helper()
	args := append(append([]string{"request"}, names...), "--reason", judgedReason(strings.Join(names, " ")), "--json")
	if target && !j.noTarget {
		args = append(args, "--target", judgedTarget)
	}
	code, data := r.cli(j.pod, args...)
	r.exited("judged CLI request "+label, code, cliExitPending)
	a := r.asked(data, label)
	if a.Record == nil {
		r.t.Fatalf("judged request %s names no record", label)
	}
	return a
}

// ended waits for the judge's run for a to end. A head run must end as end, the head judge's own
// decision (judgedRunEnds). A capture's run must end, and its end is the release's own: this is
// one of the capture's two differences from the head, the other being request-cancelled/judged's
// rows. Its reason is that the ends of request-judged/issue-mismatch, request-judged/scope-changed
// and request-cancelled/judged name decisions the head's cipher-judge makes, and an earlier
// release's judge running in its broker ends those runs as it does (inBrokerRunEnds). The rows of
// every case are still compared as they are. Each failure is an assertion's, so the flow still ends.
func (r *writerRig) ended(j *judgedRig, a writerAsk, end string) {
	r.t.Helper()
	if got := j.awaitRunEnd(*a.Record); got == "" || got != end && !r.w.capture {
		r.t.Errorf("the judge's run for request %s ended %q; want %q", a.ID, got, end)
	}
}

// heldCall gates secret's model call, asks for it, and once the judge has asked the model runs
// between before it lets the call answer.
func (r *writerRig) heldCall(j *judgedRig, label, secret string, between func()) writerAsk {
	r.t.Helper()
	j.model.gate(secret)
	a := r.askJudged(j, label, true, secret)
	select {
	case <-j.model.asked[secret]:
	case <-time.After(60 * time.Second):
		r.t.Errorf("the judge never asked the model about %s", secret)
	}
	between()
	j.model.release(secret)
	return a
}

// judgedSites places each row of a judged step: request.created, request.granted,
// request.denied and request.cancelled by kind, and each request.judged row by its detail. A
// decision's row (applyDecisionAttempt) has an applied boolean and no not_applied. A row with
// not_applied in a flow whose decision's transaction handed the request over is that transaction's
// (handOverSite); every other row is logJudged's, shared with CommitVerdict where cipher-judge
// posted it (writerRun.claim). A release whose broker judges itself posts no verdict, so no row of
// its is a posted verdict's hand-over.
func (w *writerRun) judgedSites(handOverSite string) writerSiteOf {
	sites := writerSites("request.created", writerInsertSite, "request.granted", writerDecideSite, "request.denied", writerDecideSite,
		"request.cancelled", writerCancelledSite, "policy.changed", "store.writePolicyChanges")
	return func(row writerCapturedRow, d map[string]any) string {
		if row.Kind != "request.judged" {
			return sites(row, d)
		}
		_, decided := d["applied"].(bool)
		_, why := d["not_applied"]
		switch {
		case decided && !why:
			return writerDecideSite
		case why && handOverSite == writerHandOverSite && w.judge != writerJudgeInBroker:
			return writerHandOverSite
		default:
			return writerLogJudgedSite
		}
	}
}

// judgedFlows drives the judged producers. Each flow that means its request to reach the judge's
// model proves that request's own model call (modelCalled); the bound and the cancelled flows end
// before the model by design, and prove none.
func (w *writerRun) judgedFlows(t *testing.T) {
	for _, c := range judgedCases {
		w.run(t, "writer-judged-"+c.name, func(t *testing.T) {
			r, j := w.writerJudgedRig(t, nil)
			// The rig's fatalf fails the request's check, so a capture's step ends at its release's
			// own refusal of the CLI's request (driveObserved).
			r.step("request-judged/"+c.name, "real CLI, cipher-judge serve posting its verdict, deterministic model and shared PostgreSQL relay; "+c.name,
				w.judgedSites(writerCommitSite), func() {
					j.driveObserved(t, w.evidence, c, r.fatalf, false)
					r.modelCalled(j, "request-judged/"+c.name, c.secret)
				})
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
	// The model leaves the key to its person: the posted verdict hands the request over with the
	// call's verdict person.
	w.run(t, "writer-judged-person", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/person", "real CLI; the model answers person; cipher-judge posts the hand-over", w.judgedSites(writerCommitSite), func() {
			r.ended(j, r.askJudged(j, "judged-person", true, writerJudgedPerson), "wrote")
			r.modelCalled(j, "request-judged/person", writerJudgedPerson)
		})
	})
	// A request of more keys than cipher-judge's model-call bound: it posts the hand-over at once,
	// its one check the bound, with no model call.
	w.run(t, "writer-judged-bound", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/bound", "real CLI request of nine judge keys; cipher-judge posts the hand-over at its keys bound", w.judgedSites(writerCommitSite), func() {
			r.ended(j, r.askJudged(j, "judged-bound", false, writerBoundKeys...), "wrote")
		})
	})
	// The model grants with a reason whose first issue is another than the request's: cipherd
	// takes no grant, 409 VERDICT_ISSUE_MISMATCH, and the decision's transaction hands it over.
	w.run(t, "writer-judged-issue-mismatch", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/issue-mismatch", "real CLI; the model's grant names another issue first; cipherd hands the request over", w.judgedSites(writerHandOverSite), func() {
			r.ended(j, r.askJudged(j, "judged-issue-mismatch", true, writerJudgedMismatch), "issue-mismatch")
			r.modelCalled(j, "request-judged/issue-mismatch", writerJudgedMismatch)
		})
	})
	// The key's guidance moves while its model call is held: the grant cipher-judge posts names
	// the policy revision it read, not the committed one, so cipherd takes no decision, 409
	// SCOPE_CHANGED, and the decision's transaction hands the request to its person.
	w.run(t, "writer-judged-scope-changed", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/scope-changed", "hold the real model call; reread a changed guidance; cipherd refuses the posted grant's scope", w.judgedSites(writerHandOverSite), func() {
			a := r.heldCall(j, "judged-scope-changed", writerJudgedScope, func() {
				r.retag(strings.ToLower(strings.ReplaceAll(writerJudgedScope, "_", "-")), policy.TagGuidance, "grant the audit scenario's requests, read again")
			})
			r.ended(j, a, "scope-changed")
			r.modelCalled(j, "request-judged/scope-changed", writerJudgedScope)
		})
	})
	// The key's judge tag drops below the request's lifetime while its model call is held: cipherd
	// cannot make the posted grant (record.MayJudge), so the verdict's row hands the request over
	// with applied false and why not.
	w.run(t, "writer-judged-not-applied", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/not-applied", "hold the real model call; reread a judge tag below the lifetime; cipherd cannot make the posted grant", w.judgedSites(writerCommitSite), func() {
			a := r.heldCall(j, "judged-not-applied", writerJudgedLifetime, func() {
				r.retag(strings.ToLower(strings.ReplaceAll(writerJudgedLifetime, "_", "-")), policy.TagMaxGrant, "60s")
			})
			r.ended(j, a, "wrote")
			r.modelCalled(j, "request-judged/not-applied", writerJudgedLifetime)
		})
	})
	// A pending request the judge holds ends while the judge reads its issue: the actual CLI
	// cancel ends it (endPendingRequests), and cipher-judge, which reads the record again before the
	// model, posts nothing. The head run holds it to that. A capture keeps the request.judged rows
	// its release's judge wrote after the cancel, the second of its two differences (ended): an
	// earlier release's judge in its broker writes the row of the run it ended, and the rows are
	// compared as every case's are.
	w.run(t, "writer-judged-cancelled", func(t *testing.T) {
		arrived, release := make(chan struct{}, 1), make(chan struct{})
		stand := judgedDispatch()
		dispatch := func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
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
		}
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		r, j := w.writerJudgedRig(t, dispatch)
		r.step("request-cancelled/judged", "hold cipher-judge's Dispatch issue read; actual CLI cancel; the judge posts nothing", w.judgedSites(writerCommitSite), func() {
			a := r.askJudged(j, "judged-cancelled", true, judgedCases[0].secret)
			select {
			case <-arrived:
			case <-time.After(20 * time.Second):
				close(release)
				t.Fatal("the judge made no issue read")
			}
			code, _ := r.cli(j.pod, "cancel", a.ID)
			close(release)
			r.exited("actual CLI cancel", code, 0)
			r.ended(j, a, "left-hold")
			if n := r.count(`select count(*) from audit where request_id=$1 and kind='request.judged'`, a.ID); n != 0 && !w.capture {
				t.Fatalf("the cancelled request has %d request.judged rows; want none, the judge having posted nothing", n)
			}
		})
	})
	if w.seed == writerSpecReadRefusedSeed {
		refused := w.specReadsRefused.Load()
		w.evidence.judge(auditSeedFaultObserved, "spec-read-refused", refused > 0, "the seeded Dispatch refused the judge's own spec reads", map[string]any{"spec_reads_refused": refused})
	}
}
