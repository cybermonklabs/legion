package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const roundSandboxUIDAnnotation = "legion.dev/round-sandbox-uid"
const roundTemplatesAnnotation = "legion.dev/round-templates"

const roundTemplatesKey = "templates.json"

type roundTemplates struct {
	Pod       types.UID             `json:"pod"`
	Previous  podTemplate           `json:"previous"`
	Candidate podTemplate           `json:"candidate"`
	Disks     []volumeClaimTemplate `json:"disks,omitempty"`
}

func (r *Runtime) readRoundTemplates(ctx context.Context, s *sandbox, target types.UID) (*roundTemplates, error) {
	name := s.Annotations[roundTemplatesAnnotation]
	if name == "" {
		return nil, nil
	}
	if !strings.HasPrefix(name, s.Name+"-round-") {
		return nil, fmt.Errorf("sandbox %s names an unrelated template record", s.Name)
	}
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if !ownedBySandbox(secret.OwnerReferences, s.UID) {
		return nil, fmt.Errorf("template record %s belongs to another Sandbox", name)
	}
	var record roundTemplates
	if err := json.Unmarshal(secret.Data[roundTemplatesKey], &record); err != nil {
		return nil, err
	}
	if record.Pod != target || !slices.EqualFunc(record.Disks, s.Spec.VolumeClaimTemplates, sameClaimTemplate) {
		return nil, fmt.Errorf("template record %s no longer matches pod %s and its Sandbox disk", name, target)
	}
	return &record, nil
}

func (r *Runtime) recordRoundTemplates(ctx context.Context, l *launch, s *sandbox, target types.UID, candidate podTemplate) (string, error) {
	name := l.stagedSecretBase + "-templates"
	record, err := json.Marshal(roundTemplates{Pod: target, Previous: s.Spec.PodTemplate, Candidate: candidate, Disks: s.Spec.VolumeClaimTemplates})
	if err != nil {
		return "", err
	}
	secret := corev1.Secret{ObjectMeta: r.secretMeta(s, *l, name), Data: map[string][]byte{roundTemplatesKey: record}}
	_, err = r.kube.CoreV1().Secrets(r.namespace).Create(ctx, &secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		recording := *s
		recording.Annotations = maps.Clone(s.Annotations)
		recording.Annotations[roundTemplatesAnnotation] = name
		stored, readErr := r.readRoundTemplates(ctx, &recording, target)
		if readErr == nil && sameBuiltTemplate(stored.Previous, s.Spec.PodTemplate) && sameBuiltTemplate(stored.Candidate, candidate) {
			err = nil
		} else {
			err = errors.Join(err, readErr)
		}
	}
	return name, err
}

func (r *Runtime) holdRoundSecrets(ctx context.Context, s *sandbox) error {
	base := podSecretBase(s.Name, s.Spec.PodTemplate.Spec)
	if base == s.Name {
		return fmt.Errorf("sandbox %s's candidate has no staged Secrets", s.Name)
	}
	names := []string{secretName(base)}
	for _, role := range templateRoles(s) {
		names = append(names, roleSecretName(base, role))
	}
	for _, name := range names {
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("read staged Secret %s: %w", name, err)
		}
		if !ownedBySandbox(secret.OwnerReferences, s.UID) || secret.DeletionTimestamp != nil {
			return fmt.Errorf("staged Secret %s is not available to Sandbox UID %s", name, s.UID)
		}
	}
	return nil
}

func (r *Runtime) reconcileRoundTemplate(ctx context.Context, s *sandbox, pod *corev1.Pod, target types.UID, record *roundTemplates) (*sandbox, error) {
	if pod.DeletionTimestamp != nil || !r.roundOwnsPod(s, pod) || pod.UID == target {
		return nil, fmt.Errorf("pod %s is not an available successor of %s", pod.UID, target)
	}
	current, err := r.readRoundSandbox(ctx, s, target)
	if err != nil {
		return nil, err
	}
	if current.Annotations[roundTemplatesAnnotation] != s.Annotations[roundTemplatesAnnotation] {
		return nil, fmt.Errorf("the recorded templates of sandbox %s changed before reconciliation", s.Name)
	}
	standing, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return nil, err
	}
	if !r.roundOwnsPod(current, standing) || standing.UID != pod.UID || standing.DeletionTimestamp != nil {
		return nil, fmt.Errorf("pod %s did not remain the successor on sandbox %s", pod.UID, s.Name)
	}
	if builtFromTemplate(standing, current.Spec.PodTemplate) {
		return current, nil
	}
	if record == nil {
		return nil, fmt.Errorf("pod %s does not match the template and no prior template was recorded", pod.UID)
	}
	var restored podTemplate
	switch {
	case builtFromTemplateSpec(standing, record.Previous):
		restored = record.Previous
	case builtFromTemplateSpec(standing, record.Candidate):
		restored = record.Candidate
	default:
		return nil, fmt.Errorf("pod %s was made from neither template of the recorded replacement", pod.UID)
	}
	if err := r.releaseHolds("reconcile the successor of pod " + string(target)); err != nil {
		return nil, err
	}
	restored.Metadata.Labels = carryTemplateKey(restored.Metadata.Labels, current.Spec.PodTemplate.Metadata.Labels, labelGatewayClass)
	restored.Metadata.Annotations = carryTemplateKey(restored.Metadata.Annotations, current.Spec.PodTemplate.Metadata.Annotations, gatewayClassSeqAnnotation)
	return r.patch(ctx, current,
		jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: current.ResourceVersion},
		jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: restored})
}

func carryTemplateKey(into, from map[string]string, key string) map[string]string {
	carried := make(map[string]string, len(into)+1)
	maps.Copy(carried, into)
	if value, held := from[key]; held {
		carried[key] = value
	} else {
		delete(carried, key)
	}
	return carried
}

func (s *sandbox) roundTarget() types.UID {
	if s.UID == "" || s.Annotations[roundSandboxUIDAnnotation] != string(s.UID) {
		return ""
	}
	return types.UID(s.Annotations[roundDisplacedAnnotation])
}

func (r *Runtime) roundSandboxAuthority(s *sandbox) error {
	if s.UID == "" || s.Labels[labelProject] != r.project || s.Labels[labelIssue] == "" || s.DeletionTimestamp != nil || s.mode() != modeRunning {
		return fmt.Errorf("sandbox %s (uid %s) is not a running worker Sandbox of project %s", s.Name, s.UID, r.project)
	}
	return nil
}

func (r *Runtime) roundOwnsPod(s *sandbox, pod *corev1.Pod) bool {
	if pod == nil || pod.Name != s.Name || pod.Namespace != r.namespace ||
		pod.Labels[labelProject] != r.project || pod.Labels[labelIssue] != s.Labels[labelIssue] {
		return false
	}
	ref := metav1.GetControllerOf(pod)
	return ref != nil && ref.APIVersion == sandboxGVR.GroupVersion().String() && ref.Kind == "Sandbox" && ref.Name == s.Name && ref.UID == s.UID
}

func (r *Runtime) markRoundPod(ctx context.Context, judged *sandbox, pod *corev1.Pod) (*sandbox, error) {
	if err := r.roundSandboxAuthority(judged); err != nil {
		return nil, err
	}
	stands, err := r.apiPod(ctx, judged.Name)
	if err != nil {
		return nil, err
	}
	if !r.roundOwnsPod(judged, stands) || stands.UID != pod.UID || stands.DeletionTimestamp != nil || pod.UID == "" {
		return nil, fmt.Errorf("sandbox %s does not hold the project worker pod %s that was judged: %w", judged.Name, pod.UID, runtime.ErrPodGone)
	}
	if err := r.checkScopedDisk(judged); err != nil {
		return nil, err
	}
	if fault := volumeReset(judged, stands); fault != "" {
		return nil, fmt.Errorf("the requested replacement cannot reuse its Sandbox disk: %w (%s)", runtime.ErrScopedVolumeIncompatible, fault)
	}
	if recorded := judged.Annotations[roundSandboxUIDAnnotation]; recorded != "" && judged.roundTarget() != pod.UID {
		return nil, fmt.Errorf("sandbox %s already has a different pending worker replacement", judged.Name)
	}
	if err := r.releaseHolds("record the replacement of pod " + string(pod.UID)); err != nil {
		return nil, err
	}
	annotations := make(map[string]string, len(judged.Annotations)+3)
	for key, value := range judged.Annotations {
		annotations[key] = value
	}
	annotations[roundDisplacedAnnotation] = string(pod.UID)
	annotations[roundSandboxUIDAnnotation] = string(judged.UID)
	annotations[displacedAnnotation] = string(pod.UID)
	delete(annotations, roundTemplatesAnnotation)
	written, err := r.patch(ctx, judged,
		jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: judged.ResourceVersion},
		jsonPatchOp{Op: "add", Path: "/metadata/annotations", Value: annotations})
	if err != nil {
		read, readErr := r.readSandbox(ctx, judged.Name)
		if readErr != nil || read == nil || read.UID != judged.UID || read.roundTarget() != pod.UID ||
			r.roundSandboxAuthority(read) != nil || read.Labels[labelIssue] != judged.Labels[labelIssue] {
			return nil, errors.Join(err, readErr)
		}
		written = read
	}
	r.meanToEndPod(string(pod.UID), "an update round replaced the pod")
	return written, nil
}

func (r *Runtime) readRoundSandbox(ctx context.Context, judged *sandbox, target types.UID) (*sandbox, error) {
	current, err := r.launchRead(ctx, judged)
	if err != nil {
		return nil, err
	}
	if err := r.roundSandboxAuthority(current); err != nil {
		return nil, err
	}
	if current.Labels[labelIssue] != judged.Labels[labelIssue] || current.roundTarget() != target ||
		!slices.EqualFunc(current.Spec.VolumeClaimTemplates, judged.Spec.VolumeClaimTemplates, sameClaimTemplate) {
		return nil, fmt.Errorf("sandbox %s changed its issue, disk or recorded replacement of pod %s", judged.Name, target)
	}
	return current, nil
}

func (r *Runtime) finishRoundTarget(ctx context.Context, judged *sandbox, pod *corev1.Pod, target types.UID) (*sandbox, error) {
	current, err := r.readRoundSandbox(ctx, judged, target)
	if err != nil {
		return nil, err
	}
	standing, err := r.apiPod(ctx, judged.Name)
	if err != nil {
		return nil, err
	}
	if !r.roundOwnsPod(current, standing) || standing.UID != pod.UID || standing.UID == target ||
		standing.DeletionTimestamp != nil || !builtFromTemplateSpec(standing, current.Spec.PodTemplate) {
		return nil, fmt.Errorf("the confirmed successor %s of pod %s no longer stands on its prepared Sandbox", pod.UID, target)
	}
	ops := []jsonPatchOp{
		{Op: "test", Path: "/metadata/resourceVersion", Value: current.ResourceVersion},
		{Op: "remove", Path: "/metadata/annotations/" + labelPatchEscape.Replace(roundSandboxUIDAnnotation)},
	}
	if current.Annotations[roundTemplatesAnnotation] != "" {
		ops = append(ops, jsonPatchOp{Op: "remove", Path: "/metadata/annotations/" + labelPatchEscape.Replace(roundTemplatesAnnotation)})
	}
	return r.patch(ctx, current, ops...)
}

func (r *Runtime) stopRoundRoles(ctx context.Context, s *sandbox, pod *corev1.Pod) error {
	if !r.roundOwnsPod(s, pod) {
		return fmt.Errorf("pod %s is not an owned worker of sandbox %s", pod.UID, s.Name)
	}
	uid := string(pod.UID)
	r.launchers.mu.Lock()
	var tokens []claim.Token
	for token, session := range r.launchers.sessions {
		if session.podUID == uid {
			tokens = append(tokens, token)
		}
	}
	r.launchers.mu.Unlock()
	var stopped []error
	connected := make(map[claim.Role]bool, len(tokens))
	for _, token := range tokens {
		state, ok := r.launchers.state(token, uid)
		if !ok {
			continue
		}
		slot, _ := token.Slot()
		connected[launcherOf(slot)] = true
		if state.Child == nil {
			continue
		}
		if err := r.launchers.stop(ctx, token, uid, r.stopFrame(state.Child.Generation)); err != nil {
			stopped = append(stopped, fmt.Errorf("stop %s's generation %d: %w", token, state.Child.Generation, err))
		}
	}
	if pod.DeletionTimestamp != nil || terminal(pod) {
		return errors.Join(stopped...)
	}
	for _, role := range builtRoles(pod.Spec) {
		status := containerStatus(pod, podContainer(role))
		if connected[role] || status == nil || status.State.Running == nil {
			continue
		}
		name := roleSecretName(podSecretBase(s.Name, pod.Spec), role)
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			stopped = append(stopped, fmt.Errorf("read launcher secret %s: %w", name, err))
		case ownedBySandbox(secret.OwnerReferences, s.UID) && secret.Annotations[launcherPodUIDAnnotation] == uid:
			stopped = append(stopped, fmt.Errorf("launcher of %s is bound to pod %s but is not connected", role, uid))
		}
	}
	return errors.Join(stopped...)
}

func (r *Runtime) workerEvictionDue(ctx context.Context, issue string, token claim.Token, uid types.UID, repo ghrepo.Repository) error {
	if r.checkWorkerEviction == nil {
		return nil
	}
	return r.checkWorkerEviction(ctx, issue, token, string(uid), repo)
}
