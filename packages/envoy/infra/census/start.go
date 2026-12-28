package census

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/infra/layoutstep"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/natsversion"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

type dependencies struct {
	kube  kubernetes.Interface
	http  *http.Client
	clock clock.Clock
	rule  natsversion.HubRule
	mint  func(context.Context, Credential, string, *http.Client) (mintedToken, error)
}

func Start(ctx context.Context, req Request) (Result, error) {
	if reason := requestRefusal(req); reason != nil {
		return Result{NoReading: reason}, nil
	}
	client, err := kubeclient.Open(req.Kubeconfig)
	if err != nil {
		return Result{}, err
	}
	sender := proxylessOverHTTP()
	defer sender.CloseIdleConnections()
	return start(ctx, req, dependencies{kube: client, http: sender, clock: clock.Real(), rule: natsversion.CurrentHubRule()})
}

func proxylessOverHTTP() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxy := transport.Proxy
	transport.Proxy = func(request *http.Request) (*url.URL, error) {
		if request.URL.Scheme == "http" {
			return nil, nil
		}
		return proxy(request)
	}
	return &http.Client{Transport: transport}
}

func requestRefusal(req Request) *Reason {
	for _, value := range []string{req.Kubeconfig, req.HubNamespace, req.CensusNamespace, req.StatefulSetName, req.BrokerURL} {
		if strings.TrimSpace(value) == "" {
			return &Reason{Code: ReasonInvalidInput, Message: "census requires explicit kubeconfig, namespaces, StatefulSet and broker URL"}
		}
	}
	if !cipherclient.TrustedBrokerURL(req.BrokerURL) {
		return &Reason{Code: ReasonInvalidInput, Message: "census sends its minted token only to an https broker URL, or to http on a loopback host"}
	}
	if !req.Credential.valid() {
		return &Reason{Code: ReasonInvalidInput, Message: "census requires an explicit reader credential"}
	}
	return nil
}

type safety struct {
	layout  layoutstep.Observation
	hold    holdObservation
	started time.Time
	gated   map[string]corev1.Pod
}

var (
	errReadBound = errors.New("census read reached its fifteen-minute bound")
	errCancelled = errors.New("census read was cancelled")
)

func start(ctx context.Context, req Request, deps dependencies) (Result, error) {
	if deps.mint == nil {
		deps.mint = mint
	}
	if deps.http == nil {
		deps.http = &http.Client{}
	}
	deps.http = redirects.Refused(deps.http)
	bounded, cancel := deps.clock.WithTimeoutCause(ctx, readBound, errReadBound)
	defer cancel()
	awaited := ""
	result, err := claim(bounded, req, deps, &awaited)
	if errors.Is(context.Cause(bounded), errReadBound) {
		return boundReached(awaited), nil
	}
	if bounded.Err() != nil {
		return Result{}, errCancelled
	}
	return result, err
}

func boundReached(awaited string) Result {
	if awaited == "" {
		return Refused(ReasonReadFailed, "census read reached its fifteen-minute bound before any census Job ran")
	}
	return Refused(ReasonRunningCensus, "census read reached its fifteen-minute bound waiting on "+awaited)
}

func claim(ctx context.Context, req Request, deps dependencies, awaited *string) (Result, error) {
	for {
		if ctx.Err() != nil {
			return Result{}, errCancelled
		}
		jobs, err := deps.kube.BatchV1().Jobs(req.CensusNamespace).List(ctx, metav1.ListOptions{LabelSelector: "app=nats-census"})
		if err != nil {
			return operationFailure(ctx, "cannot list census Jobs")
		}
		waiting := false
		for i := range jobs.Items {
			job := &jobs.Items[i]
			ended, transition := terminal(job)
			remove := req.HoldID != "" && ((!ended && job.Annotations[holdAnnotation] != req.HoldID) || (ended && job.Name == jobName))
			if ended && job.Name == jobName && req.HoldID == "" {
				remove = !transition.IsZero() && !deps.clock.Now().Before(transition.Add(terminalGrace))
			}
			if remove {
				*awaited = job.Name
				if err := deleteJob(ctx, deps.kube, req.CensusNamespace, job.Name, job.UID); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
					return operationFailure(ctx, "cannot delete the census Job by its UID")
				}
				waiting = true
			} else if !ended || job.Name == jobName {
				waiting, *awaited = true, job.Name
			}
		}
		if waiting {
			_ = deps.clock.Sleep(ctx, pollInterval)
			continue
		}
		cron, err := deps.kube.BatchV1().CronJobs(req.CensusNamespace).Get(ctx, cronJobName, metav1.GetOptions{})
		if err != nil {
			return operationFailure(ctx, "cannot read CronJob/nats-census")
		}
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: jobName, Namespace: req.CensusNamespace, Labels: copyStrings(cron.Spec.JobTemplate.Labels), Annotations: copyStrings(cron.Spec.JobTemplate.Annotations)}, Spec: *cron.Spec.JobTemplate.Spec.DeepCopy()}
		job.Labels["app"] = "nats-census"
		delete(job.Annotations, holdAnnotation)
		if req.HoldID != "" {
			job.Annotations[holdAnnotation] = req.HoldID
		}
		zero, limit := int32(0), int64(600)
		job.Spec.BackoffLimit = &zero
		job.Spec.ActiveDeadlineSeconds = &limit
		job.Spec.TTLSecondsAfterFinished = nil
		before, reason := observeSafety(ctx, req, deps)
		if reason != nil {
			return Result{NoReading: reason}, nil
		}
		created, err := deps.kube.BatchV1().Jobs(req.CensusNamespace).Create(ctx, job, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) {
			_ = deps.clock.Sleep(ctx, pollInterval)
			continue
		}
		if err != nil {
			return operationFailure(ctx, "cannot atomically create Job/nats-census-read")
		}
		if created.UID == "" {
			return Refused(ReasonCensusOutput, "created census Job has no UID"), nil
		}
		*awaited = jobName
		post, err := deps.kube.BatchV1().Jobs(req.CensusNamespace).List(ctx, metav1.ListOptions{LabelSelector: "app=nats-census"})
		if err != nil {
			_ = deleteJob(ctx, deps.kube, req.CensusNamespace, jobName, created.UID)
			return operationFailure(ctx, "cannot check scheduled census Jobs after claim")
		}
		overlap := ""
		for i := range post.Items {
			other := &post.Items[i]
			ended, _ := terminal(other)
			if other.UID == created.UID || ended {
				continue
			}
			overlap = other.Name
			if req.HoldID != "" && other.Annotations[holdAnnotation] != req.HoldID {
				if err := deleteJob(ctx, deps.kube, req.CensusNamespace, other.Name, other.UID); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
					_ = deleteJob(ctx, deps.kube, req.CensusNamespace, jobName, created.UID)
					return operationFailure(ctx, "cannot remove foreign scheduled census by UID")
				}
			}
		}
		if overlap != "" {
			if err := deleteJob(ctx, deps.kube, req.CensusNamespace, jobName, created.UID); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				return operationFailure(ctx, "cannot release overlapping census claim by UID")
			}
			*awaited = overlap
			_ = deps.clock.Sleep(ctx, pollInterval)
			continue
		}
		return finish(ctx, req, deps, before, created)
	}
}

func observeSafety(ctx context.Context, req Request, deps dependencies) (safety, *Reason) {
	observation := safety{started: deps.clock.Now()}
	layout, err := layoutstep.Observe(ctx, deps.kube, req.HubNamespace)
	if err != nil || !layout.Exists {
		return observation, &Reason{Code: ReasonLayoutUnreadable, Message: "layout ConfigMap is absent, malformed or unreadable"}
	}
	if layout.ResourceVersion == "" {
		return observation, &Reason{Code: ReasonLayoutUnreadable, Message: "layout ConfigMap has no resourceVersion"}
	}
	if err := layoutstep.MatchHold(layout.Hold, req.HoldID); err != nil {
		return observation, &Reason{Code: ReasonLayoutHold, Message: "layout ConfigMap names another hold"}
	}
	if !layout.ReleasedAt.IsZero() && deps.clock.Now().Sub(layout.ReleasedAt) < time.Minute {
		return observation, &Reason{Code: ReasonLayoutRecentRelease, Message: "layout was released less than one minute before its read"}
	}
	observation.layout = layout
	hold, reason := readHold(ctx, req, deps)
	if reason != nil {
		return observation, reason
	}
	observation.hold = hold
	if req.HoldID != "" && layout.Hold == req.HoldID && len(layout.Gated) > 0 {
		pods, err := deps.kube.CoreV1().Pods(req.HubNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return observation, &Reason{Code: ReasonReadFailed, Message: "cannot list the hub pods for the own-hold gate"}
		}
		observation.gated = make(map[string]corev1.Pod, len(pods.Items))
		for _, pod := range pods.Items {
			observation.gated[pod.Name] = pod
		}
	}
	return observation, nil
}
func finish(ctx context.Context, req Request, deps dependencies, before safety, created *batchv1.Job) (Result, error) {
	ended, endedAt, reason, err := awaitOwnJob(ctx, req, deps, created)
	if reason != nil || err != nil {
		return Result{NoReading: reason}, err
	}
	cleanup := func() error { return deleteJob(ctx, deps.kube, req.CensusNamespace, jobName, created.UID) }
	for _, condition := range ended.Status.Conditions {
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
			_ = cleanup()
			if condition.Reason == "DeadlineExceeded" {
				return Refused(ReasonJobDeadline, "census Job exceeded its ten-minute deadline"), nil
			}
			return Refused(ReasonJobFailed, "census Job failed"), nil
		}
	}
	after, reason := observeSafety(ctx, req, deps)
	if reason != nil {
		_ = cleanup()
		return Result{NoReading: reason}, nil
	}
	if before.layout.ResourceVersion != after.layout.ResourceVersion {
		_ = cleanup()
		return Refused(ReasonLayoutChanged, "layout ConfigMap resourceVersion changed during census"), nil
	}
	if before.hold != after.hold {
		_ = cleanup()
		return Refused(ReasonHoldChanged, "broker hold generation changed during census"), nil
	}
	statefulSet, err := deps.kube.AppsV1().StatefulSets(req.HubNamespace).Get(ctx, req.StatefulSetName, metav1.GetOptions{})
	if err != nil {
		_ = cleanup()
		return operationFailure(ctx, "cannot read declared hub StatefulSet")
	}
	pod, reason, err := claimedPod(ctx, req, deps, created)
	if reason != nil || err != nil {
		_ = cleanup()
		return Result{NoReading: reason}, err
	}
	raw, reason, err := readClaimedLog(ctx, req, deps, created, pod)
	deleteErr := cleanup()
	if reason != nil || err != nil {
		return Result{NoReading: reason}, err
	}
	if deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
		return Refused(ReasonCensusOutput, "finished census Job could not be deleted by its original UID"), nil
	}
	if len(raw) > maxExpandedBytes {
		return Refused(ReasonCensusOutput, "census pod log exceeds the bounded input size"), nil
	}
	reading, health, err := parseLog(string(raw))
	if err != nil {
		result := Refused(ReasonCensusOutput, "census pod log lacks complete machine evidence")
		result.Health = health
		return result, nil
	}
	reading.GuardLookbackNanos = strconv.FormatInt(int64(endedAt.Sub(before.started)), 10)
	running, allExempt, reason := judgeDeclaredServers(req, statefulSet, reading, before, after)
	if reason == nil {
		reading.Servers = running
		reason = evaluateServers(reading, req.DropKinds, req.DropUsers, deps.rule, allExempt)
	}
	if reason != nil {
		return Result{NoReading: reason, Health: health}, nil
	}
	result := Success(retainRecent(reading))
	result.Health = health
	return result, nil
}

func awaitOwnJob(ctx context.Context, req Request, deps dependencies, created *batchv1.Job) (*batchv1.Job, time.Time, *Reason, error) {
	for {
		if ctx.Err() != nil {
			return nil, time.Time{}, nil, errCancelled
		}
		current, err := deps.kube.BatchV1().Jobs(req.CensusNamespace).Get(ctx, jobName, metav1.GetOptions{})
		if err != nil {
			return nil, time.Time{}, nil, operationError(ctx, "cannot observe the claimed census Job")
		}
		if current.UID != created.UID {
			return nil, time.Time{}, &Reason{Code: ReasonRunningCensus, Message: "claimed census Job UID was replaced"}, nil
		}
		if done, _ := terminal(current); done {
			return current, deps.clock.Now(), nil, nil
		}
		_ = deps.clock.Sleep(ctx, pollInterval)
	}
}

func claimedPod(ctx context.Context, req Request, deps dependencies, created *batchv1.Job) (*corev1.Pod, *Reason, error) {
	pods, err := deps.kube.CoreV1().Pods(req.CensusNamespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.ControllerUidLabel + "=" + string(created.UID)})
	if err != nil {
		return nil, nil, operationError(ctx, "cannot list the claimed census Job pods")
	}
	var selected *corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		owner := metav1.GetControllerOf(pod)
		if pod.Labels[batchv1.ControllerUidLabel] != string(created.UID) || owner == nil || owner.Kind != "Job" || owner.UID != created.UID {
			continue
		}
		if selected != nil {
			return nil, &Reason{Code: ReasonCensusOutput, Message: "claimed census Job has multiple log pods"}, nil
		}
		selected = pod
	}
	if selected == nil {
		return nil, &Reason{Code: ReasonCensusOutput, Message: "no pod is controlled by the claimed census Job UID"}, nil
	}
	return selected, nil, nil
}

func readClaimedLog(ctx context.Context, req Request, deps dependencies, created *batchv1.Job, pod *corev1.Pod) ([]byte, *Reason, error) {
	if reason, err := samePod(ctx, req, deps, pod, "before its log was read"); reason != nil || err != nil {
		return nil, reason, err
	}
	container := ""
	if len(created.Spec.Template.Spec.Containers) == 1 {
		container = created.Spec.Template.Spec.Containers[0].Name
	}
	stream, err := deps.kube.CoreV1().Pods(req.CensusNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container}).Stream(ctx)
	if err != nil {
		return nil, nil, operationError(ctx, "cannot read the claimed census pod log")
	}
	raw, readErr := io.ReadAll(io.LimitReader(stream, maxExpandedBytes+1))
	if closeErr := stream.Close(); readErr != nil || closeErr != nil {
		return nil, nil, operationError(ctx, "cannot finish reading the census pod log")
	}
	if reason, err := samePod(ctx, req, deps, pod, "while its log was read"); reason != nil || err != nil {
		return nil, reason, err
	}
	return raw, nil, nil
}

func samePod(ctx context.Context, req Request, deps dependencies, pod *corev1.Pod, when string) (*Reason, error) {
	current, err := deps.kube.CoreV1().Pods(req.CensusNamespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && current.UID != pod.UID {
		return &Reason{Code: ReasonCensusOutput, Message: "claimed census pod " + pod.Name + " was replaced or deleted " + when}, nil
	}
	if err != nil {
		return nil, operationError(ctx, "cannot read the claimed census pod")
	}
	return nil, nil
}

func judgeDeclaredServers(req Request, statefulSet *appsv1.StatefulSet, reading Reading, before, after safety) ([]ServerReading, bool, *Reason) {
	refuse := func(code ReasonCode, message string) ([]ServerReading, bool, *Reason) {
		return nil, false, &Reason{Code: code, Message: message}
	}
	count := int32(1)
	if statefulSet.Spec.Replicas != nil {
		count = *statefulSet.Spec.Replicas
	}
	ordinal := int32(0)
	if statefulSet.Spec.Ordinals != nil {
		ordinal = statefulSet.Spec.Ordinals.Start
	}
	if count <= 0 {
		return refuse(ReasonServerMissing, "declared StatefulSet has no servers")
	}
	declared := make(map[string]bool, count)
	for i := int32(0); i < count; i++ {
		declared[fmt.Sprintf("%s-%d", statefulSet.Name, ordinal+i)] = true
	}
	observed := make(map[string]bool, len(reading.Servers))
	running := make([]ServerReading, 0, len(reading.Servers))
	exempt := 0
	for _, server := range reading.Servers {
		if !declared[server.Name] || observed[server.Name] {
			return refuse(ReasonServerMissing, "census server inventory differs from the declared StatefulSet")
		}
		observed[server.Name] = true
		if server.VarzBefore != nil && server.VarzAfter != nil {
			running = append(running, server)
			continue
		}
		ownGate := server.VarzBefore == nil && server.VarzAfter == nil && req.HoldID != "" && before.layout.Hold == req.HoldID && contains(before.layout.Gated, server.Name)
		if !ownGate || !gateHeld(before.gated[server.Name]) {
			return refuse(ReasonServerMissing, "declared server "+server.Name+" has missing varz and no stable own-hold init gate")
		}
		if !gateUnchanged(before.gated[server.Name], after.gated[server.Name]) {
			return refuse(ReasonGateChanged, "own-hold gated server "+server.Name+" passed, restarted or was replaced between the two pod lists")
		}
		exempt++
	}
	if len(observed) != len(declared) {
		return refuse(ReasonServerMissing, "census omitted a declared StatefulSet server")
	}
	return running, exempt == len(declared), nil
}
func contains(values []string, value string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}
func terminal(job *batchv1.Job) (bool, time.Time) {
	for _, condition := range job.Status.Conditions {
		if (condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed) && condition.Status == corev1.ConditionTrue {
			return true, condition.LastTransitionTime.Time
		}
	}
	return false, time.Time{}
}
func deleteJob(ctx context.Context, client kubernetes.Interface, namespace, name string, uid types.UID) error {
	if uid == "" {
		return errors.New("census Job has no deletion UID")
	}
	foreground := metav1.DeletePropagationForeground
	return client.BatchV1().Jobs(namespace).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}, PropagationPolicy: &foreground})
}
func copyStrings(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
func operationFailure(ctx context.Context, message string) (Result, error) {
	return Result{}, operationError(ctx, message)
}
func operationError(ctx context.Context, message string) error {
	if ctx.Err() != nil {
		return errCancelled
	}
	return errors.New(message)
}
func gateHeld(pod corev1.Pod) bool {
	plain := false
	for _, container := range pod.Spec.InitContainers {
		if container.Name == "start-gate" && container.RestartPolicy == nil {
			plain = true
		}
	}
	init, nats := containerStatus(pod.Status.InitContainerStatuses, "start-gate"), containerStatus(pod.Status.ContainerStatuses, "nats")
	return pod.UID != "" && plain && init != nil && init.State.Running != nil && nats != nil && nats.State.Waiting != nil && nats.State.Waiting.Reason == "PodInitializing"
}
func gateUnchanged(before, after corev1.Pod) bool {
	return after.UID == before.UID && gateHeld(after) &&
		containerStatus(before.Status.InitContainerStatuses, "start-gate").RestartCount == containerStatus(after.Status.InitContainerStatuses, "start-gate").RestartCount &&
		containerStatus(before.Status.ContainerStatuses, "nats").RestartCount == containerStatus(after.Status.ContainerStatuses, "nats").RestartCount
}
func containerStatus(statuses []corev1.ContainerStatus, name string) *corev1.ContainerStatus {
	for i := range statuses {
		if statuses[i].Name == name {
			return &statuses[i]
		}
	}
	return nil
}
