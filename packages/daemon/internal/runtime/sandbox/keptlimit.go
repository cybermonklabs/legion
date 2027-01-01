package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const keptVolumeLimitReason = "KeptVolumeLimitReached"

const keptLimitComponent = "legion-daemon"

const (
	keptRefusedAnnotation     = "legion.dev/kept-volume-refused"
	keptRefusalToldAnnotation = "legion.dev/kept-volume-refusal-told"
)

const keptCreateSettles = time.Minute

// KeptVolumes is a project's count of issue Sandboxes that own a kept claim, read from the
// daemon's Sandbox store, beside the configured limit (nil: no limit) and the number of times
// this process refused a kept claim because the count was at the limit: a new issue Sandbox
// made with a pod-owned disk, or a wait of a launch under codex_issues.
type KeptVolumes struct {
	Claims   int
	Limit    *int
	Refusals int64
}

type keptRefusal struct {
	count, limit int
}

func (k keptRefusal) record() string { return strconv.Itoa(k.count) + "/" + strconv.Itoa(k.limit) }

func readKeptRefusal(record string) keptRefusal {
	count, limit, _ := strings.Cut(record, "/")
	var read keptRefusal
	read.count, _ = strconv.Atoi(count)
	read.limit, _ = strconv.Atoi(limit)
	return read
}

func limitsKept(m *MicroVM) bool { return m != nil && m.KeepVolume && m.KeepVolumeLimit != nil }

func (r *Runtime) limitsKeptVolumes() bool { return limitsKept(r.sandboxConfig.MicroVM) }

func refusedKept(s *sandbox) bool { return s.Annotations[keptRefusedAnnotation] != "" }

func storedRefusedKept(u *unstructured.Unstructured) bool {
	return u.GetAnnotations()[keptRefusedAnnotation] != ""
}

func (l launch) keptRecord() map[string]string {
	if l.keptRefusal == nil {
		return nil
	}
	return map[string]string{keptRefusedAnnotation: l.keptRefusal.record()}
}

func (r *Runtime) limitExisting(l *launch, s *sandbox) {
	if r.limitsKeptVolumes() && l.keepsVolume() && refusedKept(s) {
		l.keptLimited = true
	}
}

func (r *Runtime) takeKeptTurn(ctx context.Context, issue string) (func(), error) {
	release := func() { <-r.keptTurn }
	select {
	case r.keptTurn <- struct{}{}:
		return release, nil
	default:
	}
	r.log.Info("sandbox runtime: waiting for the project's turn to count its kept volumes and create the issue's Sandbox", "issue", issue)
	select {
	case r.keptTurn <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the project's turn to count its kept volumes: %w", ctx.Err())
	}
}

func (r *Runtime) keptCreateTurn(ctx context.Context, l *launch, replacing *sandbox) (func(), error) {
	if !r.limitsKeptVolumes() || !l.keepsVolume() {
		return func() {}, nil
	}
	release, err := r.takeKeptTurn(ctx, l.spec.Issue)
	if err != nil {
		return nil, err
	}
	decided := false
	defer func() {
		if !decided {
			release()
		}
	}()
	if err := r.decideKept(ctx, l, replacing); err != nil {
		return nil, err
	}
	decided = true
	return release, nil
}

func (r *Runtime) decideKept(ctx context.Context, l *launch, replacing *sandbox) error {
	if replacing != nil && ownsKeptVolume(replacing) {
		return nil
	}
	limit := *r.sandboxConfig.MicroVM.KeepVolumeLimit
	for {
		listed := r.clock.Now()
		count, err := r.countKeptVolumes(ctx, l.name, listed)
		if err != nil {
			return err
		}
		refusal := keptRefusal{count: count, limit: limit}
		if count >= limit {
			if l.spec.KeepIssueVolume {
				return r.keptVolumesFull(l.spec.Issue, refusal)
			}
			l.keptLimited, l.keptRefusal = true, &refusal
			return nil
		}
		if !listed.Before(r.keptSettledAfter) {
			r.forgetKeptWait(l.spec.Issue)
			return nil
		}
		wait := r.keptSettledAfter.Sub(r.clock.Now())
		if wait <= 0 {
			continue
		}
		r.log.Info("sandbox runtime: the daemon started less than a minute ago, and a kept Sandbox create that an earlier daemon sent can still land, so the launch waits for that minute to end before it counts the project's kept volumes again",
			"issue", l.spec.Issue, "kept", count, "limit", limit, "until", r.keptSettledAfter)
		if err := r.clock.Sleep(ctx, wait); err != nil {
			return fmt.Errorf("wait for kept Sandbox creates an earlier daemon sent to settle: %w", err)
		}
	}
}

type keptListing struct{ kept, deleting bool }

func (r *Runtime) countKeptVolumes(ctx context.Context, self string, listed time.Time) (int, error) {
	reading, cancel := call(ctx)
	defer cancel()
	list, err := r.sandboxClient().List(reading, metav1.ListOptions{LabelSelector: labelProject + "=" + r.project})
	if err != nil {
		return 0, fmt.Errorf("count the project's Sandboxes that own a kept volume: %w", err)
	}
	count := 0
	seen := map[string]keptListing{}
	for i := range list.Items {
		item := &list.Items[i]
		kept := storedOwnsKeptVolume(item)
		if kept {
			count++
		}
		seen[item.GetName()] = keptListing{kept: kept, deleting: item.GetDeletionTimestamp() != nil}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, until := range r.keptUnsettled {
		listing, ok := seen[name]
		switch {
		case ok && !listing.deleting, !listed.Before(until):
			delete(r.keptUnsettled, name)
		case name == self, listing.kept:
		default:
			count++
		}
	}
	return count, nil
}

func (r *Runtime) reserveKept(l launch) {
	if !r.limitsKeptVolumes() || !l.keepsVolume() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keptUnsettled == nil {
		r.keptUnsettled = map[string]time.Time{}
	}
	r.keptUnsettled[l.name] = r.clock.Now().Add(keptCreateSettles)
}

func createMayLand(err error) bool {
	var created *createAnswer
	if !errors.As(err, &created) {
		return false
	}
	code, answered := statusCode(err)
	return !answered || code >= http.StatusInternalServerError || code == http.StatusRequestTimeout || apierrors.IsAlreadyExists(err)
}

func statusCode(err error) (int32, bool) {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return 0, false
	}
	return status.Status().Code, true
}

func refusedForGood(err error) bool {
	code, answered := statusCode(err)
	return answered && code >= http.StatusBadRequest && code < http.StatusInternalServerError &&
		code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

func (r *Runtime) keptVolumesFull(issue string, refusal keptRefusal) error {
	err := fmt.Errorf("project %s: issue %s, under codex_issues, needs a kept volume for its Codex workspace, and %d issue Sandboxes own one, at the limit of %d: %w",
		r.dispatchProject, issue, refusal.count, refusal.limit, supervise.ErrLaunchWaits)
	r.mu.Lock()
	told := r.keptWaits[issue]
	if r.keptWaits == nil {
		r.keptWaits = map[string]bool{}
	}
	r.keptWaits[issue] = true
	r.mu.Unlock()
	if !told {
		r.keptRefusals.Add(1)
		r.log.Warn("sandbox runtime: the project's kept volumes are at their limit, so the issue's launch waits for a kept volume its Codex workspace needs",
			"reason", keptVolumeLimitReason, "project", r.dispatchProject, "issue", issue, "kept", refusal.count, "limit", refusal.limit)
	}
	return err
}

func (r *Runtime) forgetKeptWait(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.keptWaits, issue)
}

func (r *Runtime) startTelling(uid types.UID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keptTold[uid] {
		return false
	}
	if r.keptTold == nil {
		r.keptTold = map[types.UID]bool{}
	}
	r.keptTold[uid] = true
	return true
}

func (r *Runtime) tellKeptRefusal(ctx context.Context, issue string, s *sandbox) {
	record := s.Annotations[keptRefusedAnnotation]
	if record == "" || s.Annotations[keptRefusalToldAnnotation] != "" || !r.startTelling(s.UID) {
		return
	}
	refusal := readKeptRefusal(record)
	r.keptRefusals.Add(1)
	r.log.Warn("sandbox runtime: the project's kept volumes are at their limit, so the issue's new Sandbox gets a pod-owned disk",
		"reason", keptVolumeLimitReason, "project", r.dispatchProject, "issue", issue, "sandbox", s.Name, "uid", s.UID,
		"kept", refusal.count, "limit", refusal.limit)
	go r.recordKeptRefusal(context.WithoutCancel(ctx), issue, refusal, s.Name, s.UID, r.clock.Now())
}

func keptRefusalEvent(name string, uid types.UID) string { return name + "." + string(uid) }

func (r *Runtime) recordKeptRefusal(ctx context.Context, issue string, refusal keptRefusal, name string, uid types.UID, at time.Time) {
	when := metav1.NewTime(at)
	event := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name: keptRefusalEvent(name, uid), Namespace: r.namespace,
			Labels: map[string]string{labelProject: r.project},
		},
		InvolvedObject: corev1.ObjectReference{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Namespace: r.namespace, Name: name, UID: uid,
		},
		Reason: keptVolumeLimitReason,
		Message: fmt.Sprintf("project %s: issue %s gets a pod-owned disk, which ends with its pod: %d issue Sandboxes own a kept volume, at the limit of %d",
			r.dispatchProject, issue, refusal.count, refusal.limit),
		Type:           corev1.EventTypeWarning,
		Source:         corev1.EventSource{Component: keptLimitComponent},
		FirstTimestamp: when, LastTimestamp: when, Count: 1,
	}
	writing, cancel := call(ctx)
	_, err := r.kube.CoreV1().Events(r.namespace).Create(writing, event, metav1.CreateOptions{})
	cancel()
	if err != nil && !apierrors.IsAlreadyExists(err) {
		r.log.Warn("sandbox runtime: could not record the kept volume limit's Event on the Sandbox",
			"reason", keptVolumeLimitReason, "project", r.dispatchProject, "issue", issue, "sandbox", name, "err", err)
		if !refusedForGood(err) {
			return
		}
	}
	told := at.UTC().Format(time.RFC3339)
	marking, cancel := call(ctx)
	defer cancel()
	if _, err := r.annotate(marking, &sandbox{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid}}, map[string]*string{keptRefusalToldAnnotation: &told}); err != nil {
		r.log.Warn("sandbox runtime: could not record on the Sandbox that the kept volume limit's refusal is told, so a later daemon tells it again",
			"reason", keptVolumeLimitReason, "project", r.dispatchProject, "issue", issue, "sandbox", name, "err", err)
	}
}

// KeptVolumes reads the project's issue Sandboxes that own a kept claim from the daemon's
// Sandbox store; it answers false where the project keeps no issue volume and no issue
// Sandbox owns a kept claim.
func (r *Runtime) KeptVolumes() (KeptVolumes, bool) {
	m := r.sandboxConfig.MicroVM
	if m == nil || r.sandboxes == nil {
		return KeptVolumes{}, false
	}
	claims := 0
	for _, item := range r.sandboxes.GetStore().List() {
		if u, ok := item.(*unstructured.Unstructured); ok && storedOwnsKeptVolume(u) {
			claims++
		}
	}
	if !m.KeepVolume && claims == 0 {
		return KeptVolumes{}, false
	}
	return KeptVolumes{Claims: claims, Limit: m.KeepVolumeLimit, Refusals: r.keptRefusals.Load()}, true
}
