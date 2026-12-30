// Package hubfile finds the file that the servers of a clustered hub run: the auth.conf and the
// nats.conf that the hub's StatefulSet mounts, and those of each of its pods. It reads them as the
// kubelet writes them into the volume, so it needs no ConfigMap's name from its caller, and one
// function answers for a hub whose file is in <StatefulSet>-config, for one whose files are each in a
// ConfigMap of their own, and for one in the middle of a roll between them.
//
// It needs get on the StatefulSet, its pods and its ConfigMaps, and no list.
package hubfile

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	configVolume = "config"
	authConf     = "auth.conf"
	natsConf     = "nats.conf"
)

// File is one file of a hub: its two texts, and the ConfigMap that holds AuthConf.
type File struct {
	ConfigMap string
	AuthConf  string
	NatsConf  string
}

// ConfigMapName is the name of the ConfigMap that holds authConf alone and never changes: the
// StatefulSet's name, "-config-" and natslayout.FileHashOf(authConf). It is the same before and after
// natslayout.WithFileEntry writes that name into the text.
func ConfigMapName(statefulSet string, authConf []byte) (string, error) {
	hash, err := natslayout.FileHashOf(authConf)
	if err != nil {
		return "", err
	}
	return sharedName(statefulSet) + "-" + hash, nil
}

func sharedName(statefulSet string) string { return statefulSet + "-config" }

// Now is the hub's file of now: the one that the StatefulSet's pod template mounts, also where some of
// its pods do not have it yet. An error names the object that is missing or wrong, and gives no line of
// a file.
func Now(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) (File, error) {
	hub, err := statefulSetOf(ctx, client, namespace, statefulSet)
	if err != nil {
		return File{}, err
	}
	return Of(ctx, client, hub)
}

// Of is Now for a caller that has read the StatefulSet.
func Of(ctx context.Context, client kubernetes.Interface, hub *appsv1.StatefulSet) (File, error) {
	r := reader{client: client, namespace: hub.Namespace, statefulSet: hub.Name, read: map[string]map[string]string{}}
	file, err := r.file(ctx, hub.Spec.Template.Spec, hub.Spec.Template.Annotations)
	if err != nil {
		return File{}, fmt.Errorf("the file of the StatefulSet %s/%s: %w", hub.Namespace, hub.Name, err)
	}
	return file, nil
}

// OfPods is the file that each pod of the StatefulSet mounts, by the pod's name. A server that the
// StatefulSet declares and that has no pod is left out.
func OfPods(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) (map[string]File, error) {
	hub, err := statefulSetOf(ctx, client, namespace, statefulSet)
	if err != nil {
		return nil, err
	}
	first, count := 0, 1
	if hub.Spec.Ordinals != nil {
		first = int(hub.Spec.Ordinals.Start)
	}
	if hub.Spec.Replicas != nil {
		count = int(*hub.Spec.Replicas)
	}
	r := reader{client: client, namespace: namespace, statefulSet: statefulSet, read: map[string]map[string]string{}}
	files := map[string]File{}
	for _, name := range census.DeclaredServers(statefulSet, first, count) {
		pod, err := client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err == nil {
			files[name], err = r.file(ctx, pod.Spec, pod.Annotations)
		}
		if err != nil {
			return nil, fmt.Errorf("the file of the pod %s/%s: %w", namespace, name, kubeclient.WithoutAddress(err))
		}
	}
	return files, nil
}

func statefulSetOf(ctx context.Context, client kubernetes.Interface, namespace, name string) (*appsv1.StatefulSet, error) {
	hub, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the StatefulSet %s/%s: %w", namespace, name, kubeclient.WithoutAddress(err))
	}
	return hub, nil
}

type reader struct {
	client                 kubernetes.Interface
	namespace, statefulSet string
	read                   map[string]map[string]string
}

type source struct{ object, configMap, text string }

type mount struct {
	objects []string
	given   map[string][]source
}

func (m *mount) give(path string, from source) { m.given[path] = append(m.given[path], from) }

func (r reader) file(ctx context.Context, pod corev1.PodSpec, annotations map[string]string) (File, error) {
	projections, err := configSources(pod)
	if err != nil {
		return File{}, err
	}
	mounted := mount{given: map[string][]source{}}
	for _, projection := range projections {
		switch {
		case projection.ConfigMap != nil:
			err = r.fromConfigMap(ctx, *projection.ConfigMap, &mounted)
		case projection.DownwardAPI != nil:
			err = fromAnnotations(*projection.DownwardAPI, annotations, &mounted)
		default:
			err = fmt.Errorf("its volume %q takes a file from something other than a ConfigMap or an annotation", configVolume)
		}
		if err != nil {
			return File{}, err
		}
	}
	for _, path := range []string{authConf, natsConf} {
		switch sources := mounted.given[path]; {
		case len(sources) == 0:
			return File{}, fmt.Errorf("its volume %q gives no %s: it holds %s", configVolume, path, cmp.Or(strings.Join(mounted.objects, " and "), "nothing"))
		case len(sources) > 1:
			return File{}, fmt.Errorf("its volume %q names two sources of %s: %s and %s", configVolume, path, sources[0].object, sources[1].object)
		case sources[0].text == "":
			return File{}, fmt.Errorf("%s holds an empty %s", sources[0].object, path)
		}
	}
	auth := mounted.given[authConf][0]
	if auth.configMap == "" {
		return File{}, fmt.Errorf("%s holds %s, which belongs in a ConfigMap", auth.object, authConf)
	}
	if auth.configMap != sharedName(r.statefulSet) {
		name, err := ConfigMapName(r.statefulSet, []byte(auth.text))
		if err != nil {
			return File{}, fmt.Errorf("%s: %w", auth.object, err)
		}
		if name != auth.configMap {
			return File{}, fmt.Errorf("%s is not named %s, and its name does not hold the hash of its %s", auth.object, sharedName(r.statefulSet), authConf)
		}
	}
	return File{ConfigMap: auth.configMap, AuthConf: auth.text, NatsConf: mounted.given[natsConf][0].text}, nil
}

func configSources(pod corev1.PodSpec) ([]corev1.VolumeProjection, error) {
	at := slices.IndexFunc(pod.Volumes, func(volume corev1.Volume) bool { return volume.Name == configVolume })
	if at < 0 {
		return nil, fmt.Errorf("it has no volume %q", configVolume)
	}
	switch volume := pod.Volumes[at]; {
	case volume.ConfigMap != nil:
		return []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: volume.ConfigMap.LocalObjectReference, Items: volume.ConfigMap.Items}}}, nil
	case volume.Projected != nil:
		return volume.Projected.Sources, nil
	}
	return nil, fmt.Errorf("its volume %q takes no file from a ConfigMap", configVolume)
}

func (r reader) fromConfigMap(ctx context.Context, projection corev1.ConfigMapProjection, mounted *mount) error {
	object := fmt.Sprintf("the ConfigMap %s/%s", r.namespace, projection.Name)
	mounted.objects = append(mounted.objects, object)
	data, read := r.read[projection.Name]
	if !read {
		held, err := r.client.CoreV1().ConfigMaps(r.namespace).Get(ctx, projection.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("%s: %w", object, kubeclient.WithoutAddress(err))
		}
		data = held.Data
		r.read[projection.Name] = data
	}
	items := projection.Items
	if len(items) == 0 {
		for _, key := range slices.Sorted(maps.Keys(data)) {
			items = append(items, corev1.KeyToPath{Key: key, Path: key})
		}
	}
	for _, item := range items {
		if item.Path != authConf && item.Path != natsConf {
			continue
		}
		text, ok := data[item.Key]
		if !ok {
			return fmt.Errorf("%s holds no %s, which its volume %q names", object, item.Key, configVolume)
		}
		mounted.give(item.Path, source{object: object, configMap: projection.Name, text: text})
	}
	return nil
}

func fromAnnotations(projection corev1.DownwardAPIProjection, annotations map[string]string, mounted *mount) error {
	for _, item := range projection.Items {
		if item.Path != authConf && item.Path != natsConf {
			continue
		}
		field := ""
		if item.FieldRef != nil {
			field = item.FieldRef.FieldPath
		}
		key, ok := strings.CutPrefix(field, "metadata.annotations['")
		key, closed := strings.CutSuffix(key, "']")
		if !ok || !closed {
			return fmt.Errorf("its volume %q takes %s from the field %q, which is no annotation", configVolume, item.Path, field)
		}
		object := fmt.Sprintf("its annotation %q", key)
		mounted.objects = append(mounted.objects, object)
		mounted.give(item.Path, source{object: object, text: annotations[key]})
	}
	return nil
}
