package actors

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
)

type StartTokens interface {
	Write(ctx context.Context, actor *ateapi.Actor, candidate string) ([32]byte, error)
	RemoveJob(ctx context.Context, actorUID string) error
}

// BoundActorVolume is returned by the shared volume issuer after verifying its
// prebound claim from the Actor's Substrate-reported external volume metadata.
// A workload-supplied path is never accepted by the Job writer.
type BoundActorVolume struct {
	ActorUID, ClaimNamespace, ClaimName, WorkerClass string
}

type ActorVolumeIssuer interface {
	StartTokenClaim(context.Context, *ateapi.Actor) (BoundActorVolume, error)
}

type JobStartTokens struct {
	Jobs        batchclient.JobInterface
	Volumes     ActorVolumeIssuer
	Image       string
	WorkerClass string
}

const startTokenNamespace = "actor-start-token"
const startTokenContainer = "start-token"
const actorUIDAnnotation = "legion.dev/actor-uid"

var digestImage = regexp.MustCompile(`^[^\s]+@sha256:[a-f0-9]{64}$`)

func startTokenJobName(uid string) string { return "actor-token-" + uid }

func (j JobStartTokens) job(uid string, v BoundActorVolume, token string) (*batchv1.Job, error) {
	parsed, err := uuid.Parse(uid)
	if err != nil || parsed.String() != uid || v.ActorUID != uid || v.ClaimNamespace != startTokenNamespace || len(validation.IsDNS1123Subdomain(v.ClaimName)) != 0 {
		return nil, errors.New("start-token Job requires the issued claim for this exact actor UID")
	}
	switch j.WorkerClass {
	case "mvm-4g", "mvm-8g", "mvm-16g":
	default:
		return nil, errors.New("start-token Job must select an admitted worker class")
	}
	if !digestImage.MatchString(j.Image) {
		return nil, errors.New("start-token Job image must be pinned by digest")
	}
	if b, err := base64.RawURLEncoding.DecodeString(token); err != nil || len(b) != 32 {
		return nil, errors.New("start-token Job requires a 32-byte random token")
	}
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: startTokenNamespace, Name: startTokenJobName(uid),
		Annotations: map[string]string{actorUIDAnnotation: uid}}, Spec: batchv1.JobSpec{BackoffLimit: new(int32(0)), ActiveDeadlineSeconds: new(int64(120)),
		Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			ServiceAccountName: startTokenNamespace, AutomountServiceAccountToken: new(false), RestartPolicy: corev1.RestartPolicyNever,
			NodeSelector: map[string]string{"ate.theorem.dev/worker-class": j.WorkerClass},
			Tolerations:  []corev1.Toleration{{Key: "ate.dev/sandboxClass", Value: "microvm", Operator: corev1.TolerationOpEqual, Effect: corev1.TaintEffectNoSchedule}},
			SecurityContext: &corev1.PodSecurityContext{RunAsUser: new(int64(1000)), RunAsGroup: new(int64(1000)), RunAsNonRoot: new(true),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Volumes: []corev1.Volume{{Name: "actor", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: v.ClaimName}}}},
			Containers: []corev1.Container{{Name: startTokenContainer, Image: j.Image, Command: []string{"/bin/sh", "-eu", "-c",
				`umask 077; mkdir -p /actor/.legion; tmp=$(mktemp /actor/.legion/.start-token.XXXXXX); printf '%s\n' "$ACTOR_START_TOKEN" > "$tmp"; mv -f "$tmp" /actor/.legion/start-token`},
				Env: []corev1.EnvVar{{Name: "ACTOR_START_TOKEN", Value: token}}, VolumeMounts: []corev1.VolumeMount{{Name: "actor", MountPath: "/actor"}},
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: new(false), ReadOnlyRootFilesystem: new(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
			}},
		}},
	}}, nil
}

func (j JobStartTokens) Write(ctx context.Context, actor *ateapi.Actor, candidate string) ([32]byte, error) {
	var zero [32]byte
	uid := actor.GetMetadata().GetUid()
	if j.Volumes == nil || j.Jobs == nil || uid == "" || len(actor.GetStatus().GetExternalVolumes()) == 0 {
		return zero, errors.New("start-token Job cannot resolve an issued external volume for this actor")
	}
	volume, err := j.Volumes.StartTokenClaim(ctx, actor)
	if err != nil {
		return zero, fmt.Errorf("read the actor's issued start-token claim: %w", err)
	}
	want, err := j.job(uid, volume, candidate)
	if err != nil {
		return zero, err
	}
	job, err := j.Jobs.Create(ctx, want, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		job, err = j.Jobs.Get(ctx, want.Name, metav1.GetOptions{})
	}
	if err != nil {
		// Admission rejections can quote the Job's environment: return only the status reason.
		return zero, fmt.Errorf("cannot create or read the start-token Job: %s", apierrors.ReasonForError(err))
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	id := job.UID
	for {
		if job.UID != id || job.Annotations[actorUIDAnnotation] != uid {
			return zero, errors.New("start-token Job identity changed")
		}
		spec := job.Spec.Template.Spec
		if len(spec.Volumes) != 1 || spec.Volumes[0].PersistentVolumeClaim == nil || spec.Volumes[0].PersistentVolumeClaim.ClaimName != volume.ClaimName ||
			len(spec.Containers) != 1 || spec.Containers[0].Name != startTokenContainer || spec.Containers[0].Image != j.Image {
			return zero, errors.New("existing start-token Job does not use the issued claim and image")
		}
		for _, condition := range job.Status.Conditions {
			if condition.Status != corev1.ConditionTrue {
				continue
			}
			if condition.Type == batchv1.JobFailed {
				if err := j.remove(ctx, job); err != nil {
					return zero, err
				}
				return zero, errors.New("start-token Job failed")
			}
			if condition.Type == batchv1.JobComplete {
				for _, entry := range spec.Containers[0].Env {
					if entry.Name == "ACTOR_START_TOKEN" {
						if token, err := base64.RawURLEncoding.DecodeString(entry.Value); err != nil || len(token) != 32 {
							break
						}
						return sha256.Sum256([]byte(entry.Value)), nil
					}
				}
				return zero, errors.New("completed start-token Job does not hold its start token")
			}
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-tick.C:
		}
		job, err = j.Jobs.Get(ctx, want.Name, metav1.GetOptions{})
		if err != nil {
			return zero, fmt.Errorf("cannot read the start-token Job: %s", apierrors.ReasonForError(err))
		}
	}
}

func (j JobStartTokens) RemoveJob(ctx context.Context, uid string) error {
	job, err := j.Jobs.Get(ctx, startTokenJobName(uid), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot reread the start-token Job: %s", apierrors.ReasonForError(err))
	}
	if job.Annotations[actorUIDAnnotation] != uid {
		return errors.New("refuse to remove the start-token Job of another actor")
	}
	return j.remove(ctx, job)
}

func (j JobStartTokens) remove(ctx context.Context, job *batchv1.Job) error {
	err := j.Jobs.Delete(ctx, job.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &job.UID},
		PropagationPolicy: new(metav1.DeletePropagationForeground)})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("cannot remove the actor's start-token Job: %s", apierrors.ReasonForError(err))
	}
	return nil
}
