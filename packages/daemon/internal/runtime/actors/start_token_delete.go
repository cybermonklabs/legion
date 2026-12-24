package actors

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const removeActorToken = `
file=/actor/.legion/start-token
if [ ! -e "$file" ] && [ ! -L "$file" ]; then exit 0; fi
[ -f "$file" ] && [ ! -L "$file" ]
IFS= read -r token < "$file"
actual=$(printf '%s' "$token" | sha256sum)
[ "${actual%% *}" = "$ACTOR_START_TOKEN_HASH" ]
rm -- "$file"
`

// DeleteFile uses the same server-issued volume and worker placement as the
// writer. A delayed retry refuses to unlink a replacement generation's token.
func (j JobStartTokens) DeleteFile(ctx context.Context, actor *ateapi.Actor, expected [32]byte) error {
	uid := actor.GetMetadata().GetUid()
	if j.Volumes == nil || j.Jobs == nil || uid == "" || len(actor.GetStatus().GetExternalVolumes()) == 0 {
		return errors.New("token cleanup cannot resolve an actor's issued external volume")
	}
	volume, err := j.Volumes.StartTokenClaim(ctx, actor)
	if err != nil {
		return fmt.Errorf("read the actor's token cleanup claim: %w", err)
	}
	want, err := j.job(uid, volume, base64.RawURLEncoding.EncodeToString(expected[:]))
	if err != nil {
		return err
	}
	want.Name = startTokenJobName(uid) + "-clear"
	container := &want.Spec.Template.Spec.Containers[0]
	container.Command = []string{"/bin/sh", "-eu", "-c", removeActorToken}
	container.Env = []corev1.EnvVar{{Name: "ACTOR_START_TOKEN_HASH", Value: hex.EncodeToString(expected[:])}}
	job, err := j.Jobs.Create(ctx, want, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		job, err = j.Jobs.Get(ctx, want.Name, metav1.GetOptions{})
	}
	if err != nil {
		return fmt.Errorf("cannot create or read token cleanup Job: %s", apierrors.ReasonForError(err))
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	jobUID := job.UID
	for {
		spec := job.Spec.Template.Spec
		if job.UID != jobUID || job.Annotations[actorUIDAnnotation] != uid || spec.ServiceAccountName != startTokenNamespace ||
			len(spec.Volumes) != 1 || spec.Volumes[0].PersistentVolumeClaim == nil || spec.Volumes[0].PersistentVolumeClaim.ClaimName != volume.ClaimName ||
			len(spec.Containers) != 1 || spec.Containers[0].Name != startTokenContainer || spec.Containers[0].Image != j.Image ||
			!slices.Equal(spec.Containers[0].Command, container.Command) || len(spec.Containers[0].Env) != 1 ||
			spec.Containers[0].Env[0].ValueFrom != nil || spec.Containers[0].Env[0].Name != container.Env[0].Name ||
			spec.Containers[0].Env[0].Value != container.Env[0].Value {
			return errors.New("token cleanup Job no longer matches the consumed token and issued volume")
		}
		for _, condition := range job.Status.Conditions {
			if condition.Status != corev1.ConditionTrue {
				continue
			}
			switch condition.Type {
			case batchv1.JobComplete:
				return j.remove(ctx, job)
			case batchv1.JobFailed:
				return errors.Join(errors.New("token cleanup Job did not confirm removal"), j.remove(ctx, job))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		job, err = j.Jobs.Get(ctx, want.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("cannot read token cleanup Job: %s", apierrors.ReasonForError(err))
		}
	}
}

func (r *Runtime) DeleteActorStartToken(ctx context.Context, owner store.ActorOwnerRecord, hash [32]byte) error {
	deleter, ok := r.opts.WriteStartToken.(interface {
		DeleteFile(context.Context, *ateapi.Actor, [32]byte) error
	})
	if !ok {
		return errors.New("issued actor volume does not have a token cleanup Job")
	}
	actor, err := r.GetActor(ctx, owner)
	if err != nil {
		return err
	}
	return deleter.DeleteFile(ctx, actor, hash)
}
