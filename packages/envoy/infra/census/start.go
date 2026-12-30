package census

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/natsversion"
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
}

func Start(ctx context.Context, req Request) (Result, error) {
	if reason := requestRefusal(req); reason != nil {
		return Result{NoReading: reason}, nil
	}
	client, err := kubeclient.Open(req.Kubeconfig)
	if err != nil {
		return Result{}, err
	}
	return start(ctx, req, dependencies{kube: client, http: &http.Client{}, clock: clock.Real(), rule: natsversion.CurrentHubRule()})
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
	hold    holdObservation
	hub     hubServers
	started time.Time
}

type hubServers struct {
	first, count int32
	uid          string
	generation   int64
}

var (
	errReadBound = errors.New("census read reached its fifteen-minute bound")
	errCancelled = errors.New("census read was cancelled")
)

func start(ctx context.Context, req Request, deps dependencies) (Result, error) {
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
		waiting, holdRead := false, false
		for i := range jobs.Items {
			job := &jobs.Items[i]
			ended, transition := terminal(job)
			if ended && job.Name != jobName {
				continue
			}
			waiting, *awaited = true, job.Name
			remove := ended || job.Annotations[holdAnnotation] != req.HoldID
			if req.HoldID == "" {
				remove = ended && !transition.IsZero() && !deps.clock.Now().Before(transition.Add(terminalGrace))
			}
			if !remove || job.DeletionTimestamp != nil {
				continue
			}
			if !holdRead {
				if _, reason := readHold(ctx, req, deps); reason != nil {
					return Result{NoReading: reason}, nil
				}
				holdRead = true
			}
			if err := deleteJob(ctx, deps.kube, req.CensusNamespace, job.Name, job.UID); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
				return operationFailure(ctx, "cannot delete the census Job by its UID")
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
		before, reason, err := observeSafety(ctx, req, deps)
		if reason != nil || err != nil {
			return Result{NoReading: reason}, err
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
				if _, reason := readHold(ctx, req, deps); reason != nil {
					_ = deleteJob(ctx, deps.kube, req.CensusNamespace, jobName, created.UID)
					return Result{NoReading: reason}, nil
				}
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

func observeSafety(ctx context.Context, req Request, deps dependencies) (safety, *Reason, error) {
	observation := safety{started: deps.clock.Now()}
	var reason *Reason
	if observation.hold, reason = readHold(ctx, req, deps); reason != nil {
		return observation, reason, nil
	}
	var err error
	observation.hub, reason, err = readHubServers(ctx, req, deps)
	return observation, reason, err
}

func readHubServers(ctx context.Context, req Request, deps dependencies) (hubServers, *Reason, error) {
	refuse := func(message string) (hubServers, *Reason, error) {
		return hubServers{}, &Reason{Code: ReasonServerMissing, Message: message}, nil
	}
	statefulSet, err := deps.kube.AppsV1().StatefulSets(req.HubNamespace).Get(ctx, req.StatefulSetName, metav1.GetOptions{})
	if err != nil {
		return hubServers{}, nil, operationError(ctx, "cannot read declared hub StatefulSet")
	}
	servers := hubServers{count: 1, uid: string(statefulSet.UID), generation: statefulSet.Generation}
	if statefulSet.Spec.Replicas != nil {
		servers.count = *statefulSet.Spec.Replicas
	}
	if statefulSet.Spec.Ordinals != nil {
		servers.first = statefulSet.Spec.Ordinals.Start
	}
	if servers.count <= 0 {
		return refuse("declared StatefulSet has no servers")
	}
	if statefulSet.Status.ObservedGeneration != statefulSet.Generation {
		return refuse("the hub StatefulSet's controller has not observed its last change")
	}
	if statefulSet.Status.Replicas != servers.count {
		return refuse(fmt.Sprintf("the hub StatefulSet declares %d servers and still counts %d pods", servers.count, statefulSet.Status.Replicas))
	}
	return servers, nil, nil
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
	after, reason, err := observeSafety(ctx, req, deps)
	if reason != nil || err != nil {
		_ = cleanup()
		return Result{NoReading: reason}, err
	}
	if before.hold != after.hold {
		_ = cleanup()
		return Refused(ReasonHoldChanged, "broker hold changed during census"), nil
	}
	if before.hub != after.hub {
		_ = cleanup()
		return Refused(ReasonServerMissing, "the hub StatefulSet changed during the census"), nil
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
		message := "census pod log lacks complete machine evidence"
		if errors.Is(err, errHubUnnamed) {
			message = err.Error()
		}
		result := Refused(ReasonCensusOutput, message)
		result.Health = health
		return result, nil
	}
	if asked := req.HubNamespace + "/" + req.StatefulSetName; reading.Hub.String() != asked {
		return Refused(ReasonCensusOutput, fmt.Sprintf("the census read the hub %s, and not %s: another hub's census runs in the census namespace", reading.Hub, asked)), nil
	}
	reading.Hub.UID, reading.Hub.Generation = after.hub.uid, after.hub.generation
	reading.GuardLookbackNanos = strconv.FormatInt(int64(endedAt.Sub(before.started)), 10)
	reason = judgeInventory(req.StatefulSetName, after.hub, reading)
	if reason == nil {
		var holdListing *natsversion.HubRule
		if req.HoldID != "" {
			holdListing = &deps.rule
		}
		reason = evaluate(reading, req.DropKinds, req.DropUsers, holdListing)
	}
	if reason == nil {
		reason = endedClientsLost(reading, deps.rule)
	}
	if reason != nil {
		return Result{NoReading: reason, Health: health}, nil
	}
	if req.HoldID != "" {
		reading.Hold = &HoldReading{ID: req.HoldID, Phase: after.hold.phase}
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

// DeclaredServers are the names of the servers that a hub's StatefulSet declares: count of them, from
// the ordinal first on.
func DeclaredServers(statefulSet string, first, count int) []string {
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%d", statefulSet, first+i)
	}
	return names
}

func judgeInventory(statefulSet string, hub hubServers, reading Reading) *Reason {
	declared := DeclaredServers(statefulSet, int(hub.first), int(hub.count))
	for _, server := range reading.Servers {
		at := slices.Index(declared, server.Name)
		if at < 0 {
			return &Reason{Code: ReasonServerMissing, Message: "census server inventory differs from the declared StatefulSet"}
		}
		declared = slices.Delete(declared, at, at+1)
	}
	if len(declared) != 0 {
		return &Reason{Code: ReasonServerMissing, Message: "census omitted a declared StatefulSet server"}
	}
	return nil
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
