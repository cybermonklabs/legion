package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
)

const (
	// authServicesInput names the auth services that the hub's callout lists, comma-separated, each by
	// its Deployment in authServiceNamespace.
	authServicesInput    = "ENVOY_AUTH_SERVICES"
	authServiceNamespace = "dispatch"
	// unreadableAuthService runs in a cluster where no reader of the records reads pods.
	unreadableAuthService = "cipherd"
)

// ErrNoDeniedFamilies is a read of the denied families in a build with no parser of their record.
var ErrNoDeniedFamilies = errors.New("this build has no parser of the auth service's denied-families record")

// AuthDenies reads which protected families the running auth services deny every client that is no
// writer of them. Each auth service logs that list once an interval, as the one route to it.
type AuthDenies struct {
	Kube kubernetes.Interface
	// Services are the Deployments that authServicesInput names.
	Services []string
	// Parse reads the newest record in a log, and answers an empty list for a log with none.
	Parse func(log []byte) []string
	// Interval is the time between two records of one process.
	Interval time.Duration
	// Wait waits d, ending early with ctx's error; a sleep when nil.
	Wait func(ctx context.Context, d time.Duration) error
}

// DeniedFamilies is what one read of AuthDenies found, in the forms that `topology deny-check` takes
// as ENVOY_TOPOLOGY_DENIED_FAMILIES. The zero value denies nothing.
type DeniedFamilies struct {
	// waits is why there is no list yet: wait, or wait:<the auth service that has no reader>.
	waits    string
	families []string
}

func (d DeniedFamilies) String() string {
	if d.waits != "" {
		return d.waits
	}
	return strings.Join(d.families, ",")
}

// Undenied are those of families that no reading shows denied by every pod: a capture of one is not
// to be made.
func (d DeniedFamilies) Undenied(families []string) []string {
	return slices.DeleteFunc(slices.Clone(families), func(family string) bool {
		return d.waits == "" && slices.Contains(d.families, family)
	})
}

// Read answers the families that every ready pod reports, a pod of an older template among them. It
// answers wait where no pod is ready and where one reports nothing. A pod reports nothing until its
// newest log file holds a record, which takes up to an interval after the file rotates, so Read reads
// such a pod once more an interval later. A record of an empty list reads as none, since Parse
// answers both alike.
func (a AuthDenies) Read(ctx context.Context) (DeniedFamilies, error) {
	switch {
	case a.Parse == nil:
		return DeniedFamilies{}, ErrNoDeniedFamilies
	case len(a.Services) == 0:
		return DeniedFamilies{}, fmt.Errorf("%s names no auth service, so no read shows what they deny", authServicesInput)
	case slices.Contains(a.Services, unreadableAuthService):
		return DeniedFamilies{waits: "wait:" + unreadableAuthService}, nil
	}
	waiting := DeniedFamilies{waits: "wait"}
	if mutant == "ReadsEveryAuthService" {
		a.Services = []string{"envoy-broker", unreadableAuthService}
	}
	var reported [][]string
	var silent []corev1.Pod
	for _, service := range a.Services {
		pods, err := ownedRunningPods(ctx, a.Kube, BrokerSelection{Namespace: authServiceNamespace, Deployment: service})
		if err != nil && !apierrors.IsNotFound(err) {
			return DeniedFamilies{}, err
		}
		pods = slices.DeleteFunc(pods, func(pod corev1.Pod) bool { return !ready(pod) })
		if len(pods) == 0 {
			return waiting, nil
		}
		for _, pod := range pods {
			if families := a.families(ctx, pod); len(families) > 0 {
				reported = append(reported, families)
				continue
			}
			silent = append(silent, pod)
		}
	}
	if len(silent) > 0 && mutant == "NoSecondRead" {
		return waiting, nil
	}
	if len(silent) > 0 {
		wait := a.Wait
		if wait == nil {
			wait = pause
		}
		if err := wait(ctx, a.Interval); err != nil {
			return DeniedFamilies{}, err
		}
	}
	for _, pod := range silent {
		families := a.families(ctx, pod)
		if len(families) == 0 && (mutant == "SilentPodDeniesAll" || mutant == "PassesOverAnUnreadPod") {
			continue
		}
		if len(families) == 0 {
			return waiting, nil
		}
		reported = append(reported, families)
	}
	common := slices.Compact(slices.Sorted(slices.Values(reported[0])))
	if mutant == "UnionOfTheLists" {
		return DeniedFamilies{families: slices.Compact(slices.Sorted(slices.Values(slices.Concat(reported...))))}, nil
	}
	for _, families := range reported[1:] {
		common = slices.DeleteFunc(common, func(family string) bool { return !slices.Contains(families, family) })
	}
	return DeniedFamilies{families: common}, nil
}

// families are what pod's newest record lists, in whichever container's log holds it, and none where
// no log that reads holds one.
func (a AuthDenies) families(ctx context.Context, pod corev1.Pod) []string {
	for _, container := range pod.Spec.Containers {
		log, err := a.Kube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container.Name}).DoRaw(ctx)
		if err != nil {
			continue
		}
		if families := a.Parse(log); len(families) > 0 {
			return families
		}
	}
	return nil
}

func ready(pod corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}
