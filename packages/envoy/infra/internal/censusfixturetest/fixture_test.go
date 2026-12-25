package censusfixturetest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
	require.NoError(t, jobs.Delete(ctx, "nats-census-read", metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &first.UID}, PropagationPolicy: &foreground}))
	_, err = jobs.Get(ctx, "nats-census-read", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	owned, err = pods.List(ctx, metav1.ListOptions{LabelSelector: "controller-uid=job-1"})
	require.NoError(t, err)
	require.Empty(t, owned.Items)
	_, err = pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "census"}).DoRaw(ctx)
	require.True(t, apierrors.IsNotFound(err), "%v", err)

	require.NoError(t, jobs.Delete(ctx, generated.Name, metav1.DeleteOptions{}))
	orphans, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "controller-uid=" + string(generated.UID)})
	require.NoError(t, err)
	require.Len(t, orphans.Items, 1)
	require.Empty(t, orphans.Items[0].OwnerReferences)
	require.Equal(t, Effects{Jobs: 3, Deletes: 2}, fixture.Effects())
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
			fixture.SetKubernetesReadStatus("configmap", code)
			_, err = fixtureClient(t, fixture, "").CoreV1().ConfigMaps("hub").Get(t.Context(), "envoy-layout-step", metav1.GetOptions{})
			require.True(t, is(err), "HTTP %d: %v", code, err)
		})
	}
}

func TestHTTPFixtureIAMChecksIdentityAndAudience(t *testing.T) {
	fixture, err := New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	for _, tc := range []struct {
		account, audience, token string
		email                    bool
		want                     int
	}{{fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", true, 200}, {fixture.ReaderServiceAccount, "wrong", "not-a-secret-sts", true, 400}, {fixture.ReaderServiceAccount, fixture.BrokerAudience, "not-a-secret-sts", false, 400}, {"foreign@example.iam.gserviceaccount.com", fixture.BrokerAudience, "not-a-secret-sts", true, 403}, {fixture.ReaderServiceAccount, fixture.BrokerAudience, "foreign", true, 403}} {
		code, _ := mintIDToken(t, fixture, tc.account, tc.audience, tc.token, tc.email)
		require.Equal(t, tc.want, code, "IAM %s email=%t", tc.account, tc.email)
	}
}

func mintIDToken(t *testing.T, fixture *Fixture, account, audience, bearer string, email bool) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"audience": audience, "includeEmail": email})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/"+account+":generateIdToken", bytes.NewReader(body))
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
	response, err := fixture.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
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
	require.Equal(t, Effects{Mints: 1, HoldReads: 2}, fixture.Effects())
}
