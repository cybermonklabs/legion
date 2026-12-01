package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// The minter auditor as the deployment's cluster-grants/ declares it (its
// cluster-grants/mintersauditor.go, pull request #7449): the suspended CronJob minters-auditor in
// namespace envoy-minters-audit, whose one pod runs operator-token-minters.sh, and from which a
// hold creates one Job for each run.
const (
	mintersAuditorNamespace = "envoy-minters-audit"
	mintersAuditorCronJob   = "minters-auditor"
	// jobNameLabel is the label the Job controller sets on each pod of a Job, to the Job's name.
	jobNameLabel = "batch.kubernetes.io/job-name"
	// instantiateAnnotation marks a Job created from a CronJob by hand, as kubectl create job
	// --from=cronjob/<name> marks it.
	instantiateAnnotation = "cronjob.kubernetes.io/instantiate"
)

// The bound on the run: the preflight reads the Job every mintersAuditorPoll until it finishes, for
// at most mintersAuditorBound.
const (
	mintersAuditorPoll  = 10 * time.Second
	mintersAuditorBound = 30 * time.Minute
)

// runMinterAuditor runs the minter auditor for the preflight (§3a, "How the preflight reads it") and
// returns its report, read from the run pod's log (reportOfLog), with the name a finding gives it
// and the check's exit code. On client, the operator's (the ServiceAccount
// envoy-operator/envoy-operator), in namespace envoy-minters-audit, it makes exactly the calls the
// deployment's Role minters-auditor-job-read grants that account: it gets the CronJob
// minters-auditor; creates the Job job from it, as `kubectl create job
// --from=cronjob/minters-auditor <job>` does (jobFromCronJob); gets the Job, every
// mintersAuditorPoll, until it finishes; lists the run's pods by the label jobNameLabel=<job>, raw,
// whose items carry each pod's spec and status (so it gets no pod, and creates none: the Job
// controller does); and gets the one run pod's log. A label alone proves nothing, since whoever may
// create a pod there may set it, so it refuses the run unless exactly one listed pod has a
// controller ownerReference to the Job's UID, and no other pod is listed, naming each one that is
// not the Job's; and it refuses that pod unless it is in the pinned form (judgePod), bound to the
// live CronJob's image and environment, naming each field that is not. A finished Job, complete or
// failed, is read alike, since the check exits 1 on a finding and the CronJob's backoffLimit of 0
// fails the Job on that: the pod's container must have terminated, with 0 or 1, the exits after
// which the auditor's entrypoint prints the report (runExit). Only then does it read the log. A
// CronJob, a Job or a list it cannot read, a Job it cannot create or that does not finish within
// mintersAuditorBound, a container that has not terminated or exited with another code, and a log
// with no report are UNKNOWN, naming the Job and its state.
func runMinterAuditor(ctx context.Context, client kubernetes.Interface, wait func(context.Context, time.Duration) error, job string) ([]byte, string, int32, error) {
	ns := mintersAuditorNamespace
	name := ns + "/" + job
	cron, err := client.BatchV1().CronJobs(ns).Get(ctx, mintersAuditorCronJob, metav1.GetOptions{})
	if err != nil {
		return nil, "", 0, unknownf(StepPreflight, err, "read CronJob %s/%s, the minter auditor", ns, mintersAuditorCronJob)
	}
	form, err := cronJobForm(cron)
	if err != nil {
		return nil, "", 0, err
	}
	created, err := client.BatchV1().Jobs(ns).Create(ctx, jobFromCronJob(cron, job), metav1.CreateOptions{})
	if err != nil {
		return nil, "", 0, unknownf(StepPreflight, err, "create Job %s from CronJob %s/%s", name, ns, mintersAuditorCronJob)
	}
	finished, err := awaitJob(ctx, client, wait, job, created.UID)
	if err != nil {
		return nil, "", 0, err
	}
	// The list is read as JSON, raw, so the pinned form's judgement sees every key the API server
	// writes, a field the linked client does not know among them.
	raw, err := client.CoreV1().RESTClient().Get().Namespace(ns).Resource("pods").
		Param("labelSelector", jobNameLabel+"="+job).SetHeader("Accept", "application/json").DoRaw(ctx)
	if err != nil {
		return nil, "", 0, unknownf(StepPreflight, err, "list the pods of Job %s", name)
	}
	pod, err := runPod(raw, job, created.UID)
	if err != nil {
		return nil, "", 0, err
	}
	if faults := judgePod(form, pod.Spec); len(faults) > 0 {
		return nil, "", 0, refusef(StepPreflight, "the minter auditor's pod %s/%s of Job %s is not in the pinned form (the deployment's cluster-grants/mintersauditor.go at f8b3b79c06fc, bound to CronJob %s/%s's image and environment), so its log is not read: %s",
			ns, pod.Metadata.Name, name, ns, mintersAuditorCronJob, strings.Join(faults, "; "))
	}
	exit, err := runExit(pod, finished)
	if err != nil {
		return nil, "", 0, err
	}
	log, err := client.CoreV1().Pods(ns).GetLogs(pod.Metadata.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		return nil, "", 0, unknownf(StepPreflight, err, "read the minter report of Job %s, the log of pod %s/%s", name, ns, pod.Metadata.Name)
	}
	report, ok := reportOfLog(log)
	if !ok {
		return nil, "", 0, unknownf(StepPreflight, nil, "the log of pod %s/%s of Job %s holds no line that is exactly \"{\", where the auditor's entrypoint prints the minter report after the check's own lines", ns, pod.Metadata.Name, name)
	}
	return report, "of Job " + name, exit, nil
}

// reportOfLog is the report in log, the run pod's log as the auditor's entrypoint writes it
// (cybermonklabs/legion#5667, operator-token-minters/entrypoint.sh): the check's own lines (PASS,
// FINDING, UNKNOWN and the rest), then the report as jq prints it, `cat "$MINTERS_AUDITOR_REPORT"`.
// The report runs from the log's last line that is exactly "{" to its end; the lines before it are
// never read as the report. ok is false for a log with no such line.
func reportOfLog(log []byte) ([]byte, bool) {
	lines := bytes.Split(log, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if string(lines[i]) == "{" {
			return bytes.Join(lines[i:], []byte("\n")), true
		}
	}
	return nil, false
}

// runExit is the check's exit code in pod, the run's, which Job j ran: its one container must have
// terminated, with 0 (no finding) or 1 (a finding), after which the auditor's entrypoint has
// printed the report. A container with no status or not terminated, and any other code (2, the
// check's or the entrypoint's UNKNOWN, after which no report is trusted), are UNKNOWN, naming the
// code or the state and the Job's.
func runExit(pod listedPod, j *batchv1.Job) (int32, error) {
	where := fmt.Sprintf("pod %s/%s of Job %s/%s", mintersAuditorNamespace, pod.Metadata.Name, mintersAuditorNamespace, j.Name)
	containers, _ := pod.Spec["containers"].([]any)
	container, _ := containers[0].(map[string]any)
	containerName, _ := container["name"].(string)
	for _, s := range pod.Status.ContainerStatuses {
		if s.Name != containerName {
			continue
		}
		t := s.State.Terminated
		switch {
		case t == nil:
			return 0, unknownf(StepPreflight, nil, "the container %s of %s has not terminated (%s), so its log holds no report: the Job is %s", containerName, where, containerState(s.State), jobState(j))
		case t.ExitCode != 0 && t.ExitCode != 1:
			return 0, unknownf(StepPreflight, nil, "the container %s of %s exited %d (%s), where the check exits 0 with no finding and 1 with findings, each with its report: the Job is %s", containerName, where, t.ExitCode, t.Reason, jobState(j))
		}
		return t.ExitCode, nil
	}
	return 0, unknownf(StepPreflight, nil, "%s holds no status of its container %s: the Job is %s", where, containerName, jobState(j))
}

// containerState is s as a finding names it.
func containerState(s corev1.ContainerState) string {
	switch {
	case s.Waiting != nil:
		return "waiting: " + s.Waiting.Reason
	case s.Running != nil:
		return "running since " + s.Running.StartedAt.UTC().Format(time.RFC3339)
	}
	return "no state"
}

// cronJobForm is the pinned form's binding to cron: its pod template's one container's image and
// environment, each entry by its name and value. A template of another count of containers, or an
// entry that takes its value from elsewhere, is UNKNOWN: the pinned form binds neither.
func cronJobForm(cron *batchv1.CronJob) (podForm, error) {
	where := cron.Namespace + "/" + cron.Name
	containers := cron.Spec.JobTemplate.Spec.Template.Spec.Containers
	if len(containers) != 1 {
		return podForm{}, unknownf(StepPreflight, nil, "CronJob %s's pod template holds %d containers, where the pinned form takes one", where, len(containers))
	}
	form := podForm{image: containers[0].Image, env: make([]envPair, len(containers[0].Env))}
	for i, e := range containers[0].Env {
		if e.ValueFrom != nil {
			return podForm{}, unknownf(StepPreflight, nil, "CronJob %s's container env[%d] %s takes valueFrom, where the pinned form takes each value by itself", where, i, e.Name)
		}
		form.env[i] = envPair{e.Name, e.Value}
	}
	return form, nil
}

// jobFromCronJob is the Job job as `kubectl create job --from=cronjob/<name> <job>` makes it from
// cron: the CronJob's jobTemplate, its labels, its annotations beside
// cronjob.kubernetes.io/instantiate: manual, and a controller ownerReference to the CronJob, with
// no blockOwnerDeletion, which would need an update of the CronJob.
func jobFromCronJob(cron *batchv1.CronJob, job string) *batchv1.Job {
	annotations := map[string]string{instantiateAnnotation: "manual"}
	maps.Copy(annotations, cron.Spec.JobTemplate.Annotations)
	return &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: batchv1.SchemeGroupVersion.String(), Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Name:        job,
			Namespace:   cron.Namespace,
			Annotations: annotations,
			Labels:      cron.Spec.JobTemplate.Labels,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: batchv1.SchemeGroupVersion.String(),
				Kind:       "CronJob",
				Name:       cron.Name,
				UID:        cron.UID,
				Controller: new(true),
			}},
		},
		Spec: cron.Spec.JobTemplate.Spec,
	}
}

// awaitJob gets the Job job until it finishes, complete or failed, and returns it; a Job that has
// not finished at mintersAuditorBound is UNKNOWN naming the Job and its state. A Job of another UID
// than uid, the one created, is refused: it is not this run.
func awaitJob(ctx context.Context, client kubernetes.Interface, wait func(context.Context, time.Duration) error, job string, uid types.UID) (*batchv1.Job, error) {
	name := mintersAuditorNamespace + "/" + job
	for polls := 0; ; polls++ {
		j, err := client.BatchV1().Jobs(mintersAuditorNamespace).Get(ctx, job, metav1.GetOptions{})
		if err != nil {
			return nil, unknownf(StepPreflight, err, "read Job %s", name)
		}
		if j.UID != uid {
			return nil, refusef(StepPreflight, "Job %s is uid %s, not the run this preflight created (uid %s)", name, j.UID, uid)
		}
		for _, c := range j.Status.Conditions {
			if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) {
				return j, nil
			}
		}
		if time.Duration(polls)*mintersAuditorPoll >= mintersAuditorBound {
			return nil, unknownf(StepPreflight, nil, "Job %s did not finish within %s: %s", name, mintersAuditorBound, jobState(j))
		}
		if err := wait(ctx, mintersAuditorPoll); err != nil {
			return nil, err
		}
	}
}

// jobState is j's state as a finding names it: its pods' counts and each condition that holds.
func jobState(j *batchv1.Job) string {
	state := fmt.Sprintf("active %d, succeeded %d, failed %d", j.Status.Active, j.Status.Succeeded, j.Status.Failed)
	for _, c := range j.Status.Conditions {
		if c.Status == corev1.ConditionTrue {
			state += fmt.Sprintf("; %s (%s: %s)", c.Type, c.Reason, c.Message)
		}
	}
	return state
}

// listedPod is one item of the raw pod list: its name and ownerReferences, its spec as raw JSON,
// every key kept, and its containers' statuses, which the pinned form does not judge.
type listedPod struct {
	Metadata struct {
		Name            string                  `json:"name"`
		OwnerReferences []metav1.OwnerReference `json:"ownerReferences"`
	} `json:"metadata"`
	Spec   map[string]any `json:"spec"`
	Status struct {
		ContainerStatuses []corev1.ContainerStatus `json:"containerStatuses"`
	} `json:"status"`
}

// runPod is the run's one pod in raw, the pod list of Job job: the list must hold exactly one pod,
// and it must have a controller ownerReference to uid, the Job's. Each listed pod that is not the
// Job's is refused and named, with what it is controlled by; a list with none of the Job's, or more
// than one, is refused. A list that does not decode is UNKNOWN.
func runPod(raw []byte, job string, uid types.UID) (listedPod, error) {
	name := mintersAuditorNamespace + "/" + job
	var list struct {
		Items []listedPod `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return listedPod{}, unknownf(StepPreflight, err, "decode the pod list of Job %s", name)
	}
	var runs []listedPod
	var others []string
	for _, pod := range list.Items {
		controller := metav1.GetControllerOfNoCopy(&metav1.ObjectMeta{OwnerReferences: pod.Metadata.OwnerReferences})
		switch {
		case controller == nil:
			others = append(others, fmt.Sprintf("pod %s has the label %s=%s and no controller ownerReference", pod.Metadata.Name, jobNameLabel, job))
		case controller.UID != uid:
			others = append(others, fmt.Sprintf("pod %s has the label %s=%s and its controller is %s %s (uid %s), not Job %s (uid %s)",
				pod.Metadata.Name, jobNameLabel, job, controller.Kind, controller.Name, controller.UID, name, uid))
		default:
			runs = append(runs, pod)
		}
	}
	if len(others) > 0 || len(runs) != 1 {
		return listedPod{}, refusef(StepPreflight, "the pods listed for Job %s are not its one run pod, so no log is read: %d pods have a controller ownerReference to its uid %s%s",
			name, len(runs), uid, prefixed("; ", strings.Join(others, "; ")))
	}
	return runs[0], nil
}

// prefixed is s after prefix, or "" for an empty s.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}
