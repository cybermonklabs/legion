package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.GatewayClassWriter = (*Runtime)(nil)

// The JSON pointers of the gateway-class mark on a Sandbox's pod template: the two maps that hold
// it, which a patch creates with an `add` of the whole map where the template has none, and the
// label and the counter annotation in them.
const (
	templateLabelsPath      = "/spec/podTemplate/metadata/labels"
	templateAnnotationsPath = "/spec/podTemplate/metadata/annotations"
)

var (
	markLabelPath   = templateLabelsPath + "/" + labelPatchEscape.Replace(labelGatewayClass)
	markCounterPath = templateAnnotationsPath + "/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation)
)

// The lines a write of the mark ends each attempt with. Each names what its writer saw and keeps no
// state of it, so no line says whose write a template holds: a write that lands, a refusal or a
// lost answer (each saying that a fresh write of the target follows, the writer's own at once after
// a failed test or after an overload's backoff, else the caller's follow-up), a template that
// already carries what the target wants, or the Sandbox gone.
const (
	markWrittenLine    = "sandbox runtime: wrote the gateway-class mark"
	markRefusedLine    = "sandbox runtime: Kubernetes refused the gateway-class mark's write; a fresh write of the target follows"
	markOverloadedLine = "sandbox runtime: Kubernetes answered the gateway-class mark's write overloaded; a fresh write of the target follows its backoff"
	markLostLine       = "sandbox runtime: the gateway-class mark's write got no answer; a fresh write of the target follows"
	markGoneLine       = "sandbox runtime: the Sandbox the gateway-class write was for is gone"
	markReadFailedLine = "sandbox runtime: the read of the Sandbox for the gateway-class mark's write failed; a fresh write of the target follows"
	markRowEndedLine   = "sandbox runtime: the gateway-class mark's write reached its bound in a store call; a fresh write of the target follows"
	// markUnneededLine takes the counter the target wants, which the template already carries or
	// passes: "the template already carries the mark the record needs (counter n)".
	markUnneededLine = "sandbox runtime: the template already carries the mark the record needs (counter %d)"
	markPodLine      = "sandbox runtime: a pod's gateway-class label differs from its Sandbox template's; the daemon writes no pod, and Agent Sandbox copies the template's label onto it"
)

// markRowAttemptBound is how long one row's write of the mark may take, its reads, its raise and
// its patches together (WriteGatewayClass, Runtime.markRowBound): short enough that a write whose
// request hangs answers refused, and the row's follow-up after gatewayClassPace (5 s, the daemon's
// outbox) reads and writes again, within the 30 seconds within which a mark follows its record;
// and long enough for a write that a failed test or an overloaded answer sends again a few times.
const markRowAttemptBound = 20 * time.Second

// templateMark is the gateway-class mark a Sandbox's pod template carries, as read: its label's
// value where it has the label, and its counter annotation as written (seqText, which a patch's
// test names) and as a number. A template with no counter, or one whose value is no number, reads
// as counter -1, below every counter a daemon write carries.
type templateMark struct {
	label    string
	labelled bool
	seq      int64
	seqText  string
	counted  bool
}

func markOf(s *sandbox) templateMark {
	m := templateMark{seq: -1}
	m.label, m.labelled = s.Spec.PodTemplate.Metadata.Labels[labelGatewayClass]
	m.seqText, m.counted = s.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation]
	if seq, err := strconv.ParseInt(m.seqText, 10, 64); m.counted && err == nil {
		m.seq = seq
	}
	return m
}

func (m templateMark) high() bool { return m.labelled && m.label == gatewayClassHigh }

// agrees is whether the template's label is the one class high asks for: the label high, or no
// label of the key at all, since every pod but a high one carries none.
func (m templateMark) agrees(high bool) bool {
	if high {
		return m.high()
	}
	return !m.labelled
}

// markRule is which of decideMark's three rules decides a target's write.
type markRule int

const (
	// markByRecord is rule (a): an issue with a record of this project, whose class and counter
	// the record gives.
	markByRecord markRule = iota + 1
	// markByNoRecord is rule (b): an issue key with no record of this project, an issue Sandbox
	// that maps to no key, a repository cache's Sandbox or the image probe's. It wants no label.
	markByNoRecord
	// markByController is rule (c): the project controller's Sandbox, high at the running boot's
	// id, with no record.
	markByController
)

// markWant is what a target wants of its Sandbox's template, read after the Sandbox: its rule,
// the exact issue key where it has one, the record's class (rule (a); the unrecorded zero value
// otherwise), and the boot's id (rule (c)).
type markWant struct {
	rule  markRule
	issue string
	class runtime.GatewayClass
	boot  int64
}

// high is the class the target wants.
func (w markWant) high() bool {
	switch w.rule {
	case markByController:
		return true
	case markByRecord:
		return w.class.High
	}
	return false
}

// counter is the counter the target wants: the boot's id for the controller, the record's
// counter for an issue with one, and 0 for a target with no record.
func (w markWant) counter() int64 {
	if w.rule == markByController {
		return w.boot
	}
	return w.class.Seq
}

// cause is why the target wants its class, for the write's lines: the record's
// (runtime.GatewayClass.Cause, "no record" for a target with none), or the controller.
func (w markWant) cause() string {
	if w.rule == markByController {
		return "controller"
	}
	return w.class.Cause()
}

// markOp is what decideMark decides over one read of a template.
type markOp int

const (
	// markNone writes nothing: the template carries what the target wants, or a newer counter.
	markNone markOp = iota
	// markSet writes the class (the label high, or none) and the counter in one patch.
	markSet
	// markRemove takes the label and the counter off together (rule (b)).
	markRemove
	// markRaise raises the record's counter past the template's through the Store first, since no
	// write of the record put that template there (rule (a)), and then writes the class at the
	// counter the raise answers.
	markRaise
)

// markWrite is one decision of decideMark: its op, and for markSet the class and counter it writes.
type markWrite struct {
	op   markOp
	high bool
	seq  int64
}

// value is the label the write leaves, for the write's lines: high, or removed where it leaves none.
func (w markWrite) value() string {
	if w.op == markSet && w.high {
		return gatewayClassHigh
	}
	return "removed"
}

// counter is the counter the write leaves, for the write's lines: its value, or removed by rule (b).
func (w markWrite) counter() string {
	if w.op == markRemove {
		return "removed"
	}
	return strconv.FormatInt(w.seq, 10)
}

// decideMark is the rule that decides the write of want over the template mark m: every writer
// of the mark reads the Sandbox from the API server first and then what its target wants, and
// decides here.
//
// (a) An issue with a record, whose counter is n, over a template counter s: n > s writes the
// class at n; n == s with the label agreeing writes nothing; n < s, or n == s with another label,
// raises the record past s first (markRaise), since every daemon write of a counter follows a read
// of the record that gave it and counters only rise, so no write of this record put that template
// there. (b) A target with no record wants no label: a template that carries the label, whatever
// its counter, has the label and the counter taken off together; one with no label is left. (c)
// The controller wants high at the running boot's id b: a template without the label, or with a
// counter below b, gets high at b; one with the label at b or above is left, since the controller's
// class never changes and a write at or below its counter can only put that one class back.
//
// markDecision is its only caller and rejects unset or unknown rules before calling it.
func decideMark(m templateMark, want markWant) markWrite {
	switch want.rule {
	case markByController:
		if m.high() && m.seq >= want.boot {
			return markWrite{}
		}
		return markWrite{op: markSet, high: true, seq: want.boot}
	case markByNoRecord:
		if !m.labelled {
			return markWrite{}
		}
		return markWrite{op: markRemove}
	case markByRecord:
		switch n := want.class.Seq; {
		case n > m.seq:
			return markWrite{op: markSet, high: want.class.High, seq: n}
		case n == m.seq && m.agrees(want.class.High):
			return markWrite{}
		}
		return markWrite{op: markRaise}
	}
	return markWrite{}
}

// markOps are the operations of the one patch that makes decision over s, whose template carries
// m, after the test of s's uid that sendMark puts first: the fence (markFence), then the label and
// the counter decision leaves. Every other label and annotation of the template stays.
func markOps(s *sandbox, m templateMark, decision markWrite) []jsonPatchOp {
	ops := markFence(s, m, decision.op == markRemove)
	meta := s.Spec.PodTemplate.Metadata
	switch {
	case (decision.op == markRemove || !decision.high) && m.labelled:
		ops = append(ops, jsonPatchOp{Op: "remove", Path: markLabelPath})
	case decision.op == markSet && decision.high && !m.high() && meta.Labels == nil:
		ops = append(ops, jsonPatchOp{Op: "add", Path: templateLabelsPath, Value: map[string]string{labelGatewayClass: gatewayClassHigh}})
	case decision.op == markSet && decision.high && !m.high():
		ops = append(ops, jsonPatchOp{Op: "add", Path: markLabelPath, Value: gatewayClassHigh})
	}
	switch counter := strconv.FormatInt(decision.seq, 10); {
	case decision.op == markRemove && m.counted:
		ops = append(ops, jsonPatchOp{Op: "remove", Path: markCounterPath})
	case decision.op == markRemove:
	case meta.Annotations == nil:
		ops = append(ops, jsonPatchOp{Op: "add", Path: templateAnnotationsPath, Value: map[string]string{gatewayClassSeqAnnotation: counter}})
	default:
		ops = append(ops, jsonPatchOp{Op: "add", Path: markCounterPath, Value: counter})
	}
	return ops
}

// markFence are the tests of a patch of the mark over s, whose template carries m, after the test
// of s's uid that sendMark puts first: the counter annotation as m read it, or, where the template
// carried none, s's resourceVersion, since a JSON patch cannot test that a key is absent. A
// removal by rule (b) tests both, so it fails wherever any write landed after its read, a
// template rewrite that carries the same counter included. Every write of the mark is fenced so,
// a launch's whole template (writeLaunchTemplate) and the write that starts its pod
// (setLaunchRunning) among them.
func markFence(s *sandbox, m templateMark, removal bool) []jsonPatchOp {
	var ops []jsonPatchOp
	if m.counted {
		ops = append(ops, jsonPatchOp{Op: "test", Path: markCounterPath, Value: m.seqText})
	}
	if !m.counted || removal {
		ops = append(ops, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion})
	}
	return ops
}

// markOutcome is what one attempt of writeMark came to.
type markOutcome int

const (
	// markLanded is a patch Kubernetes accepted.
	markLanded markOutcome = iota + 1
	// markUnneeded is a template that carried what its target wants: no patch was sent.
	markUnneeded
	// markGoneAtPatch is a patch answered 404: the Sandbox was deleted after its read.
	markGoneAtPatch
	// markFenced is a patch that failed its test: the writer reads again at once.
	markFenced
	// markOverloaded is a patch answered overloaded (serverBusy): the writer reads again after
	// resend's backoff for that answer.
	markOverloaded
	// markRefused is any other refusal, or an answer lost: the write ends, still due.
	markRefused
)

// markAttempt is what the last attempt of writeMark came to: its outcome; the Sandbox it read, or
// the one its landed patch returned; what its target wanted as it decided; and Kubernetes' answer
// to its patch, or the error that stood for it, where the patch did not land.
type markAttempt struct {
	outcome markOutcome
	sandbox *sandbox
	want    markWant
	answer  error
}

// writeMark is the one write of the mark every writer calls, over s, the Sandbox as the writer
// read it from the API server, and want, what its target wants as read after s: it decides by
// decideMark's rule and raises the record through the Store where rule (a) says (markDecision),
// sends the one patch the decision needs once (sendMark), and ends the attempt with its line. After
// a removal by rule (b) lands, it reads the record of want's key again and, where a record exists
// now, goes on by rule (a) over the template the removal returned, so a record that appeared since
// its read is written, and none is created. It answers its last attempt; its error is an invalid
// rule, or a read or raise of the record that failed.
func (r *Runtime) writeMark(ctx context.Context, s *sandbox, want markWant) (markAttempt, error) {
	for {
		m := markOf(s)
		decision, decided, err := r.markDecision(ctx, m, want)
		if err != nil {
			return markAttempt{sandbox: s, want: want}, err
		}
		want = decided
		fields := markFields(s.Name, string(s.UID), want)
		if decision.op == markNone {
			r.log.Info(fmt.Sprintf(markUnneededLine, want.counter()), append(fields,
				"class", classValue(want.high()), "recordCounter", want.counter(), "templateCounter", m.seq)...)
			return markAttempt{outcome: markUnneeded, sandbox: s, want: want}, nil
		}
		fields = append(fields, "value", decision.value(), "counter", decision.counter(), "cause", want.cause())
		written, err := r.sendMark(ctx, s, markOps(s, m, decision))
		if err != nil {
			return markAttempt{outcome: r.markAnswer(s, err, fields), sandbox: s, want: want, answer: err}, nil
		}
		r.log.Info(markWrittenLine, fields...)
		if decision.op != markRemove || want.issue == "" {
			return markAttempt{outcome: markLanded, sandbox: written, want: want}, nil
		}
		gc, err := r.readMarkRecord(ctx, want.issue)
		if err != nil {
			return markAttempt{sandbox: written, want: want}, err
		}
		if !gc.Recorded {
			return markAttempt{outcome: markLanded, sandbox: written, want: want}, nil
		}
		s, want = written, markWant{rule: markByRecord, issue: want.issue, class: gc}
	}
}

// markDecision is decideMark's decision for want over the template mark m, with the raise of
// the record past m that rule (a) asks for made through the Store: it answers the write to make, a
// set at the counter the raise answered in place of a raise, and what the target wants after the
// raise, no record where the raise found none. It rejects unset or unknown rules before deciding
// a write. Its other errors are raises that failed.
func (r *Runtime) markDecision(ctx context.Context, m templateMark, want markWant) (markWrite, markWant, error) {
	switch want.rule {
	case markByRecord, markByNoRecord, markByController:
	default:
		return markWrite{}, want, fmt.Errorf("sandbox runtime: invalid gateway-class mark rule %d", want.rule)
	}
	decision := decideMark(m, want)
	if decision.op != markRaise {
		return decision, want, nil
	}
	raising, cancel := call(ctx)
	raised, err := r.store.RaiseGatewayClass(raising, r.project, want.issue, m.seq, m.high())
	cancel()
	if err != nil {
		return markWrite{}, want, fmt.Errorf("sandbox runtime: raise the gateway-class counter of %s past the template's %d: %w", want.issue, m.seq, err)
	}
	if !raised.Recorded {
		want = markWant{rule: markByNoRecord, issue: want.issue}
		return decideMark(m, want), want, nil
	}
	if raised.Seq < m.seq {
		return markWrite{}, want, fmt.Errorf("sandbox runtime: the raise of %s's gateway-class counter past the template's %d answered %d", want.issue, m.seq, raised.Seq)
	}
	// The raise answers the stored counter: past the template's, or, where the stored class is
	// the template's at its counter, the same counter, which puts a label of another value right.
	want.class = raised
	return markWrite{op: markSet, high: raised.High, seq: raised.Seq}, want, nil
}

// markAnswer logs Kubernetes' answer err to a patch of the mark over s, or the error that stood
// for it, and says what the writer does next: a 404 (fault.Gone of fault.KubeSandboxPatch) is the
// Sandbox gone, logged as one line of the Sandbox gone that names the attempt's fields and the
// answer; a failed test, an overload and every other refusal or lost answer each log one Warn line
// naming the attempt's fields and the answer, saying that a fresh write of the target follows.
func (r *Runtime) markAnswer(s *sandbox, err error, fields []any) markOutcome {
	if fault.Kubernetes(fault.KubeSandboxPatch, err).Class == fault.Gone {
		r.log.Info(markGoneLine, append(fields, "found", "no Sandbox at the patch", "code", fault.KubernetesCode(err), "answer", err.Error())...)
		return markGoneAtPatch
	}
	if outcome := r.warnMarkRefusal(err, fields); outcome != markRefused {
		return outcome
	}
	if testFailed(err) {
		return markFenced
	}
	return markRefused
}

// warnMarkRefusal logs Kubernetes' refusal err of a write of the mark, or the error that stood for
// a lost answer, as one Warn line naming fields and the answer, saying that a fresh write of the
// target follows, and answers markOverloaded for an overloaded answer (one a launch's resend sends
// again, fault.KubeResend) or markRefused otherwise.
func (r *Runtime) warnMarkRefusal(err error, fields []any) markOutcome {
	if !answered(err) {
		r.log.Warn(markLostLine, append(fields, "error", err.Error())...)
		return markRefused
	}
	fields = append(fields, "code", fault.KubernetesCode(err), "answer", err.Error())
	if fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() {
		r.log.Warn(markOverloadedLine, fields...)
		return markOverloaded
	}
	r.log.Warn(markRefusedLine, fields...)
	return markRefused
}

// logMarkGone logs that the Sandbox a write of the mark was for is gone, naming it, its uid and
// what the read or patch found in its place.
func (r *Runtime) logMarkGone(name, uid, found string) {
	r.log.Info(markGoneLine, "sandbox", name, "uid", uid, "found", found)
}

// warnMarkReadFailed logs one Warn line (markReadFailedLine) for a read of target's Sandbox name
// that Kubernetes refused, naming its code and answer, or whose answer was lost, naming the error
// (warnMarkFailed).
func (r *Runtime) warnMarkReadFailed(name string, target runtime.GatewayClassTarget, err error) {
	r.warnMarkFailed(markReadFailedLine, name, target.SandboxUID, target, err)
}

// warnMarkFailed logs line at Warn for a step of target's write over the Sandbox name of uid that
// ended in err: the Sandbox, the uid, the issue or the controller target names, and Kubernetes'
// code and answer where err is its answer, else the error.
func (r *Runtime) warnMarkFailed(line, name, uid string, target runtime.GatewayClassTarget, err error) {
	fields := []any{"sandbox", name, "uid", uid}
	switch {
	case target.Controller:
		fields = append(fields, "controller", true)
	case target.Issue != "":
		fields = append(fields, "issue", target.Issue)
	}
	if answered(err) {
		fields = append(fields, "code", fault.KubernetesCode(err), "answer", err.Error())
	} else {
		fields = append(fields, "error", err.Error())
	}
	r.log.Warn(line, fields...)
}

// markRowEnded answers a write whose read of the record, raise of its counter or other store call
// returned err (markWantOf, writeMark). Where the row's bound ended it (bounded done while ctx is
// not), the write logs one Warn line (markRowEndedLine) naming the target and err, and answers
// refused, so its follow-up comes at the outbox's fixed pace as every other refusal's does, not at
// the backoff of a row's error. Otherwise err is the write's.
func (r *Runtime) markRowEnded(ctx, bounded context.Context, name string, target runtime.GatewayClassTarget, refused runtime.GatewayClassWrite, err error) (runtime.GatewayClassWrite, error) {
	if bounded.Err() == nil || ctx.Err() != nil {
		return runtime.GatewayClassWrite{}, err
	}
	r.warnMarkFailed(markRowEndedLine, name, refused.SandboxUID, target, err)
	return refused, nil
}

// testFailed is whether err is the API server's answer to a JSON patch whose test failed. A
// failed test and an admission policy's denial both answer 422 Invalid, the one answer of a patch
// that fault.KubeSandboxPatch sorts as transient; the API server's failed test names no cause, and
// a denial names the policy among its causes (testdata/patch-answers/README.md), so only the first
// reads the Sandbox again at once.
func testFailed(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) || !fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() {
		return false
	}
	details := status.Status().Details
	return details == nil || len(details.Causes) == 0
}

// answered is whether err is an answer of Kubernetes, a Status client-go decoded, rather than an
// error that stood for an answer that never came.
func answered(err error) bool {
	var status apierrors.APIStatus
	return errors.As(err, &status)
}

// markFields are what every line of one attempt names: the Sandbox, the uid it read (none for a
// create that holds none yet), and the issue or the controller where the target has one.
func markFields(name, uid string, want markWant) []any {
	fields := []any{"sandbox", name, "uid", uid}
	switch {
	case want.rule == markByController:
		fields = append(fields, "controller", true)
	case want.issue != "":
		fields = append(fields, "issue", want.issue)
	}
	return fields
}

func classValue(high bool) string {
	if high {
		return gatewayClassHigh
	}
	return "none"
}

// sendMark sends ops as one JSON patch of s through the mark client, its first operation a test of
// s's uid, so a Sandbox deleted and made again in between is never written. It sends it once:
// MaxRetries(0) keeps client-go from sending it again on a 429 or a 5xx with Retry-After, and it
// goes through no resend, so the answer, whatever it is, is the writer's. It answers the Sandbox as
// the patch left it.
func (r *Runtime) sendMark(ctx context.Context, s *sandbox, ops []jsonPatchOp) (*sandbox, error) {
	body, err := json.Marshal(append([]jsonPatchOp{{Op: "test", Path: "/metadata/uid", Value: string(s.UID)}}, ops...))
	if err != nil {
		return nil, err
	}
	return markAnswered(r.marks.Patch(types.JSONPatchType).Namespace(r.namespace).Resource(sandboxGVR.Resource).Name(s.Name).
		Body(body).MaxRetries(0).Do(ctx))
}

// readMarkSandbox reads the Sandbox name from the API server through the mark client, never from
// the informer, whose copy may lag a launch's patch: the Sandbox, or false where the API
// server holds none. A row's read is sent once; a launch's (launching) is sent again while the API
// server answers it overloaded (resend), as every read of a launch is, since a read carries no
// mark a later change could leave stale.
func (r *Runtime) readMarkSandbox(ctx context.Context, name string) (*sandbox, bool, error) {
	s, err := resend(ctx, r, "get sandboxes "+name, func() (*sandbox, error) {
		return markAnswered(r.marks.Get().Namespace(r.namespace).Resource(sandboxGVR.Resource).Name(name).MaxRetries(0).Do(ctx))
	})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil, false, nil
	}
	return s, err == nil, err
}

// markAnswered is the Sandbox the API server answered a request of the mark client with, or its
// refusal as the error client-go makes of a Kubernetes Status (rest.Result.Error, which decodes
// it; Raw alone hands back a generic error of the code), or the error that stood for an answer.
func markAnswered(result rest.Result) (*sandbox, error) {
	if err := result.Error(); err != nil {
		return nil, err
	}
	raw, err := result.Raw()
	if err != nil {
		return nil, err
	}
	var u unstructured.Unstructured
	if err := u.UnmarshalJSON(raw); err != nil {
		return nil, fmt.Errorf("decode a Sandbox: %w", err)
	}
	return decodeSandbox(&u)
}

// readMarkRecord is this project's record of issue's gateway class (Store.GatewayClass), read
// after the Sandbox.
func (r *Runtime) readMarkRecord(ctx context.Context, issue string) (runtime.GatewayClass, error) {
	reading, cancel := call(ctx)
	defer cancel()
	gc, err := r.store.GatewayClass(reading, r.project, issue)
	if err != nil {
		return runtime.GatewayClass{}, fmt.Errorf("sandbox runtime: read the gateway class of %s: %w", issue, err)
	}
	return gc, nil
}

// gatewayBoot is the running boot's id, the counter every write of the controller's mark carries
// (gatewayClassBoot): an error until the daemon has told it at its boot (SetGatewayClassBoot), so
// no write of the controller's mark carries counter 0.
func (r *Runtime) gatewayBoot() (int64, error) {
	boot := r.gatewayClassBoot.Load()
	if boot <= 0 {
		return 0, errors.New("the gateway-class boot id is not set: the daemon tells it at its boot (SetGatewayClassBoot), before the controller's mark is written")
	}
	return boot, nil
}

func (r *Runtime) controllerSandboxName() string {
	return SandboxName(claim.ControllerToken(r.project))
}

// WriteGatewayClass makes one write of target's mark, the write of a gateway_class row. It takes
// no pod turn, so a launch that holds the turn never holds it. Each pass reads, in this order:
// target's Sandbox from the API server (issueSandboxName's for an issue key, the controller's, or
// the one named), where none, one being deleted, or one of another uid than target names is gone;
// the key, an issue key itself and a Sandbox name mapped again as the boot maps one
// (sandboxIssueKey), so a record that appeared since is found; and the record of that key after
// the Sandbox. Then it writes by decideMark's rule for the target's kind (writeMark). A Suspended
// Sandbox is written the same way: its template alone, its operatingMode untouched.
//
// A target that names no uid makes no patch: it answers unpinned with the uid read, so every patch
// of a row is fenced to the Sandbox one read pinned. A patch that failed its test is a fresh write
// at once, reading the Sandbox, by the uid read, and the record again; one whose read shows the
// Sandbox as it was before the patch (its uid, resourceVersion and mark) was refused for a reason of
// its own, and answers refused. An overloaded answer is a fresh write after resend's backoff for it
// (Options.BusyBackoff). The whole write, its reads, its raise and its patches with those fresh
// writes, is bounded by markRowBound from its start, or by ctx's deadline where that comes first:
// past it, the write answers refused, its last line having said that a fresh write follows, which
// is then the caller's follow-up at its own pace. So a request that hangs costs a row no more than
// that bound, and a target that keeps answering overloaded holds the queue its row shares with the
// controller's and other Sandboxes' rows (GatewayClassKey) no longer either. Any other refusal, or
// a lost answer, answers refused at once. So does a read of the Sandbox that Kubernetes refused or
// whose answer was lost, the bound's end included, after one Warn line naming the target and the
// answer (markReadFailedLine), so the caller's follow-up comes at its own pace and not at a backoff
// that climbs past the 30 seconds within which a mark follows its record; a read that ctx ended is
// the write's error.
func (r *Runtime) WriteGatewayClass(ctx context.Context, target runtime.GatewayClassTarget) (runtime.GatewayClassWrite, error) {
	if err := target.Validate(); err != nil {
		return runtime.GatewayClassWrite{}, fmt.Errorf("sandbox runtime: %w", err)
	}
	name := target.Sandbox
	switch {
	case target.Controller:
		name = r.controllerSandboxName()
	case target.Issue != "":
		named, err := issueSandboxName(r.project, target.Issue)
		if err != nil {
			return runtime.GatewayClassWrite{}, fmt.Errorf("sandbox runtime: the Sandbox of %s: %w", target.Issue, err)
		}
		name = named
	}
	bounded, cancel := context.WithTimeout(ctx, r.markRowBound)
	defer cancel()
	deadline, _ := bounded.Deadline()
	overloaded := 0
	// fenced is the read whose patch failed its test, until the next read.
	var fenced *sandbox
	for {
		s, found, err := r.readMarkSandbox(bounded, name)
		if err != nil {
			if ctx.Err() != nil {
				return runtime.GatewayClassWrite{}, fmt.Errorf("sandbox runtime: read the Sandbox %s for its gateway-class mark: %w", name, err)
			}
			r.warnMarkReadFailed(name, target, err)
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: target.SandboxUID}, nil
		}
		if gone := r.markGone(s, found, target.SandboxUID); gone != "" {
			r.logMarkGone(name, target.SandboxUID, gone)
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: target.SandboxUID}, nil
		}
		refused := runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: string(s.UID)}
		if target.SandboxUID == "" {
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassUnpinned, SandboxUID: string(s.UID)}, nil
		}
		if fenced != nil && unmoved(fenced, s) {
			return refused, nil
		}
		want, err := r.markWantOf(bounded, target, s)
		if err != nil {
			return r.markRowEnded(ctx, bounded, name, target, refused, err)
		}
		attempt, err := r.writeMark(bounded, s, want)
		if err != nil {
			return r.markRowEnded(ctx, bounded, name, target, refused, err)
		}
		fenced = nil
		switch attempt.outcome {
		case markLanded:
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: string(s.UID)}, nil
		case markUnneeded:
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassNothingToWrite, SandboxUID: string(s.UID)}, nil
		case markGoneAtPatch:
			return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: target.SandboxUID}, nil
		case markFenced:
			if !time.Now().Before(deadline) {
				return refused, nil
			}
			fenced = attempt.sandbox
		case markOverloaded:
			overloaded++
			wait := backoff.Wait(r.busyBackoff, overloaded)
			if !time.Now().Add(wait).Before(deadline) {
				return refused, nil
			}
			if err := backoff.Sleep(ctx, wait); err != nil {
				return runtime.GatewayClassWrite{}, fmt.Errorf("sandbox runtime: the gateway-class write of %s waited out an overloaded answer: %w", name, err)
			}
		default:
			return refused, nil
		}
	}
}

// markGone is why the Sandbox read as s (found false where the API server holds none) is not the
// one a write that names uid is for, or "" where it is: none, one being deleted, one of another uid
// than uid names (none named takes any), or one of another project, which is not this daemon's to
// write.
func (r *Runtime) markGone(s *sandbox, found bool, uid string) string {
	switch {
	case !found:
		return "no Sandbox"
	case s.DeletionTimestamp != nil:
		return "a Sandbox being deleted"
	case uid != "" && string(s.UID) != uid:
		return "another uid, " + string(s.UID)
	case s.Labels[labelProject] != r.project:
		return fmt.Sprintf("a Sandbox of another project (%s=%q)", labelProject, s.Labels[labelProject])
	}
	return ""
}

// unmoved is whether now, a read after a patch over before failed its test, holds the Sandbox as
// before held it: the same uid, resourceVersion and mark, so no write landed in between and the
// refusal was the patch's own.
func unmoved(before, now *sandbox) bool {
	return before.UID == now.UID && before.ResourceVersion == now.ResourceVersion && markOf(before) == markOf(now)
}

// markWantOf is what target wants of its Sandbox s, read after s: rule (c) for the controller,
// and for the controller's Sandbox named by its name; rule (b) for a repository cache's or the
// image probe's Sandbox, and for a Sandbox that maps to no key or to one with no record of this
// project; rule (a), with the record, for a key with one.
func (r *Runtime) markWantOf(ctx context.Context, target runtime.GatewayClassTarget, s *sandbox) (markWant, error) {
	key := target.Issue
	switch {
	case target.Controller || s.Name == r.controllerSandboxName():
		return r.controllerWant()
	case key == "" && (s.Labels[labelProbe] != "" || s.Labels[labelCache] != ""):
		return markWant{rule: markByNoRecord}, nil
	case key == "":
		mapped, err := r.sandboxIssueKey(ctx, s, &issueKeys{})
		if err != nil || mapped == "" {
			return markWant{rule: markByNoRecord}, err
		}
		key = mapped
	}
	return r.issueWant(ctx, key)
}

// controllerWant is what the project controller wants of its pod's template, by rule (c): high at
// the running boot's id, with no record to read.
func (r *Runtime) controllerWant() (markWant, error) {
	boot, err := r.gatewayBoot()
	return markWant{rule: markByController, boot: boot}, err
}

// issueWant is what the issue key wants of its Sandbox's template, read now from its record: rule
// (a), with the record, for a key with one, and rule (b) for a key with no record of this project.
func (r *Runtime) issueWant(ctx context.Context, key string) (markWant, error) {
	gc, err := r.readMarkRecord(ctx, key)
	if err != nil {
		return markWant{}, err
	}
	if !gc.Recorded {
		return markWant{rule: markByNoRecord, issue: key}, nil
	}
	return markWant{rule: markByRecord, issue: key, class: gc}, nil
}

// issueKeys are the exact issue keys a long issue label may stand for: the project's records and
// the issue keys of its shown claims long enough to be hashed into a label (LongClaimIssues), read
// once, when a label first needs them. A scan hands in the records it read already.
type issueKeys struct {
	records map[string]runtime.GatewayClass
	claims  []string
	read    bool
}

// sandboxIssueKey is the exact issue key the issue Sandbox s is of, or "" where none maps: its
// legion.dev/issue label, which holds the exact key for a key of up to 63 characters (labelValue);
// past that, the project's record, then the project's shown claim (a live claim, or a retired
// claim of a tree that is open or still lingers), then the key its Secrets carry
// (annotationIssue), whose labelValue is the label. So a Sandbox of a retired claim whose tree's
// linger ended is mapped by its own Secrets where it still has them, as one of a key no record and
// no claim holds is (dispatch://INFRA-8885 R1: no path reads every claim); a Sandbox released and
// kept Suspended has no Secrets, so it maps to no key. A 63-character key that reads as
// labelValue's hashed form (hashedLabel) is found among the same, and one none of them holds is a
// key with no record either way, which the write treats as a Sandbox that maps to none. The claims
// are read by their project and by a key of at least 63 bytes alone (LongClaimIssues): a shorter
// key's label is the key itself, so only such a key can carry a 63-character label.
func (r *Runtime) sandboxIssueKey(ctx context.Context, s *sandbox, known *issueKeys) (string, error) {
	label := s.Labels[labelIssue]
	if label == "" || !hashedLabel(label) {
		return label, nil
	}
	if !known.read {
		if known.records == nil {
			records, err := r.store.GatewayClasses(ctx, r.project)
			if err != nil {
				return "", fmt.Errorf("sandbox runtime: read the project's gateway classes: %w", err)
			}
			known.records = records
		}
		claims, err := r.store.LongClaimIssues(ctx, r.project, r.dispatchProject, r.now(), maxNameLength)
		if err != nil {
			return "", fmt.Errorf("sandbox runtime: read the long issue keys of the shown claims: %w", err)
		}
		known.claims = claims
		known.read = true
	}
	for key := range known.records {
		if labelValue(key) == label {
			return key, nil
		}
	}
	for _, key := range known.claims {
		if labelValue(key) == label {
			return key, nil
		}
	}
	return r.secretIssueKey(ctx, s, label)
}

// secretIssueKey is the exact issue key a Secret that s owns carries (annotationIssue), whose
// labelValue is label, or "": its provisioning Secret's, else a role Secret's, as LauncherResolver
// reads the key of a role's claim.
func (r *Runtime) secretIssueKey(ctx context.Context, s *sandbox, label string) (string, error) {
	names := []string{secretName(s.Name)}
	for _, role := range r.issueRoles {
		names = append(names, roleSecretName(s.Name, role))
	}
	for _, name := range names {
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("sandbox runtime: read the Secret %s for the issue key of %s: %w", name, s.Name, err)
		}
		key := secret.Annotations[annotationIssue]
		if key != "" && labelValue(key) == label && slices.ContainsFunc(secret.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == s.UID }) {
			return key, nil
		}
	}
	return "", nil
}

// hashedLabel is whether label is the form labelValue gives a key past a label value's 63
// characters (dnsName: a prefix, a dash and eight hex digits of the key's sha256), which holds no
// key exactly. Every other issue label is the exact key it was written from.
func hashedLabel(label string) bool {
	cut := maxNameLength - 1 - hashLength
	if len(label) != maxNameLength || label[cut] != '-' {
		return false
	}
	return strings.Trim(label[cut+1:], "0123456789abcdef") == ""
}

// SetGatewayClassBoot sets bootID as the counter of every later write of the controller's mark:
// the daemon's boot tells it before its listing, so the rows of the gateway-class lane, which runs
// from then on, write the controller's mark at this boot's counter. A bootID not above 0 is an
// error and sets nothing.
func (r *Runtime) SetGatewayClassBoot(bootID int64) error {
	if bootID <= 0 {
		return fmt.Errorf("sandbox runtime: %d is no boot's id", bootID)
	}
	r.gatewayClassBoot.Store(bootID)
	return nil
}

// GatewayClassDifferences is the boot's scan of the project's Sandboxes, once the boot's id is set
// (SetGatewayClassBoot; an error before). It lists the project's Sandboxes and pods through the API
// server, not the informers, which may not have synced yet, and answers, by Sandbox name, one
// target for each Sandbox whose template's mark differs from what its target wants, each naming
// the uid read:
//
//   - the controller's, wherever its template lacks the label or carries a counter below the boot's
//     id;
//   - an issue Sandbox mapped to an exact key with a record (sandboxIssueKey), by its key, where its
//     label differs from the record's class or its counter is above the record's, which a way back
//     and a roll forward that kept the templates' counters leave, and which the row's raise of the
//     record mends (markDecision);
//   - a repository cache's or the image probe's Sandbox, an issue Sandbox that maps to no key, and
//     one that maps to a key with no record of this project, where its template carries the label:
//     by its key where it has one, else by its name.
//
// A Sandbox whose label agrees and whose counter is not above its record's gets none, so an
// unmarked pod of an earlier release is no difference; a Sandbox being deleted gets none either.
// The scan raises no counter and writes nothing. It logs one Warn line for each pod of the project
// whose own label of the key differs from its Sandbox template's, naming the pod, its Sandbox and
// both labels: the daemon may not patch a pod, and Agent Sandbox copies the template's label onto
// it.
func (r *Runtime) GatewayClassDifferences(ctx context.Context) ([]runtime.GatewayClassTarget, error) {
	bootID, err := r.gatewayBoot()
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: %w", err)
	}
	project := metav1.ListOptions{LabelSelector: labelProject + "=" + r.project}
	listed, err := r.sandboxClient().List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: list the project's Sandboxes for their gateway-class marks: %w", err)
	}
	pods, err := r.kube.CoreV1().Pods(r.namespace).List(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: list the project's pods for their gateway-class labels: %w", err)
	}
	records, err := r.store.GatewayClasses(ctx, r.project)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: read the project's gateway classes: %w", err)
	}
	known := &issueKeys{records: records}
	byUID := make(map[types.UID]*sandbox, len(listed.Items))
	type difference struct {
		name   string
		target runtime.GatewayClassTarget
	}
	var differences []difference
	for i := range listed.Items {
		s, err := decodeSandbox(&listed.Items[i])
		if err != nil {
			return nil, err
		}
		byUID[s.UID] = s
		if s.DeletionTimestamp != nil {
			continue
		}
		target, differs, err := r.markDifference(ctx, s, known, bootID)
		if err != nil {
			return nil, err
		}
		if differs {
			target.SandboxUID = string(s.UID)
			differences = append(differences, difference{name: s.Name, target: target})
		}
	}
	slices.SortFunc(differences, func(a, b difference) int { return cmp.Compare(a.name, b.name) })
	targets := make([]runtime.GatewayClassTarget, 0, len(differences))
	for _, d := range differences {
		targets = append(targets, d.target)
	}
	for i := range pods.Items {
		r.warnPodMark(&pods.Items[i], byUID)
	}
	return targets, nil
}

// markDifference is the target of s and whether s is a difference of the boot's scan
// (GatewayClassDifferences).
func (r *Runtime) markDifference(ctx context.Context, s *sandbox, known *issueKeys, bootID int64) (runtime.GatewayClassTarget, bool, error) {
	m := markOf(s)
	byName := runtime.GatewayClassTarget{Sandbox: s.Name}
	switch {
	case s.Name == r.controllerSandboxName():
		return runtime.GatewayClassTarget{Controller: true}, !m.high() || m.seq < bootID, nil
	case s.Labels[labelProbe] != "" || s.Labels[labelCache] != "" || s.Labels[labelIssue] == "":
		return byName, m.labelled, nil
	}
	key, err := r.sandboxIssueKey(ctx, s, known)
	if err != nil || key == "" {
		return byName, m.labelled, err
	}
	byKey := runtime.GatewayClassTarget{Issue: key}
	gc, recorded := known.records[key]
	if !recorded {
		return byKey, m.labelled, nil
	}
	return byKey, !m.agrees(gc.High) || m.seq > gc.Seq, nil
}

// warnPodMark logs pod where its own gateway-class label differs from its Sandbox template's, its
// Sandbox being the one of byUID it is owned by (none, and the pod is no Sandbox's).
func (r *Runtime) warnPodMark(pod *corev1.Pod, byUID map[types.UID]*sandbox) {
	for _, owner := range pod.OwnerReferences {
		s, ok := byUID[owner.UID]
		if !ok {
			continue
		}
		podLabel, podLabelled := pod.Labels[labelGatewayClass]
		m := markOf(s)
		if podLabelled == m.labelled && podLabel == m.label {
			return
		}
		r.log.Warn(markPodLine, "pod", pod.Name, "podUID", string(pod.UID), "sandbox", s.Name,
			"podLabel", labelShown(podLabel, podLabelled), "templateLabel", labelShown(m.label, m.labelled))
		return
	}
}

func labelShown(value string, labelled bool) string {
	if !labelled {
		return "none"
	}
	return strconv.Quote(value)
}
