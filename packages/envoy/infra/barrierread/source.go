package barrierread

import (
	"context"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
)

// OpenKubernetes is the Source the commands read a stack through: the current context of kubeconfig,
// the text of a kubeconfig file, which is the one the census takes too, so both read one cluster as one
// identity. It needs get on the hub's ConfigMaps, StatefulSet, ControllerRevisions and pods.
func OpenKubernetes(kubeconfig string) (Source, error) {
	client, err := kubeclient.Open(kubeconfig)
	if err != nil {
		return nil, err
	}
	return kubeSource{client: client}, nil
}

type kubeSource struct {
	client kubernetes.Interface
}

func orNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return ErrNotFound
	}
	return kubeclient.WithoutAddress(err)
}

func (s kubeSource) StatefulSet(ctx context.Context, namespace, name string) (StatefulSet, error) {
	held, err := s.client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return StatefulSet{}, orNotFound(err)
	}
	sts := StatefulSet{UID: string(held.UID), Generation: held.Generation, ObservedGeneration: held.Status.ObservedGeneration, Replicas: 1, UpdateRevision: held.Status.UpdateRevision}
	if held.Spec.Replicas != nil {
		sts.Replicas = int(*held.Spec.Replicas)
	}
	if held.Spec.Ordinals != nil {
		sts.FirstOrdinal = int(held.Spec.Ordinals.Start)
	}
	if sts.File, err = hubfile.Of(ctx, s.client, held); err != nil {
		return StatefulSet{}, err
	}
	return sts, nil
}

func (s kubeSource) ControllerRevision(ctx context.Context, namespace, name string) (ControllerRevision, error) {
	held, err := s.client.AppsV1().ControllerRevisions(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ControllerRevision{}, kubeclient.WithoutAddress(err)
	}
	var patch struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(held.Data.Raw, &patch); err != nil {
		return ControllerRevision{}, fmt.Errorf("decode the pod template of the ControllerRevision %s/%s: %w", namespace, name, err)
	}
	return ControllerRevision{TemplateAnnotations: patch.Spec.Template.Metadata.Annotations}, nil
}

func (s kubeSource) Pod(ctx context.Context, namespace, name string) (Pod, error) {
	held, err := s.client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return Pod{}, orNotFound(err)
	}
	return Pod{Labels: held.Labels, Phase: string(held.Status.Phase)}, nil
}
