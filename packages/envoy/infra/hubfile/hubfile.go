// Package hubfile finds the file that the servers of a clustered hub are told to run: the auth.conf and
// the nats.conf that the hub's StatefulSet mounts, and those of each of its pods. It reads them as the
// kubelet writes them into the volume, where "./auth.conf" is auth.conf. Of two sources of one file the
// kubelet keeps the later one, and hubfile refuses both. So it needs no ConfigMap's name from its
// caller, and one function answers for a hub whose file is in <StatefulSet>-config, for one whose files
// are each in a ConfigMap of their own, and for one in the middle of a roll between them.
//
// It needs get on the StatefulSet, its pods and its ConfigMaps, and no list. OfPods gets the pods beside
// the declared range too.
package hubfile

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// OwnVolume is the volume that gives a server both files where auth.conf has a ConfigMap of its own. The
// volume of the NATS chart, which mounts <StatefulSet>-config whole, is "config". One name for both would
// stop a deploy: in the preview of the first change after the StatefulSet's creation, the API server keeps
// the old source of a volume of the same name, and refuses a volume with two sources.
const OwnVolume = "hub-file"

const (
	chartVolume = "config"
	authConf    = "auth.conf"
	natsConf    = "nats.conf"

	ordinalsAbove = 8
	mostOrdinals  = 1000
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
	return SharedConfigMapName(statefulSet) + "-" + hash, nil
}

// SharedConfigMapName is the name of the ConfigMap that the NATS chart renders, which holds both files of
// a hub without accounts.
func SharedConfigMapName(statefulSet string) string { return statefulSet + "-config" }

// Now is the file that the hub's servers are told to run: the one that the StatefulSet's pod template
// mounts, also where some of its pods do not have it yet. An error names the object that is missing or
// wrong, and gives no line of a file.
func Now(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) (File, error) {
	hub, err := statefulSetOf(ctx, client, namespace, statefulSet)
	if err != nil {
		return File{}, err
	}
	return Of(ctx, client, hub)
}

// Of is Now for a caller that has read the StatefulSet. It does not get a ConfigMap that is among known: a
// caller that rendered a file knows the ConfigMap that holds it by its hash, so it needs no right to get an
// object whose name changes with each file.
func Of(ctx context.Context, client kubernetes.Interface, hub *appsv1.StatefulSet, known ...*corev1.ConfigMap) (File, error) {
	r := reader{client: client, namespace: hub.Namespace, statefulSet: hub.Name, read: map[string]*corev1.ConfigMap{}}
	for _, held := range known {
		r.read[held.Name] = held
	}
	file, err := r.file(ctx, hub.Spec.Template.Spec, hub.Spec.Template.Annotations)
	if err != nil {
		return File{}, fmt.Errorf("the file of the StatefulSet %s/%s: %w", hub.Namespace, hub.Name, err)
	}
	return file, nil
}

// ConfigMapOf is the name of the ConfigMap that gives pod its auth.conf. It is read from pod alone, so it
// says nothing of an object that is missing or wrong.
func ConfigMapOf(pod corev1.PodSpec) (string, error) {
	volume, projections, err := configSources(pod)
	if err != nil {
		return "", err
	}
	var names []string
	for _, projection := range projections {
		held := projection.ConfigMap
		if held != nil && (len(held.Items) == 0 || slices.ContainsFunc(held.Items, func(item corev1.KeyToPath) bool { return path.Clean(item.Path) == authConf })) {
			names = append(names, held.Name)
		}
	}
	if len(names) != 1 {
		return "", fmt.Errorf("its volume %q takes %s from %d ConfigMaps, and a hub's from one", volume, authConf, len(names))
	}
	return names[0], nil
}

// OfPods is the file that each pod of the StatefulSet mounts, by the pod's name. A server that the
// StatefulSet declares and that has no pod is left out.
//
// A server that a change took out of the declared range keeps its pod until its clients are gone, so
// OfPods answers for the whole hub or gives an error, and another call can pass once the hub has settled.
// It is an error where a pod stands below the declared range or on one of the eight ordinals above it,
// where a declared pod is not one that the StatefulSet counts, because its owner or its labels are
// others, where the status is from before the StatefulSet's last change or counts more pods than OfPods
// found, and where the StatefulSet or its status changed while OfPods read the pods. A StatefulSet that
// needs more than a thousand reads is an error before the first of them.
//
// A server further above the range shows in the status's count alone. OfPods leaves it out with no error
// in two cases: until the controller counts a pod that it has just made, and for as long as the
// StatefulSet does not count that server, because its owner or its labels are others. Only a list of the
// pods would show it, which needs the right to list them.
func OfPods(ctx context.Context, client kubernetes.Interface, namespace, statefulSet string) (map[string]File, error) {
	hub, err := statefulSetOf(ctx, client, namespace, statefulSet)
	if err != nil {
		return nil, err
	}
	first, count := kubeclient.DeclaredRange(hub)
	selector, err := metav1.LabelSelectorAsSelector(hub.Spec.Selector)
	if err != nil {
		return nil, fmt.Errorf("the selector of the StatefulSet %s/%s: %w", namespace, statefulSet, err)
	}
	r := reader{client: client, namespace: namespace, statefulSet: statefulSet, read: map[string]*corev1.ConfigMap{}}
	files := map[string]File{}
	above := first + count + ordinalsAbove
	if above > mostOrdinals {
		return nil, fmt.Errorf("the StatefulSet %s/%s declares %d servers from the ordinal %d on: its pods and those beside them are %d names, and at most %d are read", namespace, statefulSet, count, first, above, mostOrdinals)
	}
	for ordinal := range above {
		name := fmt.Sprintf("%s-%d", statefulSet, ordinal)
		outside := ordinal < first || ordinal >= first+count
		pod, err := client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return nil, fmt.Errorf("the pod %s/%s: %w", namespace, name, kubeclient.WithoutAddress(err))
		case outside:
			return nil, fmt.Errorf("the StatefulSet %s/%s does not declare %s, and this server still has a pod, so the declared servers are not the whole hub", namespace, statefulSet, name)
		case !controls(hub, pod) || !selector.Matches(labels.Set(pod.Labels)):
			return nil, fmt.Errorf("the StatefulSet %s/%s does not count the pod %s, whose owner or labels are others, so its status does not tell which pods it has", namespace, statefulSet, name)
		}
		if files[name], err = r.file(ctx, pod.Spec, pod.Annotations); err != nil {
			return nil, fmt.Errorf("the file of the pod %s/%s: %w", namespace, name, err)
		}
	}
	after, err := statefulSetOf(ctx, client, namespace, statefulSet)
	if err != nil {
		return nil, err
	}
	switch found := len(files); {
	case after.ResourceVersion != hub.ResourceVersion:
		return nil, fmt.Errorf("the StatefulSet %s/%s changed while its pods were read, so its status does not tell which pods it has: read them again", namespace, statefulSet)
	case hub.Status.ObservedGeneration != hub.Generation:
		return nil, fmt.Errorf("the StatefulSet %s/%s: its controller has not observed its last change, so its status does not tell which pods it has", namespace, statefulSet)
	case int(hub.Status.Replicas) > found:
		return nil, fmt.Errorf("the StatefulSet %s/%s: its status counts %d pods, and %d of the servers that it declares have one, so a server outside the declared range can still have a pod", namespace, statefulSet, hub.Status.Replicas, found)
	}
	return files, nil
}

func controls(hub *appsv1.StatefulSet, pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	return owner != nil && owner.UID == hub.UID && owner.Kind == "StatefulSet" && owner.Name == hub.Name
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
	read                   map[string]*corev1.ConfigMap
}

type source struct{ object, configMap, text string }

type mount struct {
	volume  string
	objects []string
	given   map[string][]source
}

func (m *mount) give(file string, from source) { m.given[file] = append(m.given[file], from) }

func (r reader) file(ctx context.Context, pod corev1.PodSpec, annotations map[string]string) (File, error) {
	volume, projections, err := configSources(pod)
	if err != nil {
		return File{}, err
	}
	mounted := mount{volume: volume, given: map[string][]source{}}
	for _, projection := range projections {
		switch {
		case projection.ConfigMap != nil:
			err = r.fromConfigMap(ctx, *projection.ConfigMap, &mounted)
		case projection.DownwardAPI != nil:
			err = fromAnnotations(*projection.DownwardAPI, annotations, &mounted)
		default:
			err = fmt.Errorf("its volume %q takes a file from something other than a ConfigMap or an annotation", volume)
		}
		if err != nil {
			return File{}, err
		}
	}
	for _, file := range []string{authConf, natsConf} {
		switch sources := mounted.given[file]; {
		case len(sources) == 0:
			return File{}, fmt.Errorf("its volume %q gives no %s: it holds %s", volume, file, cmp.Or(strings.Join(mounted.objects, " and "), "nothing"))
		case len(sources) > 1:
			return File{}, fmt.Errorf("its volume %q names two sources of %s: %s and %s", volume, file, sources[0].object, sources[1].object)
		case sources[0].text == "":
			return File{}, fmt.Errorf("%s holds an empty %s", sources[0].object, file)
		}
	}
	auth := mounted.given[authConf][0]
	if shared := SharedConfigMapName(r.statefulSet); auth.configMap != shared {
		name, err := ConfigMapName(r.statefulSet, []byte(auth.text))
		if err != nil {
			return File{}, fmt.Errorf("%s: %w", auth.object, err)
		}
		if auth.configMap != name {
			return File{}, fmt.Errorf("%s is not named %s, and its name does not hold the hash of its %s", auth.object, shared, authConf)
		}
	}
	return File{ConfigMap: auth.configMap, AuthConf: auth.text, NatsConf: mounted.given[natsConf][0].text}, nil
}

func configSources(pod corev1.PodSpec) (string, []corev1.VolumeProjection, error) {
	volumes := slices.DeleteFunc(slices.Clone(pod.Volumes), func(volume corev1.Volume) bool { return volume.Name != chartVolume && volume.Name != OwnVolume })
	switch len(volumes) {
	case 0:
		return "", nil, fmt.Errorf("it has no volume %q and no volume %q", chartVolume, OwnVolume)
	case 1:
	default:
		return "", nil, fmt.Errorf("it has both a volume %q and a volume %q", chartVolume, OwnVolume)
	}
	switch volume := volumes[0]; {
	case volume.ConfigMap != nil:
		return volume.Name, []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: volume.ConfigMap.LocalObjectReference, Items: volume.ConfigMap.Items}}}, nil
	case volume.Projected != nil:
		return volume.Name, volume.Projected.Sources, nil
	}
	return "", nil, fmt.Errorf("its volume %q takes no file from a ConfigMap", volumes[0].Name)
}

func hubsFile(at string) (string, bool) {
	file := path.Clean(at)
	return file, file == authConf || file == natsConf
}

func (r reader) fromConfigMap(ctx context.Context, projection corev1.ConfigMapProjection, mounted *mount) error {
	object := fmt.Sprintf("the ConfigMap %q", r.namespace+"/"+projection.Name)
	mounted.objects = append(mounted.objects, object)
	held, read := r.read[projection.Name]
	if !read {
		var err error
		held, err = r.client.CoreV1().ConfigMaps(r.namespace).Get(ctx, projection.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("%s: %w", object, kubeclient.WithoutAddress(err))
		}
		r.read[projection.Name] = held
	}
	items := projection.Items
	if len(items) == 0 {
		for _, file := range []string{authConf, natsConf} {
			_, text := held.Data[file]
			_, binary := held.BinaryData[file]
			if text || binary {
				items = append(items, corev1.KeyToPath{Key: file, Path: file})
			}
		}
	}
	for _, item := range items {
		file, ok := hubsFile(item.Path)
		if !ok {
			continue
		}
		if _, binary := held.BinaryData[item.Key]; binary {
			return fmt.Errorf("%s holds its %q as binary data, which no render of a hub does", object, item.Key)
		}
		text, ok := held.Data[item.Key]
		if !ok {
			return fmt.Errorf("%s holds no %q, which its volume %q names", object, item.Key, mounted.volume)
		}
		mounted.give(file, source{object: object, configMap: projection.Name, text: text})
	}
	return nil
}

func fromAnnotations(projection corev1.DownwardAPIProjection, annotations map[string]string, mounted *mount) error {
	for _, item := range projection.Items {
		file, ok := hubsFile(item.Path)
		if !ok {
			continue
		}
		field := ""
		if item.FieldRef != nil {
			field = item.FieldRef.FieldPath
		}
		key, ok := strings.CutPrefix(field, "metadata.annotations['")
		key, closed := strings.CutSuffix(key, "']")
		if !ok || !closed {
			return fmt.Errorf("its volume %q takes %s from the field %q, which is no annotation", mounted.volume, file, field)
		}
		object := fmt.Sprintf("its annotation %q", key)
		mounted.objects = append(mounted.objects, object)
		mounted.give(file, source{object: object, text: annotations[key]})
	}
	return nil
}
