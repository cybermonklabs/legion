//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/judge/judgeconfig"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

// writerJudgedKey is one row of the one table every release's judged flows are given
// (writerJudgedKeys): a key's name and value, its requesters tag ("" for none, which leaves the
// owner's rule alone, as every row does), its cap in seconds, the longest grant of it the judge
// makes and the lifetime a request for it that names none gets, its guidance, and the model's
// decision, what the model stand answers a call of it, "" for a key no flow puts to the model.
// Every key is judgedOwner's. Each release takes the row in its own judge tags
// (writerJudgeTags.secret), and assertJudgedInputs reads what it was given back into the row.
type writerJudgedKey struct {
	name, value, requesters string
	seconds                 int
	guidance, answer        string
}

// writerJudgedCapSeconds is every judged key's cap: the 900 seconds judgedSecrets gives, which
// is also the most a release's numeric judge tag takes.
const writerJudgedCapSeconds = 900

// writerLoweredCapSeconds is the cap writer-judged-not-applied lowers writerJudgedLifetime to while
// its call is held, below the writerJudgedCapSeconds lifetime its request got.
const writerLoweredCapSeconds = 60

// writerJudgedKeys is the table of the judged flows' keys: judgedCases' keys with their values
// and answers, as judgedSecrets and judgedAnswers give them; one the model leaves to its person,
// one it grants with a reason that names another issue first, one whose scope moves while its call
// is held and one whose cap drops below its lifetime while its call is held, each granted; and
// the keys of the bound, which no model call reaches.
func writerJudgedKeys() []writerJudgedKey {
	keys := make([]writerJudgedKey, 0, len(judgedCases)+4+len(writerBoundKeys))
	row := func(name, value, answer string) writerJudgedKey {
		return writerJudgedKey{name: name, value: value, seconds: writerJudgedCapSeconds, guidance: judgedGuidance, answer: answer}
	}
	for _, c := range judgedCases {
		keys = append(keys, row(c.secret, "audit-judged-value-"+c.name, c.answer))
	}
	for _, k := range [][2]string{{writerJudgedPerson, answerPerson}, {writerJudgedMismatch, answerOtherIssue}, {writerJudgedScope, answerGrant}, {writerJudgedLifetime, answerGrant}} {
		keys = append(keys, row(k[0], "writer-judged-value", k[1]))
	}
	for _, name := range writerBoundKeys {
		keys = append(keys, row(name, "writer-judged-value", ""))
	}
	return keys
}

// writerNumericJudgeTag is the judge tag of a release before the judge tier: on a human-tier key,
// the key's cap in whole seconds, which makes it a key the model judge decides. The head's policy
// reads no such tag, so it is named here rather than taken from policy.
const writerNumericJudgeTag = "judge"

// writerJudgeOutOfRange is the reason a release that reads writerNumericJudgeTag refuses a key whose
// tag gives the judge no second (that release's ReasonJudgeOutOfRange).
const writerJudgeOutOfRange = "judge-out-of-range"

// writerJudgeTags is the judge tags a tested release's own policy load takes (judgeTagsOf).
type writerJudgeTags int

const (
	writerJudgeTagsUnread writerJudgeTags = iota
	// writerJudgeTier is the head's: tier judge, the cap as max-grant, the guidance and the
	// github-repository target kind, as policytest.Judged writes them.
	writerJudgeTier
	// writerJudgeNumeric is an earlier release's: tier human, the cap as writerNumericJudgeTag and
	// the guidance.
	writerJudgeNumeric
)

func (f writerJudgeTags) String() string {
	switch f {
	case writerJudgeTier:
		return "judge-tier"
	case writerJudgeNumeric:
		return "numeric-judge"
	}
	return "unread"
}

// secret is k as a release that takes f stores it.
func (f writerJudgeTags) secret(k writerJudgedKey) memory.Secret {
	s := policytest.Secret(k.name, judgedOwner, policy.TierHuman, k.value)
	if k.requesters != "" {
		s.Tags[policy.TagRequesters] = k.requesters
	}
	if f == writerJudgeTier {
		return policytest.Judged(s, k.seconds, k.guidance)
	}
	s.Tags[writerNumericJudgeTag], s.Tags[policy.TagGuidance] = strconv.Itoa(k.seconds), k.guidance
	return s
}

// capTag is the tag and value that set a key's cap to seconds under f, as secret writes it.
func (f writerJudgeTags) capTag(seconds int) (string, string) {
	if f == writerJudgeTier {
		return policy.TagMaxGrant, (time.Duration(seconds) * time.Second).String()
	}
	return writerNumericJudgeTag, strconv.Itoa(seconds)
}

// decode reads tags, the tags a release that takes f was given for a key, back into the table's
// row of it but its name, value and model decision, or answers the field it cannot read there: the
// tier, or the cap, which f's own tag holds in whole seconds and the other form's tag must not.
// The judge tier's cap is read by the head loader's own parser (policy.ParseMaxGrant); the numeric
// tag is a decimal count of seconds, as an earlier release's ParseJudge reads it.
func (f writerJudgeTags) decode(tags map[string]string) (writerJudgedKey, string) {
	k := writerJudgedKey{requesters: tags[policy.TagRequesters], guidance: tags[policy.TagGuidance]}
	_, numeric := tags[writerNumericJudgeTag]
	_, maxGrant := tags[policy.TagMaxGrant]
	switch f {
	case writerJudgeTier:
		if tags[policy.TagTier] != policy.TierJudge {
			return k, "tier"
		}
		grant, err := policy.ParseMaxGrant(tags[policy.TagMaxGrant])
		if err != nil || grant%time.Second != 0 || numeric {
			return k, "cap"
		}
		k.seconds = int(grant / time.Second)
	case writerJudgeNumeric:
		if tags[policy.TagTier] != policy.TierHuman {
			return k, "tier"
		}
		seconds, err := strconv.ParseUint(tags[writerNumericJudgeTag], 10, 32)
		if err != nil || maxGrant {
			return k, "cap"
		}
		k.seconds = int(seconds)
	default:
		return k, "tags"
	}
	return k, ""
}

// judgeTagsOf reads the judge tags the tested release takes, once for its binaries, from its own
// broker's first policy load: a broker of r's settings on a database of its own, so the
// scenario's database and its policy revisions are untouched, serving two probe keys of the
// table's cap. One is in the judge tier's tags; the other is a human-tier key whose numeric judge
// tag gives the judge no second. A release that refuses the first for its tier and the second for
// its judge tag takes the numeric tags, and one that refuses neither takes the judge tier and reads
// no numeric tag. Any other refusal fails r.t: no form is guessed. The head must take the judge
// tier, which its run exercises; a capture records what it read as release-judge-tags.
func (w *writerRun) judgeTagsOf(r *writerRig) writerJudgeTags {
	r.t.Helper()
	if tags, ok := w.judgeTags[w.in]; ok {
		return tags
	}
	tier := writerJudgedKey{name: "WRITER_PROBE_TIER", value: "writer-probe-value", seconds: writerJudgedCapSeconds, guidance: judgedGuidance}
	numeric := writerJudgedKey{name: "WRITER_PROBE_NUMERIC", value: "writer-probe-value", seconds: writerJudgedCapSeconds, guidance: judgedGuidance}
	outOfRange := writerJudgeNumeric.secret(numeric)
	outOfRange.Tags[writerNumericJudgeTag] = "0"
	probe := startBroker(r.t, brokerOptions{Binary: w.in.broker, Env: append(slices.Clone(r.env),
		"BROKER_DATABASE_URL="+storetest.DatabaseURL(r.t),
		"BROKER_MEMORY_SECRETS_FILE="+writeJudgedSecrets(r.t, []memory.Secret{writerJudgeTier.secret(tier), outOfRange}))})
	probe.AwaitRecord(r.t, policy.ProfilesAppliedMessage, nil)
	refused := map[string]string{}
	for _, line := range recordsWith(probe.Log(), policy.RefusedMessage, nil) {
		name, _ := line["name"].(string)
		refused[name], _ = line["reason"].(string)
	}
	probe.Terminate(r.t)
	if err := probe.AwaitExit(r.t); err != nil {
		r.t.Fatal("the tested broker that read the probe keys did not stop cleanly")
	}
	numericRefusals := map[string]string{policytest.ID(tier.name): policy.ReasonTierTagMalformed, policytest.ID(numeric.name): writerJudgeOutOfRange}
	tags := writerJudgeTagsUnread
	switch {
	case len(refused) == 0:
		tags = writerJudgeTier
	case maps.Equal(refused, numericRefusals):
		tags = writerJudgeNumeric
	default:
		r.t.Fatalf("the tested broker's first policy load refused %v of the probe keys; want none (the judge tier) or %v (numeric judge tags)", refused, numericRefusals)
	}
	if !w.capture && tags != writerJudgeTier {
		r.t.Fatalf("the head's broker must take the judge tier, and its policy load refused %v of the probe keys", refused)
	}
	if w.judgeTags == nil {
		w.judgeTags = map[auditInputs]writerJudgeTags{}
	}
	w.judgeTags[w.in] = tags
	if w.capture {
		w.evidence.record(writerCompatibility, "release-judge-tags", auditPass, "the judge tags the release's own first policy load takes, in which it is given the one table of judged keys", map[string]any{"tags": tags.String(), "probe_refusals": refused})
	}
	return tags
}

// releaseName names the tested release as the writer's captures do: head for a head run, and for
// a capture its slot, the last element of AUDIT_CAPTURE_BASELINE (audit-check.sh captures the
// releases into captures/base and captures/previous).
func (w *writerRun) releaseName() string {
	if !w.capture {
		return "head"
	}
	return filepath.Base(os.Getenv("AUDIT_CAPTURE_BASELINE"))
}

// judgedInputFaults is the judged flows' input assertion for flow on release, which takes tags.
// It reads given, the memory secrets file the release's broker booted on, back into each table
// row (writerJudgeTags.decode), beside answers, the model stand's answer for each key, and answers
// each way a key differs from its row, naming the flow, the release, the key and the field: a key
// the table names and the file lacks, or the file names and the table lacks (name); a tier or cap
// not in the form the release takes; and a cap, requesters, guidance or model decision other than
// the row's. A key that brokerLog, that broker's log, says its policy load refused is a refusal
// (refused), never a field the release was given differently. It reads no captured row and no
// comparison.
func judgedInputFaults(flow, release string, table []writerJudgedKey, tags writerJudgeTags, given []byte, answers map[string]string, brokerLog string) []string {
	var file struct {
		Secrets []struct {
			Name string            `json:"name"`
			Tags map[string]string `json:"tags"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(given, &file); err != nil {
		return []string{fmt.Sprintf("flow %s, release %s: the secrets file its broker booted on does not decode: %v", flow, release, err)}
	}
	written := make(map[string]map[string]string, len(file.Secrets))
	for _, s := range file.Secrets {
		written[s.Name] = s.Tags
	}
	var faults []string
	fault := func(key, field, format string, args ...any) {
		faults = append(faults, fmt.Sprintf("flow %s, release %s, key %s, field %s: ", flow, release, key, field)+fmt.Sprintf(format, args...))
	}
	for _, row := range table {
		id := policytest.ID(row.name)
		tagged, ok := written[id]
		delete(written, id)
		if !ok {
			fault(row.name, "name", "the release was given no such key")
			continue
		}
		if refused := recordsWith(brokerLog, policy.RefusedMessage, map[string]any{"name": id}); len(refused) > 0 {
			fault(row.name, "refused", "the release's policy load refused the key (%v), so what it takes of it is unread", refused[0]["reason"])
			continue
		}
		got, unread := tags.decode(tagged)
		if unread != "" {
			fault(row.name, unread, "not in the %s form the release takes: %v", tags, tagged)
			continue
		}
		got.answer = answers[row.name]
		for _, f := range []struct {
			field       string
			want, given any
		}{{"cap", row.seconds, got.seconds}, {"requesters", row.requesters, got.requesters}, {"guidance", row.guidance, got.guidance}, {"model decision", row.answer, got.answer}} {
			if f.want != f.given {
				fault(row.name, f.field, "the table says %v, and the release was given %v", f.want, f.given)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(written)) {
		fault(id, "name", "the release was given a key the table does not name")
	}
	return faults
}

// assertJudgedInputs holds flow's release to the table before any step of the flow runs, once
// its judged boot's first policy load is in: judgedInputFaults over the secrets file r's broker
// booted on and model's answers. It is independent of every captured row and of the comparison.
// A capture, and a run that judges writer-compatibility, records it as judged-inputs/<flow>; any
// fault fails r.t, so a capture whose release was given other inputs is never published.
func (w *writerRun) assertJudgedInputs(r *writerRig, table []writerJudgedKey, tags writerJudgeTags, model *judgedModel) {
	r.t.Helper()
	r.broker.AwaitRecord(r.t, policy.ProfilesAppliedMessage, nil)
	given, err := os.ReadFile(r.secrets)
	if err != nil {
		r.t.Fatal(err)
	}
	release := w.releaseName()
	faults := judgedInputFaults(w.flow, release, table, tags, given, model.answers, r.broker.Log())
	if w.capture || w.wants(writerCompatibility) {
		status := auditPass
		if len(faults) > 0 {
			status = auditFail
		}
		w.evidence.record(writerCompatibility, "judged-inputs/"+w.flow, status, "each judged key given as its table row: its name, cap in seconds, requesters, guidance and model decision, in the release's own tags and served by its policy load", map[string]any{"release": release, "tags": tags.String(), "keys": len(table), "faults": faults})
	}
	if len(faults) > 0 {
		r.t.Fatalf("the judged inputs differ from the table:\n%s", strings.Join(faults, "\n"))
	}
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
// judgedProject. The keys are writerJudgedKeys in the judge tags the release takes (judgeTagsOf),
// and the model stand answers each as that table says, so every release is asked for the same
// keys under the same cap, requesters and decision; assertJudgedInputs holds the release to that
// before the flow's first step. The judge runs as the release runs it (judgeOf): cipher-judge
// serve beside the broker as the caller judge, admitting the table's keys, or the broker's own
// judge on the same settings in the broker's process. dispatch is the Dispatch the judge reads,
// judgedDispatch's when nil, which the spec-read seed refuses every spec read of
// (specReadRefused).
func (w *writerRun) writerJudgedRig(t *testing.T, dispatch proxyrulestest.Answer) (*writerRig, *judgedRig) {
	r := w.rig(t)
	w.judge = w.judgeOf(r)
	tags := w.judgeTagsOf(r)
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
	table := writerJudgedKeys()
	answers := map[string]string{}
	secrets := make([]memory.Secret, 0, len(table))
	keys := make([]judgeKey, 0, len(table))
	for _, k := range table {
		if k.answer != "" {
			answers[k.name] = k.answer
		}
		secrets = append(secrets, tags.secret(k))
		keys = append(keys, judgeKey{name: k.name, guidance: k.guidance})
	}
	model := startJudgedModel(t, answers)
	if dispatch == nil {
		dispatch = judgedDispatch().Answer
	}
	if w.seed == writerSpecReadRefusedSeed {
		dispatch = w.specReadRefused(dispatch)
	}
	dispatchURL := startPlainService(t, dispatch).URL()
	r.secrets = writeJudgedSecrets(t, secrets)
	env := append(judgedProjectEnv(writerAccount), "BROKER_DATABASE_URL="+dbURL, "BROKER_MEMORY_SECRETS_FILE="+r.secrets)
	judge := auditJudge(t, model.URL(), dispatchURL, keys)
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
	w.assertJudgedInputs(r, table, tags, model)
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
	// The key's cap drops below the request's lifetime while its model call is held, in the tag the
	// release takes it in (writerJudgeTags.capTag): cipherd cannot make the posted grant
	// (record.MayJudge), so the verdict's row hands the request over with applied false and why not.
	w.run(t, "writer-judged-not-applied", func(t *testing.T) {
		r, j := w.writerJudgedRig(t, nil)
		r.step("request-judged/not-applied", "hold the real model call; reread a judge tag below the lifetime; cipherd cannot make the posted grant", w.judgedSites(writerCommitSite), func() {
			a := r.heldCall(j, "judged-not-applied", writerJudgedLifetime, func() {
				tag, value := w.judgeTagsOf(r).capTag(writerLoweredCapSeconds)
				r.retag(strings.ToLower(strings.ReplaceAll(writerJudgedLifetime, "_", "-")), tag, value)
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
