package writerhold

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// BrokerSelection is the serving broker as the window's selection names it, before the window: the
// cluster, namespace and Deployment of the one broker whose Deployment runs the NATS auth service
// with the operator's entry, and Digest, the image digest (sha256:<hex>) whose build was checked
// then. `hold set` and `hold broker-check` take it as --broker-cluster, --broker-namespace,
// --broker-deployment and --broker-digest.
type BrokerSelection struct {
	Cluster, Namespace, Deployment, Digest string
}

// register defines sel's flags on flags.
func (sel *BrokerSelection) register(flags *flag.FlagSet) {
	flags.StringVar(&sel.Cluster, "broker-cluster", "", "the serving broker's cluster, by the name its GKE metadata server's cluster-name attribute gives")
	flags.StringVar(&sel.Namespace, "broker-namespace", "", "the serving broker's namespace")
	flags.StringVar(&sel.Deployment, "broker-deployment", "", "the serving broker's Deployment")
	flags.StringVar(&sel.Digest, "broker-digest", "", "the image digest, sha256:<hex>, whose build was checked before the window: every running pod of the Deployment must run it")
}

// problems names each of sel's flags a run lacks ("--<name> is required") or misuses.
func (sel BrokerSelection) problems() []string {
	var problems []string
	for _, f := range []struct{ name, value string }{
		{"broker-cluster", sel.Cluster}, {"broker-namespace", sel.Namespace},
		{"broker-deployment", sel.Deployment}, {"broker-digest", sel.Digest},
	} {
		if f.value == "" {
			problems = append(problems, "--"+f.name+" is required")
		}
	}
	if sel.Digest != "" && !imageDigest.MatchString(sel.Digest) {
		problems = append(problems, fmt.Sprintf("--broker-digest %q is not sha256:<64 lowercase hex digits>", sel.Digest))
	}
	return problems
}

// String names the selected Deployment: "Deployment <namespace>/<name> in cluster <cluster>", with no
// cluster where it names none.
func (sel BrokerSelection) String() string {
	if sel.Cluster == "" {
		return fmt.Sprintf("Deployment %s/%s", sel.Namespace, sel.Deployment)
	}
	return fmt.Sprintf("Deployment %s/%s in cluster %s", sel.Namespace, sel.Deployment, sel.Cluster)
}

// BrokerReading is a serving broker's read that passed: its selection, and the running pods of its
// Deployment, each of whose containers runs the selection's digest.
type BrokerReading struct {
	Selection BrokerSelection
	Pods      []string
}

// printBrokerReading prints r: the Deployment, its digest and its running pods.
func printBrokerReading(stdout io.Writer, r BrokerReading) {
	pods := "pods"
	if len(r.Pods) == 1 {
		pods = "pod"
	}
	fmt.Fprintf(stdout, "serving broker: %s runs %s on its %d running %s: %s\n", r.Selection, r.Selection.Digest, len(r.Pods), pods, strings.Join(r.Pods, ", "))
}

// BrokerRoute is the one route by which the hold reads a serving broker's Deployment: the
// operator's in-cluster Kubernetes client, which reaches the cluster the operator's Job runs in and
// no other. Its namespace must be one where the operator's Role there gets Deployments and
// ReplicaSets and lists pods; the API server refuses every other read. A person's own login, which
// may read further, is evidence of the person's, never a route of the hold's.
type BrokerRoute struct {
	// JobCluster reads the name of the cluster the operator's Job runs in: in a real run the GKE
	// metadata server's cluster-name attribute (MetadataClusterName).
	JobCluster func(ctx context.Context) (string, error)
	// Client opens the operator's in-cluster client of that cluster's API server: in a real run
	// rest.InClusterConfig's, never KUBECONFIG's.
	Client func() (kubernetes.Interface, error)
}

// InClusterRoute is a real run's BrokerRoute: the metadata server's cluster name, and the client
// of the in-cluster configuration.
func InClusterRoute() BrokerRoute {
	return BrokerRoute{JobCluster: MetadataClusterName, Client: inClusterClient}
}

// inClusterClient is the client of the in-cluster configuration: the ServiceAccount token and the
// API server the kubelet gives the operator's Job.
func inClusterClient() (kubernetes.Interface, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(config)
}

// metadataClusterNameURL is the GKE metadata server's cluster-name attribute, the name of the
// cluster whose node answers it.
const metadataClusterNameURL = "http://metadata.google.internal/computeMetadata/v1/instance/attributes/cluster-name"

// metadataTimeout bounds the metadata server's answer.
const metadataTimeout = 10 * time.Second

// MetadataClusterName reads the name of the cluster the process runs in from the GKE metadata
// server's cluster-name attribute, through no proxy.
func MetadataClusterName(ctx context.Context) (string, error) {
	return metadataClusterName(ctx, &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: metadataTimeout}, metadataClusterNameURL)
}

// metadataClusterName reads url with the header Metadata-Flavor: Google, which the metadata server
// requires. Anything but 200 with a name is an error.
func metadataClusterName(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the metadata server answered %s", resp.Status)
	}
	name := strings.TrimSpace(string(body))
	if name == "" {
		return "", errors.New("the metadata server answered an empty cluster-name")
	}
	return name, nil
}

// Read is the serving broker's read, the one `hold set`'s preflight and `hold broker-check` make
// (Deps.ServingBroker). It reads through r alone, and only when sel's cluster is the one the
// operator's Job runs in; on any other cluster, or when that cluster's name or the client does not
// read, the read has no route and is UNKNOWN, naming the route it lacks. Then it gets sel's
// Deployment, lists the pods its selector names, and keeps the running ones it owns: a pod whose
// controller is a ReplicaSet, read by name and matched by UID, whose own controller is the
// Deployment, by UID. A pod of another Deployment, its labels the same or not, is not read as the
// selection's. Every container of each pod it keeps must report, in its
// status.containerStatuses[].imageID, sel's digest: one at another digest is refused, naming both.
// An absent Deployment, a read the API server refuses, and a Deployment none of whose pods runs are
// UNKNOWN. It writes nothing.
func (r BrokerRoute) Read(ctx context.Context, sel BrokerSelection) (BrokerReading, error) {
	job, err := r.JobCluster(ctx)
	if err != nil {
		return BrokerReading{}, unknownf(StepPreflight, err, "the serving broker's %s has no read route: the cluster the operator's Job runs in did not read from the GKE metadata server's cluster-name attribute", sel)
	}
	if job != sel.Cluster {
		return BrokerReading{}, unknownf(StepPreflight, nil, "the serving broker's %s has no read route: the operator's Job runs in cluster %s, and its in-cluster client, the hold's one route to a broker's pods, reads no other cluster", sel, job)
	}
	client, err := r.Client()
	if err != nil {
		return BrokerReading{}, unknownf(StepPreflight, err, "the serving broker's %s has no read route: the operator's in-cluster client did not open", sel)
	}
	pods, err := ownedRunningPods(ctx, client, sel)
	if err != nil {
		return BrokerReading{}, err
	}
	if len(pods) == 0 {
		return BrokerReading{}, unknownf(StepPreflight, nil, "no pod of the serving broker's %s runs", sel)
	}
	reading := BrokerReading{Selection: sel}
	var other, unread []string
	for _, pod := range pods {
		reading.Pods = append(reading.Pods, pod.Name)
		if len(pod.Status.ContainerStatuses) == 0 {
			unread = append(unread, fmt.Sprintf("pod %s reports no container status", pod.Name))
		}
		for _, s := range pod.Status.ContainerStatuses {
			digest, ok := repositoryDigest(s.ImageID)
			switch {
			case !ok:
				unread = append(unread, fmt.Sprintf("pod %s's container %s reports imageID %q, which names no sha256 repository digest", pod.Name, s.Name, s.ImageID))
			case digest != sel.Digest:
				other = append(other, fmt.Sprintf("pod %s's container %s runs %s", pod.Name, s.Name, digest))
			}
		}
	}
	if len(other) > 0 {
		return BrokerReading{}, refusef(StepPreflight, "the serving broker's %s runs another build than the one checked: %s, not %s", sel, strings.Join(other, "; "), sel.Digest)
	}
	if len(unread) > 0 {
		return BrokerReading{}, unknownf(StepPreflight, nil, "the serving broker's %s: %s", sel, strings.Join(unread, "; "))
	}
	return reading, nil
}

// ownedRunningPods are the running pods sel's Deployment owns, through client: the pods its
// selector lists whose controller ReplicaSet's controller is the Deployment, each by UID. Each
// ReplicaSet is read by name (get), once.
func ownedRunningPods(ctx context.Context, client kubernetes.Interface, sel BrokerSelection) ([]corev1.Pod, error) {
	deployment, err := client.AppsV1().Deployments(sel.Namespace).Get(ctx, sel.Deployment, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, unknownf(StepPreflight, err, "the serving broker's %s is absent", sel)
	}
	if err != nil {
		return nil, brokerReadUnknown(err, sel, "get its Deployment")
	}
	selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
	if err != nil || selector.Empty() {
		return nil, unknownf(StepPreflight, err, "the serving broker's %s declares no selector its pods are listed by", sel)
	}
	list, err := client.CoreV1().Pods(sel.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return nil, brokerReadUnknown(err, sel, "list its pods")
	}
	// owner is each ReplicaSet read, by name: its UID and whether the Deployment controls it.
	type owner struct {
		uid   types.UID
		owned bool
	}
	owners := map[string]owner{}
	var pods []corev1.Pod
	for _, pod := range list.Items {
		ref := metav1.GetControllerOf(&pod)
		if pod.Status.Phase != corev1.PodRunning || ref == nil || ref.APIVersion != "apps/v1" || ref.Kind != "ReplicaSet" {
			continue
		}
		o, read := owners[ref.Name]
		if !read {
			set, err := client.AppsV1().ReplicaSets(sel.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
			if err != nil {
				return nil, brokerReadUnknown(err, sel, fmt.Sprintf("get ReplicaSet %s, the controller of pod %s", ref.Name, pod.Name))
			}
			setRef := metav1.GetControllerOf(set)
			o = owner{uid: set.UID, owned: setRef != nil && setRef.Kind == "Deployment" && setRef.UID == deployment.UID}
			owners[ref.Name] = o
		}
		if o.uid != ref.UID {
			return nil, unknownf(StepPreflight, nil, "the serving broker's %s: pod %s's controller ReplicaSet %s has uid %s, and ReplicaSet %s reads uid %s, so whose pod it is does not read", sel, pod.Name, ref.Name, ref.UID, ref.Name, o.uid)
		}
		if o.owned {
			pods = append(pods, pod)
		}
	}
	return pods, nil
}

// brokerReadUnknown is err, a read of the serving broker's Deployment, its pods or a ReplicaSet
// that failed at what, as the read answers it: UNKNOWN, and for the API server's 401 or 403 the
// route's missing authorization.
func brokerReadUnknown(err error, sel BrokerSelection, what string) error {
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		return unknownf(StepPreflight, err, "the serving broker's %s has no authorized read route: the API server refuses the operator's in-cluster client to %s", sel, what)
	}
	return unknownf(StepPreflight, err, "the serving broker's %s did not read: %s", sel, what)
}
