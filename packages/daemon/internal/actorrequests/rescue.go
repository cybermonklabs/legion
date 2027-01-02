package actorrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes/scheme"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// The claim writer's names, as agent-infra's shared/actorclaim names them. A rescue claim, and the
// rescue pod that mounts it, are in RescueNamespace; the pod runs as RescueAccount. A caller sends
// the writer a token whose audience is ClaimAudience.
const (
	RescueNamespace = "actor-rescue"
	RescueAccount   = "actor-rescue"
	ClaimAudience   = "actor-claim-writer"
	ClaimPath       = "/v1/actor-claims"
	// ClaimRescue is the claim's purpose: a read-only claim of the actor's work volume.
	ClaimRescue = "rescue"
	// ActorStateDir is PID 1's state directory on /work, which holds its keys; a rescue copies
	// none of it.
	ActorStateDir = ".theorem-actor"
)

// ClaimRequest names an actor by what its owner's record holds, and the work volume object Agent
// Substrate lists for it. The writer checks the volume object's own owner against them.
type ClaimRequest struct {
	ActorUID       string `json:"actor_uid"`
	Atespace       string `json:"atespace"`
	ActorName      string `json:"actor_name"`
	ExternalVolume string `json:"external_volume"`
	Purpose        string `json:"purpose"`
}

// IssuedClaim is the writer's answer: the claim, in RescueNamespace, of the actor's work volume.
type IssuedClaim struct {
	ActorUID          string `json:"actor_uid"`
	ExternalVolumeUID string `json:"external_volume_uid"`
	Namespace         string `json:"namespace"`
	ClaimName         string `json:"claim_name"`
	ClaimUID          string `json:"claim_uid"`
	VolumeName        string `json:"volume_name"`
	ReadOnly          bool   `json:"read_only"`
}

// CheckIssued refuses a claim that is not the read-only claim of uid that the writer makes.
func CheckIssued(issued IssuedClaim, uid string) error {
	if issued.ActorUID != uid || issued.Namespace != RescueNamespace || !issued.ReadOnly ||
		issued.ClaimName != "actor-"+uid || issued.VolumeName != RescueNamespace+"-"+uid ||
		!canonicalUUID.MatchString(issued.ClaimUID) || issued.ExternalVolumeUID == "" {
		return errors.New("the claim writer returned a different or writable actor claim")
	}
	return nil
}

// ClaimClient asks the claim writer for a claim: POST ClaimPath at Origin over HTTPS, with the
// daemon's own token for ClaimAudience, read from TokenFile at each request (a projected service
// account token, which the kubelet renews).
type ClaimClient struct {
	Origin    string
	HTTP      *http.Client
	TokenFile string
}

func (c ClaimClient) Issue(ctx context.Context, req ClaimRequest) (IssuedClaim, error) {
	origin, err := url.Parse(c.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.RawQuery != "" ||
		(origin.Path != "" && origin.Path != "/") {
		return IssuedClaim{}, errors.New("the claim writer's address must be an https origin")
	}
	if c.HTTP == nil || c.TokenFile == "" {
		return IssuedClaim{}, errors.New("the claim client needs an HTTP client and a token file")
	}
	raw, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return IssuedClaim{}, fmt.Errorf("read the claim writer's caller token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return IssuedClaim{}, fmt.Errorf("the claim writer's caller token file %s is empty", c.TokenFile)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return IssuedClaim{}, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+origin.Host+ClaimPath, bytes.NewReader(body))
	if err != nil {
		return IssuedClaim{}, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	response, err := c.HTTP.Do(r)
	if err != nil {
		return IssuedClaim{}, fmt.Errorf("claim writer request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return IssuedClaim{}, fmt.Errorf("claim writer answered HTTP %d", response.StatusCode)
	}
	var issued IssuedClaim
	d := json.NewDecoder(io.LimitReader(response.Body, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(&issued); err != nil {
		return IssuedClaim{}, errors.New("claim writer answered an invalid claim")
	}
	return issued, nil
}

const rescueContainer = "copy"

var rescueDigest = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)

// CheckRescueCopy refuses a copy image that is not pinned by digest.
func CheckRescueCopy(image string) error {
	if !rescueDigest.MatchString(image) {
		return fmt.Errorf("the rescue copy image %q is not pinned by digest", image)
	}
	return nil
}

// Placement is where a rescue pod runs: the node selector and the tolerations of the worker nodes
// of one worker class, as the deployment configures them. A rescue pod carries exactly these, and
// no other node selector key or toleration.
type Placement struct {
	NodeSelector map[string]string
	Tolerations  []corev1.Toleration
}

// Check refuses a placement that the share's admission cannot admit: no node selector, a label key
// or value that is not one, or a toleration without its key, value and effect or with an operator
// other than Equal.
func (p Placement) Check() error {
	if len(p.NodeSelector) == 0 {
		return errors.New("a rescue placement needs a node selector")
	}
	for key, value := range p.NodeSelector {
		if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 || value == "" {
			return fmt.Errorf("the rescue placement's node selector %s=%s is not a label and a value", key, value)
		}
	}
	for _, t := range p.Tolerations {
		switch {
		case t.Key == "" || t.Value == "" || t.Operator != corev1.TolerationOpEqual || t.TolerationSeconds != nil:
			return fmt.Errorf("the rescue placement's toleration %+v needs its key, the operator Equal and its value, and no toleration seconds", t)
		case t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectPreferNoSchedule && t.Effect != corev1.TaintEffectNoExecute:
			return fmt.Errorf("the rescue placement's toleration of %s has the effect %q, which is no taint effect", t.Key, t.Effect)
		}
	}
	return nil
}

// Placements are the rescue placements of the worker classes, by class name.
type Placements map[string]Placement

// For is the class of workerPool and its placement: the class whose name is the pool's, or else
// the longest class whose name and a `-` begin the pool's name, as a pool of class mvm-8g is named
// mvm-8g-<name>. A pool of no configured class is refused.
func (p Placements) For(workerPool string) (string, Placement, error) {
	class := ""
	for name := range p {
		if (workerPool == name || strings.HasPrefix(workerPool, name+"-")) && len(name) > len(class) {
			class = name
		}
	}
	if workerPool == "" || class == "" {
		return "", Placement{}, fmt.Errorf("the worker pool %q is of none of the worker classes that have a rescue placement (%s)",
			workerPool, strings.Join(slices.Sorted(maps.Keys(p)), ", "))
	}
	return class, p[class], nil
}

// ErrRescuePodMayRemain is a copy whose rescue pod may remain or still be made: its create got no answer, as when the
// API server's own timeout ended it, which does not undo a write it had sent on, or its removal is unconfirmed.
var ErrRescuePodMayRemain = errors.New("the rescue pod's removal is unconfirmed")

// RescueCreateTimeout is the server-side timeout that each request of a rescue pod carries (the request's timeout
// parameter, RescuePods): the API server ends a create within it of the create's arrival (and caps it at 34s).
const RescueCreateTimeout = 30 * time.Second

// RescuePods is the pods of RescueNamespace on the cluster of cfg, through a client whose every request carries the
// server-side timeout RescueCreateTimeout, and is bounded by it on the client too.
func RescuePods(cfg *rest.Config) (coreclient.PodInterface, error) {
	timed := rest.CopyConfig(cfg)
	timed.Timeout = RescueCreateTimeout
	core, err := coreclient.NewForConfig(timed)
	if err != nil {
		return nil, fmt.Errorf("the client of the rescue pods: %w", err)
	}
	return core.Pods(RescueNamespace), nil
}

func rescuePod(claim IssuedClaim, name, image string, placement Placement) (*corev1.Pod, error) {
	if len(validation.IsDNS1123Subdomain(claim.ClaimName)) != 0 || CheckRescueCopy(image) != nil {
		return nil, errors.New("a rescue needs an exact actor claim and a digest-pinned copy image")
	}
	if err := placement.Check(); err != nil {
		return nil, err
	}
	if len(validation.IsDNS1123Label(name)) != 0 {
		return nil, fmt.Errorf("a rescue pod needs a DNS label for its name, not %q", name)
	}
	no, yes := false, true
	user, deadline := int64(1000), int64(600)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: RescueNamespace, Name: name},
		Spec: corev1.PodSpec{
			ServiceAccountName: RescueAccount, AutomountServiceAccountToken: &no, EnableServiceLinks: &no,
			RestartPolicy: corev1.RestartPolicyNever, ActiveDeadlineSeconds: &deadline,
			NodeSelector: maps.Clone(placement.NodeSelector),
			Tolerations:  slices.Clone(placement.Tolerations),
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &yes, RunAsUser: &user, RunAsGroup: &user,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Volumes: []corev1.Volume{{Name: "work", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.ClaimName, ReadOnly: true}}}},
			Containers: []corev1.Container{{Name: rescueContainer, Image: image, Command: []string{"sleep", "600"},
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes, Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
				VolumeMounts:    []corev1.VolumeMount{{Name: "work", MountPath: "/work", ReadOnly: true}}}},
		},
	}, nil
}

// Exec runs command in container of pod in RescueNamespace and writes its standard output to out.
type Exec func(ctx context.Context, pod, container string, command []string, out io.Writer) error

// CopyClaim mounts the claim read-only in the rescue pod name, placed as placement says, writes
// /work from it to out as a tar stream, less ActorStateDir, and deletes the pod. It creates only a pod: it never writes or
// discovers a persistent volume or a claim. The caller records the pod's name before the call, so
// that a pod whose removal is not confirmed is found again (RemovePod). The pod's create is sent only before sendBy,
// and the client stops waiting for its answer then: with the server-side timeout that pods' requests carry
// (RescuePods), no create of the pod commits later than that timeout after sendBy, less the request's latency. A create
// with no answer, or a refusal other than forbidden, invalid or unauthorized, is ErrRescuePodMayRemain.
func CopyClaim(ctx context.Context, pods coreclient.PodInterface, exec Exec, claim IssuedClaim, name, image string, placement Placement, sendBy time.Time, out io.Writer) (err error) {
	pod, err := rescuePod(claim, name, image, placement)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if !time.Now().Before(sendBy) {
		return fmt.Errorf("the create of the rescue pod %s/%s was due before %s: nothing is sent", RescueNamespace, name, sendBy.UTC().Format(time.RFC3339Nano))
	}
	creating, cancelCreate := context.WithDeadline(ctx, sendBy)
	pod, err = pods.Create(creating, pod, metav1.CreateOptions{})
	cancelCreate()
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsUnauthorized(err) {
			return err
		}
		return errors.Join(err, ErrRescuePodMayRemain)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		deleteErr := pods.Delete(cleanup, pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}})
		if deleteErr == nil {
			deleteErr = wait.PollUntilContextCancel(cleanup, time.Second, true, func(ctx context.Context) (bool, error) {
				current, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					return true, nil
				}
				return err == nil && current.UID != pod.UID, err
			})
		} else if apierrors.IsNotFound(deleteErr) {
			deleteErr = nil
		}
		if deleteErr != nil {
			err = errors.Join(err, deleteErr, ErrRescuePodMayRemain)
		}
	}()
	if err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		current, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if current.UID != pod.UID || current.Status.Phase == corev1.PodFailed || current.Status.Phase == corev1.PodSucceeded {
			return false, errors.New("the rescue copy pod ended or changed before it copied")
		}
		for _, status := range current.Status.ContainerStatuses {
			if status.Name == rescueContainer && status.State.Running != nil {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		return err
	}
	return exec(ctx, pod.Name, rescueContainer, []string{"tar", "-C", "/work", "--exclude=./" + ActorStateDir, "-cf", "-", "."}, out)
}

// KubernetesCopy copies a claim out through a rescue pod on the cluster that holds RescueNamespace. Pods is that
// cluster's RescuePods, whose requests carry the server-side timeout; Core runs the copy's exec, which carries none.
type KubernetesCopy struct {
	Config *rest.Config
	Core   coreclient.CoreV1Interface
	Pods   coreclient.PodInterface
	Image  string
}

func (k KubernetesCopy) Copy(ctx context.Context, claim IssuedClaim, pod string, placement Placement, sendBy time.Time, out io.Writer) error {
	return CopyClaim(ctx, k.Pods, func(ctx context.Context, pod, container string, command []string, out io.Writer) error {
		request := k.Core.RESTClient().Post().Resource("pods").Namespace(RescueNamespace).Name(pod).SubResource("exec").
			VersionedParams(&corev1.PodExecOptions{Container: container, Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec)
		exec, err := remotecommand.NewSPDYExecutor(k.Config, http.MethodPost, request.URL())
		if err != nil {
			return err
		}
		return exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: out, Stderr: io.Discard})
	}, claim, pod, k.Image, placement, sendBy, out)
}

// RemovePod deletes the rescue pod name in RescueNamespace on the cluster that holds it.
func (k KubernetesCopy) RemovePod(ctx context.Context, name string) (bool, error) {
	return RemovePod(ctx, k.Pods, name)
}

// RemovePod deletes the rescue pod name, when it is still there, and answers whether it is gone: a
// pod that is still terminating, with its containers and its mount of the claim, is not.
func RemovePod(ctx context.Context, pods coreclient.PodInterface, name string) (bool, error) {
	if err := pods.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("delete the rescue pod %s/%s: %w", RescueNamespace, name, err)
	}
	_, err := pods.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read whether the rescue pod %s/%s is gone: %w", RescueNamespace, name, err)
	}
	return false, nil
}
