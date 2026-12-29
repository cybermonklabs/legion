package barrierread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
)

// OpenKubernetes is the Source the commands read a stack through: the current context of kubeconfig,
// the text of a kubeconfig file, which is the one the census takes too, so both read one cluster as one
// identity. It needs get on the hub's ConfigMap, StatefulSet, ControllerRevisions and pods.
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

// withoutAddress is err without the address of its request, which can hold a credential.
func withoutAddress(err error) error {
	var request *url.Error
	if errors.As(err, &request) {
		return request.Err
	}
	return err
}

func orNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return ErrNotFound
	}
	return withoutAddress(err)
}

func (s kubeSource) AuthConf(ctx context.Context, namespace, configMap string) ([]byte, error) {
	held, err := s.client.CoreV1().ConfigMaps(namespace).Get(ctx, configMap, metav1.GetOptions{})
	if err != nil {
		return nil, withoutAddress(err)
	}
	text, ok := held.Data["auth.conf"]
	if !ok {
		return nil, fmt.Errorf("the ConfigMap %s/%s holds no auth.conf", namespace, configMap)
	}
	return []byte(text), nil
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
	for _, volume := range held.Spec.Template.Spec.Volumes {
		if volume.Projected != nil {
			for _, source := range volume.Projected.Sources {
				if source.ConfigMap != nil {
					sts.ConfigMaps = append(sts.ConfigMaps, source.ConfigMap.Name)
				}
			}
		}
	}
	return sts, nil
}

func (s kubeSource) ControllerRevision(ctx context.Context, namespace, name string) (ControllerRevision, error) {
	held, err := s.client.AppsV1().ControllerRevisions(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ControllerRevision{}, withoutAddress(err)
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
