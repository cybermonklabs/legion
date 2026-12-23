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

const (
	templateLabelsPath      = "/spec/podTemplate/metadata/labels"
	templateAnnotationsPath = "/spec/podTemplate/metadata/annotations"
)

var (
	markLabelPath   = templateLabelsPath + "/" + labelPatchEscape.Replace(labelGatewayClass)
	markCounterPath = templateAnnotationsPath + "/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation)
)

const (
	markWrittenLine    = "sandbox runtime: wrote the gateway-class mark"
	markRefusedLine    = "sandbox runtime: Kubernetes refused the gateway-class mark's write; a fresh write of the target follows"
	markOverloadedLine = "sandbox runtime: Kubernetes answered the gateway-class mark's write overloaded; a fresh write of the target follows its backoff"
	markLostLine       = "sandbox runtime: the gateway-class mark's write got no answer; a fresh write of the target follows"
	markGoneLine       = "sandbox runtime: the Sandbox the gateway-class write was for is gone"
	markReadFailedLine = "sandbox runtime: the read of the Sandbox for the gateway-class mark's write failed; a fresh write of the target follows"
	markRowEndedLine   = "sandbox runtime: the gateway-class mark's write reached its bound in a store call; a fresh write of the target follows"
	markUnneededLine   = "sandbox runtime: the template already carries the mark the record needs (counter %d)"
	markPodLine        = "sandbox runtime: a pod's gateway-class label differs from its Sandbox template's; the daemon writes no pod, and Agent Sandbox copies the template's label onto it"
)

const markRowAttemptBound = 20 * time.Second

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

func (m templateMark) agrees(high bool) bool {
	if high {
		return m.high()
	}
	return !m.labelled
}

type markRule int

const (
	markByRecord markRule = iota + 1
	markByNoRecord
	markByController
)

type markWant struct {
	rule  markRule
	issue string
	class runtime.GatewayClass
	boot  int64
}

func (w markWant) high() bool {
	switch w.rule {
	case markByController:
		return true
	case markByRecord:
		return w.class.High
	}
	return false
}

func (w markWant) counter() int64 {
	if w.rule == markByController {
		return w.boot
	}
	return w.class.Seq
}

func (w markWant) cause() string {
	if w.rule == markByController {
		return "controller"
	}
	return w.class.Cause()
}

type markOp int

const (
	markNone markOp = iota
	markSet
	markRemove
	markRaise
)

type markWrite struct {
	op   markOp
	high bool
	seq  int64
}

func (w markWrite) value() string {
	if w.op == markSet && w.high {
		return gatewayClassHigh
	}
	return "removed"
}

func (w markWrite) counter() string {
	if w.op == markRemove {
		return "removed"
	}
	return strconv.FormatInt(w.seq, 10)
}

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

type markOutcome int

const (
	markLanded markOutcome = iota + 1
	markUnneeded
	markGoneAtPatch
	markFenced
	markOverloaded
	markRefused
)

type markAttempt struct {
	outcome markOutcome
	sandbox *sandbox
	want    markWant
	answer  error
}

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
	want.class = raised
	return markWrite{op: markSet, high: raised.High, seq: raised.Seq}, want, nil
}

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

func (r *Runtime) logMarkGone(name, uid, found string) {
	r.log.Info(markGoneLine, "sandbox", name, "uid", uid, "found", found)
}

func (r *Runtime) warnMarkReadFailed(name string, target runtime.GatewayClassTarget, err error) {
	r.warnMarkFailed(markReadFailedLine, name, target.SandboxUID, target, err)
}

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

func (r *Runtime) markRowEnded(ctx, bounded context.Context, name string, target runtime.GatewayClassTarget, refused runtime.GatewayClassWrite, err error) (runtime.GatewayClassWrite, error) {
	if bounded.Err() == nil || ctx.Err() != nil {
		return runtime.GatewayClassWrite{}, err
	}
	r.warnMarkFailed(markRowEndedLine, name, refused.SandboxUID, target, err)
	return refused, nil
}

func testFailed(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) || !fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() {
		return false
	}
	details := status.Status().Details
	return details == nil || len(details.Causes) == 0
}

func answered(err error) bool {
	var status apierrors.APIStatus
	return errors.As(err, &status)
}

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

func (r *Runtime) sendMark(ctx context.Context, s *sandbox, ops []jsonPatchOp) (*sandbox, error) {
	body, err := json.Marshal(append([]jsonPatchOp{{Op: "test", Path: "/metadata/uid", Value: string(s.UID)}}, ops...))
	if err != nil {
		return nil, err
	}
	return markAnswered(r.marks.Patch(types.JSONPatchType).Namespace(r.namespace).Resource(sandboxGVR.Resource).Name(s.Name).
		Body(body).MaxRetries(0).Do(ctx))
}

func (r *Runtime) readMarkSandbox(ctx context.Context, name string) (*sandbox, bool, error) {
	s, err := resend(ctx, r, "get sandboxes "+name, func() (*sandbox, error) {
		return markAnswered(r.marks.Get().Namespace(r.namespace).Resource(sandboxGVR.Resource).Name(name).MaxRetries(0).Do(ctx))
	})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil, false, nil
	}
	return s, err == nil, err
}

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

func (r *Runtime) readMarkRecord(ctx context.Context, issue string) (runtime.GatewayClass, error) {
	reading, cancel := call(ctx)
	defer cancel()
	gc, err := r.store.GatewayClass(reading, r.project, issue)
	if err != nil {
		return runtime.GatewayClass{}, fmt.Errorf("sandbox runtime: read the gateway class of %s: %w", issue, err)
	}
	return gc, nil
}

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

func unmoved(before, now *sandbox) bool {
	return before.UID == now.UID && before.ResourceVersion == now.ResourceVersion && markOf(before) == markOf(now)
}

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

func (r *Runtime) controllerWant() (markWant, error) {
	boot, err := r.gatewayBoot()
	return markWant{rule: markByController, boot: boot}, err
}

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

type issueKeys struct {
	records map[string]runtime.GatewayClass
	claims  []string
	read    bool
}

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
