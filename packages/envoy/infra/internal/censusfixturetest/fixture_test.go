package censusfixturetest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
	"github.com/stretchr/testify/require"
	iamcredentials "google.golang.org/api/iamcredentials/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func fixtureClient(t *testing.T, fixture *Fixture, token string) kubernetes.Interface {
	t.Helper()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: fixture.BrokerURL, BearerToken: token, QPS: -1})
	require.NoError(t, err)
	return client
}

func censusJob(name, generateName string) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, GenerateName: generateName, Labels: map[string]string{"app": "nats-census"}},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"preserved": "yes"}},
			Spec:       corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "census", Image: "fixture-census"}}},
		}},
	}
}

func TestHTTPFixtureAnswersJobsAndPodsAsTheAPIServerDoes(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	fixture.SetClock(func() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 500_000_000, time.UTC) })
	fixture.SetLog("scripted log\n")
	jobs := fixtureClient(t, fixture, "").BatchV1().Jobs("census")
	pods := fixtureClient(t, fixture, "").CoreV1().Pods("census")
	ctx := t.Context()

	first, err := jobs.Create(ctx, censusJob("nats-census-read", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	require.Equal(t, types.UID("job-1"), first.UID)
	require.Equal(t, "2026-12-23T12:00:00Z", first.CreationTimestamp.UTC().Format(time.RFC3339Nano))
	_, err = jobs.Create(ctx, censusJob("nats-census-read", ""), metav1.CreateOptions{})
	require.True(t, apierrors.IsAlreadyExists(err), "%v", err)
	generated, err := jobs.Create(ctx, censusJob("", "nats-census-read-"), metav1.CreateOptions{})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(generated.Name, "nats-census-read-"), generated.Name)
	require.NotEqual(t, first.Name, generated.Name)
	require.Equal(t, first.CreationTimestamp.UTC().Format(time.RFC3339Nano), generated.CreationTimestamp.UTC().Format(time.RFC3339Nano))
	unlabelled := censusJob("other-census", "")
	unlabelled.Labels = nil
	_, err = jobs.Create(ctx, unlabelled, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = jobs.Create(ctx, censusJob("Not_A_Name", ""), metav1.CreateOptions{})
	require.True(t, apierrors.IsInvalid(err), "%v", err)

	listed, err := jobs.List(ctx, metav1.ListOptions{LabelSelector: "app=nats-census"})
	require.NoError(t, err)
	require.Len(t, listed.Items, 2)
	require.Equal(t, []string{"nats-census-read", generated.Name}, []string{listed.Items[0].Name, listed.Items[1].Name})

	owned, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "controller-uid=job-1"})
	require.NoError(t, err)
	require.Len(t, owned.Items, 1)
	pod := owned.Items[0]
	require.Equal(t, map[string]string{"preserved": "yes", "controller-uid": "job-1", "batch.kubernetes.io/controller-uid": "job-1", "job-name": "nats-census-read", "batch.kubernetes.io/job-name": "nats-census-read"}, pod.Labels)
	require.Len(t, pod.OwnerReferences, 1)
	require.Equal(t, types.UID("job-1"), pod.OwnerReferences[0].UID)
	require.True(t, *pod.OwnerReferences[0].Controller)
	named, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "job-name=nats-census-read"})
	require.NoError(t, err)
	require.Len(t, named.Items, 1)

	read, err := jobs.Get(ctx, "nats-census-read", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []batchv1.JobConditionType{batchv1.JobSuccessCriteriaMet, batchv1.JobComplete}, []batchv1.JobConditionType{read.Status.Conditions[0].Type, read.Status.Conditions[1].Type})
	require.Equal(t, "2026-12-23T12:00:00Z", read.Status.Conditions[1].LastTransitionTime.UTC().Format(time.RFC3339Nano))
	require.NotNil(t, read.Status.CompletionTime)
	require.Equal(t, "2026-12-23T12:00:00Z", read.Status.CompletionTime.UTC().Format(time.RFC3339Nano))
	log, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "census"}).DoRaw(ctx)
	require.NoError(t, err)
	require.Equal(t, "scripted log\n", string(log))
	_, err = pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "other"}).DoRaw(ctx)
	require.True(t, apierrors.IsBadRequest(err), "%v", err)

	replaced := types.UID("replaced")
	foreground := metav1.DeletePropagationForeground
	err = jobs.Delete(ctx, "nats-census-read", metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &replaced}, PropagationPolicy: &foreground})
	require.True(t, apierrors.IsConflict(err), "%v", err)
	_, err = jobs.Get(ctx, "nats-census-read", metav1.GetOptions{})
	require.NoError(t, err)

	require.NoError(t, jobs.Delete(ctx, generated.Name, metav1.DeleteOptions{}))
	_, err = jobs.Get(ctx, generated.Name, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	orphans, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "controller-uid=" + string(generated.UID)})
	require.NoError(t, err)
	require.Len(t, orphans.Items, 1)
	require.Empty(t, orphans.Items[0].OwnerReferences)
	require.Equal(t, Effects{Jobs: 3, Deletes: 1}, fixture.Effects())
}

func TestHTTPFixtureKeepsAForegroundDeletedJobUntilItsPodsAreGone(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fixture.SetClock(func() time.Time { return now })
	jobs := fixtureClient(t, fixture, "").BatchV1().Jobs("census")
	pods := fixtureClient(t, fixture, "").CoreV1().Pods("census")
	ctx := t.Context()
	foreground := metav1.DeletePropagationForeground
	created, err := jobs.Create(ctx, censusJob("nats-census-read", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	other, err := jobs.Create(ctx, censusJob("nats-census-other", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	owned, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/controller-uid=" + string(created.UID)})
	require.NoError(t, err)
	require.Len(t, owned.Items, 1)

	require.NoError(t, jobs.Delete(ctx, created.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &created.UID}, PropagationPolicy: &foreground}))
	listed, err := jobs.List(ctx, metav1.ListOptions{LabelSelector: "app=nats-census"})
	require.NoError(t, err)
	require.Len(t, listed.Items, 2, "a foreground delete keeps the Job listed")
	require.Equal(t, []string{"nats-census-other", "nats-census-read"}, []string{listed.Items[0].Name, listed.Items[1].Name})
	terminating := listed.Items[1]
	require.Equal(t, created.UID, terminating.UID)
	require.NotNil(t, terminating.DeletionTimestamp, "a foreground delete keeps the Job, marked for deletion")
	require.Equal(t, "2026-12-23T12:00:00Z", terminating.DeletionTimestamp.UTC().Format(time.RFC3339Nano))
	require.Equal(t, []string{metav1.FinalizerDeleteDependents}, terminating.Finalizers)
	owned, err = pods.List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/controller-uid=" + string(created.UID)})
	require.NoError(t, err)
	require.Empty(t, owned.Items, "the garbage collector deletes the marked Job's pods")
	_, err = jobs.Get(ctx, created.Name, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "the Job goes once its pods are gone: %v", err)

	require.NoError(t, jobs.Delete(ctx, other.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &other.UID}, PropagationPolicy: &foreground}))
	require.NoError(t, jobs.Delete(ctx, other.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &other.UID}, PropagationPolicy: &foreground}), "a second delete of a marked Job succeeds")
	_, err = jobs.Get(ctx, other.Name, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	require.Equal(t, Effects{Jobs: 2, Deletes: 2}, fixture.Effects(), "a delete of a Job already marked deletes nothing more")
}

func TestHTTPFixtureDeletesAFinishedJobOnceItsTTLRunsOut(t *testing.T) {
	for _, ttl := range []int32{0, 60} {
		t.Run(fmt.Sprint("ttl ", ttl), func(t *testing.T) {
			fixture, err := New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			fixture.SetClock(func() time.Time { return now })
			fixture.SetCronJobTTL(ttl)
			client := fixtureClient(t, fixture, "")
			cron, err := client.BatchV1().CronJobs("census").Get(t.Context(), "nats-census", metav1.GetOptions{})
			require.NoError(t, err)
			require.NotNil(t, cron.Spec.JobTemplate.Spec.TTLSecondsAfterFinished)
			require.Equal(t, ttl, *cron.Spec.JobTemplate.Spec.TTLSecondsAfterFinished)
			jobs := client.BatchV1().Jobs("census")
			job := censusJob("nats-census-read", "")
			job.Spec.TTLSecondsAfterFinished = &ttl
			_, err = jobs.Create(t.Context(), job, metav1.CreateOptions{})
			require.NoError(t, err)
			finished, err := jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
			require.NoError(t, err)
			require.NotNil(t, finished.Status.CompletionTime)
			if ttl > 0 {
				now = now.Add(time.Duration(ttl)*time.Second - time.Second)
				kept, err := jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
				require.NoError(t, err)
				require.Nil(t, kept.DeletionTimestamp, "the TTL has not run out")
				now = now.Add(time.Second)
			}
			marked, err := jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
			require.NoError(t, err)
			require.NotNil(t, marked.DeletionTimestamp, "the TTL controller deletes the finished Job in the foreground")
			require.Equal(t, []string{metav1.FinalizerDeleteDependents}, marked.Finalizers)
			owned, err := client.CoreV1().Pods("census").List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			require.Empty(t, owned.Items)
			_, err = jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
			require.True(t, apierrors.IsNotFound(err), "%v", err)
			require.Zero(t, fixture.Effects().Deletes, "the TTL controller's delete is no delete a client sent")
		})
	}
}

func TestHTTPFixtureLabelsPodsAsTheJobRegistryOfItsRelease(t *testing.T) {
	for _, row := range []struct {
		name     string
		keys     []string
		labels   map[string]string
		selector map[string]string
	}{
		{"Kubernetes 1.27 on", nil, map[string]string{"batch.kubernetes.io/controller-uid": "job-1", "controller-uid": "job-1"}, map[string]string{"batch.kubernetes.io/controller-uid": "job-1"}},
		{"Kubernetes 1.26", []string{"controller-uid"}, map[string]string{"controller-uid": "job-1"}, map[string]string{"controller-uid": "job-1"}},
		{"current label alone", []string{"batch.kubernetes.io/controller-uid"}, map[string]string{"batch.kubernetes.io/controller-uid": "job-1"}, map[string]string{"batch.kubernetes.io/controller-uid": "job-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture, err := New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			if row.keys != nil {
				fixture.SetControllerUIDLabels(row.keys...)
			}
			client := fixtureClient(t, fixture, "")
			created, err := client.BatchV1().Jobs("census").Create(t.Context(), censusJob("nats-census-read", ""), metav1.CreateOptions{})
			require.NoError(t, err)
			require.Equal(t, row.selector, created.Spec.Selector.MatchLabels)
			listed, err := client.CoreV1().Pods("census").List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, listed.Items, 1)
			want := map[string]string{"preserved": "yes", "job-name": "nats-census-read", "batch.kubernetes.io/job-name": "nats-census-read"}
			for key, value := range row.labels {
				want[key] = value
			}
			require.Equal(t, want, listed.Items[0].Labels)
			require.Equal(t, want, created.Spec.Template.Labels)
		})
	}
}

func TestHTTPFixtureReplacesAPodUnderItsName(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	fixture.SetLog("scripted log\n")
	client := fixtureClient(t, fixture, "")
	pods := client.CoreV1().Pods("census")
	created, err := client.BatchV1().Jobs("census").Create(t.Context(), censusJob("nats-census-read", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	listed, err := pods.List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, listed.Items, 1)
	original := listed.Items[0]
	read, err := pods.Get(t.Context(), original.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, original.UID, read.UID)
	_, err = pods.Get(t.Context(), "nats-census-absent", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)

	fixture.ReplacePods(created.UID, "replacement log\n")
	replacement, err := pods.Get(t.Context(), original.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.NotEqual(t, original.UID, replacement.UID)
	require.Equal(t, original.Labels, replacement.Labels)
	require.Equal(t, original.OwnerReferences, replacement.OwnerReferences)
	log, err := pods.GetLogs(original.Name, &corev1.PodLogOptions{Container: "census"}).DoRaw(t.Context())
	require.NoError(t, err)
	require.Equal(t, "replacement log\n", string(log))
}

func TestHTTPFixtureEndsAnAddedJobAsTheJobControllerDoes(t *testing.T) {
	at := time.Date(2026, 12, 23, 11, 57, 0, 0, time.UTC)
	for _, row := range []struct {
		ended      batchv1.JobConditionType
		conditions []batchv1.JobConditionType
		completed  bool
		phase      corev1.PodPhase
	}{
		{"", nil, false, corev1.PodRunning},
		{batchv1.JobComplete, []batchv1.JobConditionType{batchv1.JobSuccessCriteriaMet, batchv1.JobComplete}, true, corev1.PodSucceeded},
		{batchv1.JobFailed, []batchv1.JobConditionType{batchv1.JobFailureTarget, batchv1.JobFailed}, false, corev1.PodFailed},
	} {
		t.Run(fmt.Sprint("ended ", row.ended), func(t *testing.T) {
			fixture, err := New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			fixture.AddJob(batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "stale", Labels: map[string]string{"app": "nats-census"}, Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": "foreign"}}}, row.ended, at)
			client := fixtureClient(t, fixture, "")
			listed, err := client.BatchV1().Jobs("census").List(t.Context(), metav1.ListOptions{LabelSelector: "app=nats-census"})
			require.NoError(t, err)
			require.Len(t, listed.Items, 1)
			job := listed.Items[0]
			require.Equal(t, types.UID("stale"), job.UID)
			require.Equal(t, "foreign", job.Annotations["envoy-infra.sjawhar.dev/census-hold-id"])
			var kinds []batchv1.JobConditionType
			for _, condition := range job.Status.Conditions {
				require.Equal(t, "2026-12-23T11:57:00Z", condition.LastTransitionTime.UTC().Format(time.RFC3339Nano))
				kinds = append(kinds, condition.Type)
			}
			require.Equal(t, row.conditions, kinds)
			require.Equal(t, row.completed, job.Status.CompletionTime != nil, "the Job controller sets completionTime on a Complete Job, and only then")
			if row.completed {
				require.Equal(t, "2026-12-23T11:57:00Z", job.Status.CompletionTime.UTC().Format(time.RFC3339Nano))
			}
			owned, err := client.CoreV1().Pods("census").List(t.Context(), metav1.ListOptions{LabelSelector: "batch.kubernetes.io/controller-uid=stale"})
			require.NoError(t, err)
			require.Len(t, owned.Items, 1)
			require.Equal(t, row.phase, owned.Items[0].Status.Phase)
			require.Equal(t, types.UID("stale"), owned.Items[0].OwnerReferences[0].UID)
		})
	}
}

func TestHTTPFixtureMovesTheHoldRowDuringTheNextJob(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	fixture.SetClock(func() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) })
	code, idToken := mintIDToken(t, fixture, fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true)
	require.Equal(t, 200, code)
	fixture.SetHoldDuringJob(200, json.RawMessage(`{"gen":3,"phase":"released"}`))
	gens := func() any {
		code, answer := readHold(t, fixture, idToken)
		require.Equal(t, 200, code)
		return answer["gen"]
	}
	require.EqualValues(t, 1, gens(), "before the Job's create the route answers its row")
	jobs := fixtureClient(t, fixture, "").BatchV1().Jobs("census")
	_, err = jobs.Create(t.Context(), censusJob("nats-census-read", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 3, gens(), "once the fixture ended the Job the route answers the ended row")
	_, err = jobs.Create(t.Context(), censusJob("nats-census-later", ""), metav1.CreateOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 3, gens(), "a later Job moves the row no further")
	require.Equal(t, []HoldEvent{
		{Generation: 1, Phase: "released", Read: true},
		{Job: "job-1", Generation: 2, Phase: "prepare"},
		{Job: "job-1", Generation: 3, Phase: "released"},
		{Job: "job-1", Generation: 3, Phase: "released", Read: true},
		{Job: "job-1", Generation: 3, Phase: "released", Read: true},
	}, fixture.HoldEvents())
}

func TestHTTPFixtureKeepsAJobRunningOrFailsIt(t *testing.T) {
	for _, row := range []struct {
		name, failure string
		running       bool
		want          []batchv1.JobConditionType
	}{
		{"running", "", true, nil},
		{"failed", "DeadlineExceeded", false, []batchv1.JobConditionType{batchv1.JobFailureTarget, batchv1.JobFailed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture, err := New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			if row.running {
				fixture.SetJobRunning()
			}
			fixture.SetJobFailure(row.failure)
			jobs := fixtureClient(t, fixture, "").BatchV1().Jobs("census")
			_, err = jobs.Create(t.Context(), censusJob("nats-census-read", ""), metav1.CreateOptions{})
			require.NoError(t, err)
			for range 2 {
				read, err := jobs.Get(t.Context(), "nats-census-read", metav1.GetOptions{})
				require.NoError(t, err)
				var kinds []batchv1.JobConditionType
				for _, condition := range read.Status.Conditions {
					require.Equal(t, row.failure, condition.Reason)
					kinds = append(kinds, condition.Type)
				}
				require.Equal(t, row.want, kinds)
			}
		})
	}
}

func TestHTTPFixtureRefusesReadsWithTheAPIServersReasons(t *testing.T) {
	for code, is := range map[int]func(error) bool{404: apierrors.IsNotFound, 403: apierrors.IsForbidden, 500: apierrors.IsInternalError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			fixture, err := New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			fixture.SetKubernetesReadStatus("statefulset", code)
			_, err = fixtureClient(t, fixture, "").AppsV1().StatefulSets("hub").Get(t.Context(), "hub", metav1.GetOptions{})
			require.True(t, is(err), "HTTP %d: %v", code, err)
		})
	}
}

func TestHTTPFixtureCountsTheReadsACensusHasNoUseFor(t *testing.T) {
	t.Parallel()
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	core := fixtureClient(t, fixture, "").CoreV1()
	_, err = core.ConfigMaps("hub").Get(t.Context(), "envoy-layout-step", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	_, err = core.ConfigMaps(metav1.NamespaceAll).List(t.Context(), metav1.ListOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	_, err = core.Pods("hub").List(t.Context(), metav1.ListOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	require.Equal(t, Effects{ConfigMapReads: 2, HubPodReads: 1}, fixture.Effects())
}

func TestHTTPFixtureIAMRefusesOnlyACallerWithoutTheTokenCreatorGrant(t *testing.T) {
	t.Parallel()
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	for _, tc := range []struct {
		name, account, audience, token string
		email                          bool
		delegates                      []string
		want                           int
	}{
		{"the reader for the broker", fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true, nil, 200},
		{"the reader for another audience", fixture.ReaderServiceAccount, "https://elsewhere.example", "not-a-secret-sts", true, nil, 200},
		{"the reader without its email", fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", false, nil, 200},
		{"another service account", "foreign@example.iam.gserviceaccount.com", fixture.BrokerAudience, "not-a-secret-sts", true, nil, 403},
		{"another caller", fixture.ReaderServiceAccount, fixture.BrokerAudience, "foreign", true, nil, 403},
		{"a delegation chain", fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true, []string{"projects/-/serviceAccounts/delegate@example.iam.gserviceaccount.com"}, 403},
	} {
		code, _ := mintIDTokenThrough(t, fixture, tc.account, iamcredentials.GenerateIdTokenRequest{Audience: tc.audience, IncludeEmail: tc.email, Delegates: tc.delegates}, tc.token)
		require.Equal(t, tc.want, code, tc.name)
	}
}

func TestHTTPFixtureIAMPutsTheEmailInTheIDTokenOnlyWhenTheRequestIncludesIt(t *testing.T) {
	t.Parallel()
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fixture.SetClock(func() time.Time { return now })
	for _, includeEmail := range []bool{true, false} {
		code, token := mintIDToken(t, fixture, fixture.ReaderServiceAccount, "https://elsewhere.example", "not-a-secret-sts", includeEmail)
		require.Equal(t, 200, code)
		minted := claims(t, token)
		require.Equal(t, "https://elsewhere.example", minted["aud"])
		require.EqualValues(t, now.Unix(), minted["iat"])
		require.EqualValues(t, now.Add(time.Hour).Unix(), minted["exp"])
		email, hasEmail := minted["email"]
		verified, hasVerified := minted["email_verified"]
		if includeEmail {
			require.Equal(t, fixture.ReaderServiceAccount, email)
			require.Equal(t, true, verified)
		} else {
			require.False(t, hasEmail, "a token minted without includeEmail carries no email: %v", minted)
			require.False(t, hasVerified, "a token minted without includeEmail carries no email_verified: %v", minted)
		}
	}
	require.Equal(t, Effects{Mints: 2}, fixture.Effects())
}

func TestHTTPFixtureSignsEachTokenWithTheSignerOfItsIssuer(t *testing.T) {
	t.Parallel()
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fixture.SetClock(func() time.Time { return now })
	issuedBy := func(issuer string) Signer {
		return func(claims map[string]any) string { claims["iss"] = issuer; return jwt(claims) }
	}
	fixture.SetIDTokenSigner(issuedBy("https://google.example"))
	fixture.SetServiceAccountTokenSigner(issuedBy("https://cluster.example"))
	code, idToken := mintIDToken(t, fixture, fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true)
	require.Equal(t, 200, code)
	google := claims(t, idToken)
	require.Equal(t, "https://google.example", google["iss"])
	require.Equal(t, fixture.BrokerAudience, google["aud"])
	require.Equal(t, fixture.ReaderServiceAccount, google["email"])
	code, _ = readHold(t, fixture, idToken)
	require.Equal(t, 200, code, "the hold route admits the signed token the fixture issued")

	seconds := int64(3600)
	requested, err := fixtureClient(t, fixture, operatorAccessToken).CoreV1().ServiceAccounts("operators").CreateToken(t.Context(), "envoy-operator", &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{"envoy-nats"}, ExpirationSeconds: &seconds}}, metav1.CreateOptions{})
	require.NoError(t, err)
	kubernetes := claims(t, requested.Status.Token)
	require.Equal(t, "https://cluster.example", kubernetes["iss"])
	require.Equal(t, "system:serviceaccount:operators:envoy-operator", kubernetes["sub"])
	require.Equal(t, []any{"envoy-nats"}, kubernetes["aud"])
	require.EqualValues(t, now.Unix(), kubernetes["iat"])
	require.EqualValues(t, now.Unix(), kubernetes["nbf"])
	require.EqualValues(t, now.Add(time.Hour).Unix(), kubernetes["exp"])
	require.Equal(t, []string{idToken, requested.Status.Token}, fixture.MintedTokens())
}

func mintIDToken(t *testing.T, fixture *Fixture, account, audience, bearer string, email bool) (int, string) {
	t.Helper()
	return mintIDTokenThrough(t, fixture, account, iamcredentials.GenerateIdTokenRequest{Audience: audience, IncludeEmail: email}, bearer)
}

func mintIDTokenThrough(t *testing.T, fixture *Fixture, account string, body iamcredentials.GenerateIdTokenRequest, bearer string) (int, string) {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+account+":generateIdToken", bytes.NewReader(encoded))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := fixture.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	var answer struct{ Token string }
	_ = json.NewDecoder(response.Body).Decode(&answer)
	return response.StatusCode, answer.Token
}

func readHold(t *testing.T, fixture *Fixture, token string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fixture.BrokerURL+"/v1/nats-hold", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
	response, err := fixture.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusNotFound {
		require.Equal(t, []string{"1"}, response.Header.Values(natsholdwire.SnapshotHeader))
	} else {
		require.Empty(t, response.Header.Values(natsholdwire.SnapshotHeader))
	}
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	var answer map[string]any
	_ = json.Unmarshal(raw, &answer)
	return response.StatusCode, answer
}

func claims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return decoded
}

func TestHTTPFixtureHoldRouteAdmitsOnlyItsCallerEntry(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fixture.SetClock(func() time.Time { return now })
	code, idToken := mintIDToken(t, fixture, fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true)
	require.Equal(t, 200, code)
	require.EqualValues(t, now.Add(time.Hour).Unix(), claims(t, idToken)["exp"])
	require.Equal(t, fixture.ReaderServiceAccount, claims(t, idToken)["email"])
	code, answer := readHold(t, fixture, idToken)
	require.Equal(t, 200, code)
	require.Equal(t, "2026-12-23T12:00:00Z", answer["now"])
	code, _ = readHold(t, fixture, "eyJhbGciOiJub25lIn0.e30.unminted")
	require.Equal(t, 401, code)
	code, withoutEmail := mintIDToken(t, fixture, fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", false)
	require.Equal(t, 200, code)
	code, _ = readHold(t, fixture, withoutEmail)
	require.Equal(t, 401, code, "a Google ID token without the reader's verified email names no caller")
	code, otherAudience := mintIDToken(t, fixture, fixture.ReaderServiceAccount, "https://elsewhere.example", "not-a-secret-sts", true)
	require.Equal(t, 200, code)
	code, _ = readHold(t, fixture, otherAudience)
	require.Equal(t, 401, code, "a Google ID token for another audience is refused")

	fixture.SetHoldOperator("operators", "envoy-operator")
	code, _ = readHold(t, fixture, idToken)
	require.Equal(t, 401, code, "the operator entry refuses a Google ID token")
	seconds := int64(3600)
	tokens := func(token, namespace, name string, audiences []string) (*authenticationv1.TokenRequest, error) {
		return fixtureClient(t, fixture, token).CoreV1().ServiceAccounts(namespace).CreateToken(t.Context(), name, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: audiences, ExpirationSeconds: &seconds}}, metav1.CreateOptions{})
	}
	_, err = tokens("not-the-operator", "operators", "envoy-operator", []string{fixture.BrokerAudience})
	require.True(t, apierrors.IsUnauthorized(err), "%v", err)
	operator, err := tokens(operatorAccessToken, "operators", "envoy-operator", []string{fixture.BrokerAudience})
	require.NoError(t, err)
	require.Equal(t, "2026-12-23T13:00:00Z", operator.Status.ExpirationTimestamp.UTC().Format(time.RFC3339Nano))
	code, _ = readHold(t, fixture, operator.Status.Token)
	require.Equal(t, 200, code)
	other, err := tokens(operatorAccessToken, "operators", "someone-else", []string{fixture.BrokerAudience})
	require.NoError(t, err)
	code, _ = readHold(t, fixture, other.Status.Token)
	require.Equal(t, 401, code)
	elsewhere, err := tokens(operatorAccessToken, "operators", "envoy-operator", []string{"https://elsewhere.example"})
	require.NoError(t, err)
	code, _ = readHold(t, fixture, elsewhere.Status.Token)
	require.Equal(t, 401, code)
	now = now.Add(time.Hour)
	code, _ = readHold(t, fixture, operator.Status.Token)
	require.Equal(t, 401, code, "an expired token is refused")
	require.Equal(t, []TokenRequest{
		{Namespace: "operators", Name: "envoy-operator", Audiences: []string{fixture.BrokerAudience}, ExpirationSeconds: 3600},
		{Namespace: "operators", Name: "someone-else", Audiences: []string{fixture.BrokerAudience}, ExpirationSeconds: 3600},
		{Namespace: "operators", Name: "envoy-operator", Audiences: []string{"https://elsewhere.example"}, ExpirationSeconds: 3600},
	}, fixture.TokenRequests())
	require.Equal(t, Effects{Mints: 3, HoldReads: 2}, fixture.Effects())
}

func TestHTTPFixtureListsEachTokenItMinted(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	response, err := fixture.Client().PostForm(fixture.BrokerURL+"/sts/token", url.Values{"subject_token": {"fixture-workload-subject"}})
	require.NoError(t, err)
	var exchanged struct {
		AccessToken string `json:"access_token"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&exchanged))
	require.NoError(t, response.Body.Close())
	code, idToken := mintIDToken(t, fixture, fixture.ReaderServiceAccount, fixture.BrokerAudience, exchanged.AccessToken, true)
	require.Equal(t, 200, code)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+fixture.ReaderServiceAccount+":generateAccessToken", strings.NewReader(`{"scope":["https://www.googleapis.com/auth/cloud-platform"],"lifetime":"3600s"}`))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+exchanged.AccessToken)
	response, err = fixture.Client().Do(request)
	require.NoError(t, err)
	var access struct{ AccessToken string }
	require.NoError(t, json.NewDecoder(response.Body).Decode(&access))
	require.NoError(t, response.Body.Close())
	seconds := int64(3600)
	operator, err := fixtureClient(t, fixture, access.AccessToken).CoreV1().ServiceAccounts("operators").CreateToken(t.Context(), "envoy-operator", &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{fixture.BrokerAudience}, ExpirationSeconds: &seconds}}, metav1.CreateOptions{})
	require.NoError(t, err)
	minted := []string{exchanged.AccessToken, idToken, access.AccessToken, operator.Status.Token}
	for _, token := range minted {
		require.NotEmpty(t, token)
	}
	require.Equal(t, minted, fixture.MintedTokens())
}
