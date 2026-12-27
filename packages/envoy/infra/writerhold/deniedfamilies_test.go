package writerhold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	fakerest "k8s.io/client-go/rest/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/infra/authreplicas"
)

const authServiceNamespace = "dispatch"

// logKube is a fake API whose pods/log answers what log does, which the fake clientset's own cannot
// tell by pod.
type logKube struct {
	kubernetes.Interface
	log func(namespace, pod, container string) (string, error)
}

type logCore struct {
	typedcorev1.CoreV1Interface
	log func(namespace, pod, container string) (string, error)
}

type logPods struct {
	typedcorev1.PodInterface
	namespace string
	log       func(namespace, pod, container string) (string, error)
}

func (k logKube) CoreV1() typedcorev1.CoreV1Interface {
	return logCore{CoreV1Interface: k.Interface.CoreV1(), log: k.log}
}

func (c logCore) Pods(namespace string) typedcorev1.PodInterface {
	return logPods{PodInterface: c.CoreV1Interface.Pods(namespace), namespace: namespace, log: c.log}
}

func (p logPods) GetLogs(pod string, opts *corev1.PodLogOptions) *rest.Request {
	text, err := p.log(p.namespace, pod, opts.Container)
	return (&fakerest.RESTClient{
		NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		Client: fakerest.CreateHTTPClient(func(*http.Request) (*http.Response, error) {
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(text))}, nil
		}),
	}).Request()
}

// brokerFamilies are the auth services' Deployments on a fake API, each pod's log a list of what its
// successive reads answer, the last one again after that.
type brokerFamilies struct {
	objects []runtime.Object
	logs    map[string][]string
	mu      sync.Mutex
	reads   map[string]int
	waited  []time.Duration
}

const unreadLog = "<unread>"

func familyLine(families ...string) string {
	line, err := json.Marshal(map[string]any{"severity": "INFO", "message": "auth service denied families", "denied_families": append([]string{}, families...)})
	if err != nil {
		panic(err)
	}
	return `{"severity":"INFO","message":"listening"}` + "\n" + string(line) + "\n"
}

// recordedFamilies reads a log as natsgrant.ParseDeniedFamilies does: the newest record's list, and an
// empty one both for a log with no record and for a record of an empty list.
func recordedFamilies(log []byte) []string {
	families := []string{}
	for line := range strings.Lines(string(log)) {
		var record struct {
			Message  string   `json:"message"`
			Families []string `json:"denied_families"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "auth service denied families" {
			families = append([]string{}, record.Families...)
		}
	}
	return families
}

func (b *brokerFamilies) deployment(name string) *appsv1.Deployment {
	labels := map[string]string{"app": name}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: authServiceNamespace, Name: name, UID: types.UID(name + "-uid")},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}}}
	b.objects = append(b.objects, d)
	return d
}

func controlledBy(kind, name string) []metav1.OwnerReference {
	controller := true
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: types.UID(name + "-uid"), Controller: &controller}}
}

// pod adds a pod of service in the ReplicaSet of revision, whose log reads answer logs in turn.
func (b *brokerFamilies) pod(service, revision string, ready bool, logs ...string) {
	set := service + "-" + revision
	if !slices.ContainsFunc(b.objects, func(o runtime.Object) bool { s, is := o.(*appsv1.ReplicaSet); return is && s.Name == set }) {
		b.objects = append(b.objects, &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: authServiceNamespace, Name: set, UID: types.UID(set + "-uid"),
			OwnerReferences: controlledBy("Deployment", service)}})
	}
	name := fmt.Sprintf("%s-%d", set, len(b.objects))
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	b.objects = append(b.objects, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: authServiceNamespace, Name: name, Labels: map[string]string{"app": service}, OwnerReferences: controlledBy("ReplicaSet", set)},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "proxy"}, {Name: "auth"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}},
	})
	if b.logs == nil {
		b.logs, b.reads = map[string][]string{}, map[string]int{}
	}
	b.logs[name] = logs
}

func (b *brokerFamilies) read(_, pod, container string) (string, error) {
	if container != "auth" {
		return "the proxy listens\n", nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	logs := b.logs[pod]
	text := logs[min(b.reads[pod], len(logs)-1)]
	b.reads[pod]++
	if text == unreadLog {
		return "", errors.New("the kubelet did not answer")
	}
	return text, nil
}

func (b *brokerFamilies) denies(services ...string) AuthDenies {
	client := logKube{Interface: fake.NewClientset(b.objects...), log: b.read}
	var deployments []authreplicas.Deployment
	for _, service := range services {
		deployments = append(deployments, authreplicas.Deployment{Client: client, Namespace: authServiceNamespace, Name: service})
	}
	return AuthDenies{
		Deployments: deployments, Parse: recordedFamilies, Interval: time.Minute,
		Wait: func(_ context.Context, d time.Duration) error { b.waited = append(b.waited, d); return nil },
	}
}

const (
	barrierFamily = "notifications.envoy.hold.barrier"
	noticeFamily  = "notifications.envoy.notice.>"
)

// The four cases of native-v-families' denied-families readers, for the held command's reader: a
// run's capture of barrierFamily passes only where every ready pod of every auth service that the
// hub's callout lists reports it denied.
//
//  1. A pod whose log holds no record at two reads an interval apart reports nothing, so the
//     capture is held. Control: a reader that counts such a pod as one that denies everything.
//  2. A pod whose log rotated before the first read, and holds the record at the second, reports.
//     Control: a reader with no second read.
//  3. A pod of a ReplicaSet outside the current template whose record leaves one family out holds
//     that family's capture. Control: a reader that takes the union of the pods' lists.
//  4. A Deployment of a service the callout does not list is not read. Control: a reader that
//     reads every auth service's Deployment.
func TestNativeVFamiliesTheHeldCommandsReaderOfDeniedFamilies(t *testing.T) {
	t.Parallel()
	const listening = `{"severity":"INFO","message":"listening"}` + "\n"
	both := familyLine(barrierFamily, noticeFamily)
	for _, c := range []struct {
		name   string
		pods   func(b *brokerFamilies)
		want   string
		passes bool
		waited int
	}{
		{"1 no record at either read", func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, listening)
			b.pod("envoy-broker", "new", true, both)
		}, "wait", false, 1},
		{"2 a log that rotated before the first read", func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, listening, both)
			b.pod("envoy-broker", "new", true, both)
		}, barrierFamily + "," + noticeFamily, true, 1},
		{"3 a pod of an older template that leaves the family out", func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, both)
			b.pod("envoy-broker", "old", true, familyLine(noticeFamily))
		}, noticeFamily, false, 0},
		{"4 a cipherd that the callout does not list", func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, both)
			b.deployment("cipherd")
			b.pod("cipherd", "new", true, listening)
		}, barrierFamily + "," + noticeFamily, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := &brokerFamilies{}
			b.deployment("envoy-broker")
			c.pods(b)
			got, err := b.denies("envoy-broker").Read(t.Context())
			require.NoError(t, err)
			require.Equal(t, c.want, got.String())
			require.Equal(t, c.passes, len(got.Undenied([]string{barrierFamily})) == 0)
			require.Len(t, b.waited, c.waited)
			for _, d := range b.waited {
				require.Equal(t, time.Minute, d, "the second read comes one interval after the first")
			}
		})
	}
}

// Every answer that is no list of each ready pod's holds every capture: the reader cannot tell a
// record of an empty list from no record, so either is no reading; so is a pod whose log does not
// read twice, and a stack with no ready pod. Pods that report disjoint lists deny nothing in common.
// A callout that lists cipherd waits for it whatever any pod reports, since nothing reads its record.
// A Deployment that is not made yet has no
// ready pod. With no list of auth services, with no parser, and where the API server refuses the
// read, the read is an error.
//
// Controls: a reader that takes an empty list as a list; one that passes over a pod it cannot read.
func TestTheDeniedFamiliesReaderHoldsWhatItCannotRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, want string
		services   []string
		pods       func(b *brokerFamilies)
	}{
		{"a record of an empty list", "wait", []string{"envoy-broker"}, func(b *brokerFamilies) { b.pod("envoy-broker", "new", true, familyLine()) }},
		{"a log with no record", "wait", []string{"envoy-broker"}, func(b *brokerFamilies) { b.pod("envoy-broker", "new", true, "") }},
		{"a log that does not read", "wait", []string{"envoy-broker"}, func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, unreadLog)
			b.pod("envoy-broker", "new", true, familyLine(barrierFamily))
		}},
		{"no ready pod", "wait", []string{"envoy-broker"}, func(b *brokerFamilies) { b.pod("envoy-broker", "new", false, familyLine(barrierFamily)) }},
		{"disjoint lists", "", []string{"envoy-broker"}, func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, familyLine(barrierFamily))
			b.pod("envoy-broker", "new", true, familyLine(noticeFamily))
		}},
		{"a callout that lists cipherd", "wait:cipherd", []string{"envoy-broker", "cipherd"}, func(b *brokerFamilies) {
			b.pod("envoy-broker", "new", true, familyLine(barrierFamily))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := &brokerFamilies{}
			b.deployment("envoy-broker")
			c.pods(b)
			got, err := b.denies(c.services...).Read(t.Context())
			require.NoError(t, err)
			require.Equal(t, c.want, got.String())
			require.Equal(t, []string{barrierFamily}, got.Undenied([]string{barrierFamily}))
		})
	}

	b := &brokerFamilies{}
	got, err := b.denies("envoy-broker").Read(t.Context())
	require.NoError(t, err)
	require.Equal(t, "wait", got.String(), "a stack whose broker has not been made")
	require.Empty(t, b.waited)
	b.deployment("envoy-broker")
	forbidden := fake.NewClientset(b.objects...)
	forbidden.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("no list"))
	})
	refused := b.denies("envoy-broker")
	refused.Deployments[0].Client = forbidden
	_, err = refused.Read(t.Context())
	require.True(t, apierrors.IsForbidden(err), "%v", err)
	b.pod("envoy-broker", "new", true, familyLine(barrierFamily))
	_, err = b.denies().Read(t.Context())
	require.ErrorContains(t, err, authServicesInput)
	unparsed := b.denies("envoy-broker")
	unparsed.Parse = nil
	_, err = unparsed.Read(t.Context())
	require.ErrorIs(t, err, ErrNoDeniedFamilies)
	require.Equal(t, []string{barrierFamily}, DeniedFamilies{}.Undenied([]string{barrierFamily}))
}

// A pod whose first read fails and whose second reads counts as one that reports.
func TestTheDeniedFamiliesReaderReadsAFailedLogAgain(t *testing.T) {
	t.Parallel()
	b := &brokerFamilies{}
	b.deployment("envoy-broker")
	b.pod("envoy-broker", "new", true, unreadLog, familyLine(barrierFamily))
	got, err := b.denies("envoy-broker").Read(t.Context())
	require.NoError(t, err)
	require.Equal(t, barrierFamily, got.String())

	stopped := b.denies("envoy-broker")
	b.reads = map[string]int{}
	stopped.Wait = func(context.Context, time.Duration) error { return context.Canceled }
	_, err = stopped.Read(t.Context())
	require.ErrorIs(t, err, context.Canceled)
}
