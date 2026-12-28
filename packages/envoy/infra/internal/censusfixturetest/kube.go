package censusfixturetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
)

const (
	jobsPath                 = "/apis/batch/v1/namespaces/census/jobs"
	podsPath                 = "/api/v1/namespaces/census/pods"
	nameAlphabet             = "bcdfghjklmnpqrstvwxz2456789"
	legacyControllerUIDLabel = "controller-uid"
	legacyJobNameLabel       = "job-name"
)

type censusPod struct {
	object   corev1.Pod
	log      string
	scripted bool
}

// SetKubernetesReadStatus makes each read of resource (statefulset or cronjob) answer
// code with the API server's reason for it: NotFound, Forbidden, InternalError and so on.
func (f *Fixture) SetKubernetesReadStatus(resource string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readStatus == nil {
		f.readStatus = map[string]int{}
	}
	f.readStatus[resource] = code
}

// DecodeObject reads a request body as an API server does: client-go sends built-in types as
// protobuf unless its configuration names JSON.
func DecodeObject(r *http.Request, into runtime.Object) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	_, _, err = scheme.Codecs.UniversalDeserializer().Decode(raw, nil, into)
	return err
}
func (f *Fixture) SetJobFailure(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobFailure = reason
}

// SetJobRunning keeps each Job the fixture creates running: no read of it shows a Complete or
// Failed condition.
func (f *Fixture) SetJobRunning() { f.mu.Lock(); defer f.mu.Unlock(); f.jobRunning = true }

// AddPod adds a pod to the census namespace, such as a pod of an ended run that the API still
// lists, whose log is log.
func (f *Fixture) AddPod(pod corev1.Pod, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pod.Namespace = "census"
	f.pods[pod.Name] = &censusPod{object: *pod.DeepCopy(), log: log}
}

// SetControllerUIDLabels makes the fixture's Job registry put the UID of each Job created later
// under exactly keys on its pod template, and so on its pods, and select on the first key. By
// default it puts the UID under batch.kubernetes.io/controller-uid and controller-uid and selects
// on the first, as Kubernetes 1.27 and later do; Kubernetes 1.26 and earlier put it under
// controller-uid alone.
func (f *Fixture) SetControllerUIDLabels(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controllerLabels = slices.Clone(keys)
}

// SetCronJobTTL makes CronJob/nats-census's Job template set ttlSecondsAfterFinished to seconds.
func (f *Fixture) SetCronJobTTL(seconds int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cronTTL = &seconds
}

// AddJob adds job to the census namespace with its one pod, whose log is empty, as another caller
// or the CronJob created it: the fixture's Job registry labels its pod template and pod. ended
// leaves it running when empty; batchv1.JobComplete or batchv1.JobFailed ends it at at as the Job
// controller ends one.
func (f *Fixture) AddJob(job batchv1.Job, ended batchv1.JobConditionType, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	job.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}
	job.Namespace, job.CreationTimestamp = "census", metav1.NewTime(at.Truncate(time.Second))
	pod := f.startJob(&job, false)
	if ended == "" {
		return
	}
	reason := "CompletionsReached"
	if ended == batchv1.JobFailed {
		reason = "BackoffLimitExceeded"
	}
	pod.object.Status.Phase = finish(&job, ended, reason, at)
}

// JobEnded reports whether a Job in the registry has ended.
func (f *Fixture) JobEnded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, job := range f.jobs {
		if _, ended := finishedAt(job); ended {
			return true
		}
	}
	return false
}

// ReplacePods replaces each census pod the Job with uid owns by another pod under the same name,
// labels, owner references and spec, with a UID of its own, as a pod deleted and created again
// under that name, whose log is log.
func (f *Fixture) ReplacePods(uid types.UID, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, pod := range f.pods {
		if !ownedBy(pod.object, uid) {
			continue
		}
		f.replaced++
		replacement := *pod.object.DeepCopy()
		replacement.UID = types.UID(fmt.Sprintf("replacement-%d", f.replaced))
		f.pods[name] = &censusPod{object: replacement, log: log}
	}
}
func selector(w http.ResponseWriter, r *http.Request) (labels.Selector, bool) {
	parsed, err := labels.Parse(r.URL.Query().Get("labelSelector"))
	if err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "unable to parse the label selector: "+err.Error())
		return nil, false
	}
	return parsed, true
}

func (f *Fixture) listJobs(w http.ResponseWriter, r *http.Request) {
	matches, ok := selector(w, r)
	if !ok {
		return
	}
	list := batchv1.JobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "JobList"}, Items: []batchv1.Job{}}
	for _, name := range slices.Sorted(maps.Keys(f.jobs)) {
		if matches.Matches(labels.Set(f.jobs[name].Labels)) {
			list.Items = append(list.Items, *f.jobs[name])
		}
	}
	answer(w, list)
}

func (f *Fixture) createJob(w http.ResponseWriter, r *http.Request) {
	var job batchv1.Job
	if err := DecodeObject(r, &job); err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the Job body does not decode: "+err.Error())
		return
	}
	name := job.Name
	if name == "" && job.GenerateName != "" {
		f.generated++
		name = job.GenerateName + nameSuffix(f.generated)
	}
	if name == "" {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "Job.batch is invalid: metadata.name: Required value: name or generateName is required")
		return
	}
	if problems := append(validation.IsDNS1123Subdomain(name), content.IsLabelValue(name)...); len(problems) > 0 {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, fmt.Sprintf("Job.batch %q is invalid: metadata.name: %s", name, strings.Join(problems, "; ")))
		return
	}
	if f.jobs[name] != nil {
		status(w, http.StatusConflict, metav1.StatusReasonAlreadyExists, fmt.Sprintf("jobs.batch %q already exists", name))
		return
	}
	f.uid++
	job.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}
	job.Name, job.Namespace, job.UID, job.ResourceVersion = name, "census", types.UID(fmt.Sprintf("job-%d", f.uid)), strconv.Itoa(f.uid)
	job.CreationTimestamp = metav1.NewTime(f.now().Truncate(time.Second))
	f.startJob(&job, true)
	if f.holdMove != nil && f.holdMove.job == "" {
		f.holdMove.job = job.UID
		var ended struct {
			Gen   int64  `json:"gen"`
			Phase string `json:"phase"`
		}
		if json.Unmarshal(f.holdMove.ended, &ended) == nil {
			f.holdMove.generation, f.holdMove.phase = ended.Gen, ended.Phase
			if ended.Gen > 1 {
				f.holdMove.generation, f.holdMove.phase = ended.Gen-1, "prepare"
				f.holdEvents = append(f.holdEvents, HoldEvent{Job: job.UID, Generation: ended.Gen - 1, Phase: "prepare"})
			}
		}
	}
	f.effects.Jobs++
	reply(w, http.StatusCreated, job)
}

func (f *Fixture) startJob(job *batchv1.Job, scripted bool) *censusPod {
	uid := string(job.UID)
	if job.Spec.Template.Labels == nil {
		job.Spec.Template.Labels = map[string]string{}
	}
	keys := f.controllerLabels
	if keys == nil {
		keys = []string{batchv1.ControllerUidLabel, legacyControllerUIDLabel}
	}
	for _, key := range keys {
		job.Spec.Template.Labels[key] = uid
	}
	job.Spec.Template.Labels[batchv1.JobNameLabel] = job.Name
	job.Spec.Template.Labels[legacyJobNameLabel] = job.Name
	if len(keys) > 0 {
		job.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{keys[0]: uid}}
	}
	started := job.CreationTimestamp
	job.Status = batchv1.JobStatus{Active: 1, StartTime: &started}
	f.jobs[job.Name] = job
	f.generated++
	controller := true
	pod := &censusPod{scripted: scripted, object: corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name: job.Name + "-" + nameSuffix(f.generated), Namespace: "census", UID: types.UID("pod-" + uid), CreationTimestamp: started, Labels: maps.Clone(job.Spec.Template.Labels),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID, Controller: &controller, BlockOwnerDeletion: &controller}},
		},
		Spec:   *job.Spec.Template.Spec.DeepCopy(),
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}}
	f.pods[pod.object.Name] = pod
	return pod
}

func nameSuffix(n int) string {
	suffix := []byte("bbbbb")
	for i := len(suffix) - 1; i >= 0 && n > 0; i-- {
		suffix[i] = nameAlphabet[n%len(nameAlphabet)]
		n /= len(nameAlphabet)
	}
	return string(suffix)
}

func (f *Fixture) readJob(w http.ResponseWriter, name string) {
	job := f.jobs[name]
	if job == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("jobs.batch %q not found", name))
		return
	}
	if !f.jobRunning && len(job.Status.Conditions) == 0 {
		f.end(job)
	}
	answer(w, job)
}

func (f *Fixture) end(job *batchv1.Job) {
	condition, reason := batchv1.JobComplete, "CompletionsReached"
	if f.jobFailure != "" {
		condition, reason = batchv1.JobFailed, f.jobFailure
	}
	phase := finish(job, condition, reason, f.now())
	for _, pod := range f.pods {
		if ownedBy(pod.object, job.UID) {
			pod.object.Status.Phase = phase
		}
	}
	if f.holdMove != nil && job.UID == f.holdMove.job {
		var ended struct {
			Gen   int64  `json:"gen"`
			Phase string `json:"phase"`
		}
		_ = json.Unmarshal(f.holdMove.ended, &ended)
		f.holdMove.generation, f.holdMove.phase = ended.Gen, ended.Phase
		f.noteHold(f.holdMove.ended, false)
		f.holdMove.finished = true
	}
}

func finish(job *batchv1.Job, condition batchv1.JobConditionType, reason string, at time.Time) corev1.PodPhase {
	now := metav1.NewTime(at)
	if condition == batchv1.JobFailed {
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
		}
		job.Status.Active, job.Status.Failed = 0, 1
		return corev1.PodFailed
	}
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
		{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, Reason: reason, LastProbeTime: now, LastTransitionTime: now},
	}
	job.Status.Active, job.Status.Succeeded, job.Status.CompletionTime = 0, 1, &now
	return corev1.PodSucceeded
}

func finishedAt(job *batchv1.Job) (time.Time, bool) {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return condition.LastTransitionTime.Time, true
		}
	}
	return time.Time{}, false
}

func (f *Fixture) markDeleting(job *batchv1.Job) {
	now, zero := metav1.NewTime(f.now()), int64(0)
	job.DeletionTimestamp, job.DeletionGracePeriodSeconds = &now, &zero
	job.Finalizers = append(job.Finalizers, metav1.FinalizerDeleteDependents)
}

func (f *Fixture) collect() {
	for _, name := range slices.Sorted(maps.Keys(f.jobs)) {
		job := f.jobs[name]
		if job.DeletionTimestamp == nil {
			continue
		}
		owned := false
		for podName, pod := range f.pods {
			if ownedBy(pod.object, job.UID) {
				delete(f.pods, podName)
				owned = true
			}
		}
		if !owned {
			delete(f.jobs, name)
		}
	}
	now := f.now()
	for _, job := range f.jobs {
		at, finished := finishedAt(job)
		if finished && job.DeletionTimestamp == nil && job.Spec.TTLSecondsAfterFinished != nil && !now.Before(at.Add(time.Duration(*job.Spec.TTLSecondsAfterFinished)*time.Second)) {
			f.markDeleting(job)
		}
	}
}

func ownedBy(pod corev1.Pod, uid types.UID) bool {
	for _, owner := range pod.OwnerReferences {
		if owner.UID == uid {
			return true
		}
	}
	return false
}

func (f *Fixture) deleteJob(w http.ResponseWriter, r *http.Request, name string) {
	job := f.jobs[name]
	if job == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("jobs.batch %q not found", name))
		return
	}
	var options metav1.DeleteOptions
	body, err := io.ReadAll(r.Body)
	if err == nil && len(body) > 0 {
		_, _, err = scheme.Codecs.UniversalDeserializer().Decode(body, nil, &options)
	}
	if err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the DeleteOptions body does not decode: "+err.Error())
		return
	}
	if options.Preconditions != nil && options.Preconditions.UID != nil && *options.Preconditions.UID != job.UID {
		status(w, http.StatusConflict, metav1.StatusReasonConflict, fmt.Sprintf("Operation cannot be fulfilled on jobs.batch %q: Precondition failed: UID in precondition: %s, UID in object meta: %s", name, *options.Preconditions.UID, job.UID))
		return
	}
	if job.DeletionTimestamp != nil {
		answer(w, job)
		return
	}
	propagation := metav1.DeletePropagationOrphan
	if options.PropagationPolicy != nil {
		propagation = *options.PropagationPolicy
	}
	f.effects.Deletes++
	if propagation == metav1.DeletePropagationForeground {
		f.markDeleting(job)
		answer(w, job)
		return
	}
	delete(f.jobs, name)
	for podName, pod := range f.pods {
		if !ownedBy(pod.object, job.UID) {
			continue
		}
		if propagation == metav1.DeletePropagationBackground {
			delete(f.pods, podName)
		} else {
			pod.object.OwnerReferences = slices.DeleteFunc(pod.object.OwnerReferences, func(owner metav1.OwnerReference) bool { return owner.UID == job.UID })
		}
	}
	answer(w, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess, Details: &metav1.StatusDetails{Name: name, Group: "batch", Kind: "jobs", UID: job.UID}})
}

func (f *Fixture) readPod(w http.ResponseWriter, name string) {
	pod := f.pods[name]
	if pod == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("pods %q not found", name))
		return
	}
	answer(w, pod.object)
}

func (f *Fixture) listPods(w http.ResponseWriter, r *http.Request) {
	matches, ok := selector(w, r)
	if !ok {
		return
	}
	list := corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{}}
	for _, name := range slices.Sorted(maps.Keys(f.pods)) {
		if matches.Matches(labels.Set(f.pods[name].object.Labels)) {
			list.Items = append(list.Items, f.pods[name].object)
		}
	}
	answer(w, list)
}

func (f *Fixture) podLog(w http.ResponseWriter, r *http.Request, name string) {
	pod := f.pods[name]
	if pod == nil {
		status(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("pods %q not found", name))
		return
	}
	container := r.URL.Query().Get("container")
	if container == "" && len(pod.object.Spec.Containers) != 1 {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, fmt.Sprintf("a container name must be specified for pod %s", name))
		return
	}
	if container != "" && !slices.ContainsFunc(pod.object.Spec.Containers, func(c corev1.Container) bool { return c.Name == container }) {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, fmt.Sprintf("container %s is not valid for pod %s", container, name))
		return
	}
	log := pod.log
	if pod.scripted {
		log = f.log
		if log == "" {
			log = f.machineLog()
		}
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, log)
}
func status(w http.ResponseWriter, code int, reason metav1.StatusReason, message string) {
	reply(w, code, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Message: message, Reason: reason, Code: int32(code)})
}
func reasonFor(code int) metav1.StatusReason {
	switch code {
	case http.StatusBadRequest:
		return metav1.StatusReasonBadRequest
	case http.StatusUnauthorized:
		return metav1.StatusReasonUnauthorized
	case http.StatusForbidden:
		return metav1.StatusReasonForbidden
	case http.StatusNotFound:
		return metav1.StatusReasonNotFound
	case http.StatusConflict:
		return metav1.StatusReasonConflict
	case http.StatusTooManyRequests:
		return metav1.StatusReasonTooManyRequests
	case http.StatusServiceUnavailable:
		return metav1.StatusReasonServiceUnavailable
	default:
		return metav1.StatusReasonInternalError
	}
}
