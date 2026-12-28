package barrierread

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/infra/routes"
)

// OpenKubectl is the Source the commands read a stack through: kubectl's get, as the caller's
// kubeconfig allows it, after the one read of the context that learns what kubectl's errors must
// not show (routes.OpenKubectlJSON). It needs get on the hub's ConfigMap, StatefulSet, its
// ControllerRevisions and its pods, and on the auth service's Deployment, and list on that
// Deployment's ReplicaSets and pods.
func OpenKubectl(ctx context.Context, target routes.Target) (Source, error) {
	reader, err := routes.OpenKubectlJSON(target)
	if err != nil {
		return nil, err
	}
	if _, err := reader.Cluster(ctx); err != nil {
		return nil, fmt.Errorf("which cluster kubectl reads is not known: %w", err)
	}
	return jsonSource{reader: reader}, nil
}

// jsonSource is a Source over kubectl's JSON, each object decoded from the fields Kubernetes
// writes.
type jsonSource struct {
	reader routes.JSONReader
}

// get decodes into v the object kubectl's get answers for args in namespace, and is ErrNotFound
// for an answer that holds nothing, as get prints with --ignore-not-found for an object the
// namespace does not hold.
func (s jsonSource) get(ctx context.Context, v any, namespace string, args ...string) error {
	body, err := s.reader.GetJSON(ctx, namespace, args...)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return ErrNotFound
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("decode kubectl's answer to get %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// kubeMeta is the metadata the reads take of an object.
type kubeMeta struct {
	Name            string            `json:"name"`
	Generation      int64             `json:"generation"`
	Labels          map[string]string `json:"labels"`
	Annotations     map[string]string `json:"annotations"`
	OwnerReferences []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Controller bool   `json:"controller"`
	} `json:"ownerReferences"`
}

// controller is the object's controlling owner, none when it has none.
func (m kubeMeta) controller() Owner {
	for _, ref := range m.OwnerReferences {
		if ref.Controller {
			return Owner{Kind: ref.Kind, Name: ref.Name}
		}
	}
	return Owner{}
}

// kubeTemplate is a pod template: its annotations and its termination grace period.
type kubeTemplate struct {
	Metadata kubeMeta `json:"metadata"`
	Spec     struct {
		TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds"`
	} `json:"spec"`
}

// defaultGracePeriod is the termination grace period Kubernetes gives a pod whose template sets
// none.
const defaultGracePeriod = 30 * time.Second

func (t kubeTemplate) gracePeriod() time.Duration {
	if t.Spec.TerminationGracePeriodSeconds == nil {
		return defaultGracePeriod
	}
	return time.Duration(*t.Spec.TerminationGracePeriodSeconds) * time.Second
}

// revisionAnnotation is the Deployment's revision, which its controller writes on the Deployment
// and on the ReplicaSet of that revision.
const revisionAnnotation = "deployment.kubernetes.io/revision"

func (s jsonSource) AuthConf(ctx context.Context, namespace, configMap string) ([]byte, error) {
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := s.get(ctx, &cm, namespace, "configmap", configMap); err != nil {
		return nil, err
	}
	text, ok := cm.Data["auth.conf"]
	if !ok {
		return nil, fmt.Errorf("the ConfigMap %s/%s holds no auth.conf", namespace, configMap)
	}
	return []byte(text), nil
}

func (s jsonSource) StatefulSet(ctx context.Context, namespace, name string) (StatefulSet, error) {
	var sts struct {
		Metadata kubeMeta `json:"metadata"`
		Spec     struct {
			Replicas *int `json:"replicas"`
		} `json:"spec"`
		Status struct {
			ObservedGeneration int64  `json:"observedGeneration"`
			UpdateRevision     string `json:"updateRevision"`
		} `json:"status"`
	}
	if err := s.get(ctx, &sts, namespace, "statefulset", name, "--ignore-not-found"); err != nil {
		return StatefulSet{}, err
	}
	replicas := 1
	if sts.Spec.Replicas != nil {
		replicas = *sts.Spec.Replicas
	}
	return StatefulSet{Generation: sts.Metadata.Generation, ObservedGeneration: sts.Status.ObservedGeneration, Replicas: replicas,
		UpdateRevision: sts.Status.UpdateRevision}, nil
}

func (s jsonSource) ControllerRevision(ctx context.Context, namespace, name string) (ControllerRevision, error) {
	var revision struct {
		Data struct {
			Spec struct {
				Template kubeTemplate `json:"template"`
			} `json:"spec"`
		} `json:"data"`
	}
	if err := s.get(ctx, &revision, namespace, "controllerrevision", name); err != nil {
		return ControllerRevision{}, err
	}
	return ControllerRevision{TemplateAnnotations: revision.Data.Spec.Template.Metadata.Annotations}, nil
}

// kubePod is a pod as kubectl prints it.
type kubePod struct {
	Metadata kubeMeta `json:"metadata"`
	Status   struct {
		Phase             string     `json:"phase"`
		StartTime         *time.Time `json:"startTime"`
		ContainerStatuses []struct {
			ImageID string `json:"imageID"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func (p kubePod) pod() Pod {
	pod := Pod{Name: p.Metadata.Name, Labels: p.Metadata.Labels, Controller: p.Metadata.controller(), Phase: p.Status.Phase}
	if p.Status.StartTime != nil {
		pod.StartTime = *p.Status.StartTime
	}
	for _, c := range p.Status.ContainerStatuses {
		pod.ImageIDs = append(pod.ImageIDs, c.ImageID)
	}
	return pod
}

func (s jsonSource) Pod(ctx context.Context, namespace, name string) (Pod, error) {
	var p kubePod
	if err := s.get(ctx, &p, namespace, "pod", name, "--ignore-not-found"); err != nil {
		return Pod{}, err
	}
	return p.pod(), nil
}

func (s jsonSource) Deployment(ctx context.Context, namespace, name string) (Deployment, error) {
	var d struct {
		Metadata kubeMeta `json:"metadata"`
		Spec     struct {
			Selector struct {
				MatchLabels      map[string]string `json:"matchLabels"`
				MatchExpressions []json.RawMessage `json:"matchExpressions"`
			} `json:"selector"`
			Template kubeTemplate `json:"template"`
		} `json:"spec"`
		Status struct {
			ObservedGeneration int64 `json:"observedGeneration"`
			Conditions         []struct {
				Type           string    `json:"type"`
				Status         string    `json:"status"`
				Reason         string    `json:"reason"`
				LastUpdateTime time.Time `json:"lastUpdateTime"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := s.get(ctx, &d, namespace, "deployment", name); err != nil {
		return Deployment{}, err
	}
	if len(d.Spec.Selector.MatchExpressions) > 0 || len(d.Spec.Selector.MatchLabels) == 0 {
		return Deployment{}, fmt.Errorf("the Deployment %s/%s selects its pods by more than matchLabels, which the read lists them by", namespace, name)
	}
	deployment := Deployment{Generation: d.Metadata.Generation, ObservedGeneration: d.Status.ObservedGeneration, Revision: d.Metadata.Annotations[revisionAnnotation],
		Selector: d.Spec.Selector.MatchLabels, GracePeriod: d.Spec.Template.gracePeriod()}
	for _, c := range d.Status.Conditions {
		if c.Type == "Progressing" {
			deployment.Progressing = Condition{Status: c.Status, Reason: c.Reason, LastUpdateTime: c.LastUpdateTime}
		}
	}
	return deployment, nil
}

// selectorArg is selector as kubectl's --selector takes it, its labels in order.
func selectorArg(selector map[string]string) string {
	pairs := make([]string, 0, len(selector))
	for _, key := range slices.Sorted(maps.Keys(selector)) {
		pairs = append(pairs, key+"="+selector[key])
	}
	return strings.Join(pairs, ",")
}

func (s jsonSource) ReplicaSets(ctx context.Context, namespace string, selector map[string]string) ([]ReplicaSet, error) {
	var list struct {
		Items []struct {
			Metadata kubeMeta `json:"metadata"`
			Spec     struct {
				Template kubeTemplate `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := s.get(ctx, &list, namespace, "replicaset", "--selector", selectorArg(selector)); err != nil {
		return nil, err
	}
	sets := make([]ReplicaSet, 0, len(list.Items))
	for _, rs := range list.Items {
		sets = append(sets, ReplicaSet{Name: rs.Metadata.Name, Revision: rs.Metadata.Annotations[revisionAnnotation], Controller: rs.Metadata.controller(),
			GracePeriod: rs.Spec.Template.gracePeriod()})
	}
	return sets, nil
}

func (s jsonSource) Pods(ctx context.Context, namespace string, selector map[string]string) ([]Pod, error) {
	var list struct {
		Items []kubePod `json:"items"`
	}
	if err := s.get(ctx, &list, namespace, "pod", "--selector", selectorArg(selector)); err != nil {
		return nil, err
	}
	pods := make([]Pod, 0, len(list.Items))
	for _, p := range list.Items {
		pods = append(pods, p.pod())
	}
	return pods, nil
}
